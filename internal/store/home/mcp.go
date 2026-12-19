package home

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// An empty directory is an atomic, credential-free quarantine flag.
func (s *Dir) SetMCPBlocked(path string, blocked bool) error {
	if filepath.Dir(path) != filepath.Join(s.RuntimeDir(), "mcp") {
		return errors.New("invalid MCP marker")
	}
	unlock, err := s.BeginWriteLock()
	if err != nil {
		return err
	}
	defer unlock()
	if blocked {
		return os.MkdirAll(path, 0700)
	}
	err = os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// ClaimMCPOperation precedes dispatch. Even a crash or an ambiguous MCP
// response leaves the claim in place. Never persist arguments or results.
func (s *Dir) ClaimMCPOperation(card, operation string) error {
	unlock, err := s.BeginWriteLock()
	if err != nil {
		return err
	}
	defer unlock()
	dir := filepath.Join(s.Root, "mcp-operations")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	key := sha256.Sum256([]byte(card + "\x00" + operation))
	return os.Mkdir(filepath.Join(dir, fmt.Sprintf("%x", key)), 0700)
}
