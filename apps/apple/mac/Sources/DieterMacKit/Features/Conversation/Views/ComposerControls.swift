import AppKit
import DieterClientAPI
import SwiftUI

/// Shared visual structure; each conversation keeps ownership of its draft and actions.
struct ComposerSurface<Content: View>: View {
    let focused: Bool
    let dropTargeted: Bool
    @ViewBuilder var content: () -> Content

    var body: some View {
        VStack(alignment: .leading, spacing: 0, content: content)
            .frame(maxWidth: .infinity, alignment: .leading)
            .dieterGlass(.regular, in: RoundedRectangle(cornerRadius: 9, style: .continuous))
            .overlay {
                RoundedRectangle(cornerRadius: 9, style: .continuous)
                    .stroke(
                        dropTargeted
                            ? DieterTheme.shell
                            : (focused ? DieterTheme.shellDeep.opacity(0.55) : .clear),
                        lineWidth: dropTargeted ? 1.5 : 1
                    )
                    .allowsHitTesting(false)
            }
            .animation(.easeOut(duration: 0.16), value: focused)
            .animation(.easeOut(duration: 0.12), value: dropTargeted)
    }
}

struct ComposerTextInput: View {
    let placeholder: String
    @Binding var text: String
    let focus: FocusState<Bool>.Binding

    var body: some View {
        TextField(placeholder, text: $text, axis: .vertical)
            .textFieldStyle(.plain)
            .font(.system(size: 14))
            .lineLimit(1...5)
            .focused(focus)
            .onKeyPress(.return, phases: .down) { press in
                Self.insertLineBreak(
                    shiftPressed: press.modifiers.contains(.shift),
                    responder: NSApp.keyWindow?.firstResponder
                ) ? .handled : .ignored
            }
            .padding(.horizontal, 16)
            .padding(.vertical, 10)
            .frame(minHeight: 44, alignment: .topLeading)
            .background {
                Color.clear
                    .contentShape(Rectangle())
                    .onTapGesture { focus.wrappedValue = true }
            }
    }

    /// AppKit's field editor treats Return as submission even for a vertical
    /// TextField. Explicitly use its multiline editing command so the binding,
    /// selection, undo, and native height all update together.
    static func insertLineBreak(shiftPressed: Bool, responder: NSResponder?) -> Bool {
        guard shiftPressed, let editor = responder as? NSTextView, editor.isEditable else { return false }
        editor.insertNewlineIgnoringFieldEditor(nil)
        return true
    }
}

struct ComposerToolbarMetrics {
    let width: CGFloat
    var compact: Bool { width < 360 }
}

/// Interactive controls are mounted once. Only their visual labels compact.
struct ComposerToolbar<Content: View>: View {
    @ViewBuilder var content: (ComposerToolbarMetrics) -> Content

    var body: some View {
        GeometryReader { geometry in
            let metrics = ComposerToolbarMetrics(width: geometry.size.width)
            HStack(spacing: metrics.compact ? 4 : 6) {
                content(metrics)
            }
            .font(.system(size: 11, weight: .medium))
            .foregroundStyle(DieterTheme.subtle)
            .controlSize(.small)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
        .frame(height: 30)
        .padding(.horizontal, 10)
        .padding(.bottom, 8)
    }
}

struct ComposerSelectionMenu<Content: View>: View {
    let title: String
    let symbol: String
    let help: String
    var compact = false
    var maximumWidth: CGFloat = 180
    @ViewBuilder var content: () -> Content

    var body: some View {
        Menu(content: content) {
            ComposerMenuLabelLayout(maximumWidth: maximumWidth) {
                HStack(spacing: 3) {
                    if compact {
                        Image(systemName: symbol).frame(width: 14)
                    } else {
                        Text(title).lineLimit(1).truncationMode(.tail)
                    }
                    Image(systemName: "chevron.down")
                        .font(.system(size: 7, weight: .semibold))
                        .foregroundStyle(.tertiary)
                }
            }
            .contentShape(Rectangle())
        }
        .menuStyle(.borderlessButton)
        .menuIndicator(.hidden)
        // Native Menu sizing does not propagate the custom label's minimum
        // through HStack negotiation. Reserve the hit area on the control too.
        .frame(minWidth: 28, minHeight: 28)
        .accessibilityLabel("\(help): \(title)")
        .quickHelp(help)
    }
}

/// Keep every selector clickable while allowing long names to truncate.
private struct ComposerMenuLabelLayout: Layout {
    let maximumWidth: CGFloat

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        guard let label = subviews.first else { return .zero }
        let ideal = label.sizeThatFits(.unspecified)
        // A high-priority model label must yield enough space for the other
        // selectors. Reporting zero minimum width lets HStack erase a provider
        // menu when Fast and additional provider options are both present.
        let width = max(28, min(ideal.width, maximumWidth, proposal.width ?? .infinity))
        return CGSize(width: width, height: max(28, ideal.height))
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        subviews.first?.place(
            at: CGPoint(x: bounds.minX, y: bounds.midY), anchor: .leading,
            proposal: ProposedViewSize(width: bounds.width, height: bounds.height)
        )
    }
}

struct ComposerAttachmentButton: View {
    let identifierPrefix: String
    let identity: String
    var isEnabled = true
    let onUpload: () -> Void
    var onCapture: (() -> Void)?
    @State private var presented = false

    var body: some View {
        Button {
            if onCapture == nil {
                onUpload()
            } else {
                presented = true
            }
        } label: {
            Image(systemName: "paperclip")
        }
        .buttonStyle(DieterIconButtonStyle())
        .disabled(!isEnabled)
        .accessibilityLabel("Attach")
        .accessibilityIdentifier("\(identifierPrefix).attach")
        .e2eTarget("\(identifierPrefix).attach")
        .quickHelp("Attach")
        .popover(isPresented: $presented) {
            VStack(alignment: .leading, spacing: 2) {
                Button {
                    presented = false
                    onUpload()
                } label: {
                    Label("Upload file…", systemImage: "doc.badge.plus")
                }
                .accessibilityIdentifier("\(identifierPrefix).attach.upload")
                .e2eTarget("\(identifierPrefix).attach.upload")
                if let onCapture {
                    Button {
                        presented = false
                        onCapture()
                    } label: {
                        Label("Take screenshot…", systemImage: "viewfinder")
                    }
                    .accessibilityIdentifier("\(identifierPrefix).attach.capture")
                    .e2eTarget("\(identifierPrefix).attach.capture")
                }
            }
            .buttonStyle(ComposerPopoverRowButtonStyle())
            .disabled(!isEnabled)
            .padding(6)
            .frame(minWidth: 210)
        }
        .onChange(of: identity) { _, _ in presented = false }
        .onDisappear { presented = false }
    }
}

/// Menu-like rows keep native button actions and accessibility inside a popover.
struct ComposerPopoverRowButtonStyle: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View {
        Row(configuration: configuration)
    }

    private struct Row: View {
        let configuration: Configuration
        @Environment(\.isEnabled) private var isEnabled
        @State private var hovered = false

        private var highlighted: Bool { isEnabled && (hovered || configuration.isPressed) }

        var body: some View {
            configuration.label
                .font(.system(size: 13))
                .foregroundStyle(highlighted ? Color.white : Color.primary)
                .padding(.horizontal, 9)
                .frame(maxWidth: .infinity, minHeight: 32, alignment: .leading)
                .background {
                    RoundedRectangle(cornerRadius: 5, style: .continuous)
                        .fill(highlighted ? Color.accentColor : Color.clear)
                        .overlay {
                            if isEnabled && configuration.isPressed {
                                RoundedRectangle(cornerRadius: 5, style: .continuous)
                                    .fill(Color.black.opacity(0.12))
                            }
                        }
                }
                .contentShape(Rectangle())
                .opacity(isEnabled ? 1 : 0.45)
                .onHover { hovered = $0 }
        }
    }
}

struct ComposerSendButton: View {
    let isEnabled: Bool
    var submitting = false
    var queuesMessage = false
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            Image(systemName: submitting ? "hourglass" : "arrow.up")
                .font(.system(size: 12, weight: .bold))
                .foregroundStyle(isEnabled ? Color.white : DieterTheme.tertiary)
                .frame(width: 30, height: 30)
                .background(isEnabled ? DieterTheme.primary : DieterTheme.elevated, in: Circle())
                .overlay(Circle().stroke(Color.white.opacity(isEnabled ? 0.14 : 0.055)))
                .shadow(color: DieterTheme.shellDeep.opacity(isEnabled ? 0.3 : 0), radius: 9, y: 3)
        }
        .buttonStyle(.plain)
        .disabled(!isEnabled)
        .quickHelp(queuesMessage ? "Queue" : "Send")
        .accessibilityLabel(queuesMessage ? "Queue message" : "Send message")
    }
}

/// The agent pickers of a composer as the core shows them: provider, model
/// (grouped by provider account where the agent has accounts, else a separate
/// account picker), reasoning effort, and the model's options. Each pick is a
/// choice the caller sends to the core.
struct AgentComposerMenus: View {
    let controls: ClientAgentControlsState
    let compact: Bool
    let identifierPrefix: String
    let identity: String
    let choose: (ClientAgentChoice.OneOf_Choice) -> Void

    var body: some View {
        ComposerSelectionMenu(
            title: controls.providerLabel, symbol: "cpu", help: "Provider", compact: compact, maximumWidth: 100
        ) {
            ForEach(controls.providers, id: \.id) { item in
                Button(item.name) { choose(.provider(item.id)) }
            }
        }
        .accessibilityLabel("Provider: \(controls.providerLabel)")
        .accessibilityIdentifier("\(identifierPrefix).provider")
        .e2eTarget("\(identifierPrefix).provider")
        .disabled(!controls.providerEnabled)
        if controls.modelGroups.isEmpty, !controls.accounts.isEmpty {
            ComposerSelectionMenu(
                title: controls.accountLabel, symbol: "person.crop.circle", help: "Account", compact: compact,
                maximumWidth: 100
            ) {
                ForEach(controls.accounts, id: \.id) { account in
                    Button {
                        choose(.account(account.id))
                    } label: {
                        if account.id == controls.selection.accountID {
                            Label(AccountOptionText.title(account), systemImage: "checkmark")
                        } else {
                            Text(AccountOptionText.title(account))
                        }
                    }
                    .disabled(!account.ready)
                }
            }
            .accessibilityLabel("Account: \(controls.accountLabel)")
            .accessibilityIdentifier("\(identifierPrefix).account")
            .e2eTarget("\(identifierPrefix).account", text: controls.accountLabel)
            .disabled(!controls.accountEnabled)
        } else if !controls.accountHint.isEmpty {
            // No account the agent may use, e.g. Oh My Pi without an allowed Claude login.
            Image(systemName: "person.crop.circle.badge.exclamationmark")
                .font(.system(size: 12, weight: .semibold))
                .foregroundStyle(DieterTheme.amber)
                .frame(width: 28, height: 28)
                .contentShape(Rectangle())
                .quickHelp(controls.accountHint)
                .accessibilityLabel(controls.accountHint)
                .accessibilityIdentifier("\(identifierPrefix).account-hint")
        }
        let modelTitle = AgentModelMenuText.title(controls)
        ComposerSelectionMenu(
            title: compact ? controls.modelLabel.replacingOccurrences(of: "GPT-", with: "") : modelTitle,
            symbol: "sparkles", help: "Model"
        ) {
            if controls.modelGroups.isEmpty {
                ForEach(controls.models, id: \.id) { item in
                    Button(item.name) { choose(.model(item.id)) }
                }
            } else {
                AgentModelGroupsMenuContent(
                    groups: controls.modelGroups, selectedModel: controls.selection.model,
                    selectedAccountID: controls.selection.accountID, modelEnabled: controls.modelEnabled
                ) { model, accountID in
                    choose(
                        .modelAccount(
                            .with {
                                $0.model = model
                                $0.accountID = accountID
                            }))
                }
            }
        }
        .accessibilityLabel("Model: \(modelTitle)")
        .accessibilityIdentifier("\(identifierPrefix).model")
        .e2eTarget("\(identifierPrefix).model")
        .disabled(!AgentModelMenuText.enabled(controls))
        .layoutPriority(1)
        if !controls.efforts.isEmpty {
            ComposerSelectionMenu(
                title: controls.effortLabel, symbol: "sparkles", help: "Reasoning", compact: compact,
                maximumWidth: 80
            ) {
                ForEach(controls.effortChoices, id: \.id) { effort in
                    Button(effort.name) { choose(.effort(effort.id)) }
                }
            }
            .accessibilityLabel("Reasoning: \(controls.effortLabel)")
            .accessibilityIdentifier("\(identifierPrefix).reasoning")
            .e2eTarget("\(identifierPrefix).reasoning")
            .disabled(!controls.effortEnabled)
        }
        ComposerProviderOptions(
            controls: controls, choose: choose, identity: identity, identifierPrefix: identifierPrefix
        )
        .e2eTarget("\(identifierPrefix).provider-options")
        .fixedSize()
    }
}

/// Fast remains directly accessible; other provider fields share one popover.
struct ComposerProviderOptions: View {
    let controls: ClientAgentControlsState
    let choose: (ClientAgentChoice.OneOf_Choice) -> Void
    let identity: String
    let identifierPrefix: String
    @State private var presented = false

    private func enabled(_ optionID: String) -> Bool { controls.optionEnabled[optionID] ?? false }

    var body: some View {
        let additionalOptions = (controls.options + controls.advancedOptions).filter {
            $0.id != controls.fastOptionID
        }
        HStack(spacing: 4) {
            if let fast = controls.options.first(where: { $0.id == controls.fastOptionID }) {
                ProviderOptionChip(option: fast, controls: controls, choose: choose, isEnabled: enabled(fast.id))
                    .e2eTarget("\(identifierPrefix).fast-mode")
            }
            if !additionalOptions.isEmpty || !controls.advisorModel.isEmpty {
                Button {
                    presented = true
                } label: {
                    Image(systemName: "slider.horizontal.3")
                        .frame(width: 28, height: 28)
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Provider options")
                .accessibilityIdentifier("\(identifierPrefix).additional-options")
                .e2eTarget("\(identifierPrefix).additional-options")
                .quickHelp("Provider options")
                .popover(isPresented: $presented) {
                    Form {
                        if !controls.advisorModel.isEmpty {
                            AgentAdvisorField(controls: controls, choose: choose)
                                .e2eTarget("\(identifierPrefix).advisor")
                        }
                        ForEach(additionalOptions, id: \.id) { option in
                            ProviderOptionField(option: option, controls: controls, compact: true, choose: choose)
                                .disabled(!enabled(option.id))
                                .e2eTarget("\(identifierPrefix).other-option.\(option.id)")
                        }
                    }
                    .formStyle(.grouped)
                    .frame(width: 320)
                    .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .onChange(of: identity) { _, _ in presented = false }
        .onChange(of: controls.options) { _, _ in presented = false }
        .onDisappear { presented = false }
    }
}

/// A model picker's groups as menu content: a section per provider account
/// headed by its label, plan and usage left, its current models, and its
/// earlier versions under "Older models". An account that cannot run here says
/// why and its models are disabled. Picking a model picks its account.
struct AgentModelGroupsMenuContent: View {
    let groups: [ClientAgentModelGroup]
    let selectedModel: String
    let selectedAccountID: String
    /// Models other than the selected one may be picked (a started
    /// conversation may keep its model but still change accounts).
    var modelEnabled = true
    let pick: (_ model: String, _ accountID: String) -> Void

    var body: some View {
        ForEach(groups, id: \.accountID) { group in
            Section(AgentModelMenuText.header(group)) {
                items(group.models, in: group)
                if !group.olderModels.isEmpty {
                    Menu("Older models") { items(group.olderModels, in: group) }
                }
                if !group.note.isEmpty {
                    Text(group.note)
                }
            }
        }
    }

    private func items(_ models: [ClientAgentPickerItem], in group: ClientAgentModelGroup) -> some View {
        ForEach(models, id: \.id) { item in
            let selected = item.id == selectedModel && group.accountID == selectedAccountID
            Toggle(item.name, isOn: Binding(get: { selected }, set: { _ in pick(item.id, group.accountID) }))
                // Quick Task's form uses switches. A native menu needs checkmark items.
                .toggleStyle(.automatic)
                .help(item.detail)
                .disabled(!group.ready || (!modelEnabled && item.id != selectedModel))
        }
    }
}

/// How model pickers grouped by account word their parts.
enum AgentModelMenuText {
    /// "Work · Claude Max · 62% left"; an account that cannot run here says
    /// why instead: "Lab · Not signed in on box".
    static func header(_ group: ClientAgentModelGroup) -> String {
        let detail = group.ready ? group.detail : group.reason
        return detail.isEmpty ? group.label : "\(group.label) · \(detail)"
    }

    /// The model alone while the picker offers one account (its section names
    /// it), else the account too: "Work · Opus 5.5".
    static func title(_ controls: ClientAgentControlsState) -> String {
        controls.modelGroups.count > 1 ? "\(controls.accountLabel) · \(controls.modelLabel)" : controls.modelLabel
    }

    /// A grouped picker still changes accounts when the model is fixed.
    static func enabled(_ controls: ClientAgentControlsState) -> Bool {
        controls.modelEnabled || (!controls.modelGroups.isEmpty && controls.accountEnabled)
    }
}

/// Oh My Pi's advisor: "Off", or a model of one of its accounts' groups.
struct AgentAdvisorField: View {
    let controls: ClientAgentControlsState
    let choose: (ClientAgentChoice.OneOf_Choice) -> Void

    /// The advisor model that turns it off (AgentControlsState.advisor_model).
    static let off = "off"

    var body: some View {
        LabeledContent("Advisor") {
            Menu {
                Toggle(
                    "Off",
                    isOn: Binding(
                        get: { controls.advisorModel == Self.off },
                        set: { _ in choose(.advisor(.with { $0.model = Self.off })) })
                )
                .toggleStyle(.automatic)
                AgentModelGroupsMenuContent(
                    groups: controls.advisorGroups, selectedModel: controls.advisorModel,
                    selectedAccountID: controls.advisorAccountID
                ) { model, accountID in
                    choose(
                        .advisor(
                            .with {
                                $0.model = model
                                $0.accountID = accountID
                            }))
                }
            } label: {
                Text(controls.advisorLabel).lineLimit(1)
            }
            .help(controls.advisorLabel)
        }
        .disabled(!controls.advisorEnabled)
        .quickHelp("Advisor")
        .accessibilityIdentifier("agent-fields.advisor")
    }
}
