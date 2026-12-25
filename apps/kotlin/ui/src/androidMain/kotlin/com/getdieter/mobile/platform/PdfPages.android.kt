package com.getdieter.mobile.platform

import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.gestures.awaitFirstDown
import androidx.compose.foundation.gestures.calculateZoom
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.input.pointer.PointerEventPass
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.semantics.CustomAccessibilityAction
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.customActions
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import com.getdieter.mobile.design.*
import kotlinx.coroutines.CancellationException
import okio.ByteString

/** Beyond this a page is enlarged, not redrawn: it is sharp enough, and memory stays bounded. */
private const val MAX_PAGE_WIDTH = 2_400

/** Compose cannot lay out anything much taller, which a zoomed strip of a page could be. */
private const val MAX_PAGE_HEIGHT = 60_000

@Composable
internal actual fun PdfPages(
    document: ByteString,
    label: String,
    padding: PaddingValues,
    modifier: Modifier,
    onLink: (String) -> Unit,
    onFailed: (String) -> Unit,
) {
    val context = LocalContext.current.applicationContext
    val failed by rememberUpdatedState(onFailed)
    val pdf = remember(document) { PdfDocument(context, document) }
    var sizes by remember(document) { mutableStateOf<List<PdfPageSize>?>(null) }
    DisposableEffect(pdf) { onDispose { pdf.close() } }
    LaunchedEffect(pdf) {
        try {
            sizes = pdf.open()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            failed(error.message ?: "Dieter cannot read this PDF.")
        }
    }
    val pages = sizes
    if (pages == null) {
        Box(modifier, contentAlignment = Alignment.Center) { Spinner(Modifier.size(28.dp)) }
        return
    }
    var zoom by remember(document) { mutableFloatStateOf(1f) }
    fun zoomTo(value: Float) {
        zoom = value.coerceIn(1f, 5f)
    }
    BoxWithConstraints(
        modifier
            .pointerInput(document) {
                // Two fingers zoom; one keeps scrolling the pages beneath.
                awaitEachGesture {
                    awaitFirstDown(requireUnconsumed = false, pass = PointerEventPass.Initial)
                    do {
                        val event = awaitPointerEvent(PointerEventPass.Initial)
                        if (event.changes.count { it.pressed } > 1) {
                            zoomTo(zoom * event.calculateZoom())
                            event.changes.forEach { it.consume() }
                        }
                    } while (event.changes.any { it.pressed })
                }
            }
            .semantics {
                customActions =
                    listOf(
                        CustomAccessibilityAction("Zoom in") {
                            zoomTo(zoom * 1.5f)
                            true
                        },
                        CustomAccessibilityAction("Zoom out") {
                            zoomTo(zoom / 1.5f)
                            true
                        },
                    )
            }
    ) {
        val width = (maxWidth - 24.dp) * zoom
        val tallest = with(LocalDensity.current) { MAX_PAGE_HEIGHT.toDp() }
        val pixels = with(LocalDensity.current) { width.roundToPx() }.coerceIn(1, MAX_PAGE_WIDTH)
        LazyColumn(
            Modifier.fillMaxHeight().horizontalScroll(rememberScrollState()),
            contentPadding =
                PaddingValues(
                    start = 12.dp,
                    top = 12.dp,
                    end = 12.dp,
                    bottom = padding.calculateBottomPadding() + 24.dp,
                ),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            items(pages.size) { index ->
                val size = pages[index]
                var page by remember { mutableStateOf<PdfPage?>(null) }
                LaunchedEffect(pixels) {
                    try {
                        page = pdf.page(index, pixels)
                    } catch (cancelled: CancellationException) {
                        throw cancelled
                    } catch (error: Exception) {
                        failed(error.message ?: "Dieter cannot read this PDF.")
                    }
                }
                Box(
                    Modifier.size(width, minOf(tallest, width * size.height / size.width))
                        // Paper, in light and dark alike.
                        .background(Color.White)
                        .semantics {
                            role = Role.Image
                            contentDescription =
                                listOf(
                                        "$label, page ${index + 1} of ${pages.size}",
                                        page?.text.orEmpty(),
                                    )
                                    .filter { it.isNotBlank() }
                                    .joinToString(". ")
                        }
                ) {
                    page?.let {
                        Image(
                            remember(it) { it.bitmap.asImageBitmap() },
                            null,
                            Modifier.fillMaxSize(),
                            contentScale = ContentScale.Fit,
                        )
                    }
                }
            }
        }
    }
}
