package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dbpprt/dieter/internal/security/connectorgrant"
)

// The /mcp endpoint authenticates connector tokens, picks one of the
// account's online machines and forwards the HTTP request, unparsed, through
// a connector tunnel to that daemon's MCP server. Every daemon is the same
// MCP server: it runs the dieter CLI of its own release.

const (
	maxConnectorRequestBytes = 1 << 20
	// A tool call runs for at most two minutes on the daemon.
	connectorCallTimeout   = 150 * time.Second
	connectorCallsPerGrant = 120 // per minute
	connectorGrantActive   = 4
	connectorAccountActive = 16
	maxConnectorAttempts   = 2
)

// Headers forwarded in each direction. Everything else, cookies and the
// connector token included, stays at the gateway.
var (
	connectorRequestHeaders  = []string{"Content-Type", "Accept", "Mcp-Protocol-Version", "Mcp-Method", "Mcp-Name", "Mcp-Session-Id", "Last-Event-Id"}
	connectorResponseHeaders = []string{"Content-Type", "Mcp-Protocol-Version", "Mcp-Session-Id"}
)

// connectorLimits bounds connector calls per grant and per account.
type connectorLimits struct {
	mu       sync.Mutex
	grants   map[string]*grantUse
	accounts map[int64]int
}

type grantUse struct {
	active int
	recent []time.Time
}

// acquire admits one call; retryAfter is set when the grant used its rate.
func (l *connectorLimits) acquire(grantID string, account int64, now time.Time) (release func(), retryAfter time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.grants == nil {
		l.grants, l.accounts = map[string]*grantUse{}, map[int64]int{}
	}
	cutoff := now.Add(-time.Minute)
	for id, use := range l.grants {
		if use.active == 0 && (len(use.recent) == 0 || !use.recent[len(use.recent)-1].After(cutoff)) {
			delete(l.grants, id)
		}
	}
	use := l.grants[grantID]
	if use == nil {
		use = &grantUse{}
		l.grants[grantID] = use
	}
	recent := use.recent[:0]
	for _, at := range use.recent {
		if at.After(cutoff) {
			recent = append(recent, at)
		}
	}
	use.recent = recent
	if len(use.recent) >= connectorCallsPerGrant {
		return nil, use.recent[0].Sub(cutoff), false
	}
	if use.active >= connectorGrantActive || l.accounts[account] >= connectorAccountActive {
		return nil, time.Second, false
	}
	use.active++
	use.recent = append(use.recent, now)
	l.accounts[account]++
	return sync.OnceFunc(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		use.active--
		if l.accounts[account]--; l.accounts[account] <= 0 {
			delete(l.accounts, account)
		}
	}), 0, true
}

// ConnectorProxy serves /mcp.
type ConnectorProxy struct {
	auth  *Auth
	store *Store
	hub   *Hub
	log   *slog.Logger
}

func NewConnectorProxy(auth *Auth, store *Store, hub *Hub, logger *slog.Logger) *ConnectorProxy {
	if logger == nil {
		logger = slog.Default()
	}
	return &ConnectorProxy{auth: auth, store: store, hub: hub, log: logger}
}

func (p *ConnectorProxy) RegisterHTTP(mux *http.ServeMux) {
	mux.HandleFunc("POST /mcp", p.serve)
	mux.HandleFunc("OPTIONS /mcp", p.preflight)
	// Stateless MCP: no server-initiated streams and no sessions to end.
	mux.HandleFunc("GET /mcp", methodNotAllowed)
	mux.HandleFunc("DELETE /mcp", methodNotAllowed)
}

func methodNotAllowed(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", "POST")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

func (p *ConnectorProxy) challenge(w http.ResponseWriter, invalid bool) {
	value := `Bearer resource_metadata="` + p.auth.config.OAuthIssuer() + `/.well-known/oauth-protected-resource/mcp", scope="` + connectorScope + `"`
	if invalid {
		value += `, error="invalid_token", error_description="the access token is invalid or expired"`
	}
	w.Header().Set("WWW-Authenticate", value)
	http.Error(w, "authentication required", http.StatusUnauthorized)
}

// allowOrigin admits requests without an Origin (AI app servers) and
// browsers on an allowed origin, which get CORS headers for it.
func (p *ConnectorProxy) allowOrigin(w http.ResponseWriter, r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if _, ok := p.auth.config.MCPAllowedOrigins[origin]; !ok {
		http.Error(w, "origin is not allowed", http.StatusForbidden)
		return false
	}
	header := w.Header()
	header.Set("Access-Control-Allow-Origin", origin)
	header.Add("Vary", "Origin")
	header.Set("Access-Control-Expose-Headers", "WWW-Authenticate, Mcp-Session-Id, Mcp-Protocol-Version")
	return true
}

func (p *ConnectorProxy) preflight(w http.ResponseWriter, r *http.Request) {
	if !p.allowOrigin(w, r) {
		return
	}
	header := w.Header()
	header.Set("Access-Control-Allow-Methods", "POST")
	header.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, Mcp-Protocol-Version, Mcp-Session-Id, Last-Event-Id")
	header.Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

func (p *ConnectorProxy) serve(w http.ResponseWriter, r *http.Request) {
	config := p.auth.config
	if !p.allowOrigin(w, r) {
		return
	}
	scheme, raw, _ := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	raw = strings.TrimSpace(raw)
	if !strings.EqualFold(scheme, "Bearer") || raw == "" {
		p.challenge(w, false)
		return
	}
	now := time.Now()
	token, err := p.store.ConnectorToken(p.auth.digest(raw), connectorTokenAccess, now)
	if err != nil || token.Resource != config.MCPResource() {
		p.challenge(w, true)
		return
	}
	grant, err := p.store.ConnectorGrant(token.GrantID)
	if err != nil || !config.AllowsGitHubUser(grant.GitHubID) {
		p.challenge(w, true)
		return
	}
	release, retryAfter, ok := p.auth.connectors.acquire(grant.ID, grant.GitHubID, now)
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(retryAfter.Seconds()+0.5))))
		http.Error(w, "too many connector calls", http.StatusTooManyRequests)
		return
	}
	defer release()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxConnectorRequestBytes))
	if err != nil {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), connectorCallTimeout)
	defer cancel()
	targets := p.targets(grant.GitHubID)
	if len(targets) == 0 {
		offlineResponse(w, body, "No Dieter machine is online. Start Dieter on one of your machines and try again.")
		return
	}
	refused := false
	for _, daemonID := range targets[:min(len(targets), maxConnectorAttempts)] {
		conn, err := p.hub.dialConnector(ctx, daemonID)
		if err != nil {
			p.log.Info("connector machine refused a call", "daemon", daemonID, "error", err)
			continue
		}
		if !p.forward(ctx, w, r, conn, body, grant) {
			// The machine does not trust the grant's approver (yet): its
			// roster lags or conflicts. Nothing ran; try the next one.
			p.log.Info("connector machine refused the grant", "daemon", daemonID, "grant", grant.ID)
			refused = true
			continue
		}
		_ = p.store.TouchConnectorGrant(grant.ID, daemonID, time.Now())
		return
	}
	if refused {
		offlineResponse(w, body, "Your online Dieter machines do not trust the machine that approved this connection. Run `dieter device sync` on them, or connect again and approve on one of them.")
		return
	}
	offlineResponse(w, body, "No Dieter machine accepted the call. Try again in a moment.")
}

// targets orders the account's online connector machines: the configured
// order first, then the machine connected longest.
func (p *ConnectorProxy) targets(githubID int64) []string {
	records, err := p.store.ListDaemons(githubID)
	if err != nil {
		return nil
	}
	since := map[string]time.Time{}
	var online []string
	for _, record := range records {
		if record.Revoked {
			continue
		}
		if at, ok := p.hub.connectorSince(record.ID); ok {
			since[record.ID] = at
			online = append(online, record.ID)
		}
	}
	sort.SliceStable(online, func(i, j int) bool { return since[online[i]].Before(since[online[j]]) })
	order, _ := p.store.ConnectorRouting(githubID)
	var targets []string
	for _, id := range order {
		if _, ok := since[id]; ok && !slices.Contains(targets, id) {
			targets = append(targets, id)
		}
	}
	for _, id := range online {
		if !slices.Contains(targets, id) {
			targets = append(targets, id)
		}
	}
	return targets
}

// forward sends the request to the daemon and streams its response back.
// It returns false, writing nothing, when the daemon refused the grant
// before running anything (HTTP 403), so the caller may try another.
func (p *ConnectorProxy) forward(ctx context.Context, w http.ResponseWriter, r *http.Request, conn *connectorConn, body []byte, grant ConnectorGrantRecord) bool {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://dieter-connector/mcp", bytes.NewReader(body))
	if err != nil {
		http.Error(w, "connector call failed", http.StatusBadGateway)
		return true
	}
	for _, name := range connectorRequestHeaders {
		for _, value := range r.Header.Values(name) {
			request.Header.Add(name, value)
		}
	}
	request.Header.Set(connectorgrant.StatementHeader, connectorgrant.EncodeHeader(grant.Statement))
	request.Header.Set(connectorgrant.SignatureHeader, connectorgrant.EncodeHeader(grant.Signature))
	request.Close = true
	written := make(chan error, 1)
	go func() { written <- request.Write(conn) }()
	response, err := http.ReadResponse(bufio.NewReader(conn), request)
	if err != nil {
		p.log.Info("connector call failed", "error", err)
		offlineResponse(w, body, "The Dieter machine did not answer the call.")
		return true
	}
	defer response.Body.Close()
	if err := <-written; err != nil {
		p.log.Info("connector request was not delivered", "error", err)
	}
	if response.StatusCode == http.StatusForbidden && response.Header.Get(connectorgrant.RefusedHeader) != "" {
		return false
	}
	for _, name := range connectorResponseHeaders {
		for _, value := range response.Header.Values(name) {
			w.Header().Add(name, value)
		}
	}
	w.WriteHeader(response.StatusCode)
	controller := http.NewResponseController(w)
	_ = controller.Flush()
	buffer := make([]byte, 32<<10)
	for {
		n, err := response.Body.Read(buffer)
		if n > 0 {
			if _, writeErr := w.Write(buffer[:n]); writeErr != nil {
				return true
			}
			_ = controller.Flush()
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				p.log.Info("connector response ended early", "error", err)
			}
			return true
		}
	}
}

// offlineResponse answers a JSON-RPC message when no machine can: a tool
// call gets a tool error the model can read, other requests a JSON-RPC
// error, notifications an empty acknowledgment.
func offlineResponse(w http.ResponseWriter, body []byte, message string) {
	var request struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(body, &request) != nil || len(request.ID) == 0 || string(request.ID) == "null" {
		if json.Unmarshal(body, &request) == nil && request.Method != "" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		http.Error(w, message, http.StatusServiceUnavailable)
		return
	}
	response := map[string]any{"jsonrpc": "2.0", "id": request.ID}
	if request.Method == "tools/call" {
		response["result"] = map[string]any{"content": []map[string]string{{"type": "text", "text": message}}, "isError": true}
	} else {
		response["error"] = map[string]any{"code": -32603, "message": message}
	}
	writeJSON(w, http.StatusOK, response)
}
