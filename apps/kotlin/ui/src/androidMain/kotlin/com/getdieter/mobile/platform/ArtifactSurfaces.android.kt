package com.getdieter.mobile.platform

import android.app.Activity
import android.content.ActivityNotFoundException
import android.content.ClipData
import android.content.Context
import android.content.Intent
import android.graphics.BitmapFactory
import android.graphics.Color
import android.graphics.ImageDecoder
import android.net.Uri
import android.os.Build
import android.view.ContextThemeWrapper
import android.view.View
import android.view.ViewGroup
import android.view.ViewGroup.LayoutParams.MATCH_PARENT
import android.webkit.*
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContract
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clipToBounds
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.viewinterop.AndroidView
import androidx.core.content.FileProvider
import com.getdieter.core.artifacts.ArtifactPages
import com.getdieter.mobile.design.palette
import java.io.File
import java.nio.ByteBuffer
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/** The system's "save a copy" picker, with the file's own name and type. */
private object SaveCopy : ActivityResultContract<ArtifactFile, Uri?>() {
    override fun createIntent(context: Context, input: ArtifactFile) =
        Intent(Intent.ACTION_CREATE_DOCUMENT)
            .addCategory(Intent.CATEGORY_OPENABLE)
            .setType(input.mimeType)
            .putExtra(Intent.EXTRA_TITLE, input.name)

    override fun parseResult(resultCode: Int, intent: Intent?): Uri? =
        intent?.data?.takeIf { resultCode == Activity.RESULT_OK }
}

@Composable
internal actual fun rememberArtifactHandoff(say: (String) -> Unit): ArtifactHandoff {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val message by rememberUpdatedState(say)
    var saving by remember { mutableStateOf<ArtifactFile?>(null) }
    val save =
        rememberLauncherForActivityResult(SaveCopy) { target ->
            val file = saving
            saving = null
            if (target != null)
                scope.launch {
                    val saved =
                        withContext(Dispatchers.IO) {
                            runCatching {
                                checkNotNull(file)
                                checkNotNull(context.contentResolver.openOutputStream(target, "wt"))
                                    .use { file.bytes.write(it) }
                            }
                        }
                    message(
                        if (saved.isSuccess) "Saved ${file?.name}."
                        else "Could not save the file. Try again."
                    )
                }
        }
    return remember(context) {
        AndroidArtifactHandoff(context, scope, { message(it) }) {
            saving = it
            save.launch(it)
        }
    }
}

private class AndroidArtifactHandoff(
    private val context: Context,
    private val scope: CoroutineScope,
    private val failed: (String) -> Unit,
    private val picker: (ArtifactFile) -> Unit,
) : ArtifactHandoff {
    override fun share(file: ArtifactFile) =
        hand(file) { uri ->
            Intent.createChooser(
                Intent(Intent.ACTION_SEND)
                    .setType(file.mimeType)
                    .putExtra(Intent.EXTRA_STREAM, uri)
                    .putExtra(Intent.EXTRA_TITLE, file.name)
                    .apply { clipData = ClipData.newRawUri(file.name, uri) }
                    .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION),
                file.name,
            )
        }

    override fun save(file: ArtifactFile) = attempt(file) { picker(file) }

    override val open: (ArtifactFile) -> Unit = { file ->
        // The chooser shows where it goes; an app set as default never takes it silently.
        hand(file) { uri ->
            Intent.createChooser(
                Intent(Intent.ACTION_VIEW)
                    .setDataAndType(uri, file.mimeType)
                    .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION),
                file.name,
            )
        }
    }

    private fun hand(file: ArtifactFile, intent: (Uri) -> Intent) {
        scope.launch {
            val uri =
                try {
                    withContext(Dispatchers.IO) { stage(file) }
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (_: Exception) {
                    return@launch failed("Could not prepare ${file.name}. Check the free storage.")
                }
            attempt(file) { context.startActivity(intent(uri)) }
        }
    }

    private fun attempt(file: ArtifactFile, start: () -> Unit) {
        try {
            start()
        } catch (_: ActivityNotFoundException) {
            failed("No app on this device takes ${file.name}.")
        }
    }

    /** A private copy only the chosen app may read. The next one replaces copies a day old. */
    private fun stage(file: ArtifactFile): Uri {
        val root = File(context.filesDir, "clipboard/results").apply { mkdirs() }
        val now = System.currentTimeMillis()
        root.listFiles()?.forEach {
            if (now - it.lastModified() > 86_400_000) it.deleteRecursively()
        }
        val directory = File(root, java.util.UUID.randomUUID().toString())
        check(directory.mkdir())
        val copy = File(directory, file.name)
        copy.outputStream().use { file.bytes.write(it) }
        return FileProvider.getUriForFile(context, "${context.packageName}.clipboard", copy)
    }
}

@Composable
internal actual fun SandboxedPage(
    html: String,
    modifier: Modifier,
    onLink: (String) -> Unit,
    onFailed: (String) -> Unit,
) {
    val link by rememberUpdatedState(onLink)
    val failed by rememberUpdatedState(onFailed)
    val dark = palette.dark
    if (remember { WebView.getCurrentWebViewPackage() } == null) {
        LaunchedEffect(Unit) { failed("This device has no web view to preview pages with.") }
        return
    }
    key(html, dark) {
        AndroidView(
            factory = { context ->
                // Pages that adapt to the system's appearance follow Dieter's.
                val theme =
                    if (dark) android.R.style.Theme_DeviceDefault
                    else android.R.style.Theme_DeviceDefault_Light
                WebView(ContextThemeWrapper(context, theme)).apply {
                    // Wrapping its content, a web view gives pages a height of zero.
                    layoutParams = ViewGroup.LayoutParams(MATCH_PARENT, MATCH_PARENT)
                    lock(settings)
                    setBackgroundColor(Color.WHITE)
                    // An empty web view is white, which flashes in the dark.
                    visibility = View.INVISIBLE
                    webViewClient = SandboxClient(html, { link(it) }, { failed(it) })
                    loadUrl(ArtifactPages.ORIGIN)
                }
            },
            modifier = modifier.clipToBounds(),
            onRelease = {
                it.stopLoading()
                it.destroy()
            },
        )
    }
}

private fun lock(settings: WebSettings) {
    settings.javaScriptEnabled = false
    settings.javaScriptCanOpenWindowsAutomatically = false
    settings.blockNetworkLoads = true
    settings.allowFileAccess = false
    settings.allowContentAccess = false
    settings.domStorageEnabled = false
    settings.setGeolocationEnabled(false)
    settings.mediaPlaybackRequiresUserGesture = true
    settings.mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
    settings.cacheMode = WebSettings.LOAD_NO_CACHE
    // Nothing is loaded from the web, so no address needs checking there.
    settings.safeBrowsingEnabled = false
    // Laid out and zoomed like in a browser.
    settings.useWideViewPort = true
    settings.loadWithOverviewMode = true
    settings.builtInZoomControls = true
    settings.displayZoomControls = false
}

/** Answers every request itself: the page, and "blocked" to all that is not embedded in it. */
private class SandboxClient(
    private val html: String,
    private val link: (String) -> Unit,
    private val failed: (String) -> Unit,
) : WebViewClient() {
    override fun shouldInterceptRequest(
        view: WebView,
        request: WebResourceRequest,
    ): WebResourceResponse? {
        // Images and fonts the page itself contains.
        if (request.url.scheme.equals("data", ignoreCase = true)) return null
        val page = request.isForMainFrame && request.url.toString() == ArtifactPages.ORIGIN
        return WebResourceResponse(
            "text/html",
            "utf-8",
            if (page) 200 else 403,
            if (page) "OK" else "Blocked",
            ArtifactPages.HEADERS,
            (if (page) html.encodeToByteArray() else byteArrayOf()).inputStream(),
        )
    }

    override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
        // A redirect or refresh the page wrote has no gesture.
        if (request.hasGesture()) link(request.url.toString())
        return true
    }

    override fun onPageFinished(view: WebView, url: String) {
        view.visibility = View.VISIBLE
    }

    override fun onRenderProcessGone(view: WebView, detail: RenderProcessGoneDetail): Boolean {
        failed("This page is too heavy to preview.")
        return true
    }
}

internal actual fun decodeArtifactImage(bytes: ByteArray, maxSide: Int): ImageBitmap? {
    fun sample(width: Int, height: Int): Int {
        var sample = 1
        while (maxOf(width, height) / sample > maxSide) sample *= 2
        return sample
    }
    // ImageDecoder also turns photos upright.
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P)
        return ImageDecoder.decodeBitmap(ImageDecoder.createSource(ByteBuffer.wrap(bytes))) {
                decoder,
                info,
                _ ->
                decoder.allocator = ImageDecoder.ALLOCATOR_SOFTWARE
                decoder.setTargetSampleSize(sample(info.size.width, info.size.height))
            }
            .asImageBitmap()
    val options = BitmapFactory.Options().apply { inJustDecodeBounds = true }
    BitmapFactory.decodeByteArray(bytes, 0, bytes.size, options)
    if (options.outWidth <= 0) return null
    options.inJustDecodeBounds = false
    options.inSampleSize = sample(options.outWidth, options.outHeight)
    return BitmapFactory.decodeByteArray(bytes, 0, bytes.size, options)?.asImageBitmap()
}
