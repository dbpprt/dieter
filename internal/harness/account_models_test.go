package harness

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var testEfforts = []string{"low", "medium", "high", "xhigh", "max"}

// testAccountLists are a Claude and a ChatGPT account's lists as the accounts
// engine normalizes them.
func testAccountLists() []AccountModels {
	fetched := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	return []AccountModels{
		{AccountID: "pa_work", Label: "Work", Provider: AccountProviderClaude, Method: "claude-code", DefaultModel: "opus", FetchedAt: fetched, Models: []Model{
			{ID: "opus", Name: "Opus 5.5", ResolvedID: "claude-opus-5-5", Description: "For complex work and everyday tasks", Efforts: testEfforts},
			{ID: "sonnet", Name: "Sonnet 5.5", ResolvedID: "claude-sonnet-5-5", Efforts: testEfforts},
			{ID: "claude-opus-5-5", Name: "Opus 5.5 (pinned)", Older: true, Efforts: testEfforts},
			{ID: "claude-opus-4-8", Name: "Opus 4.8", Older: true, Efforts: testEfforts},
			{ID: "claude-haiku-4-5-20251001", Name: "Haiku 4.5", Older: true, NoEffort: true},
		}},
		{AccountID: "pa_personal", Label: "Personal", Provider: AccountProviderChatGPT, Method: "codex", DefaultModel: "gpt-6.2-sol", FetchedAt: fetched, Stale: true, Models: []Model{
			{ID: "gpt-6.2-sol", Name: "GPT-6.2 Sol", ContextWindow: 500000, DefaultEffort: "low", Efforts: []string{"minimal", "low", "medium", "high", "xhigh", "max", "ultra"}},
			{ID: "gpt-6-sol", Name: "GPT-6 Sol", Older: true, DefaultEffort: "high", Efforts: testEfforts},
			{ID: "gpt-6-luna", Name: "GPT-6 Luna", DefaultEffort: "medium", Efforts: testEfforts},
		}},
	}
}

func testOMPCatalog(context.Context) ([]OMPModel, error) {
	return []OMPModel{
		{Selector: "anthropic/claude-opus-5-5", ContextWindow: 1_000_000, Thinking: testEfforts},
		{Selector: "anthropic/claude-sonnet-5-5", ContextWindow: 1_000_000, Thinking: testEfforts},
		{Selector: "anthropic/claude-opus-4-8", ContextWindow: 1_000_000, Thinking: []string{"low", "medium", "high"}},
		{Selector: "anthropic/claude-haiku-4-5-20251001", ContextWindow: 200_000, Thinking: []string{"minimal"}},
		{Selector: "openai-codex/gpt-6.2-sol", ContextWindow: 500_000, Thinking: testEfforts},
		{Selector: "openai-codex/gpt-6-sol", ContextWindow: 272_000, Thinking: testEfforts},
	}, nil
}

func adapterByID(t *testing.T, catalog *Catalog, id string) Adapter {
	t.Helper()
	adapter, ok := catalog.ResolveAdapter(id)
	if !ok {
		t.Fatalf("no %s adapter", id)
	}
	return adapter
}

func ids(models []Model) string {
	var values []string
	for _, model := range models {
		values = append(values, model.ID)
	}
	return strings.Join(values, " ")
}

func TestCatalogPublishesAccountModels(t *testing.T) {
	t.Parallel()
	catalog := StaticCatalog(false)
	if adapter := adapterByID(t, catalog, "claude-code"); len(adapter.AccountModels) != 0 {
		t.Fatalf("account models without lists = %+v", adapter.AccountModels)
	}
	catalog.SetAccountModels(testAccountLists)
	catalog.SetOMPModelCatalog(testOMPCatalog)

	claude := adapterByID(t, catalog, "claude-code")
	if len(claude.AccountModels) != 1 || claude.AccountModels[0].AccountID != "pa_work" || claude.AccountModels[0].DefaultModel != "opus" || len(claude.AccountModels[0].Models) != 5 {
		t.Fatalf("Claude Code account models = %+v", claude.AccountModels)
	}
	// The machine models gain the account models after the configured ones.
	if got := ids(claude.Models); got != "sonnet opus haiku claude-sonnet-4-5 claude-opus-4-1 claude-opus-5-5 claude-opus-4-8 claude-haiku-4-5-20251001" {
		t.Fatalf("Claude Code models = %s", got)
	}
	_, older, err := catalog.ResolveSelection("claude-code", "claude-opus-4-8")
	if err != nil || !older.Older || older.Name != "Opus 4.8" {
		t.Fatalf("an account-only model does not resolve: %+v, %v", older, err)
	}
	adapter, haiku, err := catalog.ResolveSelection("claude-code", "claude-haiku-4-5-20251001")
	if err != nil {
		t.Fatal(err)
	}
	if effort, err := ResolveEffort(adapter, haiku, "high"); err != nil || effort != "" {
		t.Fatalf("a model without an effort setting took %q, %v", effort, err)
	}
	if list, ok := catalog.AccountModelList("claude-code", "pa_work"); !ok || list.Label != "Work" {
		t.Fatalf("AccountModelList = %+v, %v", list, ok)
	}
	if _, ok := catalog.AccountModelList("claude-code", "pa_personal"); ok {
		t.Fatal("a ChatGPT list is Claude Code's")
	}
	if found, ok := claude.AccountModels[0].Find("claude-sonnet-5-5", true); !ok || found.ID != "sonnet" {
		t.Fatalf("alias lookup = %+v, %v", found, ok)
	}
	if _, ok := claude.AccountModels[0].Find("claude-sonnet-5-5", false); ok {
		t.Fatal("found a resolved ID without aliases")
	}

	codex := adapterByID(t, catalog, "codex")
	if len(codex.AccountModels) != 1 || !codex.AccountModels[0].Stale || codex.AccountModels[0].DefaultModel != "gpt-6.2-sol" {
		t.Fatalf("Codex account models = %+v", codex.AccountModels)
	}
	if codex.Effort == nil || codex.Effort.Options[0].ID != "minimal" || codex.Effort.Options[0].Name != "Minimal" || codex.Effort.Label != "Reasoning" {
		t.Fatalf("Codex efforts = %+v", codex.Effort)
	}
	if _, _, err := catalog.ResolveSelection("codex", "gpt-6.2-sol"); err != nil {
		t.Fatal(err)
	}

	// Oh My Pi: the accounts' models under its selectors, limited to its
	// catalog; aliases collapse onto the model they resolve to.
	omp := adapterByID(t, catalog, "omp")
	if len(omp.AccountModels) != 2 {
		t.Fatalf("Oh My Pi account models = %+v", omp.AccountModels)
	}
	work, personal := omp.AccountModels[0], omp.AccountModels[1]
	if got := ids(work.Models); work.AccountID != "pa_work" || got != "anthropic/claude-opus-5-5 anthropic/claude-sonnet-5-5 anthropic/claude-opus-4-8 anthropic/claude-haiku-4-5-20251001" {
		t.Fatalf("Oh My Pi Work models = %s", got)
	}
	if opus := work.Models[0]; work.DefaultModel != "anthropic/claude-opus-5-5" || opus.Name != "Opus 5.5" || opus.Older || opus.ContextWindow != 1_000_000 ||
		opus.DefaultEffort != "high" || strings.Join(opus.Efforts, ",") != "low,medium,high,xhigh,max" || opus.Description != "For complex work and everyday tasks" {
		t.Fatalf("Oh My Pi Opus = %+v (default %q)", opus, work.DefaultModel)
	}
	if older := work.Models[2]; !older.Older || strings.Join(older.Efforts, ",") != "low,medium,high" || older.DefaultEffort != "" {
		t.Fatalf("Oh My Pi Opus 4.8 = %+v", older)
	}
	if haiku := work.Models[3]; !haiku.NoEffort || len(haiku.Efforts) != 0 {
		t.Fatalf("Oh My Pi Haiku 4.5 = %+v", haiku)
	}
	if got := ids(personal.Models); !personal.Stale || personal.DefaultModel != "openai-codex/gpt-6.2-sol" || got != "openai-codex/gpt-6.2-sol openai-codex/gpt-6-sol" {
		t.Fatalf("Oh My Pi Personal = %s, %+v", got, personal)
	}
	if sol := personal.Models[0]; sol.DefaultEffort != "low" || strings.Join(sol.Efforts, ",") != "low,medium,high,xhigh,max" || sol.ContextWindow != 500_000 {
		t.Fatalf("Oh My Pi GPT-6.2 Sol = %+v", sol)
	}
	if _, _, err := catalog.ResolveSelection("omp", "anthropic/claude-opus-4-8"); err != nil {
		t.Fatal(err)
	}
	// Other harnesses have no accounts.
	if strix := adapterByID(t, catalog, "strix"); len(strix.AccountModels) != 0 {
		t.Fatalf("Strix account models = %+v", strix.AccountModels)
	}
}

// Until Oh My Pi's catalog is known, or when it cannot be learned, Oh My
// Pi is offered only its configured models of each account.
func TestOMPAccountModelsFallBackToConfiguredModels(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, catalog *Catalog) {
		t.Helper()
		omp := adapterByID(t, catalog, "omp")
		if len(omp.AccountModels) != 2 {
			t.Fatalf("Oh My Pi account models = %+v", omp.AccountModels)
		}
		work, personal := omp.AccountModels[0], omp.AccountModels[1]
		if got := ids(work.Models); got != "anthropic/claude-opus-5-5 anthropic/claude-sonnet-5-5" || work.DefaultModel != "anthropic/claude-opus-5-5" {
			t.Fatalf("configured Work models = %s (default %q)", got, work.DefaultModel)
		}
		if work.Models[0].ContextWindow != 1_000_000 || work.Models[0].DefaultEffort != "high" || len(work.Models[0].Efforts) != 5 {
			t.Fatalf("configured Opus = %+v", work.Models[0])
		}
		if got := ids(personal.Models); got != "openai-codex/gpt-6-sol openai-codex/gpt-6-luna" || personal.DefaultModel != "" {
			t.Fatalf("configured Personal models = %s (default %q)", got, personal.DefaultModel)
		}
	}
	t.Run("static", func(t *testing.T) {
		catalog := StaticCatalog(false)
		catalog.SetAccountModels(testAccountLists)
		check(t, catalog)
	})
	t.Run("failed", func(t *testing.T) {
		catalog := StaticCatalog(false)
		catalog.SetAccountModels(testAccountLists)
		var calls atomic.Int32
		catalog.SetOMPModelCatalog(func(context.Context) ([]OMPModel, error) {
			calls.Add(1)
			return nil, errors.New("no Bun")
		})
		check(t, catalog)
		check(t, catalog)
		if calls.Load() != 1 {
			t.Fatalf("a failed catalog was asked %d times before its retry", calls.Load())
		}
	})
	// The real catalog learns Oh My Pi's models in the background.
	t.Run("background", func(t *testing.T) {
		catalog := StaticCatalog(false)
		catalog.SetAccountModels(testAccountLists)
		release := make(chan struct{})
		catalog.omp.mu.Lock()
		catalog.omp.fetch = func(ctx context.Context) ([]OMPModel, error) {
			<-release
			return testOMPCatalog(ctx)
		}
		catalog.omp.mu.Unlock()
		check(t, catalog)
		close(release)
		deadline := time.Now().Add(5 * time.Second)
		for {
			omp := adapterByID(t, catalog, "omp")
			if len(omp.AccountModels) == 2 && len(omp.AccountModels[0].Models) == 4 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the learned catalog was never used: %+v", omp.AccountModels)
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
}

func TestParseOMPCatalog(t *testing.T) {
	t.Parallel()
	output := []byte(`{"models":[
		{"provider":"anthropic","kind":"chat","id":"claude-opus-4-8","selector":"anthropic/claude-opus-4-8","name":"Claude Opus 4.8","contextWindow":1000000,"thinking":["low","medium","high","xhigh","max"]},
		{"provider":"anthropic","kind":"chat","id":"claude-opus-4-8","selector":"anthropic/claude-opus-4-8","name":"duplicate"},
		{"provider":"openai-codex","kind":"chat","id":"gpt-6.2-sol","name":"GPT-6.2 Sol","contextWindow":500000,"thinking":["low"]},
		{"provider":"apple","kind":"chat","id":"on-device","selector":"apple/on-device","name":"Apple"},
		{"provider":"ollama","kind":"chat","id":"qwen3-embedding:0.6b","selector":"ollama/qwen3-embedding:0.6b"},
		{"provider":"anthropic","kind":"image","id":"claude-draw","selector":"anthropic/claude-draw"},
		{"provider":"anthropic","kind":"chat","id":"bad id","selector":"anthropic/bad id"}]}`)
	models, err := parseOMPCatalog(output)
	if err != nil || len(models) != 2 {
		t.Fatalf("models = %+v, %v", models, err)
	}
	if models[0].Selector != "anthropic/claude-opus-4-8" || models[0].Name != "Claude Opus 4.8" || models[0].ContextWindow != 1_000_000 || len(models[0].Thinking) != 5 {
		t.Fatalf("Opus 4.8 = %+v", models[0])
	}
	if models[1].Selector != "openai-codex/gpt-6.2-sol" {
		t.Fatalf("GPT-6.2 Sol = %+v", models[1])
	}
	for _, bad := range []string{`{"models":[]}`, `{"models":[{"selector":"apple/on-device"}]}`, `not json`} {
		if _, err := parseOMPCatalog([]byte(bad)); err == nil {
			t.Errorf("%s parsed", bad)
		}
	}
}

func TestOMPCatalogCacheIsPerRuntimeDigest(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "omp-catalog", "abc123.json")
	models, _ := testOMPCatalog(context.Background())
	if err := writeOMPCatalogCache(path, "abc123", models); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("cache file: %v, %v", info, err)
	}
	if cached, ok := readOMPCatalogCache(path, "abc123"); !ok || len(cached) != len(models) {
		t.Fatalf("cached = %+v, %v", cached, ok)
	}
	if _, ok := readOMPCatalogCache(path, "other"); ok {
		t.Fatal("another runtime's catalog was used")
	}
	if err := os.WriteFile(path, []byte(`{"digest":"abc123","models":[{"selector":"apple/x"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := readOMPCatalogCache(path, "abc123"); ok {
		t.Fatal("a cache with a foreign selector was used")
	}
}

// TestOMPOfflineCatalogRun asks the pinned Oh My Pi for its catalog the way
// the daemon does: placeholder credentials, unreachable providers, a scratch
// home that is removed afterwards.
func TestOMPOfflineCatalogRun(t *testing.T) {
	if os.Getenv("DIETER_TEST_OMP_E2E") != "1" {
		t.Skip("set DIETER_TEST_OMP_E2E=1 to run the pinned Oh My Pi offline (installs the managed Bun with npm)")
	}
	cwd, _ := os.Getwd()
	runtimeDir := filepath.Join(cwd, "runtime")
	if _, err := os.Stat(filepath.Join(runtimeDir, "node_modules")); err != nil {
		t.Skip("local harness dependencies are not installed")
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	bunBin, err := ensureManagedBun(ctx, home, RuntimeArchive{})
	if err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(home, "runtime", "harness", "omp-catalog")
	output, err := runOMPModels(ctx, runtimeDir, bunBin, scratch)
	if err != nil {
		t.Fatal(err)
	}
	models, err := parseOMPCatalog(output)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	known := map[string]bool{}
	for _, model := range models {
		provider, _, _ := strings.Cut(model.Selector, "/")
		counts[provider]++
		known[model.Selector] = true
	}
	if counts["anthropic"] < 15 || counts["openai-codex"] < 8 {
		t.Fatalf("Oh My Pi listed %v", counts)
	}
	for _, selector := range []string{"anthropic/claude-opus-5-5", "anthropic/claude-opus-4-8", "openai-codex/gpt-6.2-sol", "openai-codex/gpt-5.6-luna"} {
		if !known[selector] {
			t.Errorf("Oh My Pi does not know %s", selector)
		}
	}
	entries, err := os.ReadDir(scratch)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the scratch directory was left behind: %v, %v", entries, err)
	}
}
