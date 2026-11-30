package harness

import (
	"slices"
	"strings"
	"time"
)

// Providers of account model lists, as the accounts engine names them.
const (
	AccountProviderClaude  = "claude"
	AccountProviderChatGPT = "chatgpt"
)

// Harness runtimes that run on provider accounts.
const (
	claudeCodeRuntime = "claude-code"
	codexRuntime      = "codex"
	ompRuntime        = "omp-acp"
)

// Oh My Pi's model selectors name the provider whose account runs them.
const (
	ompAnthropicPrefix = "anthropic/"
	ompCodexPrefix     = "openai-codex/"
)

// AccountModels is the native model list of one provider account signed in
// on this machine, as the provider's own tool lists it: Claude Code's
// supportedModels(), Codex's model/list. The accounts engine fetches and
// keeps it machine-locally; the catalog publishes it per harness, where Oh
// My Pi's are mapped to its selectors.
type AccountModels struct {
	AccountID string `json:"accountId"`
	// Label names the account in messages; it is not part of the wire.
	Label string `json:"-"`
	// Provider is AccountProviderClaude or AccountProviderChatGPT.
	Provider string `json:"provider"`
	// Method is the account's login method (claude-code, codex, host).
	Method string `json:"method"`
	// Models are in the provider's order: current models first.
	Models []Model `json:"models"`
	// DefaultModel is the model the provider recommends; "" when it names
	// none.
	DefaultModel string    `json:"defaultModel,omitempty"`
	FetchedAt    time.Time `json:"fetchedAt"`
	// Stale reports that the last refresh failed; Models are the last list.
	Stale bool `json:"stale,omitempty"`
}

// Find returns the list's model for modelID: a row with that ID, or with
// aliases (Claude Code, whose alias rows stand for versioned models) a row
// that resolves to it.
func (l AccountModels) Find(modelID string, aliases bool) (Model, bool) {
	modelID = strings.TrimSpace(modelID)
	for _, model := range l.Models {
		if model.ID == modelID {
			return model, true
		}
	}
	if aliases {
		for _, model := range l.Models {
			if model.ResolvedID != "" && model.ResolvedID == modelID {
				return model, true
			}
		}
	}
	return Model{}, false
}

// AccountModelsAliased reports whether a harness's account models are Claude
// Code's, whose alias rows also accept the versioned IDs they resolve to.
func AccountModelsAliased(adapter Adapter) bool {
	return adapter.Runtime == claudeCodeRuntime
}

// AccountModelList returns the models a harness offers on an account signed
// in on this machine, when the account has a list here.
func (c *Catalog) AccountModelList(harnessID, accountID string) (AccountModels, bool) {
	adapter, ok := c.ResolveAdapter(strings.TrimSpace(harnessID))
	if !ok {
		return AccountModels{}, false
	}
	for _, list := range adapter.AccountModels {
		if list.AccountID == accountID {
			return list, true
		}
	}
	return AccountModels{}, false
}

// SetAccountModels binds the accounts engine's model lists after the catalog
// was built (the daemon builds its catalog before its accounts engine).
func (c *Catalog) SetAccountModels(lists func() []AccountModels) {
	c.accountsMu.Lock()
	c.accountModels = lists
	c.accountsMu.Unlock()
}

func (c *Catalog) accountModelLists() []AccountModels {
	c.accountsMu.RLock()
	lists := c.accountModels
	c.accountsMu.RUnlock()
	if lists == nil {
		return nil
	}
	return lists()
}

// mergeAccountModels gives each account harness its accounts' models and
// adds every one of them to the harness's machine models, so a selection of
// any account model resolves.
func (c *Catalog) mergeAccountModels(items []Adapter) {
	lists := c.accountModelLists()
	if len(lists) == 0 {
		return
	}
	for index := range items {
		adapter := &items[index]
		switch adapter.Runtime {
		case claudeCodeRuntime:
			adapter.AccountModels = accountListsOf(lists, AccountProviderClaude)
		case codexRuntime:
			adapter.AccountModels = accountListsOf(lists, AccountProviderChatGPT)
		case ompRuntime:
			adapter.AccountModels = c.ompAccountModels(*adapter, lists)
		default:
			continue
		}
		if len(adapter.AccountModels) > 0 {
			*adapter = withAccountMachineModels(*adapter)
		}
	}
}

func accountListsOf(lists []AccountModels, provider string) []AccountModels {
	var result []AccountModels
	for _, list := range lists {
		if list.Provider == provider {
			result = append(result, cloneAccountModel(list))
		}
	}
	return result
}

// withAccountMachineModels keeps the adapter's visible models first, then
// adds the account models it lacks in account order, then the hidden
// compatibility models no account offers. The effort options grow by the
// efforts the added models take.
func withAccountMachineModels(adapter Adapter) Adapter {
	visible := make([]Model, 0, len(adapter.Models))
	var hidden []Model
	seen := map[string]bool{}
	for _, model := range adapter.Models {
		if model.Hidden {
			hidden = append(hidden, model)
			continue
		}
		visible = append(visible, model)
		seen[model.ID] = true
	}
	for _, list := range adapter.AccountModels {
		for _, model := range list.Models {
			if seen[model.ID] {
				continue
			}
			seen[model.ID] = true
			visible = append(visible, cloneModel(model))
		}
	}
	for _, model := range hidden {
		if !seen[model.ID] {
			visible = append(visible, model)
		}
	}
	adapter.Models = visible
	adapter.Effort = withModelEfforts(adapter, adapter.Effort)
	return adapter
}

// withModelEfforts adds the efforts any model takes to the harness's effort
// options, so each one has a name.
func withModelEfforts(adapter Adapter, effort *EffortConfig) *EffortConfig {
	known := map[string]bool{}
	if effort != nil {
		for _, option := range effort.Options {
			known[option.ID] = true
		}
	}
	var added []string
	for _, model := range adapter.Models {
		for _, id := range model.Efforts {
			if id != "" && !known[id] {
				known[id] = true
				added = append(added, id)
			}
		}
	}
	if len(added) == 0 {
		return effort
	}
	next := &EffortConfig{Label: "Thinking"}
	if adapter.Runtime == codexRuntime {
		next.Label = "Reasoning"
	}
	if effort != nil {
		next.Label = effort.Label
		next.Options = append(next.Options, effort.Options...)
	}
	for _, id := range added {
		next.Options = append(next.Options, EffortOption{ID: id, Name: effortName(id)})
	}
	slices.SortStableFunc(next.Options, func(a, b EffortOption) int { return strings.Compare(effortRank(a.ID), effortRank(b.ID)) })
	return next
}

// ompAccountModels maps the accounts' models to Oh My Pi selectors: a Claude
// model is "anthropic/<versioned ID>" (alias rows collapse onto the model
// they resolve to and keep their name), a ChatGPT model is
// "openai-codex/<ID>". Only models Oh My Pi knows stay: its offline catalog,
// or until that is known, the harness's configured models.
func (c *Catalog) ompAccountModels(adapter Adapter, lists []AccountModels) []AccountModels {
	known, ok := c.ompModels()
	configured := map[string]Model{}
	for _, model := range adapter.Models {
		if !model.Hidden {
			configured[model.ID] = model
		}
	}
	allowedEfforts := map[string]bool{}
	if adapter.Effort != nil {
		for _, option := range adapter.Effort.Options {
			allowedEfforts[option.ID] = true
		}
	}
	var result []AccountModels
	for _, list := range lists {
		prefix := ompAnthropicPrefix
		switch list.Provider {
		case AccountProviderClaude:
		case AccountProviderChatGPT:
			prefix = ompCodexPrefix
		default:
			continue
		}
		mapped := cloneAccountModel(list)
		mapped.Models = nil
		mapped.DefaultModel = ""
		seen := map[string]bool{}
		defaultSelector := ""
		for _, model := range list.Models {
			id := model.ID
			if model.ResolvedID != "" {
				id = model.ResolvedID
			}
			selector := prefix + id
			if defaultSelector == "" && list.DefaultModel != "" && (model.ID == list.DefaultModel || id == list.DefaultModel) {
				defaultSelector = selector
			}
			if seen[selector] {
				continue
			}
			seen[selector] = true
			row := Model{ID: selector, Name: model.Name, Description: model.Description, Older: model.Older, ContextWindow: model.ContextWindow}
			fallback, inConfigured := configured[selector]
			if ok {
				entry, inCatalog := known[selector]
				if !inCatalog {
					continue
				}
				if entry.ContextWindow > 0 {
					row.ContextWindow = entry.ContextWindow
				}
				for _, level := range entry.Thinking {
					if allowedEfforts[level] {
						row.Efforts = append(row.Efforts, level)
					}
				}
				row.NoEffort = len(row.Efforts) == 0
			} else {
				if !inConfigured {
					continue
				}
				if fallback.ContextWindow > 0 {
					row.ContextWindow = fallback.ContextWindow
				}
				row.Efforts = append([]string(nil), fallback.Efforts...)
			}
			// The provider's default effort, else the one configured for
			// Oh My Pi.
			for _, effort := range []string{model.DefaultEffort, fallback.DefaultEffort} {
				if row.DefaultEffort == "" && !row.NoEffort && effort != "" && (len(row.Efforts) == 0 || supportsEffort(row, effort)) {
					row.DefaultEffort = effort
				}
			}
			mapped.Models = append(mapped.Models, row)
		}
		if defaultSelector == "" && list.DefaultModel != "" {
			defaultSelector = prefix + list.DefaultModel
		}
		if seen[defaultSelector] {
			for _, row := range mapped.Models {
				if row.ID == defaultSelector {
					mapped.DefaultModel = defaultSelector
				}
			}
		}
		if len(mapped.Models) > 0 {
			result = append(result, mapped)
		}
	}
	return result
}

func cloneModel(model Model) Model {
	model.Efforts = append([]string(nil), model.Efforts...)
	if model.RuntimeModel != nil {
		value := *model.RuntimeModel
		model.RuntimeModel = &value
	}
	return model
}

func cloneModels(models []Model) []Model {
	if models == nil {
		return nil
	}
	result := make([]Model, len(models))
	for index, model := range models {
		result[index] = cloneModel(model)
	}
	return result
}

func cloneAccountModel(list AccountModels) AccountModels {
	list.Models = cloneModels(list.Models)
	return list
}

func cloneAccountModels(lists []AccountModels) []AccountModels {
	if lists == nil {
		return nil
	}
	result := make([]AccountModels, len(lists))
	for index, list := range lists {
		result[index] = cloneAccountModel(list)
	}
	return result
}
