//go:build e2e

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dbpprt/dieter/internal/gateway"
	"github.com/dbpprt/dieter/internal/host/connectors"
	"github.com/dbpprt/dieter/internal/testkit/topology"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A connector call runs the dieter CLI as a child process. In this test the
// child is the test binary itself, which runs the CLI when this is set.
const connectorChildEnv = "DIETER_TEST_CONNECTOR_CLI"

func init() {
	if os.Getenv(connectorChildEnv) == "1" {
		os.Exit(Main(os.Args[1:]))
	}
}

// insecureJar keeps the gateway's __Host- cookies on the plaintext test
// gateway; a real browser sees them over HTTPS.
type insecureJar struct{ *cookiejar.Jar }

func (j insecureJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	for _, cookie := range cookies {
		cookie.Secure = false
	}
	j.Jar.SetCookies(u, cookies)
}

// connectorApps serves a fake GitHub and a fake AI app with a client
// metadata document and a redirect URI.
type connectorApps struct {
	github, app *httptest.Server
}

// appCallback is the query the gateway sent the app's redirect URI.
func appCallback(t *testing.T, location string) url.Values {
	t.Helper()
	parsed, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Query()
}

func startConnectorApps(t *testing.T) *connectorApps {
	t.Helper()
	apps := &connectorApps{}
	apps.github = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/authorize":
			target, _ := url.Parse(r.URL.Query().Get("redirect_uri"))
			query := target.Query()
			query.Set("code", "github-code")
			query.Set("state", r.URL.Query().Get("state"))
			target.RawQuery = query.Encode()
			http.Redirect(w, r, target.String(), http.StatusFound)
		case "/login/oauth/access_token":
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "github-token"})
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": topology.Account, "login": "owner"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(apps.github.Close)
	apps.app = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"client_id": apps.clientID(), "client_name": "Test AI", "redirect_uris": []string{apps.redirect()},
				"token_endpoint_auth_method": "none",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(apps.app.Close)
	return apps
}

func (a *connectorApps) clientID() string { return a.app.URL + "/client.json" }
func (a *connectorApps) redirect() string { return a.app.URL + "/callback" }

type connectorTokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Type    string `json:"token_type"`
	Expires int    `json:"expires_in"`
	Error   string `json:"error"`
}

func postToken(t *testing.T, g *topology.Gateway, form url.Values) (int, connectorTokens) {
	t.Helper()
	response, err := http.PostForm(g.URL+"/oauth/token", form)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var tokens connectorTokens
	if err := json.NewDecoder(response.Body).Decode(&tokens); err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, tokens
}

type bearer struct {
	token string
	base  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

func connectMCP(t *testing.T, g *topology.Gateway, token string) (*mcp.ClientSession, error) {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "connector-test", Version: "1"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: g.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{token: token, base: http.DefaultTransport}}, MaxRetries: -1}
	return client.Connect(t.Context(), transport, nil)
}

func callDieter(t *testing.T, session *mcp.ClientSession, args ...string) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "dieter", Arguments: map[string]any{"args": args}})
	if err != nil {
		t.Fatalf("dieter %v: %v", args, err)
	}
	var text strings.Builder
	for _, content := range result.Content {
		if value, ok := content.(*mcp.TextContent); ok {
			text.WriteString(value.Text)
		}
	}
	return text.String(), result.IsError
}

func TestConnectorOAuthApprovalAndMCPCalls(t *testing.T) {
	t.Parallel()
	apps := startConnectorApps(t)
	appHost := strings.TrimPrefix(apps.app.URL, "http://")
	g := topology.StartGateway(t, topology.GatewayOptions{Configure: func(config *gateway.Config) {
		config.MCPEnabled, config.MCPRefreshTTL = true, time.Hour
		config.MCPClientHosts = map[string]struct{}{appHost: {}}
		config.GitHubBaseURL, config.GitHubAPIURL = apps.github.URL, apps.github.URL
	}})
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	daemon := topology.StartDaemon(t, g, topology.DaemonOptions{Name: "Laptop", Connector: &connectors.Executor{
		Binary: executable, Dir: t.TempDir(), Environment: append(os.Environ(), connectorChildEnv+"=1"),
	}})
	local, output := localDeviceCLI(t, daemon)

	// Discovery: the endpoint challenges with its protected resource metadata.
	response, err := http.Post(g.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized || !strings.Contains(response.Header.Get("WWW-Authenticate"), `resource_metadata="`+g.URL+`/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("unauthenticated /mcp: %d %q", response.StatusCode, response.Header.Get("WWW-Authenticate"))
	}
	var resource struct {
		Resource string   `json:"resource"`
		Servers  []string `json:"authorization_servers"`
	}
	getJSON(t, g.URL+"/.well-known/oauth-protected-resource/mcp", &resource)
	if resource.Resource != g.URL+"/mcp" || len(resource.Servers) != 1 || resource.Servers[0] != g.URL {
		t.Fatalf("protected resource metadata: %+v", resource)
	}
	var server map[string]any
	getJSON(t, g.URL+"/.well-known/oauth-authorization-server", &server)
	if server["issuer"] != g.URL || server["client_id_metadata_document_supported"] != true || server["token_endpoint"] != g.URL+"/oauth/token" {
		t.Fatalf("authorization server metadata: %v", server)
	}

	// Authorization: GitHub sign-in, then the page shows an approval code.
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: insecureJar{jar}, CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		if strings.HasPrefix(r.URL.String(), apps.app.URL) {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	verifier := "connector-test-verifier-0123456789-abcdefghijklmnop"
	digest := sha256.Sum256([]byte(verifier))
	authorize := g.URL + "/oauth/authorize?" + url.Values{
		"response_type": {"code"}, "client_id": {apps.clientID()}, "redirect_uri": {apps.redirect()}, "state": {"app-state"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(digest[:])}, "code_challenge_method": {"S256"},
		"resource": {g.URL + "/mcp"}, "scope": {"dieter"},
	}.Encode()
	page := getPage(t, browser, authorize)
	match := regexp.MustCompile(`<div class="code">([0-9A-Z-]+)</div>`).FindStringSubmatch(page.body)
	if match == nil || !strings.Contains(page.body, "Test AI") {
		t.Fatalf("approval page: %d %s", page.status, page.body)
	}
	code := match[1]
	statusURL := page.url

	// The page waits until a trusted machine approves the code.
	if again := getPage(t, browser, statusURL); !strings.Contains(again.body, code) {
		t.Fatalf("pending page: %s", again.body)
	}
	if review := runDaemonCLI(t, local, output, "connector", "review", code); !strings.Contains(review, "Test AI") || !strings.Contains(review, "@owner") {
		t.Fatalf("review=%q", review)
	}
	if err := local.Run([]string{"connector", "approve", "0000-0000-0000-0000"}); err == nil {
		t.Fatal("a wrong code was approved")
	}
	if approved := runDaemonCLI(t, local, output, "connector", "approve", strings.ToLower(code)); !strings.Contains(approved, "Approved Test AI") {
		t.Fatalf("approve=%q", approved)
	}
	done := getPage(t, browser, statusURL)
	if done.status != http.StatusSeeOther || !strings.HasPrefix(done.location, apps.redirect()+"?") {
		t.Fatalf("approved page: %d %s %s", done.status, done.location, done.body)
	}
	callback := appCallback(t, done.location)
	if callback.Get("state") != "app-state" || callback.Get("iss") != g.URL || callback.Get("code") == "" {
		t.Fatalf("callback: %v", callback)
	}
	if reused := getPage(t, browser, statusURL); strings.Contains(reused.body, code) || reused.status == http.StatusSeeOther {
		t.Fatalf("a completed request was reused: %d", reused.status)
	}

	// Token exchange checks PKCE and is single-use.
	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {callback.Get("code")}, "redirect_uri": {apps.redirect()}, "client_id": {apps.clientID()}, "code_verifier": {"wrong-verifier-0123456789-0123456789-0123456789"}}
	if status, tokens := postToken(t, g, exchange); status != http.StatusBadRequest || tokens.Error != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %+v", status, tokens)
	}
	// The failed attempt consumed the code; authorize again for a fresh one.
	page = getPage(t, browser, authorize)
	code = regexp.MustCompile(`<div class="code">([0-9A-Z-]+)</div>`).FindStringSubmatch(page.body)[1]
	runDaemonCLI(t, local, output, "connector", "approve", code)
	callback = appCallback(t, getPage(t, browser, page.url).location)
	exchange.Set("code", callback.Get("code"))
	exchange.Set("code_verifier", verifier)
	status, tokens := postToken(t, g, exchange)
	if status != http.StatusOK || tokens.Type != "Bearer" || !strings.HasPrefix(tokens.Access, "dmcp_at_") || !strings.HasPrefix(tokens.Refresh, "dmcp_rt_") {
		t.Fatalf("exchange: %d %+v", status, tokens)
	}
	// A replayed code is refused and revokes what it issued (OAuth 2.1).
	if status, _ := postToken(t, g, exchange); status != http.StatusBadRequest {
		t.Fatalf("a code was exchanged twice: %d", status)
	}
	if _, err := connectMCP(t, g, tokens.Access); err == nil {
		t.Fatal("tokens of a replayed code still work")
	}
	connect := func() connectorTokens {
		t.Helper()
		page := getPage(t, browser, authorize)
		match := regexp.MustCompile(`<div class="code">([0-9A-Z-]+)</div>`).FindStringSubmatch(page.body)
		if match == nil {
			t.Fatalf("approval page: %d %s", page.status, page.body)
		}
		runDaemonCLI(t, local, output, "connector", "approve", match[1])
		exchange.Set("code", appCallback(t, getPage(t, browser, page.url).location).Get("code"))
		status, tokens := postToken(t, g, exchange)
		if status != http.StatusOK {
			t.Fatalf("exchange: %d %+v", status, tokens)
		}
		return tokens
	}
	tokens = connect()

	// MCP: one tool that runs this machine's CLI.
	session, err := connectMCP(t, g, tokens.Access)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "dieter" || !strings.Contains(tools.Tools[0].Description, "dieter [global options] <command>") {
		t.Fatalf("tools: %v %+v", err, tools)
	}
	if text, failed := callDieter(t, session, "--help"); failed || !strings.HasPrefix(text, "[ran on Laptop]\n") || !strings.Contains(text, "connector") {
		t.Fatalf("--help: %v %q", failed, text)
	}
	if text, failed := callDieter(t, session, "connector", "list"); failed || !strings.Contains(text, "Test AI") {
		t.Fatalf("connector list: %v %q", failed, text)
	}
	if text, failed := callDieter(t, session, "no-such-command"); !failed || !strings.Contains(text, "[exit status") {
		t.Fatalf("unknown command: %v %q", failed, text)
	}
	if log := runDaemonCLI(t, local, output, "connector", "log"); !strings.Contains(log, "dieter connector list") || !strings.Contains(log, appHost) {
		t.Fatalf("log=%q", log)
	}

	// Another trusted machine verifies the grant Laptop signed. Calls go to
	// the configured order first, else to the machine online longest.
	desktop := topology.StartDaemon(t, g, topology.DaemonOptions{Name: "Desktop", Direct: true, Connector: &connectors.Executor{
		Binary: executable, Dir: t.TempDir(), Environment: append(os.Environ(), connectorChildEnv+"=1"),
	}})
	localDeviceCLI(t, desktop)
	if text, failed := callDieter(t, session, "--help"); failed || !strings.HasPrefix(text, "[ran on Laptop]") {
		t.Fatalf("default order: %v %q", failed, text)
	}
	if set := runDaemonCLI(t, local, output, "connector", "machines", "set", "Desktop"); !strings.Contains(set, desktop.Identity.ID) {
		t.Fatalf("machines set=%q", set)
	}
	if shown := runDaemonCLI(t, local, output, "connector", "machines"); !strings.Contains(shown, "Desktop") || !strings.Contains(shown, "online") {
		t.Fatalf("machines=%q", shown)
	}
	if text, failed := callDieter(t, session, "--help"); failed || !strings.HasPrefix(text, "[ran on Desktop]") {
		t.Fatalf("ordered: %v %q", failed, text)
	}
	// --machine reaches another machine's connector commands: Desktop's own
	// call log over direct TLS, and Laptop's order from Desktop by relay.
	direct, directOutput := remoteDeviceCLI(t, g, daemon, desktop)
	if log := runDaemonCLI(t, direct, directOutput, "connector", "log", "--limit", "5"); !strings.Contains(log, "dieter --help") || !strings.Contains(log, appHost) {
		t.Fatalf("Desktop log=%q", log)
	}
	if direct.transport == nil || direct.transport.route != "direct" {
		t.Fatalf("route to Desktop = %+v, want direct", direct.transport)
	}
	relayed, relayedOutput := remoteDeviceCLI(t, g, desktop, daemon)
	if shown := runDaemonCLI(t, relayed, relayedOutput, "connector", "machines"); !strings.Contains(shown, desktop.Identity.ID) {
		t.Fatalf("machines via relay=%q", shown)
	}
	if relayed.transport == nil || relayed.transport.route != "relay" {
		t.Fatalf("route to Laptop = %+v, want relay", relayed.transport)
	}
	desktop.StopTunnel()
	if text, failed := callDieter(t, session, "--help"); failed || !strings.HasPrefix(text, "[ran on Laptop]") {
		t.Fatalf("fallback: %v %q", failed, text)
	}
	if cleared := runDaemonCLI(t, local, output, "connector", "machines", "clear"); !strings.Contains(cleared, "Cleared") {
		t.Fatalf("machines clear=%q", cleared)
	}
	if err := local.Run([]string{"connector", "machines", "set", "No such machine"}); err == nil {
		t.Fatal("an unknown machine was ordered")
	}

	// Refresh tokens rotate. An app that refreshes twice at once (or retries
	// a lost response) gets a sibling pair within the grace window; a later
	// replay revokes the family (internal/gateway storage tests).
	refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tokens.Refresh}, "client_id": {apps.clientID()}}
	status, rotated := postToken(t, g, refresh)
	if status != http.StatusOK || rotated.Refresh == tokens.Refresh {
		t.Fatalf("refresh: %d %+v", status, rotated)
	}
	status, sibling := postToken(t, g, refresh)
	if status != http.StatusOK || sibling.Refresh == rotated.Refresh {
		t.Fatalf("concurrent refresh: %d %+v", status, sibling)
	}
	for _, access := range []string{rotated.Access, sibling.Access} {
		session, err := connectMCP(t, g, access)
		if err != nil {
			t.Fatalf("refreshed access token: %v", err)
		}
		session.Close()
	}

	// Offline machines answer as a tool error; revoking ends the connection.
	listed := runDaemonCLI(t, local, output, "connector", "list", "--format", "json")
	var grants struct {
		Connectors []struct {
			ID string `json:"id"`
		} `json:"connectors"`
	}
	if err := json.Unmarshal([]byte(listed), &grants); err != nil || len(grants.Connectors) != 3 {
		t.Fatalf("list=%q", listed)
	}
	tokens = connect()
	session, err = connectMCP(t, g, tokens.Access)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	daemon.StopTunnel()
	if text, failed := callDieter(t, session, "--help"); !failed || !strings.Contains(text, "No Dieter machine") {
		t.Fatalf("offline: %v %q", failed, text)
	}
	daemon.StartTunnel(t.Context())
	if err := g.WaitRelay(t.Context(), daemon.Identity.ID); err != nil {
		t.Fatal(err)
	}
	if text, failed := callDieter(t, session, "--help"); failed || !strings.HasPrefix(text, "[ran on Laptop]") {
		t.Fatalf("online again: %v %q", failed, text)
	}
	listed = runDaemonCLI(t, local, output, "connector", "list", "--format", "json")
	if err := json.Unmarshal([]byte(listed), &grants); err != nil || len(grants.Connectors) != 4 {
		t.Fatalf("list=%q", listed)
	}
	for _, grant := range grants.Connectors {
		runDaemonCLI(t, local, output, "connector", "revoke", grant.ID)
	}
	if _, err := connectMCP(t, g, tokens.Access); err == nil {
		t.Fatal("a revoked connection still works")
	}
	if listed := runDaemonCLI(t, local, output, "connector", "list"); !strings.Contains(listed, "No app is connected") {
		t.Fatalf("after revoke: %q", listed)
	}
}

type fetchedPage struct {
	status   int
	body     string
	url      string
	location string
}

func getPage(t *testing.T, client *http.Client, target string) fetchedPage {
	t.Helper()
	response, err := client.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return fetchedPage{status: response.StatusCode, body: string(body), url: response.Request.URL.String(), location: response.Header.Get("Location")}
}

func getJSON(t *testing.T, target string, value any) {
	t.Helper()
	response, err := http.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if err := json.NewDecoder(response.Body).Decode(value); err != nil {
		t.Fatal(err)
	}
}
