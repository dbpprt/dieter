package com.getdieter.mobile.store

import com.getdieter.client.v1.*
import com.getdieter.mobile.navigation.MobileRoute
import kotlinx.coroutines.flow.MutableStateFlow

/** A result to bring into view in its conversation, at the message that presented it. */
data class ArtifactReveal(val cardId: String, val messageId: String, val artifactId: String)

/** The result being viewed, as the core reads it, and where "Show in conversation" leads. */
class ArtifactsModel internal constructor(private val context: StoreContext) {
    val slice = MutableStateFlow(ArtifactSlice())

    /** Set until the conversation showed the result or could not. */
    val reveal = MutableStateFlow<ArtifactReveal?>(null)
    private var shown: MobileRoute.Artifact? = null

    internal fun subscribe() {
        context.observeAlways(Slice.SLICE_ARTIFACT, MobileStore.ARTIFACT_SCOPE) {
            it.artifact?.let { value ->
                slice.value =
                    if (value.document_unchanged) value.copy(document = slice.value.document)
                    else value
            }
        }
    }

    /** The result on screen; null closes it, so nothing is read or retried in the background. */
    internal fun show(route: MobileRoute.Artifact?) {
        if (route == shown) return
        shown = route
        // The previous result never shows beneath another's title.
        slice.value = ArtifactSlice(loading = route != null)
        send(
            if (route == null) ArtifactCommand(close = Step())
            else
                ArtifactCommand(
                    open_ = ArtifactTarget(route.cardId, route.artifactId, route.version)
                )
        )
    }

    fun showVersion(number: Int) = send(ArtifactCommand(show_version = ArtifactVersionRef(number)))

    fun retry() = send(ArtifactCommand(retry = Step()))

    private fun send(command: ArtifactCommand) =
        context.command(Command(artifact = command.copy(scope = MobileStore.ARTIFACT_SCOPE)))
}
