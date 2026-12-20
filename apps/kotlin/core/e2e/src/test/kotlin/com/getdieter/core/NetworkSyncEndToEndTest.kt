package com.getdieter.core

import com.getdieter.api.v1.CreateConversationRequest
import com.getdieter.core.connection.SyncState
import com.getdieter.core.platform.OkHttpRpcTransport
import com.getdieter.core.platform.SoftwareDeviceKeys
import com.getdieter.core.testing.EndToEnd
import com.getdieter.core.testing.IsolatedGateway
import com.getdieter.core.testing.await
import com.getdieter.core.testing.jvmTestPlatform
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger
import kotlin.test.AfterTest
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.time.Duration.Companion.seconds
import kotlinx.coroutines.delay
import okhttp3.OkHttpClient

/** The phone's Wire/OkHttp stack over the real TLS-in-relay connection. */
class NetworkSyncEndToEndTest : EndToEnd() {
    @AfterTest fun tearDown() = tearDownRuntimes()

    private class Reads {
        val encoding = ConcurrentHashMap<String, String>()
        val fallbackReads = AtomicInteger()

        fun platform(acceptGzip: Boolean) =
            jvmTestPlatform().let { platform ->
                val keys = platform.deviceKeys as SoftwareDeviceKeys
                val http =
                    OkHttpClient.Builder()
                        .addNetworkInterceptor { chain ->
                            val request = chain.request()
                            val method = request.url.pathSegments.last()
                            if (method == "GetConversation") fallbackReads.incrementAndGet()
                            val outbound =
                                if (acceptGzip) request
                                else
                                    request
                                        .newBuilder()
                                        .removeHeader("grpc-accept-encoding")
                                        .build()
                            chain.proceed(outbound).also {
                                encoding[method] = it.header("grpc-encoding") ?: "identity"
                            }
                        }
                        .build()
                jvmTestPlatform(deviceKeys = keys, transport = OkHttpRpcTransport(keys, http))
            }
    }

    private suspend fun create(fixture: IsolatedGateway, prompt: String): String {
        val actor = runtime(fixture)
        actor.awaitLoaded(fixture)
        return actor.onMachine(fixture.daemonId) {
            it.CreateCard()
                .execute(
                    CreateConversationRequest(
                        project_id = fixture.projectId,
                        board_id = fixture.boardId,
                        title = "Network test",
                        prompt = prompt,
                        lane = "todo",
                        workspace_mode = "project",
                        defer_start = true,
                    )
                )
                .id
        }
    }

    @Test
    fun fullSyncAndCardOpenNegotiateGzipAndKeepTheSameData() = e2e {
        val fixture = fixture()
        val prompt = "Read the workspace and report changes. ".repeat(600).trimEnd()
        val cardId = create(fixture, prompt)
        for (gzip in listOf(true, false)) {
            val reads = Reads()
            val runtime = runtime(fixture, platform = reads.platform(gzip))
            runtime.awaitSync(fixture.daemonId, SyncState.LIVE)
            assertEquals(prompt, runtime.awaitSynced(cardId).card(cardId)?.initial_prompt)
            val session = runtime.openConversation(cardId)
            val view = session.view.await { it.conversation != null && !it.syncing }
            assertEquals(prompt, view.card?.initial_prompt)
            val expected = if (gzip) "gzip" else "identity"
            assertEquals(expected, reads.encoding["WatchChanges"])
            assertEquals(expected, reads.encoding["WatchConversation"])
        }
    }

    @Test
    fun openingACachedCardWhileDisconnectedDoesNotQueueTwoReadsOnReconnect() = e2e {
        val fixture = fixture()
        val cardId = create(fixture, "Open on reconnect")
        val reads = Reads()
        val runtime =
            runtime(fixture, platform = reads.platform(true)) {
                it.copy(conversations = it.conversations.copy(hedgeDelay = 1.seconds))
            }
        runtime.awaitSynced(cardId)
        runtime.setActive(false)
        runtime.sessions.gateways.await { it == null }
        val session = runtime.openConversation(cardId)
        session.view.await { it.daemonId == fixture.daemonId }
        // Spend longer than the hedge delay without a route to the owner.
        delay(1.2.seconds)
        runtime.setActive(true)
        session.view.await { it.conversation != null && !it.syncing }
        assertEquals("gzip", reads.encoding["WatchConversation"])
        assertEquals(0, reads.fallbackReads.get())
    }
}
