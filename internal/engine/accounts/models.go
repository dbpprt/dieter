package accounts

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	agentharness "github.com/dbpprt/dieter/internal/harness"
	"github.com/dbpprt/dieter/internal/replication/schema"
)

// Model lists: each machine keeps the native model list of every account
// signed in there, as the provider's own tool lists it for that login
// (Claude Code's supportedModels(), Codex's model/list). The usage probes
// fetch it at most hourly, right after a sign-in and on RefreshUsage. Lists
// are machine-local (provider-accounts/<id>/models.json), hold no secrets
// and never replicate: a list belongs to the login on this machine.
const (
	modelsEvery = time.Hour
	// modelsRetryEmpty retries sooner while an account has no list yet.
	modelsRetryEmpty  = 15 * time.Minute
	maxListedModels   = 64
	maxModelsFile     = 1 << 20
	modelsFileName    = "models.json"
	modelsFileVersion = 1
)

// modelsFile is one account's list on this machine (models.json, 0600).
type modelsFile struct {
	Version      int                  `json:"version"`
	Provider     string               `json:"provider"`
	Models       []agentharness.Model `json:"models"`
	DefaultModel string               `json:"defaultModel,omitempty"`
	FetchedAt    time.Time            `json:"fetchedAt"`
	// Stale reports that the last refresh failed; Models are the last list.
	Stale       bool      `json:"stale,omitempty"`
	AttemptedAt time.Time `json:"attemptedAt"`
}

// modelState is this machine's model lists, guarded by Service.modelsMu.
type modelState struct {
	loaded bool
	// lists maps account ID → its list; a list without models records only
	// a failed first attempt and is never written.
	lists map[string]*modelsFile
	// forced lists accounts whose list is due now (a completed sign-in).
	forced map[string]bool
}

func (s *Service) modelsPath(id string) string {
	return filepath.Join(s.accountDir(id), modelsFileName)
}

// loadModelsLocked reads the lists this machine kept, once per process.
func (s *Service) loadModelsLocked() {
	if s.models.loaded {
		return
	}
	s.models.loaded = true
	paths, _ := filepath.Glob(filepath.Join(s.store.ProviderAccountsDir(), "*", modelsFileName))
	for _, path := range paths {
		id := filepath.Base(filepath.Dir(path))
		if !schema.ValidProviderAccountID(id) {
			continue
		}
		file, err := readModelsFile(path)
		if err != nil {
			s.log.Debug("ignoring an unreadable provider model list", "account", id, "error", err)
			continue
		}
		s.models.lists[id] = &file
	}
}

func readModelsFile(path string) (modelsFile, error) {
	handle, err := os.Open(path)
	if err != nil {
		return modelsFile{}, err
	}
	defer handle.Close()
	raw, err := io.ReadAll(io.LimitReader(handle, maxModelsFile+1))
	if err != nil {
		return modelsFile{}, err
	}
	if len(raw) > maxModelsFile {
		return modelsFile{}, errors.New("the model list is too large")
	}
	var file modelsFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return modelsFile{}, err
	}
	if file.Version != modelsFileVersion || len(file.Models) == 0 || len(file.Models) > maxListedModels {
		return modelsFile{}, errors.New("unsupported model list")
	}
	return file, nil
}

// modelsDue reports whether an account's list should be fetched now: never
// fetched, forced, or last attempted an hour ago (15 minutes while it has
// none).
func (s *Service) modelsDue(id string, now time.Time) bool {
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	s.loadModelsLocked()
	if s.models.forced[id] {
		return true
	}
	list := s.models.lists[id]
	if list == nil || list.AttemptedAt.IsZero() {
		return true
	}
	wait := modelsEvery
	if len(list.Models) == 0 {
		wait = modelsRetryEmpty
	}
	return now.Sub(list.AttemptedAt) >= wait
}

// markModelsDue fetches an account's list with its next probe pass.
func (s *Service) markModelsDue(id string) {
	s.modelsMu.Lock()
	s.models.forced[id] = true
	s.modelsMu.Unlock()
}

// recordModels keeps a fetched list, or after a failed fetch the last list
// marked stale.
func (s *Service) recordModels(account Account, models []agentharness.Model, defaultModel string, fetchErr error) {
	now := s.now().UTC()
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	s.loadModelsLocked()
	delete(s.models.forced, account.ID)
	next := modelsFile{Version: modelsFileVersion, Provider: account.Provider, AttemptedAt: now}
	current := s.models.lists[account.ID]
	switch {
	case fetchErr == nil && len(models) > 0:
		next.Models, next.DefaultModel, next.FetchedAt = models, defaultModel, now
	case current != nil && len(current.Models) > 0:
		s.log.Debug("provider model list refresh failed; keeping the last list", "account", account.ID, "error", fetchErr)
		next.Models, next.DefaultModel, next.FetchedAt, next.Stale = current.Models, current.DefaultModel, current.FetchedAt, true
	default:
		s.log.Debug("provider model list unavailable", "account", account.ID, "error", fetchErr)
		s.models.lists[account.ID] = &next
		return
	}
	s.models.lists[account.ID] = &next
	raw, err := json.Marshal(next)
	if err == nil {
		err = s.writePrivate(s.modelsPath(account.ID), append(raw, '\n'))
	}
	if err != nil {
		s.log.Warn("could not save a provider model list", "account", account.ID, "error", err)
	}
}

// forgetModels drops a removed account's list.
func (s *Service) forgetModels(id string) {
	s.modelsMu.Lock()
	delete(s.models.lists, id)
	delete(s.models.forced, id)
	s.modelsMu.Unlock()
}

// ModelLists returns the model lists of the accounts signed in on this
// machine, in account creation order.
func (s *Service) ModelLists() []agentharness.AccountModels {
	r, err := s.load()
	if err != nil {
		return nil
	}
	daemon := s.daemonID()
	var accounts []Account
	for id := range r.accounts {
		if account, ok := r.account(id); ok && r.signedIn(id, daemon) {
			accounts = append(accounts, account)
		}
	}
	sort.Slice(accounts, func(i, j int) bool {
		if accounts[i].CreatedAt != accounts[j].CreatedAt {
			return accounts[i].CreatedAt < accounts[j].CreatedAt
		}
		return accounts[i].ID < accounts[j].ID
	})
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	s.loadModelsLocked()
	var result []agentharness.AccountModels
	for _, account := range accounts {
		list := s.models.lists[account.ID]
		if list == nil || len(list.Models) == 0 || list.Provider != account.Provider {
			continue
		}
		models := make([]agentharness.Model, len(list.Models))
		for index, model := range list.Models {
			model.Efforts = append([]string(nil), model.Efforts...)
			models[index] = model
		}
		result = append(result, agentharness.AccountModels{
			AccountID: account.ID, Label: account.Label, Provider: account.Provider, Method: account.Method,
			Models: models, DefaultModel: list.DefaultModel, FetchedAt: list.FetchedAt, Stale: list.Stale,
		})
	}
	return result
}

// modelIDPattern bounds provider model IDs: "opus", "claude-opus-4-8",
// "opus[1m]", "gpt-6.2-sol".
var modelIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+\[\]-]{0,127}$`)

var effortPattern = regexp.MustCompile(`^[a-z0-9_-]{1,16}$`)

func modelID(value string) string {
	value = strings.TrimSpace(value)
	if !modelIDPattern.MatchString(value) {
		return ""
	}
	return value
}

func modelEfforts(values []string) []string {
	var efforts []string
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if effortPattern.MatchString(value) && !seen[value] && len(efforts) < 16 {
			seen[value] = true
			efforts = append(efforts, value)
		}
	}
	return efforts
}

// normalizeClaudeModels turns Claude Code's model list into catalog rows in
// the provider's order. The "default" row is dropped; it names the
// account's default model: the first row resolving to the same model, else
// that model. When the list has alias rows ("opus" follows the newest Opus),
// explicit versions ("claude-opus-4-8") are older ones. Efforts are the
// model's own; a model that takes none has none and NoEffort.
func normalizeClaudeModels(rows []ClaudeModel) ([]agentharness.Model, string) {
	var defaultRow *ClaudeModel
	kept := make([]ClaudeModel, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		row.Value = modelID(row.Value)
		if row.Value == "" {
			continue
		}
		if row.Value == "default" {
			if defaultRow == nil {
				value := row
				defaultRow = &value
			}
			continue
		}
		if seen[row.Value] || len(kept) == maxListedModels {
			continue
		}
		seen[row.Value] = true
		kept = append(kept, row)
	}
	aliases := false
	for _, row := range kept {
		aliases = aliases || !strings.HasPrefix(row.Value, "claude-")
	}
	models := make([]agentharness.Model, 0, len(kept))
	for _, row := range kept {
		model := agentharness.Model{
			ID: row.Value, Name: singleLine(row.Name, 64), Description: singleLine(row.Description, 200),
			Older: aliases && strings.HasPrefix(row.Value, "claude-"),
		}
		if model.Name == "" {
			model.Name = row.Value
		}
		if resolved := modelID(row.Resolved); resolved != row.Value {
			model.ResolvedID = resolved
		}
		if efforts := modelEfforts(row.Efforts); len(efforts) > 0 {
			model.Efforts = efforts
		} else if row.NoEffort {
			model.NoEffort = true
		}
		models = append(models, model)
	}
	defaultModel := ""
	if defaultRow != nil {
		target := modelID(defaultRow.Resolved)
		for _, model := range models {
			resolved := model.ResolvedID
			if resolved == "" {
				resolved = model.ID
			}
			if target != "" && resolved == target {
				defaultModel = model.ID
				break
			}
		}
		if defaultModel == "" {
			defaultModel = target
		}
	}
	return withCurrentDefault(models, defaultModel), defaultModel
}

// normalizeCodexModels turns Codex's model list into catalog rows: visible
// models in Codex's order, its default, efforts and default effort. Within
// a model family (the ID without its version: gpt-6.2-sol and gpt-6-sol are
// gpt-*-sol) every model but the newest version is an older one.
func normalizeCodexModels(rows []CodexModel) ([]agentharness.Model, string) {
	models := make([]agentharness.Model, 0, len(rows))
	seen := map[string]bool{}
	defaultModel := ""
	for _, row := range rows {
		id := modelID(row.ID)
		if row.Hidden || id == "" || seen[id] || len(models) == maxListedModels {
			continue
		}
		seen[id] = true
		model := agentharness.Model{ID: id, Name: singleLine(row.Name, 64), Description: singleLine(row.Description, 200), Efforts: modelEfforts(row.Efforts)}
		if model.Name == "" {
			model.Name = id
		}
		if row.ContextWindow > 0 && row.ContextWindow < 1<<30 {
			model.ContextWindow = row.ContextWindow
		}
		if effort := strings.TrimSpace(row.DefaultEffort); effortPattern.MatchString(effort) && (len(model.Efforts) == 0 || containsString(model.Efforts, effort)) {
			model.DefaultEffort = effort
		}
		if row.IsDefault && defaultModel == "" {
			defaultModel = id
		}
		models = append(models, model)
	}
	type versioned struct {
		family  string
		version []int
		ok      bool
	}
	parsed := make([]versioned, len(models))
	newest := map[string][]int{}
	for index, model := range models {
		family, version, ok := modelFamily(model.ID)
		parsed[index] = versioned{family, version, ok}
		if current, has := newest[family]; ok && (!has || compareVersions(version, current) > 0) {
			newest[family] = version
		}
	}
	for index := range models {
		if parsed[index].ok && compareVersions(parsed[index].version, newest[parsed[index].family]) < 0 {
			models[index].Older = true
		}
	}
	return withCurrentDefault(models, defaultModel), defaultModel
}

// withCurrentDefault keeps the default model out of the older ones.
func withCurrentDefault(models []agentharness.Model, defaultModel string) []agentharness.Model {
	for index := range models {
		if models[index].ID == defaultModel {
			models[index].Older = false
		}
	}
	return models
}

// modelFamily splits a model ID at its first numeric dash-separated segment:
// "gpt-6.2-sol" is family "gpt-*-sol", version [6 2].
func modelFamily(id string) (string, []int, bool) {
	parts := strings.Split(id, "-")
	for index, part := range parts {
		if version, ok := parseVersion(part); ok {
			parts[index] = "*"
			return strings.Join(parts, "-"), version, true
		}
	}
	return "", nil, false
}

func parseVersion(value string) ([]int, bool) {
	fields := strings.Split(value, ".")
	if len(fields) > 4 {
		return nil, false
	}
	version := make([]int, 0, len(fields))
	for _, field := range fields {
		if field == "" || strings.Trim(field, "0123456789") != "" || len(field) > 6 {
			return nil, false
		}
		number, err := strconv.Atoi(field)
		if err != nil {
			return nil, false
		}
		version = append(version, number)
	}
	return version, true
}

// compareVersions orders versions component-wise; missing components are 0.
func compareVersions(a, b []int) int {
	for index := 0; index < max(len(a), len(b)); index++ {
		var left, right int
		if index < len(a) {
			left = a[index]
		}
		if index < len(b) {
			right = b[index]
		}
		switch {
		case left < right:
			return -1
		case left > right:
			return 1
		}
	}
	return 0
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
