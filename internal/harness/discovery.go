package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dbpprt/dieter/internal/platform/fault"
)

const discoveryTTL = 5 * time.Minute

// refreshAnswerMargin is how long before its caller's deadline Refresh stops
// waiting for discovery, so the caller still receives the catalog.
const refreshAnswerMargin = 2 * time.Second

var ErrCatalogUnavailable = fault.New(fault.Unavailable, "harness model catalog is temporarily unavailable")

var errCatalogShutDown = errors.New("harness catalog is shut down")

type discoveryResult struct {
	id     string
	models []Model
	err    error
}

type targetedDiscoveryCall struct {
	done chan struct{}
	err  error
}

// Refresh asks each installed harness for its current model and reasoning
// capabilities. The YAML registry remains the compatibility and
// provider-options layer; successfully discovered models are what clients see.
//
// Discovery outlives the request that starts it: the first DSH discovery after
// an update installs DSH from npm, which takes longer than a client's RPC
// deadline. Shortly before ctx's deadline Refresh answers with the current
// catalog, and the refresh publishes its result when it finishes; each
// provider command keeps its own timeout.
func (c *Catalog) Refresh(ctx context.Context) []Adapter {
	var adapters []Adapter
	if c.static {
		adapters = c.Adapters()
	} else {
		adapters = c.refreshed(ctx)
	}
	if !c.readiness {
		return adapters
	}
	return c.withNotices(ctx, adapters)
}

func (c *Catalog) refreshed(ctx context.Context) []Adapter {
	if done := c.startRefresh(); done != nil {
		wait := ctx
		if deadline, ok := ctx.Deadline(); ok {
			var cancel context.CancelFunc
			wait, cancel = context.WithDeadline(ctx, deadline.Add(-refreshAnswerMargin))
			defer cancel()
		}
		select {
		case <-done:
		case <-wait.Done():
		}
	}
	return c.Adapters()
}

// startRefresh starts a full refresh unless the catalog is fresh, joining one
// that is already running. It returns nil when there is nothing to wait for.
func (c *Catalog) startRefresh() <-chan struct{} {
	c.discoveryMu.Lock()
	defer c.discoveryMu.Unlock()
	if c.refreshing != nil {
		return c.refreshing
	}
	c.mu.RLock()
	fresh := time.Since(c.discoveryUpdated) < discoveryTTL && len(c.discovered) > 0
	c.mu.RUnlock()
	if fresh {
		return nil
	}
	done := make(chan struct{})
	started := c.goBackground(func(background context.Context) {
		c.refreshAll(background)
		c.discoveryMu.Lock()
		c.refreshing = nil
		c.discoveryMu.Unlock()
		close(done)
	})
	if !started {
		return nil
	}
	c.refreshing = done
	return done
}

// goBackground runs discovery work on the catalog's lifetime unless the
// catalog is shut down.
func (c *Catalog) goBackground(work func(context.Context)) bool {
	c.backgroundMu.Lock()
	defer c.backgroundMu.Unlock()
	if c.closed {
		return false
	}
	c.background.Add(1)
	go func() {
		defer c.background.Done()
		work(c.lifetime)
	}()
	return true
}

// Shutdown cancels running discovery and waits, up to ctx, for its commands
// to stop. Later refreshes keep the catalog as it is.
func (c *Catalog) Shutdown(ctx context.Context) {
	c.backgroundMu.Lock()
	c.closed = true
	c.backgroundMu.Unlock()
	c.stop()
	stopped := make(chan struct{})
	go func() {
		c.background.Wait()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-ctx.Done():
	}
}

// ResolveSelectionWithRefresh validates a selection against the current
// catalog and performs one bounded, provider-only discovery when a dynamic
// model is missing. This closes the gap between a catalog advertised to a
// client and a later create/resume request without weakening strict model
// validation.
func (c *Catalog) ResolveSelectionWithRefresh(ctx context.Context, providerID, modelID string) (Adapter, Model, error) {
	adapter, model, err := c.ResolveSelection(providerID, modelID)
	if err == nil || strings.TrimSpace(modelID) == "" || c.static {
		return adapter, model, err
	}
	if _, ok := c.ResolveAdapter(strings.TrimSpace(providerID)); !ok {
		return adapter, model, err
	}

	refreshErr := c.refreshAdapterOnce(ctx, strings.TrimSpace(providerID))
	if refreshErr != nil {
		if ctx.Err() != nil {
			return adapter, model, ctx.Err()
		}
		return adapter, model, fmt.Errorf(
			"%w: could not refresh %q before validating model %q: %w",
			ErrCatalogUnavailable, strings.TrimSpace(providerID), strings.TrimSpace(modelID), refreshErr,
		)
	}
	return c.ResolveSelection(providerID, modelID)
}

func (c *Catalog) refreshAll(ctx context.Context) {
	base := c.configuredSnapshot()

	results := make(chan discoveryResult, len(base))
	var wait sync.WaitGroup
	for _, adapter := range base {
		adapter := adapter
		if !discoverable(adapter) {
			continue
		}
		wait.Add(1)
		go func() {
			defer wait.Done()
			results <- c.discoverAdapter(ctx, adapter.ID)
		}()
	}
	wait.Wait()
	close(results)
	byID := map[string]discoveryResult{}
	for item := range results {
		byID[item.id] = item
	}
	// Snapshot at publication time so a successful provider-only recovery that
	// completed while this full refresh was running cannot be overwritten by a
	// slower failure from the full refresh.
	previous := catalogByID(c.discoveredSnapshot())
	for index := range base {
		if !discoverable(base[index]) {
			continue
		}
		result := byID[base[index].ID]
		if result.err == nil && len(result.models) > 0 {
			base[index] = mergeDiscoveredAdapter(base[index], result.models)
			continue
		}
		if retained, ok := previous[base[index].ID]; ok {
			base[index] = retained
			slog.Warn("harness model discovery failed; retaining last-known-good catalog", "harness", base[index].ID, "error", result.err)
		} else if result.err != nil {
			slog.Debug("harness model discovery failed; using configured catalog", "harness", base[index].ID, "error", result.err)
		}
	}
	c.mu.Lock()
	c.discovered = base
	c.discoveryUpdated = time.Now()
	c.mu.Unlock()
}

// refreshAdapterOnce runs one provider's discovery, joining a running one for
// the same provider. Like Refresh, the discovery outlives ctx; a caller whose
// ctx ends first gets ctx's error.
func (c *Catalog) refreshAdapterOnce(ctx context.Context, providerID string) error {
	c.targetedMu.Lock()
	call := c.targetedCalls[providerID]
	if call == nil {
		call = &targetedDiscoveryCall{done: make(chan struct{})}
		started := c.goBackground(func(background context.Context) {
			err := c.refreshAdapter(background, providerID)
			c.targetedMu.Lock()
			call.err = err
			delete(c.targetedCalls, providerID)
			close(call.done)
			c.targetedMu.Unlock()
		})
		if !started {
			c.targetedMu.Unlock()
			return errCatalogShutDown
		}
		c.targetedCalls[providerID] = call
	}
	c.targetedMu.Unlock()
	select {
	case <-call.done:
		return call.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Catalog) refreshAdapter(ctx context.Context, providerID string) error {
	base := c.configuredSnapshot()
	var configured Adapter
	found := false
	for _, adapter := range base {
		if adapter.ID == providerID {
			configured, found = adapter, true
			break
		}
	}
	if !found {
		return fmt.Errorf("unsupported harness %q", providerID)
	}
	result := c.discoverAdapter(ctx, providerID)
	if result.err != nil {
		slog.Warn("targeted harness model discovery failed", "harness", providerID, "error", result.err)
		return result.err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	source := c.discovered
	if len(source) == 0 {
		source = c.configured
	}
	next := make([]Adapter, len(source))
	for index, adapter := range source {
		next[index] = cloneAdapter(adapter)
		if adapter.ID == providerID {
			next[index] = mergeDiscoveredAdapter(configured, result.models)
		}
	}
	c.discovered = next
	return nil
}

func (c *Catalog) discoverAdapter(ctx context.Context, providerID string) discoveryResult {
	// Pi needs two native RPC rounds (models, then per-model levels), and
	// provider CLIs can contend for startup I/O when refreshed together.
	timeout := 30 * time.Second
	// The first ACP-backed discovery prepares the same pinned implementation a
	// turn will use. Subsequent refreshes reuse its content-addressed install.
	if providerID == "dsh" {
		timeout = 10 * time.Minute
	}
	commandCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	models, err := c.discoverProvider(commandCtx, providerID)
	if err == nil && len(models) == 0 {
		err = errors.New("discovery returned no models")
	}
	return discoveryResult{id: providerID, models: models, err: err}
}

func (c *Catalog) configuredSnapshot() []Adapter {
	c.mu.RLock()
	defer c.mu.RUnlock()
	result := make([]Adapter, len(c.configured))
	for index, adapter := range c.configured {
		result[index] = cloneAdapter(adapter)
	}
	return result
}

func (c *Catalog) discoveredSnapshot() []Adapter {
	c.mu.RLock()
	defer c.mu.RUnlock()
	result := make([]Adapter, len(c.discovered))
	for index, adapter := range c.discovered {
		result[index] = cloneAdapter(adapter)
	}
	return result
}

// discoverable reports whether an adapter has a model discovery integration.
// The mock harness, Strix (which takes LiteLLM model ids as configured) and
// Oh My Pi (whose models are the managed Claude and ChatGPT models its
// accounts run, ADR 0007) use their catalog models as they are.
func discoverable(adapter Adapter) bool {
	return adapter.ID != "mock" && adapter.Runtime != "mock" && adapter.Runtime != strixRuntime && adapter.Runtime != "omp-acp"
}

func catalogByID(values []Adapter) map[string]Adapter {
	result := make(map[string]Adapter, len(values))
	for _, adapter := range values {
		result[adapter.ID] = adapter
	}
	return result
}

func (c *Catalog) discoverModels(ctx context.Context, provider string) ([]Model, error) {
	switch provider {
	case "codex":
		return c.discoverCodexModels()
	case "claude-code":
		output, err := c.runDiscovery(ctx, "claude", "--help")
		if err != nil {
			return nil, err
		}
		return parseClaudeHelp(output)
	case "pi":
		return c.discoverPiModels(ctx)
	case "dsh":
		return c.discoverDSHModels(ctx)
	default:
		return nil, fmt.Errorf("no discovery integration for %s", provider)
	}
}

type dshDiscoveryDocument struct {
	Models []struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		RuntimeModel string `json:"runtimeModel"`
		// Efforts are the model's ACP reasoning_effort values; DefaultEffort
		// is the value a new session starts with.
		Efforts       []string `json:"efforts"`
		DefaultEffort string   `json:"defaultEffort"`
	} `json:"models"`
}

func (c *Catalog) discoverDSHModels(ctx context.Context) ([]Model, error) {
	output, err := c.runDSHDiscovery(ctx)
	if err != nil {
		return nil, err
	}
	var document dshDiscoveryDocument
	if err := json.Unmarshal(output, &document); err != nil {
		return nil, fmt.Errorf("decode DSH ACP model catalog: %w", err)
	}
	models := make([]Model, 0, len(document.Models))
	seen := map[string]bool{}
	for _, item := range document.Models {
		id, name, runtimeModel := strings.TrimSpace(item.ID), strings.TrimSpace(item.Name), strings.TrimSpace(item.RuntimeModel)
		if id == "" || name == "" || runtimeModel == "" || seen[id] {
			continue
		}
		seen[id] = true
		model := Model{ID: id, Name: name, RuntimeModel: &runtimeModel}
		for _, effort := range item.Efforts {
			if effort = strings.TrimSpace(effort); effort != "" && !supportsEffort(model, effort) {
				model.Efforts = append(model.Efforts, effort)
			}
		}
		if effort := strings.TrimSpace(item.DefaultEffort); supportsEffort(model, effort) {
			model.DefaultEffort = effort
		}
		// A model without DSH's reasoning option takes no effort.
		model.NoEffort = len(model.Efforts) == 0
		models = append(models, model)
	}
	if len(models) == 0 {
		return nil, errors.New("DSH ACP model catalog is empty")
	}
	return models, nil
}

func (c *Catalog) runDSHDiscoveryCommand(ctx context.Context) ([]byte, error) {
	dshHome := strings.TrimSpace(c.env.Value("DSH_HOME"))
	if dshHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dshHome = filepath.Join(home, ".dsh")
	}
	if info, err := os.Stat(dshHome); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("DSH home %q is not initialized", dshHome)
	}

	dieterHome, err := c.discoveryHome()
	if err != nil {
		return nil, err
	}
	runtimeDir, err := NewSubprocessRunner(dieterHome, c.env).ensure(ctx)
	if err != nil {
		return nil, err
	}
	discoveryRoot := filepath.Join(dieterHome, "runtime", "harness", "dsh-discovery")
	command := exec.CommandContext(ctx, discoveryExecutable("node"), filepath.Join(runtimeDir, "dsh-discovery.mjs"), discoveryRoot)
	prepareHarnessCommand(command)
	command.WaitDelay = 9 * time.Second
	command.Dir = runtimeDir
	command.Env = c.env.harnessEnvironment()
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		return nil, fmt.Errorf("discover DSH ACP models: %s", message)
	}
	return output, nil
}

func mergeDiscoveredAdapter(adapter Adapter, visible []Model) Adapter {
	known := make(map[string]bool, len(visible))
	configured := make(map[string]Model, len(adapter.Models))
	for _, model := range adapter.Models {
		configured[model.ID] = model
	}
	efforts := map[string]bool{}
	for index := range visible {
		model := &visible[index]
		if configuredModel, ok := configured[model.ID]; ok && configuredModel.DefaultEffort != "" && supportsEffort(*model, configuredModel.DefaultEffort) {
			model.DefaultEffort = configuredModel.DefaultEffort
		}
		known[model.ID] = true
		for _, effort := range model.Efforts {
			efforts[effort] = true
		}
	}
	for _, model := range adapter.Models {
		if !known[model.ID] {
			model.Hidden = true
			visible = append(visible, model)
		}
	}
	if !known[adapter.DefaultModel] && len(visible) > 0 {
		adapter.DefaultModel = visible[0].ID
	}
	adapter.Models = visible
	if len(efforts) == 0 {
		adapter.Effort = nil
		return adapter
	}
	ids := make([]string, 0, len(efforts))
	for id := range efforts {
		ids = append(ids, id)
	}
	sort.SliceStable(ids, func(i, j int) bool { return effortRank(ids[i]) < effortRank(ids[j]) })
	options := make([]EffortOption, 0, len(ids))
	for _, id := range ids {
		options = append(options, EffortOption{ID: id, Name: effortName(id)})
	}
	label := "Thinking"
	if adapter.ID == "codex" {
		label = "Reasoning"
	}
	adapter.Effort = &EffortConfig{Label: label, Options: options}
	return adapter
}

func supportsEffort(model Model, effort string) bool {
	for _, supported := range model.Efforts {
		if supported == effort {
			return true
		}
	}
	return false
}

func (c *Catalog) runDiscoveryCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, discoveryExecutable(name), args...)
	command.Env = c.env.discoveryEnvironment()
	return command.Output()
}

// discoveryHome is the DIETER_HOME whose pinned runtimes discovery reuses.
func (c *Catalog) discoveryHome() (string, error) {
	if c.root != "" {
		return c.root, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".dieter"), nil
}

func discoveryExecutable(name string) string {
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return name
	}
	for _, directory := range []string{filepath.Join(home, ".bun", "bin"), filepath.Join(home, ".local", "bin")} {
		candidate := filepath.Join(directory, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return name
}

func (e Environment) discoveryEnvironment() []string {
	environment := e.environ()
	home, err := os.UserHomeDir()
	if err != nil {
		return environment
	}
	path := e.Value("PATH")
	prefixes := []string{filepath.Join(home, ".bun", "bin"), filepath.Join(home, ".local", "bin")}
	filtered := environment[:0]
	for _, value := range environment {
		if !strings.HasPrefix(value, "PATH=") {
			filtered = append(filtered, value)
		}
	}
	return append(filtered, "PATH="+strings.Join(append(prefixes, path), string(os.PathListSeparator)))
}

type codexCache struct {
	Models []struct {
		Slug                   string `json:"slug"`
		DisplayName            string `json:"display_name"`
		Visibility             string `json:"visibility"`
		SupportedInAPI         bool   `json:"supported_in_api"`
		ContextWindow          int    `json:"context_window"`
		DefaultReasoningLevel  string `json:"default_reasoning_level"`
		SupportedReasoningList []struct {
			Effort string `json:"effort"`
		} `json:"supported_reasoning_levels"`
	} `json:"models"`
}

func (c *Catalog) discoverCodexModels() ([]Model, error) {
	data, err := os.ReadFile(c.codexModelsCache())
	if err != nil {
		return nil, err
	}
	return ParseCodexModelsCache(data)
}

// ParseCodexModelsCache reads the models a Codex home's models_cache.json
// lists: the visible ones, with their context windows and reasoning levels.
func ParseCodexModelsCache(data []byte) ([]Model, error) {
	var cache codexCache
	if err := json.Unmarshal(data, &cache); err != nil {
		return nil, err
	}
	models := make([]Model, 0, len(cache.Models))
	for _, item := range cache.Models {
		if item.Slug == "" || item.Visibility != "list" {
			continue
		}
		model := Model{ID: item.Slug, Name: item.DisplayName, ContextWindow: item.ContextWindow, DefaultEffort: item.DefaultReasoningLevel}
		for _, level := range item.SupportedReasoningList {
			if level.Effort != "" {
				model.Efforts = append(model.Efforts, level.Effort)
			}
		}
		models = append(models, model)
	}
	return models, nil
}

var (
	claudeEffortPattern = regexp.MustCompile(`(?s)--effort <level>.*?\(([^)]+)\)`)
	claudeAliasPattern  = regexp.MustCompile(`(?s)--model <model>.*?\(e\.g\.\s*(.*?)\)\s*or a`)
	quotedValuePattern  = regexp.MustCompile(`'([^']+)'`)
)

func parseClaudeHelp(data []byte) ([]Model, error) {
	text := string(data)
	effortMatch := claudeEffortPattern.FindStringSubmatch(text)
	aliasMatch := claudeAliasPattern.FindStringSubmatch(text)
	if len(aliasMatch) < 2 {
		return nil, fmt.Errorf("claude help did not advertise model aliases")
	}
	efforts := []string{}
	if len(effortMatch) > 1 {
		for _, value := range strings.Split(effortMatch[1], ",") {
			if value = strings.TrimSpace(value); value != "" {
				efforts = append(efforts, value)
			}
		}
	}
	models := []Model{}
	for _, match := range quotedValuePattern.FindAllStringSubmatch(aliasMatch[1], -1) {
		id := match[1]
		models = append(models, Model{ID: id, Name: titleWords(id), Efforts: append([]string(nil), efforts...)})
	}
	return models, nil
}

type piRPCResponse struct {
	ID      string `json:"id"`
	Success bool   `json:"success"`
	Data    struct {
		Models []struct {
			Provider      string `json:"provider"`
			ID            string `json:"id"`
			Name          string `json:"name"`
			ContextWindow int    `json:"contextWindow"`
		} `json:"models"`
		Levels []string `json:"levels"`
	} `json:"data"`
}

func (c *Catalog) discoverPiModels(ctx context.Context) ([]Model, error) {
	first, err := c.runPiRPC(ctx, []map[string]any{{"id": "models", "type": "get_available_models"}})
	if err != nil {
		return nil, err
	}
	var advertised []struct {
		Provider      string
		ID            string
		Name          string
		ContextWindow int
	}
	for _, response := range first {
		if response.ID == "models" && response.Success {
			for _, item := range response.Data.Models {
				advertised = append(advertised, struct {
					Provider      string
					ID            string
					Name          string
					ContextWindow int
				}{item.Provider, item.ID, item.Name, item.ContextWindow})
			}
		}
	}
	if len(advertised) == 0 {
		return nil, fmt.Errorf("pi returned no models")
	}
	commands := make([]map[string]any, 0, len(advertised)*2)
	for index, item := range advertised {
		commands = append(commands,
			map[string]any{"id": fmt.Sprintf("set-%d", index), "type": "set_model", "provider": item.Provider, "modelId": item.ID},
			map[string]any{"id": fmt.Sprintf("levels-%d", index), "type": "get_available_thinking_levels"},
		)
	}
	responses, err := c.runPiRPC(ctx, commands)
	if err != nil {
		return nil, err
	}
	levels := map[int][]string{}
	for _, response := range responses {
		var index int
		if _, err := fmt.Sscanf(response.ID, "levels-%d", &index); err == nil && response.Success {
			levels[index] = response.Data.Levels
		}
	}
	models := make([]Model, 0, len(advertised))
	for index, item := range advertised {
		id := item.ID
		if item.Provider != "" {
			id = item.Provider + "/" + item.ID
		}
		models = append(models, Model{ID: id, Name: item.Name, ContextWindow: item.ContextWindow, Efforts: levels[index]})
	}
	return models, nil
}

func (c *Catalog) runPiRPC(ctx context.Context, commands []map[string]any) ([]piRPCResponse, error) {
	var input bytes.Buffer
	for _, command := range commands {
		if err := json.NewEncoder(&input).Encode(command); err != nil {
			return nil, err
		}
	}
	command := exec.CommandContext(ctx, discoveryExecutable("pi"), "--mode", "rpc", "--no-session", "--no-tools", "--no-extensions", "--no-skills", "--no-context-files")
	command.Env = c.env.discoveryEnvironment()
	command.Stdin = &input
	output, err := command.Output()
	if err != nil {
		return nil, err
	}
	responses := []piRPCResponse{}
	scanner := bufio.NewScanner(bytes.NewReader(output))
	for scanner.Scan() {
		var response piRPCResponse
		if json.Unmarshal(scanner.Bytes(), &response) == nil && response.ID != "" {
			responses = append(responses, response)
		}
	}
	return responses, scanner.Err()
}

func effortRank(id string) string {
	order := map[string]string{"off": "00", "minimal": "01", "low": "02", "medium": "03", "high": "04", "xhigh": "05", "max": "06", "ultra": "07", "auto": "08"}
	if rank := order[id]; rank != "" {
		return rank
	}
	return "50-" + id
}

func effortName(id string) string {
	if id == "xhigh" {
		return "Extra high"
	}
	return titleWords(id)
}

func titleWords(value string) string {
	value = strings.ReplaceAll(value, "-", " ")
	return strings.Title(value) //nolint:staticcheck // capability labels are short ASCII identifiers
}

// codexModelsCache is the newest models_cache.json among the provider
// account homes, else the host's CODEX_HOME (~/.codex).
func (c *Catalog) codexModelsCache() string {
	newest, newestTime := "", time.Time{}
	if c.env.CodexModelHomes != nil {
		for _, home := range c.env.CodexModelHomes() {
			path := filepath.Join(home, "models_cache.json")
			if info, err := os.Stat(path); err == nil && info.ModTime().After(newestTime) {
				newest, newestTime = path, info.ModTime()
			}
		}
	}
	if newest != "" {
		return newest
	}
	root := strings.TrimSpace(c.env.Value("CODEX_HOME"))
	if root == "" {
		if home, err := os.UserHomeDir(); err == nil {
			root = filepath.Join(home, ".codex")
		}
	}
	return filepath.Join(root, "models_cache.json")
}
