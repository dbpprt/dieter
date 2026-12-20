//go:build unix

package connectors

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbpprt/dieter/internal/security/connectorgrant"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type grantHeaders struct {
	statement, signature string
	base                 http.RoundTripper
}

func (g grantHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(connectorgrant.StatementHeader, g.statement)
	r.Header.Set(connectorgrant.SignatureHeader, g.signature)
	return g.base.RoundTrip(r)
}

func testServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	root := t.TempDir()
	server := &Server{
		Executor: Executor{Binary: "/bin/echo", Root: root, Dir: root},
		Audit:    NewAudit(root),
		Machine:  func() string { return "Laptop" },
		Verify: func(statement, signature []byte) (connectorgrant.Statement, error) {
			if string(signature) != "good" {
				return connectorgrant.Statement{}, errors.New("connector grant signature is invalid")
			}
			return connectorgrant.Parse(statement)
		},
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	return server, httpServer
}

func connect(t *testing.T, url, signature string) (*mcp.ClientSession, error) {
	t.Helper()
	statement := `{"v":1,"grant":"conn_1","gateway":"https://gateway.example","client":"https://claude.ai/meta","approver":"dmn_1","created":1}`
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: url, MaxRetries: -1, HTTPClient: &http.Client{Transport: grantHeaders{
		statement: connectorgrant.EncodeHeader([]byte(statement)), signature: connectorgrant.EncodeHeader([]byte(signature)), base: http.DefaultTransport,
	}}}
	return client.Connect(t.Context(), transport, nil)
}

func TestServerRefusesCallsWithoutAValidGrant(t *testing.T) {
	t.Parallel()
	_, httpServer := testServer(t)
	response, err := http.Post(httpServer.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("no grant: %d", response.StatusCode)
	}
	if _, err := connect(t, httpServer.URL, "forged"); err == nil {
		t.Fatal("a forged grant connected")
	}
}

func TestServerRunsTheCLIAndAudits(t *testing.T) {
	t.Parallel()
	server, httpServer := testServer(t)
	session, err := connect(t, httpServer.URL, "good")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "dieter" {
		t.Fatalf("tools: %v %+v", err, tools)
	}
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "dieter", Arguments: map[string]any{"args": []string{"card", "list"}}})
	if err != nil || result.IsError {
		t.Fatalf("call: %v %+v", err, result)
	}
	if text := result.Content[0].(*mcp.TextContent).Text; text != "[ran on Laptop]\ncard list\n" {
		t.Fatalf("output: %q", text)
	}
	result, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "dieter", Arguments: map[string]any{"args": []string{"x"}, "timeout_seconds": 500}})
	if err == nil && !result.IsError {
		t.Fatalf("a timeout above the schema maximum ran: %+v", result)
	}
	entries, err := server.Audit.List("conn_1", 10)
	if err != nil || len(entries) != 1 || strings.Join(entries[0].Args, " ") != "card list" || entries[0].ClientHost != "claude.ai" {
		t.Fatalf("audit: %v %+v", err, entries)
	}
	if _, err := filepath.Glob(filepath.Join(server.Executor.Root, "connectors", "audit.ndjson")); err != nil {
		t.Fatal(err)
	}
}
