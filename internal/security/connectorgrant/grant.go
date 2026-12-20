// Package connectorgrant signs and verifies connector grants: the statement a
// trusted daemon signs when a person approves an AI app (an MCP client) for
// their account. The gateway stores the statement and forwards it with every
// connector call, so each daemon checks the approval itself, against the
// device roster it pinned, without waiting for replication.
package connectorgrant

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Version is the statement format.
const Version = 1

// domain separates grant signatures from every other use of a daemon key.
const domain = "dieter-connector-grant-v1\n"

// Headers that carry a grant from the gateway to the daemon serving a call.
const (
	StatementHeader = "X-Dieter-Connector-Grant"
	SignatureHeader = "X-Dieter-Connector-Signature"
	// RefusedHeader marks a daemon's 403 for a grant it does not accept,
	// before anything ran; the gateway may then try another machine.
	RefusedHeader = "X-Dieter-Connector-Refused"
)

const maxStatementBytes = 4 << 10

// Statement is what an approving daemon signs.
type Statement struct {
	Version int `json:"v"`
	// Grant is the gateway's ID for the approved request and its grant.
	Grant string `json:"grant"`
	// Gateway is the identity origin of the gateway the account belongs to.
	Gateway string `json:"gateway"`
	// Client is the OAuth client ID (a client metadata document URL).
	Client string `json:"client"`
	// Approver is the gateway daemon ID of the machine that approved.
	Approver string `json:"approver"`
	// Created is the approval time in Unix seconds.
	Created int64 `json:"created"`
}

// Validate checks that a statement is complete.
func (s Statement) Validate() error {
	switch {
	case s.Version != Version:
		return fmt.Errorf("connector grant version %d is not supported", s.Version)
	case s.Grant == "" || len(s.Grant) > 128:
		return errors.New("connector grant ID is invalid")
	case s.Gateway == "" || s.Client == "" || s.Approver == "":
		return errors.New("connector grant is incomplete")
	case s.Created <= 0:
		return errors.New("connector grant time is invalid")
	}
	return nil
}

// Sign encodes statement and signs it with an approving daemon's key.
func Sign(private ed25519.PrivateKey, statement Statement) (encoded, signature []byte, err error) {
	if err := statement.Validate(); err != nil {
		return nil, nil, err
	}
	if len(private) != ed25519.PrivateKeySize {
		return nil, nil, errors.New("connector grant signing key is invalid")
	}
	encoded, err = json.Marshal(statement)
	if err != nil {
		return nil, nil, err
	}
	return encoded, ed25519.Sign(private, message(encoded)), nil
}

// Verify checks signature over encoded with the approver's public key and
// returns the statement.
func Verify(public ed25519.PublicKey, encoded, signature []byte) (Statement, error) {
	statement, err := Parse(encoded)
	if err != nil {
		return Statement{}, err
	}
	if len(public) != ed25519.PublicKeySize || !ed25519.Verify(public, message(encoded), signature) {
		return Statement{}, errors.New("connector grant signature is invalid")
	}
	return statement, nil
}

// Parse decodes a statement without checking its signature.
func Parse(encoded []byte) (Statement, error) {
	if len(encoded) == 0 || len(encoded) > maxStatementBytes {
		return Statement{}, errors.New("connector grant is missing or too large")
	}
	var statement Statement
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&statement); err != nil {
		return Statement{}, fmt.Errorf("connector grant is malformed: %w", err)
	}
	return statement, statement.Validate()
}

// CreatedAt returns the approval time.
func (s Statement) CreatedAt() time.Time { return time.Unix(s.Created, 0).UTC() }

func message(encoded []byte) []byte {
	return append([]byte(domain), encoded...)
}

// EncodeHeader encodes a statement or signature for an HTTP header.
func EncodeHeader(value []byte) string { return base64.RawURLEncoding.EncodeToString(value) }

// DecodeHeader decodes a header written by EncodeHeader.
func DecodeHeader(value string) ([]byte, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, errors.New("connector grant header is missing")
	}
	return base64.RawURLEncoding.DecodeString(value)
}
