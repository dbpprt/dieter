package com.getdieter.mobile.platform

import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.ImageBitmap
import okio.ByteString

/** A presented file on its way out of Dieter. Leaving is always the person's own action. */
internal class ArtifactFile(val name: String, val mimeType: String, val bytes: ByteString)

/** The system's ways to hand a file on. */
internal interface ArtifactHandoff {
    fun share(file: ArtifactFile)

    /** Asks where to keep a copy (Android's document picker, iOS's Files). */
    fun save(file: ArtifactFile)

    /** Opens the file in another app; null where the share sheet already offers those (iOS). */
    val open: ((ArtifactFile) -> Unit)?
}

/** [say] shows a short message: what went wrong, or where a file went. */
@Composable internal expect fun rememberArtifactHandoff(say: (String) -> Unit): ArtifactHandoff

/**
 * Shows an untrusted page ([html] from `ArtifactPages`) without scripts, network, storage or
 * navigation. The address of a tapped link is only reported to [onLink]; anything else a page tries
 * does nothing.
 */
@Composable
internal expect fun SandboxedPage(
    html: String,
    modifier: Modifier,
    onLink: (String) -> Unit,
    onFailed: (String) -> Unit,
)

/**
 * A PDF's pages, scrollable and zoomable. A tapped link is only reported to [onLink] (iOS; pages
 * are pictures on Android).
 */
@Composable
internal expect fun PdfPages(
    document: ByteString,
    label: String,
    padding: PaddingValues,
    modifier: Modifier,
    onLink: (String) -> Unit,
    onFailed: (String) -> Unit,
)

/** [bytes] decoded to at most about [maxSide] pixels a side; null when it is no known image. */
internal expect fun decodeArtifactImage(bytes: ByteArray, maxSide: Int): ImageBitmap?
