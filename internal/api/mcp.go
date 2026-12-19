package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/harness"
	"github.com/dbpprt/dieter/internal/platform/fault"
)

type mcpLogins struct {
	sync.Mutex
	pending  map[string]*mcpLogin
	verified map[string]mcpVerification
}
type mcpVerification struct {
	at            time.Time
	card, outcome string
}
type mcpLogin struct {
	operation                       *dieterv1.MCPPendingCall
	life                            context.Context
	card, id, auth, redirect, state string
	cancel                          context.CancelFunc
	client                          *harness.MCPClient
	busy                            bool
}

func (m *mcpLogins) close() {
	m.Lock()
	defer m.Unlock()
	for _, l := range m.pending {
		l.cancel()
	}
}

func single(v url.Values, key string) string {
	if len(v[key]) != 1 {
		return ""
	}
	return v.Get(key)
}
func (l *mcpLogin) bind(raw string) bool {
	a, e := url.Parse(raw)
	if e != nil || len(raw) > 16384 || a.User != nil || a.Host == "" || a.Fragment != "" || (a.Scheme != "https" && !(a.Scheme == "http" && a.Hostname() == "127.0.0.1")) {
		return false
	}
	q, e := url.ParseQuery(a.RawQuery)
	if e != nil || q.Has("code") || q.Has("access_token") || q.Has("refresh_token") || single(q, "code_challenge_method") != "S256" || single(q, "response_type") != "code" {
		return false
	}
	challenge, e := base64.RawURLEncoding.DecodeString(single(q, "code_challenge"))
	if e != nil || len(challenge) != 32 {
		return false
	}
	l.auth = raw
	l.state = single(q, "state")
	l.redirect = single(q, "redirect_uri")
	r, e := url.Parse(l.redirect)
	return e == nil && l.state != "" && r.Scheme == "http" && (r.Hostname() == "127.0.0.1" || r.Hostname() == "localhost" || r.Hostname() == "::1") && r.Port() != "" && r.User == nil && r.RawQuery == "" && r.Fragment == ""
}
func (l *mcpLogin) callback(raw string) string {
	if len(raw) > 16384 || strings.Contains(raw, "#") {
		return ""
	}
	u, e := url.Parse(raw)
	if e != nil || u.Fragment != "" {
		return ""
	}
	q, e := url.ParseQuery(u.RawQuery)
	u.RawQuery = ""
	if e != nil || u.String() != l.redirect || q.Has("error") || single(q, "code") == "" || subtle.ConstantTimeCompare([]byte(single(q, "state")), []byte(l.state)) != 1 {
		return ""
	}
	u.RawQuery = url.Values{"state": {l.state}, "code": {q.Get("code")}}.Encode()
	return u.String()
}

func (m *mcpLogins) expire(ctx context.Context, key string, l *mcpLogin) {
	<-ctx.Done()
	m.Lock()
	if m.pending[key] == l {
		delete(m.pending, key)
	}
	c := l.client
	m.Unlock()
	if c != nil {
		c.Close()
	}
}

func (api *conversationsAPI) MCPReconnect(ctx context.Context, r *dieterv1.MCPReconnectRequest) (*dieterv1.MCPConnections, error) {
	s := api.server
	detail, err := s.store.Kanban.CardDetail(r.CardId)
	if err != nil {
		return nil, err
	}
	runner, ok := s.app.Runner.(*harness.SubprocessRunner)
	if (!ok || detail.Card.Provider != "codex") && r.Action == "status" {
		return &dieterv1.MCPConnections{}, nil
	}
	if !ok || detail.Card.Provider != "codex" {
		return nil, fault.New(fault.FailedPrecondition, "Use the card's original Codex account")
	}
	m := &s.mcp
	p := runner.MCPProfile()
	key := p.Servers[r.Server]
	m.Lock()
	defer m.Unlock()
	if m.pending == nil {
		m.pending = map[string]*mcpLogin{}
		m.verified = map[string]mcpVerification{}
	}
	l := m.pending[key]
	invalid := fault.New(fault.Invalid, "Invalid or expired MCP sign-in")
	failed := fault.New(fault.FailedPrecondition, "MCP sign-in or identity verification failed")
	if r.Action != "status" && key == "" {
		return nil, invalid
	}
	switch r.Action {
	case "status":
	case "start":
		if op := r.Pending; op != nil {
			var args map[string]json.RawMessage
			if len(op.ArgumentsJson) > 8192 || !validMCPIdentifier.MatchString(op.Tool) || !validMCPIdentifier.MatchString(op.OperationId) || json.Unmarshal([]byte(op.ArgumentsJson), &args) != nil || args == nil {
				return nil, invalid
			}
			if _, err := os.Stat(key); err != nil {
				return nil, invalid
			}
		}
		if l != nil || len(m.pending) >= 8 {
			return nil, fault.New(fault.AlreadyExists, "Sign-in already pending")
		}
		// The request and the agent turn may both disappear during browser approval.
		life, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		l = &mcpLogin{operation: r.Pending, life: life, card: r.CardId, id: rand.Text(), cancel: cancel, busy: true}
		m.pending[key] = l
		delete(m.verified, key)
		go m.expire(life, key, l)
		m.Unlock()
		c, auth, err := runner.MCPLogin(life, p, r.Server)
		m.Lock()
		if err != nil || life.Err() != nil || !l.bind(auth) {
			cancel()
			if m.pending[key] == l {
				delete(m.pending, key)
			}
			if c != nil {
				c.Close()
			}
			return nil, failed
		}
		l.client = c
		l.busy = false
	case "cancel", "finish":
		if l == nil || l.life.Err() != nil || l.busy || l.card != r.CardId || l.id != r.LoginId {
			return nil, invalid
		}
		if r.Action == "cancel" {
			delete(m.pending, key)
			l.cancel()
			break
		}
		callback := l.callback(r.Callback)
		if callback == "" || r.ApproveOperation != l.operation.GetOperationId() {
			return nil, invalid
		}
		l.busy = true
		m.Unlock()
		record := mcpVerification{card: l.card}
		verified := completeLogin(l, callback, runner, p, r.Server, func(dispatch harness.MCPDispatch) {
			if op := l.operation; op != nil {
				record.outcome = "Operation already claimed or unavailable. Check its result before retrying."
				if l.life.Err() != nil || runner.MCPProfile().Servers[r.Server] != key || s.store.ClaimMCPOperation(l.card, op.OperationId) != nil {
					return
				}
				record.outcome = "Operation outcome unknown. Check before retrying."
				if dispatch(op.Tool, op.ArgumentsJson) {
					record.outcome = "Operation completed"
				}
			}
		})
		m.Lock()
		if m.pending[key] != l {
			return nil, invalid
		}
		delete(m.pending, key)
		l.cancel()
		if !verified || s.store.SetMCPBlocked(key, false) != nil {
			return nil, failed
		}
		record.at = time.Now()
		m.verified[key] = record
	default:
		return nil, invalid
	}
	response := &dieterv1.MCPConnections{}
	for _, name := range slices.Sorted(maps.Keys(p.Servers)) {
		path := p.Servers[name]
		row := &dieterv1.MCPConnection{Server: name, Status: "Not verified"}
		if _, err := os.Stat(path); err == nil {
			row.Status = "Reconnect required"
			delete(m.verified, path)
		} else if time.Since(m.verified[path].at) < 5*time.Minute {
			row.Status = "Connected"
			if m.verified[path].card == r.CardId {
				row.OperationStatus = m.verified[path].outcome
			}
		}
		if active := m.pending[path]; active != nil {
			row.Status = "Sign-in in progress"
			if active.card == r.CardId && !active.busy {
				row.Status = "Finish sign-in"
				row.Pending = active.operation
				row.LoginId = active.id
				row.AuthorizationUrl = active.auth
			}
		}
		response.Connections = append(response.Connections, row)
	}
	return response, nil
}

var validMCPIdentifier = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)

func completeLogin(l *mcpLogin, callback string, r *harness.SubprocessRunner, p harness.MCPProfile, name string, verified func(harness.MCPDispatch)) bool {
	ctx, cancel := context.WithTimeout(l.life, 45*time.Second)
	defer cancel()
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, "GET", callback, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	stop := context.AfterFunc(ctx, l.cancel)
	defer stop()
	return resp.StatusCode < 400 && l.client.Completed(name) && r.MCPProfile().Servers[name] == p.Servers[name] && r.MCPVerify(ctx, p, name, verified)
}

func (s *Server) ShutdownMCP() { s.mcp.close() }
