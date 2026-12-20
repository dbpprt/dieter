package com.getdieter.core.runtime

import com.squareup.wire.GrpcException
import com.squareup.wire.GrpcStatus
import kotlin.test.Test
import kotlin.test.assertEquals

class FailuresTest {
    @Test
    fun daemonMessagesArriveDecoded() {
        // As Wire hands over a grpc-message the daemon percent-encoded.
        val error =
            GrpcException(
                GrpcStatus.FAILED_PRECONDITION,
                "the chosen Claude account isn't known on this machine; choose another in Settings %E2%80%BA Providers",
            )

        assertEquals(
            "The chosen Claude account isn't known on this machine; choose another in Settings › Providers",
            Failures.message(error),
        )
        assertEquals(
            "gRPC INTERNAL: 100% sure",
            Failures.message(GrpcException(GrpcStatus.INTERNAL, "100%25 sure")),
        )
    }

    @Test
    fun decodedOrMalformedMessagesStayAsTheyAre() {
        // grpc-swift has already decoded its messages.
        assertEquals("Settings › Providers", Failures.percentDecoded("Settings › Providers"))
        assertEquals("disk 95% full", Failures.percentDecoded("disk 95% full"))
        assertEquals("trailing %", Failures.percentDecoded("trailing %"))
        assertEquals("half %E2%80", Failures.percentDecoded("half %E2%80"))
        assertEquals("emoji 🚀 %41", Failures.percentDecoded("emoji 🚀 %2541"))
    }
}
