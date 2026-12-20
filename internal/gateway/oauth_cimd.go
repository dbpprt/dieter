package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Connector clients identify themselves with a client metadata document
// (CIMD): their client_id is an HTTPS URL that serves their name and
// redirect URIs. Only documents on the configured hosts (Claude, ChatGPT)
// are fetched, so the gateway never requests arbitrary URLs.

const (
	maxClientMetadataBytes   = 64 << 10
	clientMetadataTimeout    = 5 * time.Second
	clientMetadataCacheTTL   = time.Hour
	maxClientMetadataEntries = 64
	maxClientNameRunes       = 80
)

// clientMetadata is what the gateway uses from a client metadata document.
type clientMetadata struct {
	ClientID     string   `json:"client_id"`
	ClientName   string   `json:"client_name"`
	RedirectURIs []string `json:"redirect_uris"`
}

type clientMetadataEntry struct {
	metadata clientMetadata
	expires  time.Time
}

type clientMetadataCache struct {
	mu      sync.Mutex
	entries map[string]clientMetadataEntry
}

// clientHost is the host of a client_id URL, which names the AI app in
// approvals and lists.
func clientHost(clientID string) string {
	parsed, err := url.Parse(clientID)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Host)
}

// allowedClientID checks a client_id URL before anything fetches it.
func (a *Auth) allowedClientID(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || len(raw) > 512 || parsed.User != nil || parsed.Fragment != "" || parsed.RawQuery != "" || parsed.Path == "" || parsed.Path == "/" {
		return errors.New("client_id must be the URL of a client metadata document")
	}
	host := strings.ToLower(parsed.Host)
	if _, ok := a.config.MCPClientHosts[host]; !ok {
		return fmt.Errorf("the app at %s is not allowed to connect to this gateway", host)
	}
	if parsed.Scheme != "https" && !(a.config.DevInsecure && parsed.Scheme == "http" && isLoopbackHostPort(host)) {
		return errors.New("client_id must use https")
	}
	return nil
}

// clientMetadata returns the verified metadata document for clientID.
func (a *Auth) clientMetadata(ctx context.Context, clientID string) (clientMetadata, error) {
	if err := a.allowedClientID(clientID); err != nil {
		return clientMetadata{}, err
	}
	now := time.Now()
	a.cimd.mu.Lock()
	if entry, ok := a.cimd.entries[clientID]; ok && entry.expires.After(now) {
		a.cimd.mu.Unlock()
		return entry.metadata, nil
	}
	a.cimd.mu.Unlock()
	metadata, err := a.fetchClientMetadata(ctx, clientID)
	if err != nil {
		return clientMetadata{}, err
	}
	a.cimd.mu.Lock()
	defer a.cimd.mu.Unlock()
	if a.cimd.entries == nil {
		a.cimd.entries = map[string]clientMetadataEntry{}
	}
	// The host allowlist keeps the cache small; evict anything when full.
	for key := range a.cimd.entries {
		if len(a.cimd.entries) < maxClientMetadataEntries {
			break
		}
		delete(a.cimd.entries, key)
	}
	a.cimd.entries[clientID] = clientMetadataEntry{metadata: metadata, expires: now.Add(clientMetadataCacheTTL)}
	return metadata, nil
}

func (a *Auth) fetchClientMetadata(ctx context.Context, clientID string) (clientMetadata, error) {
	ctx, cancel := context.WithTimeout(ctx, clientMetadataTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, clientID, nil)
	if err != nil {
		return clientMetadata{}, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "Dieter Gateway")
	response, err := a.metadataClient.Do(request)
	if err != nil {
		return clientMetadata{}, fmt.Errorf("the app's client metadata could not be fetched: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return clientMetadata{}, fmt.Errorf("the app's client metadata returned HTTP %d", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxClientMetadataBytes+1))
	if err != nil || len(raw) > maxClientMetadataBytes {
		return clientMetadata{}, errors.New("the app's client metadata is too large")
	}
	var metadata clientMetadata
	if err := json.Unmarshal(raw, &metadata); err != nil {
		return clientMetadata{}, errors.New("the app's client metadata is malformed")
	}
	if metadata.ClientID != clientID {
		return clientMetadata{}, errors.New("the app's client metadata names a different client_id")
	}
	if len(metadata.RedirectURIs) == 0 || len(metadata.RedirectURIs) > 32 {
		return clientMetadata{}, errors.New("the app's client metadata has no usable redirect URIs")
	}
	metadata.ClientName = boundedClientName(metadata.ClientName, clientHost(clientID))
	return metadata, nil
}

// redirectAllowed requires an exact match with a registered redirect URI on
// HTTPS (or loopback HTTP on development gateways).
func (a *Auth) redirectAllowed(metadata clientMetadata, redirect string) bool {
	parsed, err := url.Parse(redirect)
	if err != nil || parsed.Fragment != "" || parsed.User != nil {
		return false
	}
	if parsed.Scheme != "https" && !(a.config.DevInsecure && parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname())) {
		return false
	}
	for _, registered := range metadata.RedirectURIs {
		if registered == redirect {
			return true
		}
	}
	return false
}

func boundedClientName(name, fallback string) string {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		return fallback
	}
	if runes := []rune(name); len(runes) > maxClientNameRunes {
		name = string(runes[:maxClientNameRunes])
	}
	return name
}
