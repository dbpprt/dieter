package fsx

import (
	"crypto/sha256"
	"encoding/hex"
)

// Revision identifies a file's content: the hex SHA-256 that file documents,
// saves and presentations compare.
func Revision(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}
