package com.getdieter.core.routing

import com.getdieter.core.api.DaemonApi
import java.lang.reflect.Proxy
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertSame
import kotlin.test.assertTrue
import kotlin.time.Duration
import kotlin.time.Duration.Companion.milliseconds
import kotlin.time.Duration.Companion.seconds
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.currentTime
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import okio.ByteString

class ControlRouteTest {
    private val api =
        Proxy.newProxyInstance(
            DaemonApi::class.java.classLoader,
            arrayOf(DaemonApi::class.java),
        ) { _, method, _ ->
            error("unexpected application call: ${method.name}")
        } as DaemonApi
    private val closed = mutableListOf<String>()

    private fun plane(name: String, kind: RouteKind = RouteKind.RELAY) =
        DataPlane("daemon", kind, api, Duration.ZERO, ByteString.EMPTY) { closed += name }

    @Test
    fun slowIceReusesTheSignalingRelayWithoutAnotherHandshake() = runTest {
        var attempts = 0
        val signaling = plane("signaling")
        val selected =
            raceControlRoute(
                1.seconds,
                {
                    attempts++
                    delay(650.milliseconds)
                    signaling
                },
            ) { relay ->
                assertSame(signaling, relay())
                awaitCancellation()
            }
        assertSame(signaling, selected)
        assertEquals(1, attempts)
        assertEquals(1000L, currentTime)
        assertEquals(emptyList(), closed)
        selected.close()
        assertEquals(listOf("signaling"), closed)
    }

    @Test
    fun fastWebRtcKeepsPriorityAndReleasesTheRelay() = runTest {
        val direct = plane("direct", RouteKind.WEBRTC_DIRECT)
        val selected =
            raceControlRoute(1.seconds, { plane("signaling") }) { relay ->
                relay()
                delay(200.milliseconds)
                direct
            }
        assertSame(direct, selected)
        assertEquals(200L, currentTime)
        assertEquals(listOf("signaling"), closed)
        selected.close()
    }

    @Test
    fun slowSignalingRelayCanStillWinAfterTheSecondHandshakeStarts() = runTest {
        var attempts = 0
        var fallbackStopped = false
        val signaling = plane("signaling")
        val selected =
            raceControlRoute(
                1.seconds,
                {
                    if (++attempts == 1) {
                        delay(1300.milliseconds)
                        signaling
                    } else {
                        try {
                            delay(1300.milliseconds)
                            plane("fallback")
                        } finally {
                            fallbackStopped = true
                        }
                    }
                },
            ) { relay ->
                relay()
                awaitCancellation()
            }
        assertSame(signaling, selected)
        assertEquals(1300L, currentTime)
        assertEquals(2, attempts)
        assertTrue(fallbackStopped)
        assertEquals(emptyList(), closed)
        selected.close()
    }

    @Test
    fun stalledRelayStillGetsAnIndependentFallback() = runTest {
        var attempts = 0
        val fallback = plane("fallback")
        val selected =
            raceControlRoute(
                1.seconds,
                {
                    if (++attempts == 1) awaitCancellation()
                    fallback
                },
            ) { relay ->
                relay()
                error("unexpected signaling")
            }
        assertSame(fallback, selected)
        assertEquals(2, attempts)
        assertEquals(1000L, currentTime)
        selected.close()
    }

    @Test
    fun failedSignalingDoesNotReturnABrokenConnection() = runTest {
        var attempts = 0
        val fallback = plane("fallback")
        val selected =
            raceControlRoute(
                1.seconds,
                {
                    if (++attempts == 1) plane("broken") else fallback
                },
            ) { relay ->
                relay()
                error("signaling failed")
            }
        assertSame(fallback, selected)
        assertEquals(listOf("broken"), closed)
        assertEquals(0L, currentTime)
        selected.close()
    }

    @Test
    fun cancellationClosesTheReadyRelayAndStopsTheOffer() = runTest {
        val job = launch {
            raceControlRoute(1.seconds, { plane("signaling") }) { awaitCancellation() }
        }
        runCurrent()
        job.cancelAndJoin()
        assertEquals(listOf("signaling"), closed)
    }

    @Test
    fun failureOfBothRoutesEndsSelection() = runTest {
        assertFailsWith<IllegalStateException> {
            raceControlRoute(1.seconds, { error("relay failed") }) { it() }
        }
    }
}
