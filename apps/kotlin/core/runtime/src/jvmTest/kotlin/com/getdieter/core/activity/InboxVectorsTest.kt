package com.getdieter.core.activity

import com.getdieter.api.v1.Card
import com.getdieter.core.client.activitySlice
import com.getdieter.core.navigation.NavigationLayout
import java.io.File
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertTrue
import kotlin.time.Duration.Companion.minutes
import kotlin.time.Instant
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okio.ByteString.Companion.encodeUtf8

/**
 * `tests/fixtures/inbox/vectors.json`, which `internal/inbox` (the CLI's Inbox) is tested with too:
 * the apps and `dieter inbox` show the same rows in the same order.
 */
class InboxVectorsTest {
    private val start = Instant.parse("2026-12-25T09:00:00Z")

    private fun JsonObject.text(key: String) = this[key]?.jsonPrimitive?.content.orEmpty()

    private fun JsonObject.number(key: String) = this[key]?.jsonPrimitive?.content?.toLong() ?: 0

    private fun JsonObject.time(key: String) =
        this[key]?.let { (start + it.jsonPrimitive.content.toInt().minutes).toString() }.orEmpty()

    private fun card(value: JsonObject): Card {
        val chat = value.text("scope") == "chat"
        return Card(
            id = value.text("id"),
            scope = if (chat) "chat" else "board",
            board_id = if (chat) "" else "b",
            project_id = value.text("project"),
            lane = value.text("lane"),
            runtime = value.text("runtime"),
            label_ids = value["labels"]?.jsonArray?.map { it.jsonPrimitive.content }.orEmpty(),
            last_activity_at = value.time("activity"),
            runtime_updated_at = value.time("updated"),
            initial_prompt_sent_at = value.time("sent"),
            response_seq = value.number("response"),
            seen_response_seq = value.number("seen"),
            archived = value.text("archived") == "true",
        )
    }

    @Test
    fun theInboxMatchesTheVectorsSharedWithTheCli() {
        val file =
            File(
                checkNotNull(System.getProperty("dieter.repository")),
                "tests/fixtures/inbox/vectors.json",
            )
        val cases = Json.parseToJsonElement(file.readText()).jsonObject.getValue("cases").jsonArray
        assertTrue(cases.isNotEmpty())
        for (case in cases.map(JsonElement::jsonObject)) {
            val name = case.text("name")
            val layout =
                NavigationLayout(
                    case.getValue("settings").jsonObject.mapValues {
                        it.value.toString().encodeUtf8()
                    }
                )
            val cards = case.getValue("cards").jsonArray.map { card(it.jsonObject) }
            val feed =
                InboxFilter(layout.inboxRules())
                    .apply(Activity.project(cards, emptyMap(), emptyList(), emptyList()))
            val pins = layout.inboxPins()
            val rows = activitySlice(feed.items, start, pins, feed.hidden)
            assertEquals(
                case.getValue("rows").jsonArray.map { row ->
                    val cells = row.jsonArray.map { it.jsonPrimitive.content }
                    listOf(cells[0], cells[1], cells[2], (cells.size > 3).toString())
                },
                rows.rows.map {
                    listOf(
                        it.card?.id.orEmpty(),
                        it.kind.lowercase(),
                        InboxSection.of(it.section).name.lowercase().replace('_', '-'),
                        it.pinned.toString(),
                    )
                },
                name,
            )
            val counts = InboxStatus.counts(rows.rows)
            val expected = case.getValue("counts").jsonObject
            assertEquals(
                listOf("needsYou", "running", "pinned", "review", "total").map {
                    expected.number(it)
                },
                listOf(
                        InboxStatus.NEEDS_YOU,
                        InboxStatus.RUNNING,
                        InboxStatus.PINNED,
                        InboxStatus.REVIEW,
                        InboxStatus.ALL,
                    )
                    .map { counts.getValue(it).toLong() },
                name,
            )
            assertEquals(case.number("hidden"), rows.summary?.hidden?.toLong(), name)
            assertEquals(case.text("headline"), rows.summary?.headline, name)
        }
    }
}
