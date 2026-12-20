package connectorgrant

import (
	"bytes"
	"crypto/ed25519"
	"strings"
	"testing"
	"time"
)

func testStatement() Statement {
	return Statement{Version: Version, Grant: "conn_1", Gateway: "https://gateway.example", Client: "https://claude.ai/oauth/mcp-oauth-client-metadata", Approver: "dmn_1", Created: time.Now().Unix()}
}

func TestSignVerifyRoundTrip(t *testing.T) {
	t.Parallel()
	public, private, _ := ed25519.GenerateKey(nil)
	encoded, signature, err := Sign(private, testStatement())
	if err != nil {
		t.Fatal(err)
	}
	statement, err := Verify(public, encoded, signature)
	if err != nil || statement != testStatement() {
		t.Fatalf("verify: %v %+v", err, statement)
	}
	header, err := DecodeHeader(EncodeHeader(encoded))
	if err != nil || !bytes.Equal(header, encoded) {
		t.Fatalf("header round trip: %v", err)
	}
}

func TestVerifyRefusesForgeries(t *testing.T) {
	t.Parallel()
	public, private, _ := ed25519.GenerateKey(nil)
	otherPublic, _, _ := ed25519.GenerateKey(nil)
	encoded, signature, _ := Sign(private, testStatement())
	tampered := bytes.Replace(encoded, []byte("conn_1"), []byte("conn_2"), 1)
	// A plain signature over the JSON, without the domain prefix, is refused.
	undomained := ed25519.Sign(private, encoded)
	for name, check := range map[string]func() error{
		"tampered":  func() error { _, err := Verify(public, tampered, signature); return err },
		"other key": func() error { _, err := Verify(otherPublic, encoded, signature); return err },
		"no domain": func() error { _, err := Verify(public, encoded, undomained); return err },
		"short key": func() error { _, err := Verify(public[:10], encoded, signature); return err },
		"empty":     func() error { _, err := Verify(public, nil, signature); return err },
		"extra field": func() error {
			extra := append(bytes.TrimSuffix(encoded, []byte("}")), []byte(`,"admin":true}`)...)
			_, err := Verify(public, extra, ed25519.Sign(private, append([]byte(domain), extra...)))
			return err
		},
	} {
		if check() == nil {
			t.Errorf("%s: verified", name)
		}
	}
}

func TestStatementValidation(t *testing.T) {
	t.Parallel()
	_, private, _ := ed25519.GenerateKey(nil)
	for name, change := range map[string]func(*Statement){
		"version":  func(s *Statement) { s.Version = 2 },
		"grant":    func(s *Statement) { s.Grant = "" },
		"long":     func(s *Statement) { s.Grant = strings.Repeat("x", 129) },
		"gateway":  func(s *Statement) { s.Gateway = "" },
		"client":   func(s *Statement) { s.Client = "" },
		"approver": func(s *Statement) { s.Approver = "" },
		"created":  func(s *Statement) { s.Created = 0 },
	} {
		statement := testStatement()
		change(&statement)
		if _, _, err := Sign(private, statement); err == nil {
			t.Errorf("%s: signed an invalid statement", name)
		}
	}
}
