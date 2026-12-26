package com.getdieter.mobile.artifacts

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.*
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import com.getdieter.api.v1.FileDocument
import com.getdieter.client.v1.*
import com.getdieter.core.artifacts.ArtifactPages
import com.getdieter.core.artifacts.Artifacts
import com.getdieter.core.composition.Attachments
import com.getdieter.core.files.FilePaths
import com.getdieter.core.presentation.ByteSizes
import com.getdieter.mobile.app.*
import com.getdieter.mobile.design.*
import com.getdieter.mobile.design.Tone
import com.getdieter.mobile.navigation.*
import com.getdieter.mobile.platform.*
import com.getdieter.mobile.store.*

/** Kinds with a rendered form and a source to compare it with. */
private val ArtifactKind.hasSource: Boolean
    get() =
        this == ArtifactKind.ARTIFACT_KIND_MARKDOWN ||
            this == ArtifactKind.ARTIFACT_KIND_HTML ||
            this == ArtifactKind.ARTIFACT_KIND_SVG

/** Another app may run what this viewer keeps still. */
private val ArtifactKind.active: Boolean
    get() = this == ArtifactKind.ARTIFACT_KIND_HTML || this == ArtifactKind.ARTIFACT_KIND_SVG

/**
 * One result, full screen: its content, its versions, and the actions that take it elsewhere.
 * Nothing leaves the viewer, loads or runs unless the person asks for it.
 */
@Composable
internal fun ArtifactScreen(
    store: MobileStore,
    route: MobileRoute.Artifact,
    cardId: String,
    openUrl: (String) -> Unit,
) {
    val view by store.artifacts.slice.collectAsState()
    val conversation by store.conversation.slice.collectAsState()
    val session by store.session.slice.collectAsState()
    val clipboard = LocalClipboardManager.current
    val handoff = rememberArtifactHandoff { store.error.value = it }
    var source by rememberSaveable(route.key) { mutableStateOf(false) }
    var link by remember { mutableStateOf<String?>(null) }
    var leaving by remember { mutableStateOf<(() -> Unit)?>(null) }
    // The conversation knows the title while the viewer opens.
    val artifact =
        view.artifact?.takeIf { it.id == route.artifactId }
            ?: conversation.artifacts.firstOrNull { it.id == route.artifactId }
    val version = artifact?.versions?.firstOrNull { it.number == view.version }
    val document = view.document
    val kind = view.kind
    val file = document?.let {
        val type = Artifacts.mimeType(it)
        ArtifactFile(Attachments.filename(it.name, type), type, FilePaths.bytes(it))
    }
    /** Offers a link the result contains, with its address: its text may claim another. */
    fun offer(url: String) {
        link = ArtifactPages.webLink(url)
        if (link == null) store.error.value = "This link leads to nothing Dieter opens."
    }
    /** Pages can act once they are outside; say so first. */
    fun leave(action: () -> Unit) {
        if (kind.active) leaving = action else action()
    }
    val machine = session.machines.firstOrNull { it.id == view.daemon_id }?.display_name.orEmpty()
    val chrome =
        ScreenChrome(
            version?.title ?: artifact?.title ?: "Result",
            subtitle = artifact?.let { subtitle(it, version) }.orEmpty(),
            actions =
                listOfNotNull(
                    if (file != null)
                        ChromeAction("artifact-share", "Share", Glyph.SHARE) {
                            handoff.share(file)
                        }
                    else null,
                    if (artifact != null)
                        ChromeAction(
                            "artifact-menu",
                            "Result actions",
                            Glyph.MORE_HORIZONTAL,
                            menu =
                                listOfNotNull(
                                    fileActions(
                                        artifact,
                                        document,
                                        file,
                                        handoff,
                                        ::leave,
                                        openUrl,
                                    ) {
                                        clipboard.setText(AnnotatedString(it))
                                    },
                                    if (document != null && kind.hasSource)
                                        MenuSection(
                                            listOf(
                                                ChromeAction(
                                                    "artifact-source",
                                                    "View source",
                                                    Glyph.CODE,
                                                    checked = source,
                                                ) {
                                                    source = !source
                                                }
                                            )
                                        )
                                    else null,
                                    MenuSection(
                                            listOfNotNull(
                                                version
                                                    ?.message_id
                                                    ?.takeIf { it.isNotEmpty() }
                                                    ?.let { message ->
                                                        ChromeAction(
                                                            "artifact-reveal",
                                                            "Show in conversation",
                                                            Glyph.CHAT,
                                                        ) {
                                                            store.showInConversation(
                                                                cardId,
                                                                message,
                                                                artifact.id,
                                                                version.number,
                                                            )
                                                        }
                                                    },
                                                artifact.path
                                                    .takeIf { it.isNotEmpty() }
                                                    ?.let { path ->
                                                        ChromeAction(
                                                            "artifact-workspace",
                                                            "Open current file",
                                                            Glyph.FOLDER,
                                                        ) {
                                                            store.openWorkspaceFile(cardId, path)
                                                        }
                                                    },
                                            )
                                        )
                                        .takeIf { it.actions.isNotEmpty() },
                                ),
                        )
                    else null,
                ),
        )
    Screen(chrome) {
        val bottom = PaddingValues(bottom = padding.calculateBottomPadding())
        Column(Modifier.fillMaxSize().padding(top = padding.calculateTopPadding())) {
            if (artifact != null) VersionBar(store, artifact, view)
            if (view.notice.isNotEmpty())
                Banner(
                    "Not the presented version",
                    view.notice,
                    Modifier.padding(horizontal = ScreenMargin, vertical = 6.dp),
                    tone = Tone.WARNING,
                )
            Box(Modifier.weight(1f).fillMaxWidth()) {
                when {
                    document == null && view.error.isNotEmpty() -> Unavailable(store, view)
                    artifact != null && kind == ArtifactKind.ARTIFACT_KIND_LINK ->
                        LinkContent(
                            artifact,
                            machine,
                            bottom,
                            onOpen = { openUrl(artifact.url) },
                            onCopy = { clipboard.setText(AnnotatedString(artifact.url)) },
                        )
                    document == null || artifact == null || file == null ->
                        ContentSpinner("Loading result")
                    else ->
                        // Another version starts from its top, with its own zoom.
                        key(view.version, source) {
                            Content(
                                document,
                                if (source && kind.hasSource) ArtifactKind.ARTIFACT_KIND_CODE
                                else kind,
                                version?.title ?: artifact.title,
                                version?.line ?: 0,
                                bottom,
                                file,
                                handoff,
                                openLink = {
                                    store.openContentLink(it, ::offer, cardId, artifact.path)
                                },
                                offerLink = ::offer,
                            )
                        }
                }
            }
        }
    }
    link?.let { url ->
        ConfirmDialog(
            "Open this link?",
            url,
            "Open in browser",
            {
                link = null
                openUrl(url)
            },
            { link = null },
        )
    }
    leaving?.let { action ->
        ConfirmDialog(
            "Open in another app?",
            "Dieter shows this page with scripts and network off. Another app may run its " +
                "scripts and load content from the internet.",
            "Continue",
            {
                leaving = null
                action()
            },
            { leaving = null },
        )
    }
}

private fun subtitle(artifact: Artifact, version: ArtifactVersion?): String =
    if (artifact.url.isNotEmpty()) Artifacts.host(artifact.url)
    else
        listOf(artifact.kind_label, version?.size_label.orEmpty())
            .filter { it.isNotEmpty() }
            .joinToString(" · ")

private fun fileActions(
    artifact: Artifact,
    document: FileDocument?,
    file: ArtifactFile?,
    handoff: ArtifactHandoff,
    leave: (() -> Unit) -> Unit,
    openUrl: (String) -> Unit,
    copy: (String) -> Unit,
): MenuSection? {
    if (artifact.url.isNotEmpty())
        return MenuSection(
            listOfNotNull(
                if (artifact.machine_only) null
                else
                    ChromeAction("artifact-browser", "Open in browser", Glyph.OPEN) {
                        openUrl(artifact.url)
                    },
                ChromeAction("artifact-copy-link", "Copy link", Glyph.COPY) { copy(artifact.url) },
            )
        )
    if (document == null || file == null) return null
    return MenuSection(
        listOfNotNull(
            ChromeAction("artifact-save", "Save to device…", Glyph.PULL) { handoff.save(file) },
            handoff.open?.let { open ->
                ChromeAction("artifact-open", "Open with…", Glyph.OPEN) { leave { open(file) } }
            },
            if (document.binary) null
            else ChromeAction("artifact-copy", "Copy text", Glyph.COPY) { copy(document.content) },
        )
    )
}

@Composable
private fun Content(
    document: FileDocument,
    kind: ArtifactKind,
    title: String,
    line: Int,
    bottom: PaddingValues,
    file: ArtifactFile,
    handoff: ArtifactHandoff,
    openLink: (String) -> Unit,
    offerLink: (String) -> Unit,
) {
    // A viewer that cannot show the file leaves the ways to take it elsewhere.
    var failed by remember(document) { mutableStateOf<String?>(null) }
    val fallback: @Composable () -> Unit = {
        FileContent(
            document.name,
            failed
                ?: listOf(
                        FilePaths.typeLabel(document.name, document.mime_type),
                        ByteSizes.format(document.size),
                    )
                    .joinToString(" · "),
            onShare = { handoff.share(file) },
            onSave = { handoff.save(file) },
        )
    }
    if (failed != null) return fallback()
    when (kind) {
        ArtifactKind.ARTIFACT_KIND_MARKDOWN -> MarkdownContent(document.content, bottom, openLink)
        ArtifactKind.ARTIFACT_KIND_CODE,
        ArtifactKind.ARTIFACT_KIND_TEXT ->
            CodeContent(document.content, document.path, line, bottom)
        ArtifactKind.ARTIFACT_KIND_HTML ->
            Column(Modifier.fillMaxSize()) {
                SandboxNote(remember(document) { ArtifactPages.incomplete(document.content) })
                SandboxedPage(
                    remember(document) { ArtifactPages.page(document.content) },
                    Modifier.weight(1f).fillMaxWidth().testTag("artifact-page"),
                    onLink = offerLink,
                    onFailed = { failed = it },
                )
            }
        ArtifactKind.ARTIFACT_KIND_SVG ->
            SandboxedPage(
                remember(document, title) {
                    ArtifactPages.imagePage(FilePaths.bytes(document), title)
                },
                Modifier.fillMaxSize().testTag("artifact-page"),
                onLink = offerLink,
                onFailed = { failed = it },
            )
        ArtifactKind.ARTIFACT_KIND_IMAGE -> ImageContent(FilePaths.bytes(document), title, fallback)
        ArtifactKind.ARTIFACT_KIND_PDF ->
            PdfPages(
                FilePaths.bytes(document),
                title,
                bottom,
                Modifier.fillMaxSize().testTag("artifact-pdf"),
                onLink = offerLink,
                onFailed = { failed = it },
            )
        else -> fallback()
    }
}

/** What the preview of a page leaves out, always visible above it. */
@Composable
private fun SandboxNote(incomplete: Boolean) {
    Row(
        Modifier.fillMaxWidth()
            .background(palette.fill.copy(alpha = palette.fill.alpha * .6f))
            .padding(horizontal = ScreenMargin, vertical = 7.dp)
            .testTag("artifact-sandbox")
            .semantics(mergeDescendants = true) {},
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Icon(Glyph.LOCK, null, tint = palette.secondaryLabel, size = 14.dp)
        Text(
            if (incomplete) "Scripts and network are off, so parts of this page may be missing."
            else "Scripts and network are off.",
            style = type.caption,
            color = palette.secondaryLabel,
        )
    }
}

/** Steps through the versions; offers a newer one instead of replacing what is being read. */
@Composable
private fun VersionBar(store: MobileStore, artifact: Artifact, view: ArtifactSlice) {
    val versions = artifact.versions
    val latest = versions.lastOrNull()?.number ?: return
    val shown = view.version
    // Only a version that arrived while reading interrupts; opening an older one was a choice.
    var known by remember(artifact.id) { mutableIntStateOf(latest) }
    if (latest < 2 || shown < 1) return
    // Numbers have gaps at the front once old versions were dropped.
    val previous = versions.lastOrNull { it.number < shown }
    val next = versions.firstOrNull { it.number > shown }
    val now = rememberNow()
    val menu = rememberMenuState()
    fun step(to: Int) = store.artifacts.showVersion(to)
    Row(
        Modifier.fillMaxWidth()
            .padding(horizontal = ScreenMargin - 6.dp, vertical = 2.dp)
            .testTag("artifact-versions"),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        CircleButton(
            Glyph.CHEVRON_LEFT,
            "Previous version",
            { previous?.let { step(it.number) } },
            Modifier.testTag("artifact-previous"),
            enabled = previous != null,
        )
        MenuAnchor(menu, Modifier.weight(1f)) {
            val version = versions.firstOrNull { it.number == shown }
            Column(
                Modifier.fillMaxWidth()
                    .pressable(
                        onClick = {
                            menu.show(
                                listOf(
                                    MenuSection(
                                        versions.reversed().map {
                                            ChromeAction(
                                                "artifact-version-${it.number}",
                                                "Version ${it.number}",
                                                subtitle =
                                                    listOf(presentedAgo(it, now), it.size_label)
                                                        .filter(String::isNotEmpty)
                                                        .joinToString(" · "),
                                                checked = it.number == shown,
                                            ) {
                                                step(it.number)
                                            }
                                        }
                                    )
                                )
                            )
                        }
                    )
                    .heightIn(min = 44.dp)
                    .padding(vertical = 4.dp)
                    .semantics(mergeDescendants = true) { liveRegion = LiveRegionMode.Polite },
                horizontalAlignment = Alignment.CenterHorizontally,
                verticalArrangement = Arrangement.Center,
            ) {
                Text(
                    "Version $shown of $latest",
                    style = type.subheadline.copy(fontWeight = FontWeight.SemiBold),
                    color = palette.label,
                )
                Text(
                    listOf(
                            if (shown == latest) "Latest" else "Older version",
                            version?.let { presentedAgo(it, now) }.orEmpty(),
                        )
                        .filter { it.isNotEmpty() }
                        .joinToString(" · "),
                    style = type.caption,
                    color = palette.secondaryLabel,
                    textAlign = TextAlign.Center,
                )
            }
        }
        CircleButton(
            Glyph.CHEVRON_RIGHT,
            "Next version",
            { next?.let { step(it.number) } },
            Modifier.testTag("artifact-next"),
            enabled = next != null,
        )
    }
    if (view.newer_version > known)
        Banner(
            "Version ${view.newer_version} is ready",
            "You are still reading version $shown.",
            Modifier.padding(horizontal = ScreenMargin, vertical = 6.dp)
                .testTag("artifact-newer")
                .semantics { liveRegion = LiveRegionMode.Polite },
            glyph = Glyph.SPARKLES,
            actionLabel = "Show",
            onAction = { step(view.newer_version) },
            onDismiss = { known = view.newer_version },
        )
}

@Composable
private fun Unavailable(store: MobileStore, view: ArtifactSlice) {
    EmptyState(
        if (view.waiting) Glyph.OFFLINE else Glyph.FILE_PLAIN,
        if (view.waiting) "Waiting for the machine" else "Result unavailable",
        view.error,
        Modifier.padding(top = 40.dp).testTag("artifact-unavailable").semantics {
            liveRegion = LiveRegionMode.Polite
        },
    ) {
        if (view.version > 0)
            DButton(
                "Try again",
                store.artifacts::retry,
                Modifier.testTag("artifact-retry"),
                kind = ButtonKind.TONAL,
                glyph = Glyph.REFRESH,
            )
    }
}
