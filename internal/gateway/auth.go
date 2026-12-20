package gateway

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	gatewayv1 "github.com/dbpprt/dieter/internal/gen/dieter/gateway/v1"
	"github.com/dbpprt/dieter/internal/platform/buildinfo"
	"github.com/dbpprt/dieter/internal/platform/version"
	"github.com/dbpprt/dieter/internal/security/linkauth"
	"github.com/dbpprt/dieter/internal/transport/relay"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	oauthCookie          = "__Host-board_gateway_oauth"
	enrollmentCookie     = "__Host-dieter_gateway_enrollment"
	maxAuthRecords       = 1000
	maxAuthRatePeers     = 4096
	sessionCheckInterval = 5 * time.Second
)

var errAuthCapacity = errors.New("authentication capacity reached")

type principalKey struct{}

type Principal struct {
	GitHubID    int64
	Login       string
	SessionHash string // Native sessions only; machine proofs cannot register a phone.
	DaemonID    string // Machine proofs only: the daemon that signed the proof.
}

type Auth struct {
	config  Config
	store   *Store
	client  *http.Client
	log     *slog.Logger
	rateMu  sync.Mutex
	rates   map[string][]time.Time
	streams streamBudget
	// metadataClient fetches connector client metadata documents.
	metadataClient *http.Client
	cimd           clientMetadataCache
	connectors     connectorLimits
}

// Authenticated streams are bounded per account, so one account's clients and
// daemons cannot exhaust the gateway for others, and in total.
const (
	maxAccountStreams = 256
	maxGatewayStreams = 4096
)

type streamBudget struct {
	mu           sync.Mutex
	total        int
	accounts     map[int64]int
	laneTotals   [4]int
	laneAccounts [4]map[int64]int
}

func (b *streamBudget) acquire(account int64) bool {
	return b.acquireLane(account, relay.Command)
}
func (b *streamBudget) release(account int64) { b.releaseLane(account, relay.Command) }
func (b *streamBudget) acquireLane(account int64, lane relay.Lane) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	accountLimit, globalLimit := maxAccountStreams, maxGatewayStreams
	if lane == relay.Control || lane == relay.Replication {
		accountLimit, globalLimit = 64, 512
	}
	if b.laneTotals[lane] >= globalLimit || b.laneAccounts[lane][account] >= accountLimit {
		return false
	}
	if b.laneAccounts[lane] == nil {
		b.laneAccounts[lane] = map[int64]int{}
	}
	b.laneTotals[lane]++
	b.laneAccounts[lane][account]++
	if lane == relay.Command {
		b.total++
		if b.accounts == nil {
			b.accounts = map[int64]int{}
		}
		b.accounts[account]++
	}
	return true
}
func (b *streamBudget) releaseLane(account int64, lane relay.Lane) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.laneTotals[lane]--
	b.laneAccounts[lane][account]--
	if b.laneAccounts[lane][account] == 0 {
		delete(b.laneAccounts[lane], account)
	}
	if lane == relay.Command {
		b.total--
		b.accounts[account]--
		if b.accounts[account] == 0 {
			delete(b.accounts, account)
		}
	}
}

func NewAuth(config Config, store *Store, logger *slog.Logger) *Auth {
	if logger == nil {
		logger = slog.Default()
	}
	noRedirects := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Auth{
		config: config, store: store, log: logger, rates: map[string][]time.Time{},
		client:         &http.Client{Timeout: 12 * time.Second, CheckRedirect: noRedirects},
		metadataClient: &http.Client{Timeout: clientMetadataTimeout, CheckRedirect: noRedirects},
	}
}

func (a *Auth) RegisterHTTP(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", a.health)
	mux.HandleFunc("GET /auth/github/start", a.start)
	mux.HandleFunc("GET /auth/github/callback", a.callback)
	mux.HandleFunc("POST /auth/enrollment/approve", a.approveEnrollment)
	mux.HandleFunc("POST /auth/native/approve", a.approveNativeSignIn)
	mux.HandleFunc("POST /auth/native/exchange", a.nativeExchange)
	mux.HandleFunc("POST /auth/native/revoke", a.nativeRevoke)
	if a.config.MCPEnabled {
		a.registerConnectorHTTP(mux)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
}

func (a *Auth) UnaryInterceptor(ctx context.Context, request any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	if info.FullMethod == "/dieter.gateway.v1.GatewayService/GetCompatibility" ||
		info.FullMethod == "/dieter.gateway.v1.GatewayService/BeginDaemonEnrollment" ||
		info.FullMethod == "/dieter.gateway.v1.GatewayService/CompleteDaemonEnrollment" ||
		info.FullMethod == "/dieter.gateway.v1.GatewayService/UnenrollDaemon" {
		return handler(ctx, request)
	}
	if err := a.requireCompatibleClient(ctx); err != nil {
		return nil, err
	}
	principal, err := a.grpcPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	return handler(context.WithValue(ctx, principalKey{}, principal), request)
}

func (a *Auth) StreamInterceptor(service any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	if info.FullMethod == "/dieter.gateway.v1.DaemonLinkService/Connect" {
		return handler(service, stream)
	}
	if err := a.requireCompatibleClient(stream.Context()); err != nil {
		return err
	}
	headers, _ := metadata.FromIncomingContext(stream.Context())
	if len(headers.Get("authorization")) != 1 {
		return status.Error(codes.Unauthenticated, "authentication required")
	}
	authorization, lane := headers.Get("authorization")[0], relay.Subscription
	if info.FullMethod == gatewayv1.RelayService_OpenTunnel_FullMethodName {
		// A tunnel counts against the stream budget of the lane it opens.
		opened, err := a.receiveTunnelOpen(stream, authorization)
		if opened == nil {
			return err
		}
		stream, lane = opened, opened.open.GetLane()
	}
	ctx, cancel, err := a.authenticateLane(stream.Context(), authorization, lane)
	if err != nil {
		return err
	}
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- handler(service, &contextServerStream{ServerStream: stream, ctx: ctx}) }()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// tunnelOpenTimeout bounds how long an authenticated tunnel stream may wait
// for its OPEN frame before it is admitted to a lane's stream budget.
const tunnelOpenTimeout = 10 * time.Second

// receiveTunnelOpen reads a tunnel's OPEN frame, which names the lane whose
// stream budget admits it. It returns nil after answering an invalid first
// frame with CLOSE.
func (a *Auth) receiveTunnelOpen(stream grpc.ServerStream, authorization string) (*openedTunnelStream, error) {
	if _, ok := a.AuthenticateBearer(authorization); !ok {
		return nil, status.Error(codes.Unauthenticated, "authentication required")
	}
	open := &gatewayv1.TunnelFrame{}
	received := make(chan error, 1)
	// Returning the RPC cancels its transport and releases this receive.
	go func() { received <- stream.RecvMsg(open) }()
	timer := time.NewTimer(tunnelOpenTimeout)
	defer timer.Stop()
	select {
	case err := <-received:
		if err != nil {
			return nil, err
		}
	case <-timer.C:
		return nil, status.Error(codes.DeadlineExceeded, "tunnel OPEN frame was not received")
	case <-stream.Context().Done():
		return nil, status.FromContextError(stream.Context().Err()).Err()
	}
	if open.GetKind() != gatewayv1.TunnelFrameKind_TUNNEL_FRAME_KIND_OPEN || !relay.Valid(open.GetLane()) {
		return nil, stream.SendMsg(tunnelClose(codes.InvalidArgument, "the first tunnel frame must be OPEN with a valid lane"))
	}
	return &openedTunnelStream{ServerStream: stream, open: open}, nil
}

// openedTunnelStream replays the OPEN frame the interceptor read.
type openedTunnelStream struct {
	grpc.ServerStream
	open *gatewayv1.TunnelFrame
}

func (s *openedTunnelStream) RecvMsg(message any) error {
	if s.open == nil {
		return s.ServerStream.RecvMsg(message)
	}
	target, ok := message.(*gatewayv1.TunnelFrame)
	if !ok {
		return status.Error(codes.Internal, "tunnel stream received an unexpected message type")
	}
	proto.Reset(target)
	proto.Merge(target, s.open)
	s.open = nil
	return nil
}

func (a *Auth) requireCompatibleClient(ctx context.Context) error {
	values, _ := metadata.FromIncomingContext(ctx)
	release := consistentMetadataValue(values.Get("x-dieter-client-version"))
	policy, err := compatibilityPolicy(a.config)
	if err != nil {
		return status.Error(codes.Internal, "gateway compatibility policy is invalid")
	}
	state, current := version.Evaluate(release, policy.MinimumClientVersion)
	if state == version.StatusCompatible {
		return nil
	}
	if current == "" {
		current = release
	}
	result := status.New(codes.FailedPrecondition, fmt.Sprintf("Dieter client update required by gateway: installed %q, minimum %s", current, policy.MinimumClientVersion))
	result, detailErr := result.WithDetails(&errdetails.ErrorInfo{
		Reason: "CLIENT_UPDATE_REQUIRED",
		Domain: "dieter.gateway",
		Metadata: map[string]string{
			"currentVersion": current,
			"minimumVersion": policy.MinimumClientVersion,
			"gatewayVersion": policy.GatewayReleaseVersion,
		},
	})
	if detailErr != nil {
		return status.Error(codes.FailedPrecondition, "Dieter client update required")
	}
	return result.Err()
}

func consistentMetadataValue(values []string) string {
	if len(values) == 0 || values[0] == "" {
		return ""
	}
	for _, value := range values[1:] {
		if value != values[0] {
			return ""
		}
	}
	return values[0]
}

// AuthenticateSession ties a streaming transport to its current session. Polling
// also closes idle transports after sign-out; canceling it never stops an agent.
func (a *Auth) AuthenticateSession(ctx context.Context, authorization string) (context.Context, context.CancelFunc, error) {
	return a.authenticateLane(ctx, authorization, relay.Command)
}
func (a *Auth) authenticateLane(ctx context.Context, authorization string, lane relay.Lane) (context.Context, context.CancelFunc, error) {
	principal, ok := a.AuthenticateBearer(authorization)
	if !ok {
		return nil, nil, status.Error(codes.Unauthenticated, "authentication required")
	}
	stillAuthorized := func() bool {
		_, valid := a.AuthenticateBearer(authorization)
		return valid
	}
	// Daemon proofs are deliberately short-lived and prove possession when the
	// stream opens. Keep that stream tied to the current enrollment rather than
	// expiring it with the opening proof; revocation, account removal,
	// certificate expiry, or generation replacement still closes it promptly.
	raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(authorization), "Bearer "))
	if strings.HasPrefix(raw, linkauth.PeerPrefix) {
		claims, _, _, parseErr := linkauth.ParsePeer(raw)
		if parseErr != nil {
			return nil, nil, status.Error(codes.Unauthenticated, "authentication required")
		}
		stillAuthorized = func() bool { return a.daemonEnrollmentCurrent(claims) }
	}
	if !a.streams.acquireLane(principal.GitHubID, lane) {
		return nil, nil, status.Error(codes.ResourceExhausted, "too many authenticated streams")
	}
	ctx, cancel := context.WithCancelCause(context.WithValue(ctx, principalKey{}, principal))
	go func() {
		defer a.streams.releaseLane(principal.GitHubID, lane)
		ticker := time.NewTicker(sessionCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !stillAuthorized() {
					cancel(status.Error(codes.Unauthenticated, "gateway session expired or revoked"))
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(context.Canceled) }, nil
}

func (a *Auth) daemonEnrollmentCurrent(claims linkauth.PeerClaims) bool {
	record, err := a.store.Daemon(claims.DaemonID)
	if err != nil || record.Revoked || record.Generation != claims.Generation || !a.config.AllowsGitHubUser(record.GitHubID) {
		return false
	}
	certificateDER, _ := pemDecode(record.Certificate)
	certificate, err := x509.ParseCertificate(certificateDER)
	now := time.Now()
	return err == nil && !now.Before(certificate.NotBefore) && now.Before(certificate.NotAfter)
}

type contextServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *contextServerStream) Context() context.Context { return s.ctx }

func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	value, ok := ctx.Value(principalKey{}).(Principal)
	return value, ok
}

func (a *Auth) AuthenticateBearer(raw string) (Principal, bool) {
	raw = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "Bearer "))
	if raw == "" {
		return Principal{}, false
	}
	if strings.HasPrefix(raw, linkauth.PeerPrefix) {
		claims, _, _, err := linkauth.ParsePeer(raw)
		if err != nil {
			return Principal{}, false
		}
		record, err := a.store.Daemon(claims.DaemonID)
		if err != nil || record.Revoked || !a.config.AllowsGitHubUser(record.GitHubID) {
			return Principal{}, false
		}
		certificateDER, _ := pemDecode(record.Certificate)
		certificate, certErr := x509.ParseCertificate(certificateDER)
		now := time.Now()
		if certErr != nil || now.Before(certificate.NotBefore) || !now.Before(certificate.NotAfter) {
			return Principal{}, false
		}
		key, err := x509.ParsePKIXPublicKey(record.PublicKey)
		if err != nil {
			return Principal{}, false
		}
		public, ok := key.(ed25519.PublicKey)
		if !ok {
			return Principal{}, false
		}
		if _, err = linkauth.VerifyPeer(public, raw, a.config.IdentityOrigin(), record.Generation, time.Now()); err != nil {
			return Principal{}, false
		}
		return Principal{GitHubID: record.GitHubID, Login: record.Login, DaemonID: record.ID}, true
	}
	digest := a.digest(raw)
	state, err := a.store.AuthState()
	if err != nil {
		return Principal{}, false
	}
	now := time.Now().UTC()
	for _, session := range state.Sessions {
		if session.ExpiresAt.After(now) && a.config.AllowsGitHubUser(session.GitHubID) && hmac.Equal([]byte(session.TokenHash), []byte(digest)) {
			if a.sessionRenewalDue(session, now) {
				a.renewSession(digest, now)
			}
			return Principal{GitHubID: session.GitHubID, Login: session.Login, SessionHash: session.TokenHash}, true
		}
	}
	return Principal{}, false
}

// errSessionUnchanged ends a renewal that has nothing to write.
var errSessionUnchanged = errors.New("session unchanged")

// sessionRenewalDue reports whether session was last extended at least a
// thirtieth of the session lifetime ago (at most a day), so a device in
// constant use writes its session about once a day rather than on every call.
func (a *Auth) sessionRenewalDue(session Session, now time.Time) bool {
	step := min(a.config.SessionTTL/30, 24*time.Hour)
	return session.ExpiresAt.After(now) && session.ExpiresAt.Before(now.Add(a.config.SessionTTL-step))
}

// renewSession extends the session with token hash digest to the full session
// lifetime from now. DIETER_NATIVE_SESSION_TTL thus bounds how long a session
// may go unused, not how long a device in use stays signed in. Sign-out, an
// account removed from the allowlist, or an expired session still end it: an
// expired session is never revived. A failed write keeps the old expiry and the
// next call tries again.
func (a *Auth) renewSession(digest string, now time.Time) {
	err := a.store.UpdateAuthState(func(state *AuthState) error {
		for index := range state.Sessions {
			session := &state.Sessions[index]
			if !hmac.Equal([]byte(session.TokenHash), []byte(digest)) {
				continue
			}
			// A concurrent call may have renewed it already.
			if !a.sessionRenewalDue(*session, now) {
				return errSessionUnchanged
			}
			session.ExpiresAt = now.Add(a.config.SessionTTL)
			return nil
		}
		return errSessionUnchanged
	})
	if err != nil && !errors.Is(err, errSessionUnchanged) {
		a.log.Warn("gateway session renewal failed", "error", err)
	}
}

func (a *Auth) grpcPrincipal(ctx context.Context) (Principal, error) {
	values, _ := metadata.FromIncomingContext(ctx)
	headers := values.Get("authorization")
	if len(headers) != 1 {
		return Principal{}, status.Error(codes.Unauthenticated, "authentication required")
	}
	principal, ok := a.AuthenticateBearer(headers[0])
	if !ok {
		return Principal{}, status.Error(codes.Unauthenticated, "authentication required")
	}
	return principal, nil
}

func (a *Auth) health(w http.ResponseWriter, _ *http.Request) {
	policy, _ := compatibilityPolicy(a.config)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status": "ok", "service": "dieter-gateway", "version": buildinfo.ReleaseVersion,
		"minimumClientVersion": policy.MinimumClientVersion, "minimumDaemonVersion": policy.MinimumDaemonVersion,
		"policyRevision": policy.Revision, "revision": buildinfo.SourceRevision, "builtAt": buildinfo.BuiltAt,
	})
}

func (a *Auth) start(w http.ResponseWriter, r *http.Request) {
	// Set the state cookie on the canonical origin before starting OAuth. A
	// retained transport alias cannot receive the new origin's callback cookie.
	if r.Host != a.config.PublicURL.Host {
		target := *a.config.PublicURL
		target.Path, target.RawQuery = r.URL.Path, r.URL.RawQuery
		http.Redirect(w, r, target.String(), http.StatusTemporaryRedirect)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !a.allow(r) {
		http.Error(w, "too many authentication attempts", http.StatusTooManyRequests)
		return
	}
	state, err := randomToken(32)
	if err != nil {
		http.Error(w, "authentication unavailable", http.StatusInternalServerError)
		return
	}
	verifier, err := randomToken(48)
	if err != nil {
		http.Error(w, "authentication unavailable", http.StatusInternalServerError)
		return
	}
	pending := oauthPending{State: state, Verifier: verifier, ExpiresAt: time.Now().UTC().Add(10 * time.Minute)}
	nativeRedirect := strings.TrimSpace(r.URL.Query().Get("native_redirect_uri"))
	nativeChallenge := strings.TrimSpace(r.URL.Query().Get("native_code_challenge"))
	if nativeRedirect != "" || nativeChallenge != "" {
		if !a.nativeRedirectAllowed(nativeRedirect) || !validPKCEChallenge(nativeChallenge) {
			http.Error(w, "native callback is not allowed", http.StatusBadRequest)
			return
		}
		pending.NativeRedirect, pending.NativeChallenge = nativeRedirect, nativeChallenge
	}
	if enrollmentID := strings.TrimSpace(r.URL.Query().Get("enrollment_id")); enrollmentID != "" {
		code := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("user_code")))
		record, err := a.store.Enrollment(enrollmentID)
		if err != nil || record.UserCode != code || record.ExpiresAt.Before(time.Now().UTC()) || record.ConsumedAt != nil {
			http.Error(w, "daemon enrollment is invalid or expired", http.StatusBadRequest)
			return
		}
		pending.EnrollmentID, pending.EnrollmentCode = enrollmentID, code
	}
	if pending.NativeRedirect == "" && pending.EnrollmentID == "" {
		http.Error(w, "a native callback or daemon enrollment is required", http.StatusBadRequest)
		return
	}
	a.redirectToGitHub(w, r, pending)
}

// redirectToGitHub seals a sign-in attempt into the browser and sends it to
// GitHub. The callback continues the attempt.
func (a *Auth) redirectToGitHub(w http.ResponseWriter, r *http.Request, pending oauthPending) {
	sealed, err := a.sealPending(pending)
	if err != nil {
		http.Error(w, "authentication unavailable", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, secureCookie(oauthCookie, sealed, 10*time.Minute))
	state, verifier := pending.State, pending.Verifier
	digest := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"client_id": {a.config.GitHubClientID}, "redirect_uri": {a.callbackURL()}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(digest[:])}, "code_challenge_method": {"S256"},
	}
	http.Redirect(w, r, strings.TrimRight(a.config.GitHubBaseURL, "/")+"/login/oauth/authorize?"+query.Encode(), http.StatusFound)
}

// nativeRedirectAllowed accepts only the exact configured app callbacks. A
// loopback callback would let any local process start its own sign-in and
// receive the session; PKCE cannot stop a flow the attacker started.
func (a *Auth) nativeRedirectAllowed(raw string) bool {
	_, ok := a.config.NativeRedirects[raw]
	return ok
}

func (a *Auth) callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	state := r.URL.Query().Get("state")
	cookie, err := r.Cookie(oauthCookie)
	var pending oauthPending
	ok := false
	if err == nil {
		pending, ok = a.openPending(cookie.Value)
	}
	if !ok || state == "" || !hmac.Equal([]byte(state), []byte(pending.State)) {
		a.completion(w, false, "Authentication state is invalid.")
		return
	}
	// The sealed attempt is single-use: clear it before anything else can fail.
	http.SetCookie(w, secureCookie(oauthCookie, "", -time.Hour))
	if !pending.ExpiresAt.After(time.Now().UTC()) || r.URL.Query().Get("code") == "" || r.URL.Query().Get("error") != "" {
		a.completion(w, false, "Authentication expired or was rejected.")
		return
	}
	githubToken, err := a.exchange(r.Context(), r.URL.Query().Get("code"), pending.Verifier)
	if err != nil {
		a.log.Warn("GitHub OAuth exchange failed", "error", err)
		a.completion(w, false, "GitHub authentication failed.")
		return
	}
	user, err := a.githubUser(r.Context(), githubToken)
	githubToken = "" //nolint:ineffassign // drop the provider token from memory as soon as it is used
	if err != nil || !a.config.AllowsGitHubUser(user.ID) {
		a.completion(w, false, "This GitHub account is not allowed.")
		return
	}
	if pending.EnrollmentID != "" {
		a.confirmEnrollment(w, pending, user.ID, user.Login)
		return
	}
	if pending.Connector != nil {
		a.startConnectorApproval(w, r, *pending.Connector, user.ID, user.Login)
		return
	}
	a.confirmNativeSignIn(w, pending, user.ID, user.Login)
}

func (a *Auth) completion(w http.ResponseWriter, success bool, message string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'")
	status := http.StatusOK
	if !success {
		status = http.StatusBadRequest
	}
	w.WriteHeader(status)
	_ = template.Must(template.New("done").Parse(`<!doctype html><meta name="viewport" content="width=device-width"><title>Dieter</title><style>:root{color-scheme:dark}*{box-sizing:border-box}body{font:16px ui-rounded,system-ui,sans-serif;background:radial-gradient(circle at 50% 20%,#27304c,#0a0c12 58%);color:#f7f8ff;display:grid;place-items:center;min-height:100vh;margin:0;padding:24px}main{width:min(100%,34rem);padding:36px;border:1px solid #ffffff1f;border-radius:24px;background:#11141dcc;box-shadow:0 24px 80px #0008}.mark{display:grid;place-items:center;width:52px;height:52px;border-radius:16px;background:#8ca3ff;color:#0a0c12;font-weight:850;font-size:24px}h1{font-size:1.55rem;margin:24px 0 10px}p{color:#c8cede;line-height:1.6;margin:0}.state{margin-top:24px;color:{{if .Success}}#8ee6b1{{else}}#ff9b9b{{end}};font-size:.85rem;font-weight:700;letter-spacing:.08em;text-transform:uppercase}</style><main><div class="mark">N</div><div class="state">{{if .Success}}Authorization complete{{else}}Authorization failed{{end}}</div><h1>{{if .Success}}Dieter is connected{{else}}Dieter could not connect{{end}}</h1><p>{{.Message}}</p></main>`)).Execute(w, map[string]any{"Success": success, "Message": message})
}

func (a *Auth) nativeExchange(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if !a.allow(r) {
		http.Error(w, "too many authentication attempts", http.StatusTooManyRequests)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var request struct{ Code, Verifier string }
	if json.NewDecoder(r.Body).Decode(&request) != nil || request.Code == "" || request.Verifier == "" {
		http.Error(w, "invalid exchange request", http.StatusBadRequest)
		return
	}
	digest := sha256.Sum256([]byte(request.Verifier))
	code, ok, err := a.consumeNativeCode(request.Code, base64.RawURLEncoding.EncodeToString(digest[:]))
	if err != nil || !ok || !a.config.AllowsGitHubUser(code.GitHubID) {
		http.Error(w, "authorization code is invalid or expired", http.StatusBadRequest)
		return
	}
	token, expires, err := a.createSession(code.GitHubID, code.Login)
	if err != nil {
		http.Error(w, "authentication unavailable", http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"accessToken": token, "expiresAt": expires, "login": code.Login})
}

func (a *Auth) nativeRevoke(w http.ResponseWriter, r *http.Request) {
	header := r.Header.Get("Authorization")
	principal, ok := a.AuthenticateBearer(header)
	if !ok {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	digest := a.digest(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(header), "Bearer ")))
	err := a.store.UpdateAuthState(func(state *AuthState) error {
		next := state.Sessions[:0]
		for _, session := range state.Sessions {
			if session.TokenHash != digest || session.GitHubID != principal.GitHubID {
				next = append(next, session)
			}
		}
		state.Sessions = next
		return nil
	})
	if err != nil {
		http.Error(w, "sign out failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Auth) createSession(id int64, login string) (string, time.Time, error) {
	raw, err := randomToken(32)
	if err != nil {
		return "", time.Time{}, err
	}
	now, expires := time.Now().UTC(), time.Now().UTC().Add(a.config.SessionTTL)
	err = a.store.UpdateAuthState(func(state *AuthState) error {
		pruneAuthState(state, now)
		if len(state.Sessions) >= maxAuthRecords {
			return errAuthCapacity
		}
		state.Sessions = append(state.Sessions, Session{TokenHash: a.digest(raw), GitHubID: id, Login: login, CreatedAt: now, ExpiresAt: expires})
		return nil
	})
	return raw, expires, err
}

func (a *Auth) createNativeCode(id int64, login, challenge string) (string, error) {
	raw, err := randomToken(32)
	if err != nil {
		return "", err
	}
	err = a.store.UpdateAuthState(func(state *AuthState) error {
		pruneAuthState(state, time.Now().UTC())
		if len(state.Codes) >= maxAuthRecords {
			return errAuthCapacity
		}
		state.Codes = append(state.Codes, NativeCode{CodeHash: a.digest(raw), Challenge: challenge, GitHubID: id, Login: login, ExpiresAt: time.Now().UTC().Add(2 * time.Minute)})
		return nil
	})
	return raw, err
}

func (a *Auth) consumeNativeCode(raw, challenge string) (NativeCode, bool, error) {
	var found NativeCode
	err := a.store.UpdateAuthState(func(state *AuthState) error {
		pruneAuthState(state, time.Now().UTC())
		next := state.Codes[:0]
		for _, code := range state.Codes {
			if found.CodeHash == "" && hmac.Equal([]byte(code.CodeHash), []byte(a.digest(raw))) && hmac.Equal([]byte(code.Challenge), []byte(challenge)) {
				found = code
			} else {
				next = append(next, code)
			}
		}
		state.Codes = next
		return nil
	})
	return found, found.CodeHash != "", err
}

func pruneAuthState(state *AuthState, now time.Time) {
	sessions := state.Sessions[:0]
	for _, item := range state.Sessions {
		if item.ExpiresAt.After(now) {
			sessions = append(sessions, item)
		}
	}
	state.Sessions = sessions
	codes := state.Codes[:0]
	for _, item := range state.Codes {
		if item.ExpiresAt.After(now) {
			codes = append(codes, item)
		}
	}
	state.Codes = codes
	approvals := state.Approvals[:0]
	for _, item := range state.Approvals {
		if item.ExpiresAt.After(now) {
			approvals = append(approvals, item)
		}
	}
	state.Approvals = approvals
	signIns := state.SignIns[:0]
	for _, item := range state.SignIns {
		if item.ExpiresAt.After(now) {
			signIns = append(signIns, item)
		}
	}
	state.SignIns = signIns
}

func (a *Auth) digest(value string) string {
	mac := hmac.New(sha256.New, a.config.AuthSecret)
	_, _ = mac.Write([]byte(value))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *Auth) callbackURL() string {
	return strings.TrimRight(a.config.PublicURL.String(), "/") + "/auth/github/callback"
}

func (a *Auth) exchange(ctx context.Context, code, verifier string) (string, error) {
	form := url.Values{"client_id": {a.config.GitHubClientID}, "client_secret": {a.config.GitHubSecret}, "code": {code}, "redirect_uri": {a.callbackURL()}, "code_verifier": {verifier}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(a.config.GitHubBaseURL, "/")+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := a.client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	var payload struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&payload)
	if response.StatusCode != http.StatusOK || decodeErr != nil || payload.AccessToken == "" || payload.Error != "" {
		return "", fmt.Errorf("GitHub token exchange rejected (status=%d code=%q decode=%v)", response.StatusCode, payload.Error, decodeErr) //nolint:errorlint // decodeErr is often nil; the rejection is reported as text, not wrapped
	}
	return payload.AccessToken, nil
}

func (a *Auth) githubUser(ctx context.Context, token string) (struct {
	ID    int64
	Login string
}, error) {
	var user struct {
		ID    int64
		Login string
	}
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(a.config.GitHubAPIURL, "/")+"/user", nil)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("User-Agent", "Dieter Gateway")
	response, err := a.client.Do(request)
	if err != nil {
		return user, err
	}
	defer response.Body.Close()
	err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&user)
	if response.StatusCode != http.StatusOK || err != nil || user.ID <= 0 || user.Login == "" {
		return user, fmt.Errorf("GitHub identity lookup rejected")
	}
	return user, nil
}

func (a *Auth) allow(r *http.Request) bool {
	host := clientNetworkKey(gatewayClientAddress(r, a.config.ProxyMode))
	now, cutoff := time.Now(), time.Now().Add(-10*time.Minute)
	a.rateMu.Lock()
	defer a.rateMu.Unlock()
	for peer, attempts := range a.rates {
		if len(attempts) == 0 || !attempts[len(attempts)-1].After(cutoff) {
			delete(a.rates, peer)
		}
	}
	if _, exists := a.rates[host]; !exists && len(a.rates) >= maxAuthRatePeers {
		return false
	}
	recent := a.rates[host][:0]
	for _, attempt := range a.rates[host] {
		if attempt.After(cutoff) {
			recent = append(recent, attempt)
		}
	}
	if len(recent) >= 30 {
		a.rates[host] = recent
		return false
	}
	a.rates[host] = append(recent, now)
	return true
}

func randomToken(size int) (string, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func validPKCEChallenge(value string) bool {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && len(value) == 43 && len(raw) == sha256.Size
}

func secureCookie(name, value string, ttl time.Duration) *http.Cookie {
	cookie := &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
	if ttl < 0 {
		cookie.MaxAge, cookie.Expires = -1, time.Unix(1, 0)
	} else {
		cookie.MaxAge, cookie.Expires = int(ttl.Seconds()), time.Now().UTC().Add(ttl)
	}
	return cookie
}
