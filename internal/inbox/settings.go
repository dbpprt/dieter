package inbox

import (
	"encoding/json"
	"slices"
	"strings"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
)

// SettingsPrefix selects the account's Inbox pins and rules in the
// `navigation` KV namespace: `inbox-pin.<card>.pinned` and
// `inbox-rule.<rule>.rule`.
const (
	SettingsNamespace = "navigation"
	SettingsPrefix    = "inbox-"
)

// Settings are the pins and rules every client of the account shares.
type Settings struct {
	Pins  map[string]bool
	hides []rule
	shown []rule
}

type rule struct {
	Effect   string   `json:"effect"`
	Match    string   `json:"match"`
	Projects []string `json:"projects"`
	Labels   []string `json:"labels"`
	Enabled  *bool    `json:"enabled"`
}

// ReadSettings decodes the entries under SettingsPrefix. Like the core, it
// ignores deleted entries, unknown keys and values that are not a pin or rule.
func ReadSettings(entries []*dieterv1.KVEntry) Settings {
	settings := Settings{Pins: map[string]bool{}}
	for _, entry := range entries {
		if entry.GetDeleted() {
			continue
		}
		if card, ok := between(entry.GetKey(), "inbox-pin.", ".pinned"); ok {
			var pinned bool
			if json.Unmarshal(entry.GetValueJson(), &pinned) == nil && pinned {
				settings.Pins[card] = true
			}
		} else if _, ok := between(entry.GetKey(), "inbox-rule.", ".rule"); ok {
			var value rule
			if json.Unmarshal(entry.GetValueJson(), &value) != nil || value.Enabled != nil && !*value.Enabled ||
				len(value.Projects) == 0 && len(value.Labels) == 0 {
				continue
			}
			if value.Effect == "show" {
				settings.shown = append(settings.shown, value)
			} else {
				settings.hides = append(settings.hides, value)
			}
		}
	}
	return settings
}

// WithoutRules keeps the pins and shows what the rules hide.
func (s Settings) WithoutRules() Settings { return Settings{Pins: s.Pins} }

func (s Settings) shows(card *dieterv1.Card) bool {
	matches := func(r rule) bool { return r.matches(card) }
	return !slices.ContainsFunc(s.hides, matches) && (len(s.shown) == 0 || slices.ContainsFunc(s.shown, matches))
}

// matches: a condition left empty is not part of the match.
func (r rule) matches(card *dieterv1.Card) bool {
	project := slices.Contains(r.Projects, card.GetProjectId())
	label := slices.ContainsFunc(card.GetLabelIds(), func(id string) bool { return slices.Contains(r.Labels, id) })
	switch {
	case len(r.Projects) == 0:
		return label
	case len(r.Labels) == 0:
		return project
	case r.Match == "all":
		return project && label
	}
	return project || label
}

func between(key, prefix, suffix string) (string, bool) {
	rest, ok := strings.CutPrefix(key, prefix)
	if !ok {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, suffix)
	return id, ok && id != ""
}
