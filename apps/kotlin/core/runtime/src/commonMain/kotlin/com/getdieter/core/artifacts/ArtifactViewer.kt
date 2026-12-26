package com.getdieter.core.artifacts

import com.getdieter.api.v1.FileDocument
import com.getdieter.api.v1.ReadFileRequest
import com.getdieter.core.runtime.Backoff
import com.getdieter.core.runtime.FailureKind
import com.getdieter.core.runtime.Failures
import com.squareup.wire.GrpcException
import com.squareup.wire.GrpcStatus
import kotlin.coroutines.cancellation.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull

/** A conversation's results and the machine that keeps them. */
data class ConversationArtifacts(
    val daemonId: String,
    val artifacts: List<Artifact>,
    /** False until its transcript arrived: a missing result may still come. */
    val loaded: Boolean = true,
    /** The transcript could not be read; it arrives once its machine answers. */
    val waiting: Boolean = false,
)

data class ArtifactView(
    val cardId: String = "",
    val artifactId: String = "",
    val daemonId: String = "",
    val artifact: Artifact? = null,
    /** The version shown; 0 until the conversation loaded. */
    val version: Int = 0,
    val document: FileDocument? = null,
    val loading: Boolean = false,
    val error: String? = null,
    /** The machine is away; the read repeats when it returns. */
    val waiting: Boolean = false,
    val notice: String? = null,
) {
    /** What the content turned out to be; from the name and media type until it was read. */
    val kind: ArtifactKind?
        get() {
            document?.let {
                return Artifacts.kind(it.path, it.mime_type, it.binary)
            }
            return artifact?.version(version)?.latest?.let(Artifacts::kind) ?: artifact?.kind
        }

    /** A version newer than the one shown, or null. */
    val newerVersion: Int?
        get() = artifact?.latest?.number?.takeIf { version in 1 until it }
}

/**
 * Presented files this session has read, so a version opened once stays readable while its machine
 * is away. A version never changes, so an entry is never stale. In memory only, bounded, and
 * emptied with the account.
 */
class ArtifactCache(private val maxCount: Int = 12, private val maxBytes: Long = 24L shl 20) {
    private val held = LinkedHashMap<Key, FileDocument>()

    /** Scoped by machine and conversation: equal content elsewhere is not this one's to show. */
    data class Key(val daemonId: String, val cardId: String, val path: String, val revision: String)

    operator fun get(key: Key): FileDocument? = held.remove(key)?.also { held[key] = it }

    operator fun set(key: Key, document: FileDocument) {
        if (document.size > maxBytes) return
        held.remove(key)
        held[key] = document
        while (held.size > maxCount || held.values.sumOf { it.size } > maxBytes) held.remove(
            held.keys.first()
        )
    }

    fun clear() = held.clear()
}

/**
 * One result being viewed. It shows the version that was asked for and stays on it when the agent
 * presents another; [ArtifactView.newerVersion] offers that one. Reads repeat while the machine is
 * away and fail for good otherwise. Confined to the core dispatcher.
 */
class ArtifactViewer(
    private val conversation: (cardId: String) -> Flow<ConversationArtifacts>,
    private val read: suspend (daemonId: String, request: ReadFileRequest) -> FileDocument,
    /** The machines that can answer now. */
    private val reachable: Flow<List<String>>,
    private val machineName: (daemonId: String) -> String,
    private val cache: ArtifactCache,
    private val scope: CoroutineScope,
    private val backoff: Backoff = Backoff.NAVIGATION,
) {
    private val mutableView = MutableStateFlow(ArtifactView())
    val view: StateFlow<ArtifactView> = mutableView.asStateFlow()
    private var watching: Job? = null
    private var reading: Job? = null

    /** Shows [artifactId] of [cardId] at [version], or at its latest one for 0. */
    fun open(cardId: String, artifactId: String, version: Int = 0) {
        close()
        mutableView.value = ArtifactView(cardId, artifactId, loading = true)
        watching = scope.launch {
            conversation(cardId).distinctUntilChanged().collect { follow(it, version) }
        }
    }

    /** Shows another version of the open result. */
    fun show(version: Int) {
        val current = view.value
        if (version == current.version || current.artifact?.version(version) == null) return
        display(version)
    }

    fun retry() {
        val current = view.value
        if (current.version > 0 && current.document == null) display(current.version)
    }

    fun close() {
        watching?.cancel()
        reading?.cancel()
        watching = null
        reading = null
        mutableView.value = ArtifactView()
    }

    private fun follow(source: ConversationArtifacts, asked: Int) {
        val before = view.value
        val artifact = source.artifacts.firstOrNull { it.id == before.artifactId }
        val daemonId = source.daemonId.ifEmpty { before.daemonId }
        if (artifact == null) {
            // One that is already open stays, whatever happens to the list.
            if (before.artifact == null)
                mutableView.value =
                    before.copy(
                        daemonId = daemonId,
                        loading = !source.loaded && !source.waiting,
                        waiting = !source.loaded && source.waiting,
                        error =
                            when {
                                source.loaded -> MISSING
                                source.waiting -> away(daemonId)
                                else -> null
                            },
                    )
            return
        }
        val moved = daemonId != before.daemonId
        val current = before.copy(daemonId = daemonId, artifact = artifact)
        mutableView.value = current
        when {
            current.version == 0 -> display((artifact.version(asked) ?: artifact.latest).number)
            // The conversation reached its machine under another ID: read it there.
            moved && current.document == null -> display(current.version)
        }
    }

    private fun display(number: Int) {
        reading?.cancel()
        val current = view.value
        val shown = current.artifact?.version(number)?.latest ?: return
        val blank =
            current.copy(
                version = number,
                document = null,
                loading = false,
                error = null,
                waiting = false,
                notice = null,
            )
        if (shown.url.isNotEmpty()) {
            mutableView.value = blank
            return
        }
        val key = ArtifactCache.Key(current.daemonId, current.cardId, shown.path, shown.revision)
        cache[key]?.let { held ->
            mutableView.value = blank.copy(document = held)
            return
        }
        mutableView.value = blank.copy(loading = true)
        val request =
            ReadFileRequest(card_id = current.cardId, path = shown.path, presentation_id = shown.id)
        reading = scope.launch {
            val document = readUntilAnswered(current.daemonId, request) ?: return@launch
            val presented = shown.revision.isNotEmpty() && document.revision == shown.revision
            if (presented) cache[key] = document
            mutableView.update {
                it.copy(
                    document = document,
                    loading = false,
                    waiting = false,
                    error = null,
                    notice = CURRENT_FILE.takeUnless { presented },
                )
            }
        }
    }

    /** The file, or null after a failure that waiting cannot fix; the view then says why. */
    private suspend fun readUntilAnswered(
        daemonId: String,
        request: ReadFileRequest,
    ): FileDocument? {
        var attempt = 0
        while (true) {
            if (daemonId !in reachable.first()) {
                mutableView.update {
                    it.copy(loading = false, waiting = true, error = away(daemonId))
                }
                reachable.first { daemonId in it }
                mutableView.update { it.copy(loading = true, waiting = false, error = null) }
            }
            try {
                return readKeptOrCurrent(daemonId, request)
            } catch (error: Throwable) {
                if (error is CancellationException) throw error
                val transient = Failures.kind(error) == FailureKind.TRANSIENT
                mutableView.update {
                    it.copy(
                        loading = false,
                        waiting = transient,
                        error =
                            when {
                                transient -> away(daemonId)
                                isMissing(error) -> GONE
                                else -> Failures.message(error)
                            },
                    )
                }
                if (!transient) return null
            }
            // A new route is worth another try at once; an unchanged one after a pause.
            val before = reachable.first()
            withTimeoutOrNull(backoff.delay(attempt++)) { reachable.first { it != before } }
        }
    }

    /** The version as presented, else the file as it is now. */
    private suspend fun readKeptOrCurrent(
        daemonId: String,
        request: ReadFileRequest,
    ): FileDocument =
        try {
            read(daemonId, request)
        } catch (error: GrpcException) {
            if (!isMissing(error)) throw error
            read(daemonId, request.copy(presentation_id = ""))
        }

    private fun isMissing(error: Throwable) =
        error is GrpcException && error.grpcStatus == GrpcStatus.NOT_FOUND

    private fun away(daemonId: String): String {
        val name = machineName(daemonId).ifBlank { "Its machine" }
        return "$name is not reachable right now. The result opens when it is back."
    }

    companion object {
        const val MISSING = "This conversation no longer lists the result."
        const val GONE = "This file is no longer in the workspace, and no copy of it was kept."
        const val CURRENT_FILE = "This version was not kept. You see the file as it is now."
    }
}
