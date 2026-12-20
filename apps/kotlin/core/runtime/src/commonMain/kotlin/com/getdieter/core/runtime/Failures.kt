package com.getdieter.core.runtime

import com.squareup.wire.GrpcException
import com.squareup.wire.GrpcStatus
import kotlin.coroutines.cancellation.CancellationException
import okio.IOException

/** How the core reacts to a failed call. One classification for every domain. */
enum class FailureKind {
    /** The transport or daemon may recover; retry with backoff. */
    TRANSIENT,

    /** Retrying the same request cannot succeed. */
    PERMANENT,

    /** The gateway session is gone; the user must sign in again. */
    UNAUTHENTICATED,

    /** The gateway rejected this client release. */
    UPDATE_REQUIRED,

    /** The daemon's disk is full; retry slowly. */
    OUT_OF_STORAGE,

    /** An optimistic concurrency check failed; reload and retry. */
    CONFLICT,

    /** The caller cancelled; never retried. */
    CANCELLED,
}

/** A core failure with a user-safe message. */
open class CoreException(val kind: FailureKind, message: String, cause: Throwable? = null) :
    Exception(message, cause)

object Failures {
    private val permanent =
        setOf(
            GrpcStatus.NOT_FOUND,
            GrpcStatus.INVALID_ARGUMENT,
            GrpcStatus.PERMISSION_DENIED,
            GrpcStatus.FAILED_PRECONDITION,
            GrpcStatus.ALREADY_EXISTS,
        )
    private val transient =
        setOf(
            GrpcStatus.CANCELLED,
            GrpcStatus.DEADLINE_EXCEEDED,
            GrpcStatus.UNAVAILABLE,
            GrpcStatus.UNKNOWN,
            GrpcStatus.INTERNAL,
            GrpcStatus.RESOURCE_EXHAUSTED,
        )
    private val storagePhrases =
        listOf(
            "insufficient free disk space",
            "no space left on device",
            "disk quota exceeded",
            "disc quota exceeded",
        )

    fun kind(error: Throwable): FailureKind =
        when (error) {
            is CoreException -> error.kind
            is CancellationException -> FailureKind.CANCELLED
            is GrpcException ->
                when {
                    isInsufficientStorage(detail(error)) -> FailureKind.OUT_OF_STORAGE
                    error.grpcStatus == GrpcStatus.UNAUTHENTICATED -> FailureKind.UNAUTHENTICATED
                    error.grpcStatus == GrpcStatus.ABORTED -> FailureKind.CONFLICT
                    error.grpcStatus == GrpcStatus.FAILED_PRECONDITION &&
                        isUpdateRequired(detail(error)) -> FailureKind.UPDATE_REQUIRED
                    error.grpcStatus in permanent -> FailureKind.PERMANENT
                    error.grpcStatus in transient -> FailureKind.TRANSIENT
                    else -> FailureKind.PERMANENT
                }
            // Socket, TLS, and stream failures below gRPC.
            is IOException -> FailureKind.TRANSIENT
            else -> error.cause?.let(::kind) ?: FailureKind.TRANSIENT
        }

    /** A failed read may be retried on a replacement transport. Mutations never are. */
    fun isRetryableRead(error: Throwable): Boolean = kind(error) == FailureKind.TRANSIENT

    /** A durable command must be dropped: retrying cannot succeed. */
    fun dropsCommand(error: Throwable): Boolean = kind(error) == FailureKind.PERMANENT

    fun isInsufficientStorage(message: String?): Boolean =
        message != null && storagePhrases.any { message.contains(it, ignoreCase = true) }

    private fun isUpdateRequired(message: String?): Boolean =
        message != null && message.contains("update required", ignoreCase = true)

    /** A single-line, token-free description suitable for UI and logs. */
    fun message(error: Throwable): String =
        when (error) {
            is CoreException -> error.message.orEmpty()
            is GrpcException -> {
                val detail = scrub(detail(error))
                when {
                    detail.isEmpty() -> "gRPC ${error.grpcStatus.name}"
                    // The daemon words these refusals for people ("an agent is working in this
                    // checkout…"); the status code adds nothing they can act on.
                    error.grpcStatus in humanStatuses ->
                        detail.replaceFirstChar { it.uppercaseChar() }
                    else -> "gRPC ${error.grpcStatus.name}: $detail"
                }
            }
            else -> scrub(error.message ?: error.toString())
        }

    /**
     * [error]'s status message as the daemon wrote it. gRPC percent-encodes it on the wire ("›"
     * arrives as "%E2%80%BA"); Wire hands it over as it arrived, while grpc-swift has already
     * decoded it. Escapes that do not decode to UTF-8 are kept as they are, as the gRPC spec asks.
     */
    fun detail(error: GrpcException): String = percentDecoded(error.grpcMessage.orEmpty())

    internal fun percentDecoded(value: String): String {
        if ('%' !in value) return value
        val bytes = ArrayList<Byte>(value.length)
        var index = 0
        while (index < value.length) {
            val char = value[index]
            if (char != '%') {
                val end = if (char.isHighSurrogate()) index + 2 else index + 1
                value.substring(index, minOf(end, value.length)).encodeToByteArray().forEach {
                    bytes += it
                }
                index = end
                continue
            }
            val high = value.getOrNull(index + 1)?.digitToIntOrNull(16)
            val low = value.getOrNull(index + 2)?.digitToIntOrNull(16)
            if (high == null || low == null) return value
            bytes += (high * 16 + low).toByte()
            index += 3
        }
        return runCatching { bytes.toByteArray().decodeToString(throwOnInvalidSequence = true) }
            .getOrDefault(value)
    }

    private val humanStatuses =
        setOf(GrpcStatus.FAILED_PRECONDITION, GrpcStatus.ABORTED, GrpcStatus.INVALID_ARGUMENT)

    fun scrub(value: String): String {
        var result =
            value
                .replace(Regex("[\\r\\n\\t]+"), " ")
                .replace(Regex("(?i)bearer\\s+[^ ]+"), "Bearer [redacted]")
                .trim()
        if (result.length > 500) result = result.take(500) + "…"
        return result
    }
}
