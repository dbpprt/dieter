package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/dbpprt/dieter/internal/engine/accounts"
	"github.com/dbpprt/dieter/internal/harness"
	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/platform/fault"
	"github.com/dbpprt/dieter/internal/store"
	"github.com/dbpprt/dieter/internal/testkit"
)

func refusedAs(t *testing.T, err error, want string) {
	t.Helper()
	if kind, _ := fault.KindOf(err); kind != fault.Invalid || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want Invalid %q", err, want)
	}
}

func startText(service *Service, cardID string, selection model.HarnessSelection) error {
	_, err := service.StartCardWithSelection(cardID, []model.UIMessagePart{{Type: "text", Text: "Go"}}, selection, "")
	return err
}

// Turns run only models their account offers on this machine; accounts
// without a list there keep the machine catalog.
func TestTurnsUseTheirAccountsModels(t *testing.T) {
	t.Parallel()
	runner := &testkit.FakeRunner{}
	var engineAccounts *accounts.Service
	service, project, board := accountTurnSetup(t, runner, func(data *store.Store) ProviderAccounts {
		engineAccounts = fixtureAccounts(t, data)
		return engineAccounts
	})
	service.Catalog.SetAccountModels(engineAccounts.ModelLists)
	ctx := context.Background()
	work := createAccount(t, engineAccounts, accounts.ProviderClaude, "Work")
	personal := createAccount(t, engineAccounts, accounts.ProviderChatGPT, "Personal")
	side := createAccount(t, engineAccounts, accounts.ProviderClaude, "Side")
	for _, account := range []accounts.Account{work, personal, side} {
		signInAccount(t, engineAccounts, account)
	}
	for _, account := range []accounts.Account{work, personal} {
		if _, err := engineAccounts.RefreshUsage(ctx, account.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := engineAccounts.SetDefault(ctx, work.ID); err != nil {
		t.Fatal(err)
	}

	// A model only the account lists runs.
	older := accountCard(t, service, project, board, "claude-code", "claude-opus-4-8", "")
	sendAndWait(t, service, older.ID, model.HarnessSelection{}, "Go")
	if request := runner.Request(0); request.Model != "claude-opus-4-8" || request.ProviderAccountID != work.ID {
		t.Fatalf("Opus 4.8 turn = model %q account %q", request.Model, request.ProviderAccountID)
	}
	// A catalog model the account does not list is refused, naming both.
	compat := accountCard(t, service, project, board, "claude-code", "claude-opus-4-1", "")
	refusedAs(t, startText(service, compat.ID, model.HarnessSelection{}), "Claude Opus 4.1 isn't available to Work; choose another model")
	// An account without a list here keeps the machine catalog.
	sendAndWait(t, service, compat.ID, model.HarnessSelection{AccountID: side.ID}, "Go")
	if request := runner.Request(1); request.Model != "claude-opus-4-1" || request.ProviderAccountID != side.ID {
		t.Fatalf("listless account turn = model %q account %q", request.Model, request.ProviderAccountID)
	}

	codex := accountCard(t, service, project, board, "codex", "gpt-5.5", "")
	refusedAs(t, startText(service, codex.ID, model.HarnessSelection{}), "GPT-5.5 isn't available to Personal; choose another model")
	newest := accountCard(t, service, project, board, "codex", "gpt-6.2-sol", "")
	sendAndWait(t, service, newest.ID, model.HarnessSelection{Effort: "high"}, "Go")
	if request := runner.Request(2); request.Model != "gpt-6.2-sol" || request.ProviderAccountID != personal.ID || request.Effort != "high" {
		t.Fatalf("GPT-6.2 Sol turn = model %q account %q effort %q", request.Model, request.ProviderAccountID, request.Effort)
	}
	if runner.Count() != 3 {
		t.Fatalf("%d turns ran", runner.Count())
	}
}

// The account's model decides the efforts: one without an effort setting
// takes none, and an effort the model does not offer is refused.
func TestTurnEffortsFollowTheAccountsModel(t *testing.T) {
	t.Parallel()
	runner := &testkit.FakeRunner{}
	var engineAccounts *accounts.Service
	service, project, board := accountTurnSetup(t, runner, func(data *store.Store) ProviderAccounts {
		engineAccounts = fixtureAccounts(t, data)
		return engineAccounts
	})
	work := createAccount(t, engineAccounts, accounts.ProviderClaude, "Work")
	signInAccount(t, engineAccounts, work)
	service.Catalog.SetAccountModels(func() []harness.AccountModels {
		return []harness.AccountModels{{AccountID: work.ID, Label: "Work", Provider: accounts.ProviderClaude, Models: []harness.Model{
			{ID: "sonnet", Name: "Sonnet 5.5", ResolvedID: "claude-sonnet-5-5", Efforts: []string{"low", "high"}},
			{ID: "haiku", Name: "Haiku 4.5", NoEffort: true},
		}}}
	})
	sonnet := accountCard(t, service, project, board, "claude-code", "sonnet", "")
	refusedAs(t, startText(service, sonnet.ID, model.HarnessSelection{Effort: "max"}), `Sonnet 5.5 on Work doesn't take the "max" effort`)
	sendAndWait(t, service, sonnet.ID, model.HarnessSelection{Effort: "low"}, "Go")
	haiku := accountCard(t, service, project, board, "claude-code", "haiku", "")
	sendAndWait(t, service, haiku.ID, model.HarnessSelection{Effort: "high"}, "Go")
	if first, second := runner.Request(0), runner.Request(1); first.Effort != "low" || second.Model != "haiku" || second.Effort != "" {
		t.Fatalf("efforts = %q, %q (model %q)", first.Effort, second.Effort, second.Model)
	}
	if stored, err := service.Store.Kanban.ResolveCard(haiku.ID); err != nil || stored.Effort != "" {
		t.Fatalf("the card records effort %q, %v", stored.Effort, err)
	}
}

func ompTestCatalog(context.Context) ([]harness.OMPModel, error) {
	thinking := []string{"low", "medium", "high", "xhigh", "max"}
	var models []harness.OMPModel
	for _, selector := range []string{"anthropic/claude-opus-5-5", "anthropic/claude-sonnet-5-5", "anthropic/claude-opus-4-8", "openai-codex/gpt-6.2-sol", "openai-codex/gpt-6-sol"} {
		models = append(models, harness.OMPModel{Selector: selector, Thinking: thinking})
	}
	return models, nil
}

// Oh My Pi's model and advisor are held to their accounts' Oh My Pi lists.
func TestOMPTurnsUseTheirAccountsModels(t *testing.T) {
	t.Parallel()
	runner := &testkit.FakeRunner{}
	var engineAccounts *accounts.Service
	service, project, board := accountTurnSetup(t, runner, func(data *store.Store) ProviderAccounts {
		engineAccounts = fixtureAccounts(t, data)
		return engineAccounts
	})
	service.Catalog.SetAccountModels(engineAccounts.ModelLists)
	service.Catalog.SetOMPModelCatalog(ompTestCatalog)
	ctx := context.Background()
	work := createAccount(t, engineAccounts, accounts.ProviderClaude, "Work")
	personal := createAccount(t, engineAccounts, accounts.ProviderChatGPT, "Personal")
	on := true
	if _, err := engineAccounts.Update(ctx, work.ID, nil, nil, &on); err != nil {
		t.Fatal(err)
	}
	for _, account := range []accounts.Account{work, personal} {
		signInAccount(t, engineAccounts, account)
		if _, err := engineAccounts.RefreshUsage(ctx, account.ID); err != nil {
			t.Fatal(err)
		}
	}
	advisor := func(value string) model.HarnessSelection {
		return model.HarnessSelection{ProviderOptions: map[string]string{"advisor_model": value}}
	}

	card := accountCard(t, service, project, board, "omp", "anthropic/claude-opus-4-8", "")
	sendAndWait(t, service, card.ID, advisor("openai-codex/gpt-6.2-sol"), "Go")
	request := runner.Request(0)
	if request.Model != "anthropic/claude-opus-4-8" || request.ProviderAccountID != work.ID || request.Options["advisor_model"] != "openai-codex/gpt-6.2-sol" || request.Options["advisor_account"] != personal.ID {
		t.Fatalf("Oh My Pi turn = model %q account %q options %v", request.Model, request.ProviderAccountID, request.Options)
	}
	// An advisor on the implementation model's provider uses its account.
	sendAndWait(t, service, card.ID, advisor("anthropic/claude-sonnet-5-5"), "Again")
	if request := runner.Request(1); request.Options["advisor_model"] != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("same-provider advisor options = %v", request.Options)
	}
	refusedAs(t, startText(service, card.ID, advisor("openai-codex/gpt-6-luna")), "The advisor GPT-6 Luna isn't available to Personal; choose another advisor")
	refusedAs(t, startText(service, card.ID, advisor("tailscale/glm")), "Oh My Pi's advisor is off or a Claude or ChatGPT model")

	fable := accountCard(t, service, project, board, "omp", "anthropic/claude-fable-5-2", "")
	refusedAs(t, startText(service, fable.ID, model.HarnessSelection{}), "Claude Fable 5.2 isn't available to Work; choose another model")
	chat := accountCard(t, service, project, board, "omp", "openai-codex/gpt-6.2-sol", "")
	sendAndWait(t, service, chat.ID, advisor("off"), "Go")
	if request := runner.Request(2); request.Model != "openai-codex/gpt-6.2-sol" || request.ProviderAccountID != personal.ID {
		t.Fatalf("ChatGPT Oh My Pi turn = model %q account %q", request.Model, request.ProviderAccountID)
	}
	if runner.Count() != 3 {
		t.Fatalf("%d turns ran", runner.Count())
	}
}
