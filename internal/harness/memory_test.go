package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryHostCallRepliesAndValidation(t *testing.T) {
	t.Parallel()
	call := ProcessCall{ID: "call-1", Operation: "recall", Arguments: json.RawMessage(`{"query":"x"}`)}
	reply := func(handler MemoryHandler) map[string]any {
		t.Helper()
		var out bytes.Buffer
		replyMemory(context.Background(), &out, handler, call)
		var decoded map[string]any
		if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
			t.Fatalf("reply %q: %v", out.String(), err)
		}
		if decoded["type"] != "memory-result" || decoded["id"] != "call-1" {
			t.Fatalf("reply frame=%q", out.String())
		}
		return decoded
	}
	if got := reply(func(context.Context, ProcessCall) (json.RawMessage, error) {
		return json.RawMessage(`{"conversations":[]}`), nil
	}); got["error"] != nil || got["result"] == nil {
		t.Fatalf("result reply=%#v", got)
	}
	if got := reply(nil); !strings.Contains(got["error"].(string), "not available") {
		t.Fatalf("nil handler reply=%#v", got)
	}
	if got := reply(func(context.Context, ProcessCall) (json.RawMessage, error) { return nil, errors.New("memory is off") }); got["error"] != "memory is off" {
		t.Fatalf("error reply=%#v", got)
	}
	huge := json.RawMessage(`"` + strings.Repeat("x", maxMemoryResultBytes) + `"`)
	if got := reply(func(context.Context, ProcessCall) (json.RawMessage, error) { return huge, nil }); got["error"] != "invalid memory result" {
		t.Fatalf("oversized result reply=%#v", got)
	}

	// Calls the agent can fix are answered as the tool's error; the handler
	// never runs.
	refused := func(handler MemoryHandler) MemoryHandler {
		return func(context.Context, ProcessCall) (json.RawMessage, error) {
			t.Fatal("the handler ran for a refused call")
			return nil, nil
		}
	}
	for name, problem := range map[string]struct {
		call ProcessCall
		want string
	}{
		"unknown operation": {ProcessCall{ID: "call-1", Operation: "delete"}, "unknown memory operation"},
		"long recall":       {ProcessCall{ID: "call-1", Operation: "recall", Arguments: json.RawMessage(`"` + strings.Repeat("a", maxMemoryInputBytes) + `"`)}, "shorten it"},
		"long save":         {ProcessCall{ID: "call-1", Operation: "save", Arguments: json.RawMessage(`"` + strings.Repeat("a", maxMemoryInputBytes) + `"`)}, "shorten it"},
		"long apply":        {ProcessCall{ID: "call-1", Operation: "apply", Arguments: json.RawMessage(`"` + strings.Repeat("a", maxMemoryApplyInputBytes) + `"`)}, "shorten it"},
	} {
		call = problem.call
		if got := reply(refused(nil)); got["error"] == nil || !strings.Contains(got["error"].(string), problem.want) {
			t.Errorf("%s: reply=%#v", name, got)
		}
	}
	// A dream's batch may exceed the recall and save bound.
	call = ProcessCall{ID: "call-1", Operation: "apply", Arguments: json.RawMessage(`"` + strings.Repeat("a", 4*maxMemoryInputBytes) + `"`)}
	if got := reply(func(context.Context, ProcessCall) (json.RawMessage, error) {
		return json.RawMessage(`{"status":"applied"}`), nil
	}); got["error"] != nil || got["result"] == nil {
		t.Fatalf("large apply reply=%#v", got)
	}

	for name, invalid := range map[string]*ProcessCall{
		"nil":     nil,
		"no id":   {Operation: "recall"},
		"long id": {ID: strings.Repeat("x", 129), Operation: "recall"},
	} {
		if validMemoryCall(invalid) == nil {
			t.Errorf("%s: invalid call accepted", name)
		}
	}
	for _, operation := range []string{"recall", "save", "apply", "delete"} {
		if err := validMemoryCall(&ProcessCall{ID: "ok", Operation: operation}); err != nil {
			t.Fatal(err)
		}
	}
}

// A dream's batch larger than the recall and save bound reaches the daemon,
// and an oversized recall is answered as the tool's error: neither ends the
// turn (2026-11-30: a 35 KB batch failed a dream with "invalid memory host
// call").
func TestSubprocessRunnerLargeMemoryCallsKeepTheTurn(t *testing.T) {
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
	runner := NewSubprocessRunner(t.TempDir(), Environment{RuntimeDir: stagedRuntime})
	operations := make([]map[string]any, 30)
	for i := range operations {
		operations[i] = map[string]any{"op": "add", "kind": "lesson", "content": strings.Repeat("A durable lesson. ", 200), "sources": []string{"c_1"}}
	}
	batch, _ := json.Marshal(operations)
	if len(batch) <= maxMemoryInputBytes {
		t.Fatalf("the batch is only %d bytes", len(batch))
	}
	for _, turn := range []struct {
		name, prompt, operation, wantStream string
		handlerRuns                         bool
	}{
		{"dream", "mock-memory-dream " + string(batch), "apply", `"tool-output-available"`, true},
		{"recall", "mock-memory-recall " + strings.Repeat("flaky ", maxMemoryInputBytes/6+10), "recall", `"tool-output-error"`, false},
	} {
		var calls []ProcessCall
		var chunks []string
		err := runner.Run(context.Background(), Request{
			Harness: "mock", Prompt: turn.prompt, SessionID: "card-" + turn.name, ResponseMessageID: "assistant_1",
			ProjectPath: repo, RuntimeRoot: filepath.Join(t.TempDir(), "runtime"), MemoryEnabled: true,
			MemoryCommand: "dieter memory search --project p_1",
			Memory: func(_ context.Context, call ProcessCall) (json.RawMessage, error) {
				calls = append(calls, call)
				return json.RawMessage(`{"status":"applied","added":30}`), nil
			},
		}, func(output Output) error {
			if output.Type == "chunk" {
				chunks = append(chunks, string(output.Chunk))
			}
			return nil
		})
		stream := strings.Join(chunks, "")
		if err != nil {
			t.Fatalf("%s: the turn failed: %v", turn.name, err)
		}
		if turn.handlerRuns != (len(calls) == 1) || (len(calls) == 1 && calls[0].Operation != turn.operation) {
			t.Fatalf("%s: calls=%d", turn.name, len(calls))
		}
		if !strings.Contains(stream, turn.wantStream) || !strings.Contains(stream, `"finish"`) {
			t.Fatalf("%s: stream=%.2000s", turn.name, stream)
		}
	}
}

// The mock runtime calls memory_recall through the private stdio bridge and
// streams the daemon's answer as the tool output.
func TestSubprocessRunnerMockMemoryRecall(t *testing.T) {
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
	runner := NewSubprocessRunner(t.TempDir(), Environment{RuntimeDir: stagedRuntime})
	var calls []ProcessCall
	var chunks []string
	err := runner.Run(context.Background(), Request{
		Harness: "mock", Prompt: "mock-memory-recall flaky scheduler", SessionID: "card", ResponseMessageID: "assistant_1",
		ProjectPath: repo, RuntimeRoot: filepath.Join(t.TempDir(), "runtime"), MemoryEnabled: true,
		MemoryCommand: "dieter memory search --project p_1",
		Memory: func(_ context.Context, call ProcessCall) (json.RawMessage, error) {
			calls = append(calls, call)
			return json.RawMessage(`{"note":"earlier work","memories":[],"conversations":[{"card":"c_1","machine":"alpha","title":"Flaky scheduler"}]}`), nil
		},
	}, func(output Output) error {
		if output.Type == "chunk" {
			chunks = append(chunks, string(output.Chunk))
		}
		return nil
	})
	stream := strings.Join(chunks, "")
	if err != nil || len(calls) != 1 || calls[0].Operation != "recall" || !strings.Contains(string(calls[0].Arguments), `"query":"flaky scheduler"`) {
		t.Fatalf("calls=%+v err=%v", calls, err)
	}
	if !strings.Contains(stream, `"toolName":"memory_recall"`) || !strings.Contains(stream, `"tool-output-available"`) || !strings.Contains(stream, "Flaky scheduler") {
		t.Fatalf("stream=%s", stream)
	}
}
