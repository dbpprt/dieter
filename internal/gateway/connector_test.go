package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	envconfig "github.com/dbpprt/dieter/internal/platform/config"
)

func TestMCPConfiguration(t *testing.T) {
	setMinimumGatewayEnvironment(t)
	t.Setenv("DIETER_GATEWAY_PROXY_MODE", "1")
	t.Setenv("DIETER_GATEWAY_ADDR", "127.0.0.1:4243")
	t.Setenv("DIETER_PUBLIC_URL", "https://dieter.example.com")
	for _, variable := range []string{"DIETER_MCP_ENABLED", "DIETER_MCP_CLIENT_HOSTS", "DIETER_MCP_REFRESH_TTL", "DIETER_MCP_ALLOWED_ORIGINS"} {
		t.Setenv(variable, "")
	}
	config, err := ConfigFromEnv(envconfig.Environ(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if config.MCPEnabled || config.MCPRefreshTTL != 30*24*time.Hour {
		t.Fatalf("defaults: enabled=%v ttl=%s", config.MCPEnabled, config.MCPRefreshTTL)
	}
	for _, host := range []string{"claude.ai", "chatgpt.com"} {
		if _, ok := config.MCPClientHosts[host]; !ok {
			t.Fatalf("default client hosts lack %s: %v", host, config.MCPClientHosts)
		}
	}
	t.Setenv("DIETER_MCP_ENABLED", "1")
	t.Setenv("DIETER_MCP_CLIENT_HOSTS", " Claude.AI ")
	t.Setenv("DIETER_MCP_REFRESH_TTL", "72h")
	t.Setenv("DIETER_MCP_ALLOWED_ORIGINS", "https://inspector.example")
	config, err = ConfigFromEnv(envconfig.Environ(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := config.MCPClientHosts["claude.ai"]; !config.MCPEnabled || !ok || len(config.MCPClientHosts) != 1 || config.MCPRefreshTTL != 72*time.Hour {
		t.Fatalf("configured: %+v", config)
	}
	if len(config.MCPAllowedOrigins) != 2 {
		t.Fatalf("origins: %v", config.MCPAllowedOrigins)
	}
	for _, origin := range []string{"https://inspector.example", "https://claude.ai"} {
		if _, ok := config.MCPAllowedOrigins[origin]; !ok {
			t.Fatalf("origins lack %s: %v", origin, config.MCPAllowedOrigins)
		}
	}
	for variable, value := range map[string]string{
		"DIETER_MCP_CLIENT_HOSTS":    "https://claude.ai/x",
		"DIETER_MCP_REFRESH_TTL":     "10m",
		"DIETER_MCP_ALLOWED_ORIGINS": "https://inspector.example/path",
	} {
		t.Run(variable, func(t *testing.T) {
			t.Setenv(variable, value)
			if _, err := ConfigFromEnv(envconfig.Environ(), t.TempDir()); err == nil {
				t.Fatalf("%s=%s was accepted", variable, value)
			}
		})
	}
}

func connectorTestAuth(t *testing.T, documents http.Handler) (*Auth, *httptest.Server) {
	t.Helper()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := httptest.NewServer(documents)
	t.Cleanup(server.Close)
	public, _ := url.Parse("http://127.0.0.1:1")
	auth := NewAuth(Config{
		AllowedUserIDs: map[int64]struct{}{42: {}}, AuthSecret: []byte("test-auth-secret"), PublicURL: public, DevInsecure: true,
		MCPEnabled: true, MCPRefreshTTL: time.Hour, MCPClientHosts: map[string]struct{}{strings.TrimPrefix(server.URL, "http://"): {}},
	}, store, nil)
	return auth, server
}

func TestClientMetadataMustDescribeItself(t *testing.T) {
	t.Parallel()
	var serverURL string
	auth, server := connectorTestAuth(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		document := map[string]any{"client_id": serverURL + r.URL.Path, "client_name": "  Test\n AI  ", "redirect_uris": []string{"https://app.example/callback"}}
		switch r.URL.Path {
		case "/other.json":
			document["client_id"] = serverURL + "/client.json"
		case "/redirect.json":
			http.Redirect(w, r, "/client.json", http.StatusFound)
			return
		case "/empty.json":
			document["redirect_uris"] = []string{}
		}
		_ = json.NewEncoder(w).Encode(document)
	}))
	serverURL = server.URL
	metadata, err := auth.clientMetadata(t.Context(), server.URL+"/client.json")
	if err != nil || metadata.ClientName != "Test AI" {
		t.Fatalf("metadata: %v %+v", err, metadata)
	}
	if !auth.redirectAllowed(metadata, "https://app.example/callback") || auth.redirectAllowed(metadata, "https://app.example/other") || auth.redirectAllowed(metadata, "https://app.example/callback#x") {
		t.Fatal("redirect URIs must match exactly")
	}
	for _, clientID := range []string{
		server.URL + "/other.json", server.URL + "/redirect.json", server.URL + "/empty.json",
		"https://evil.example/client.json", server.URL + "/client.json?x=1", server.URL, "not a url",
	} {
		if _, err := auth.clientMetadata(t.Context(), clientID); err == nil {
			t.Errorf("%s was accepted", clientID)
		}
	}
}

func TestConnectorLimits(t *testing.T) {
	t.Parallel()
	var limits connectorLimits
	now := time.Now()
	var releases []func()
	for range connectorGrantActive {
		release, _, ok := limits.acquire("grant", 1, now)
		if !ok {
			t.Fatal("a call within the limit was refused")
		}
		releases = append(releases, release)
	}
	if _, _, ok := limits.acquire("grant", 1, now); ok {
		t.Fatal("a fifth concurrent call of one grant was admitted")
	}
	releases[0]()
	releases[0]() // Releasing twice is harmless.
	if _, _, ok := limits.acquire("grant", 1, now); !ok {
		t.Fatal("a released slot was not reused")
	}
	var rate connectorLimits
	for range connectorCallsPerGrant {
		release, _, ok := rate.acquire("busy", 2, now)
		if !ok {
			t.Fatal("a call within the rate was refused")
		}
		release()
	}
	if _, retry, ok := rate.acquire("busy", 2, now); ok || retry <= 0 {
		t.Fatalf("the rate limit admitted a call (retry %s)", retry)
	}
	if _, _, ok := rate.acquire("busy", 2, now.Add(61*time.Second)); !ok {
		t.Fatal("the rate limit did not recover after a minute")
	}
}

func TestOfflineResponses(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		body   string
		status int
		want   string
	}{
		"tool call":    {`{"jsonrpc":"2.0","id":7,"method":"tools/call"}`, http.StatusOK, `"isError":true`},
		"request":      {`{"jsonrpc":"2.0","id":"a","method":"tools/list"}`, http.StatusOK, `"error":{"code":-32603`},
		"notification": {`{"jsonrpc":"2.0","method":"notifications/initialized"}`, http.StatusAccepted, ``},
		"garbage":      {`nope`, http.StatusServiceUnavailable, `offline`},
	} {
		recorder := httptest.NewRecorder()
		offlineResponse(recorder, []byte(test.body), "offline")
		if recorder.Code != test.status || !strings.Contains(recorder.Body.String(), test.want) {
			t.Errorf("%s: %d %s", name, recorder.Code, recorder.Body.String())
		}
	}
}

func TestConnectorTokenEndpointRefusesBadRequests(t *testing.T) {
	t.Parallel()
	auth, _ := connectorTestAuth(t, http.NotFoundHandler())
	mux := http.NewServeMux()
	auth.RegisterHTTP(mux)
	for name, form := range map[string]url.Values{
		"grant type": {"grant_type": {"password"}},
		"no code":    {"grant_type": {"authorization_code"}},
		"refresh":    {"grant_type": {"refresh_token"}, "refresh_token": {"dmcp_rt_unknown"}},
	} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		mux.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), `"error"`) {
			t.Errorf("%s: %d %s", name, recorder.Code, recorder.Body.String())
		}
	}
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	var metadata map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &metadata); err != nil || metadata["issuer"] != "http://127.0.0.1:1" {
		t.Fatalf("metadata: %v %s", err, recorder.Body.String())
	}
}

func TestMCPEndpointCORS(t *testing.T) {
	t.Parallel()
	auth, _ := connectorTestAuth(t, http.NotFoundHandler())
	auth.config.MCPAllowedOrigins = map[string]struct{}{"https://claude.ai": {}}
	mux := http.NewServeMux()
	NewConnectorProxy(auth, auth.store, nil, nil).RegisterHTTP(mux)
	serve := func(method, origin, authorization string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "/mcp", strings.NewReader(`{}`))
		if origin != "" {
			request.Header.Set("Origin", origin)
		}
		if authorization != "" {
			request.Header.Set("Authorization", authorization)
		}
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		return recorder
	}
	preflight := serve(http.MethodOptions, "https://claude.ai", "")
	if preflight.Code != http.StatusNoContent || preflight.Header().Get("Access-Control-Allow-Origin") != "https://claude.ai" ||
		!strings.Contains(preflight.Header().Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Fatalf("preflight: %d %v", preflight.Code, preflight.Header())
	}
	if refused := serve(http.MethodOptions, "https://evil.example", ""); refused.Code != http.StatusForbidden {
		t.Fatalf("preflight from another origin: %d", refused.Code)
	}
	if refused := serve(http.MethodPost, "https://evil.example", "Bearer dmcp_at_x"); refused.Code != http.StatusForbidden {
		t.Fatalf("call from another origin: %d", refused.Code)
	}
	// A browser reads the challenge of an allowed origin; the scheme is
	// case-insensitive, an unknown token is still refused.
	challenge := serve(http.MethodPost, "https://claude.ai", "bearer dmcp_at_unknown")
	if challenge.Code != http.StatusUnauthorized || challenge.Header().Get("Access-Control-Allow-Origin") != "https://claude.ai" ||
		!strings.Contains(challenge.Header().Get("Access-Control-Expose-Headers"), "WWW-Authenticate") ||
		!strings.Contains(challenge.Header().Get("WWW-Authenticate"), `error="invalid_token"`) {
		t.Fatalf("challenge: %d %v", challenge.Code, challenge.Header())
	}
	// AI app servers send no Origin.
	if plain := serve(http.MethodPost, "", ""); plain.Code != http.StatusUnauthorized || plain.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("server call: %d %v", plain.Code, plain.Header())
	}
}
