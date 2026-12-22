package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// dockerNoticeTTL is how long one Docker check answers for: forms
	// recheck while they show a notice, so a started Docker clears it soon.
	dockerNoticeTTL   = 10 * time.Second
	dockerPingTimeout = 3 * time.Second
	strixDockerNotice = "Docker isn't running on this machine. Strix runs its scans in a Docker sandbox: start Docker first."
)

// CheckReadiness makes a static catalog's Refresh check readiness as a
// daemon's does (Docker for Strix), for fixtures that run real turns.
func (c *Catalog) CheckReadiness() { c.readiness = true }

// withNotices sets Notice on the adapters that cannot run here now: Strix
// while Docker does not answer.
func (c *Catalog) withNotices(ctx context.Context, adapters []Adapter) []Adapter {
	for index := range adapters {
		if adapters[index].Runtime == strixRuntime {
			adapters[index].Notice = c.strixNotice(ctx)
		}
	}
	return adapters
}

func (c *Catalog) strixNotice(ctx context.Context) string {
	c.noticeMu.Lock()
	defer c.noticeMu.Unlock()
	if !c.noticeChecked.IsZero() && time.Since(c.noticeChecked) < dockerNoticeTTL {
		return c.dockerNotice
	}
	err := c.pingDocker(ctx)
	if ctx.Err() != nil {
		return c.dockerNotice // The caller left; that says nothing about Docker.
	}
	c.dockerNotice = ""
	if err != nil {
		c.dockerNotice = strixDockerNotice
	}
	c.noticeChecked = time.Now()
	return c.dockerNotice
}

// pingDockerEndpoint calls the Docker API's /_ping where Strix would reach
// it: DOCKER_HOST, else the Docker CLI's current context, else the default
// socket. Endpoints it cannot check (ssh://) count as reachable.
func pingDockerEndpoint(ctx context.Context, env Environment) error {
	host, err := dockerHost(env)
	if err != nil {
		return err
	}
	endpoint, err := url.Parse(host)
	if err != nil {
		return fmt.Errorf("parse Docker host %q: %w", host, err)
	}
	var dial func(context.Context, string, string) (net.Conn, error)
	switch endpoint.Scheme {
	case "unix":
		dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", endpoint.Path)
		}
	case "tcp":
		if env.Value("DOCKER_TLS_VERIFY") != "" {
			// A TLS daemon needs its client certificates; reaching the port is enough.
			conn, err := (&net.Dialer{Timeout: dockerPingTimeout}).DialContext(ctx, "tcp", endpoint.Host)
			if err == nil {
				conn.Close()
			}
			return err
		}
		dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", endpoint.Host)
		}
	default:
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, dockerPingTimeout)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/_ping", nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("docker ping: %s", response.Status)
	}
	return nil
}

// dockerHost resolves the Docker endpoint the way the Docker CLI and
// Strix's Docker SDK do.
func dockerHost(env Environment) (string, error) {
	if host := strings.TrimSpace(env.Value("DOCKER_HOST")); host != "" {
		return host, nil
	}
	dir := dockerConfigDir(env)
	name := strings.TrimSpace(env.Value("DOCKER_CONTEXT"))
	if name == "" && dir != "" {
		var config struct {
			CurrentContext string `json:"currentContext"`
		}
		if data, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
			_ = json.Unmarshal(data, &config)
		}
		name = strings.TrimSpace(config.CurrentContext)
	}
	if name == "" || name == "default" {
		return "unix:///var/run/docker.sock", nil
	}
	digest := sha256.Sum256([]byte(name))
	data, err := os.ReadFile(filepath.Join(dir, "contexts", "meta", hex.EncodeToString(digest[:]), "meta.json"))
	if err != nil {
		return "", fmt.Errorf("read Docker context %q: %w", name, err)
	}
	var meta struct {
		Endpoints map[string]struct {
			Host string `json:"Host"`
		} `json:"Endpoints"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return "", fmt.Errorf("read Docker context %q: %w", name, err)
	}
	host := strings.TrimSpace(meta.Endpoints["docker"].Host)
	if host == "" {
		return "", fmt.Errorf("docker context %q has no Docker endpoint", name)
	}
	return host, nil
}

// dockerConfigDir is DOCKER_CONFIG, else ~/.docker.
func dockerConfigDir(env Environment) string {
	if dir := strings.TrimSpace(env.Value("DOCKER_CONFIG")); dir != "" {
		return dir
	}
	home := strings.TrimSpace(env.Value("HOME"))
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".docker")
}
