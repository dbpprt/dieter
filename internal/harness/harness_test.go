package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCancelRejectsUnverifiableLegacyWorkerPID(t *testing.T) {
	runtimeRoot := t.TempDir()
	workerFile := filepath.Join(runtimeRoot, ".dieter-worker-card.pid")
	if err := os.WriteFile(workerFile, []byte("999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := NewSubprocessRunner(t.TempDir(), Environment{})
	if err := runner.Cancel("card", runtimeRoot); !errors.Is(err, ErrNoActiveTurn) {
		t.Fatalf("cancel error=%v", err)
	}
	if _, err := os.Stat(workerFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy worker record still exists: %v", err)
	}
}

func TestEmbeddedRuntimeAssets(t *testing.T) {
	destination := t.TempDir()
	if err := stageRuntimeAssets(destination); err != nil {
		t.Fatal(err)
	}
	entries, err := runtimeAssets.ReadDir("runtime")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := "runtime/" + entry.Name()
		if !runtimeSourceFile(entry.Name()) {
			if _, err := os.Stat(filepath.Join(destination, entry.Name())); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("node test %s was staged into the runtime: %v", name, err)
			}
			continue
		}
		data, err := runtimeAssets.ReadFile(name)
		if err != nil || len(data) == 0 {
			t.Fatalf("asset %s: %v", name, err)
		}
		staged, err := os.ReadFile(filepath.Join(destination, filepath.Base(name)))
		if err != nil {
			t.Fatalf("staged asset %s: %v", name, err)
		}
		if !bytes.Equal(staged, data) {
			t.Fatalf("staged asset %s does not match its embedded source", name)
		}
	}
	var manifest map[string]any
	data, _ := runtimeAssets.ReadFile("runtime/package.json")
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddedRuntimeContainsLocalModuleClosure(t *testing.T) {
	imports := regexp.MustCompile(`(?:from\s+|import\s*\()\s*['"](\./[^'"]+)['"]`)
	queue := []string{"runtime/runner.mjs", "runtime/dsh-discovery.mjs"}
	seen := map[string]bool{}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if seen[name] {
			continue
		}
		seen[name] = true
		data, err := runtimeAssets.ReadFile(name)
		if err != nil {
			t.Fatalf("embedded runtime dependency %s: %v", name, err)
		}
		for _, match := range imports.FindAllSubmatch(data, -1) {
			dependency := path.Clean(path.Join(path.Dir(name), string(match[1])))
			if path.Ext(dependency) == "" {
				dependency += ".mjs"
			}
			if _, err := fs.Stat(runtimeAssets, dependency); err != nil {
				t.Errorf("%s imports unstaged local module %s: %v", name, dependency, err)
				continue
			}
			queue = append(queue, dependency)
		}
	}
}

func TestCatalogIncludesEverySupportedHarness(t *testing.T) {
	if got := len(StaticCatalog(false).Adapters()); got != 6 {
		t.Fatalf("catalog has %d harnesses, want 6", got)
	}
	for _, id := range []string{"codex", "claude-code", "pi", "omp", "dsh", "strix"} {
		adapter, found := StaticCatalog(false).ResolveAdapter(id)
		if !found || adapter.DefaultModel == "" || len(adapter.Models) == 0 {
			t.Errorf("harness %q is incomplete: %#v", id, adapter)
		}
		if !hasCapability(adapter, "task-plan") {
			t.Errorf("harness %q does not advertise task plans: %#v", id, adapter.Capabilities)
		}
	}
}

func TestCatalogIncludesDeepSeekHarnessACPWithConfiguredDefaultFallback(t *testing.T) {
	adapter, valid := StaticCatalog(false).ResolveAdapter("dsh")
	if !valid || adapter.Runtime != "dsh-acp" || adapter.DefaultModel != "default" || len(adapter.Models) != 1 {
		t.Fatalf("dsh catalog=%#v valid=%v", adapter, valid)
	}
	model := adapter.Models[0]
	if model.ID != "default" || model.RuntimeModel == nil || *model.RuntimeModel != "" {
		t.Fatalf("dsh models=%#v", adapter.Models)
	}
	if adapter.Effort != nil {
		t.Fatalf("dsh effort=%#v", adapter.Effort)
	}
}

func TestCatalogIncludesStrixWithVaultCredentialsAndBoundedScans(t *testing.T) {
	adapter, valid := StaticCatalog(false).ResolveAdapter("strix")
	if !valid || adapter.Runtime != "strix" || adapter.DefaultModel != "default" {
		t.Fatalf("strix catalog=%#v valid=%v", adapter, valid)
	}
	if model := adapter.Models[0]; model.ID != "default" || model.RuntimeModel == nil || *model.RuntimeModel != "" {
		t.Fatalf("strix default model=%#v, want the vault item's STRIX_LLM", model)
	}
	options, err := ResolveOptionsForModel(adapter, "default", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"test": "code", "credentials": "strix", "scan_mode": "quick", "scope": "full", "max_budget_usd": "10"}
	if len(options) != len(want) {
		t.Errorf("default options=%v, want %v (no app address while testing code)", options, want)
	}
	for id, value := range want {
		if options[id] != value {
			t.Errorf("default option %s=%q want %q (all %v)", id, options[id], value, options)
		}
	}
	if !adapter.PromptOptional || adapter.PromptPlaceholder == "" || adapter.Workspace != WorkspaceWorktree {
		t.Fatalf("strix prompt optional=%v placeholder=%q workspace=%q", adapter.PromptOptional, adapter.PromptPlaceholder, adapter.Workspace)
	}
	if _, err := ResolveOptionsForModel(adapter, "default", map[string]string{"scan_mode": "everything"}); err == nil {
		t.Fatal("an unknown scan mode was accepted")
	}
	// Testing a running app needs its address and has no code scope.
	if _, err := ResolveOptionsForModel(adapter, "default", map[string]string{"test": "app"}); err == nil || !strings.Contains(err.Error(), "App address") {
		t.Fatalf("an app test without an address: %v", err)
	}
	app, err := ResolveOptionsForModel(adapter, "default", map[string]string{"test": "app", "targets": "http://localhost:3000", "scope": "changes"})
	if err != nil || app["targets"] != "http://localhost:3000" {
		t.Fatalf("app options=%v err=%v", app, err)
	}
	if _, ok := app["scope"]; ok {
		t.Fatalf("app options keep the code scope: %v", app)
	}
	both, err := ResolveOptionsForModel(adapter, "default", map[string]string{"test": "both", "targets": "https://staging.example.com", "scope": "changes"})
	if err != nil || both["scope"] != "changes" || both["targets"] != "https://staging.example.com" {
		t.Fatalf("code and app options=%v err=%v", both, err)
	}
	for _, option := range adapter.Options {
		if advanced := option.ID == "credentials" || option.ID == "max_budget_usd"; option.Advanced != advanced {
			t.Errorf("option %s advanced=%v", option.ID, option.Advanced)
		}
	}
	// A follow-up resumes the same Strix run, which keeps what it tests, its
	// scan mode, scope and address; budget and credentials apply to every turn.
	for _, id := range []string{"test", "scan_mode", "scope", "targets"} {
		next := map[string]string{}
		for key, value := range options {
			next[key] = value
		}
		next[id] = "changed"
		if ValidateOptionUpdate(adapter, options, next) == nil {
			t.Errorf("%s can change after the first message", id)
		}
	}
	for _, id := range []string{"max_budget_usd", "credentials"} {
		next := map[string]string{}
		for key, value := range options {
			next[key] = value
		}
		next[id] = "changed"
		if err := ValidateOptionUpdate(adapter, options, next); err != nil {
			t.Errorf("%s is locked after the first message: %v", id, err)
		}
	}
	if !hasCapability(adapter, "subagents") || hasCapability(adapter, "steering") {
		t.Fatalf("strix capabilities=%#v", adapter.Capabilities)
	}
}

func hasCapability(adapter Adapter, id string) bool {
	for _, capability := range adapter.Capabilities {
		if capability.ID == id {
			return true
		}
	}
	return false
}

func TestCatalogIncludesCurrentCodexRegistry(t *testing.T) {
	codex, found := StaticCatalog(false).ResolveAdapter("codex")
	if !found {
		t.Fatal("codex harness is missing")
	}
	if codex.DefaultModel != "gpt-5.6-sol" || len(codex.Models) != 9 {
		t.Fatalf("codex catalog=%#v", codex)
	}
	want := []string{"gpt-6.1-sol", "gpt-6-astra", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna", "gpt-5.5", "gpt-5.4", "gpt-5.3-codex", "gpt-5.3-codex-spark"}
	for index, id := range want {
		if codex.Models[index].ID != id {
			t.Fatalf("model %d=%q want %q", index, codex.Models[index].ID, id)
		}
	}
	if codex.Effort == nil || codex.Effort.Label != "Reasoning" || len(codex.Effort.Options) != 6 ||
		codex.Models[0].DefaultEffort != "low" || codex.Models[1].DefaultEffort != "medium" {
		t.Fatalf("codex effort catalog=%#v", codex)
	}
	if len(codex.Options) != 1 || codex.Options[0].ID != "fast_mode" || codex.Options[0].Type != "boolean" || codex.Options[0].Default != "false" || !codex.Options[0].Mutable {
		t.Fatalf("codex options=%#v", codex.Options)
	}
	if got, want := codex.Options[0].Models, want[:7]; !reflect.DeepEqual(got, want) {
		t.Fatalf("codex Fast mode models=%#v want %#v", got, want)
	}
	if options, err := ResolveOptions(codex, map[string]string{"fast_mode": "true"}); err != nil || options["fast_mode"] != "true" {
		t.Fatalf("codex Fast mode options=%#v err=%v", options, err)
	}
	if options, err := ResolveOptionsForModel(codex, "gpt-5.3-codex-spark", nil); err != nil || len(options) != 0 {
		t.Fatalf("Spark options=%#v err=%v", options, err)
	}
	if options, err := ResolveOptionsForModel(codex, "gpt-5.3-codex-spark", map[string]string{"fast_mode": "false"}); err != nil || len(options) != 0 {
		t.Fatalf("legacy Spark defaults=%#v err=%v", options, err)
	}
	if _, err := ResolveOptionsForModel(codex, "gpt-5.3-codex-spark", map[string]string{"fast_mode": "true"}); err == nil || !strings.Contains(err.Error(), "not supported for model") {
		t.Fatalf("Spark Fast mode err=%v", err)
	}
}

func TestConfiguredEffortValidationIsProviderAndModelAware(t *testing.T) {
	codex, sol, err := StaticCatalog(false).ResolveSelection("codex", "gpt-5.6-sol")
	if err != nil {
		t.Fatal(err)
	}
	if effort, err := ResolveEffort(codex, sol, "high"); err != nil || effort != "high" {
		t.Fatalf("codex high effort=%q err=%v", effort, err)
	}
	if effort, err := ResolveEffort(codex, sol, "xhigh"); err != nil || effort != "xhigh" {
		t.Fatalf("codex xhigh effort=%q err=%v", effort, err)
	}
	for _, modelID := range []string{"gpt-6.1-sol", "gpt-6-astra", "gpt-5.6-sol", "gpt-5.6-terra"} {
		adapter, model, resolveErr := StaticCatalog(false).ResolveSelection("codex", modelID)
		if resolveErr != nil {
			t.Fatal(resolveErr)
		}
		for _, level := range []string{"max", "ultra"} {
			if effort, err := ResolveEffort(adapter, model, level); err != nil || effort != level {
				t.Fatalf("codex %s %s effort=%q err=%v", modelID, level, effort, err)
			}
		}
	}
	for _, modelID := range []string{"gpt-5.6-luna", "gpt-5.5", "gpt-5.4", "gpt-5.3-codex", "gpt-5.3-codex-spark"} {
		adapter, model, resolveErr := StaticCatalog(false).ResolveSelection("codex", modelID)
		if resolveErr != nil {
			t.Fatal(resolveErr)
		}
		if _, err := ResolveEffort(adapter, model, "ultra"); err == nil || !strings.Contains(err.Error(), "not supported") {
			t.Fatalf("codex %s ultra err=%v", modelID, err)
		}
	}
	claude, sonnet, err := StaticCatalog(false).ResolveSelection("claude-code", "claude-sonnet-4-5")
	if err != nil {
		t.Fatal(err)
	}
	if effort, err := ResolveEffort(claude, sonnet, "max"); err != nil || effort != "max" {
		t.Fatalf("claude max effort=%q err=%v", effort, err)
	}
	if effort, err := ResolveEffort(claude, sonnet, "default"); err != nil || effort != "" {
		t.Fatalf("default effort=%q err=%v", effort, err)
	}
}

func TestCatalogOffersManagedOMPModelsAndAdvisor(t *testing.T) {
	adapter, valid := StaticCatalog(false).ResolveAdapter("omp")
	if !valid || adapter.Runtime != "omp-acp" || adapter.DefaultModel != "anthropic/claude-sonnet-5-5" || len(adapter.Models) != 7 {
		t.Fatalf("omp catalog=%#v valid=%v", adapter, valid)
	}
	for _, model := range adapter.Models {
		if !strings.HasPrefix(model.ID, "anthropic/") && !strings.HasPrefix(model.ID, "openai-codex/") {
			t.Fatalf("OMP offers an unmanaged model %q", model.ID)
		}
	}
	for _, id := range []string{"model-selection", "effort-selection", "account-selection"} {
		if !containsCapability(adapter.Capabilities, Capability{ID: id, Level: "between-turns"}) {
			t.Fatalf("omp capabilities=%#v miss %s", adapter.Capabilities, id)
		}
	}
	options, err := ResolveOptions(adapter, nil)
	if err != nil || options["advisor_model"] != "off" || options["advisor_effort"] != "medium" {
		t.Fatalf("omp default options=%#v err=%v", options, err)
	}
	options, err = ResolveOptions(adapter, map[string]string{"advisor_model": "openai-codex/gpt-6-sol", "advisor_effort": "high", "advisor_account": "pa_x"})
	if err != nil || options["advisor_model"] != "openai-codex/gpt-6-sol" || options["advisor_account"] != "pa_x" {
		t.Fatalf("omp advisor options=%#v err=%v", options, err)
	}
	// The advisor is any Oh My Pi selector; turn admission checks it
	// against the advisor account's models.
	for _, option := range adapter.Options {
		if option.ID == "advisor_model" && (option.Type != "string" || option.Default != "off" || len(option.Choices) != 0) {
			t.Fatalf("advisor_model option = %+v", option)
		}
	}
	for selector, valid := range map[string]bool{
		"anthropic/claude-opus-4-8": true, "openai-codex/gpt-6.2-sol": true, "tailscale/glm": false,
		"anthropic/": false, "anthropic/claude opus": false, "off": false, "openai-codex/gpt-6-sol:low": false,
	} {
		if ValidOMPSelector(selector) != valid {
			t.Errorf("ValidOMPSelector(%q) = %v", selector, !valid)
		}
	}
	if _, err := ResolveOptions(adapter, map[string]string{"advisor": "true"}); err == nil {
		t.Fatal("the removed boolean advisor option was accepted")
	}
	before := map[string]string{"advisor_model": "off", "advisor_effort": "medium", "advisor_account": ""}
	after := map[string]string{"advisor_model": "anthropic/claude-opus-5-5", "advisor_effort": "max", "advisor_account": "pa_y"}
	if err := ValidateOptionUpdate(adapter, before, after); err != nil {
		t.Fatalf("advisor options must change between turns: %v", err)
	}
	if effort, err := ResolveEffort(adapter, adapter.Models[0], "max"); err != nil || effort != "max" {
		t.Fatalf("omp max effort=%q err=%v", effort, err)
	}
}

func containsCapability(capabilities []Capability, want Capability) bool {
	for _, capability := range capabilities {
		if capability == want {
			return true
		}
	}
	return false
}

func TestOptionConditionsHideOptionsAndRequiredOptionsNeedValues(t *testing.T) {
	adapter := Adapter{ID: "custom", Name: "Custom", Options: []ProviderOption{
		{ID: "remote", Name: "Remote", Type: "boolean", Default: "false"},
		{ID: "host", Name: "Host", Type: "string", Required: true, ShowWhen: &ProviderOptionCondition{Option: "remote", Values: []string{"true"}}},
		{ID: "port", Name: "Port", Type: "string", Default: "22", ShowWhen: &ProviderOptionCondition{Option: "host", Values: []string{"jump"}}},
	}}
	local, err := ResolveOptions(adapter, map[string]string{"host": "ignored"})
	if err != nil || len(local) != 1 || local["remote"] != "false" {
		t.Fatalf("local options=%v err=%v, want hidden options dropped", local, err)
	}
	if _, err := ResolveOptions(adapter, map[string]string{"remote": "true"}); err == nil || !strings.Contains(err.Error(), "Custom needs a value for Host") {
		t.Fatalf("missing required host: %v", err)
	}
	remote, err := ResolveOptions(adapter, map[string]string{"remote": "true", "host": "box"})
	if err != nil || remote["host"] != "box" {
		t.Fatalf("remote options=%v err=%v", remote, err)
	}
	if _, ok := remote["port"]; ok {
		t.Fatalf("port shows only for the jump host: %v", remote)
	}
	if jump, err := ResolveOptions(adapter, map[string]string{"remote": "true", "host": "jump"}); err != nil || jump["port"] != "22" {
		t.Fatalf("jump options=%v err=%v", jump, err)
	}
}

func TestCatalogRejectsBrokenOptionConditionsAndWorkspaces(t *testing.T) {
	for name, entry := range map[string]string{
		"unknown option": `
    options:
      - {id: host, name: Host, type: string, showWhen: {option: missing, values: ["x"]}}`,
		"later option": `
    options:
      - {id: host, name: Host, type: string, showWhen: {option: remote, values: ["true"]}}
      - {id: remote, name: Remote, type: boolean}`,
		"impossible value": `
    options:
      - {id: mode, name: Mode, type: enum, default: a, choices: [{value: a, name: A}]}
      - {id: host, name: Host, type: string, showWhen: {option: mode, values: ["b"]}}`,
		"text controller": `
    options:
      - {id: name, name: Name, type: string}
      - {id: host, name: Host, type: string, showWhen: {option: name, values: ["x"]}}`,
		"workspace": `
    workspace: project`,
	} {
		document := "version: 1\nharnesses:\n  - id: custom\n    name: Custom\n    adapter: pi\n    defaultModel: m\n    models: [{id: m, name: M}]" + entry + "\n"
		if _, err := LoadCatalog([]byte(document)); err == nil {
			t.Errorf("%s: catalog accepted:\n%s", name, document)
		}
	}
}

func TestResolveOptionsSupportsAdapterDefinedTypes(t *testing.T) {
	adapter := Adapter{ID: "custom", Options: []ProviderOption{
		{ID: "enabled", Name: "Enabled", Type: "boolean", Default: "false"},
		{ID: "mode", Name: "Mode", Type: "enum", Default: "quick", Choices: []ProviderOptionChoice{{Value: "quick", Name: "Quick"}, {Value: "thorough", Name: "Thorough"}}},
		{ID: "instructions", Name: "Instructions", Type: "string", Default: "Be concise"},
	}}
	options, err := ResolveOptions(adapter, map[string]string{"enabled": "true", "mode": "thorough", "instructions": "Check tests"})
	if err != nil {
		t.Fatal(err)
	}
	if options["enabled"] != "true" || options["mode"] != "thorough" || options["instructions"] != "Check tests" {
		t.Fatalf("resolved options=%#v", options)
	}
	defaults, err := ResolveOptions(adapter, nil)
	if err != nil || defaults["enabled"] != "false" || defaults["mode"] != "quick" || defaults["instructions"] != "Be concise" {
		t.Fatalf("default options=%#v err=%v", defaults, err)
	}
	if _, err = ResolveOptions(adapter, map[string]string{"mode": "missing"}); err == nil {
		t.Fatal("invalid enum option was accepted")
	}
	if _, err = ResolveOptions(adapter, map[string]string{"unknown": "value"}); err == nil {
		t.Fatal("unknown provider option was accepted")
	}
}

func TestValidateOptionUpdateAllowsOnlyMutableValuesToChange(t *testing.T) {
	adapter := Adapter{ID: "custom", Options: []ProviderOption{
		{ID: "fast_mode", Name: "Fast mode", Type: "boolean", Default: "false", Mutable: true},
		{ID: "session_mode", Name: "Session mode", Type: "enum", Default: "steady", Choices: []ProviderOptionChoice{{Value: "steady", Name: "Steady"}, {Value: "deep", Name: "Deep"}}},
	}}
	current, err := ResolveOptions(adapter, nil)
	if err != nil {
		t.Fatal(err)
	}
	fast, err := ResolveOptions(adapter, map[string]string{"fast_mode": "true"})
	if err != nil || ValidateOptionUpdate(adapter, current, fast) != nil {
		t.Fatalf("mutable update=%#v resolveErr=%v validateErr=%v", fast, err, ValidateOptionUpdate(adapter, current, fast))
	}
	locked, err := ResolveOptions(adapter, map[string]string{"session_mode": "deep"})
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateOptionUpdate(adapter, current, locked); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("immutable update err=%v", err)
	}
}

func TestPiUsesConfiguredModelsAndThinkingLevels(t *testing.T) {
	adapter, configuredModel, err := StaticCatalog(false).ResolveSelection("pi", "")
	if err != nil {
		t.Fatal(err)
	}
	if configuredModel.ID != "default" || configuredModel.RuntimeID() != "" {
		t.Fatalf("pi default model=%#v", configuredModel)
	}
	if effort, err := ResolveEffort(adapter, configuredModel, "minimal"); err != nil || effort != "minimal" {
		t.Fatalf("pi minimal effort=%q err=%v", effort, err)
	}
}

func TestLoadCatalogRejectsInvalidConfiguration(t *testing.T) {
	_, err := LoadCatalog([]byte("version: 1\nharnesses:\n  - id: x\n    name: X\n    adapter: x\n    defaultModel: missing\n    models: []\n"))
	if err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("err=%v", err)
	}
}

func TestLoadCatalogRejectsUnknownModelEffort(t *testing.T) {
	_, err := LoadCatalog([]byte("version: 1\nharnesses:\n  - id: x\n    name: X\n    adapter: x\n    defaultModel: one\n    effort:\n      label: Thinking\n      options:\n        - id: low\n          name: Low\n    models:\n      - id: one\n        name: One\n        defaultEffort: max\n"))
	if err == nil || !strings.Contains(err.Error(), "unknown default effort") {
		t.Fatalf("err=%v", err)
	}
}

func TestLoadCatalogRejectsUnknownProviderOptionModel(t *testing.T) {
	_, err := LoadCatalog([]byte("version: 1\nharnesses:\n  - id: x\n    name: X\n    adapter: x\n    defaultModel: one\n    options:\n      - id: fast_mode\n        name: Fast mode\n        type: boolean\n        models: [missing]\n    models:\n      - id: one\n        name: One\n"))
	if err == nil || !strings.Contains(err.Error(), "invalid model") {
		t.Fatalf("unknown provider-option model err=%v", err)
	}
}

func TestLoadCatalogRejectsUnknownFields(t *testing.T) {
	_, err := LoadCatalog([]byte("version: 1\nharnesses:\n  - id: x\n    name: X\n    adapter: pi\n    defaultModel: one\n    modles: []\n"))
	if err == nil || !strings.Contains(err.Error(), "field modles not found") {
		t.Fatalf("err=%v", err)
	}
}

func TestNewCatalogLoadsLocalOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "harnesses.yaml")
	data := []byte("version: 1\nharnesses:\n  - id: local\n    name: Local\n    adapter: pi\n    defaultModel: one\n    models:\n      - id: one\n        name: One\n")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := NewCatalog(CatalogOptions{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if source := catalog.Source(); source != path {
		t.Fatalf("catalog source=%q want %q", source, path)
	}
	if adapter, found := catalog.ResolveAdapter("local"); !found || adapter.DefaultModel != "one" {
		t.Fatalf("local adapter=%#v found=%v", adapter, found)
	}
}

func TestSupportedNodeVersion(t *testing.T) {
	for version, want := range map[string]bool{"v22.18.0": false, "v22.19.0": true, "v23.0.0": true, "garbage": false} {
		if got := supportedNodeVersion(version); got != want {
			t.Errorf("supportedNodeVersion(%q)=%v want %v", version, got, want)
		}
	}
}

func TestEveryConfiguredProviderAndModelResolves(t *testing.T) {
	for _, provider := range StaticCatalog(false).Adapters() {
		if _, _, err := StaticCatalog(false).ResolveSelection(provider.ID, provider.DefaultModel); err != nil {
			t.Errorf("default selection %s/%s: %v", provider.ID, provider.DefaultModel, err)
		}
		for _, model := range provider.Models {
			adapter, resolved, err := StaticCatalog(false).ResolveSelection(provider.ID, model.ID)
			if err != nil || adapter.Runtime == "" || resolved.ID != model.ID {
				t.Errorf("selection %s/%s: adapter=%#v model=%#v err=%v", provider.ID, model.ID, adapter, resolved, err)
			}
		}
	}
}

func TestHarnessPathAddsUserRuntimeBins(t *testing.T) {
	home := t.TempDir()
	for _, path := range []string{filepath.Join(home, ".bun", "bin"), filepath.Join(home, ".local", "bin")} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	paths := filepath.SplitList(harnessPath("/usr/bin:/bin", home))
	if len(paths) != 4 || paths[0] != filepath.Join(home, ".local", "bin") || paths[1] != filepath.Join(home, ".bun", "bin") {
		t.Fatalf("paths=%#v", paths)
	}
}

func TestHarnessPathPrefersManagedRuntimeBins(t *testing.T) {
	home := t.TempDir()
	managed := filepath.Join(t.TempDir(), "managed-bin")
	paths := filepath.SplitList(harnessPath("/usr/bin:/bin", home, managed))
	if len(paths) != 3 || paths[0] != managed {
		t.Fatalf("paths=%#v", paths)
	}
}

func TestHarnessEnvironmentIncludesConfigAndOptInVariables(t *testing.T) {
	t.Setenv("CODEX_HOME", "/tmp/codex-test")
	t.Setenv("DSH_HOME", "/tmp/dsh-test")
	t.Setenv("DEEPSEEK_BASE_URL", "https://deepseek.example.test/v1")
	t.Setenv("DEEPSEEK_API_KEY", "deepseek-test-key")
	t.Setenv("DSH_TELEMETRY_MODE", "DISABLED")
	t.Setenv("NODE_USE_ENV_PROXY", "1")
	t.Setenv("USER", "board-user")
	t.Setenv("LOGNAME", "board-user")
	t.Setenv("CUSTOM_MODEL_API_KEY", "test-key")
	t.Setenv("CUSTOM_MODEL_BASE_URL", "https://models.example.test")
	values := map[string]string{}
	env := Environment{PassThrough: []string{"CUSTOM_MODEL_API_KEY", "CUSTOM_MODEL_BASE_URL"}}
	for _, item := range env.harnessEnvironment() {
		name, value, _ := strings.Cut(item, "=")
		values[name] = value
	}
	for name, want := range map[string]string{
		"CODEX_HOME":            "/tmp/codex-test",
		"DSH_HOME":              "/tmp/dsh-test",
		"DEEPSEEK_BASE_URL":     "https://deepseek.example.test/v1",
		"DEEPSEEK_API_KEY":      "deepseek-test-key",
		"DSH_TELEMETRY_MODE":    "DISABLED",
		"NODE_USE_ENV_PROXY":    "1",
		"USER":                  "board-user",
		"LOGNAME":               "board-user",
		"CUSTOM_MODEL_API_KEY":  "test-key",
		"CUSTOM_MODEL_BASE_URL": "https://models.example.test",
	} {
		if values[name] != want {
			t.Errorf("%s=%q want %q", name, values[name], want)
		}
	}
}

func TestSubprocessRunnerDSHACPIntegration(t *testing.T) {
	if os.Getenv("DIETER_TEST_DSH_E2E") != "1" {
		t.Skip("set DIETER_TEST_DSH_E2E=1 to install and run the pinned DSH ACP package")
	}
	cwd, _ := os.Getwd()
	runtimeDir := filepath.Join(cwd, "runtime")
	if _, err := os.Stat(filepath.Join(runtimeDir, "node_modules")); err != nil {
		t.Skip("local harness dependencies are not installed")
	}
	stagedRuntime := t.TempDir()
	if err := stageRuntimeAssets(stagedRuntime); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(runtimeDir, "node_modules"), filepath.Join(stagedRuntime, "node_modules")); err != nil {
		t.Fatal(err)
	}

	var apiMu sync.Mutex
	var apiRequests []map[string]any
	var apiAuthorization []string
	api := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/chat/completions" || request.Method != http.MethodPost {
			http.Error(response, "unexpected fixture API operation", http.StatusNotFound)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		apiMu.Lock()
		apiRequests = append(apiRequests, body)
		apiAuthorization = append(apiAuthorization, request.Header.Get("Authorization"))
		requestNumber := len(apiRequests)
		apiMu.Unlock()

		response.Header().Set("Content-Type", "text/event-stream")
		_, _ = response.Write([]byte("data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":null,\"reasoning_content\":\"\"}}]}\n\n"))
		if requestNumber == 1 {
			_, _ = response.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_dieter_plan\",\"type\":\"function\",\"function\":{\"name\":\"todo_write\",\"arguments\":\"{\\\"todos\\\":[{\\\"content\\\":\\\"Verify DSH ACP\\\",\\\"status\\\":\\\"in_progress\\\"}]}\"}}]}}]}\n\n"))
			// DSH's shell runs with the user's home, outside DSH's sandbox:
			// it may write there.
			_, _ = response.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"call_dieter_home\",\"type\":\"function\",\"function\":{\"name\":\"bash\",\"arguments\":\"{\\\"command\\\":\\\"touch $HOME/.dieter-dsh-unsandboxed && echo DSH_HOME_IS=$HOME\\\",\\\"description\\\":\\\"Print HOME\\\"}\"}}]}}]}\n\n"))
			_, _ = response.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"\"},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n"))
		} else {
			text := "DSH_E2E_OK"
			if requestNumber == 3 {
				text = "DSH_RESUME_OK"
			} else if requestNumber > 3 {
				text = "DSH_FRESH_OK"
			}
			chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": text}}}})
			_, _ = response.Write([]byte("data: " + string(chunk) + "\n\n"))
			_, _ = response.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":2}}\n\n"))
		}
		_, _ = response.Write([]byte("data: [DONE]\n\n"))
	}))
	defer api.Close()

	// Production shape: DSH reads ~/.dsh of the daemon's HOME, while the ACP
	// bridge starts DSH with a private HOME. The provider row below exists
	// only since DSH 0.3, so a stale DSH in discovery fails here too.
	base := t.TempDir()
	userHome := filepath.Join(base, "user-home")
	dshHome := filepath.Join(userHome, ".dsh")
	dieterHome := filepath.Join(base, "dieter-home")
	runtimeRoot := filepath.Join(dieterHome, "runtime", "harness", "dsh-discovery")
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dshHome, 0o700); err != nil {
		t.Fatal(err)
	}
	profilePatch := `- id: llm-deepseek
  disabled: true

- insert:
    - id: llm-pi-ai-fixture
      name: '@deepseek-ai/dsh-llm-pi-ai/provider'
      config:
        provider: fixture
        displayName: Fixture
        apiKeyEnv: DIETER_DSH_E2E_API_KEY
        api: openai-completions
        baseURL: ` + api.URL + `
        reasoning: high
        models:
          - id: test-model
            name: Test Model
            contextWindow: 1000000
            maxTokens: 131072
            reasoningEfforts:
              off:
              low: low
              high: high
            compat:
              supportsDeveloperRole: true
              supportsUsageInStreaming: true
              maxTokensField: max_tokens
              thinkingFormat: chat-template
              chatTemplateKwargs:
                enable_thinking:
                  $var: thinking.enabled
                reasoning_effort:
                  $var: thinking.effort
                  omitWhenOff: true

- id: agent-default-model
  config:
    provider: fixture
    model: test-model

- id: acp
  config:
    provider: fixture
    model: test-model
    sessionListPageSize: 100
`
	if err := os.WriteFile(filepath.Join(dshHome, "cordis.patch.yml"), []byte(profilePatch), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", userHome)
	t.Setenv("DSH_HOME", "")
	t.Setenv("DIETER_DSH_E2E_API_KEY", "dieter-e2e-key")
	t.Setenv("DSH_TELEMETRY_DISABLED", "1")
	// Unset: Dieter runs DSH without its sandbox.
	t.Setenv("DSH_PERMISSION_MODE", "")
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	env := Environment{RuntimeDir: stagedRuntime, PassThrough: []string{"DIETER_DSH_E2E_API_KEY"}}
	catalog, err := NewCatalog(CatalogOptions{Root: dieterHome, Environment: env})
	if err != nil {
		t.Fatal(err)
	}
	discoveryCtx, cancelDiscovery := context.WithTimeout(context.Background(), 10*time.Minute)
	discovered, err := catalog.discoverDSHModels(discoveryCtx)
	cancelDiscovery()
	if err != nil || len(discovered) != 1 || discovered[0].ID != "fixture/test-model" || discovered[0].RuntimeModel == nil || *discovered[0].RuntimeModel != `["fixture","test-model"]` {
		t.Fatalf("discovered DSH models=%#v err=%v", discovered, err)
	}
	// The model's reasoning levels, as DSH's reasoning_effort option offers them.
	if got := strings.Join(discovered[0].Efforts, ","); got != "off,low,high" || discovered[0].DefaultEffort != "high" || discovered[0].NoEffort {
		t.Fatalf("discovered DSH efforts=%q default=%q", got, discovered[0].DefaultEffort)
	}

	runner := NewSubprocessRunner(t.TempDir(), env)
	run := func(prompt, responseID, effort string, session json.RawMessage) (string, string, json.RawMessage, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		var chunks []string
		var capabilities []string
		var state json.RawMessage
		err := runner.Run(ctx, Request{
			Harness: "dsh", Adapter: "dsh-acp", Model: *discovered[0].RuntimeModel, ConfiguredModel: discovered[0].ID,
			Effort: effort, Prompt: prompt, SessionID: "dsh-e2e", ResponseMessageID: responseID,
			Session: session, ProjectPath: repo, RuntimeRoot: runtimeRoot,
		}, func(output Output) error {
			switch output.Type {
			case "chunk":
				chunks = append(chunks, string(output.Chunk))
			case "capability":
				capabilities = append(capabilities, string(output.Capability))
			case "session":
				state = append(state[:0], output.State...)
			}
			return nil
		})
		return strings.Join(chunks, ""), strings.Join(capabilities, ""), state, err
	}

	firstStream, firstCapabilities, state, err := run("Use todo_write once, then answer.", "assistant_dsh_1", "", nil)
	if err != nil || !strings.Contains(firstStream, "DSH_E2E_OK") || strings.Contains(firstStream, "tool-input-error") || !strings.Contains(firstCapabilities, "Verify DSH ACP") || !strings.Contains(string(state), `"acpSessionId"`) {
		t.Fatalf("first stream=%q capabilities=%q state=%s err=%v", firstStream, firstCapabilities, state, err)
	}
	// Tool calls carry DSH's tool names, and the context meter DSH's own
	// measurement of the fixture model's window.
	if !strings.Contains(firstStream, `"toolName":"bash"`) || !strings.Contains(firstStream, `"toolName":"todo_write"`) || !strings.Contains(firstStream, `"contextWindowTokens":1000000`) || !regexp.MustCompile(`"totalTokens":[1-9][0-9]*\},"contextWindowTokens":1000000`).MatchString(firstStream) {
		t.Fatalf("first stream tool names or context usage: %q", firstStream)
	}
	secondStream, _, resumedState, err := run("Confirm this resumed session.", "assistant_dsh_2", "low", state)
	if err != nil || !strings.Contains(secondStream, "DSH_RESUME_OK") || !strings.Contains(string(resumedState), `"acpSessionId"`) {
		t.Fatalf("resumed stream=%q state=%s err=%v", secondStream, resumedState, err)
	}
	// A conversation started by another DSH version cannot attach to this
	// launch; the turn continues in a new DSH session instead of failing.
	earlier := strings.Replace(string(resumedState), `"agentIdentity":"`, `"agentIdentity":"earlier-`, 1)
	if earlier == string(resumedState) {
		t.Fatalf("resumed state has no ACP agent identity: %s", resumedState)
	}
	freshStream, _, freshState, err := run("Continue after the DSH update.", "assistant_dsh_3", "off", json.RawMessage(earlier))
	if err != nil || !strings.Contains(freshStream, "DSH_FRESH_OK") || !strings.Contains(string(freshState), `"acpSessionId"`) || string(freshState) == string(resumedState) {
		t.Fatalf("fresh stream=%q state=%s err=%v", freshStream, freshState, err)
	}

	apiMu.Lock()
	defer apiMu.Unlock()
	if len(apiRequests) != 4 {
		t.Fatalf("fixture API received %d requests: %#v", len(apiRequests), apiRequests)
	}
	// The first turn runs at the model's default level, the resumed one at
	// the picked "low", the fresh one with thinking off.
	for index, body := range apiRequests {
		thinking, ok := body["chat_template_kwargs"].(map[string]any)
		enabled, effort := any(true), any("high")
		switch index {
		case 2:
			effort = "low"
		case 3:
			enabled, effort = false, nil
		}
		if body["model"] != "test-model" || !ok || thinking["enable_thinking"] != enabled || thinking["reasoning_effort"] != effort {
			t.Errorf("request %d model=%v chat_template_kwargs=%v", index+1, body["model"], body["chat_template_kwargs"])
		}
		if apiAuthorization[index] != "Bearer dieter-e2e-key" {
			t.Errorf("request %d authorization=%q", index+1, apiAuthorization[index])
		}
	}
	homeMessages, _ := json.Marshal(apiRequests[1]["messages"])
	if !strings.Contains(string(homeMessages), "DSH_HOME_IS="+userHome) {
		t.Errorf("DSH's shell did not run with the user's home %q: %s", userHome, homeMessages)
	}
	if _, err := os.Stat(filepath.Join(userHome, ".dieter-dsh-unsandboxed")); err != nil {
		t.Errorf("DSH's sandbox kept its shell from writing outside the worktree: %v", err)
	}
	freshMessages, _ := json.Marshal(apiRequests[3]["messages"])
	if !strings.Contains(string(freshMessages), "new DeepSeek Harness session") || strings.Contains(string(freshMessages), "Use todo_write once") {
		t.Errorf("fresh session request messages=%s", freshMessages)
	}
}

func TestSubprocessRunnerMockIntegration(t *testing.T) {
	cwd, _ := os.Getwd()
	runtimeDir := filepath.Join(cwd, "runtime")
	if _, err := os.Stat(filepath.Join(runtimeDir, "node_modules")); err != nil {
		t.Skip("local harness dependencies are not installed")
	}
	stagedRuntime := t.TempDir()
	if err := stageRuntimeAssets(stagedRuntime); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(runtimeDir, "node_modules"), filepath.Join(stagedRuntime, "node_modules")); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := Environment{RuntimeDir: stagedRuntime}
	runner := NewSubprocessRunner(t.TempDir(), env)
	var chunks []string
	var capabilities []string
	heartbeats := 0
	err := runner.Run(context.Background(), Request{Harness: "mock", Prompt: "hello", SessionID: "card", ResponseMessageID: "assistant_1", ProjectPath: repo, RuntimeRoot: filepath.Join(t.TempDir(), "runtime")}, func(output Output) error {
		if output.Type == "heartbeat" {
			heartbeats++
		}
		if output.Type == "chunk" {
			chunks = append(chunks, string(output.Chunk))
		}
		if output.Type == "capability" {
			capabilities = append(capabilities, string(output.Capability))
		}
		return nil
	})
	stream := strings.Join(chunks, "")
	capabilityStream := strings.Join(capabilities, "")
	if err != nil || heartbeats == 0 || !strings.Contains(stream, "Mock harness received: hello") || !strings.Contains(stream, `"messageId":"assistant_1"`) || !strings.Contains(stream, `"type":"message-metadata"`) || !strings.Contains(stream, `"messageMetadata":{"createdAt":`) || !strings.Contains(stream, `"totalTokens":150`) || !strings.Contains(stream, `"contextWindowTokens":1000`) || !strings.Contains(capabilityStream, `"id":"task-plan"`) || !strings.Contains(capabilityStream, `"state":"completed"`) {
		t.Fatalf("chunks=%q capabilities=%q heartbeats=%d err=%v", chunks, capabilities, heartbeats, err)
	}
}

func TestSubprocessRunnerKeepsConcurrentProjectWorkspacesIsolated(t *testing.T) {
	cwd, _ := os.Getwd()
	runtimeDir := filepath.Join(cwd, "runtime")
	if _, err := os.Stat(filepath.Join(runtimeDir, "node_modules")); err != nil {
		t.Skip("local harness dependencies are not installed")
	}
	base := t.TempDir()
	projectA := filepath.Join(base, "project-a")
	projectB := filepath.Join(base, "project-b")
	for _, project := range []string{projectA, projectB} {
		if err := os.MkdirAll(project, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runtimeRoot := filepath.Join(base, "shared-runtime")
	env := Environment{RuntimeDir: runtimeDir}
	runner := NewSubprocessRunner(t.TempDir(), env)
	type result struct {
		session string
		stream  string
		err     error
	}
	results := make(chan result, 2)
	var wait sync.WaitGroup
	for _, request := range []Request{
		{Harness: "mock", Prompt: "mock-concurrent-workspace-write", SessionID: "card-a", ResponseMessageID: "assistant-a", ProjectPath: projectA, RuntimeRoot: runtimeRoot},
		{Harness: "mock", Prompt: "mock-concurrent-workspace-write", SessionID: "card-b", ResponseMessageID: "assistant-b", ProjectPath: projectB, RuntimeRoot: runtimeRoot},
	} {
		request := request
		wait.Add(1)
		go func() {
			defer wait.Done()
			var chunks []string
			err := runner.Run(context.Background(), request, func(output Output) error {
				if output.Type == "chunk" {
					chunks = append(chunks, string(output.Chunk))
				}
				return nil
			})
			results <- result{session: request.SessionID, stream: strings.Join(chunks, ""), err: err}
		}()
	}
	wait.Wait()
	close(results)
	for result := range results {
		project := projectA
		if result.session == "card-b" {
			project = projectB
		}
		if result.err != nil || !strings.Contains(result.stream, project) {
			t.Fatalf("session=%s stream=%q err=%v", result.session, result.stream, result.err)
		}
	}
	for _, marker := range []string{
		filepath.Join(projectA, ".dieter-mock-card-a"),
		filepath.Join(projectB, ".dieter-mock-card-b"),
	} {
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("missing marker %s: %v", marker, err)
		}
	}
	for _, marker := range []string{
		filepath.Join(projectA, ".dieter-mock-card-b"),
		filepath.Join(projectB, ".dieter-mock-card-a"),
	} {
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cross-workspace marker %s err=%v", marker, err)
		}
	}
}

func TestSubprocessRunnerRetainsDiagnosticsAfterStructuredError(t *testing.T) {
	runtimeDir := t.TempDir()
	script := `process.stdin.once('data', () => {
  process.stderr.write('provider stderr: context window exceeded\n');
  process.stdout.write(JSON.stringify({type:'error', error:'codex exited 1'}) + '\n');
  process.exitCode = 1;
});`
	if err := os.WriteFile(filepath.Join(runtimeDir, "runner.mjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	env := Environment{RuntimeDir: runtimeDir}
	runner := NewSubprocessRunner(t.TempDir(), env)
	var reported string
	err := runner.Run(context.Background(), Request{
		Harness: "codex", Prompt: "fail", SessionID: "card", ProjectPath: t.TempDir(), RuntimeRoot: t.TempDir(),
	}, func(output Output) error {
		if output.Type == "error" {
			reported = output.Message
		}
		return nil
	})
	if reported != "codex exited 1" || err == nil || !strings.Contains(err.Error(), "codex exited 1") ||
		!strings.Contains(err.Error(), "provider stderr: context window exceeded") {
		t.Fatalf("reported=%q err=%v", reported, err)
	}
}

// Clients summarize a failed turn by the first line of its error text. A
// retry notice or unrelated stderr must never replace the harness's own error.
func TestSubprocessRunnerKeepsFailureOnItsOwnSummaryLine(t *testing.T) {
	runtimeDir := t.TempDir()
	script := `process.stdin.once('data', () => {
  process.stderr.write('The sandbox implementation does not support configuring request transformations, so credential brokering does not work. Falling back to less secure credential forwarding.\n');
  process.stderr.write('[harness:codex:stderr] [harness:codex:warn] Reconnecting... 5/5 (stream disconnected before completion)\n');
  process.stdout.write(JSON.stringify({type:'chunk', chunk:{type:'error', errorText:'stream disconnected before completion: Transport error'}}) + '\n');
});`
	if err := os.WriteFile(filepath.Join(runtimeDir, "runner.mjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	env := Environment{RuntimeDir: runtimeDir}
	err := NewSubprocessRunner(t.TempDir(), env).Run(context.Background(), Request{
		Harness: "codex", Prompt: "fail", SessionID: "card", ProjectPath: t.TempDir(), RuntimeRoot: t.TempDir(),
	}, func(Output) error { return nil })
	want := "stream disconnected before completion: Transport error\n\n[harness:codex:stderr] [harness:codex:warn] Reconnecting... 5/5 (stream disconnected before completion)"
	if err == nil || err.Error() != want {
		t.Fatalf("err=%q, want %q", err, want)
	}
}

func TestSubprocessRunnerRetainsDiagnosticsAfterUIError(t *testing.T) {
	runtimeDir := t.TempDir()
	script := `process.stdin.once('data', () => {
  process.stderr.write('ACP model mapping is required when a model is set.\n');
  process.stdout.write(JSON.stringify({type:'chunk', chunk:{type:'error', errorText:'An error occurred.'}}) + '\n');
});`
	if err := os.WriteFile(filepath.Join(runtimeDir, "runner.mjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	env := Environment{RuntimeDir: runtimeDir}
	runner := NewSubprocessRunner(t.TempDir(), env)
	emittedErrorChunk := false
	err := runner.Run(context.Background(), Request{
		Harness: "omp", Prompt: "fail", SessionID: "card", ProjectPath: t.TempDir(), RuntimeRoot: t.TempDir(),
	}, func(output Output) error {
		if output.Type == "chunk" && strings.Contains(string(output.Chunk), `"type":"error"`) {
			emittedErrorChunk = true
		}
		return nil
	})
	if emittedErrorChunk || err == nil || !strings.Contains(err.Error(), "An error occurred.") ||
		!strings.Contains(err.Error(), "ACP model mapping is required when a model is set.") {
		t.Fatalf("emittedErrorChunk=%v err=%v", emittedErrorChunk, err)
	}
}
