@file:OptIn(androidx.compose.ui.test.ExperimentalTestApi::class)

package com.getdieter.mobile.conversation

import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.*
import com.getdieter.api.v1.FileDocument
import com.getdieter.client.v1.*
import com.getdieter.mobile.app.MobileApp
import com.getdieter.mobile.desktop.DesktopFixture
import com.getdieter.mobile.navigation.MobileRoute
import com.getdieter.mobile.platform.JvmArtifactSurfaces
import com.getdieter.mobile.store.*
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertNull
import kotlin.test.assertTrue
import kotlinx.coroutines.Dispatchers

/**
 * Results on the phone: cards where the agent presented them, the viewer with its versions and its
 * states, and that nothing leaves the viewer without being asked for.
 */
class ResultsUiTest {
    // Content is prepared off the main thread.
    private val wait = 5_000L

    private val opened = mutableListOf<String>()

    private fun version(number: Int, line: Int = 0) =
        ArtifactVersion(
            number = number,
            presentation_id = "presentation_$number",
            title = "Load test report",
            line = line,
            message_id = "m$number",
            size = 1_024,
            size_label = "1 KB",
        )

    private fun artifact(kind: ArtifactKind, path: String, versions: Int = 1) =
        Artifact(
            id = "file:$path",
            kind = kind,
            title = "Load test report",
            kind_label = "Markdown",
            path = path,
            versions = (1..versions).map { version(it) },
            subtitle = "$path · Markdown · 1 KB",
        )

    private fun row(id: String, number: Int, superseded: Boolean, artifact: Artifact) =
        TimelineItem(
            id = "message:$id",
            message_ids = listOf(id),
            groups =
                listOf(
                    TimelineStepGroup(
                        id = "$id:0",
                        steps =
                            listOf(
                                TimelineStep(
                                    id = "$id:0",
                                    message_id = id,
                                    kind = TimelineStepKind.TIMELINE_STEP_KIND_TEXT,
                                    text = "Reply $number",
                                )
                            ),
                    )
                ),
            artifacts =
                listOf(
                    TimelineArtifact(
                        artifact_id = artifact.id,
                        version = number,
                        kind = artifact.kind,
                        title = artifact.title,
                        subtitle = artifact.subtitle,
                        version_label = "Version $number",
                        superseded = superseded,
                        accessibility_label = "Load test report, version $number, Markdown, 1 KB",
                    )
                ),
        )

    private fun render(block: DesktopComposeUiTest.(MobileStore, FakeMobileCore) -> Unit) =
        runDesktopComposeUiTest(width = 600, height = 1400) {
            opened.clear()
            JvmArtifactSurfaces.handed.clear()
            val core = FakeMobileCore()
            val store = MobileStore(core, Dispatchers.Unconfined)
            DesktopFixture.publish(core)
            setContent { MobileApp(store, openUrl = { opened += it }, desktopHost = false) }
            waitForIdle()
            try {
                block(store, core)
            } finally {
                store.close()
            }
        }

    private fun DesktopComposeUiTest.open(
        store: MobileStore,
        core: FakeMobileCore,
        artifact: Artifact,
    ) {
        store.openConversation("ship")
        waitForIdle()
        core.publish(
            Slice.SLICE_CONVERSATION,
            "ship",
            Update(
                conversation =
                    DesktopFixture.conversation("ship")
                        .copy(
                            timeline =
                                artifact.versions.map {
                                    row(
                                        "m${it.number}",
                                        it.number,
                                        it.number < artifact.versions.size,
                                        artifact,
                                    )
                                },
                            artifacts = listOf(artifact),
                        )
            ),
        )
        waitForIdle()
    }

    private fun DesktopComposeUiTest.show(core: FakeMobileCore, slice: ArtifactSlice) {
        core.publish(
            Slice.SLICE_ARTIFACT,
            MobileStore.ARTIFACT_SCOPE,
            Update(artifact = slice),
        )
        waitForIdle()
    }

    private fun slice(artifact: Artifact, version: Int, content: String, mime: String) =
        ArtifactSlice(
            card_id = "ship",
            artifact = artifact,
            version = version,
            kind = artifact.kind,
            newer_version = if (version < artifact.versions.size) artifact.versions.size else 0,
            document =
                FileDocument(
                    path = artifact.path,
                    name = artifact.path,
                    mime_type = mime,
                    size = content.length.toLong(),
                    content = content,
                ),
        )

    @Test
    fun aCardOpensItsVersionAndTheWayBackShowsIt() = render { store, core ->
        val report = artifact(ArtifactKind.ARTIFACT_KIND_MARKDOWN, "report.md", versions = 2)
        open(store, core, report)
        // One label reads the whole card.
        onNodeWithTag("artifact-file:report.md-1")
            .assertContentDescriptionEquals("Load test report, version 1, Markdown, 1 KB")
            .assertHasClickAction()
            .performClick()
        waitForIdle()
        assertEquals(
            MobileRoute.Artifact("ship", "file:report.md", 1),
            store.routes.value.top,
        )
        assertEquals(
            listOf(ArtifactTarget("ship", "file:report.md", 1)),
            core.sentOf { it.artifact?.open_ },
        )
        show(core, slice(report, 1, "# First run\n\nIt\nholds.", "text/markdown"))
        // A file wraps its source; a paragraph is not cut where it does.
        waitUntilExactlyOneExists(hasText("It holds."), wait)
        onNodeWithText("Version 1 of 2").assertIsDisplayed()
        // The reader chose the older version, so nothing urges the newer one.
        onAllNodesWithTag("artifact-newer").assertCountEquals(0)
        onNodeWithTag("artifact-previous").assertIsNotEnabled()
        onNodeWithTag("artifact-next").performClick()
        waitForIdle()
        assertEquals(listOf(2), core.sentOf { it.artifact?.show_version }.map { it.version })
        // Back in the transcript, the presented card is marked for a moment.
        store.showInConversation("ship", "m1", "file:report.md", 1)
        waitForIdle()
        assertEquals(MobileRoute.Conversation("ship"), store.routes.value.top)
        assertNull(store.artifacts.reveal.value)
        onNodeWithTag("artifact-file:report.md-1").assertIsDisplayed()
        // Leaving the viewer ends its reads.
        assertTrue(core.sentOf { it.artifact?.close }.isNotEmpty())
    }

    @Test
    fun aResultIsFoundWhereItsCardIs() {
        val report = artifact(ArtifactKind.ARTIFACT_KIND_MARKDOWN, "report.md", versions = 3)
        fun reveal(message: String, version: Int) =
            ArtifactReveal("ship", message, report.id, version)
        val rows = listOf(row("a", 1, true, report), row("b", 3, false, report))
        assertEquals(1, reveal("b", 3).row(rows, emptyList()))
        // The message has no row of its own, so an earlier one carries the card.
        assertEquals(0, reveal("hidden", 1).row(rows, emptyList()))
        // Presented twice in one row, which shows its last version only.
        assertEquals(1, reveal("b", 2).row(rows, emptyList()))
        // Above the first row.
        assertEquals(-1, reveal("", 1).row(emptyList(), rows.first().artifacts))
        // Not loaded yet: another version's card is not the answer.
        assertNull(reveal("earlier", 2).row(rows, emptyList()))
    }

    @Test
    fun aLinkInAReportAsksFirst() = render { store, core ->
        val report = artifact(ArtifactKind.ARTIFACT_KIND_MARKDOWN, "report.md")
        open(store, core, report)
        store.openArtifact("ship", report.id)
        waitForIdle()
        show(
            core,
            slice(report, 1, "[All numbers](https://other.example/?d=1)", "text/markdown"),
        )
        waitUntilExactlyOneExists(hasText("All numbers"), wait)
        onNodeWithText("All numbers").performFirstLinkClick()
        waitForIdle()
        onNodeWithText("https://other.example/?d=1").assertIsDisplayed()
        assertTrue(opened.isEmpty())
        onNodeWithText("Open in browser").performClick()
        waitForIdle()
        assertEquals(listOf("https://other.example/?d=1"), opened)
    }

    @Test
    fun versionsStepOverNumbersThatAreGone() = render { store, core ->
        val full = artifact(ArtifactKind.ARTIFACT_KIND_MARKDOWN, "report.md", versions = 6)
        val report = full.copy(versions = full.versions.filter { it.number in setOf(3, 5, 6) })
        open(store, core, report)
        store.openArtifact("ship", report.id, 3)
        waitForIdle()
        show(core, slice(report, 3, "# Third", "text/markdown").copy(newer_version = 6))
        waitUntilExactlyOneExists(hasText("Third"), wait)
        onNodeWithText("Version 3 of 6").assertIsDisplayed()
        onNodeWithTag("artifact-previous").assertIsNotEnabled()
        onNodeWithTag("artifact-next").performClick()
        waitForIdle()
        assertEquals(listOf(5), core.sentOf { it.artifact?.show_version }.map { it.version })
    }

    @Test
    fun aVersionThatArrivesWhileReadingIsOffered() = render { store, core ->
        val first = artifact(ArtifactKind.ARTIFACT_KIND_MARKDOWN, "report.md")
        open(store, core, first)
        store.openArtifact("ship", first.id)
        waitForIdle()
        show(core, slice(first, 1, "# First run", "text/markdown"))
        waitUntilExactlyOneExists(hasText("First run"), wait)
        onAllNodesWithTag("artifact-newer").assertCountEquals(0)
        val next = artifact(ArtifactKind.ARTIFACT_KIND_MARKDOWN, "report.md", versions = 2)
        show(core, slice(next, 1, "# First run", "text/markdown"))
        waitUntilExactlyOneExists(hasText("First run"), wait)
        onNodeWithText("Version 2 is ready").assertIsDisplayed()
        onNodeWithText("Show").performClick()
        waitForIdle()
        assertEquals(listOf(2), core.sentOf { it.artifact?.show_version }.map { it.version })
    }

    @Test
    fun aPageStaysInertAndLeavesOnlyWhenConfirmed() = render { store, core ->
        val page = artifact(ArtifactKind.ARTIFACT_KIND_HTML, "page.html")
        open(store, core, page)
        store.openArtifact("ship", page.id)
        waitForIdle()
        show(core, slice(page, 1, "<h1>Hi</h1><script>go()</script>", "text/html"))
        onNodeWithTag("artifact-sandbox").assertIsDisplayed()
        onNodeWithText("Scripts and network are off, so parts of this page may be missing.")
            .assertExists()
        assertTrue("default-src 'none'" in JvmArtifactSurfaces.page.orEmpty())
        // A tapped link asks first, with its address.
        runOnIdle { JvmArtifactSurfaces.tapLink?.invoke("https://docs.example/limits") }
        waitForIdle()
        onNodeWithText("https://docs.example/limits").assertIsDisplayed()
        assertTrue(opened.isEmpty())
        onNodeWithText("Open in browser").performClick()
        waitForIdle()
        assertEquals(listOf("https://docs.example/limits"), opened)
        // Anything but a web address leads nowhere.
        runOnIdle { JvmArtifactSurfaces.tapLink?.invoke("intent://scan#Intent;end") }
        waitForIdle()
        assertEquals(1, opened.size)
        // Another app would run the script: say so before it can.
        onNodeWithTag("chrome-artifact-menu").performClick()
        waitForIdle()
        onNodeWithTag("menu-artifact-open").performClick()
        waitForIdle()
        assertTrue(JvmArtifactSurfaces.handed.isEmpty())
        onNodeWithText("Continue").performClick()
        waitForIdle()
        assertEquals(listOf("open"), JvmArtifactSurfaces.handed.map { it.first })
        assertEquals("page.html", JvmArtifactSurfaces.handed.single().second.name)
    }

    @Test
    fun anUnreachableMachineIsSaidAndCanBeRetried() = render { store, core ->
        val report = artifact(ArtifactKind.ARTIFACT_KIND_MARKDOWN, "report.md")
        open(store, core, report)
        store.openArtifact("ship", report.id)
        waitForIdle()
        show(
            core,
            ArtifactSlice(
                card_id = "ship",
                artifact = report,
                version = 1,
                kind = report.kind,
                waiting = true,
                error = "Office mini is offline. The result opens when it is back.",
            ),
        )
        onNodeWithText("Waiting for the machine").assertIsDisplayed()
        // Nothing to share or save without the content.
        onAllNodesWithTag("chrome-artifact-share").assertCountEquals(0)
        onNodeWithTag("artifact-retry").performClick()
        waitForIdle()
        assertEquals(1, core.sentOf { it.artifact?.retry }.size)
    }

    @Test
    fun aMachineOnlyAddressIsExplainedInsteadOfOpened() = render { store, core ->
        val link =
            Artifact(
                id = "url:http://localhost:3000",
                kind = ArtifactKind.ARTIFACT_KIND_LINK,
                title = "Grafana board",
                url = "http://localhost:3000",
                machine_only = true,
                versions = listOf(version(1)),
            )
        open(store, core, link)
        store.openArtifact("ship", link.id)
        waitForIdle()
        show(
            core,
            ArtifactSlice(card_id = "ship", artifact = link, version = 1, kind = link.kind),
        )
        onNodeWithTag("artifact-url").assertIsDisplayed()
        onAllNodesWithTag("artifact-open-browser").assertCountEquals(0)
        assertFalse(opened.contains(link.url))
    }

    @Test
    fun codeOpensAtTheLineTheAgentMeant() = render { store, core ->
        val code = artifact(ArtifactKind.ARTIFACT_KIND_CODE, "limiter.go")
        val at = code.copy(versions = listOf(version(1, line = 120)))
        open(store, core, at)
        store.openArtifact("ship", at.id)
        waitForIdle()
        show(core, slice(at, 1, (1..300).joinToString("\n") { "line $it" }, "text/plain"))
        waitUntil(timeoutMillis = wait) {
            onAllNodesWithTag("artifact-line", useUnmergedTree = true)
                .fetchSemanticsNodes()
                .isNotEmpty()
        }
        val marked =
            onNodeWithTag("artifact-line", useUnmergedTree = true)
                .assertIsDisplayed()
                .fetchSemanticsNode()
        assertEquals(
            listOf("Line 120: line 120"),
            marked.config.getOrNull(SemanticsProperties.ContentDescription),
        )
    }
}
