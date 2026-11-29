package com.getdieter.core.conversation

import com.getdieter.api.v1.Conversation
import com.getdieter.api.v1.ConversationKept
import com.getdieter.api.v1.ConversationSnapshot
import com.getdieter.api.v1.ConversationUpdate
import com.getdieter.api.v1.MessagePart
import com.getdieter.api.v1.QueuedMessage
import com.getdieter.api.v1.Subagent
import com.getdieter.api.v1.TaskPlan
import com.getdieter.api.v1.UiMessage
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertNull
import kotlin.test.assertSame
import kotlin.test.assertTrue

class ConversationStreamTest {
    private val retention = TranscriptRetention()

    private fun tool(index: Int, state: String = "output-available") =
        MessagePart(type = "dynamic-tool", tool_call_id = "t$index", state = state)

    private val reply =
        UiMessage(
            id = "r",
            role = "assistant",
            parts = (0 until 5).map { tool(it) } + tool(5, "input-available"),
        )
    private val user =
        UiMessage(
            id = "u",
            role = "user",
            parts = listOf(MessagePart(type = "text", text = "Work")),
        )
    private val snapshot =
        ConversationSnapshot(
            conversation =
                Conversation(
                    card_id = "c",
                    last_seq = 1,
                    updated_at = "2026-11-29T10:00:01Z",
                    messages = listOf(user, reply),
                    subagents = listOf(Subagent(id = "s", status = "running")),
                    task_plans = listOf(TaskPlan(id = "p")),
                )
        )

    /** The daemon's next frame after [snapshot]: one more tool call, lists unchanged. */
    private val grown =
        ConversationUpdate(
            last_seq = 2,
            updated_at = "2026-11-29T10:00:02Z",
            changed_messages =
                listOf(
                    UiMessage(
                        id = "r",
                        role = "assistant",
                        parts = listOf(tool(5), tool(6, "input-available")),
                        parts_offset = 5,
                    )
                ),
            kept =
                ConversationKept(
                    subagents = true,
                    task_plans = true,
                    queue = true,
                    base_seq = 1,
                    base_updated_at = "2026-11-29T10:00:01Z",
                ),
        )

    @Test
    fun compactDeltasExpandFromTheStreamsPreviousFrame() {
        val stream = ConversationStream(null)
        val started =
            ConversationReducer.apply(
                TranscriptState(),
                stream.expand(ConversationUpdate(snapshot = snapshot)),
                retention,
            )
        val full = stream.expand(grown)
        assertNull(full.kept)
        assertEquals(
            reply.parts.take(5) + tool(5) + tool(6, "input-available"),
            full.changed_messages.single().parts,
        )
        assertEquals(0, full.changed_messages.single().parts_offset)
        assertSame(snapshot.conversation!!.subagents, full.subagents)

        val conversation = ConversationReducer.apply(started, full, retention).conversation!!
        assertEquals(listOf("u", "r"), conversation.messages.map { it.id })
        assertEquals(7, conversation.messages[1].parts.size)
        assertEquals(listOf("s"), conversation.subagents.map { it.id })
        assertEquals(listOf("p"), conversation.task_plans.map { it.id })

        // Lists not marked kept are the delta's, even when empty; the next base is this frame.
        val cleared =
            stream.expand(
                ConversationUpdate(
                    last_seq = 3,
                    kept = ConversationKept(base_seq = 2, base_updated_at = "2026-11-29T10:00:02Z"),
                )
            )
        assertTrue(cleared.subagents.isEmpty())
    }

    @Test
    fun aUnaryReadAheadOfTheWatchNeverBreaksItsStream() {
        val stream = ConversationStream(null)
        var transcript =
            ConversationReducer.apply(
                TranscriptState(),
                stream.expand(ConversationUpdate(snapshot = snapshot)),
                retention,
            )
        // A hedged read moved the transcript past the watch's last frame, with a queued follow-up
        // that the agent takes before the watch's next frame.
        transcript =
            ConversationReducer.applySnapshot(
                transcript,
                snapshot.copy(
                    conversation =
                        snapshot.conversation!!.copy(
                            last_seq = 2,
                            updated_at = "2026-11-29T10:00:02Z",
                            queue = listOf(QueuedMessage(id = "q")),
                        )
                ),
                retention,
            )
        val next =
            ConversationReducer.apply(
                transcript,
                stream.expand(grown.copy(last_seq = 3, updated_at = "2026-11-29T10:00:03Z")),
                retention,
            )
        // The stream's own previous frame had no queue, and the daemon kept it: the follow-up is
        // gone, and the transcript follows the stream again without a new snapshot.
        assertTrue(next.conversation!!.queue.isEmpty())
        assertEquals(3, next.lastSeq)
        assertEquals(7, next.conversation!!.messages[1].parts.size)
    }

    @Test
    fun aResumedStreamBuildsOnTheTranscriptItAcknowledges() {
        val cached = snapshot.conversation!!
        val stream = ConversationStream(cached)
        // The daemon acknowledges the resume with a full delta at the same revision.
        stream.expand(
            ConversationUpdate(
                last_seq = 1,
                updated_at = "2026-11-29T10:00:01Z",
                subagents = cached.subagents,
                task_plans = cached.task_plans,
            )
        )
        assertEquals(7, stream.expand(grown).changed_messages.single().parts.size)
    }

    @Test
    fun whatTheStreamCannotCompleteNeedsASnapshot() {
        // A delta before any frame of this stream.
        assertFailsWith<ConversationReducer.MissingSnapshot> {
            ConversationStream(null).expand(grown)
        }
        // A delta relative to another frame than the stream's last.
        assertFailsWith<ConversationReducer.MissingSnapshot> {
            ConversationStream(snapshot.conversation)
                .expand(grown.copy(kept = grown.kept!!.copy(base_seq = 7)))
        }
        // Parts the stream never held.
        assertFailsWith<ConversationReducer.MissingSnapshot> {
            ConversationStream(snapshot.conversation)
                .expand(
                    grown.copy(
                        changed_messages =
                            listOf(UiMessage(id = "r", parts = listOf(tool(9)), parts_offset = 9))
                    )
                )
        }
        assertFailsWith<ConversationReducer.MissingSnapshot> {
            ConversationStream(snapshot.conversation)
                .expand(
                    grown.copy(
                        changed_messages =
                            listOf(
                                UiMessage(id = "gone", parts = listOf(tool(1)), parts_offset = 1)
                            )
                    )
                )
        }
    }
}
