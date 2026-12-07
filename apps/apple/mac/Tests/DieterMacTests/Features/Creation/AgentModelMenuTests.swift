import AppKit
import DieterAPI
import DieterClientAPI
import SwiftUI
import Testing
@testable import DieterMacKit

/// The model picker grouped by provider account, as forms and the composer
/// show what the core resolves.
@MainActor
struct AgentModelMenuTests {
    private static let work = "pa_aaaaaaaaaaaaaaaaaaaaaaaaaa"
    private static let home = "pa_bbbbbbbbbbbbbbbbbbbbbbbbbb"

    private static func model(_ id: String, _ name: String, older: Bool = false) -> Dieter_V1_HarnessModel {
        .with {
            $0.id = id
            $0.name = name
            $0.older = older
        }
    }

    /// Claude Code where Work lists its own models and Home has none on box.
    private static let catalog = Dieter_V1_HarnessCatalog.with {
        $0.harnesses = [
            .with {
                $0.id = "claude-code"
                $0.name = "Claude Code"
                $0.defaultModel = "opus"
                $0.models = [model("opus", "Opus"), model("sonnet", "Sonnet")]
                $0.accountModels = [
                    .with {
                        $0.accountID = work
                        $0.models = [
                            model("opus", "Opus 5.5"), model("haiku", "Haiku 5.5"),
                            model("claude-opus-4-8", "Opus 4.8", older: true),
                        ]
                    }
                ]
            }
        ]
    }

    /// Work (the default, Max with 62% left) is signed in on box; Home is not.
    private static let providers = ClientProvidersSlice.with {
        $0.groups = [
            .with {
                $0.provider = "claude"
                $0.accounts = [
                    .with {
                        $0.id = home
                        $0.label = "Home"
                        $0.subtitle = "Claude Code sign-in"
                        $0.remaining = -1
                        $0.machines = [
                            .with {
                                $0.daemonID = "box"
                                $0.name = "box"
                                $0.online = true
                                $0.state = "not_signed_in"
                            }
                        ]
                    },
                    .with {
                        $0.id = work
                        $0.label = "Work"
                        $0.subtitle = "Max · Claude Code sign-in"
                        $0.isDefault = true
                        $0.remaining = 62
                        $0.machines = [
                            .with {
                                $0.daemonID = "box"
                                $0.name = "box"
                                $0.online = true
                                $0.state = "signed_in"
                            }
                        ]
                    },
                ]
            }
        ]
    }

    private static func controls(choice: ClientAgentChoice.OneOf_Choice? = nil) -> ClientAgentControlsState {
        AgentControlFields.controls(
            .with {
                $0.provider = "claude-code"
                $0.model = "opus"
            }, catalog: catalog, providers: providers, daemonID: "box", choice: choice)
    }

    @Test func formsShowTheCoresGroupsAndPickAModelWithItsAccount() {
        let start = Self.controls()
        #expect(start.modelGroups.map(\.label) == ["Work", "Home"])
        let work = start.modelGroups[0]
        #expect(AgentModelMenuText.header(work) == "Work · Claude Max · 62% left")
        #expect(work.models.map(\.name) == ["Opus 5.5", "Haiku 5.5"])
        #expect(work.olderModels.map(\.name) == ["Opus 4.8"])
        #expect(AgentModelMenuText.header(start.modelGroups[1]) == "Home · Not signed in on box")
        #expect(start.selection.accountID == Self.work)
        #expect(AgentModelMenuText.title(start) == "Work · Opus 5.5")
        #expect(AgentModelMenuText.enabled(start))

        let picked = Self.controls(
            choice: .modelAccount(
                .with {
                    $0.model = "haiku"
                    $0.accountID = Self.work
                }))
        #expect(picked.selection.model == "haiku")
        #expect(picked.selection.accountID == Self.work)
        #expect(AgentModelMenuText.title(picked) == "Work · Haiku 5.5")
    }

    @Test func oneAccountLeavesTheChipToTheModel() {
        var controls = ClientAgentControlsState()
        controls.modelLabel = "Opus 5.5"
        controls.accountLabel = "Work"
        controls.modelGroups = [.with { $0.label = "Work" }]
        #expect(AgentModelMenuText.title(controls) == "Opus 5.5")
        #expect(!AgentModelMenuText.enabled(controls), "neither the model nor the account may change")
        controls.accountEnabled = true
        #expect(AgentModelMenuText.enabled(controls), "a started conversation may still change accounts")
        controls.modelGroups = []
        #expect(!AgentModelMenuText.enabled(controls))
        var ready = ClientAgentModelGroup()
        ready.label = "Work"
        ready.ready = true
        #expect(AgentModelMenuText.header(ready) == "Work", "no plan or usage known")
    }

    @Test func quickTaskSwitchStyleLeavesNativeModelItemsActionable() throws {
        _ = NSApplication.shared
        let controls = Self.controls()
        var groups = controls.modelGroups
        groups[0].models[1].detail = "A description for Haiku"
        var pickedModel: String?
        var pickedAccount: String?
        let menu = NSHostingMenu(
            rootView: AgentModelGroupsMenuContent(
                groups: groups, selectedModel: controls.selection.model, selectedAccountID: controls.selection.accountID
            ) { model, account in
                pickedModel = model
                pickedAccount = account
            }
            .toggleStyle(.switch))
        menu.update()

        #expect(menu.item(withTitle: "Opus 5.5")?.state == .on)
        #expect(menu.item(withTitle: "Sonnet")?.isEnabled == false)
        let haiku = try #require(menu.item(withTitle: "Haiku 5.5"))
        #expect(haiku.isEnabled)
        #expect(haiku.toolTip == "A description for Haiku")
        #expect(menu.item(withTitle: "A description for Haiku") == nil)
        menu.performActionForItem(at: menu.index(of: haiku))
        #expect(pickedModel == "haiku")
        #expect(pickedAccount == Self.work)
    }

    @Test func groupedPickersLayOutInFormsAndTheComposer() {
        let controls = Self.controls()
        let root = NSHostingView(
            rootView: VStack {
                Form { AgentPickerFields(controls: controls) { _ in } }.formStyle(.grouped)
                HStack {
                    AgentComposerMenus(
                        controls: controls, compact: false, identifierPrefix: "test", identity: "test"
                    ) { _ in }
                }
            }
            .frame(width: 520, height: 420))
        root.layoutSubtreeIfNeeded()
        #expect(root.fittingSize.width > 0)
    }
}
