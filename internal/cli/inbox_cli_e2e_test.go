//go:build e2e

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dbpprt/dieter/internal/api"
	"github.com/dbpprt/dieter/internal/gateway"
	"github.com/dbpprt/dieter/internal/host/connectors"
	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/replication/crdt"
	"github.com/dbpprt/dieter/internal/replication/peersync"
	"github.com/dbpprt/dieter/internal/store/kanban"
	"github.com/dbpprt/dieter/internal/testkit"
	"github.com/dbpprt/dieter/internal/testkit/topology"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// connectApp signs a test AI app in, approves it on the daemon of local, and
// opens its MCP session: what adding the connector in Claude or ChatGPT does.
func connectApp(t *testing.T, g *topology.Gateway, apps *connectorApps, approve func(code string)) *mcp.ClientSession {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: insecureJar{jar}, CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		if strings.HasPrefix(r.URL.String(), apps.app.URL) {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	const verifier = "inbox-test-verifier-0123456789-abcdefghijklmnopqrst"
	digest := sha256.Sum256([]byte(verifier))
	page := getPage(t, browser, g.URL+"/oauth/authorize?"+url.Values{
		"response_type": {"code"}, "client_id": {apps.clientID()}, "redirect_uri": {apps.redirect()}, "state": {"s"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(digest[:])}, "code_challenge_method": {"S256"},
		"resource": {g.URL + "/mcp"}, "scope": {"dieter"},
	}.Encode())
	match := regexp.MustCompile(`<div class="code">([0-9A-Z-]+)</div>`).FindStringSubmatch(page.body)
	if match == nil {
		t.Fatalf("approval page: %d %s", page.status, page.body)
	}
	approve(match[1])
	status, tokens := postToken(t, g, url.Values{
		"grant_type": {"authorization_code"}, "code": {appCallback(t, getPage(t, browser, page.url).location).Get("code")},
		"redirect_uri": {apps.redirect()}, "client_id": {apps.clientID()}, "code_verifier": {verifier},
	})
	if status != http.StatusOK {
		t.Fatalf("exchange: %d %+v", status, tokens)
	}
	session, err := connectMCP(t, g, tokens.Access)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// inboxCard creates a card on daemon whose agent is in runtime; reply leaves
// a finished answer nobody has read.
func inboxCard(t *testing.T, daemon *topology.Daemon, project model.Project, board model.Board, title, lane, runtime string, reply bool) model.Card {
	t.Helper()
	data := daemon.Store
	card, err := data.Kanban.CreateCard(kanban.CreateCardInput{Project: project.ID, Board: board.ID, Lane: "todo", Title: title, Prompt: "SECRET-PROMPT", Provider: "mock", Model: "mock", WorkspaceMode: model.WorkspaceModeProject})
	if err == nil {
		_, err = data.Kanban.MarkPromptSent(card.ID)
	}
	if err == nil && reply {
		_, err = data.Conversations.InitializeFork(card.ID, []model.UIMessage{
			{ID: "u-" + card.ID, Role: "user", Parts: []model.UIMessagePart{{Type: "text", Text: "SECRET-PROMPT"}}},
			{ID: "a-" + card.ID, Role: "assistant", Parts: []model.UIMessagePart{{Type: "text", Text: "SECRET-REPLY"}}},
		})
		if err == nil {
			_, _, err = data.Conversations.Append(card.ID, "ui-chunk", "turn", "a-"+card.ID, map[string]string{"type": "finish", "messageId": "a-" + card.ID})
		}
	}
	if err == nil {
		_, err = data.Kanban.MoveCard(card.ID, lane, nil)
	}
	if err == nil {
		card, err = data.Kanban.UpdateCardCache(card.ID, kanban.CardCacheInput{Runtime: runtime})
	}
	if err != nil {
		t.Fatal(err)
	}
	return card
}

// An AI app asks for the Inbox through the gateway's MCP endpoint and gets
// both machines' conversations from one daemon, then reads a reply on the
// machine that has it, without changing anything.
func TestInboxThroughMCPShowsTheWholeAccountAndChangesNothing(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), testkit.Budget(2*time.Minute))
	defer cancel()
	apps := startConnectorApps(t)
	g := topology.StartGateway(t, topology.GatewayOptions{Configure: func(config *gateway.Config) {
		config.MCPEnabled, config.MCPRefreshTTL = true, time.Hour
		config.MCPClientHosts = map[string]struct{}{strings.TrimPrefix(apps.app.URL, "http://"): {}}
		config.GitHubBaseURL, config.GitHubAPIURL = apps.github.URL, apps.github.URL
	}})
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	options := func(name string, direct bool) topology.DaemonOptions {
		return topology.DaemonOptions{
			Name: name, Direct: direct, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			API:       api.Options{Runner: &testkit.FakeRunner{}, Catalog: testkit.MockCatalog()},
			Connector: &connectors.Executor{Binary: executable, Dir: t.TempDir(), Environment: append(os.Environ(), connectorChildEnv+"=1")},
		}
	}
	laptop := topology.StartDaemon(t, g, options("Laptop", false))
	desktop := topology.StartDaemon(t, g, options("Desktop", true))
	local, output := localDeviceCLI(t, laptop)
	localDeviceCLI(t, desktop)
	for _, daemon := range []*topology.Daemon{laptop, desktop} {
		scope := crdt.Revision([]string{daemon.Identity.Issuer(), "github:42"})
		if _, err := daemon.Store.Replica.BindPeerAccount(scope, "github:42", daemon.Identity.ID, daemon.Identity.Issuer()); err != nil {
			t.Fatal(err)
		}
	}
	// Every daemon of an account keeps syncing with the others.
	round := func() {
		t.Helper()
		for _, daemon := range []*topology.Daemon{laptop, desktop} {
			if err := (&peersync.PeerSync{Identity: daemon.Identity, Trust: daemon.Trust, Store: daemon.Store}).Round(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}

	type place struct {
		project model.Project
		board   model.Board
	}
	places := map[*topology.Daemon]place{}
	for daemon, name := range map[*topology.Daemon]string{laptop: "Notes", desktop: "Website"} {
		project, err := daemon.Store.Kanban.CreateProject(kanban.CreateProjectInput{Path: testkit.CheckoutDir(t), Name: name})
		if err != nil {
			t.Fatal(err)
		}
		board, err := daemon.Store.Kanban.CreateBoard(kanban.CreateBoardInput{Project: project.ID, Name: "Main", Workflow: "review"})
		if err != nil {
			t.Fatal(err)
		}
		places[daemon] = place{project, board}
	}
	add := func(daemon *topology.Daemon, title, lane, runtime string, reply bool) model.Card {
		t.Helper()
		return inboxCard(t, daemon, places[daemon].project, places[daemon].board, title, lane, runtime, reply)
	}
	running := add(laptop, "Running here", "running", "running", false)
	add(laptop, "Idle in the Running lane", "running", "idle", false)
	failed := add(desktop, "Failed there", "running", "failed", false)
	active := add(desktop, "Running there", "todo", "running", false)
	unread := add(desktop, "Replied there", "review", "idle", true)
	add(desktop, "Hidden by a rule", "review", "idle", true)
	// Before the first sync Laptop cannot know what waits on Desktop.
	if alone := runDaemonCLI(t, local, output, "inbox"); !strings.HasPrefix(alone, "1 running (as seen by Laptop, may be incomplete)") || !strings.Contains(alone, "warning: Desktop (not synced): its newest changes may be missing") {
		t.Fatalf("Inbox before the first sync: %s", alone)
	}
	round()
	// The apps save pins and rules through the same KV service.
	hidden, err := desktop.Store.Kanban.ListCards(kanban.CardFilter{Query: "Hidden by a rule"})
	if err != nil || len(hidden) != 1 {
		t.Fatalf("hidden card: %v %v", hidden, err)
	}
	board, err := desktop.Store.Kanban.CreateBoardLabel(places[desktop].board.ID, "quiet", "")
	if err != nil {
		t.Fatal(err)
	}
	label := board.Labels[len(board.Labels)-1].ID
	if _, err := desktop.Store.Kanban.SetCardLabels(hidden[0].ID, []string{label}); err != nil {
		t.Fatal(err)
	}
	put := func(key, value string) {
		t.Helper()
		file := filepath.Join(t.TempDir(), "value.json")
		if err := os.WriteFile(file, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		runDaemonCLI(t, local, output, "kv", "put", "--namespace", "navigation", "--key", key, "--file", file)
	}
	put("inbox-pin."+running.ID+".pinned", "true")
	put("inbox-rule.quiet.rule", `{"name":"","effect":"hide","match":"any","projects":[],"labels":["`+label+`"],"enabled":true,"created":1}`)
	round()

	want := []string{unread.ID, failed.ID, active.ID, running.ID}
	order := func(page inboxPage) []string {
		var ids []string
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		return ids
	}
	decode := func(raw string) inboxPage {
		t.Helper()
		var page inboxPage
		if err := json.Unmarshal([]byte(raw), &page); err != nil {
			t.Fatalf("%v: %s", err, raw)
		}
		return page
	}
	before := map[string]any{}
	for name, daemon := range map[string]*topology.Daemon{"laptop": laptop, "desktop": desktop} {
		if before[name], err = daemon.Store.MetadataRevision(); err != nil {
			t.Fatal(err)
		}
	}

	session := connectApp(t, g, apps, func(code string) { runDaemonCLI(t, local, output, "connector", "approve", code) })
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil || !strings.Contains(tools.Tools[0].Description, "inbox        What needs you") {
		t.Fatalf("the tool description does not offer the Inbox: %v", err)
	}
	table, isError := callDieter(t, session, "inbox")
	t.Logf("MCP inbox:\n%s", table)
	if isError || !strings.HasPrefix(table, "[ran on Laptop]\n2 need you · 2 running (as seen by Laptop)") ||
		!strings.Contains(table, "1 hidden by Inbox rules") || strings.Contains(table, "Idle in the Running lane") {
		t.Fatalf("inbox: %v %s", isError, table)
	}
	raw, isError := callDieter(t, session, "inbox", "--format", "json")
	page := decode(strings.TrimPrefix(raw, "[ran on Laptop]\n"))
	if got := order(page); isError || !slices.Equal(got, want) || page.Incomplete || len(page.StaleMachines) != 0 {
		t.Fatalf("rows %q, want %q: %+v", got, want, page)
	}
	for _, item := range page.Items {
		if item.ID == unread.ID && (item.State != "unread" || item.Machine != "Desktop" || item.Project != "Website" || item.Board != "Main" || item.ResponseSeq != unread.ResponseSeq || item.Stale != "") {
			t.Fatalf("unread row: %+v", item)
		}
		if item.ID == running.ID && (item.State != "running" || !item.Pinned || item.StartedAt == "") {
			t.Fatalf("running row: %+v", item)
		}
	}
	all, _ := callDieter(t, session, "inbox", "--status", "all", "--include-hidden", "--format", "json")
	for _, private := range []string{"SECRET", "/", "mock"} {
		if strings.Contains(strings.TrimPrefix(all, "[ran on Laptop]\n"), private) {
			t.Fatalf("the Inbox shows %q: %s", private, all)
		}
	}

	// The same view from the other machine, over direct TLS and the relay.
	direct, directOutput := remoteDeviceCLI(t, g, laptop, desktop)
	relayed, relayedOutput := remoteDeviceCLI(t, g, desktop, laptop)
	remote := decode(runDaemonCLI(t, direct, directOutput, "inbox", "--format", "json"))
	viaRelay := decode(runDaemonCLI(t, relayed, relayedOutput, "inbox", "--format", "json"))
	if !slices.Equal(order(remote), order(page)) || !slices.Equal(order(viaRelay), order(page)) || remote.AnsweredBy != "Desktop" {
		t.Fatalf("remote views differ: %+v %+v", remote, viaRelay)
	}
	if direct.transport.route != "direct" || relayed.transport.route != "relay" {
		t.Fatalf("routes %q and %q", direct.transport.route, relayed.transport.route)
	}

	// Reading a reply goes to the machine that has it, whoever is asked: here
	// Laptop reads from Desktop, and Desktop from itself.
	shown, isError := callDieter(t, session, "inbox", "show", unread.ID)
	t.Logf("MCP inbox show:\n%s", shown)
	if isError || !strings.HasPrefix(shown, "[ran on Laptop]\nReplied there\nunread · now · Desktop · Website/Main · lane review\n") || !strings.Contains(shown, "\nSECRET-REPLY\n") ||
		strings.Contains(shown, "SECRET-PROMPT") || !strings.Contains(shown, fmt.Sprintf("dieter --machine %s card read --response-seq %d %s", desktop.Identity.ID, unread.ResponseSeq, unread.ID)) {
		t.Fatalf("inbox show: %v %s", isError, shown)
	}
	answered := add(laptop, "Replied here", "review", "idle", true)
	round()
	// Desktop reaches Laptop only through the relay; its CLI first asks Desktop.
	onDesktop, desktopOutput := localDeviceCLI(t, desktop)
	for name, reply := range map[string]string{
		"direct":  runDaemonCLI(t, direct, directOutput, "inbox", "show", "--format", "json", unread.ID),
		"relay":   runDaemonCLI(t, onDesktop, desktopOutput, "inbox", "show", "--format", "json", answered.ID),
		"switch":  runDaemonCLI(t, direct, directOutput, "inbox", "show", "--format", "json", answered.ID),
		"another": runDaemonCLI(t, local, output, "inbox", "show", "--format", "json", unread.ID),
	} {
		var detail inboxDetail
		if err := json.Unmarshal([]byte(reply), &detail); err != nil || detail.State != "unread" || detail.Reply == nil || detail.Reply.Text != "SECRET-REPLY" || detail.ResponseSeq == 0 {
			t.Fatalf("%s: %v %s", name, err, reply)
		}
	}
	// The command's own connection survives the visit to the owner.
	if direct.Machine != desktop.Identity.ID || direct.transport.route != "direct" || local.Machine != "" || local.transport.route != "local" {
		t.Fatalf("connections after inbox show: %q %q", direct.transport.route, local.transport.route)
	}
	if _, err := laptop.Store.Kanban.ArchiveCard(answered.ID, true); err != nil {
		t.Fatal(err)
	}
	round()
	for name, daemon := range map[string]*topology.Daemon{"laptop": laptop, "desktop": desktop} {
		if before[name], err = daemon.Store.MetadataRevision(); err != nil {
			t.Fatal(err)
		}
	}
	runDaemonCLI(t, local, output, "inbox", "show", unread.ID)

	// Filters and pages.
	filtered := decode(runDaemonCLI(t, local, output, "inbox", "--runs-on", "desktop", "--status", "running", "--format", "json"))
	if !slices.Equal(order(filtered), []string{active.ID}) || filtered.Counts.NeedsYou != 2 {
		t.Fatalf("filtered: %+v", filtered)
	}
	if ids := runDaemonCLI(t, local, output, "inbox", "--project", "notes", "--format", "ids"); ids != running.ID+"\n" {
		t.Fatalf("ids=%q", ids)
	}
	first := decode(runDaemonCLI(t, local, output, "inbox", "--limit", "3", "--format", "json"))
	second := decode(runDaemonCLI(t, local, output, "inbox", "--limit", "3", "--cursor", first.Next, "--format", "json"))
	if !slices.Equal(append(order(first), order(second)...), order(page)) || second.Next != "" {
		t.Fatalf("pages: %q %q", order(first), order(second))
	}

	// Every read above left both machines exactly as they were.
	for name, daemon := range map[string]*topology.Daemon{"laptop": laptop, "desktop": desktop} {
		if after, err := daemon.Store.MetadataRevision(); err != nil || after != before[name] {
			t.Fatalf("%s changed: %v -> %v (%v)", name, before[name], after, err)
		}
	}
	if card, err := desktop.Store.Kanban.ResolveCard(unread.ID); err != nil || card.ResponseSeq == 0 || card.SeenResponseSeq != 0 {
		t.Fatalf("the reply was marked read: %+v %v", card, err)
	}

	// An offline machine's rows stay, marked with why they may be old.
	desktop.StopTunnel()
	testkit.Eventually(t, testkit.Budget(20*time.Second), func() bool {
		page := decode(runDaemonCLI(t, local, output, "inbox", "--format", "json"))
		return len(page.Items) == 4 && len(page.StaleMachines) == 1 && page.StaleMachines[0].Name == "Desktop" && page.StaleMachines[0].Stale == "offline" && page.StaleMachines[0].LastSyncAt != ""
	}, "Desktop's rows marked offline")
	if table := runDaemonCLI(t, local, output, "inbox"); !strings.Contains(table, "Desktop (offline)") || strings.Contains(table, "incomplete") {
		t.Fatalf("offline table: %s", table)
	}
	output.Reset()
	if err := local.Run([]string{"inbox", "show", unread.ID}); err == nil || !strings.Contains(err.Error(), `"Replied there" is unread on Desktop, but its reply cannot be read now`) || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("reading a reply on an offline machine: %v %s", err, output)
	}
}
