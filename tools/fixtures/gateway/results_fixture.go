package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dbpprt/dieter/internal/harness"
	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/platform/fsx"
	boardstore "github.com/dbpprt/dieter/internal/store"
	"github.com/dbpprt/dieter/internal/store/kanban"
)

// Synthetic results an agent presents: one of every kind the clients show, and
// a report with a second version. dashboard.html deliberately tries to run a
// script and to reach reserved example hosts, which a preview must not do.
//
//go:embed results
var resultFiles embed.FS

const (
	resultsTitle = "Load test the rate limiter"
	// resultsUpdatePrompt makes the isolated harness present the report again.
	resultsUpdatePrompt = "Repeat the load test with twice the traffic."
)

type fixtureResult struct {
	name, title, url string
	line             int
}

// The first reply presents the report, the second everything around it.
var fixtureResults = [][]fixtureResult{
	{{name: "load-test.md", title: "Load test report"}},
	{
		{name: "dashboard.html", title: "Limiter dashboard"},
		{name: "latency.svg", title: "Latency during the run"},
		{name: "throttled.png", title: "Throttled requests by hour"},
		{name: "runbook.pdf", title: "Limiter runbook"},
		{name: "limiter.go", title: "Token bucket", line: 35},
		{url: "http://localhost:3000/d/limiter", title: "Grafana board"},
	},
}

// seedResults creates a card whose replies presented files of the workspace.
func seedResults(data *boardstore.Store, input kanban.CreateCardInput, workspace string) error {
	input.Title, input.Prompt, input.Lane = resultsTitle, "Load-test the new per-key rate limiter and show me the results.", "todo"
	card, err := data.Kanban.CreateCard(input)
	if err != nil {
		return err
	}
	if _, err = data.Kanban.MarkPromptSent(card.ID); err != nil {
		return err
	}
	started := time.Now().Add(-50 * time.Minute)
	for index, exchange := range []showcaseExchange{
		{prompt: input.Prompt, tokens: 48200,
			tools: []showcaseTool{
				sh("go run ./cmd/loadtest -keys 300 -rate 2000 -for 10m", "1,200,000 requests, 55,438 throttled, 0 wrong decisions"),
				edit("reports/load-test.md", "Created reports/load-test.md (+42)")},
			answer: "The limiter holds at 2,000 requests per second and adds 0.3 ms to the median. No key was throttled below its plan.\n\nThe report has the numbers for each percentile and plan."},
		{prompt: "Show me the dashboard, the charts and the runbook too.", tokens: 61900,
			tools:  []showcaseTool{edit("reports/dashboard.html", "Created reports/dashboard.html (+61)"), edit("reports/latency.svg", "Created reports/latency.svg (+21)")},
			answer: "Here is everything from the run. The bucket's core is in `limiter.go`; Grafana only runs on this machine."},
	} {
		if err = recordShowcaseExchange(data, card.ID, index, started.Add(time.Duration(index)*20*time.Minute), exchange); err != nil {
			return err
		}
		for _, result := range fixtureResults[index] {
			presentation := model.ContentPresentation{Title: result.title, URL: result.url, Line: result.line, MessageID: fmt.Sprintf("msg_reply_%d", index)}
			var content []byte
			if result.name != "" {
				if presentation.Path, content, err = writeResult(workspace, result.name, result.name); err != nil {
					return err
				}
				presentation.Revision, presentation.Size = fsx.Revision(content), int64(len(content))
			}
			if _, err = data.Conversations.PresentContent(card.ID, fmt.Sprintf("turn_showcase_%d", index), presentation, content); err != nil {
				return err
			}
		}
	}
	if _, err = data.Kanban.UpdateCardCache(card.ID, kanban.CardCacheInput{Runtime: model.RuntimeIdle, Summary: "The limiter holds at 2,000 requests per second; report, dashboard and runbook are ready."}); err != nil {
		return err
	}
	_, err = data.Kanban.MoveCard(card.ID, "review", nil)
	return err
}

// writeResult puts a result into the workspace's reports. A repository ignores
// them, so its Changes stay those of the other cards.
func writeResult(workspace, source, name string) (string, []byte, error) {
	path := "reports/" + name
	content := []byte(strings.TrimLeft(atlasPending["internal/ratelimit/limiter.go"], "\n"))
	if source != "limiter.go" {
		var err error
		if content, err = resultFiles.ReadFile("results/" + source); err != nil {
			return "", nil, err
		}
		// A test counts what a preview requests by pointing the page's hosts at itself.
		if origin := os.Getenv("DIETER_TEST_RESULTS_ORIGIN"); origin != "" {
			for _, host := range []string{"https://cdn.example", "https://telemetry.example", "https://docs.example"} {
				content = bytes.ReplaceAll(content, []byte(host), []byte(origin))
			}
		}
	}
	if info, err := os.Stat(filepath.Join(workspace, ".git", "info")); err == nil && info.IsDir() {
		if err := os.WriteFile(filepath.Join(workspace, ".git", "info", "exclude"), []byte("reports/\n"), 0o644); err != nil {
			return "", nil, err
		}
	}
	return path, content, writeRepoFiles(workspace, map[string]string{path: string(content)})
}

// runResultsUpdate overwrites the report and presents it again, as an agent's
// present_content tool does: the clients get its second version live.
func runResultsUpdate(ctx context.Context, request harness.Request, emit func(harness.Output) error) error {
	return runShowcaseTurn(ctx, request, emit, func(s *showcaseStream) error {
		if err := s.think("The harness takes a rate. I repeat the run with 4,000 requests per second and compare both."); err != nil {
			return err
		}
		if err := s.shell("go run ./cmd/loadtest -keys 300 -rate 4000 -for 10m", "2,400,000 requests, 110,212 throttled, 0 wrong decisions", 5*time.Second); err != nil {
			return err
		}
		path, _, err := writeResult(request.ProjectPath, "load-test-2.md", "load-test.md")
		if err != nil {
			return err
		}
		presentation, err := json.Marshal(model.ContentPresentation{Path: path, Title: "Load test report"})
		if err != nil {
			return err
		}
		if err := emit(harness.Output{Type: "present-content", Presentation: presentation}); err != nil {
			return err
		}
		if err := s.say("The limiter also holds at 4,000 requests per second. The p99 grows by 3.8 ms, so I recommend sharding the bucket map before the Scale plan uses it. The report compares both runs."); err != nil {
			return err
		}
		return s.chunk(map[string]any{"type": "finish"})
	})
}

func isResultsUpdate(request harness.Request) bool {
	return strings.Contains(request.Prompt, resultsUpdatePrompt)
}
