package cli

import (
	"bytes"
	"strings"
	"testing"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
)

func TestAccountModelsRendering(t *testing.T) {
	t.Parallel()
	list := &dieterv1.HarnessAccountModels{
		AccountId: "pa_work", DefaultModel: "opus", FetchedAt: "2026-11-29T10:00:00Z", Stale: true,
		Models: []*dieterv1.HarnessModel{
			{Id: "opus", Name: "Opus 5.5", Efforts: []string{"low", "max"}},
			{Id: "claude-haiku-4-5-20251001", Name: "Haiku 4.5", Older: true},
		},
	}
	if heading := accountModelsHeading(list, "Work"); heading != "Work (pa_work) · read 2026-11-29T10:00:00Z · stale" {
		t.Fatalf("heading = %q", heading)
	}
	if heading := accountModelsHeading(&dieterv1.HarnessAccountModels{AccountId: "pa_x"}, ""); heading != "pa_x" {
		t.Fatalf("bare heading = %q", heading)
	}
	var out bytes.Buffer
	if err := accountModelsTable(&out, "  ", list); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 2 || strings.Join(strings.Fields(lines[0]), " ") != "opus Opus 5.5 low,max default" ||
		strings.Join(strings.Fields(lines[1]), " ") != "claude-haiku-4-5-20251001 Haiku 4.5 - older" || !strings.HasPrefix(lines[0], "  opus") {
		t.Fatalf("table:\n%s", out.String())
	}
	catalog := &dieterv1.HarnessCatalog{Harnesses: []*dieterv1.Harness{{Id: "codex"}, {Id: "claude-code", AccountModels: []*dieterv1.HarnessAccountModels{list, {AccountId: "pa_side"}}}}}
	if !catalogHasAccountModels(catalog) || catalogHasAccountModels(&dieterv1.HarnessCatalog{Harnesses: []*dieterv1.Harness{{Id: "codex"}}}) {
		t.Fatal("catalogHasAccountModels")
	}
	if lists := accountModelsOf(catalog.GetHarnesses()[1], "pa_side"); len(lists) != 1 || lists[0].GetAccountId() != "pa_side" {
		t.Fatalf("accountModelsOf = %v", lists)
	}
}

// Bad arguments fail before any daemon is contacted.
func TestModelCommandsCheckArgumentsOffline(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"harness", "list", "--format", "xml"},
		{"harness", "list", "extra"},
		{"provider", "models"},
		{"provider", "models", "Work", "Personal"},
		{"provider", "models", "Work", "--format", "table"},
	} {
		client := New(t.TempDir())
		var output bytes.Buffer
		client.Out, client.Err = &output, &output
		err := client.Run(args)
		if err == nil || strings.Contains(err.Error(), "daemon") || strings.Contains(err.Error(), "connect") {
			t.Errorf("dieter %s: %v", strings.Join(args, " "), err)
		}
	}
	client := New(t.TempDir())
	var output bytes.Buffer
	client.Out = &output
	if err := client.Run([]string{"provider", "models", "--help"}); err != nil || !strings.Contains(output.String(), "Usage: dieter provider models ACCOUNT [--refresh] [--format text|json]") {
		t.Fatalf("provider models --help: %v\n%s", err, output.String())
	}
	output.Reset()
	if err := client.Run([]string{"harness", "list", "--help"}); err != nil || !strings.Contains(output.String(), "--account ID|LABEL") {
		t.Fatalf("harness list --help: %v\n%s", err, output.String())
	}
	output.Reset()
	if err := client.Run([]string{"provider", "--help"}); err != nil || !strings.Contains(output.String(), "  models      Show the models an account offers per harness") {
		t.Fatalf("provider --help: %v\n%s", err, output.String())
	}
}
