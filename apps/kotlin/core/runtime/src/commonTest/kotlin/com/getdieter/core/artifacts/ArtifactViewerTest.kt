package com.getdieter.core.artifacts

import com.getdieter.api.v1.ContentPresentation
import com.getdieter.api.v1.FileDocument
import com.getdieter.api.v1.ReadFileRequest
import com.getdieter.core.runtime.CoreException
import com.getdieter.core.runtime.FailureKind
import com.squareup.wire.GrpcException
import com.squareup.wire.GrpcStatus
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertNotNull
import kotlin.test.assertNull
import kotlin.test.assertTrue
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest

@OptIn(ExperimentalCoroutinesApi::class)
class ArtifactViewerTest {
    private fun version(number: Int, path: String = "report.md") =
        ContentPresentation(
            id = "p$number",
            path = path,
            message_id = "m$number",
            revision = "r$number",
            size = 10,
            version = number,
        )

    private inner class Fixture(scope: TestScope) {
        val conversation = MutableStateFlow(artifacts(version(1)))
        val reachable = MutableStateFlow(listOf("d"))
        val requests = mutableListOf<ReadFileRequest>()
        val cache = ArtifactCache()
        var answer: (ReadFileRequest) -> FileDocument = { request ->
            FileDocument(
                path = request.path,
                name = request.path,
                content = "content of ${request.presentation_id}",
                revision = request.presentation_id.replace('p', 'r'),
                size = 10,
            )
        }
        val viewer =
            ArtifactViewer(
                conversation = { conversation },
                read = { _, request ->
                    requests += request
                    answer(request)
                },
                reachable = reachable,
                machineName = { "Studio" },
                cache = cache,
                scope = scope.backgroundScope,
            )
        val view
            get() = viewer.view.value

        fun artifacts(vararg presentations: ContentPresentation, daemon: String = "d") =
            ConversationArtifacts(daemon, Artifacts.of(presentations.toList()))
    }

    @Test
    fun readsTheVersionAsItWasPresented() = runTest {
        val fixture = Fixture(this)
        fixture.viewer.open("c", "file:report.md")
        assertTrue(fixture.view.loading)
        runCurrent()
        assertEquals(
            listOf(ReadFileRequest(card_id = "c", path = "report.md", presentation_id = "p1")),
            fixture.requests,
        )
        assertEquals("content of p1", fixture.view.document?.content)
        assertEquals(ArtifactKind.MARKDOWN, fixture.view.kind)
        assertNull(fixture.view.notice)
        assertFalse(fixture.view.loading)
    }

    @Test
    fun aNewVersionIsOfferedAndNeverSwappedIn() = runTest {
        val fixture = Fixture(this)
        fixture.viewer.open("c", "file:report.md")
        runCurrent()
        fixture.conversation.value = fixture.artifacts(version(1), version(2))
        runCurrent()
        assertEquals("content of p1", fixture.view.document?.content)
        assertEquals(2, fixture.view.newerVersion)
        fixture.viewer.show(2)
        runCurrent()
        assertEquals("content of p2", fixture.view.document?.content)
        assertNull(fixture.view.newerVersion)
        // The first version is at hand without another read, even with its machine away.
        fixture.reachable.value = emptyList()
        fixture.viewer.show(1)
        runCurrent()
        assertEquals("content of p1", fixture.view.document?.content)
        assertEquals(2, fixture.requests.size)
    }

    @Test
    fun waitsForAnAwayMachineAndReadsWhenItReturns() = runTest {
        val fixture = Fixture(this)
        fixture.reachable.value = emptyList()
        fixture.viewer.open("c", "file:report.md")
        runCurrent()
        assertTrue(fixture.view.waiting)
        assertEquals(
            "Studio is not reachable right now. The result opens when it is back.",
            fixture.view.error,
        )
        advanceTimeBy(120_000)
        assertEquals(emptyList(), fixture.requests, "nothing is asked of an away machine")
        fixture.reachable.value = listOf("d")
        runCurrent()
        assertNotNull(fixture.view.document)
        assertNull(fixture.view.error)
        assertFalse(fixture.view.waiting)
    }

    @Test
    fun aDroppedConnectionRepeatsTheRead() = runTest {
        val fixture = Fixture(this)
        val answer = fixture.answer
        fixture.answer = {
            throw CoreException(
                FailureKind.TRANSIENT,
                "The connection to the machine was replaced.",
            )
        }
        fixture.viewer.open("c", "file:report.md")
        runCurrent()
        assertTrue(fixture.view.waiting)
        fixture.answer = answer
        advanceTimeBy(3_000)
        assertNotNull(fixture.view.document)
        assertNull(fixture.view.error)
    }

    @Test
    fun aVersionThatWasNotKeptShowsTheCurrentFileAndSaysSo() = runTest {
        val fixture = Fixture(this)
        fixture.answer = { request ->
            if (request.presentation_id.isNotEmpty()) throw GrpcException(GrpcStatus.NOT_FOUND, "")
            FileDocument(path = request.path, content = "now", revision = "other")
        }
        fixture.viewer.open("c", "file:report.md")
        runCurrent()
        assertEquals("now", fixture.view.document?.content)
        assertEquals(ArtifactViewer.CURRENT_FILE, fixture.view.notice)
        // What is not the version is not remembered as it.
        assertNull(fixture.cache[ArtifactCache.Key("d", "c", "report.md", "r1")])
        fixture.answer = { throw GrpcException(GrpcStatus.NOT_FOUND, "") }
        fixture.conversation.value = fixture.artifacts(version(1), version(2))
        runCurrent()
        fixture.viewer.show(2)
        runCurrent()
        assertEquals(ArtifactViewer.GONE, fixture.view.error)
        assertFalse(fixture.view.waiting)
        val asked = fixture.requests.size
        advanceTimeBy(120_000)
        assertEquals(asked, fixture.requests.size, "a definite answer is not asked again")
    }

    @Test
    fun aLinkIsShownWithoutReadingAnything() = runTest {
        val fixture = Fixture(this)
        fixture.conversation.value =
            fixture.artifacts(ContentPresentation(id = "l", url = "https://example.com/"))
        fixture.viewer.open("c", "url:https://example.com/")
        runCurrent()
        assertEquals(ArtifactKind.LINK, fixture.view.kind)
        assertEquals(1, fixture.view.version)
        assertFalse(fixture.view.loading)
        assertEquals(emptyList(), fixture.requests)
    }

    @Test
    fun aResultMayArriveAfterItsConversationOpens() = runTest {
        val fixture = Fixture(this)
        fixture.conversation.value = ConversationArtifacts("", emptyList(), loaded = false)
        fixture.viewer.open("c", "file:report.md", version = 1)
        runCurrent()
        assertTrue(fixture.view.loading)
        assertNull(fixture.view.error)
        fixture.conversation.value = fixture.artifacts(version(1), version(2))
        runCurrent()
        assertEquals("content of p1", fixture.view.document?.content)
        fixture.viewer.open("c", "file:gone.md")
        runCurrent()
        assertEquals(ArtifactViewer.MISSING, fixture.view.error)
        assertFalse(fixture.view.loading)
    }

    @Test
    fun aTranscriptThatCannotBeReadYetIsWaitedFor() = runTest {
        val fixture = Fixture(this)
        fixture.conversation.value =
            ConversationArtifacts("d", emptyList(), loaded = false, waiting = true)
        fixture.viewer.open("c", "file:report.md")
        runCurrent()
        assertTrue(fixture.view.waiting)
        assertFalse(fixture.view.loading)
        assertEquals(
            "Studio is not reachable right now. The result opens when it is back.",
            fixture.view.error,
        )
        fixture.conversation.value = fixture.artifacts(version(1))
        runCurrent()
        assertEquals("content of p1", fixture.view.document?.content)
        assertFalse(fixture.view.waiting)
        assertNull(fixture.view.error)
    }

    @Test
    fun theOpenVersionStaysItselfWhenOlderOnesAreDropped() = runTest {
        val fixture = Fixture(this)
        fixture.conversation.value = fixture.artifacts(version(1), version(2), version(3))
        fixture.viewer.open("c", "file:report.md", version = 2)
        runCurrent()
        fixture.conversation.value = fixture.artifacts(version(2), version(3))
        runCurrent()
        assertEquals("p2", fixture.view.artifact?.version(fixture.view.version)?.latest?.id)
        // Dropped itself, it stays readable, and the newer one is still offered.
        fixture.conversation.value = fixture.artifacts(version(3))
        runCurrent()
        assertEquals("content of p2", fixture.view.document?.content)
        assertEquals(ArtifactKind.MARKDOWN, fixture.view.kind)
        assertEquals(3, fixture.view.newerVersion)
        // The transcript leaving memory does not close it either.
        fixture.conversation.value = ConversationArtifacts("", emptyList(), loaded = false)
        runCurrent()
        assertEquals("content of p2", fixture.view.document?.content)
        assertEquals("d", fixture.view.daemonId)
        assertEquals(1, fixture.requests.size)
    }

    @Test
    fun theCacheIsBoundedAndScoped() {
        val cache = ArtifactCache(maxCount = 2, maxBytes = 100)
        fun key(revision: String, card: String = "c") = ArtifactCache.Key("d", card, "a", revision)
        cache[key("1")] = FileDocument(size = 40)
        cache[key("2")] = FileDocument(size = 40)
        assertNotNull(cache[key("1")])
        cache[key("3")] = FileDocument(size = 40)
        assertNull(cache[key("2")], "the least recently used one goes")
        assertNotNull(cache[key("1")])
        cache[key("4")] = FileDocument(size = 90)
        assertNull(cache[key("1")])
        cache[key("5")] = FileDocument(size = 101)
        assertNull(cache[key("5")])
        assertNull(cache[key("4", card = "other")])
        cache.clear()
        assertNull(cache[key("4")])
    }
}
