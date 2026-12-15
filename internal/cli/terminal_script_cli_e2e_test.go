//go:build e2e

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/store/kanban"
	"github.com/dbpprt/dieter/internal/testkit"
	"github.com/dbpprt/dieter/internal/testkit/topology"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestTerminalScriptCLI(t *testing.T) {
	for _, route := range []string{"local", "direct", "relay"} {
		t.Run(route, func(t *testing.T) {
			repository := testkit.GitRepo(t)
			var client *CLI
			var output *bytes.Buffer
			data := testkit.Store(t)
			if route == "local" {
				client, output, data = daemonCLIForTest(t)
			} else {
				gateway := topology.StartGateway(t, topology.GatewayOptions{Issuer: "https://terminals.example.test"})
				identity := topology.Machine(t, gateway, "terminals", topology.Account)
				topology.StartDaemon(t, gateway, topology.DaemonOptions{Identity: identity, Store: data, Direct: route == "direct"})
				client, output = New(identity.Root), new(bytes.Buffer)
				t.Cleanup(client.Close)
				client.Machine, client.GatewayURL = identity.ID, gateway.URL
				client.Out, client.Err = output, output
				client.Timeout = testkit.Budget(30 * time.Second)
			}
			project, err := data.Kanban.CreateProject(kanban.CreateProjectInput{Path: repository, Name: "Terminal project", BaseBranch: "main"})
			if err != nil {
				t.Fatal(err)
			}
			card, err := data.Kanban.CreateChat(kanban.CreateCardInput{
				Project: project.ID, Title: "Script terminal", WorkspaceMode: "worktree",
			})
			if err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(t.TempDir(), "terminal.sh")
			if err := os.WriteFile(script, []byte("test -t 0 || exit 99\nprintf '%s\\n' 'literal $HOME; \"quotes\"'\npwd\nexit 7;"), 0o600); err != nil {
				t.Fatal(err)
			}
			raw := runDaemonCLI(t, client, output, "terminal", "create", "--card", card.ID, "--script-file", script)
			var session dieterv1.Terminal
			if err := protojson.Unmarshal([]byte(raw), &session); err != nil || session.Id == "" || session.CardId != card.ID {
				t.Fatalf("script terminal = %s, %v", raw, err)
			}
			t.Cleanup(func() {
				output.Reset()
				if err := client.Run([]string{"terminal", "close", session.Id}); err != nil {
					t.Errorf("close terminal: %v", err)
				}
			})
			if session.WorkingDirectory == repository {
				t.Fatalf("terminal was created in repository instead of worktree: %s", raw)
			}
			contents := runDaemonCLI(t, client, output, "terminal", "watch", session.Id)
			if !strings.Contains(contents, "literal $HOME; \"quotes\"") || !strings.Contains(contents, session.WorkingDirectory) {
				t.Fatalf("terminal output = %q", contents)
			}
			raw = runDaemonCLI(t, client, output, "terminal", "list", "--card", card.ID, "--format", "jsonl")
			if err := protojson.Unmarshal([]byte(raw), &session); err != nil || session.ExitCode == nil || *session.ExitCode != 7 {
				t.Fatalf("script exit = %s, %v", raw, err)
			}
			if route != "local" && client.transport.route != route {
				t.Fatalf("route = %s, want %s", client.transport.route, route)
			}
		})
	}
}
