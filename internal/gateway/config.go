package gateway

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dbpprt/dieter/internal/platform/buildinfo"
	"github.com/dbpprt/dieter/internal/platform/version"
)

type Config struct {
	APNSKeyFile          string
	APNSKeyBase64        string
	APNSKeyID            string
	APNSTeamID           string
	APNSTopic            string
	Root                 string
	Address              string
	PublicURL            *url.URL
	IssuerURL            *url.URL
	GitHubClientID       string
	GitHubSecret         string
	AllowedUserIDs       map[int64]struct{}
	AuthSecret           []byte
	SessionTTL           time.Duration
	NativeRedirects      map[string]struct{}
	GitHubBaseURL        string
	GitHubAPIURL         string
	TLSCertFile          string
	TLSKeyFile           string
	DevInsecure          bool
	ProxyMode            bool
	RTCSTUNURLs          []string
	RTCTURNURLs          []string
	RTCTURNSecret        []byte
	RTCTTL               time.Duration
	MinimumClientVersion string
	MinimumDaemonVersion string
	// MCP connectors (DIETER_MCP_*): the OAuth authorization server, its
	// metadata and the /mcp endpoint exist only when MCPEnabled is set.
	MCPEnabled bool
	// MCPClientHosts are the hosts whose client metadata documents (OAuth
	// client_id URLs) may connect.
	MCPClientHosts map[string]struct{}
	// MCPRefreshTTL bounds how long a connector refresh token may go unused.
	MCPRefreshTTL time.Duration
	// MCPAllowedOrigins are browser origins allowed to call /mcp: the
	// https origin of every client host plus DIETER_MCP_ALLOWED_ORIGINS.
	// Requests without an Origin header (AI app servers) are always allowed.
	MCPAllowedOrigins map[string]struct{}
}

// ConfigFromEnv parses the gateway configuration from DIETER_* variables in
// environment (see config.Environ) for the state directory root.
func ConfigFromEnv(environment map[string]string, root string) (Config, error) {
	var err error
	getenv := func(key string) string { return environment[key] }
	envOr := func(key, fallback string) string {
		if value := strings.TrimSpace(environment[key]); value != "" {
			return value
		}
		return fallback
	}
	config := Config{
		APNSKeyFile:   strings.TrimSpace(getenv("DIETER_APNS_KEY_FILE")),
		APNSKeyBase64: strings.TrimSpace(getenv("DIETER_APNS_KEY_BASE64")),
		APNSKeyID:     strings.TrimSpace(getenv("DIETER_APNS_KEY_ID")),
		APNSTeamID:    strings.TrimSpace(getenv("DIETER_APNS_TEAM_ID")),
		APNSTopic:     buildinfo.BundlePrefix + ".ios",
		Root:          root, Address: envOr("DIETER_GATEWAY_ADDR", "127.0.0.1:4243"), SessionTTL: 30 * 24 * time.Hour,
		GitHubBaseURL: envOr("DIETER_GITHUB_BASE_URL", "https://github.com"), GitHubAPIURL: envOr("DIETER_GITHUB_API_URL", "https://api.github.com"),
		TLSCertFile: strings.TrimSpace(getenv("DIETER_GATEWAY_TLS_CERT")), TLSKeyFile: strings.TrimSpace(getenv("DIETER_GATEWAY_TLS_KEY")),
		DevInsecure: getenv("DIETER_GATEWAY_DEV_INSECURE") == "1", ProxyMode: getenv("DIETER_GATEWAY_PROXY_MODE") == "1", NativeRedirects: map[string]struct{}{}, RTCTTL: 5 * time.Minute,
		MinimumClientVersion: strings.TrimSpace(getenv("DIETER_MINIMUM_CLIENT_VERSION")),
		MinimumDaemonVersion: strings.TrimSpace(getenv("DIETER_MINIMUM_DAEMON_VERSION")),
	}
	if config.APNSKeyFile != "" || config.APNSKeyBase64 != "" || config.APNSKeyID != "" || config.APNSTeamID != "" {
		if (config.APNSKeyFile == "" && config.APNSKeyBase64 == "") || (config.APNSKeyFile != "" && config.APNSKeyBase64 != "") || config.APNSKeyID == "" || config.APNSTeamID == "" || len(config.APNSKeyBase64) > 8192 {
			return config, errors.New("APNs requires exactly one of DIETER_APNS_KEY_FILE or DIETER_APNS_KEY_BASE64, with DIETER_APNS_KEY_ID and DIETER_APNS_TEAM_ID")
		}
	}
	if config.MinimumClientVersion == "" {
		if !config.DevInsecure {
			return config, errors.New("DIETER_MINIMUM_CLIENT_VERSION is required outside disposable development gateways")
		}
		config.MinimumClientVersion = version.DevelopmentMinimum
	}
	if config.MinimumDaemonVersion == "" {
		if !config.DevInsecure {
			return config, errors.New("DIETER_MINIMUM_DAEMON_VERSION is required outside disposable development gateways")
		}
		config.MinimumDaemonVersion = version.DevelopmentMinimum
	}
	if config.MinimumClientVersion, err = version.Normalize(config.MinimumClientVersion); err != nil {
		return config, errors.New("DIETER_MINIMUM_CLIENT_VERSION must be a semantic version")
	}
	if config.MinimumDaemonVersion, err = version.Normalize(config.MinimumDaemonVersion); err != nil {
		return config, errors.New("DIETER_MINIMUM_DAEMON_VERSION must be a semantic version")
	}
	publicURL, err := url.Parse(strings.TrimSpace(getenv("DIETER_PUBLIC_URL")))
	if err != nil || publicURL.Host == "" || publicURL.User != nil || publicURL.Path != "" || publicURL.RawQuery != "" || publicURL.Fragment != "" || (!config.DevInsecure && publicURL.Scheme != "https") || (config.DevInsecure && publicURL.Scheme != "http" && publicURL.Scheme != "https") {
		return config, errors.New("DIETER_PUBLIC_URL must be an HTTPS origin without a path, query, or fragment")
	}
	config.PublicURL = publicURL
	if raw := strings.TrimSpace(getenv("DIETER_GATEWAY_ISSUER")); raw != "" {
		issuer, e := url.Parse(raw)
		if e != nil || issuer.Host == "" || issuer.User != nil || issuer.Path != "" || issuer.RawQuery != "" || issuer.Fragment != "" || issuer.Scheme != "https" {
			return config, errors.New("DIETER_GATEWAY_ISSUER must be an HTTPS origin")
		}
		config.IssuerURL = issuer
	}
	for name, value := range map[string]string{"DIETER_GITHUB_BASE_URL": config.GitHubBaseURL, "DIETER_GITHUB_API_URL": config.GitHubAPIURL} {
		parsed, parseErr := url.Parse(value)
		if parseErr != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Scheme != "https" && !(config.DevInsecure && parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname())) {
			return config, fmt.Errorf("%s must be an HTTPS URL (HTTP is allowed only for development loopback servers)", name)
		}
	}
	config.GitHubClientID = strings.TrimSpace(getenv("DIETER_GITHUB_CLIENT_ID"))
	config.GitHubSecret = strings.TrimSpace(getenv("DIETER_GITHUB_CLIENT_SECRET"))
	if config.GitHubClientID == "" || config.GitHubSecret == "" {
		return config, errors.New("DIETER_GITHUB_CLIENT_ID and DIETER_GITHUB_CLIENT_SECRET are required")
	}
	config.AllowedUserIDs = map[int64]struct{}{}
	if allowedUserIDs := strings.TrimSpace(getenv("DIETER_GITHUB_ALLOWED_USER_IDS")); allowedUserIDs != "" {
		for _, value := range strings.Split(allowedUserIDs, ",") {
			if _, err := addAllowedUserID(config.AllowedUserIDs, strings.TrimSpace(value)); err != nil {
				return config, errors.New("DIETER_GITHUB_ALLOWED_USER_IDS must be a comma-separated list of positive numeric GitHub IDs")
			}
		}
	}
	if len(config.AllowedUserIDs) == 0 {
		return config, errors.New("DIETER_GITHUB_ALLOWED_USER_IDS must contain at least one positive numeric GitHub ID")
	}
	config.AuthSecret, err = hex.DecodeString(strings.TrimSpace(getenv("DIETER_AUTH_SECRET")))
	if err != nil || len(config.AuthSecret) < 32 {
		return config, errors.New("DIETER_AUTH_SECRET must contain at least 32 random bytes encoded as hexadecimal")
	}
	if raw := strings.TrimSpace(getenv("DIETER_NATIVE_SESSION_TTL")); raw != "" {
		config.SessionTTL, err = time.ParseDuration(raw)
		if err != nil || config.SessionTTL < time.Hour || config.SessionTTL > 90*24*time.Hour {
			return config, errors.New("DIETER_NATIVE_SESSION_TTL must be between 1h and 2160h")
		}
	}
	for _, value := range strings.Split(getenv("DIETER_NATIVE_REDIRECT_URIS"), ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		parsed, parseErr := url.Parse(value)
		if parseErr != nil || parsed.Scheme == "" || !parsed.IsAbs() || parsed.Fragment != "" {
			return config, fmt.Errorf("invalid DIETER_NATIVE_REDIRECT_URIS entry %q", value)
		}
		config.NativeRedirects[value] = struct{}{}
	}
	config.RTCSTUNURLs, err = rtcURLs(getenv("DIETER_RTC_STUN_URLS"), "stun:", "stuns:")
	if err != nil {
		return config, err
	}
	config.RTCTURNURLs, err = rtcURLs(getenv("DIETER_RTC_TURN_URLS"), "turn:", "turns:")
	if err != nil {
		return config, err
	}
	if raw := strings.TrimSpace(getenv("DIETER_RTC_TTL")); raw != "" {
		config.RTCTTL, err = time.ParseDuration(raw)
		if err != nil || config.RTCTTL < time.Minute || config.RTCTTL > 10*time.Minute {
			return config, errors.New("DIETER_RTC_TTL must be between 1m and 10m")
		}
	}
	if raw := strings.TrimSpace(getenv("DIETER_RTC_TURN_SECRET")); raw != "" {
		config.RTCTURNSecret, err = hex.DecodeString(raw)
		if err != nil || len(config.RTCTURNSecret) < 32 {
			return config, errors.New("DIETER_RTC_TURN_SECRET must contain at least 32 random bytes encoded as hexadecimal")
		}
	}
	if len(config.RTCTURNURLs) > 0 && len(config.RTCTURNSecret) == 0 {
		return config, errors.New("DIETER_RTC_TURN_SECRET is required when DIETER_RTC_TURN_URLS is configured")
	}
	if config.TLSCertFile == "" || config.TLSKeyFile == "" {
		if !config.DevInsecure && !config.ProxyMode {
			return config, errors.New("DIETER_GATEWAY_TLS_CERT and DIETER_GATEWAY_TLS_KEY are required")
		}
	}
	if config.DevInsecure || config.ProxyMode {
		host, _, splitErr := net.SplitHostPort(config.Address)
		if splitErr != nil || !isLoopbackHost(host) {
			return config, errors.New("plaintext gateway modes are allowed only on a loopback address")
		}
	}
	if config.ProxyMode && config.DevInsecure {
		return config, errors.New("DIETER_GATEWAY_PROXY_MODE and DIETER_GATEWAY_DEV_INSECURE are mutually exclusive")
	}
	if err := parseMCPConfig(&config, getenv); err != nil {
		return config, err
	}
	return config, nil
}

// defaultMCPClientHosts are the AI apps that connect through client metadata
// documents: Claude (claude.ai) and ChatGPT (chatgpt.com).
const defaultMCPClientHosts = "claude.ai,chatgpt.com"

func parseMCPConfig(config *Config, getenv func(string) string) error {
	config.MCPEnabled = strings.TrimSpace(getenv("DIETER_MCP_ENABLED")) == "1"
	config.MCPClientHosts, config.MCPAllowedOrigins, config.MCPRefreshTTL = map[string]struct{}{}, map[string]struct{}{}, 30*24*time.Hour
	hosts := strings.TrimSpace(getenv("DIETER_MCP_CLIENT_HOSTS"))
	if hosts == "" {
		hosts = defaultMCPClientHosts
	}
	for _, host := range strings.Split(hosts, ",") {
		host = strings.ToLower(strings.TrimSpace(host))
		if host == "" {
			continue
		}
		if strings.ContainsAny(host, "/:@?#") && !(config.DevInsecure && isLoopbackHostPort(host)) {
			return fmt.Errorf("invalid DIETER_MCP_CLIENT_HOSTS entry %q: use a host name", host)
		}
		config.MCPClientHosts[host] = struct{}{}
		if !strings.Contains(host, ":") {
			// The apps' own web origins may call /mcp from a browser.
			config.MCPAllowedOrigins["https://"+host] = struct{}{}
		}
	}
	if raw := strings.TrimSpace(getenv("DIETER_MCP_REFRESH_TTL")); raw != "" {
		ttl, err := time.ParseDuration(raw)
		if err != nil || ttl < time.Hour || ttl > 90*24*time.Hour {
			return errors.New("DIETER_MCP_REFRESH_TTL must be between 1h and 2160h")
		}
		config.MCPRefreshTTL = ttl
	}
	for _, origin := range strings.Split(getenv("DIETER_MCP_ALLOWED_ORIGINS"), ",") {
		origin = strings.TrimSpace(origin)
		if origin == "" {
			continue
		}
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.Path != "" || parsed.RawQuery != "" {
			return fmt.Errorf("invalid DIETER_MCP_ALLOWED_ORIGINS entry %q", origin)
		}
		config.MCPAllowedOrigins[origin] = struct{}{}
	}
	return nil
}

// isLoopbackHostPort accepts "127.0.0.1:port" style hosts, which disposable
// development gateways allow for local client metadata documents.
func isLoopbackHostPort(value string) bool {
	host, _, err := net.SplitHostPort(value)
	return err == nil && isLoopbackHost(host)
}

// MCPResource is the canonical URL of the connector MCP endpoint, the OAuth
// resource every connector token is bound to.
func (c Config) MCPResource() string {
	return strings.TrimRight(c.PublicURL.String(), "/") + "/mcp"
}

// OAuthIssuer is the authorization server's issuer: the dialable public
// origin (IdentityOrigin is a trust namespace and never dialed).
func (c Config) OAuthIssuer() string {
	return strings.TrimRight(c.PublicURL.String(), "/")
}

func isLoopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func addAllowedUserID(allowed map[int64]struct{}, value string) (int64, error) {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("GitHub user ID must be positive")
	}
	allowed[id] = struct{}{}
	return id, nil
}

func (c Config) AllowsGitHubUser(id int64) bool {
	_, ok := c.AllowedUserIDs[id]
	return id > 0 && ok
}

func rtcURLs(raw string, prefixes ...string) ([]string, error) {
	var result []string
	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		valid := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(strings.ToLower(value), prefix) {
				valid = true
				break
			}
		}
		if !valid {
			return nil, fmt.Errorf("invalid RTC URL %q", value)
		}
		result = append(result, value)
	}
	return result, nil
}

// IdentityOrigin is the immutable trust/account namespace, never a dial target.
func (c Config) IdentityOrigin() string {
	if c.IssuerURL != nil {
		return c.IssuerURL.String()
	}
	return c.PublicURL.String()
}
