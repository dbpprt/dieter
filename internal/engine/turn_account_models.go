package engine

import (
	"slices"
	"strings"

	"github.com/dbpprt/dieter/internal/harness"
	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/platform/fault"
)

// checkTurnModels holds a turn to the models its account offers on this
// machine. When the catalog has the resolved account's list, the model must
// be on it (a Claude Code alias row also stands for the version it resolves
// to) and the effort is the model's own: none for a model without an effort
// setting. Oh My Pi's advisor model must be on the advisor account's list,
// else among the harness's models. Without a list nothing more is checked;
// hidden compatibility models keep old conversations resumable.
func (s *Service) checkTurnModels(selection *model.HarnessSelection, accountID, advisorAccountID string) error {
	if s.Catalog == nil {
		return nil
	}
	adapter, ok := s.Catalog.ResolveAdapter(selection.Provider)
	if !ok || len(adapter.AccountModels) == 0 {
		return nil
	}
	machine, known := catalogModel(adapter, selection.Model)
	if list, ok := accountModelList(adapter, accountID); ok && !(known && machine.Hidden) {
		row, found := list.Find(selection.Model, harness.AccountModelsAliased(adapter))
		if !found {
			return fault.Invalidf("%s isn't available to %s; choose another model", modelTitle(adapter, selection.Model), accountTitle(list))
		}
		switch {
		case row.NoEffort:
			selection.Effort = ""
		case selection.Effort != "" && len(row.Efforts) > 0 && !slices.Contains(row.Efforts, selection.Effort):
			return fault.Invalidf("%s on %s doesn't take the %q effort; choose another", row.Name, accountTitle(list), selection.Effort)
		}
	}
	if adapter.Runtime != ompAdapter {
		return nil
	}
	advisor := strings.TrimSpace(selection.ProviderOptions[ompAdvisorModelOption])
	if advisor == "" || advisor == "off" {
		return nil
	}
	if list, ok := accountModelList(adapter, advisorAccountID); ok {
		if _, found := list.Find(advisor, false); !found {
			return fault.Invalidf("The advisor %s isn't available to %s; choose another advisor", modelTitle(adapter, advisor), accountTitle(list))
		}
		return nil
	}
	if _, found := catalogModel(adapter, advisor); !found {
		return fault.Invalidf("The advisor %s isn't available on this machine; choose another advisor", modelTitle(adapter, advisor))
	}
	return nil
}

// checkOMPAdvisor refuses an advisor that is neither off nor an Oh My Pi
// Claude or ChatGPT model selector.
func checkOMPAdvisor(adapter harness.Adapter, options map[string]string) error {
	if adapter.Runtime != ompAdapter {
		return nil
	}
	advisor := strings.TrimSpace(options[ompAdvisorModelOption])
	if advisor == "" || advisor == "off" || harness.ValidOMPSelector(advisor) {
		return nil
	}
	return fault.Invalidf("Oh My Pi's advisor is off or a Claude or ChatGPT model (anthropic/… or openai-codex/…), not %q", advisor)
}

func accountModelList(adapter harness.Adapter, accountID string) (harness.AccountModels, bool) {
	if accountID == "" {
		return harness.AccountModels{}, false
	}
	for _, list := range adapter.AccountModels {
		if list.AccountID == accountID {
			return list, true
		}
	}
	return harness.AccountModels{}, false
}

// catalogModel is a harness's machine model, hidden ones included.
func catalogModel(adapter harness.Adapter, id string) (harness.Model, bool) {
	for _, candidate := range adapter.Models {
		if candidate.ID == id {
			return candidate, true
		}
	}
	return harness.Model{}, false
}

// modelTitle names a model in messages: its catalog name, else the name an
// account list gives it, else its ID.
func modelTitle(adapter harness.Adapter, id string) string {
	if found, ok := catalogModel(adapter, id); ok && found.Name != "" {
		return found.Name
	}
	for _, list := range adapter.AccountModels {
		if found, ok := list.Find(id, harness.AccountModelsAliased(adapter)); ok && found.Name != "" {
			return found.Name
		}
	}
	return id
}

func accountTitle(list harness.AccountModels) string {
	if list.Label != "" {
		return list.Label
	}
	return list.AccountID
}
