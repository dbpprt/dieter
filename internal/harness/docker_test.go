package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestDockerHostFollowsDockerHostThenContextThenDefaultSocket(t *testing.T) {
	config := t.TempDir()
	env := func(values ...string) Environment {
		return Environment{Variables: append([]string{"HOME=" + t.TempDir()}, values...)}
	}
	if host, err := dockerHost(env("DOCKER_HOST=tcp://10.0.0.5:2375", "DOCKER_CONFIG="+config)); err != nil || host != "tcp://10.0.0.5:2375" {
		t.Fatalf("DOCKER_HOST: %q %v", host, err)
	}
	if host, err := dockerHost(env()); err != nil || host != "unix:///var/run/docker.sock" {
		t.Fatalf("no configuration: %q %v", host, err)
	}
	if err := os.WriteFile(filepath.Join(config, "config.json"), []byte(`{"currentContext":"colima-strix"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dockerHost(env("DOCKER_CONFIG=" + config)); err == nil {
		t.Fatal("a missing context resolved")
	}
	digest := sha256.Sum256([]byte("colima-strix"))
	meta := filepath.Join(config, "contexts", "meta", hex.EncodeToString(digest[:]))
	if err := os.MkdirAll(meta, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(meta, "meta.json"), []byte(`{"Name":"colima-strix","Endpoints":{"docker":{"Host":"unix:///Users/op/.colima/strix/docker.sock"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if host, err := dockerHost(env("DOCKER_CONFIG=" + config)); err != nil || host != "unix:///Users/op/.colima/strix/docker.sock" {
		t.Fatalf("context: %q %v", host, err)
	}
	if host, err := dockerHost(env("DOCKER_CONFIG="+config, "DOCKER_CONTEXT=default")); err != nil || host != "unix:///var/run/docker.sock" {
		t.Fatalf("DOCKER_CONTEXT=default: %q %v", host, err)
	}
}

func TestDockerPingAnswersOnlyWhenTheDaemonDoes(t *testing.T) {
	socket := filepath.Join(shortTempDir(t), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_ping" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("OK"))
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Close() })
	if err := pingDockerEndpoint(t.Context(), Environment{Variables: []string{"DOCKER_HOST=unix://" + socket}}); err != nil {
		t.Fatalf("ping: %v", err)
	}
	if err := pingDockerEndpoint(t.Context(), Environment{Variables: []string{"DOCKER_HOST=unix://" + socket + ".missing"}}); err == nil {
		t.Fatal("a missing socket answered")
	}
	if err := pingDockerEndpoint(t.Context(), Environment{Variables: []string{"DOCKER_HOST=ssh://op@box"}}); err != nil {
		t.Fatalf("ssh endpoints cannot be checked and count as reachable: %v", err)
	}
}

func TestStrixNoticeSaysDockerIsNotRunningAndClearsOnceItIs(t *testing.T) {
	catalog := StaticCatalog(false)
	running := false
	pings := 0
	catalog.pingDocker = func(context.Context) error {
		pings++
		if running {
			return nil
		}
		return errors.New("connection refused")
	}
	notice := func() string {
		for _, adapter := range catalog.withNotices(t.Context(), catalog.Adapters()) {
			if adapter.ID == "strix" {
				return adapter.Notice
			}
			if adapter.Notice != "" {
				t.Errorf("%s has a notice: %q", adapter.ID, adapter.Notice)
			}
		}
		t.Fatal("no strix harness")
		return ""
	}
	if got := notice(); got != strixDockerNotice {
		t.Fatalf("notice=%q", got)
	}
	running = true
	if got := notice(); got != strixDockerNotice || pings != 1 {
		t.Fatalf("a fresh check is reused: notice=%q pings=%d", got, pings)
	}
	catalog.noticeChecked = catalog.noticeChecked.Add(-dockerNoticeTTL)
	if got := notice(); got != "" || pings != 2 {
		t.Fatalf("after Docker started: notice=%q pings=%d", got, pings)
	}
}

func TestACancelledRequestDoesNotReportDockerAsStopped(t *testing.T) {
	catalog := StaticCatalog(false)
	catalog.pingDocker = func(ctx context.Context) error { return ctx.Err() }
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if got := catalog.strixNotice(cancelled); got != "" {
		t.Fatalf("cancelled request: notice=%q", got)
	}
	if got := catalog.strixNotice(t.Context()); got != "" || catalog.noticeChecked.IsZero() {
		t.Fatalf("next request: notice=%q checked=%v", got, catalog.noticeChecked)
	}
}

// shortTempDir keeps unix socket paths under the 104-byte macOS limit.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "dkr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}
