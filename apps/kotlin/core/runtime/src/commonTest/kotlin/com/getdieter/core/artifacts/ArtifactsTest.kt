package com.getdieter.core.artifacts

import com.getdieter.api.v1.Card
import com.getdieter.api.v1.CardDetail
import com.getdieter.api.v1.ContentPresentation
import com.getdieter.api.v1.Conversation
import com.getdieter.api.v1.ConversationSnapshot
import com.getdieter.api.v1.FileDocument
import com.getdieter.api.v1.MessagePart
import com.getdieter.api.v1.UiMessage
import com.getdieter.client.v1.ArtifactKind as ClientArtifactKind
import com.getdieter.core.client.Deltas
import com.getdieter.core.client.conversationSlice
import com.getdieter.core.conversation.ConversationView
import com.getdieter.core.outbox.OutboxView
import com.getdieter.core.presentation.ConversationPresenter
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertTrue

class ArtifactsTest {
    private var sequence = 0

    private fun file(
        path: String,
        revision: String,
        message: String = "a",
        title: String = "",
        mime: String = "",
        size: Long = 4300,
        version: Int = 1,
    ) =
        ContentPresentation(
            id = "presentation_${++sequence}",
            path = path,
            title = title,
            message_id = message,
            created_at = "2026-12-25T10:00:0${sequence}Z",
            revision = revision,
            size = size,
            mime_type = mime,
            version = version,
        )

    private fun tool(name: String) =
        MessagePart(type = "dynamic-tool", tool_name = name, state = "output-available")

    private fun text(value: String) = MessagePart(type = "text", text = value)

    private fun slice(messages: List<UiMessage>, presentations: List<ContentPresentation>) =
        ConversationView(
                cardId = "c",
                daemonId = "d",
                presented =
                    ConversationSnapshot(
                        detail = CardDetail(card = Card(id = "c")),
                        conversation =
                            Conversation(messages = messages, presentations = presentations),
                    ),
                loading = false,
            )
            .let { conversationSlice(it, ConversationPresenter.present(it, OutboxView(), null)) }

    @Test
    fun presentingUnchangedContentAgainAddsNoVersion() {
        val artifacts =
            Artifacts.of(
                listOf(
                    file("report.md", "r1"),
                    file("chart.png", "c1"),
                    file("report.md", "r1", title = "Report"),
                    file("report.md", "r2", version = 2),
                )
            )
        assertEquals(listOf("file:report.md", "file:chart.png"), artifacts.map { it.id })
        val report = artifacts.first()
        assertEquals(listOf("r1", "r2"), report.versions.map { it.latest.revision })
        assertEquals("Report", report.version(1)?.latest?.title)
        assertEquals(2, report.latest.number)
    }

    @Test
    fun versionsKeepTheirNumbersWhenOlderOnesAreDropped() {
        val report =
            Artifacts.of(
                    listOf(
                        file("report.md", "r3", version = 3),
                        file("report.md", "r4", version = 4),
                    )
                )
                .single()
        assertEquals(listOf(3, 4), report.versions.map { it.number })
        assertEquals("r3", report.version(3)?.latest?.revision)
        // The last one left still says which it is.
        val last = Artifacts.of(listOf(file("report.md", "r4", version = 4))).single()
        assertEquals("Version 4", Artifacts.versionLabel(ArtifactRef(last, last.latest)))
    }

    @Test
    fun kindsFollowTheNameAndThenTheContent() {
        fun kind(path: String, mime: String = "", binary: Boolean? = null) =
            Artifacts.kind(path, mime, binary)
        assertEquals(ArtifactKind.MARKDOWN, kind("docs/plan.md", "text/markdown; charset=utf-8"))
        assertEquals(ArtifactKind.HTML, kind("out/Report.HTML", "text/html"))
        assertEquals(ArtifactKind.SVG, kind("logo.svg", "image/svg+xml"))
        assertEquals(ArtifactKind.IMAGE, kind("shot.png", "image/png", binary = true))
        assertEquals(ArtifactKind.PDF, kind("paper.pdf", "application/pdf"))
        assertEquals(ArtifactKind.CODE, kind("main.go"))
        assertEquals(ArtifactKind.CODE, kind("data.json", "application/json"))
        assertEquals(ArtifactKind.TEXT, kind("LICENSE"))
        assertEquals(ArtifactKind.FILE, kind("build.zip", "application/zip"))
        // Content decides once it is known: a binary file never opens as a page or as text.
        assertEquals(ArtifactKind.FILE, kind("page.html", "text/html", binary = true))
        assertEquals(ArtifactKind.FILE, kind("LICENSE", binary = true))
    }

    @Test
    fun subtitlesNameTheFileOnlyBesideAnotherTitle() {
        assertEquals("Markdown · 4.2 KB", Artifacts.subtitle(file("a/report.md", "r")))
        assertEquals(
            "report.md · Markdown · 4.2 KB",
            Artifacts.subtitle(file("a/report.md", "r", title = "Q3 report")),
        )
        assertEquals("ZIP file", Artifacts.kindLabel(ArtifactKind.FILE, "x/build.zip"))
        val page = ContentPresentation(url = "https://www.example.com:8443/a?b", title = "Preview")
        assertEquals("example.com:8443 · Link", Artifacts.subtitle(page))
        assertEquals("Link", Artifacts.subtitle(page.copy(title = "")))
    }

    @Test
    fun loopbackPagesBelongToTheirMachine() {
        for (url in
            listOf(
                "http://localhost:3000/",
                "http://127.0.0.1:8080",
                "http://[::1]:5173/app",
                "http://0.0.0.0:80",
                "http://app.localhost:3000",
            )) assertTrue(Artifacts.machineOnly(url), url)
        for (url in
            listOf(
                "https://example.com",
                "https://localhost.example.com/",
                "http://10.0.0.4",
            )) assertFalse(Artifacts.machineOnly(url), url)
    }

    @Test
    fun cardsFollowTheRowOfTheirMessageWithoutChangingTheRows() {
        val messages =
            listOf(
                UiMessage(id = "u", role = "user", parts = listOf(text("Write the report"))),
                UiMessage(id = "a", role = "assistant", parts = listOf(tool("present_content"))),
                UiMessage(id = "b", role = "assistant", parts = listOf(tool("bash"))),
                UiMessage(id = "e", role = "assistant", parts = emptyList()),
                UiMessage(id = "f", role = "assistant", parts = listOf(text("Done"))),
            )
        val presentations =
            listOf(
                file("early.md", "x", message = ""),
                file("report.md", "r1", message = "a"),
                file("report.md", "r2", message = "a", version = 2),
                file("old.md", "o", message = "not-loaded"),
                file("chart.png", "c", message = "e"),
                file("report.md", "r3", message = "f", title = "Final report", version = 3),
            )
        val before = slice(messages, emptyList())
        val after = slice(messages, presentations)
        assertEquals(
            before.timeline,
            after.timeline.map { it.copy(artifacts = emptyList()) },
            "results never change a row's kind or grouping",
        )
        val cards = after.timeline.associate { row -> row.id to row.artifacts }
        // Both tool-only messages fold into one row; an empty message has none of its own.
        assertEquals(
            listOf("file:report.md" to 2, "file:chart.png" to 1),
            cards.getValue("tools:a").map { it.artifact_id to it.version },
        )
        val card = cards.getValue("tools:a").first()
        assertEquals("Version 2", card.version_label)
        assertTrue(card.superseded)
        assertEquals(
            "Result: report.md, Markdown, 4.2 KB, Version 2, a newer version is available",
            card.accessibility_label,
        )
        assertEquals("Final report", cards.getValue("message:f").single().title)
        assertFalse(cards.getValue("message:f").single().superseded)
        assertEquals(listOf("file:early.md"), after.unattached_artifacts.map { it.artifact_id })
        assertEquals("file:report.md", after.artifacts.first().id)
        assertEquals(ClientArtifactKind.ARTIFACT_KIND_MARKDOWN, after.artifacts.first().kind)
        assertEquals(emptyList(), after.conversation?.presentations)

        val delta = Deltas.conversation(before, after)!!
        assertFalse(delta.artifacts_unchanged)
        assertEquals(after.artifacts, delta.artifacts)
        val quiet = Deltas.conversation(after, after.copy(syncing = true))!!
        assertTrue(quiet.artifacts_unchanged && quiet.artifacts.isEmpty())
    }

    @Test
    fun aDaemonWithoutHistoryStillShowsItsLatestResult() {
        val latest = ContentPresentation(id = "p", path = "report.md")
        assertEquals(
            listOf(latest),
            Artifacts.presentations(Conversation(presented_content = latest)),
        )
    }

    @Test
    fun aFileLeavesWithATypeOtherAppsUnderstand() {
        fun type(name: String, mime: String = "", binary: Boolean = false) =
            Artifacts.mimeType(FileDocument(name = name, mime_type = mime, binary = binary))
        assertEquals("text/html", type("page.html"))
        assertEquals("text/html", type("page", "text/html; charset=utf-8"))
        assertEquals("text/plain", type("limiter.go"))
        assertEquals("application/octet-stream", type("core.bin", binary = true))
    }
}
