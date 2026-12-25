package com.getdieter.mobile.artifacts

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.relocation.BringIntoViewRequester
import androidx.compose.foundation.relocation.bringIntoViewRequester
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.getdieter.client.v1.*
import com.getdieter.core.presentation.Ages
import com.getdieter.mobile.app.*
import com.getdieter.mobile.design.*
import com.getdieter.mobile.store.*
import kotlin.time.Instant

internal val ArtifactKind.glyph: Glyph
    get() =
        when (this) {
            ArtifactKind.ARTIFACT_KIND_MARKDOWN,
            ArtifactKind.ARTIFACT_KIND_PDF -> Glyph.RESULTS
            ArtifactKind.ARTIFACT_KIND_CODE -> Glyph.CODE
            ArtifactKind.ARTIFACT_KIND_HTML,
            ArtifactKind.ARTIFACT_KIND_LINK -> Glyph.GLOBE
            ArtifactKind.ARTIFACT_KIND_IMAGE,
            ArtifactKind.ARTIFACT_KIND_SVG -> Glyph.IMAGE
            ArtifactKind.ARTIFACT_KIND_TEXT -> Glyph.FILE
            else -> Glyph.FILE_PLAIN
        }

/** A result where the agent presented it: one tap opens that version. */
@Composable
internal fun ArtifactCard(
    artifact: TimelineArtifact,
    modifier: Modifier = Modifier,
    /** Brings the card into view and marks it, for as long as it is set. */
    revealed: Boolean = false,
    onOpen: () -> Unit,
) {
    val position = remember { BringIntoViewRequester() }
    LaunchedEffect(revealed) { if (revealed) position.bringIntoView() }
    val shape = RoundedCornerShape(if (apple) 18.dp else 16.dp)
    val tint = if (artifact.superseded) palette.secondaryLabel else palette.info
    Box(
        modifier
            .widthIn(max = 520.dp)
            .fillMaxWidth()
            .clip(shape)
            .background(palette.cell)
            .border(
                if (revealed) 2.dp else .5.dp,
                if (revealed) palette.info else palette.separator.copy(alpha = .5f),
                shape,
            )
            .bringIntoViewRequester(position)
            .pressable(onClick = onOpen, highlight = true)
            .testTag("artifact-${artifact.artifact_id}-${artifact.version}")
            .semantics { contentDescription = artifact.accessibility_label }
    ) {
        Row(
            // The card is announced as a whole.
            Modifier.fillMaxWidth()
                .clearAndSetSemantics {}
                .heightIn(min = 64.dp)
                .padding(horizontal = 12.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            ListIconTile(artifact.kind.glyph, tint, 40.dp)
            Spacer(Modifier.width(12.dp))
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                // The version moves below a title that leaves it no room.
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(2.dp),
                    itemVerticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        artifact.title,
                        style = type.subheadline.copy(fontWeight = FontWeight.SemiBold),
                        color = palette.label,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                    if (artifact.version_label.isNotEmpty())
                        Text(
                            artifact.version_label,
                            Modifier.clip(CircleShape)
                                .background(tint.copy(alpha = if (palette.dark) .22f else .12f))
                                .padding(horizontal = 7.dp, vertical = 1.dp),
                            style = type.caption.copy(fontWeight = FontWeight.Medium),
                            color = tint.readableOn(palette.cell),
                            maxLines = 1,
                        )
                }
                Text(
                    artifact.subtitle,
                    style = type.footnote,
                    color = palette.secondaryLabel,
                    maxLines = if (LocalDensity.current.fontScale > 1.3f) 2 else 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            Spacer(Modifier.width(6.dp))
            Icon(
                Glyph.CHEVRON_RIGHT,
                null,
                tint = palette.tertiaryLabel,
                size = if (apple) 14.dp else 20.dp,
            )
        }
    }
}

/**
 * A result arrived below what is being read. It says so and opens it; it never moves the
 * transcript.
 */
@Composable
internal fun NewResultPill(artifact: Artifact, modifier: Modifier = Modifier, onOpen: () -> Unit) {
    val label = if (artifact.versions.last().number > 1) "Updated result" else "New result"
    Row(
        modifier
            .shadow(6.dp, CircleShape)
            .clip(CircleShape)
            .background(if (apple) palette.cell else colors.surfaceContainerHighest)
            .border(.5.dp, palette.separator.copy(alpha = .4f), CircleShape)
            .pressable(onClick = onOpen, highlight = true)
            .testTag("new-result")
            .heightIn(min = 44.dp)
            .widthIn(max = 300.dp)
            .padding(horizontal = 14.dp)
            .semantics(mergeDescendants = true) {
                liveRegion = LiveRegionMode.Polite
                contentDescription = "$label: ${artifact.title}"
            },
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Icon(artifact.kind.glyph, null, tint = palette.info, size = 18.dp)
        Text(
            "$label · ${artifact.title}",
            Modifier.weight(1f, fill = false).clearAndSetSemantics {},
            style = type.footnote.copy(fontWeight = FontWeight.Medium),
            color = palette.label,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

/** Every result of a conversation, the most recent first. */
@Composable
internal fun ResultsScreen(store: MobileStore, cardId: String) {
    val view by store.conversation.slice.collectAsState()
    val artifacts = view.artifacts
    val now = rememberNow()
    Screen(ScreenChrome("Results", subtitle = view.card?.title.orEmpty())) {
        LazyColumn(
            Modifier.fillMaxSize().testTag("results"),
            state = listState,
            contentPadding =
                PaddingValues(
                    top = padding.calculateTopPadding() + 8.dp,
                    bottom = padding.calculateBottomPadding() + 16.dp,
                ),
        ) {
            if (artifacts.isEmpty())
                item {
                    EmptyState(
                        Glyph.RESULTS,
                        "No results yet",
                        "Reports, pages, images and files the agent shows you appear here.",
                        Modifier.padding(top = 60.dp),
                    )
                }
            itemsIndexed(artifacts, key = { _, artifact -> artifact.id }) { index, artifact ->
                ListRow(
                    artifact.title,
                    Modifier.testTag("result-${artifact.id}"),
                    position = Position.of(index, artifacts.size),
                    subtitle =
                        listOf(artifact.subtitle, presentedAgo(artifact.versions.last(), now))
                            .filter { it.isNotEmpty() }
                            .joinToString(" · "),
                    titleMaxLines = 2,
                    accessory = Accessory.CHEVRON,
                    onClick = { store.openArtifact(cardId, artifact.id) },
                    leading = { ListIconTile(artifact.kind.glyph, palette.info, 40.dp) },
                )
            }
        }
    }
}

/** "5m ago"; empty when the presentation has no time. */
internal fun presentedAgo(version: ArtifactVersion, now: Instant): String =
    if (version.created_at_millis <= 0) ""
    else Ages.ago(Instant.fromEpochMilliseconds(version.created_at_millis), now)
