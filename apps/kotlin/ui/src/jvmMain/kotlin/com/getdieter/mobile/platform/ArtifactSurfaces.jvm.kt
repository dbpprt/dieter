package com.getdieter.mobile.platform

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.toComposeImageBitmap
import okio.ByteString

/** What tests see and drive in place of the system's web view, share sheet and pickers. */
internal object JvmArtifactSurfaces {
    val handed = mutableListOf<Pair<String, ArtifactFile>>()
    var page: String? = null
    var tapLink: ((String) -> Unit)? = null
}

@Composable
internal actual fun rememberArtifactHandoff(say: (String) -> Unit): ArtifactHandoff =
    object : ArtifactHandoff {
        override fun share(file: ArtifactFile) {
            JvmArtifactSurfaces.handed += "share" to file
        }

        override fun save(file: ArtifactFile) {
            JvmArtifactSurfaces.handed += "save" to file
        }

        override val open: (ArtifactFile) -> Unit = {
            JvmArtifactSurfaces.handed += "open" to it
        }
    }

@Composable
internal actual fun SandboxedPage(
    html: String,
    modifier: Modifier,
    onLink: (String) -> Unit,
    onFailed: (String) -> Unit,
) {
    JvmArtifactSurfaces.page = html
    JvmArtifactSurfaces.tapLink = onLink
    Box(modifier)
}

@Composable
internal actual fun PdfPages(
    document: ByteString,
    label: String,
    padding: PaddingValues,
    modifier: Modifier,
    onLink: (String) -> Unit,
    onFailed: (String) -> Unit,
) = Box(modifier)

internal actual fun decodeArtifactImage(bytes: ByteArray, maxSide: Int): ImageBitmap? =
    org.jetbrains.skia.Image.makeFromEncoded(bytes).toComposeImageBitmap()
