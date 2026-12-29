import DieterClientAPI
import SwiftUI

/// "Review changes": the code reviewer reviews the conversation's changes
/// now, one review at a time; the review shows in the transcript. Absent
/// outside a conversation and until the conversation's card is known.
struct ReviewChangesButton: View {
    @Environment(ConversationContext.self) private var context: ConversationContext?
    var iconOnly = false
    var size: CGFloat = 30
    var selectedPath = ""
    var selectedCommit = ""
    @State private var choosing = false

    var body: some View {
        if let context, let review = context.codeReview {
            let title = review.running ? "Reviewing changes…" : "Review changes"
            Button {
                choosing = true
            } label: {
                if iconOnly {
                    Label(title, systemImage: "eye").labelStyle(.iconOnly)
                } else {
                    Label(title, systemImage: "eye").lineLimit(1).fixedSize()
                }
            }
            .buttonStyle(DieterBarButtonStyle(shape: iconOnly ? .circle : .capsule, size: size))
            .disabled(!review.canStart)
            .help(
                review.running
                    ? "The code reviewer is reviewing these changes" : "Ask the code reviewer to review these changes"
            )
            .accessibilityLabel(title)
            .accessibilityIdentifier("review-changes")
            .e2eTarget("review-changes")
            .sheet(isPresented: $choosing) {
                ReviewTargetSheet(
                    model: context.model, cardID: context.model.observedCardID ?? "", selectedPath: selectedPath,
                    selectedCommit: selectedCommit)
            }
        }
    }
}

private struct ReviewTargetSheet: View {
    @Environment(\.dismiss) private var dismiss
    let model: ConversationModel
    let cardID: String
    let selectedPath: String
    let selectedCommit: String
    @State private var kind = "workspace"
    @State private var base = ""
    @State private var head = "HEAD"
    @State private var worktree = ""
    @State private var paths = ""
    @State private var focus = ""
    @State private var busy = false
    @State private var error = ""
    @State private var result: ClientResult?
    @State private var linked: [String] = []

    private var request: ClientCodeReviewStart {
        .with {
            $0.cardID = cardID
            $0.target.kind = kind
            $0.target.paths = paths.components(separatedBy: .newlines).filter { !$0.isEmpty }
            if kind == "commit" || kind == "branch" { $0.target.head = head }
            if kind == "working" || kind == "branch" { $0.target.base = base }
            if kind == "working" { $0.target.worktree = worktree }
            $0.focus = focus
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Review changes").font(.title2.bold())
            Picker("Compare", selection: $kind) {
                Text("Card workspace").tag("workspace")
                Text("Local edits").tag("working")
                Text("Commit").tag("commit")
                Text("Branch").tag("branch")
            }.pickerStyle(.segmented).labelsHidden()
            if kind == "workspace" {
                Text(
                    "A shared checkout includes everyone’s uncommitted changes. A managed worktree also includes branch commits."
                ).foregroundStyle(.secondary)
            }
            if !selectedCommit.isEmpty {
                Button("Review this commit · \(selectedCommit.prefix(10))") {
                    kind = "commit"; head = selectedCommit; paths = ""
                }
            } else if !selectedPath.isEmpty {
                Button("Use selected file · \(selectedPath)") { paths = selectedPath }.lineLimit(1)
            }
            if kind == "working" {
                HStack {
                    TextField("Linked worktree under the card root (optional)", text: $worktree)
                    if !linked.isEmpty {
                        Menu("Choose…") {
                            Button("Card workspace") { worktree = "" }
                            ForEach(linked, id: \.self) { path in
                                Button(path) { worktree = path }
                            }
                        }.fixedSize()
                    }
                }
            }
            if kind == "branch" || kind == "working" {
                TextField(kind == "branch" ? "Base branch or commit" : "Include commits since (optional)", text: $base)
            }
            if kind == "branch" || kind == "commit" { TextField("Branch or commit ID", text: $head) }
            TextField("Files or folders, one per line (all by default)", text: $paths, axis: .vertical).lineLimit(2...5)
            TextField("What to look at closely (optional)", text: $focus)
            if let review = result?.codeReview {
                let scope = review.scope
                Text(scope.label).font(.headline).textSelection(.enabled)
                if kind == "workspace" && !linked.isEmpty {
                    Button("Choose a linked worktree…") { kind = "working" }
                }
                if !scope.unmatched.isEmpty {
                    Text("Unmatched paths · " + scope.unmatched.joined(separator: ", ")).foregroundStyle(.secondary)
                }
                if !review.summary.isEmpty { Text(review.summary) }
                if !scope.files.isEmpty {
                    ScrollView {
                        Text(scope.files.joined(separator: "\n")).font(.system(.caption, design: .monospaced))
                            .textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading)
                        if Int(review.filesChanged) > scope.files.count {
                            Text("… \(Int(review.filesChanged)-scope.files.count) more files")
                        }
                    }.frame(height: 110)
                }
            }
            if !error.isEmpty { Text(error).foregroundStyle(DieterTheme.failed) }
            HStack {
                if busy { ProgressView().controlSize(.small) }
                Spacer()
                Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction)
                if let scope = result?.codeReview.scope, scope.reason.isEmpty, !scope.revision.isEmpty {
                    Button("Start review") { submit(revision: scope.revision) }
                        .keyboardShortcut(.defaultAction).e2eTarget("review-target-start")
                } else {
                    Button("Preview changes") { submit(revision: "") }
                        .keyboardShortcut(.defaultAction).e2eTarget("review-target-preview")
                }
            }
        }.padding(22).frame(width: 510).disabled(busy)
            .onChange(of: request) { _, _ in
                result = nil; error = ""
            }
    }

    private func submit(revision: String) {
        guard !busy else { return }
        busy = true
        var command = request
        command.preview = revision.isEmpty
        command.expectedRevision = revision
        Task {
            defer { busy = false }
            do {
                guard let response = try await model.startCodeReview(command) else { dismiss(); return }
                if response.codeReview.status == "running" {
                    dismiss()
                } else {
                    result = response; linked = response.codeReview.scope.worktrees
                }
            } catch {
                result = nil
                self.error = error.localizedDescription
            }
        }
    }
}
