package com.getdieter.mobile.artifacts

import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.gestures.detectTransformGestures
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clipToBounds
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.CustomAccessibilityAction
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.customActions
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.getdieter.client.v1.*
import com.getdieter.core.files.codeLanguageForPath
import com.getdieter.core.presentation.Markdown
import com.getdieter.mobile.app.*
import com.getdieter.mobile.design.*
import com.getdieter.mobile.platform.*
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okio.ByteString

/** Computes [block] off the main thread; null until it is done. */
@Composable
private fun <T : Any> prepared(vararg keys: Any?, block: () -> T?): State<T?> =
    produceState<T?>(null, *keys) { value = withContext(Dispatchers.Default) { block() } }

@Composable
internal fun ContentSpinner(label: String) {
    Box(
        Modifier.fillMaxSize().semantics(mergeDescendants = true) { contentDescription = label },
        contentAlignment = Alignment.Center,
    ) {
        Spinner(Modifier.size(28.dp))
    }
}

/** A report: rendered natively, block by block, so a long one opens at once. */
@Composable
internal fun MarkdownContent(text: String, bottom: PaddingValues, openLink: (String) -> Unit) {
    val blocks by prepared(text) { Markdown.parse(text) }
    val shown = blocks ?: return ContentSpinner("Preparing report")
    Box(Modifier.fillMaxSize(), contentAlignment = Alignment.TopCenter) {
        LazyColumn(
            Modifier.readableWidth().fillMaxHeight().testTag("artifact-markdown"),
            contentPadding =
                PaddingValues(top = 12.dp, bottom = bottom.calculateBottomPadding() + 24.dp),
        ) {
            markdownDocument(shown, openLink, diagrams = true, wrapped = true)
        }
    }
}

/** Longer lines are cut in the viewer: laying one out would stall it. Copies keep them whole. */
private const val MAX_LINE = 4_000

private class CodeLines(val lines: List<AnnotatedString>, val digits: Int)

/** Source with line numbers. Lines wrap, so nothing scrolls sideways; [line] is marked. */
@Composable
internal fun CodeContent(source: String, path: String, line: Int, bottom: PaddingValues) {
    val dark = palette.dark
    // Text layout gives a tab no width of its own.
    val text = remember(source) { source.replace("\t", "    ") }
    val code by
        prepared(text, path, dark) {
            val styled = highlightedCode(text, codeLanguageForPath(path), dark)
            val lines = mutableListOf<AnnotatedString>()
            var start = 0
            while (start <= text.length) {
                val end = text.indexOf('\n', start).let { if (it < 0) text.length else it }
                val shown = minOf(end, start + MAX_LINE)
                val cut = styled.subSequence(TextRange(start, shown))
                lines +=
                    if (shown < end)
                        AnnotatedString.Builder(cut).apply { append(" …") }.toAnnotatedString()
                    else cut
                start = end + 1
            }
            // A final line feed ends the last line; it does not start another.
            if (lines.size > 1 && lines.last().isEmpty()) lines.removeAt(lines.lastIndex)
            CodeLines(lines, lines.size.toString().length)
        }
    val shown = code ?: return ContentSpinner("Preparing file")
    val target = line.coerceIn(0, shown.lines.size)
    val list = rememberLazyListState(maxOf(0, target - 4))
    SelectionContainer {
        LazyColumn(
            Modifier.fillMaxSize().testTag("artifact-code"),
            state = list,
            contentPadding =
                PaddingValues(top = 8.dp, bottom = bottom.calculateBottomPadding() + 24.dp),
        ) {
            itemsIndexed(shown.lines) { index, content ->
                val marked = index + 1 == target
                Row(
                    Modifier.fillMaxWidth()
                        .background(
                            if (marked) palette.warning.copy(alpha = if (dark) .22f else .16f)
                            else androidx.compose.ui.graphics.Color.Transparent
                        )
                        .then(
                            if (marked)
                                Modifier.testTag("artifact-line").semantics(
                                    mergeDescendants = true
                                ) {
                                    contentDescription = "Line $target: ${content.text}"
                                }
                            else Modifier
                        )
                        .padding(horizontal = 12.dp, vertical = 1.dp)
                ) {
                    Text(
                        "${index + 1}".padStart(shown.digits),
                        Modifier.clearAndSetSemantics {},
                        style = type.monoSmall,
                        color = if (marked) palette.label else palette.tertiaryLabel,
                        textAlign = TextAlign.End,
                        softWrap = false,
                    )
                    Spacer(Modifier.width(12.dp))
                    Text(
                        content,
                        Modifier.weight(1f),
                        style = type.monoSmall,
                        color = palette.label,
                    )
                }
            }
        }
    }
}

/** An image to pinch, double-tap and drag. */
@Composable
internal fun ImageContent(bytes: ByteString, title: String, unreadable: @Composable () -> Unit) {
    var failed by remember(bytes) { mutableStateOf(false) }
    val image by
        produceState<ImageBitmap?>(null, bytes) {
            value =
                withContext(Dispatchers.Default) {
                    runCatching { decodeArtifactImage(bytes.toByteArray(), MAX_IMAGE_SIDE) }
                        .getOrNull()
                }
            failed = value == null
        }
    if (failed) return unreadable()
    val shown = image ?: return ContentSpinner("Preparing image")
    var scale by remember(bytes) { mutableFloatStateOf(1f) }
    var offset by remember(bytes) { mutableStateOf(Offset.Zero) }
    fun zoom(to: Float) {
        scale = to.coerceIn(1f, 8f)
        if (scale == 1f) offset = Offset.Zero
    }
    Box(
        Modifier.fillMaxSize()
            .clipToBounds()
            .testTag("artifact-image")
            .pointerInput(bytes) {
                detectTransformGestures { _, pan, change, _ ->
                    zoom(scale * change)
                    if (scale > 1f) {
                        val room =
                            Offset(size.width * (scale - 1) / 2, size.height * (scale - 1) / 2)
                        offset =
                            Offset(
                                (offset.x + pan.x).coerceIn(-room.x, room.x),
                                (offset.y + pan.y).coerceIn(-room.y, room.y),
                            )
                    }
                }
            }
            .pointerInput(bytes) {
                detectTapGestures(onDoubleTap = { zoom(if (scale > 1f) 1f else 2.5f) })
            }
            .semantics {
                customActions =
                    listOf(
                        CustomAccessibilityAction("Zoom in") {
                            zoom(scale * 1.5f)
                            true
                        },
                        CustomAccessibilityAction("Zoom out") {
                            zoom(scale / 1.5f)
                            true
                        },
                    )
            },
        contentAlignment = Alignment.Center,
    ) {
        Image(
            shown,
            "Image: $title",
            Modifier.fillMaxSize().padding(12.dp).graphicsLayer {
                scaleX = scale
                scaleY = scale
                translationX = offset.x
                translationY = offset.y
            },
            contentScale = ContentScale.Inside,
        )
    }
}

private const val MAX_IMAGE_SIDE = 4_096

/** A page on the web: its address, and what to do with it. Dieter does not load it. */
@Composable
internal fun LinkContent(
    artifact: Artifact,
    machine: String,
    bottom: PaddingValues,
    onOpen: () -> Unit,
    onCopy: () -> Unit,
) {
    Column(
        Modifier.fillMaxSize()
            .verticalScroll(rememberScrollState())
            .padding(horizontal = ScreenMargin)
            .padding(top = 24.dp, bottom = bottom.calculateBottomPadding() + 24.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.spacedBy(16.dp),
    ) {
        ListIconTile(Glyph.GLOBE, palette.info, 64.dp)
        Text(
            artifact.title,
            style = type.title3,
            color = palette.label,
            textAlign = TextAlign.Center,
        )
        SelectionContainer {
            Text(
                artifact.url,
                Modifier.testTag("artifact-url"),
                style = type.monoSmall,
                color = palette.secondaryLabel,
                textAlign = TextAlign.Center,
                maxLines = 8,
                overflow = TextOverflow.Ellipsis,
            )
        }
        Text(
            if (artifact.machine_only)
                "This address only works on ${machine.ifBlank { "the machine" }} itself, so this " +
                    "device cannot open it. Use the machine's screen to see the page."
            else "Dieter has not loaded this page. It opens in your browser.",
            Modifier.widthIn(max = 420.dp),
            style = type.footnote,
            color = palette.secondaryLabel,
            textAlign = TextAlign.Center,
        )
        if (!artifact.machine_only)
            DButton(
                "Open in browser",
                onOpen,
                Modifier.widthIn(max = 420.dp).fillMaxWidth().testTag("artifact-open-browser"),
                glyph = Glyph.OPEN,
                large = true,
            )
        DButton(
            "Copy link",
            onCopy,
            Modifier.widthIn(max = 420.dp).fillMaxWidth(),
            kind = ButtonKind.TONAL,
            glyph = Glyph.COPY,
            large = true,
        )
    }
}

/** A file without a viewer: what it is, and the ways to take it elsewhere. */
@Composable
internal fun FileContent(name: String, details: String, onShare: () -> Unit, onSave: () -> Unit) {
    EmptyState(
        Glyph.FILE_PLAIN,
        name,
        "$details\nDieter has no preview for this file.",
        Modifier.padding(top = 40.dp),
    ) {
        Column(
            Modifier.padding(top = 8.dp).widthIn(max = 320.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            DButton("Save to device", onSave, Modifier.fillMaxWidth(), glyph = Glyph.PULL)
            DButton(
                "Share",
                onShare,
                Modifier.fillMaxWidth(),
                kind = ButtonKind.TONAL,
                glyph = Glyph.SHARE,
            )
        }
    }
}
