package gateway

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dbpprt/dieter/internal/security/codes"
)

// The gateway is the OAuth 2.1 authorization server for MCP connectors: AI
// apps such as Claude and ChatGPT sign in with GitHub, a trusted machine of
// the account approves the request with a typed code, and the app receives
// tokens for the /mcp endpoint. Clients are identified by client metadata
// documents; there is no dynamic client registration.

const (
	connectorCookie        = "__Host-dieter_gateway_connector"
	connectorScope         = "dieter"
	connectorAccessPrefix  = "dmcp_at_"
	connectorRefreshPrefix = "dmcp_rt_"
	connectorCodePrefix    = "dmcp_ac_"
	maxConnectorFormBytes  = 16 << 10
	maxConnectorStateBytes = 512
	connectorDocsURL       = "https://getdieter.com/docs/connectors/"
)

// connectorAuthorization is an AI app's validated /oauth/authorize request,
// sealed into the browser while the person signs in with GitHub.
type connectorAuthorization struct {
	ClientID      string `json:"clientId"`
	ClientName    string `json:"clientName"`
	RedirectURI   string `json:"redirectUri"`
	CodeChallenge string `json:"codeChallenge"`
	State         string `json:"state,omitempty"`
	Resource      string `json:"resource"`
}

func (a *Auth) registerConnectorHTTP(mux *http.ServeMux) {
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", a.protectedResourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", a.protectedResourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", a.authorizationServerMetadata)
	mux.HandleFunc("OPTIONS /.well-known/", connectorPreflight)
	mux.HandleFunc("GET /oauth/authorize", a.connectorAuthorize)
	mux.HandleFunc("GET /oauth/connect", a.connectorStatus)
	mux.HandleFunc("POST /oauth/connect/cancel", a.connectorCancel)
	mux.HandleFunc("POST /oauth/token", a.connectorToken)
	mux.HandleFunc("OPTIONS /oauth/token", connectorPreflight)
	mux.HandleFunc("POST /oauth/revoke", a.connectorRevokeToken)
	mux.HandleFunc("OPTIONS /oauth/revoke", connectorPreflight)
}

// Browser-based MCP clients read metadata and exchange tokens from scripts.
// These endpoints use no cookies, so any origin may call them.
func allowAnyOrigin(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, MCP-Protocol-Version")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
}

func connectorPreflight(w http.ResponseWriter, _ *http.Request) {
	allowAnyOrigin(w)
	w.WriteHeader(http.StatusNoContent)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (a *Auth) protectedResourceMetadata(w http.ResponseWriter, _ *http.Request) {
	allowAnyOrigin(w)
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 a.config.MCPResource(),
		"authorization_servers":    []string{a.config.OAuthIssuer()},
		"scopes_supported":         []string{connectorScope},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "Dieter",
		"resource_documentation":   connectorDocsURL,
	})
}

func (a *Auth) authorizationServerMetadata(w http.ResponseWriter, _ *http.Request) {
	allowAnyOrigin(w)
	issuer := a.config.OAuthIssuer()
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         issuer,
		"authorization_endpoint":                         issuer + "/oauth/authorize",
		"token_endpoint":                                 issuer + "/oauth/token",
		"revocation_endpoint":                            issuer + "/oauth/revoke",
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"scopes_supported":                               []string{connectorScope},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
		"service_documentation":                          connectorDocsURL,
	})
}

// connectorAuthorize validates an AI app's authorization request and sends
// the person to GitHub. Errors before the redirect URI is verified render a
// page; later errors return to the app, as OAuth requires.
func (a *Auth) connectorAuthorize(w http.ResponseWriter, r *http.Request) {
	if r.Host != a.config.PublicURL.Host {
		target := *a.config.PublicURL
		target.Path, target.RawQuery = r.URL.Path, r.URL.RawQuery
		http.Redirect(w, r, target.String(), http.StatusTemporaryRedirect)
		return
	}
	if !a.allow(r) {
		a.completion(w, false, "Too many authorization attempts. Try again in a few minutes.")
		return
	}
	query := r.URL.Query()
	clientID, redirect := query.Get("client_id"), query.Get("redirect_uri")
	metadata, err := a.clientMetadata(r.Context(), clientID)
	if err != nil {
		a.log.Info("connector authorization rejected", "client", clientHost(clientID), "error", err)
		a.completion(w, false, "This app cannot connect: "+err.Error())
		return
	}
	if !a.redirectAllowed(metadata, redirect) {
		a.completion(w, false, "This app's redirect URI is not registered in its client metadata.")
		return
	}
	state := query.Get("state")
	fail := func(code, description string) {
		a.redirectToClient(w, r, redirect, url.Values{"error": {code}, "error_description": {description}}, state)
	}
	if len(state) > maxConnectorStateBytes {
		fail("invalid_request", "state is too long")
		return
	}
	if query.Get("response_type") != "code" {
		fail("unsupported_response_type", "only the authorization code flow is supported")
		return
	}
	if query.Get("code_challenge_method") != "S256" || !validPKCEChallenge(query.Get("code_challenge")) {
		fail("invalid_request", "PKCE with S256 is required")
		return
	}
	resource := strings.TrimRight(query.Get("resource"), "/")
	if resource == "" {
		resource = a.config.MCPResource()
	}
	if resource != a.config.MCPResource() {
		fail("invalid_target", "the requested resource is not this gateway's MCP endpoint")
		return
	}
	stateToken, err := randomToken(32)
	if err != nil {
		fail("server_error", "authorization is unavailable")
		return
	}
	verifier, err := randomToken(48)
	if err != nil {
		fail("server_error", "authorization is unavailable")
		return
	}
	a.redirectToGitHub(w, r, oauthPending{
		State: stateToken, Verifier: verifier, ExpiresAt: time.Now().UTC().Add(10 * time.Minute),
		Connector: &connectorAuthorization{
			ClientID: clientID, ClientName: metadata.ClientName, RedirectURI: redirect,
			CodeChallenge: query.Get("code_challenge"), State: state, Resource: resource,
		},
	})
}

// redirectToClient returns to the app's verified redirect URI with the
// authorization response and the issuer (RFC 9207).
func (a *Auth) redirectToClient(w http.ResponseWriter, r *http.Request, redirect string, values url.Values, state string) {
	target, err := url.Parse(redirect)
	if err != nil {
		a.completion(w, false, "The app's redirect URI is invalid.")
		return
	}
	query := target.Query()
	for key, items := range values {
		query[key] = items
	}
	if state != "" {
		query.Set("state", state)
	}
	query.Set("iss", a.config.OAuthIssuer())
	target.RawQuery = query.Encode()
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}

// startConnectorApproval runs after GitHub identified the person: it records
// the request with a fresh approval code and shows the code until a trusted
// machine approves it.
func (a *Auth) startConnectorApproval(w http.ResponseWriter, r *http.Request, authorization connectorAuthorization, githubID int64, login string) {
	if err := a.allowedClientID(authorization.ClientID); err != nil {
		a.completion(w, false, "This app cannot connect: "+err.Error())
		return
	}
	raw := make([]byte, 10)
	if _, err := rand.Read(raw); err != nil {
		a.completion(w, false, "Authorization is unavailable.")
		return
	}
	code := codes.Encode(raw)
	browser, err := randomToken(32)
	if err != nil {
		a.completion(w, false, "Authorization is unavailable.")
		return
	}
	now := time.Now().UTC()
	record := ConnectorRequestRecord{
		ID: randomID("conn_"), GitHubID: githubID, Login: login, CodeHash: a.digest(codes.Normalize(code)), BrowserHash: a.digest(browser),
		ClientID: authorization.ClientID, ClientName: authorization.ClientName, RedirectURI: authorization.RedirectURI,
		CodeChallenge: authorization.CodeChallenge, Resource: authorization.Resource, Scope: connectorScope, State: authorization.State,
		Status: connectorPending, CreatedAt: now, ExpiresAt: now.Add(connectorRequestTTL),
	}
	if err := a.store.PutConnectorRequest(record, now); err != nil {
		message := "Authorization is unavailable."
		if errors.Is(err, errConnectorLimit) {
			message = "Too many connection requests are waiting for approval. Approve or let them expire first."
		}
		a.completion(w, false, message)
		return
	}
	// The cookie proves this browser started the request; the code is shown
	// to the same person, so it travels with it.
	cookie := secureCookie(connectorCookie, browser+"~"+code, connectorRequestTTL)
	http.SetCookie(w, cookie)
	http.Redirect(w, r, "/oauth/connect?request="+url.QueryEscape(record.ID), http.StatusSeeOther)
}

// connectorBrowserRequest returns the request this browser started.
func (a *Auth) connectorBrowserRequest(r *http.Request, id string) (ConnectorRequestRecord, string, bool) {
	cookie, err := r.Cookie(connectorCookie)
	if err != nil {
		return ConnectorRequestRecord{}, "", false
	}
	browser, code, found := strings.Cut(cookie.Value, "~")
	if !found || browser == "" || id == "" {
		return ConnectorRequestRecord{}, "", false
	}
	record, err := a.store.ConnectorRequest(id, time.Now())
	if err != nil || !hmac.Equal([]byte(record.BrowserHash), []byte(a.digest(browser))) {
		return ConnectorRequestRecord{}, "", false
	}
	return record, code, true
}

// connectorStatus shows the approval code until a trusted machine approved
// the request, then returns to the app with an authorization code.
func (a *Auth) connectorStatus(w http.ResponseWriter, r *http.Request) {
	record, code, ok := a.connectorBrowserRequest(r, r.URL.Query().Get("request"))
	if !ok {
		a.completion(w, false, "This connection request expired or was started in another browser. Start connecting again from the app.")
		return
	}
	switch record.Status {
	case connectorPending:
		a.connectorApprovalPage(w, record, code)
	case connectorApproved:
		a.completeConnectorRequest(w, r, record)
	case connectorDenied:
		http.SetCookie(w, secureCookie(connectorCookie, "", -time.Hour))
		a.redirectToClient(w, r, record.RedirectURI, url.Values{"error": {"access_denied"}, "error_description": {"the connection was canceled"}}, record.State)
	default:
		a.completion(w, false, "This connection request was already used. Start connecting again from the app.")
	}
}

func (a *Auth) completeConnectorRequest(w http.ResponseWriter, r *http.Request, record ConnectorRequestRecord) {
	now := time.Now()
	// Completing is single-use: a second tab cannot issue another code.
	if err := a.store.SetConnectorRequestStatus(record.ID, connectorApproved, connectorCompleted, now); err != nil {
		a.completion(w, false, "This connection request was already used. Start connecting again from the app.")
		return
	}
	http.SetCookie(w, secureCookie(connectorCookie, "", -time.Hour))
	raw, err := randomToken(32)
	if err != nil {
		a.completion(w, false, "Authorization is unavailable.")
		return
	}
	code := connectorCodePrefix + raw
	err = a.store.PutConnectorTokens(now, ConnectorTokenRecord{
		Hash: a.digest(code), Kind: connectorTokenCode, GrantID: record.GrantID, FamilyID: randomID("fam_"), GitHubID: record.GitHubID,
		ClientID: record.ClientID, RedirectURI: record.RedirectURI, CodeChallenge: record.CodeChallenge, Resource: record.Resource,
		Scope: record.Scope, ExpiresAt: now.Add(connectorCodeTTL),
	})
	if err != nil {
		a.completion(w, false, "This connection was revoked before it completed.")
		return
	}
	a.redirectToClient(w, r, record.RedirectURI, url.Values{"code": {code}}, record.State)
}

func (a *Auth) connectorCancel(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		a.completion(w, false, "Invalid request.")
		return
	}
	record, _, ok := a.connectorBrowserRequest(r, r.PostForm.Get("request"))
	if !ok || a.store.CancelConnectorRequest(record.ID, time.Now()) != nil {
		a.completion(w, false, "This connection request is no longer pending.")
		return
	}
	http.SetCookie(w, secureCookie(connectorCookie, "", -time.Hour))
	a.redirectToClient(w, r, record.RedirectURI, url.Values{"error": {"access_denied"}, "error_description": {"the connection was canceled"}}, record.State)
}

func (a *Auth) connectorApprovalPage(w http.ResponseWriter, record ConnectorRequestRecord, code string) {
	redirectOrigin := ""
	if parsed, err := url.Parse(record.RedirectURI); err == nil {
		redirectOrigin = " " + parsed.Scheme + "://" + parsed.Host
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// form-action also governs the redirect after canceling.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"+redirectOrigin)
	grouped := codes.Group(code, 4)
	_ = connectorApprovalTemplate.Execute(w, map[string]any{
		"Code": grouped, "Command": "dieter connector approve " + grouped, "Login": record.Login, "Request": record.ID,
		"ClientName": record.ClientName, "ClientHost": clientHost(record.ClientID), "Expires": record.ExpiresAt.UTC().Format("15:04 MST"),
	})
}

var connectorApprovalTemplate = template.Must(template.New("connector").Parse(`<!doctype html><html lang="en"><meta name="viewport" content="width=device-width"><meta http-equiv="refresh" content="3"><title>Connect {{.ClientName}} to Dieter</title><style>:root{color-scheme:light dark}body{font:16px system-ui,sans-serif;max-width:40rem;margin:8vh auto;padding:24px;line-height:1.5}dt{font-weight:700}dd{margin:0 0 1rem;overflow-wrap:anywhere}.code{font:700 2rem ui-monospace,monospace;letter-spacing:.08em;margin:1rem 0}pre{padding:.75rem 1rem;border:1px solid #8886;border-radius:8px;overflow-x:auto}button{font:inherit;padding:.6rem 1rem;cursor:pointer}</style><main><h1>Connect {{.ClientName}} to Dieter?</h1><p>Approve this connection on one of your trusted machines. Run this in a terminal there:</p><pre>{{.Command}}</pre><p>Approval code</p><div class="code">{{.Code}}</div><dl><dt>App</dt><dd>{{.ClientName}} ({{.ClientHost}})</dd><dt>GitHub account</dt><dd>@{{.Login}}</dd></dl><p>Once approved, {{.ClientName}} can run any <code>dieter</code> command as you on your online machines, including terminals and agent turns, until you revoke it with <code>dieter connector revoke</code>. Only approve a connection you started yourself.</p><p>This page continues by itself after the approval. The code expires at {{.Expires}}.</p><form method="post" action="/oauth/connect/cancel"><input type="hidden" name="request" value="{{.Request}}"><button type="submit">Cancel</button></form></main></html>`))

// tokenError writes an OAuth error response.
func tokenError(w http.ResponseWriter, code, description string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": code, "error_description": description})
}

// connectorToken exchanges authorization codes and rotates refresh tokens.
func (a *Auth) connectorToken(w http.ResponseWriter, r *http.Request) {
	allowAnyOrigin(w)
	w.Header().Set("Pragma", "no-cache")
	r.Body = http.MaxBytesReader(w, r.Body, maxConnectorFormBytes)
	if err := r.ParseForm(); err != nil {
		tokenError(w, "invalid_request", "the request body must be form encoded")
		return
	}
	form := r.PostForm
	now := time.Now()
	var token ConnectorTokenRecord
	var err error
	switch form.Get("grant_type") {
	case "authorization_code":
		token, err = a.store.ConsumeConnectorToken(a.digest(form.Get("code")), connectorTokenCode, now)
		if err != nil {
			tokenError(w, "invalid_grant", "the authorization code is invalid, expired or already used")
			return
		}
		if form.Get("redirect_uri") != token.RedirectURI {
			tokenError(w, "invalid_grant", "redirect_uri does not match the authorization request")
			return
		}
		verifier := form.Get("code_verifier")
		digest := sha256.Sum256([]byte(verifier))
		if len(verifier) < 43 || len(verifier) > 128 || !hmac.Equal([]byte(base64.RawURLEncoding.EncodeToString(digest[:])), []byte(token.CodeChallenge)) {
			tokenError(w, "invalid_grant", "code_verifier does not match the code challenge")
			return
		}
	case "refresh_token":
		token, err = a.store.ConsumeConnectorToken(a.digest(form.Get("refresh_token")), connectorTokenRefresh, now)
		if errors.Is(err, errConnectorTokenReused) {
			a.log.Warn("connector refresh token reused; its token family was revoked", "grant", token.GrantID)
		}
		if err != nil {
			tokenError(w, "invalid_grant", "the refresh token is invalid, expired or already used")
			return
		}
	default:
		tokenError(w, "unsupported_grant_type", "use authorization_code or refresh_token")
		return
	}
	if form.Get("client_id") != token.ClientID {
		tokenError(w, "invalid_grant", "the token was issued to another client")
		return
	}
	if resource := strings.TrimRight(form.Get("resource"), "/"); resource != "" && resource != token.Resource {
		tokenError(w, "invalid_target", "the requested resource does not match the grant")
		return
	}
	grant, err := a.store.ConnectorGrant(token.GrantID)
	if err != nil || !a.config.AllowsGitHubUser(grant.GitHubID) {
		tokenError(w, "invalid_grant", "the connection was revoked")
		return
	}
	access, refresh, err := a.issueConnectorTokens(token, now)
	if err != nil {
		tokenError(w, "invalid_grant", "the connection was revoked")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": access, "token_type": "Bearer", "expires_in": int(connectorAccessTTL.Seconds()),
		"refresh_token": refresh, "scope": connectorScope,
	})
}

// issueConnectorTokens issues an access token and the next refresh token of
// from's family. The refresh lifetime slides with every use.
func (a *Auth) issueConnectorTokens(from ConnectorTokenRecord, now time.Time) (string, string, error) {
	accessRaw, err := randomToken(32)
	if err != nil {
		return "", "", err
	}
	refreshRaw, err := randomToken(32)
	if err != nil {
		return "", "", err
	}
	access, refresh := connectorAccessPrefix+accessRaw, connectorRefreshPrefix+refreshRaw
	base := ConnectorTokenRecord{
		GrantID: from.GrantID, FamilyID: from.FamilyID, GitHubID: from.GitHubID, ClientID: from.ClientID,
		RedirectURI: from.RedirectURI, Resource: from.Resource, Scope: from.Scope,
	}
	accessRecord, refreshRecord := base, base
	accessRecord.Hash, accessRecord.Kind, accessRecord.ExpiresAt = a.digest(access), connectorTokenAccess, now.Add(connectorAccessTTL)
	refreshRecord.Hash, refreshRecord.Kind, refreshRecord.ExpiresAt = a.digest(refresh), connectorTokenRefresh, now.Add(a.config.MCPRefreshTTL)
	if err := a.store.PutConnectorTokens(now, accessRecord, refreshRecord); err != nil {
		return "", "", err
	}
	return access, refresh, nil
}

// connectorRevokeToken implements RFC 7009: revoking either token of a
// family ends the family. Unknown tokens succeed silently.
func (a *Auth) connectorRevokeToken(w http.ResponseWriter, r *http.Request) {
	allowAnyOrigin(w)
	r.Body = http.MaxBytesReader(w, r.Body, maxConnectorFormBytes)
	if err := r.ParseForm(); err != nil {
		tokenError(w, "invalid_request", "the request body must be form encoded")
		return
	}
	if token := r.PostForm.Get("token"); token != "" {
		if err := a.store.DeleteConnectorFamilyByToken(a.digest(token), r.PostForm.Get("client_id")); err != nil {
			a.log.Warn("connector token revocation failed", "error", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
	}
	w.WriteHeader(http.StatusOK)
}
