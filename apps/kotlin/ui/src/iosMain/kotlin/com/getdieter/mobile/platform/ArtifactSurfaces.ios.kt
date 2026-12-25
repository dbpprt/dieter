@file:OptIn(
    kotlinx.cinterop.ExperimentalForeignApi::class,
    androidx.compose.ui.ExperimentalComposeUiApi::class,
)

package com.getdieter.mobile.platform

import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.toComposeImageBitmap
import androidx.compose.ui.viewinterop.UIKitInteropInteractionMode
import androidx.compose.ui.viewinterop.UIKitInteropProperties
import androidx.compose.ui.viewinterop.UIKitView
import com.getdieter.core.artifacts.ArtifactPages
import com.getdieter.mobile.design.palette
import kotlinx.cinterop.*
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.IO
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import okio.ByteString
import org.jetbrains.skia.Codec
import org.jetbrains.skia.Data
import org.jetbrains.skia.Image
import platform.CoreGraphics.*
import platform.Foundation.*
import platform.PDFKit.PDFDocument
import platform.PDFKit.PDFView
import platform.PDFKit.PDFViewDelegateProtocol
import platform.UIKit.*
import platform.WebKit.*
import platform.darwin.NSObject

@Composable
internal actual fun rememberArtifactHandoff(say: (String) -> Unit): ArtifactHandoff {
    val scope = rememberCoroutineScope()
    val message by rememberUpdatedState(say)
    return remember { AppleArtifactHandoff(scope) { message(it) } }
}

private class AppleArtifactHandoff(
    private val scope: CoroutineScope,
    private val failed: (String) -> Unit,
) : ArtifactHandoff {
    override fun share(file: ArtifactFile) =
        present(file) { url, from ->
            UIActivityViewController(listOf(url), null).apply {
                // iPad shows a popover; without an arrow it stands in the middle of the window.
                popoverPresentationController?.let { popover ->
                    popover.sourceView = from.view
                    popover.sourceRect =
                        from.view.bounds.useContents {
                            CGRectMake(size.width / 2, size.height / 2, 0.0, 0.0)
                        }
                    popover.permittedArrowDirections = 0u
                }
            }
        }

    override fun save(file: ArtifactFile) =
        present(file) { url, _ ->
            UIDocumentPickerViewController(forExportingURLs = listOf(url), asCopy = true)
        }

    /** The share sheet already offers every app that opens the file. */
    override val open: ((ArtifactFile) -> Unit)? = null

    private fun present(
        file: ArtifactFile,
        controller: (NSURL, UIViewController) -> UIViewController,
    ) {
        scope.launch {
            val url = withContext(Dispatchers.IO) { stage(file) }
            val from = topViewController()
            if (url == null || from == null)
                failed("Could not prepare ${file.name}. Check the free storage.")
            else from.presentViewController(controller(url, from), true, null)
        }
    }

    /** A temporary copy under the file's own name; the next one replaces it. */
    private fun stage(file: ArtifactFile): NSURL? {
        val files = NSFileManager.defaultManager
        val root = NSTemporaryDirectory() + "results"
        files.removeItemAtPath(root, null)
        if (!files.createDirectoryAtPath(root, true, null, null)) return null
        val url = NSURL.fileURLWithPath("$root/${file.name}")
        return url.takeIf { file.bytes.toByteArray().data().writeToURL(it, true) }
    }
}

private const val SCHEME = "dieter-artifact"
private const val PAGE = "$SCHEME://page/"

/** Everything but the page itself, wherever WebKit might load it from. */
private const val BLOCK_ALL =
    """[{"trigger":{"url-filter":".*"},"action":{"type":"block"}},
{"trigger":{"url-filter":"^dieter-artifact:"},"action":{"type":"ignore-previous-rules"}},
{"trigger":{"url-filter":"^data:"},"action":{"type":"ignore-previous-rules"}}]"""

private const val UNAVAILABLE = "Dieter could not lock down the page, so it is not shown."

/** Answers with the page; anything else on its origin does not exist. */
private class PageScheme(private val html: String) : NSObject(), WKURLSchemeHandlerProtocol {
    @ObjCSignatureOverride
    override fun webView(webView: WKWebView, startURLSchemeTask: WKURLSchemeTaskProtocol) {
        val url = startURLSchemeTask.request.URL ?: return
        if (url.absoluteString != PAGE) {
            startURLSchemeTask.didFailWithError(
                NSError.errorWithDomain(NSURLErrorDomain, NSURLErrorNoPermissionsToReadFile, null)
            )
            return
        }
        val headers: Map<Any?, *> =
            ArtifactPages.HEADERS + ("Content-Type" to "text/html; charset=utf-8")
        startURLSchemeTask.didReceiveResponse(NSHTTPURLResponse(url, 200, "HTTP/1.1", headers))
        startURLSchemeTask.didReceiveData(html.encodeToByteArray().data())
        startURLSchemeTask.didFinish()
    }

    @ObjCSignatureOverride
    override fun webView(webView: WKWebView, stopURLSchemeTask: WKURLSchemeTaskProtocol) = Unit
}

private class PageHost(
    html: String,
    private val link: (String) -> Unit,
    private val failed: (String) -> Unit,
) : NSObject(), WKNavigationDelegateProtocol {
    val view: WKWebView
    private var closed = false

    init {
        val configuration = WKWebViewConfiguration()
        configuration.defaultWebpagePreferences.allowsContentJavaScript = false
        configuration.preferences.javaScriptCanOpenWindowsAutomatically = false
        configuration.websiteDataStore = WKWebsiteDataStore.nonPersistentDataStore()
        configuration.mediaTypesRequiringUserActionForPlayback = WKAudiovisualMediaTypeAll
        configuration.setURLSchemeHandler(PageScheme(html), SCHEME)
        view = WKWebView(frame = CGRectZero.readValue(), configuration = configuration)
        view.navigationDelegate = this
        // A preview of a held link would load it.
        view.allowsLinkPreview = false
        // An empty web view is white, which flashes in the dark.
        view.hidden = true
        val store = WKContentRuleListStore.defaultStore()
        if (store == null) failed(UNAVAILABLE)
        // The page only loads once its network lock is in place.
        else
            store.compileContentRuleListForIdentifier("dieter-artifact", BLOCK_ALL) { rules, _ ->
                if (!closed) {
                    if (rules == null) failed(UNAVAILABLE)
                    else {
                        configuration.userContentController.addContentRuleList(rules)
                        view.configuration.userContentController.addContentRuleList(rules)
                        view.loadRequest(NSURLRequest(NSURL(string = PAGE)))
                    }
                }
            }
    }

    override fun webView(
        webView: WKWebView,
        decidePolicyForNavigationAction: WKNavigationAction,
        decisionHandler: (WKNavigationActionPolicy) -> Unit,
    ) {
        val action = decidePolicyForNavigationAction
        val url = action.request.URL?.absoluteString.orEmpty()
        // The page itself and places within it.
        val allowed = url == PAGE || url.startsWith("$PAGE#")
        if (!allowed && action.navigationType == WKNavigationTypeLinkActivated) link(url)
        decisionHandler(
            if (allowed) WKNavigationActionPolicy.WKNavigationActionPolicyAllow
            else WKNavigationActionPolicy.WKNavigationActionPolicyCancel
        )
    }

    override fun webView(webView: WKWebView, didFinishNavigation: WKNavigation?) {
        webView.hidden = false
    }

    override fun webViewWebContentProcessDidTerminate(webView: WKWebView) {
        if (!closed) failed("This page is too heavy to preview.")
    }

    fun close() {
        closed = true
        view.stopLoading()
        view.navigationDelegate = null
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
    key(html) {
        val host = remember { PageHost(html, { link(it) }, { failed(it) }) }
        UIKitView(
            factory = { host.view },
            modifier = modifier,
            // Pages that adapt to the system's appearance follow Dieter's.
            update = { it.follow(dark) },
            properties = embedded,
        )
        DisposableEffect(host) { onDispose { host.close() } }
    }
}

/** The view scrolls itself, and VoiceOver reads its content instead of one opaque element. */
private val embedded =
    UIKitInteropProperties(
        interactionMode = UIKitInteropInteractionMode.NonCooperative,
        isNativeAccessibilityEnabled = true,
        placedAsOverlay = true,
    )

private fun UIView.follow(dark: Boolean) {
    overrideUserInterfaceStyle =
        if (dark) UIUserInterfaceStyle.UIUserInterfaceStyleDark
        else UIUserInterfaceStyle.UIUserInterfaceStyleLight
}

/** PDFKit reports a tapped link to its delegate instead of opening it. */
private class PdfHost(document: PDFDocument, private val link: (String) -> Unit) :
    NSObject(), PDFViewDelegateProtocol {
    val view = PDFView(frame = CGRectZero.readValue())

    init {
        view.document = document
        view.autoScales = true
        view.delegate = this
    }

    override fun PDFViewWillClickOnLink(sender: PDFView, withURL: NSURL) {
        withURL.absoluteString?.let(link)
    }
}

@Composable
internal actual fun PdfPages(
    document: ByteString,
    label: String,
    padding: PaddingValues,
    modifier: Modifier,
    onLink: (String) -> Unit,
    onFailed: (String) -> Unit,
) {
    val link by rememberUpdatedState(onLink)
    val pdf =
        remember(document) {
            // PDFKit answers nil for data it cannot read, which throws here.
            runCatching { PDFDocument(document.toByteArray().data()) }.getOrNull()
        }
    if (pdf == null || pdf.pageCount == 0uL || pdf.isLocked()) {
        val problem =
            if (pdf != null && pdf.isLocked())
                "This PDF needs a password, which the preview cannot take."
            else "Dieter cannot read this PDF."
        LaunchedEffect(document) { onFailed(problem) }
        return
    }
    val dark = palette.dark
    key(document) {
        val host = remember { PdfHost(pdf) { link(it) } }
        UIKitView(
            factory = { host.view },
            modifier = modifier,
            update = {
                it.follow(dark)
                it.backgroundColor = UIColor.systemGroupedBackgroundColor
            },
            properties = embedded,
        )
    }
}

internal actual fun decodeArtifactImage(bytes: ByteArray, maxSide: Int): ImageBitmap? {
    val fits = runCatching {
        val codec = Codec.makeFromData(Data.makeFromBytes(bytes))
        maxOf(codec.width, codec.height) <= maxSide
    }
        .getOrDefault(false)
    if (fits) return Image.makeFromEncoded(bytes).toComposeImageBitmap()
    // Larger, or a format Skia does not read (HEIC): UIKit decodes it at the size shown.
    val image = UIImage.imageWithData(bytes.data()) ?: return null
    val (width, height) = image.size.useContents { width * image.scale to height * image.scale }
    val scale = minOf(1.0, maxSide / maxOf(width, height, 1.0))
    val shown =
        image.imageByPreparingThumbnailOfSize(CGSizeMake(width * scale, height * scale))
            ?: return null
    val png = UIImagePNGRepresentation(shown) ?: return null
    return Image.makeFromEncoded(png.bytesArray()).toComposeImageBitmap()
}
