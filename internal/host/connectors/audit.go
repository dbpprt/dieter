package connectors

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The audit log records every connector call this machine served, one JSON
// object per line in DIETER_HOME/connectors/audit.ndjson. It rotates once
// at maxAuditBytes, keeping one previous file.

const (
	maxAuditBytes   = 4 << 20
	maxAuditArgs    = 512
	DefaultLogLimit = 50
	MaxLogLimit     = 500
)

// Entry is one audited call.
type Entry struct {
	At             time.Time `json:"at"`
	ConnectorID    string    `json:"connector"`
	ClientHost     string    `json:"client,omitempty"`
	Args           []string  `json:"args"`
	ExitCode       int       `json:"exitCode"`
	DurationMillis int64     `json:"durationMillis"`
	OutputBytes    int64     `json:"outputBytes"`
	TimedOut       bool      `json:"timedOut,omitempty"`
}

// Audit appends and reads the audit log.
type Audit struct {
	path string
	mu   sync.Mutex
}

// NewAudit returns the audit log of DIETER_HOME root.
func NewAudit(root string) *Audit {
	return &Audit{path: filepath.Join(root, "connectors", "audit.ndjson")}
}

// Append records entry. Arguments are shortened so the log stays readable.
func (a *Audit) Append(entry Entry) error {
	entry.Args = shortenArgs(entry.Args)
	raw, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(a.path), 0o700); err != nil {
		return err
	}
	if info, err := os.Stat(a.path); err == nil && info.Size() > maxAuditBytes {
		if err := os.Rename(a.path, a.path+".1"); err != nil {
			return err
		}
	}
	file, err := os.OpenFile(a.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(raw, '\n'))
	return errors.Join(err, file.Close())
}

// List returns up to limit entries, newest first, optionally of one grant.
func (a *Audit) List(connectorID string, limit int) ([]Entry, error) {
	if limit <= 0 {
		limit = DefaultLogLimit
	}
	limit = min(limit, MaxLogLimit)
	a.mu.Lock()
	defer a.mu.Unlock()
	var entries []Entry
	for _, path := range []string{a.path + ".1", a.path} {
		file, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 64<<10), 1<<20)
		for scanner.Scan() {
			var entry Entry
			if json.Unmarshal(scanner.Bytes(), &entry) != nil {
				continue
			}
			if connectorID == "" || entry.ConnectorID == connectorID {
				entries = append(entries, entry)
			}
		}
		err = scanner.Err()
		_ = file.Close()
		if err != nil {
			return nil, err
		}
	}
	result := make([]Entry, 0, min(limit, len(entries)))
	for index := len(entries) - 1; index >= 0 && len(result) < limit; index-- {
		result = append(result, entries[index])
	}
	return result, nil
}

func shortenArgs(args []string) []string {
	result, used := make([]string, 0, len(args)), 0
	for _, arg := range args {
		if used >= maxAuditArgs {
			result = append(result, "…")
			break
		}
		if room := maxAuditArgs - used; len(arg) > room {
			arg = strings.ToValidUTF8(arg[:room], "") + "…"
		}
		used += len(arg)
		result = append(result, arg)
	}
	return result
}
