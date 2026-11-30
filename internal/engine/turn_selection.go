package engine

import (
	"context"
	"strings"

	"github.com/dbpprt/dieter/internal/engine/accounts"
	"github.com/dbpprt/dieter/internal/harness"
	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/platform/fault"
)

func selectionFromCard(card model.Card) model.HarnessSelection {
	return model.HarnessSelection{Provider: card.Provider, Model: card.Model, Effort: card.Effort, ProviderOptions: card.ProviderOptions, AccountID: card.ProviderAccountID}
}

func supportsTurnSelection(adapter harness.Adapter, setting string) bool {
	for _, capability := range adapter.Capabilities {
		if capability.ID == setting+"-selection" && capability.Level == "between-turns" {
			return true
		}
	}
	return false
}

func resolveTurnSelection(catalog *harness.Catalog, card model.Card, requested model.HarnessSelection) (harness.Adapter, harness.Model, model.HarnessSelection, error) {
	provider, modelName, effort := strings.TrimSpace(requested.Provider), strings.TrimSpace(requested.Model), strings.TrimSpace(requested.Effort)
	options, accountID := requested.ProviderOptions, strings.TrimSpace(requested.AccountID)
	started := card.InitialPromptSentAt != ""
	if started && provider != "" && provider != card.Provider {
		return harness.Adapter{}, harness.Model{}, model.HarnessSelection{}, fault.Invalidf("conversation harness is locked to %q", card.Provider)
	}
	if provider == "" {
		provider = card.Provider
	}
	if provider == "" {
		provider = "codex"
	}
	if modelName == "" {
		modelName = card.Model
	}
	// The conversation keeps its account until a turn picks another; a draft
	// that switches harness drops the account of the other provider.
	inheritedAccount := accountID == "" && provider == card.Provider
	if inheritedAccount {
		accountID = card.ProviderAccountID
	}
	adapter, configuredModel, err := catalog.ResolveSelectionWithRefresh(context.Background(), provider, modelName)
	if err != nil {
		return adapter, configuredModel, model.HarnessSelection{}, err
	}
	// An Oh My Pi conversation that moves to the other provider's models
	// likewise drops the previous provider's account.
	if inheritedAccount && adapter.Runtime == ompAdapter && accounts.OMPModelProvider(configuredModel.ID) != accounts.OMPModelProvider(card.Model) {
		accountID = ""
	}
	modelChanged := configuredModel.ID != card.Model
	if started && modelChanged && !supportsTurnSelection(adapter, "model") {
		return adapter, configuredModel, model.HarnessSelection{}, fault.Invalidf("conversation model is locked for harness %q", adapter.ID)
	}
	if effort == "" && (!modelChanged || !supportsTurnSelection(adapter, "effort")) {
		effort = card.Effort
	} else if effort == "" && modelChanged {
		effort = configuredModel.DefaultEffort
	}
	effort, err = harness.ResolveEffort(adapter, configuredModel, effort)
	if err != nil {
		return adapter, configuredModel, model.HarnessSelection{}, err
	}
	if started && effort != card.Effort && !supportsTurnSelection(adapter, "effort") {
		return adapter, configuredModel, model.HarnessSelection{}, fault.Invalidf("conversation effort is locked for harness %q", adapter.ID)
	}
	if options == nil {
		options = make(map[string]string, len(card.ProviderOptions))
		for _, option := range adapter.Options {
			if value, exists := card.ProviderOptions[option.ID]; exists && (!modelChanged || harness.OptionSupportsModel(option, configuredModel.ID)) {
				options[option.ID] = value
			}
		}
	}
	resolvedOptions, err := harness.ResolveOptionsForModel(adapter, configuredModel.ID, options)
	if err != nil {
		return adapter, configuredModel, model.HarnessSelection{}, err
	}
	if err := checkOMPAdvisor(adapter, resolvedOptions); err != nil {
		return adapter, configuredModel, model.HarnessSelection{}, err
	}
	if started {
		previous, resolveErr := harness.ResolveOptionsForModel(adapter, card.Model, card.ProviderOptions)
		if resolveErr != nil {
			return adapter, configuredModel, model.HarnessSelection{}, resolveErr
		}
		if err := harness.ValidateOptionUpdate(adapter, previous, resolvedOptions); err != nil {
			return adapter, configuredModel, model.HarnessSelection{}, err
		}
	}
	if started && accountID != card.ProviderAccountID && card.ProviderAccountID != "" && !supportsTurnSelection(adapter, "account") {
		return adapter, configuredModel, model.HarnessSelection{}, fault.Invalidf("conversation account is locked for harness %q", adapter.ID)
	}
	return adapter, configuredModel, model.HarnessSelection{Provider: adapter.ID, Model: configuredModel.ID, Effort: effort, ProviderOptions: resolvedOptions, AccountID: accountID}, nil
}

func selectionEffort(selection model.HarnessSelection) string {
	if selection.Effort == "" {
		return "default"
	}
	return selection.Effort
}
