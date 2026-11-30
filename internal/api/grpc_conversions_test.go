package api

import (
	"reflect"
	"testing"
	"time"

	"github.com/dbpprt/dieter/internal/harness"
)

// Discovered catalogs can repeat effort values; duplicates crash the Mac
// client's identity-keyed effort menu, so the conversion must drop them.
func TestProtoHarnessCatalogDeduplicatesModelEfforts(t *testing.T) {
	t.Parallel()
	catalog := protoHarnessCatalog([]harness.Adapter{{
		ID: "pi",
		Models: []harness.Model{{
			ID:      "box/current",
			Efforts: []string{"low", "medium", "low", "", "high", "medium"},
		}},
	}})
	if len(catalog.Harnesses) != 1 || len(catalog.Harnesses[0].Models) != 1 {
		t.Fatalf("unexpected catalog: %#v", catalog)
	}
	efforts := catalog.Harnesses[0].Models[0].Efforts
	if len(efforts) != 3 || efforts[0] != "low" || efforts[1] != "medium" || efforts[2] != "high" {
		t.Fatalf("unexpected efforts: %#v", efforts)
	}
}

func TestProtoHarnessCatalogPreservesMutableProviderOptions(t *testing.T) {
	t.Parallel()
	catalog := protoHarnessCatalog([]harness.Adapter{{
		ID: "codex",
		Options: []harness.ProviderOption{{
			ID: "fast_mode", Name: "Fast mode", Type: "boolean", Default: "false", Mutable: true, Models: []string{"gpt-5.6-sol"},
		}},
	}})
	options := catalog.GetHarnesses()[0].GetOptions()
	if len(options) != 1 || options[0].GetId() != "fast_mode" || !options[0].GetMutable() || !reflect.DeepEqual(options[0].GetModels(), []string{"gpt-5.6-sol"}) {
		t.Fatalf("provider options=%#v", options)
	}
}

func TestProtoHarnessCatalogCarriesAccountModels(t *testing.T) {
	t.Parallel()
	fetched := time.Date(2026, 11, 29, 10, 0, 0, 0, time.FixedZone("CET", 3600))
	catalog := protoHarnessCatalog([]harness.Adapter{{
		ID: "claude-code", DefaultModel: "sonnet",
		Models: []harness.Model{
			{ID: "sonnet", Name: "Sonnet"},
			{ID: "claude-opus-4-8", Name: "Opus 4.8", Older: true, Description: "Previous Opus"},
			{ID: "claude-sonnet-4-5", Name: "Compat", Hidden: true},
		},
		AccountModels: []harness.AccountModels{{
			AccountID: "pa_work", Label: "Work", DefaultModel: "opus", FetchedAt: fetched, Stale: true,
			Models: []harness.Model{
				{ID: "opus", Name: "Opus 5.5", Description: "For complex work and everyday tasks", ResolvedID: "claude-opus-5-5", Efforts: []string{"low", "low", "max"}},
				{ID: "claude-haiku-4-5-20251001", Name: "Haiku 4.5", Older: true, NoEffort: true},
			},
		}, {AccountID: "pa_other"}},
	}})
	item := catalog.GetHarnesses()[0]
	if len(item.GetModels()) != 2 || !item.GetModels()[1].GetOlder() || item.GetModels()[1].GetDescription() != "Previous Opus" {
		t.Fatalf("machine models = %v", item.GetModels())
	}
	if len(item.GetAccountModels()) != 2 {
		t.Fatalf("account models = %v", item.GetAccountModels())
	}
	work := item.GetAccountModels()[0]
	if work.GetAccountId() != "pa_work" || work.GetDefaultModel() != "opus" || work.GetFetchedAt() != "2026-11-29T09:00:00Z" || !work.GetStale() || len(work.GetModels()) != 2 {
		t.Fatalf("Work = %v", work)
	}
	opus, haiku := work.GetModels()[0], work.GetModels()[1]
	if opus.GetName() != "Opus 5.5" || opus.GetDescription() != "For complex work and everyday tasks" || !reflect.DeepEqual(opus.GetEfforts(), []string{"low", "max"}) || opus.GetOlder() {
		t.Fatalf("Opus = %v", opus)
	}
	// A model without an effort setting has no efforts on the wire.
	if !haiku.GetOlder() || len(haiku.GetEfforts()) != 0 || !haiku.GetNoEffort() {
		t.Fatalf("Haiku 4.5 = %v", haiku)
	}
	if other := item.GetAccountModels()[1]; other.GetFetchedAt() != "" || len(other.GetModels()) != 0 {
		t.Fatalf("an empty list = %v", other)
	}
}
