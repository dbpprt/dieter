@file:OptIn(
    androidx.compose.material3.ExperimentalMaterial3Api::class,
    androidx.compose.foundation.layout.ExperimentalLayoutApi::class,
)

package com.getdieter.mobile.conversation

import androidx.compose.animation.*
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Checkbox
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.input.nestedscroll.NestedScrollConnection
import androidx.compose.ui.input.nestedscroll.NestedScrollSource
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.getdieter.api.v1.MCPConnection
import com.getdieter.api.v1.MCPReconnectRequest
import com.getdieter.api.v1.MessagePart
import com.getdieter.api.v1.ToolOutput
import com.getdieter.client.v1.*
import com.getdieter.mobile.app.*
import com.getdieter.mobile.artifacts.ArtifactCard
import com.getdieter.mobile.artifacts.NewResultPill
import com.getdieter.mobile.board.*
import com.getdieter.mobile.creation.*
import com.getdieter.mobile.design.*
import com.getdieter.mobile.design.Tone
import com.getdieter.mobile.desktop.desktop
import com.getdieter.mobile.navigation.*
import com.getdieter.mobile.platform.*
import com.getdieter.mobile.providers.SignInSheet
import com.getdieter.mobile.store.*
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.launch

@Composable
internal fun ConversationScreen(store: MobileStore, cardId: String, openUrl: (String) -> Unit) {
    val view by store.conversation.slice.collectAsState()
    val selected by store.conversation.selectedCard.collectAsState()
    var mcp by remember(cardId) { mutableStateOf(false) }
    var editing by remember { mutableStateOf(false) }
    val workspace by store.workspace.slice.collectAsState()
    val current = selected == cardId || view.card_id == cardId
    val card = view.card.takeIf { current }
    // The board already knows the title while the transcript loads.
    val known = card ?: workspace.cards.firstOrNull { it.id == cardId }
    val chat = known?.scope == "chat"
    val clipboard = LocalClipboardManager.current
    val subagents = view.conversation?.subagents.orEmpty()
    val chrome =
        ScreenChrome(
            known?.title?.ifBlank { null } ?: if (chat) "Chat" else "Conversation",
            subtitle =
                listOfNotNull(view.project?.name, if (chat) "Chat" else view.board?.name)
                    .filter { it.isNotBlank() }
                    .joinToString(" · "),
            actions =
                listOfNotNull(
                    if (current && view.artifacts.isNotEmpty())
                        ChromeAction(
                            "pane-results",
                            "Results (${view.artifacts.size})",
                            CardPane.RESULTS.glyph,
                        ) {
                            store.push(MobileRoute.Pane(cardId, CardPane.RESULTS))
                        }
                    else null,
                    // Chats and cards alike work in a worktree or the project directory.
                    ChromeAction("pane-changes", "Changes", Glyph.CHANGES) {
                        store.push(MobileRoute.Pane(cardId, CardPane.CHANGES))
                    },
                    ChromeAction(
                        "conversation-menu",
                        "Conversation actions",
                        Glyph.MORE_HORIZONTAL,
                        menu =
                            conversationMenu(
                                store,
                                view,
                                cardId,
                                subagents.size,
                                reconnect = { mcp = true },
                                copyId = { clipboard.setText(AnnotatedString(it)) },
                            ) {
                                editing = true
                            },
                    ),
                ),
        )
    Screen(chrome, listState = rememberLazyListState()) {
        if (!current || (view.loading && view.timeline.isEmpty())) {
            Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                Spinner(Modifier.size(28.dp))
            }
            return@Screen
        }
        Transcript(
            store,
            view,
            cardId,
            { store.openContentLink(it, openUrl, cardId) },
            padding,
            openUrl,
        )
    }
    if (mcp) MCPSheet(store, cardId, openUrl) { mcp = false }
    if (editing) card?.let { CardEditSheet(store, it) { editing = false } }
}

private fun conversationMenu(
    store: MobileStore,
    view: ConversationSlice,
    cardId: String,
    subagents: Int,
    reconnect: () -> Unit,
    copyId: (String) -> Unit,
    edit: () -> Unit,
): List<MenuSection> {
    val card = view.card?.takeIf { it.id == cardId }
    val panes =
        CardPane.entries.map { pane ->
            ChromeAction(
                "pane-${pane.name.lowercase()}",
                when (pane) {
                    CardPane.SUBAGENTS -> subagents
                    CardPane.RESULTS -> if (card == null) 0 else view.artifacts.size
                    else -> 0
                }.let { count -> if (count > 0) "${pane.title} ($count)" else pane.title },
                pane.glyph,
            ) {
                store.push(MobileRoute.Pane(cardId, pane))
            }
        }
    val agent = buildList {
        if (card?.provider == "codex")
            add(ChromeAction("mcp", "MCP connections", Glyph.REFRESH) { reconnect() })
        if (view.state?.can_start == true)
            add(ChromeAction("start", "Start agent", Glyph.PLAY) { store.conversation.start() })
        if (view.state?.can_halt == true)
            add(
                ChromeAction("stop", "Stop agent", Glyph.STOP, destructive = true) {
                    store.conversation.stop()
                }
            )
        add(
            ChromeAction("refresh", "Refresh", Glyph.REFRESH) {
                store.command(Command(refresh_conversation = RefreshConversation(cardId)))
            }
        )
    }
    // The agent's reviewer and memory apply from its next turn; a dream always has memory.
    val reviewer =
        view.state?.code_review?.let {
            ChromeAction(
                "code-review-switch",
                "Code review",
                Glyph.EYE,
                enabled = it.can_toggle,
                checked = it.enabled,
            ) {
                store.conversation.setCodeReview(!it.enabled)
            }
        }
    val memory =
        view.state
            ?.memory
            ?.takeIf { it.shown }
            ?.let {
                ChromeAction(
                    "memory-switch",
                    "Agent memory",
                    Glyph.HISTORY,
                    enabled = it.can_toggle,
                    checked = it.enabled,
                ) {
                    store.conversation.setMemory(!it.enabled)
                }
            }
    val capabilities =
        listOfNotNull(reviewer, memory).takeIf { it.isNotEmpty() }?.let { MenuSection(it) }
    val organize =
        card
            ?.let {
                listOf(
                    MenuSection(
                        listOf(ChromeAction("edit-${it.id}", "Edit…", Glyph.EDIT) { edit() })
                    )
                ) + cardMenuSections(store, it, copyId = copyId).drop(1)
            }
            .orEmpty()
    return listOfNotNull(MenuSection(panes), MenuSection(agent), capabilities) + organize
}

@Composable
private fun Transcript(
    store: MobileStore,
    view: ConversationSlice,
    selected: String,
    openUrl: (String) -> Unit,
    padding: PaddingValues,
    // Provider sign-in pages open directly, not as content links of the conversation.
    openWeb: (String) -> Unit,
) {
    val busy by store.busy.collectAsState()
    val drafts by store.conversation.draftTexts.collectAsState()
    val queueAction by store.conversation.queueAction.collectAsState()
    var draft by rememberSaveable(selected) { mutableStateOf(drafts[selected].orEmpty()) }
    LaunchedEffect(drafts[selected]) { if (draft.isEmpty()) draft = drafts[selected].orEmpty() }
    var agentSheet by remember(selected) { mutableStateOf(false) }
    var signingIn by rememberSaveable(selected) { mutableStateOf("") }
    var following by rememberSaveable(selected) { mutableStateOf(true) }
    var toolOutput by remember(selected) { mutableStateOf<ToolOutput?>(null) }
    val list = rememberLazyListState()
    val coroutine = rememberCoroutineScope()
    val clipboard = LocalClipboardManager.current
    var attachments by remember(selected) { mutableStateOf<List<MessagePart>>(emptyList()) }
    var sending by remember(selected) { mutableStateOf(false) }
    val shares by store.sharing.composerShares.collectAsState()
    // Items shared from another app wait here for this conversation's composer.
    LaunchedEffect(selected, shares[selected]) {
        store.sharing.takeComposerShare(selected)?.let { shared ->
            com.getdieter.core.composition.Attachments.appending(
                    attachments,
                    shared.attachments,
                )
                .fold({ attachments = it }, { store.error.value = it.message.orEmpty() })
            if (shared.text.isNotBlank())
                draft = listOf(draft, shared.text).filter { it.isNotBlank() }.joinToString("\n")
        }
    }
    val pick =
        rememberAttachmentPicker(
            { added ->
                com.getdieter.core.composition.Attachments.appending(attachments, added)
                    .fold({ attachments = it }, { store.error.value = it.message.orEmpty() })
            },
            { store.error.value = it },
        )
    val preview = rememberAttachmentViewer { store.error.value = it }
    // Only the person's own dragging detaches the transcript from new output.
    val userScroll =
        remember(list, selected) {
            object : NestedScrollConnection {
                override fun onPreScroll(available: Offset, source: NestedScrollSource): Offset {
                    if (source == NestedScrollSource.UserInput && available.y != 0f)
                        following = false
                    return Offset.Zero
                }
            }
        }
    // Scrolling back to the end attaches it again.
    LaunchedEffect(list, selected) {
        snapshotFlow { list.isScrollInProgress }
            .distinctUntilChanged()
            .drop(1)
            .collect { scrolling ->
                if (!scrolling && !following && list.layoutInfo.totalItemsCount > 0)
                    following = !list.canScrollForward
            }
    }
    // While following, stay at the measured end: new output, native text measurement and
    // keyboard changes can all remeasure the list after the transcript update. The scroll is
    // applied by the next measure pass, since this can resume while the list is laid out.
    LaunchedEffect(list, selected, following) {
        if (!following) return@LaunchedEffect
        snapshotFlow {
            if (!list.isScrollInProgress && list.canScrollForward) list.layoutInfo.totalItemsCount
            else 0
        }
            .collect { count -> if (count > 0) list.requestScrollToItem(count - 1) }
    }
    // A result that arrived while reading further up is offered, never scrolled to.
    val newest = view.artifacts.firstOrNull()
    val newestId = newest?.versions?.lastOrNull()?.presentation_id.orEmpty()
    var seenResult by remember(selected) { mutableStateOf(newestId) }
    LaunchedEffect(following, newestId) { if (following) seenResult = newestId }
    fun openArtifact(id: String, version: Int) = store.openArtifact(selected, id, version)
    // "Show in conversation" leads to the card, loading earlier messages until it is there.
    val reveal by store.artifacts.reveal.collectAsState()
    // The marked result and the row its card is on; no row for the cards above the first one.
    var revealed by remember(selected) { mutableStateOf<Pair<ArtifactReveal, String?>?>(null) }
    val target = reveal?.takeIf { it.cardId == selected }
    val revealRow = target?.row(view.timeline, view.unattached_artifacts)
    val earliest = view.timeline.firstOrNull()?.id
    var searchedFrom by remember(reveal) { mutableStateOf<String?>(null) }
    LaunchedEffect(reveal, revealRow, view.loading_earlier, earliest) {
        if (target == null) return@LaunchedEffect
        when {
            revealRow != null -> {
                following = false
                // Lets the transcript stop following its end first.
                withFrameNanos {}
                // The cards above the first row are the last item before it.
                val above =
                    listOf(
                            view.error.isNotBlank(),
                            view.has_earlier,
                            !view.state?.unsent_task.isNullOrBlank(),
                            view.unattached_artifacts.isNotEmpty(),
                        )
                        .count { it }
                list.scrollToItem(above + revealRow)
                revealed = target to view.timeline.getOrNull(revealRow)?.id
                store.artifacts.reveal.value = null
            }
            view.loading_earlier -> Unit
            view.has_earlier && searchedFrom != earliest -> {
                searchedFrom = earliest
                store.conversation.loadEarlier()
            }
            !view.loading -> {
                store.artifacts.reveal.value = null
                store.error.value = "The message that showed this result is not available."
            }
        }
    }
    LaunchedEffect(revealed) {
        if (revealed != null) {
            delay(2_500)
            revealed = null
        }
    }
    val state = view.state
    fun loadTool(step: TimelineStep) = store.action {
        val part =
            view.messages
                .firstOrNull { it.id == step.message_id }
                ?.parts
                ?.getOrNull(step.part_index) ?: return@action
        toolOutput =
            store.core
                .dispatch(
                    Command(
                        load_tool_output =
                            LoadToolOutput(
                                selected,
                                step.message_id,
                                part.tool_call_id,
                                part.payload_revision,
                            )
                    )
                )
                .tool_output
    }
    // Card and Glass composers float above the transcript, which scrolls on beneath them.
    val composerStyle by store.layout.composerStyle.collectAsState()
    val floating = !apple && !desktop && composerStyle != ComposerStyle.CLASSIC
    val transcript = rememberGlassBackdrop()
    var dockHeight by remember { mutableStateOf(0.dp) }
    val density = androidx.compose.ui.platform.LocalDensity.current
    val scrim = palette.background
    val dock: @Composable () -> Unit = {
        if (view.syncing) {
            Row(
                Modifier.fillMaxWidth()
                    .padding(horizontal = ScreenMargin, vertical = 8.dp)
                    .testTag("conversation-refreshing")
                    .semantics(mergeDescendants = true) {
                        contentDescription = "Refreshing conversation"
                    },
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Spinner(Modifier.size(14.dp))
                Text("Refreshing…", style = type.caption, color = palette.secondaryLabel)
            }
        }
        val queue = view.conversation?.queue.orEmpty()
        if (queue.isNotEmpty()) {
            // Keep pending input beside the composer, independent of transcript scrolling.
            // A long queue scrolls within its own bounded area so the input stays reachable.
            BoxWithConstraints(Modifier.fillMaxWidth().background(palette.background)) {
                Column(Modifier.fillMaxWidth().heightIn(max = minOf(220.dp, maxHeight * .4f))) {
                    if (queue.size > 1)
                        Text(
                            "${queue.size} queued messages",
                            Modifier.padding(horizontal = ScreenMargin, vertical = 4.dp),
                            style = type.footnote,
                            color = palette.secondaryLabel,
                        )
                    LazyColumn(
                        Modifier.fillMaxWidth().weight(1f, fill = false).testTag("composer-queue"),
                        contentPadding = PaddingValues(vertical = 6.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        items(queue, key = { it.id }) { queued ->
                            val action = queueAction?.takeIf { it.cardId == selected }
                            QueuedMessage(
                                queued.id,
                                queued.text.ifBlank {
                                    queued.parts
                                        .map { it.filename }
                                        .filter { it.isNotBlank() }
                                        .joinToString()
                                },
                                state = state?.queued_messages?.firstOrNull { it.id == queued.id },
                                action = action?.takeIf { it.messageId == queued.id },
                                enabled = action?.pending != true,
                                onEdit = {
                                    store.conversation.editQueued(queued.id) {
                                        draft = it.text
                                        attachments =
                                            it.parts.filter { part -> part.type != "text" }
                                    }
                                },
                                onRemove = { store.conversation.removeQueued(queued.id) },
                                onSteer = { store.conversation.sendNow(queued.id) },
                            )
                        }
                    }
                }
            }
        }
        Composer(
            store,
            view,
            selected,
            draft,
            onDraft = {
                draft = it
                store.conversation.saveDraft(selected, it)
            },
            attachments = attachments,
            onRemoveAttachment = { index ->
                attachments = attachments.filterIndexed { i, _ -> i != index }
            },
            onAttach = pick,
            busy = busy,
            sending = sending,
            bottomInset = padding.calculateBottomPadding(),
            onAgent = { agentSheet = true },
            style = if (floating) composerStyle else ComposerStyle.CLASSIC,
            backdrop = if (composerStyle == ComposerStyle.GLASS) transcript else null,
            onSend = {
                if (!sending) {
                    sending = true
                    val text = draft
                    val parts = attachments
                    store.action {
                        try {
                            store.conversation.send(text, selected, parts)
                            if (draft == text) draft = ""
                            if (attachments == parts) attachments = emptyList()
                            following = true
                        } finally {
                            sending = false
                        }
                    }
                }
            },
        )
    }
    Column(Modifier.fillMaxSize().imePadding()) {
        Box(Modifier.weight(1f)) {
            LazyColumn(
                Modifier.fillMaxSize()
                    .then(if (floating) Modifier.glassSource(transcript) else Modifier)
                    .nestedScroll(userScroll)
                    .testTag("conversation-timeline"),
                state = list,
                contentPadding =
                    PaddingValues(
                        top = padding.calculateTopPadding() + 8.dp,
                        bottom = 12.dp + if (floating) dockHeight else 0.dp,
                    ),
                verticalArrangement = Arrangement.spacedBy(14.dp),
            ) {
                if (view.error.isNotBlank())
                    item("error") {
                        Banner(
                            "Conversation unavailable",
                            view.error,
                            Modifier.padding(horizontal = ScreenMargin),
                            tone = Tone.DANGER,
                            actionLabel = "Retry",
                            onAction = {
                                store.command(
                                    Command(refresh_conversation = RefreshConversation(selected))
                                )
                            },
                        )
                    }
                if (view.has_earlier)
                    item("history") {
                        Box(Modifier.fillMaxWidth(), contentAlignment = Alignment.Center) {
                            DButton(
                                if (view.loading_earlier) "Loading…" else "Show earlier messages",
                                store.conversation::loadEarlier,
                                kind = ButtonKind.TONAL,
                                glyph = Glyph.HISTORY,
                                loading = view.loading_earlier,
                            )
                        }
                    }
                state
                    ?.unsent_task
                    ?.takeIf { it.isNotBlank() }
                    ?.let { task ->
                        item("unsent-task") {
                            UnsentTask(store, task, state.can_start, busy, openUrl)
                        }
                    }
                // Results of an older daemon, or from before the first message.
                if (view.unattached_artifacts.isNotEmpty())
                    item("results") {
                        Column(
                            Modifier.padding(horizontal = ScreenMargin),
                            verticalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            view.unattached_artifacts.forEach {
                                ArtifactCard(
                                    it,
                                    revealed =
                                        revealed?.let { (result, row) ->
                                            row == null && result.artifactId == it.artifact_id
                                        } ?: false,
                                ) {
                                    openArtifact(it.artifact_id, it.version)
                                }
                            }
                        }
                    }
                items(view.timeline, key = { it.id }) { row ->
                    TimelineRow(
                        row,
                        view,
                        openUrl,
                        onAttachment = preview,
                        onTool = ::loadTool,
                        onCopy = {
                            clipboard.setText(AnnotatedString(rowText(row, view)))
                        },
                        revealed = revealed?.takeIf { it.second == row.id }?.first?.artifactId,
                        onArtifact = { openArtifact(it.artifact_id, it.version) },
                    )
                }
                view.conversation
                    ?.task_plans
                    .orEmpty()
                    .filter { it.id in view.unattached_plan_ids }
                    .forEach { plan ->
                        item("plan-${plan.id}") {
                            TaskPlanCard(plan, Modifier.padding(horizontal = ScreenMargin))
                        }
                    }
                if (state?.working == true) item("working") { WorkingIndicator(state) }
                view.conversation?.provider_status?.let { provider ->
                    item("provider-status") {
                        Banner(
                            "Provider",
                            provider.message,
                            Modifier.padding(horizontal = ScreenMargin),
                            tone = Tone.WARNING,
                        )
                    }
                }
                state?.provider_notice?.let { notice ->
                    item("provider-notice") {
                        val choose = notice.action == "choose_account"
                        Banner(
                            notice.title,
                            "",
                            Modifier.padding(horizontal = ScreenMargin).testTag("provider-notice"),
                            tone = Tone.WARNING,
                            glyph = Glyph.KEY,
                            actionLabel =
                                when (notice.action) {
                                    "sign_in" -> "Sign in"
                                    "sign_in_again" -> "Sign in again"
                                    else -> "Choose account"
                                },
                            onAction = {
                                if (choose) agentSheet = true
                                else
                                    store.providers.signIn(notice.account_id, notice.daemon_id) {
                                        signingIn = it
                                    }
                            },
                            secondaryLabel = if (choose) null else "Choose account",
                            onSecondary = if (choose) null else ({ agentSheet = true }),
                        )
                    }
                }
                state?.memory?.dream?.let { dream ->
                    item("memory-dream") {
                        MemoryDreamBanner(store, dream, Modifier.padding(horizontal = ScreenMargin))
                    }
                }
                view.turn_failure?.let { failure ->
                    item("turn-failure") {
                        Banner(
                            "The turn failed",
                            failure.summary,
                            Modifier.padding(horizontal = ScreenMargin),
                            tone = Tone.DANGER,
                            actionLabel = if (failure.retryable) "Retry" else null,
                            onAction =
                                if (failure.retryable) store.conversation::retryTurn else null,
                        )
                    }
                }
                item("end") { Spacer(Modifier.height(1.dp)) }
            }
            if (newest != null && !following && newestId != seenResult)
                NewResultPill(
                    newest,
                    Modifier.align(Alignment.BottomCenter)
                        .padding(bottom = 62.dp + if (floating) dockHeight else 0.dp),
                ) {
                    seenResult = newestId
                    openArtifact(newest.id, 0)
                }
            JumpToLatest(
                !following,
                Modifier.align(Alignment.BottomCenter)
                    .padding(bottom = 10.dp + if (floating) dockHeight else 0.dp),
            ) {
                val jump = {
                    following = true
                    store.command(Command(return_to_latest = ReturnToLatest(selected)))
                    coroutine.launch {
                        if (list.layoutInfo.totalItemsCount > 0)
                            list.animateScrollToItem(list.layoutInfo.totalItemsCount - 1)
                    }
                    Unit
                }
                if (apple)
                    CircleButton(
                        Glyph.ARROW_DOWN,
                        "Jump to latest",
                        jump,
                        Modifier.shadow(
                                6.dp,
                                CircleShape,
                                ambientColor = androidx.compose.ui.graphics.Color.Black.copy(.15f),
                                spotColor = androidx.compose.ui.graphics.Color.Black.copy(.15f),
                            )
                            .background(palette.cell, CircleShape)
                            .border(.5.dp, palette.separator.copy(.4f), CircleShape),
                        size = 40.dp,
                    )
                else
                    androidx.compose.material3.SmallFloatingActionButton(
                        jump,
                        Modifier.semantics { contentDescription = "Jump to latest" },
                        containerColor = colors.surfaceContainerHighest,
                    ) {
                        Icon(Glyph.ARROW_DOWN, null, size = 24.dp)
                    }
            }
            if (floating)
                Box(
                    Modifier.align(Alignment.BottomCenter)
                        .fillMaxWidth()
                        .onSizeChanged { dockHeight = with(density) { it.height.toDp() } }
                        // Fades the transcript out under the composer, more for the raised card.
                        .drawBehind {
                            drawRect(
                                androidx.compose.ui.graphics.Brush.verticalGradient(
                                    0f to scrim.copy(alpha = 0f),
                                    .45f to
                                        scrim.copy(
                                            alpha =
                                                if (composerStyle == ComposerStyle.GLASS) .35f
                                                else .8f
                                        ),
                                    1f to
                                        scrim.copy(
                                            alpha =
                                                if (composerStyle == ComposerStyle.GLASS) .55f
                                                else .96f
                                        ),
                                )
                            )
                        }
                ) {
                    Column { dock() }
                }
        }
        if (!floating) dock()
    }
    if (agentSheet)
        Sheet("Agent", { agentSheet = false }, size = SheetSize.MEDIUM) {
            AgentSettings(view.state?.agent) {
                store.command(Command(choose_agent = ChooseAgent(selected, it)))
            }
        }
    toolOutput?.let { tool -> ToolOutputSheet(tool) { toolOutput = null } }
    if (signingIn.isNotEmpty()) SignInSheet(store, signingIn, openWeb) { signingIn = "" }
}

private fun rowText(row: TimelineItem, view: ConversationSlice) =
    row.groups
        .flatMap { it.steps }
        .filter { it.kind == TimelineStepKind.TIMELINE_STEP_KIND_TEXT }
        .joinToString("\n\n") { step ->
            step.text.ifEmpty {
                view.messages
                    .firstOrNull { it.id == step.message_id }
                    ?.parts
                    ?.getOrNull(step.part_index)
                    ?.text
                    .orEmpty()
            }
        }

@Composable
private fun UnsentTask(
    store: MobileStore,
    task: String,
    canStart: Boolean,
    busy: Boolean,
    openUrl: (String) -> Unit,
) {
    ContentCard(Modifier.padding(horizontal = ScreenMargin)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Icon(Glyph.DOC_TEXT, null, tint = palette.secondaryLabel, size = 18.dp)
            Spacer(Modifier.width(8.dp))
            Text("Task", Modifier.weight(1f), style = type.headline, color = palette.label)
            if (canStart)
                DButton(
                    "Start",
                    store.conversation::start,
                    glyph = Glyph.PLAY,
                    enabled = !busy,
                    modifier = Modifier.testTag("start-task"),
                )
        }
        Spacer(Modifier.height(8.dp))
        RichText(task, openUrl)
    }
}

@Composable
private fun WorkingIndicator(state: ConversationState) {
    Row(
        Modifier.fillMaxWidth().padding(horizontal = ScreenMargin + 2.dp).semantics(
            mergeDescendants = true
        ) {},
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Spinner(Modifier.size(16.dp))
        Spacer(Modifier.width(10.dp))
        Text(
            state.live_activity.ifEmpty { "Working…" },
            style = type.subheadline,
            color = palette.secondaryLabel,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun QueuedMessage(
    id: String,
    text: String,
    state: QueuedMessageState?,
    action: QueueActionState?,
    enabled: Boolean,
    onEdit: () -> Unit,
    onRemove: () -> Unit,
    onSteer: () -> Unit,
) {
    val pending = action?.pending == true
    val stopping = state?.stopping == true
    val sendingNow = pending && action.action == QueueAction.SEND_NOW
    val status =
        when {
            action?.phase == QueueActionPhase.WAITING ->
                when (action.action) {
                    QueueAction.SEND_NOW -> "Waiting to send…"
                    QueueAction.EDIT -> "Waiting to edit…"
                    QueueAction.REMOVE -> "Waiting to remove…"
                }
            action?.phase == QueueActionPhase.SENDING ->
                when (action.action) {
                    QueueAction.SEND_NOW -> "Requesting send now…"
                    QueueAction.EDIT -> "Returning to composer…"
                    QueueAction.REMOVE -> "Removing…"
                }
            action?.phase == QueueActionPhase.STOPPING || stopping -> "Waiting for agent to stop…"
            else -> state?.delivery_label.orEmpty()
        }
    Column(
        Modifier.fillMaxWidth().padding(horizontal = ScreenMargin),
        horizontalAlignment = Alignment.End,
    ) {
        Box(
            Modifier.widthIn(max = 520.dp)
                .fillMaxWidth(.85f)
                .clip(RoundedCornerShape(20.dp))
                .border(1.dp, palette.separator, RoundedCornerShape(20.dp))
                .padding(horizontal = 14.dp, vertical = 10.dp)
        ) {
            Text(
                text,
                style = type.body,
                color = palette.secondaryLabel,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
        Row(
            Modifier.padding(top = 8.dp).testTag("queue-status-$id").semantics(
                mergeDescendants = true
            ) {
                liveRegion = LiveRegionMode.Polite
            },
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            if (pending || stopping || state?.pending_delivery == true)
                Spinner(Modifier.size(13.dp))
            else Icon(Glyph.CLOCK, null, tint = palette.secondaryLabel, size = 13.dp)
            Text(status, style = type.footnote, color = palette.secondaryLabel)
        }
        if (sendingNow || stopping)
            Text(
                "The current turn must stop before this message starts.",
                Modifier.padding(top = 4.dp),
                style = type.caption,
                color = palette.secondaryLabel,
            )
        action
            ?.error
            ?.takeIf { it.isNotBlank() }
            ?.let {
                Text(
                    it,
                    Modifier.padding(top = 6.dp).semantics { liveRegion = LiveRegionMode.Polite },
                    style = type.footnote,
                    color = palette.destructive,
                )
            }
        FlowRow(
            Modifier.padding(top = 6.dp),
            horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.End),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            DButton(
                "Edit",
                onEdit,
                Modifier.heightIn(min = 44.dp).testTag("queue-edit-$id"),
                kind = ButtonKind.PLAIN,
                enabled = enabled && state?.can_edit == true,
                loading = pending && action.action == QueueAction.EDIT,
            )
            DButton(
                "Remove",
                onRemove,
                Modifier.heightIn(min = 44.dp).testTag("queue-remove-$id"),
                kind = ButtonKind.PLAIN,
                enabled = enabled && state?.can_remove == true,
                loading = pending && action.action == QueueAction.REMOVE,
            )
            if (state?.can_send_now == true || sendingNow)
                DButton(
                    if (sendingNow) "Sending…" else "Send now",
                    onSteer,
                    Modifier.heightIn(min = 44.dp).testTag("queue-send-now-$id"),
                    kind = ButtonKind.TONAL,
                    glyph = Glyph.ARROW_UP,
                    enabled = enabled && state?.can_send_now == true,
                    loading = sendingNow,
                )
        }
    }
}

@Composable
private fun JumpToLatest(visible: Boolean, modifier: Modifier, content: @Composable () -> Unit) {
    AnimatedVisibility(
        visible,
        modifier,
        enter = fadeIn() + scaleIn(initialScale = .8f),
        exit = fadeOut() + scaleOut(targetScale = .8f),
    ) {
        content()
    }
}

@Composable
private fun MCPSheet(
    store: MobileStore,
    cardId: String,
    openUrl: (String) -> Unit,
    dismiss: () -> Unit,
) {
    val scope = rememberCoroutineScope()
    var rows by remember(cardId) { mutableStateOf<List<MCPConnection>>(emptyList()) }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf(false) }
    fun request(action: String, row: MCPConnection? = null, callback: String = "") {
        if (busy) return
        busy = true
        error = false
        scope.launch {
            try {
                val input =
                    MCPReconnectRequest(
                        card_id = cardId,
                        action = action,
                        server = row?.server.orEmpty(),
                        login_id = row?.login_id.orEmpty(),
                        callback = callback,
                        approve_operation =
                            if (action == "finish") row?.pending?.operation_id.orEmpty() else "",
                    )
                rows =
                    store.core
                        .dispatch(Command(mcp_reconnect = input))
                        .mcp_connections!!
                        .connections
            } catch (cancelled: kotlinx.coroutines.CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                error = true
            } finally {
                busy = false
            }
        }
    }
    LaunchedEffect(cardId) { request("status") }
    Sheet("MCP connections", dismiss) {
        if (error) Text("Couldn’t complete sign-in. Refresh to check the connection.")
        if (busy) Text("Checking…")
        if (!busy && !error && rows.isEmpty()) Text("No configured OAuth servers.")
        rows.forEach { row ->
            key(row.server, row.login_id) {
                Text(row.server + " · " + row.status)
                if (row.operation_status.isNotEmpty()) Text(row.operation_status)
                if (row.login_id.isNotEmpty()) {
                    var value by remember { mutableStateOf("") }
                    var approved by remember { mutableStateOf(false) }
                    row.pending?.let { operation ->
                        Text("Pending operation · " + operation.tool)
                        Text(operation.arguments_json)
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            Checkbox(approved, { approved = it })
                            Text("Run this operation once after sign-in")
                        }
                    }
                    TextButton({ openUrl(row.authorization_url) }) { Text("Open approval page") }
                    Text(
                        "After approval, copy the full localhost address here even if the page fails to load. Keep it out of chat."
                    )
                    OutlinedTextField(
                        value,
                        { value = it },
                        singleLine = true,
                        label = { Text("Finish sign-in") },
                        visualTransformation =
                            androidx.compose.ui.text.input.PasswordVisualTransformation(),
                        keyboardOptions =
                            androidx.compose.foundation.text.KeyboardOptions(
                                keyboardType = androidx.compose.ui.text.input.KeyboardType.Password
                            ),
                    )
                    TextButton(
                        {
                            request("finish", row, value.trim())
                            value = ""
                        },
                        enabled = !busy && value.isNotBlank() && (row.pending == null || approved),
                    ) {
                        Text("Finish sign-in")
                    }
                    TextButton(
                        {
                            value = ""
                            request("cancel", row)
                        },
                        enabled = !busy,
                    ) {
                        Text("Cancel sign-in")
                    }
                } else if (row.status != "Sign-in in progress" && row.status != "Connected") {
                    TextButton({ request("start", row) }, enabled = !busy) { Text("Reconnect") }
                }
            }
        }
        TextButton({ request("status") }, enabled = !busy) { Text("Refresh") }
    }
}
