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

// discoveryTestCatalog is an isolated catalog with one dynamic provider whose
// discovery is replaced by discover.
func discoveryTestCatalog(t *testing.T, discover func(context.Context, string) ([]Model, error)) *Catalog {
	t.Helper()
	catalog := StaticCatalog(false)
	catalog.static = false
	catalog.configured = []Adapter{{
		ID: "dynamic", Name: "Dynamic", Runtime: "dynamic", DefaultModel: "default",
		Models: []Model{{ID: "default", Name: "Configured default"}},
	}}
	catalog.source = "test"
	catalog.discoverProvider = discover
	return catalog
}

func (c *Catalog) expireDiscoveryCache() {
	c.mu.Lock()
	c.discoveryUpdated = time.Time{}
	c.mu.Unlock()
}

func TestRefreshCatalogRetainsLastKnownGoodProviderModels(t *testing.T) {
	calls := 0
	catalog := discoveryTestCatalog(t, func(context.Context, string) ([]Model, error) {
		calls++
		if calls == 1 {
			return []Model{{ID: "dynamic/model", Name: "Dynamic model", Efforts: []string{"high"}}}, nil
		}
		return nil, errors.New("provider temporarily unavailable")
	})

	catalog.Refresh(context.Background())
	if _, _, err := catalog.ResolveSelection("dynamic", "dynamic/model"); err != nil {
		t.Fatalf("initial dynamic selection: %v", err)
	}
	catalog.expireDiscoveryCache()
	catalog.Refresh(context.Background())
	if _, _, err := catalog.ResolveSelection("dynamic", "dynamic/model"); err != nil {
		t.Fatalf("selection after failed refresh: %v", err)
	}
	if calls != 2 {
		t.Fatalf("discovery calls=%d, want 2", calls)
	}
}

func TestResolveSelectionWithRefreshRecoversDynamicMiss(t *testing.T) {
	calls := 0
	catalog := discoveryTestCatalog(t, func(_ context.Context, provider string) ([]Model, error) {
		calls++
		if provider != "dynamic" {
			t.Fatalf("provider=%q", provider)
		}
		return []Model{{ID: "dynamic/model", Name: "Dynamic model", DefaultEffort: "high", Efforts: []string{"high"}}}, nil
	})

	adapter, model, err := catalog.ResolveSelectionWithRefresh(context.Background(), "dynamic", "dynamic/model")
	if err != nil {
		t.Fatal(err)
	}
	if adapter.ID != "dynamic" || adapter.DefaultModel != "dynamic/model" || model.ID != "dynamic/model" {
		t.Fatalf("adapter=%#v model=%#v", adapter, model)
	}
	if calls != 1 {
		t.Fatalf("discovery calls=%d, want 1", calls)
	}
}

func TestResolveSelectionWithRefreshReportsDiscoveryFailureAsTemporary(t *testing.T) {
	catalog := discoveryTestCatalog(t, func(context.Context, string) ([]Model, error) {
		return nil, errors.New("provider is starting")
	})

	_, _, err := catalog.ResolveSelectionWithRefresh(context.Background(), "dynamic", "dynamic/model")
	if !errors.Is(err, ErrCatalogUnavailable) {
		t.Fatalf("error=%v, want ErrCatalogUnavailable", err)
	}
}

func TestRefreshCatalogPublishesAtomicallyAcrossFailure(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	calls := 0
	catalog := discoveryTestCatalog(t, func(context.Context, string) ([]Model, error) {
		calls++
		if calls == 1 {
			return []Model{{ID: "dynamic/model", Name: "Dynamic model"}}, nil
		}
		close(started)
		<-release
		return nil, errors.New("provider temporarily unavailable")
	})

	catalog.Refresh(context.Background())
	catalog.expireDiscoveryCache()
	done := make(chan struct{})
	go func() {
		catalog.Refresh(context.Background())
		close(done)
	}()
	<-started
	if _, _, err := catalog.ResolveSelection("dynamic", "dynamic/model"); err != nil {
		t.Fatalf("selection during refresh: %v", err)
	}
	close(release)
	<-done
	if _, _, err := catalog.ResolveSelection("dynamic", "dynamic/model"); err != nil {
		t.Fatalf("selection after failed refresh: %v", err)
	}
}

func TestTargetedRefreshDoesNotWaitForStalledFullCatalogRefresh(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	catalog := discoveryTestCatalog(t, func(context.Context, string) ([]Model, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
			return nil, errors.New("full refresh stalled and failed")
		}
		return []Model{{ID: "dynamic/model", Name: "Dynamic model"}}, nil
	})

	done := make(chan struct{})
	go func() {
		catalog.Refresh(context.Background())
		close(done)
	}()
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	_, model, resolveErr := catalog.ResolveSelectionWithRefresh(ctx, "dynamic", "dynamic/model")
	cancel()
	close(release)
	<-done

	if resolveErr != nil {
		t.Fatal(resolveErr)
	}
	if model.ID != "dynamic/model" {
		t.Fatalf("model=%#v", model)
	}
	if _, _, err := catalog.ResolveSelection("dynamic", "dynamic/model"); err != nil {
		t.Fatalf("full refresh overwrote targeted recovery: %v", err)
	}
}

// The first DSH discovery after an update installs DSH from npm, which takes
// longer than a client's RPC deadline: it has to finish anyway.
func TestRefreshFinishesDiscoveryAfterTheRequestEnds(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	discoveryErr := make(chan error, 1)
	var calls atomic.Int32
	catalog := discoveryTestCatalog(t, func(ctx context.Context, _ string) ([]Model, error) {
		calls.Add(1)
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
		discoveryErr <- ctx.Err()
		return []Model{{ID: "dynamic/model", Name: "Dynamic model"}}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan []Adapter, 1)
	go func() { returned <- catalog.Refresh(ctx) }()
	<-started
	cancel()
	adapters := <-returned
	if len(adapters) != 1 || adapters[0].DefaultModel != "default" {
		t.Fatalf("catalog while discovery runs: %#v", adapters)
	}

	close(release)
	if err := <-discoveryErr; err != nil {
		t.Fatalf("discovery context ended with its request: %v", err)
	}
	catalog.Refresh(context.Background())
	if _, _, err := catalog.ResolveSelection("dynamic", "dynamic/model"); err != nil {
		t.Fatalf("selection after the request ended: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("discovery calls=%d, want 1", got)
	}
}

func TestRefreshAnswersBeforeTheCallersDeadline(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	catalog := discoveryTestCatalog(t, func(context.Context, string) ([]Model, error) {
		<-release
		return []Model{{ID: "dynamic/model", Name: "Dynamic model"}}, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), refreshAnswerMargin+300*time.Millisecond)
	defer cancel()
	adapters := catalog.Refresh(ctx)
	if ctx.Err() != nil {
		t.Fatalf("Refresh returned after its caller's deadline: %v", ctx.Err())
	}
	if len(adapters) != 1 || adapters[0].DefaultModel != "default" {
		t.Fatalf("catalog while discovery runs: %#v", adapters)
	}
}

func TestTargetedRefreshFinishesAfterTheRequestEnds(t *testing.T) {
	release := make(chan struct{})
	discoveryErr := make(chan error, 1)
	catalog := discoveryTestCatalog(t, func(ctx context.Context, _ string) ([]Model, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		discoveryErr <- ctx.Err()
		return []Model{{ID: "dynamic/model", Name: "Dynamic model"}}, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	_, _, err := catalog.ResolveSelectionWithRefresh(ctx, "dynamic", "dynamic/model")
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error=%v, want the request's deadline", err)
	}

	close(release)
	if err := <-discoveryErr; err != nil {
		t.Fatalf("discovery context ended with its request: %v", err)
	}
	if _, model, err := catalog.ResolveSelectionWithRefresh(context.Background(), "dynamic", "dynamic/model"); err != nil || model.ID != "dynamic/model" {
		t.Fatalf("model=%#v err=%v", model, err)
	}
}

func TestShutdownStopsDiscoveryThatOutlivedItsRequest(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	var calls atomic.Int32
	catalog := discoveryTestCatalog(t, func(ctx context.Context, _ string) ([]Model, error) {
		if calls.Add(1) > 1 {
			t.Error("discovery started after shutdown")
		}
		close(started)
		<-ctx.Done()
		close(stopped)
		return nil, ctx.Err()
	})

	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan struct{})
	go func() {
		catalog.Refresh(ctx)
		close(returned)
	}()
	<-started
	cancel()
	<-returned

	shutdown, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	catalog.Shutdown(shutdown)
	select {
	case <-stopped:
	default:
		t.Fatal("Shutdown returned before discovery stopped")
	}

	catalog.expireDiscoveryCache()
	if adapters := catalog.Refresh(context.Background()); len(adapters) != 1 || adapters[0].DefaultModel != "default" {
		t.Fatalf("catalog after shutdown: %#v", adapters)
	}
	if _, _, err := catalog.ResolveSelectionWithRefresh(context.Background(), "dynamic", "dynamic/model"); !errors.Is(err, ErrCatalogUnavailable) {
		t.Fatalf("targeted refresh after shutdown: %v", err)
	}
}

func TestLiveProviderDiscovery(t *testing.T) {
	if os.Getenv("DIETER_TEST_LIVE_DISCOVERY") != "1" {
		t.Skip("set DIETER_TEST_LIVE_DISCOVERY=1 to query installed provider integrations")
	}
	catalog := DefaultCatalog(t.TempDir(), false)
	for _, provider := range []string{"codex", "claude-code", "pi", "omp", "dsh"} {
		t.Run(provider, func(t *testing.T) {
			timeout := 45 * time.Second
			if provider == "omp" {
				timeout = 4 * time.Minute
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			models, err := catalog.discoverModels(ctx, provider)
			if err != nil {
				t.Fatal(err)
			}
			if len(models) == 0 {
				t.Fatal("integration returned no models")
			}
			for _, model := range models {
				if model.ID == "default" {
					t.Fatal("integration exposed a synthetic default model")
				}
			}
			if provider == "omp" {
				want := []string{
					"openai-codex/gpt-6-luna",
					"openai-codex/gpt-6-sol",
					"openai-codex/gpt-6-astra",
				}
				if len(models) != len(want) {
					t.Fatalf("OMP models=%#v, want %v", models, want)
				}
				for index := range want {
					if models[index].ID != want[index] {
						t.Fatalf("OMP model %d=%q, want %q", index, models[index].ID, want[index])
					}
				}
			}
		})
	}
}

func TestDiscoverCodexModelsIncludesVisibleGPT61(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", root)
	cache := `{
  "models": [
    {
      "slug": "gpt-6.1-sol",
      "display_name": "GPT-6.1-Sol",
      "visibility": "list",
      "supported_in_api": true,
      "context_window": 272000,
      "default_reasoning_level": "low",
      "supported_reasoning_levels": [
        {"effort": "low"}, {"effort": "medium"}, {"effort": "high"},
        {"effort": "xhigh"}, {"effort": "max"}, {"effort": "ultra"}
      ]
    },
    {
      "slug": "gpt-6-astra",
      "display_name": "GPT-6-Astra",
      "visibility": "list",
      "supported_in_api": true,
      "context_window": 272000,
      "default_reasoning_level": "medium",
      "supported_reasoning_levels": [
        {"effort": "low"},
        {"effort": "medium"},
        {"effort": "high"},
        {"effort": "xhigh"},
        {"effort": "max"},
        {"effort": "ultra"}
      ]
    },
    {
      "slug": "internal-only",
      "display_name": "Internal only",
      "visibility": "hide",
      "context_window": 1
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(root, "models_cache.json"), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}

	models, err := StaticCatalog(false).discoverCodexModels()
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 {
		t.Fatalf("models=%#v, want visible Sol and Astra", models)
	}
	sol := models[0]
	if sol.ID != "gpt-6.1-sol" || sol.Name != "GPT-6.1-Sol" || sol.DefaultEffort != "low" {
		t.Fatalf("Sol=%#v", sol)
	}
	astra := models[1]
	if astra.ID != "gpt-6-astra" || astra.Name != "GPT-6-Astra" || astra.ContextWindow != 272000 || astra.DefaultEffort != "medium" {
		t.Fatalf("Astra=%#v", astra)
	}
	if got, want := strings.Join(astra.Efforts, ","), "low,medium,high,xhigh,max,ultra"; got != want {
		t.Fatalf("Astra efforts=%q want %q", got, want)
	}
}

func TestDiscoverDSHModelsPreservesOpaqueACPSelectors(t *testing.T) {
	catalog := StaticCatalog(false)
	catalog.runDSHDiscovery = func(context.Context) ([]byte, error) {
		return []byte(`{"models":[{"id":"local/fast","name":"Fast · Local","runtimeModel":"[\"local\",\"fast\"]"}]}`), nil
	}
	models, err := catalog.discoverModels(context.Background(), "dsh")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].ID != "local/fast" || models[0].RuntimeModel == nil || *models[0].RuntimeModel != `["local","fast"]` {
		t.Fatalf("unexpected DSH models: %#v", models)
	}
}

func TestDiscoverDSHModelsOfferEachModelsReasoningLevels(t *testing.T) {
	catalog := StaticCatalog(false)
	catalog.runDSHDiscovery = func(context.Context) ([]byte, error) {
		return []byte(`{"models":[
			{"id":"gx10/deep","name":"Deep · GX10","runtimeModel":"[\"gx10\",\"deep\"]","efforts":["off","high","max","high"],"defaultEffort":"high"},
			{"id":"local/plain","name":"Plain · Local","runtimeModel":"[\"local\",\"plain\"]","defaultEffort":"high"}
		]}`), nil
	}
	models, err := catalog.discoverModels(context.Background(), "dsh")
	if err != nil {
		t.Fatal(err)
	}
	deep, plain := models[0], models[1]
	if strings.Join(deep.Efforts, ",") != "off,high,max" || deep.DefaultEffort != "high" || deep.NoEffort {
		t.Fatalf("reasoning model=%#v", deep)
	}
	if len(plain.Efforts) != 0 || plain.DefaultEffort != "" || !plain.NoEffort {
		t.Fatalf("model without reasoning levels=%#v", plain)
	}

	static, ok := catalog.ResolveAdapter("dsh")
	if !ok {
		t.Fatal("dsh is not in the catalog")
	}
	adapter := mergeDiscoveredAdapter(static, models)
	if adapter.Effort == nil || len(adapter.Effort.Options) != 3 || adapter.Effort.Options[0].ID != "off" || adapter.Effort.Options[2].ID != "max" {
		t.Fatalf("effort=%#v", adapter.Effort)
	}
	if effort, err := ResolveEffort(adapter, deep, "max"); err != nil || effort != "max" {
		t.Fatalf("max: %q, %v", effort, err)
	}
	if _, err := ResolveEffort(adapter, deep, "low"); err == nil {
		t.Fatal("accepted a level the model does not offer")
	}
	if effort, err := ResolveEffort(adapter, plain, "max"); err != nil || effort != "" {
		t.Fatalf("model without reasoning levels ran at %q, %v", effort, err)
	}
}

func TestDiscoverDSHModelsRejectsInvalidCatalog(t *testing.T) {
	catalog := StaticCatalog(false)
	catalog.runDSHDiscovery = func(context.Context) ([]byte, error) {
		return []byte(`{"models":[{"id":"","name":"Broken","runtimeModel":""}]}`), nil
	}
	if _, err := catalog.discoverModels(context.Background(), "dsh"); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestParseClaudeHelpUsesAdvertisedAliasesAndEfforts(t *testing.T) {
	models, err := parseClaudeHelp([]byte(`
  --effort <level> Effort level for the current session
                   (low, medium, high, xhigh, max)
  --model <model>  Model for the current session. Provide an alias for the
                   latest model (e.g. 'fable', 'opus', or 'sonnet') or a
                   model's full name (e.g. 'claude-fable-5').
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 3 || models[0].ID != "fable" || len(models[0].Efforts) != 5 || models[0].Efforts[4] != "max" {
		t.Fatalf("unexpected models: %#v", models)
	}
}

func TestMergeDiscoveredCatalogHidesCompatibilityModels(t *testing.T) {
	adapter := Adapter{ID: "pi", DefaultModel: "default", Models: []Model{{ID: "default"}, {ID: "old"}}}
	merged := mergeDiscoveredAdapter(adapter, []Model{{ID: "local/current", Efforts: []string{"low"}}})
	if merged.DefaultModel != "local/current" || len(merged.Models) != 3 || merged.Models[1].Hidden != true {
		t.Fatalf("unexpected merged adapter: %#v", merged)
	}
	if merged.Effort == nil || len(merged.Effort.Options) != 1 || merged.Effort.Options[0].ID != "low" {
		t.Fatalf("unexpected effort catalog: %#v", merged.Effort)
	}
}

func TestMergeDiscoveredCatalogPrefersSupportedConfiguredDefaultEffort(t *testing.T) {
	adapter := Adapter{ID: "codex", DefaultModel: "sol", Models: []Model{{ID: "sol", DefaultEffort: "xhigh"}}}
	merged := mergeDiscoveredAdapter(adapter, []Model{
		{ID: "sol", DefaultEffort: "low", Efforts: []string{"low", "high", "xhigh"}},
		{ID: "spark", DefaultEffort: "high", Efforts: []string{"low", "high"}},
	})
	if got := merged.Models[0].DefaultEffort; got != "xhigh" {
		t.Fatalf("configured default effort=%q want xhigh", got)
	}
	if got := merged.Models[1].DefaultEffort; got != "high" {
		t.Fatalf("discovered default effort=%q want high", got)
	}
}

func TestMergeDiscoveredCatalogKeepsProviderDefaultWhenConfiguredValueIsUnsupported(t *testing.T) {
	adapter := Adapter{ID: "codex", DefaultModel: "sol", Models: []Model{{ID: "sol", DefaultEffort: "xhigh"}}}
	merged := mergeDiscoveredAdapter(adapter, []Model{{ID: "sol", DefaultEffort: "low", Efforts: []string{"low", "high"}}})
	if got := merged.Models[0].DefaultEffort; got != "low" {
		t.Fatalf("unsupported configured default replaced provider default with %q", got)
	}
}

func TestMergeDiscoveredCatalogSurvivesAnEmptyDiscovery(t *testing.T) {
	adapter := Adapter{ID: "pi", DefaultModel: "default"}
	merged := mergeDiscoveredAdapter(adapter, nil)
	if merged.DefaultModel != "default" || len(merged.Models) != 0 || merged.Effort != nil {
		t.Fatalf("unexpected merged adapter: %#v", merged)
	}
}
