//go:build unix

package accounts

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	agentharness "github.com/dbpprt/dieter/internal/harness"
	"github.com/dbpprt/dieter/internal/testkit"
)

// hostClaudeModels is the host Claude Ultra login's supportedModels() of
// 2026-11-29 (tools/spikes/native-model-lists), as usage-claude.mjs prints it.
func hostClaudeModels() []ClaudeModel {
	five := []string{"low", "medium", "high", "xhigh", "max"}
	four := []string{"low", "medium", "high", "max"}
	return []ClaudeModel{
		{Value: "default", Resolved: "claude-opus-5-5", Name: "Default (recommended)", Description: "Opus 5.5 · Best for everyday, complex tasks", Efforts: five},
		{Value: "opus", Resolved: "claude-opus-5-5", Name: "Opus 5.5", Description: "For complex work and everyday tasks", Efforts: five},
		{Value: "fable", Resolved: "claude-fable-5-2", Name: "Fable 5.2", Description: "For your toughest challenges", Efforts: five},
		{Value: "sonnet", Resolved: "claude-sonnet-5-5", Name: "Sonnet 5.5", Efforts: five},
		{Value: "haiku", Resolved: "claude-haiku-5-5", Name: "Haiku 5.5", Efforts: five},
		{Value: "claude-fable-5-1", Resolved: "claude-fable-5-1", Name: "Fable 5.1", Efforts: five},
		{Value: "claude-haiku-4-5-20251001", Resolved: "claude-haiku-4-5-20251001", Name: "Haiku 4.5", NoEffort: true},
		{Value: "claude-sonnet-5", Resolved: "claude-sonnet-5", Name: "Sonnet 5", Efforts: five},
		{Value: "claude-opus-5", Resolved: "claude-opus-5", Name: "Opus 5", Efforts: five},
		{Value: "claude-fable-5", Resolved: "claude-fable-5", Name: "Fable 5", Efforts: five},
		{Value: "claude-opus-4-8", Resolved: "claude-opus-4-8", Name: "Opus 4.8", Efforts: five},
		{Value: "claude-opus-4-7", Resolved: "claude-opus-4-7", Name: "Opus 4.7", Efforts: five},
		{Value: "claude-opus-4-6", Resolved: "claude-opus-4-6", Name: "Opus 4.6", Efforts: four},
		{Value: "claude-sonnet-4-6", Resolved: "claude-sonnet-4-6", Name: "Sonnet 4.6", Efforts: four},
	}
}

func modelIDs(models []agentharness.Model, keep func(agentharness.Model) bool) []string {
	var ids []string
	for _, model := range models {
		if keep == nil || keep(model) {
			ids = append(ids, model.ID)
		}
	}
	return ids
}

func TestNormalizeClaudeModels(t *testing.T) {
	t.Parallel()
	models, defaultModel := normalizeClaudeModels(hostClaudeModels())
	if defaultModel != "opus" || len(models) != 13 || models[0].ID != "opus" {
		t.Fatalf("default %q, models %v", defaultModel, modelIDs(models, nil))
	}
	current := strings.Join(modelIDs(models, func(model agentharness.Model) bool { return !model.Older }), " ")
	if current != "opus fable sonnet haiku" {
		t.Fatalf("current models = %s", current)
	}
	byID := map[string]agentharness.Model{}
	for _, model := range models {
		byID[model.ID] = model
	}
	if opus := byID["opus"]; opus.Name != "Opus 5.5" || opus.ResolvedID != "claude-opus-5-5" || opus.Description != "For complex work and everyday tasks" || len(opus.Efforts) != 5 || opus.NoEffort {
		t.Fatalf("opus = %+v", opus)
	}
	if haiku := byID["claude-haiku-4-5-20251001"]; !haiku.NoEffort || len(haiku.Efforts) != 0 || !haiku.Older || haiku.ResolvedID != "" {
		t.Fatalf("Haiku 4.5 = %+v", haiku)
	}
	if older := byID["claude-opus-4-6"]; !older.Older || strings.Join(older.Efforts, ",") != "low,medium,high,max" {
		t.Fatalf("Opus 4.6 = %+v", older)
	}

	// Without alias rows nothing is older; the default may name a model
	// that has no row of its own.
	explicit, defaultModel := normalizeClaudeModels([]ClaudeModel{
		{Value: "default", Resolved: "claude-opus-6"},
		{Value: "claude-sonnet-5", Name: "Sonnet 5"},
		{Value: "claude-opus-4-8", Name: ""},
		{Value: "claude-sonnet-5", Name: "duplicate"},
		{Value: "bad id with spaces"},
	})
	if defaultModel != "claude-opus-6" || strings.Join(modelIDs(explicit, nil), " ") != "claude-sonnet-5 claude-opus-4-8" || explicit[0].Older || explicit[1].Older || explicit[1].Name != "claude-opus-4-8" {
		t.Fatalf("explicit list: default %q, %+v", defaultModel, explicit)
	}
	// Unknown effort support leaves the levels to the harness.
	unknown, _ := normalizeClaudeModels([]ClaudeModel{{Value: "opus", Name: "Opus"}})
	if unknown[0].NoEffort || unknown[0].Efforts != nil {
		t.Fatalf("unknown efforts = %+v", unknown[0])
	}
	// A default row naming an explicit version keeps that version current.
	pinned, defaultModel := normalizeClaudeModels([]ClaudeModel{
		{Value: "default", Resolved: "claude-opus-4-8"}, {Value: "opus", Resolved: "claude-opus-5-5"}, {Value: "claude-opus-4-8"},
	})
	if defaultModel != "claude-opus-4-8" || pinned[1].Older {
		t.Fatalf("pinned default %q: %+v", defaultModel, pinned)
	}
}

func TestNormalizeCodexModels(t *testing.T) {
	t.Parallel()
	efforts := []string{"low", "medium", "high", "xhigh", "max"}
	var rows []CodexModel
	for _, id := range []string{"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-terra", "gpt-6.1-sol", "gpt-6-astra", "gpt-6-sol", "gpt-6-luna", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna"} {
		rows = append(rows, CodexModel{ID: id, Name: strings.ToUpper(id), DefaultEffort: "medium", Efforts: efforts})
	}
	rows[0].IsDefault = true
	rows = append(rows, CodexModel{ID: "gpt-hidden", Hidden: true}, CodexModel{ID: "gpt-daybreak-blue-latest", Name: "Daybreak", DefaultEffort: "ultra", Efforts: efforts})
	models, defaultModel := normalizeCodexModels(rows)
	if defaultModel != "gpt-6.2-sol" || len(models) != 11 {
		t.Fatalf("default %q, models %v", defaultModel, modelIDs(models, nil))
	}
	current := strings.Join(modelIDs(models, func(model agentharness.Model) bool { return !model.Older }), " ")
	older := strings.Join(modelIDs(models, func(model agentharness.Model) bool { return model.Older }), " ")
	if current != "gpt-6.2-sol gpt-6.2-astra gpt-6.1-terra gpt-6-luna gpt-daybreak-blue-latest" || older != "gpt-6.1-sol gpt-6-astra gpt-6-sol gpt-5.6-sol gpt-5.6-terra gpt-5.6-luna" {
		t.Fatalf("current %s; older %s", current, older)
	}
	if models[0].DefaultEffort != "medium" || len(models[0].Efforts) != 5 || models[10].DefaultEffort != "" {
		t.Fatalf("efforts: %+v / %+v", models[0], models[10])
	}
	// The default model is never older.
	rows[0].IsDefault, rows[5].IsDefault = false, true
	models, defaultModel = normalizeCodexModels(rows)
	if defaultModel != "gpt-6-sol" || models[5].Older || !models[3].Older {
		t.Fatalf("default %q: %+v", defaultModel, models)
	}
	for id, want := range map[string]string{"gpt-6.2-sol": "gpt-*-sol", "gpt-5.3-codex-spark": "gpt-*-codex-spark", "gpt-5.5": "gpt-*", "o3": ""} {
		if family, _, _ := modelFamily(id); family != want {
			t.Errorf("family(%s) = %q, want %q", id, family, want)
		}
	}
}

func TestFixtureModelLists(t *testing.T) {
	t.Parallel()
	claude, claudeDefault := normalizeClaudeModels(FixtureClaudeModels())
	if claudeDefault != "opus" || strings.Join(modelIDs(claude, nil), " ") != "opus sonnet haiku claude-opus-4-8" ||
		claude[0].Name != "Opus 5.5" || claude[0].Description != "For complex work and everyday tasks" || claude[0].Older || !claude[3].Older {
		t.Fatalf("fixture Claude models (default %q) = %+v", claudeDefault, claude)
	}
	codex, codexDefault := normalizeCodexModels(FixtureCodexModels())
	current := strings.Join(modelIDs(codex, func(model agentharness.Model) bool { return !model.Older }), " ")
	if codexDefault != "gpt-6.2-sol" || codex[0].Name != "GPT-6.2 Sol" || current != "gpt-6.2-sol gpt-6.2-astra gpt-5.6-terra" || len(codex) != 6 {
		t.Fatalf("fixture ChatGPT models (default %q, current %s) = %+v", codexDefault, current, codex)
	}
}

func TestModelListsAreFetchedKeptStaleAndPersisted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t, "d_one")
	work := h.create(t, ProviderClaude, "Work", "")
	chat := h.create(t, ProviderChatGPT, "Chat", "")
	if lists := h.svc.ModelLists(); len(lists) != 0 {
		t.Fatalf("lists before any sign-in = %+v", lists)
	}
	signInWithFixture(t, h, work, "FIXTURE-CODE")
	h.signIn(t, chat.ID, MethodCodex, h.fixture.ChatGPTIdentity)
	must(t, h.fixture.writeCodexAuth(h.svc.codexAuthDir(chat.ID), h.clock.Now()))
	h.svc.probeDue(ctx)
	// Accounts created in the same second list by ID; keep Work first.
	listsOf := func(svc *Service) []agentharness.AccountModels {
		lists := svc.ModelLists()
		if len(lists) == 2 && lists[0].AccountID != work.ID {
			lists[0], lists[1] = lists[1], lists[0]
		}
		return lists
	}
	lists := listsOf(h.svc)
	if len(lists) != 2 || lists[0].AccountID != work.ID || lists[0].Label != "Work" || lists[0].Provider != ProviderClaude || lists[0].Method != MethodClaudeCode ||
		lists[0].DefaultModel != "opus" || len(lists[0].Models) != 4 || lists[0].Stale || !lists[0].FetchedAt.Equal(h.clock.Now()) {
		t.Fatalf("Claude list = %+v", lists)
	}
	if lists[1].AccountID != chat.ID || lists[1].DefaultModel != "gpt-6.2-sol" || lists[1].Provider != ProviderChatGPT {
		t.Fatalf("ChatGPT list = %+v", lists[1])
	}
	info, err := os.Stat(h.svc.modelsPath(work.ID))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("models.json: %v, %v", info, err)
	}
	raw, _ := os.ReadFile(h.svc.modelsPath(work.ID))
	if strings.Contains(string(raw), "token") || !strings.Contains(string(raw), `"defaultModel":"opus"`) {
		t.Fatalf("models.json = %s", raw)
	}

	// A failed refresh keeps the last list, marked stale.
	fetched := lists[0].FetchedAt
	h.fixture.FailModels(true)
	h.clock.Advance(61 * time.Minute)
	h.svc.probeDue(ctx)
	lists = listsOf(h.svc)
	if !lists[0].Stale || len(lists[0].Models) != 4 || !lists[0].FetchedAt.Equal(fetched) || !lists[1].Stale {
		t.Fatalf("stale lists = %+v", lists)
	}
	// A restarted daemon has the lists at once.
	again := harnessOn(t, h.store, "d_one")
	if restarted := listsOf(again.svc); len(restarted) != 2 || !restarted[0].Stale || restarted[0].DefaultModel != "opus" || len(restarted[1].Models) != 6 {
		t.Fatalf("lists after a restart = %+v", restarted)
	}
	// The next good refresh is current again.
	h.fixture.FailModels(false)
	if _, err := h.svc.RefreshUsage(ctx, work.ID); err != nil {
		t.Fatal(err)
	}
	if lists := listsOf(h.svc); lists[0].Stale || !lists[0].FetchedAt.Equal(h.clock.Now()) {
		t.Fatalf("refreshed list = %+v", lists[0])
	}
	// Only accounts signed in here have lists.
	if _, err := h.svc.SignOut(ctx, work.ID); err != nil {
		t.Fatal(err)
	}
	if lists := h.svc.ModelLists(); len(lists) != 1 || lists[0].AccountID != chat.ID {
		t.Fatalf("lists after a sign-out = %+v", lists)
	}
}

func TestModelListCadence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t, "d_one")
	work := h.create(t, ProviderClaude, "Work", "")
	signInWithFixture(t, h, work, "FIXTURE-CODE")
	h.svc.probeDue(ctx)
	if fetches := h.fixture.ModelFetches(); fetches != 1 {
		t.Fatalf("first pass fetched %d lists", fetches)
	}
	// Usage probes every five minutes; the list at most hourly.
	for range 11 {
		h.clock.Advance(5*time.Minute + time.Second)
		h.svc.probeDue(ctx)
	}
	if fetches := h.fixture.ModelFetches(); fetches != 1 {
		t.Fatalf("within the hour: %d fetches", fetches)
	}
	if probes := countCalls(h.fixture.Calls(), "ProbeClaudeUsage:"+h.svc.claudeDir(work.ID)); probes < 6 {
		t.Fatalf("only %d usage probes", probes)
	}
	h.clock.Advance(5 * time.Minute)
	h.svc.probeDue(ctx)
	if fetches := h.fixture.ModelFetches(); fetches != 2 {
		t.Fatalf("after the hour: %d fetches", fetches)
	}
	// The Providers refresh fetches it now.
	h.clock.Advance(time.Minute)
	if _, err := h.svc.RefreshUsage(ctx, work.ID); err != nil {
		t.Fatal(err)
	}
	if fetches := h.fixture.ModelFetches(); fetches != 3 {
		t.Fatalf("after a refresh: %d fetches", fetches)
	}
	// So does a completed sign-in.
	h.clock.Advance(time.Minute)
	signInWithFixture(t, h, work, "FIXTURE-CODE")
	h.svc.probeDue(ctx)
	if fetches := h.fixture.ModelFetches(); fetches != 4 {
		t.Fatalf("after a sign-in: %d fetches", fetches)
	}
	// A first list that failed is retried after 15 minutes, not an hour.
	chat := h.create(t, ProviderChatGPT, "Chat", "")
	h.signIn(t, chat.ID, MethodCodex, h.fixture.ChatGPTIdentity)
	must(t, h.fixture.writeCodexAuth(h.svc.codexAuthDir(chat.ID), h.clock.Now()))
	h.fixture.FailModels(true)
	h.svc.probeDue(ctx)
	h.fixture.FailModels(false)
	if lists := h.svc.ModelLists(); len(lists) != 1 {
		t.Fatalf("a failed first list was published: %+v", lists)
	}
	h.clock.Advance(16 * time.Minute)
	h.svc.probeDue(ctx)
	if lists := h.svc.ModelLists(); len(lists) != 2 {
		t.Fatalf("the failed first list was not retried: %+v", lists)
	}
}

// A machine whose usage another machine reported recently still fetches its
// own list, and leaves that usage alone.
func TestModelListProbeLeavesFreshUsage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := newHarness(t, "d_a")
	b := harnessOn(t, testkit.PeerStore(t, "d_b"), "d_b")
	work := a.create(t, ProviderClaude, "Work", "")
	testkit.JoinPeers(t, a.store, b.store)
	signInWithFixture(t, a, work, "FIXTURE-CODE")
	signInWithFixture(t, b, work, "FIXTURE-CODE")
	a.svc.probeDue(ctx)
	testkit.JoinPeers(t, a.store, b.store)
	b.svc.probeDue(ctx)
	if record, _ := b.login(t, work.ID); record.Usage != nil {
		t.Fatalf("machine b wrote usage although a's is fresh: %+v", record.Usage)
	}
	if lists := b.svc.ModelLists(); len(lists) != 1 || lists[0].DefaultModel != "opus" {
		t.Fatalf("machine b's lists = %+v", lists)
	}
	// The list stays on its machine: a removed account's goes with its files.
	if err := a.svc.Delete(ctx, work.ID); err != nil {
		t.Fatal(err)
	}
	testkit.JoinPeers(t, a.store, b.store)
	b.svc.cleanup(ctx)
	if lists := b.svc.ModelLists(); len(lists) != 0 {
		t.Fatalf("lists after removal = %+v", lists)
	}
	if _, err := os.Stat(b.svc.modelsPath(work.ID)); !os.IsNotExist(err) {
		t.Fatalf("models.json survived removal: %v", err)
	}
}
