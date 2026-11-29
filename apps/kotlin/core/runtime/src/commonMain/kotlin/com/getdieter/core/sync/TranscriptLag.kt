package com.getdieter.core.sync

import com.getdieter.api.v1.Conversation
import kotlin.time.Duration
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

/**
 * Whether an open transcript watch has stalled behind the account view. The owner's activity and
 * the card's response revision stream on their own, so while an agent works either side arrives
 * first for a moment. The watch has [grace] to reach each revision it was behind; reaching it
 * starts the count again at the newest, so a watch that keeps up is never stalled however often the
 * account view leads. [onStalled] runs when the grace runs out. Confined to [scope]'s dispatcher.
 */
class TranscriptLag(
    private val scope: CoroutineScope,
    private val grace: Duration,
    private val onStalled: () -> Unit,
) {
    private class Target(val revision: Conversation) {
        var expired = false
    }

    private var target: Target? = null
    private var timer: Job? = null

    /** The watch has not reached a revision of the account view within the grace period. */
    val stalled: Boolean
        get() = target?.expired == true

    /**
     * [transcript] is what the watch delivered; [observed] are the account view's revisions of it.
     */
    fun update(transcript: Conversation?, observed: List<Conversation>) {
        val ahead =
            observed
                .filter { transcript == null || TranscriptFreshness.compare(it, transcript) > 0 }
                .maxWithOrNull(TranscriptFreshness::compare)
        if (ahead == null) {
            target = null
            timer?.cancel()
            return
        }
        val held = target
        if (
            held != null &&
                (transcript == null || TranscriptFreshness.compare(transcript, held.revision) < 0)
        )
            return
        val next = Target(Conversation(last_seq = ahead.last_seq, updated_at = ahead.updated_at))
        target = next
        timer?.cancel()
        timer = scope.launch {
            delay(grace)
            if (target === next) {
                next.expired = true
                onStalled()
            }
        }
    }
}
