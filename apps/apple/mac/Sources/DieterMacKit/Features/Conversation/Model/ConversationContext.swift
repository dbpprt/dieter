import AppKit
import DieterAPI
import DieterClientAPI
import Foundation
import Observation

/// The conversation surface receives only its feature models and explicit app
/// commands. It cannot access connections, replication internals or other routes.
@MainActor @Observable
final class ConversationContext {
    let model: ConversationModel
    let composer: ComposerModel
    let worktreeChanges: WorktreeChangesModel
    let content = ConversationContentModel()
    @ObservationIgnored var card: () -> Dieter_V1_Card?
    @ObservationIgnored var catalog: () -> Dieter_V1_HarnessCatalog
    @ObservationIgnored var projectID: () -> String
    @ObservationIgnored var pendingMessage: (String) -> Bool
    @ObservationIgnored var acceptedItem: (String) -> Bool
    @ObservationIgnored var failedItem: (String) -> Bool
    @ObservationIgnored var creationError: (String) -> String?

    init(
        model: ConversationModel, composer: ComposerModel, worktreeChanges: WorktreeChangesModel,
        card: @escaping () -> Dieter_V1_Card?, catalog: @escaping () -> Dieter_V1_HarnessCatalog,
        projectID: @escaping () -> String,
        pendingMessage: @escaping (String) -> Bool, acceptedItem: @escaping (String) -> Bool,
        failedItem: @escaping (String) -> Bool, creationError: @escaping (String) -> String?
    ) {
        self.model = model; self.composer = composer; self.worktreeChanges = worktreeChanges
        self.card = card; self.catalog = catalog; self.projectID = projectID
        self.pendingMessage = pendingMessage; self.acceptedItem = acceptedItem; self.failedItem = failedItem;
        self.creationError = creationError
    }
    var selectedCard: Dieter_V1_Card? { card() }
    /// The card the conversation shows: the selected one, else the loaded detail's.
    var shownCard: Dieter_V1_Card? { selectedCard ?? selectedDetail?.card }
    /// The shown conversation's project name, for its Changes; "Project" until known.
    var shownProjectName: String {
        let name = selectedDetail?.project.name ?? ""
        return name.isEmpty ? "Project" : name
    }
    var selectedProjectID: String { projectID() }
    var harnessCatalog: Dieter_V1_HarnessCatalog { catalog() }
    var workspaceToast: WorkspaceToast? { worktreeChanges.workspaceToast }
    func isPendingMessage(_ id: String) -> Bool { pendingMessage(id) }
    func isAcceptedOutboxItem(_ id: String) -> Bool { acceptedItem(id) }
    func isFailedOutboxItem(_ id: String) -> Bool { failedItem(id) }
    func failedCreationError(_ id: String) -> String? { creationError(id) }
    var conversation: Dieter_V1_ConversationSnapshot? { model.conversation }
    var conversationError: String? { model.conversationError }
    var conversationHistoryHasMore: Bool { model.conversationHistoryHasMore }
    var conversationHistoryLoading: Bool { model.conversationHistoryLoading }
    var conversationHistoryTotal: Int { model.conversationHistoryTotal }
    var conversationLastRefreshedAt: Date? { model.conversationLastRefreshedAt }
    var conversationLoading: Bool { model.conversationLoading }
    var conversationMessages: [Dieter_V1_UiMessage] { model.conversationMessages }
    var conversationPresentationRevision: Int { model.conversationPresentationRevision }
    var conversationSyncing: Bool { model.conversationSyncing }
    var selectedCardID: String? { model.selectedCardID }
    var selectedChatID: String? { model.selectedChatID }
    var selectedDetail: Dieter_V1_CardDetail? { model.selectedDetail }
    /// The composer's agent pickers as the core shows them; nil until the
    /// conversation's card and machine are known.
    var agentControls: ClientAgentControlsState? { model.chrome.agent }
    @ObservationIgnored var onChooseAgent: (ClientAgentChoice.OneOf_Choice) async -> Void = { _ in }
    /// Changes the composer's agent; the core checks the pickers allow it.
    func chooseAgent(_ choice: ClientAgentChoice.OneOf_Choice) async { await onChooseAgent(choice) }
    /// The account the next message runs on cannot run on the conversation's
    /// machine; the composer holds the message and the timeline says why.
    var accountBlocked: Bool { agentControls?.accountBlocked ?? false }
    /// Why the conversation's account cannot run now; nil while it can.
    var providerNotice: ClientProviderNotice? {
        let state = model.state
        return state.hasProviderNotice ? state.providerNotice : nil
    }
    @ObservationIgnored var onProviderSignIn: (_ accountID: String, _ daemonID: String) async -> Void = { _, _ in }
    /// Signs the notice's account in on its machine, in the sign-in sheet.
    func signInProvider(_ notice: ClientProviderNotice) async {
        await onProviderSignIn(notice.accountID, notice.daemonID)
    }
    var composerText: String {
        get { composer.draft.text }
        set { composer.draft.text = newValue }
    }
    var composerAttachments: [Dieter_V1_MessagePart] {
        get { composer.draft.attachments }
        set { composer.draft.attachments = newValue }
    }
    /// The conversation's code reviewer: its switch and whether "Review
    /// changes" can start a review; nil until the conversation's card is known.
    var codeReview: ClientConversationCodeReview? { model.chrome.codeReview }
    /// Switches the conversation's code reviewer; it applies from the agent's next turn.
    func setCodeReview(enabled: Bool) async {
        do { try await model.setCodeReview(enabled: enabled) } catch { show(error) }
    }
    /// Asks the code reviewer to review the conversation's changes now.
    func startCodeReview() async {
        do { try await model.startCodeReview() } catch { show(error) }
    }
    /// The conversation's agent memory: its switch, and a dream conversation's
    /// dream; nil until the conversation's card is known.
    var memory: ClientConversationMemory? { model.chrome.memory }
    /// Switches the conversation's agent memory; it applies from the agent's next turn.
    func setMemory(enabled: Bool) async {
        do { try await model.setMemory(enabled: enabled) } catch { show(error) }
    }
    /// Applies, discards or undoes the dream conversation's dream.
    func reviewDream(_ action: MemoryDreamAction) async {
        do { try await model.reviewDream(action) } catch { show(error) }
    }
    /// Shows the conversation's Changes with `path` selected, e.g. a code review finding's file.
    func openChange(path: String) {
        let id = selectedCardID ?? selectedChatID ?? ""
        guard !id.isEmpty else { return }
        content.showChanges(path: path, conversationID: id)
        if !content.isPresented(for: id) { worktreeChanges.show(path: path) }
    }
    /// Opens the agent channel of `projectID` on the conversation's machine.
    @ObservationIgnored var onOpenChannel: (String) -> Void = { _ in }
    func openChannel(projectID: String) { onOpenChannel(projectID) }
    @ObservationIgnored var onAddAttachments: ([URL]) -> Void = { _ in }
    func addAttachments(_ urls: [URL]) { onAddAttachments(urls) }
    @ObservationIgnored var onAddPastedAttachments: ([NSItemProvider]) -> Void = { _ in }
    func addPastedAttachments(_ providers: [NSItemProvider]) { onAddPastedAttachments(providers) }
    @ObservationIgnored var onArchive: (Dieter_V1_Card, Bool) async -> Void = { _, _ in }
    func archive(_ card: Dieter_V1_Card, archived: Bool) async { await onArchive(card, archived) }
    @ObservationIgnored var onAttachPasteboard: (NSPasteboard) -> Bool = { _ in false }
    func attachPasteboard(_ pasteboard: NSPasteboard) -> Bool { onAttachPasteboard(pasteboard) }
    @ObservationIgnored var onStart: (Dieter_V1_Card) async -> Void = { _ in }
    func start(_ card: Dieter_V1_Card) async { await onStart(card) }
    @ObservationIgnored var onMCP: (Dieter_V1_MCPReconnectRequest) async -> Dieter_V1_MCPConnections? = { _ in nil }
    @ObservationIgnored var onCancel: (Dieter_V1_Card) async -> Void = { _ in }
    func cancel(_ card: Dieter_V1_Card) async { await onCancel(card) }
    @ObservationIgnored var onCloseConversation: () -> Void = {}
    func closeConversation() { onCloseConversation() }
    @ObservationIgnored var onDiscardOutboxItem: (String) async -> Void = { _ in }
    func discardOutboxItem(_ id: String) async { await onDiscardOutboxItem(id) }
    @ObservationIgnored var onFork: (Dieter_V1_Card) async -> Void = { _ in }
    func fork(_ card: Dieter_V1_Card) async { await onFork(card) }
    @ObservationIgnored var onLoadEarlierMessages: () async -> Bool = { false }
    func loadEarlierMessages() async -> Bool { await onLoadEarlierMessages() }
    @ObservationIgnored var onOpenConversation: (String, Bool) async -> Void = { _, _ in }
    func openConversation(cardID: String, chat: Bool) async { await onOpenConversation(cardID, chat) }
    @ObservationIgnored var onOpenWorkspaceFiles: (Dieter_V1_Card) async -> Void = { _ in }
    func openWorkspaceFiles(card: Dieter_V1_Card) async { await onOpenWorkspaceFiles(card) }
    @ObservationIgnored var onOpenWorkspaceTerminal: (Dieter_V1_Card) async -> Void = { _ in }
    func openWorkspaceTerminal(card: Dieter_V1_Card) async { await onOpenWorkspaceTerminal(card) }
    @ObservationIgnored var onPin: (Dieter_V1_Card, Bool) async -> Void = { _, _ in }
    func pin(_ card: Dieter_V1_Card, pinned: Bool) async { await onPin(card, pinned) }
    @ObservationIgnored var onRetryFailedTurn: (ClientTurnFailure) async -> Bool = { _ in false }
    func retryFailedTurn(_ failure: ClientTurnFailure) async -> Bool { await onRetryFailedTurn(failure) }
    @ObservationIgnored var onRetryOutboxItem: (String) async -> Void = { _ in }
    func retryOutboxItem(_ id: String) async { await onRetryOutboxItem(id) }
    @ObservationIgnored var onRemoveQueuedMessage: (Dieter_V1_QueuedMessage, Bool) async -> Bool = { _, _ in false }
    func removeQueuedMessage(_ message: Dieter_V1_QueuedMessage, edit: Bool) async -> Bool {
        await onRemoveQueuedMessage(message, edit)
    }
    @ObservationIgnored var onSteer: (String) async -> Void = { _ in }
    /// Lets the queued message `messageID` interrupt the running turn now.
    func steer(messageID: String) async { await onSteer(messageID) }
    @ObservationIgnored var onSendComposer: () async -> Void = {}
    func sendComposer() async { await onSendComposer() }
    @ObservationIgnored var onShow: (Error) -> Void = { _ in }
    func show(_ error: Error) { onShow(error) }
    @ObservationIgnored var onToolOutput: (String, String, String) async throws -> Dieter_V1_ToolOutput? = { _, _, _ in
        nil
    }
    func toolOutput(messageID: String, toolCallID: String, revision: String) async throws -> Dieter_V1_ToolOutput? {
        try await onToolOutput(messageID, toolCallID, revision)
    }
}
