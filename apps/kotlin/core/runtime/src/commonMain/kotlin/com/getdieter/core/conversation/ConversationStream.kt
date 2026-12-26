package com.getdieter.core.conversation

import com.getdieter.api.v1.Conversation
import com.getdieter.api.v1.ConversationUpdate

/**
 * What one `WatchConversation` stream has delivered: the daemon's previous frame, which its compact
 * deltas are relative to. [expand] turns each into a full delta for [ConversationReducer], so a
 * unary read that moved the transcript elsewhere never invalidates the stream. A daemon that sends
 * full deltas passes through unchanged.
 *
 * [base] is where the stream starts: none for a snapshot, else the transcript a resumed stream
 * acknowledges (`after_seq` equal to the daemon's revision).
 */
internal class ConversationStream(private var base: Conversation?) {
    /** [update] whole; throws [ConversationReducer.MissingSnapshot] when it cannot be. */
    fun expand(update: ConversationUpdate): ConversationUpdate {
        update.snapshot?.let { snapshot ->
            base = snapshot.conversation ?: Conversation()
            return update
        }
        val current = base ?: throw ConversationReducer.MissingSnapshot()
        val kept = update.kept
        if (
            kept != null &&
                (kept.base_seq != current.last_seq || kept.base_updated_at != current.updated_at)
        )
            throw ConversationReducer.MissingSnapshot()
        val held = current.messages.associateBy { it.id }
        val changed =
            update.changed_messages.map { message ->
                val offset = message.parts_offset
                if (offset <= 0) return@map message
                val earlier =
                    held[message.id]?.parts?.takeIf { it.size >= offset }
                        ?: throw ConversationReducer.MissingSnapshot()
                message.copy(parts = earlier.subList(0, offset) + message.parts, parts_offset = 0)
            }
        val full =
            update.copy(
                changed_messages = changed,
                pending_tools =
                    if (kept?.pending_tools == true) current.pending_tools
                    else update.pending_tools,
                queue = if (kept?.queue == true) current.queue else update.queue,
                subagents = if (kept?.subagents == true) current.subagents else update.subagents,
                task_plans =
                    if (kept?.task_plans == true) current.task_plans else update.task_plans,
                draft_attachments =
                    if (kept?.draft_attachments == true) current.draft_attachments
                    else update.draft_attachments,
                presented_content =
                    when {
                        kept == null -> update.presented_content ?: current.presented_content
                        kept.presented_content -> current.presented_content
                        else -> update.presented_content
                    },
                presentations =
                    if (kept?.presentations == true) current.presentations
                    else update.presentations,
                kept = null,
            )
        val removed = full.removed_message_ids.toSet()
        val messages = current.messages.filterNot { it.id in removed }.toMutableList()
        for (message in changed) {
            val index = messages.indexOfFirst { it.id == message.id }
            if (index >= 0) messages[index] = message else messages += message
        }
        base =
            current.copy(
                messages = messages,
                status = full.status.ifEmpty { current.status },
                pending_tools = full.pending_tools,
                queue = full.queue,
                last_seq = full.last_seq,
                updated_at = full.updated_at,
                subagents = full.subagents,
                task_plans = full.task_plans,
                draft_attachments = full.draft_attachments,
                presented_content = full.presented_content,
                presentations = full.presentations,
                provider_status = full.provider_status,
            )
        return full
    }
}
