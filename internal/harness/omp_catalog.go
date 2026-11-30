package harness

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dbpprt/dieter/internal/platform/fsx"
)

// OMPModel is one model of Oh My Pi's offline catalog.
type OMPModel struct {
	Selector      string   `json:"selector"`
	Name          string   `json:"name,omitempty"`
	ContextWindow int      `json:"contextWindow,omitempty"`
	Thinking      []string `json:"thinking,omitempty"`
}

// ompCatalog is the models Oh My Pi can run, learned once per process (and
// cached on disk per runtime digest). Until it is known, Oh My Pi is offered
// only its configured models.
type ompCatalog struct {
	mu          sync.Mutex
	fetch       func(context.Context) ([]OMPModel, error)
	synchronous bool
	models      map[string]OMPModel
	known       bool
	running     bool
	retryAt     time.Time
}

const (
	// ompCatalogTimeout bounds a whole computation, which may install the
	// runtime and the managed Bun first.
	ompCatalogTimeout = 10 * time.Minute
	// ompCatalogRunTimeout bounds the `omp models` run itself.
	ompCatalogRunTimeout = 60 * time.Second
	ompCatalogRetry      = 15 * time.Minute
	ompCatalogMaxOutput  = 1 << 20
	ompCatalogMaxModels  = 512
	// ompUnreachableBaseURL is where the offline run's providers point, so
	// nothing leaves the machine.
	ompUnreachableBaseURL = "http://127.0.0.1:9"
)

// ompSelectorPattern is the selector shape the runtime accepts
// (provider-options.mjs).
var ompSelectorPattern = regexp.MustCompile(`^(anthropic|openai-codex)/[A-Za-z0-9._-]+$`)

// ValidOMPSelector reports whether value is a Claude or ChatGPT model selector
// Oh My Pi accepts ("anthropic/claude-opus-5-5", "openai-codex/gpt-6-sol").
func ValidOMPSelector(value string) bool {
	return len(value) <= 160 && ompSelectorPattern.MatchString(value)
}

// SetOMPModelCatalog replaces how the catalog learns Oh My Pi's offline
// models, for tests and fixtures; it is asked synchronously.
func (c *Catalog) SetOMPModelCatalog(fetch func(context.Context) ([]OMPModel, error)) {
	c.omp.mu.Lock()
	c.omp.fetch, c.omp.synchronous = fetch, true
	c.omp.models, c.omp.known, c.omp.retryAt = nil, false, time.Time{}
	c.omp.mu.Unlock()
}

// ompModels returns Oh My Pi's offline catalog by selector when it is known.
// Otherwise it starts learning it (in the background for the real catalog)
// and reports false.
func (c *Catalog) ompModels() (map[string]OMPModel, bool) {
	c.omp.mu.Lock()
	if c.omp.known {
		models := c.omp.models
		c.omp.mu.Unlock()
		return models, true
	}
	fetch := c.omp.fetch
	if fetch == nil || c.omp.running || time.Now().Before(c.omp.retryAt) {
		c.omp.mu.Unlock()
		return nil, false
	}
	c.omp.running = true
	synchronous := c.omp.synchronous
	c.omp.mu.Unlock()
	if synchronous {
		return c.learnOMPCatalog(fetch)
	}
	go c.learnOMPCatalog(fetch)
	return nil, false
}

func (c *Catalog) learnOMPCatalog(fetch func(context.Context) ([]OMPModel, error)) (map[string]OMPModel, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), ompCatalogTimeout)
	defer cancel()
	models, err := fetch(ctx)
	if err == nil && len(models) == 0 {
		err = errors.New("Oh My Pi listed no Claude or ChatGPT models")
	}
	c.omp.mu.Lock()
	defer c.omp.mu.Unlock()
	c.omp.running = false
	if err != nil {
		c.omp.retryAt = time.Now().Add(ompCatalogRetry)
		slog.Warn("Oh My Pi's model catalog is unavailable; offering its configured models", "error", err)
		return nil, false
	}
	index := make(map[string]OMPModel, len(models))
	for _, model := range models {
		index[model.Selector] = model
	}
	c.omp.models, c.omp.known = index, true
	return index, true
}

type ompCatalogFile struct {
	Digest string     `json:"digest"`
	Models []OMPModel `json:"models"`
}

// computeOMPCatalog asks the runtime's pinned Oh My Pi which Claude and
// ChatGPT models it knows, offline: placeholder credentials, providers at an
// unreachable address, a scratch home and agent directory, the managed Bun.
// The answer is cached under DIETER_HOME/runtime/harness/omp-catalog per
// runtime digest.
func (c *Catalog) computeOMPCatalog(ctx context.Context) ([]OMPModel, error) {
	home, err := c.discoveryHome()
	if err != nil {
		return nil, err
	}
	reference, err := NewSubprocessRunner(home, c.env).PrepareRuntime(ctx, "")
	if err != nil {
		return nil, err
	}
	cacheDir := filepath.Join(home, "runtime", "harness", "omp-catalog")
	// A staged runtime (DIETER_HARNESS_RUNTIME_DIR) has no digest to key by.
	cacheable := reference.Digest != "override" && !strings.ContainsAny(reference.Digest, `/\.`) && reference.Digest != ""
	cachePath := filepath.Join(cacheDir, reference.Digest+".json")
	if cacheable {
		if models, ok := readOMPCatalogCache(cachePath, reference.Digest); ok {
			return models, nil
		}
	}
	bunBin, err := ensureManagedBun(ctx, home, c.env.runtimeArchive())
	if err != nil {
		return nil, fmt.Errorf("prepare Oh My Pi's runtime: %w", err)
	}
	output, err := runOMPModels(ctx, reference.Directory, bunBin, cacheDir)
	if err != nil {
		return nil, err
	}
	models, err := parseOMPCatalog(output)
	if err != nil {
		return nil, err
	}
	if cacheable {
		if err := writeOMPCatalogCache(cachePath, reference.Digest, models); err != nil {
			slog.Debug("Oh My Pi's model catalog was not cached", "error", err)
		}
	}
	return models, nil
}

// readOMPCatalogCache reads a cached catalog of the runtime digest.
func readOMPCatalogCache(path, digest string) ([]OMPModel, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > ompCatalogMaxOutput {
		return nil, false
	}
	var cached ompCatalogFile
	if json.Unmarshal(raw, &cached) != nil || cached.Digest != digest || len(cached.Models) == 0 {
		return nil, false
	}
	for _, model := range cached.Models {
		if !ValidOMPSelector(model.Selector) {
			return nil, false
		}
	}
	return cached.Models, true
}

func writeOMPCatalogCache(path, digest string, models []OMPModel) error {
	raw, err := json.Marshal(ompCatalogFile{Digest: digest, Models: models})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsx.WriteFile(path, raw, 0o600)
}

// runOMPModels runs `omp models --json --no-extensions` in a scratch
// directory under scratchRoot and removes it afterwards.
func runOMPModels(ctx context.Context, runtimeDir, bunBin, scratchRoot string) ([]byte, error) {
	if err := os.MkdirAll(scratchRoot, 0o700); err != nil {
		return nil, err
	}
	scratch, err := os.MkdirTemp(scratchRoot, ".run-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)
	home, agent := filepath.Join(scratch, "home"), filepath.Join(scratch, "agent")
	for _, dir := range []string{home, agent} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	models := "providers:\n" +
		"  anthropic:\n    baseUrl: \"" + ompUnreachableBaseURL + "\"\n" +
		"  openai-codex:\n    baseUrl: \"" + ompUnreachableBaseURL + "\"\n"
	if err := os.WriteFile(filepath.Join(agent, "models.yml"), []byte(models), 0o600); err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithTimeout(ctx, ompCatalogRunTimeout)
	defer cancel()
	cli := filepath.Join(runtimeDir, "node_modules", "@oh-my-pi", "pi-coding-agent", "dist", "cli.js")
	command := exec.CommandContext(runCtx, filepath.Join(bunBin, "bun"), cli, "models", "--json", "--no-extensions")
	prepareHarnessCommand(command)
	command.WaitDelay = 2 * time.Second
	command.Dir = scratch
	command.Env = []string{
		"HOME=" + home, "TMPDIR=" + scratch, "PATH=" + bunBin + string(os.PathListSeparator) + "/usr/bin:/bin",
		"PI_CODING_AGENT_DIR=" + agent, "NO_COLOR=1",
		// Placeholders: Oh My Pi lists a provider's models only when it has
		// a credential for it. Neither is real, and nothing is sent.
		"ANTHROPIC_OAUTH_TOKEN=sk-ant-oat01-dieter-offline-catalog",
		"OPENAI_CODEX_OAUTH_TOKEN=" + placeholderChatGPTToken(),
	}
	if variant := ompNativeVariant(); variant != "" {
		command.Env = append(command.Env, "PI_NATIVE_VARIANT="+variant)
	}
	var stdout, stderr boundedBuffer
	stdout.limit, stderr.limit = ompCatalogMaxOutput, 4<<10
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if index := strings.LastIndexByte(detail, '\n'); index >= 0 {
			detail = detail[index+1:]
		}
		if detail != "" {
			return nil, fmt.Errorf("Oh My Pi could not list its models: %w: %s", err, detail)
		}
		return nil, fmt.Errorf("Oh My Pi could not list its models: %w", err)
	}
	if stdout.exceeded {
		return nil, errors.New("Oh My Pi's model list is larger than 1 MiB")
	}
	return stdout.Bytes(), nil
}

// placeholderChatGPTToken is an unsigned token with the one claim Oh My Pi
// reads from a ChatGPT login (the account ID).
func placeholderChatGPTToken() string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":"dieter-offline-catalog"},"exp":4102444800}`))
	return header + "." + payload + ".placeholder"
}

// parseOMPCatalog reads `omp models --json`: its Claude ("anthropic/…") and
// ChatGPT ("openai-codex/…") chat models.
func parseOMPCatalog(output []byte) ([]OMPModel, error) {
	var document struct {
		Models []struct {
			Provider      string   `json:"provider"`
			Kind          string   `json:"kind"`
			ID            string   `json:"id"`
			Selector      string   `json:"selector"`
			Name          string   `json:"name"`
			ContextWindow int      `json:"contextWindow"`
			Thinking      []string `json:"thinking"`
		} `json:"models"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(output), &document); err != nil {
		return nil, fmt.Errorf("decode Oh My Pi's model list: %w", err)
	}
	var models []OMPModel
	seen := map[string]bool{}
	for _, item := range document.Models {
		selector := strings.TrimSpace(item.Selector)
		if selector == "" {
			selector = strings.TrimSpace(item.Provider) + "/" + strings.TrimSpace(item.ID)
		}
		if (item.Kind != "" && item.Kind != "chat") || !ValidOMPSelector(selector) || seen[selector] {
			continue
		}
		seen[selector] = true
		model := OMPModel{Selector: selector, Name: boundedText(item.Name, 64)}
		if item.ContextWindow > 0 && item.ContextWindow < 1<<30 {
			model.ContextWindow = item.ContextWindow
		}
		for _, level := range item.Thinking {
			if level = strings.TrimSpace(level); level != "" && len(level) <= 16 && len(model.Thinking) < 16 {
				model.Thinking = append(model.Thinking, level)
			}
		}
		models = append(models, model)
		if len(models) == ompCatalogMaxModels {
			break
		}
	}
	if len(models) == 0 {
		return nil, errors.New("Oh My Pi listed no Claude or ChatGPT models")
	}
	return models, nil
}

func boundedText(text string, limit int) string {
	text = strings.Join(strings.Fields(strings.ToValidUTF8(text, "")), " ")
	if len(text) <= limit {
		return text
	}
	text = text[:limit]
	for len(text) > 0 && !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return text
}

// boundedBuffer keeps at most limit bytes and records an overflow.
type boundedBuffer struct {
	mu       sync.Mutex
	buffer   bytes.Buffer
	limit    int
	exceeded bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := b.limit - b.buffer.Len(); room < len(p) {
		b.exceeded = true
		if room > 0 {
			b.buffer.Write(p[:room])
		}
		return len(p), nil
	}
	b.buffer.Write(p)
	return len(p), nil
}

func (b *boundedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buffer.Bytes()...)
}

func (b *boundedBuffer) String() string { return string(b.Bytes()) }
