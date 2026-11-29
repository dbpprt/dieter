package com.getdieter.core.sync

import com.getdieter.api.v1.Conversation
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertTrue
import kotlin.time.Duration.Companion.milliseconds
import kotlin.time.Duration.Companion.seconds
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest

class TranscriptLagTest {
    private fun at(seq: Long) = Conversation(last_seq = seq, updated_at = "2026-11-29T10:00:00Z")

    @Test
    fun aWatchThatKeepsUpWithAnAgentIsNeverStalled() = runTest {
        var stalls = 0
        val lag = TranscriptLag(backgroundScope, 2.seconds) { stalls++ }
        // While an agent works the activity arrives first every few hundred milliseconds, and the
        // watch delivers the same revision a moment later: the account view always leads somewhat.
        var transcript = at(1)
        for (seq in 2L..60L) {
            lag.update(transcript, listOf(at(seq)))
            advanceTimeBy(150.milliseconds)
            transcript = at(seq - 1 + (seq % 2))
            lag.update(transcript, listOf(at(seq)))
            advanceTimeBy(100.milliseconds)
            assertFalse(lag.stalled, "stalled at $seq")
        }
        assertEquals(0, stalls)
    }

    @Test
    fun aWatchThatStopsDeliveringStallsAfterTheGrace() = runTest {
        var stalls = 0
        val lag = TranscriptLag(backgroundScope, 2.seconds) { stalls++ }
        lag.update(at(5), listOf(at(6)))
        advanceTimeBy(1.seconds)
        // Newer activity keeps arriving, but the watch never reaches the first one it was behind.
        lag.update(at(5), listOf(at(7)))
        advanceTimeBy(900.milliseconds)
        assertFalse(lag.stalled)
        advanceTimeBy(200.milliseconds)
        runCurrent()
        assertTrue(lag.stalled)
        assertEquals(1, stalls)
        // Caught up: no longer stalled, and nothing left to wait for.
        lag.update(at(7), listOf(at(7)))
        assertFalse(lag.stalled)
        advanceTimeBy(5.seconds)
        assertEquals(1, stalls)
    }

    @Test
    fun aResponseRevisionWithoutATimeCountsByItsSequence() = runTest {
        val lag = TranscriptLag(backgroundScope, 1.seconds) {}
        lag.update(null, listOf(Conversation(last_seq = 3)))
        advanceTimeBy(1.1.seconds)
        assertTrue(lag.stalled)
        // The transcript at that sequence reaches it whatever its time.
        lag.update(at(3), listOf(Conversation(last_seq = 3)))
        assertFalse(lag.stalled)
    }
}
