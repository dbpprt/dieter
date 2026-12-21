package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/harness"
	"github.com/dbpprt/dieter/internal/store/kanban"
	"github.com/dbpprt/dieter/internal/testkit"
)

func TestRemoteMCP(t *testing.T) {
	runtime, err := filepath.Abs("../harness/runtime")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(runtime, "node_modules/@openai/codex")); err != nil {
		t.Fatal("install the pinned harness runtime with mise run setup")
	}
	t.Setenv("DIETER_HARNESS_RUNTIME_DIR", runtime)
	data := testkit.Store(t)
	home := data.CodexHome()
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", home)
	t.Setenv("OPENAI_API_KEY", "fixture")
	var registrations, calls, exchanges, refreshes, mutations atomic.Int32
	var challenge atomic.Value
	var rejectIdentity atomic.Bool
	model := make(chan struct{}, 8)
	var origin string
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/.well-known/oauth-protected-resource"):
			fmt.Fprintf(w, `{"resource":"%s/mcp","authorization_servers":[%q]}`, origin, origin)
		case strings.HasPrefix(r.URL.Path, "/.well-known/"):
			fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":"%s/authorize","token_endpoint":"%s/token","registration_endpoint":"%s/register","response_types_supported":["code"],"code_challenge_methods_supported":["S256"],"grant_types_supported":["authorization_code","refresh_token"]}`, origin, origin, origin, origin)
		case r.URL.Path == "/authorize":
			q := r.URL.Query()
			challenge.Store(q.Get("code_challenge"))
			w.Header().Set("Location", q.Get("redirect_uri")+"?code=private-code&state="+url.QueryEscape(q.Get("state")))
			w.WriteHeader(http.StatusFound)
		case r.URL.Path == "/register":
			registrations.Add(1)
			w.WriteHeader(201)
			fmt.Fprint(w, `{"client_id":"fresh","token_endpoint_auth_method":"none","redirect_uris":[],"grant_types":["authorization_code","refresh_token"],"response_types":["code"]}`)
		case r.URL.Path == "/v1/responses":
			_, _ = io.Copy(io.Discard, r.Body)
			model <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-time.After(12 * time.Second):
			}
			return
		case r.URL.Path == "/token":
			if r.FormValue("grant_type") == "refresh_token" {
				refreshes.Add(1)
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":"invalid_client"}`)
				return
			}
			h := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			if r.FormValue("code") != "private-code" || base64.RawURLEncoding.EncodeToString(h[:]) != challenge.Load() {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":"invalid_client"}`)
				return
			}
			exchanges.Add(1)
			fmt.Fprint(w, `{"access_token":"private-access","refresh_token":"private-refresh","token_type":"Bearer","expires_in":3600}`)
		case r.URL.Path == "/mcp":
			if r.Header.Get("Authorization") != "Bearer private-access" {
				w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+origin+`/.well-known/oauth-protected-resource"`)
				w.WriteHeader(401)
				return
			}
			if r.Method != "POST" {
				w.WriteHeader(405)
				return
			}
			var frame struct {
				ID     any
				Method string
				Params struct{ Name string }
			}
			if err := json.NewDecoder(r.Body).Decode(&frame); err != nil {
				w.WriteHeader(400)
				return
			}
			var result string
			switch frame.Method {
			case "initialize":
				result = `{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"fixture","version":"1"}}`
			case "tools/list":
				result = `{"tools":[{"name":"whoami","description":"Identity","inputSchema":{"type":"object"}},{"name":"fixture_update","description":"Test","inputSchema":{"type":"object"}}]}`
			case "tools/call":
				if frame.Params.Name == "fixture_update" {
					mutations.Add(1)
					result = `{"content":[{"type":"text","text":"ok"}]}`
					break
				}
				if frame.Params.Name != "whoami" {
					t.Error("unexpected mutation")
					return
				}
				if rejectIdentity.Load() {
					result = `{"isError":true,"content":[{"type":"text","text":"denied"}]}`
					break
				}
				calls.Add(1)
				result = `{"content":[{"type":"text","text":"fixture-user"}]}`
			case "resources/list":
				result = `{"resources":[]}`
			case "resources/templates/list":
				result = `{"resourceTemplates":[]}`
			default:
				w.WriteHeader(202)
				return
			}
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":%s}`, frame.ID, result)
		default:
			w.WriteHeader(404)
		}
	}))
	defer fixture.Close()
	origin = fixture.URL
	t.Setenv("OPENAI_BASE_URL", origin+"/v1")
	t.Setenv("CODEX_API_KEY", "fixture")
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(`mcp_oauth_credentials_store = "file"
[mcp_servers.vibes]
url = "`+origin+`/mcp"
`+testkit.CodexConfig), 0600); err != nil {
		t.Fatal(err)
	}

	project, err := data.Kanban.CreateProject(kanban.CreateProjectInput{Path: testkit.CheckoutDir(t), Name: "Fixture"})
	if err != nil {
		t.Fatal(err)
	}
	card, err := data.Kanban.CreateChat(kanban.CreateCardInput{Project: project.ID, Provider: "codex", Title: "Reconnect", WorkspaceMode: "project"})
	if err != nil {
		t.Fatal(err)
	}
	runner := harness.NewSubprocessRunner(data.Root, harness.Environment{RuntimeDir: runtime})
	client, _ := newConnectTestClient(t, data, runner)
	input := &dieterv1.MCPReconnectRequest{CardId: card.ID, Server: "vibes"}
	invoke := func(action string, ok bool) *dieterv1.MCPConnection {
		t.Helper()
		input.Action = action
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		resp, err := client.MCPReconnect(ctx, input)
		if (err == nil) != ok {
			t.Fatalf("%s error %v registrations %d exchanges %d calls %d", action, err, registrations.Load(), exchanges.Load(), calls.Load())
		}
		if !ok {
			return nil
		}
		if len(resp.Connections) != 1 {
			t.Fatal("missing connection")
		}
		return resp.Connections[0]
	}
	// Seed real Codex file-store credentials and make only that registration stale.
	approve := func(row *dieterv1.MCPConnection) string {
		t.Helper()
		browser := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := browser.Get(row.AuthorizationUrl)
		if err != nil || resp.StatusCode != http.StatusFound {
			t.Fatal("approval failed")
		}
		defer resp.Body.Close()
		return resp.Header.Get("Location")
	}
	cancelled := invoke("start", true)
	input.LoginId = cancelled.LoginId
	invoke("cancel", true)
	invoke("finish", false)
	seed := invoke("start", true)

	input.LoginId = seed.LoginId
	input.Callback = approve(seed)
	invoke("finish", true)
	file := filepath.Join(home, ".credentials.json")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	b = regexp.MustCompile(`"expires_at": *[0-9]+`).ReplaceAll(b, []byte(`"expires_at":1`))
	if err = os.WriteFile(file, b, 0600); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	exchanges.Store(0)
	input.LoginId = ""
	input.Callback = ""
	turn, interrupt := context.WithTimeout(t.Context(), 20*time.Second)
	defer interrupt()
	done := make(chan error, 1)
	run := func(turn context.Context) {
		done <- runner.Run(turn, harness.Request{Harness: "codex", Adapter: "codex", Model: "gpt-6-astra", SessionID: card.ID, ProjectPath: project.Path, RuntimeRoot: filepath.Join(data.Root, "runtime", "sessions", project.ID), Prompt: "Check identity", ResponseMessageID: "fixture"}, func(output harness.Output) error {
			data, _ := json.Marshal(output)
			if strings.Contains(string(data), "private-") {
				t.Error("private data reached worker output")
			}
			return nil
		})
	}
	go run(turn)
	for invoke("status", true).Status != "Reconnect required" {
		select {
		case err := <-done:
			t.Fatalf("turn stopped before quarantine (refreshes=%d, failed=%t)", refreshes.Load(), err != nil)
		case <-time.After(100 * time.Millisecond):
		}
	}
	select {
	case <-model:
	case <-turn.Done():
		t.Fatal("turn never started")
	}
	input.Pending = &dieterv1.MCPPendingCall{Tool: "fixture_update", ArgumentsJson: `{"issue":42}`, OperationId: "fixture-42"}
	row := invoke("start", true)
	approvedCallback := approve(row)
	input.Pending = nil
	interrupt()
	<-done
	if invoke("status", true).LoginId != row.LoginId {
		t.Fatal("turn cancellation lost login")
	}
	before := refreshes.Load()
	if before == 0 {
		t.Fatal("no refresh")
	}
	next, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	go run(next)
	select {
	case <-model:
	case <-next.Done():
		t.Fatal("blocked server prevented subsequent turn")
	}
	stop()
	<-done
	if refreshes.Load() != before {
		t.Fatalf("retried stale credentials: %d -> %d", before, refreshes.Load())
	}

	approval, _ := url.Parse(row.AuthorizationUrl)
	q := approval.Query()
	input.LoginId = row.LoginId
	input.ApproveOperation = "fixture-42"
	input.Callback = q.Get("redirect_uri") + "?code=private-code&state=wrong"
	invoke("finish", false)
	input.Callback = approvedCallback
	other, err := data.Kanban.CreateChat(kanban.CreateCardInput{Project: project.ID, Provider: "codex", Title: "Other", WorkspaceMode: "project"})
	if err != nil {
		t.Fatal(err)
	}
	input.CardId = other.ID
	if otherRow := invoke("status", true); otherRow.LoginId != "" || otherRow.AuthorizationUrl != "" || otherRow.Pending != nil {
		t.Fatal("login visible outside originating card")
	}
	invoke("finish", false)
	input.CardId = card.ID
	input.ApproveOperation = ""
	invoke("finish", false)
	if mutations.Load() != 0 || exchanges.Load() != 0 {
		t.Fatal("dispatched before approval")
	}
	input.ApproveOperation = "fixture-42"
	if row := invoke("finish", true); row.Status != "Connected" || row.OperationStatus != "Operation completed" {
		t.Fatal("not verified or operation failed")
	}
	invoke("finish", false)
	if data.ClaimMCPOperation(card.ID, "fixture-42") == nil {
		t.Fatal("duplicate claim")
	}
	if mutations.Load() != 1 || calls.Load() != 1 || exchanges.Load() != 1 || !runner.MCPVerify(t.Context(), runner.MCPProfile(), "vibes", nil) || calls.Load() != 2 {
		t.Fatal("expected a verified subsequent operation")
	}

	if registrations.Load() != 3 {
		t.Fatal("expected new dynamic client registrations")
	}
	input.LoginId = ""
	input.Callback = ""
	input.ApproveOperation = ""
	denied := invoke("start", true)
	input.LoginId = denied.LoginId
	input.Callback = approve(denied)
	rejectIdentity.Store(true)
	invoke("finish", false)
	if invoke("status", true).Status == "Connected" {
		t.Fatal("failed whoami marked connected")
	}
	conversation, err := data.Conversations.Get(card.ID)
	if err != nil || len(conversation.Messages) != 0 {
		t.Fatal("login wrote to transcript")
	}
}

func TestMCPCallbackBindingAndExpiry(t *testing.T) {
	const redirect = "http://127.0.0.1:49152/callback"
	params := url.Values{"redirect_uri": {redirect}, "state": {"fixture-state"}, "response_type": {"code"}, "code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(make([]byte, 32))}}
	login := &mcpLogin{}
	if !login.bind("https://example.test/authorize?" + params.Encode()) {
		t.Fatal("valid login rejected")
	}
	params.Set("code_challenge_method", "plain")
	if login.bind("https://example.test/authorize?" + params.Encode()) {
		t.Fatal("plain PKCE accepted")
	}
	const response = redirect + "?code=fixture&state=fixture-state"
	if login.callback(response) == "" {
		t.Fatal("valid callback rejected")
	}
	for _, invalid := range []string{
		response + "&state=fixture-state", response + "&code=fixture", response + "&error=denied", response + "#fragment", strings.Replace(response, "49152", "49153", 1), strings.Replace(response, "127.0.0.1", "example.test", 1), strings.Replace(response, "callback", "different", 1), redirect + "?state=fixture-state",
	} {
		if login.callback(invalid) != "" {
			t.Fatal("unbound callback accepted")
		}
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	m := mcpLogins{pending: map[string]*mcpLogin{"server": login}}
	m.expire(ctx, "server", login)
	if m.pending["server"] != nil {
		t.Fatal("expired login still active")
	}
	replacement := &mcpLogin{}
	m.pending["server"] = replacement
	m.expire(ctx, "server", login)
	if m.pending["server"] != replacement {
		t.Fatal("late expiry cancelled replacement")
	}
}
