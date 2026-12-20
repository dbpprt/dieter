package gateway

import (
	"errors"
	"testing"
	"time"
)

// approvedConnector stores a pending request for account 7 and approves it
// at now, returning the request and its grant.
func approvedConnector(t *testing.T, store *Store, id string, now time.Time) (ConnectorRequestRecord, ConnectorGrantRecord) {
	t.Helper()
	request := ConnectorRequestRecord{
		ID: "creq_" + id, GitHubID: 7, Login: "octocat", CodeHash: "code-" + id, BrowserHash: "browser", ClientID: "https://app.example/client.json",
		ClientName: "App", RedirectURI: "https://app.example/callback", CodeChallenge: "challenge", Resource: "https://gateway.example/mcp",
		Scope: connectorScope, Status: connectorPending, CreatedAt: now, ExpiresAt: now.Add(connectorRequestTTL),
	}
	if err := store.PutConnectorRequest(request, now); err != nil {
		t.Fatal(err)
	}
	grant := ConnectorGrantRecord{ID: "conn_" + id, GitHubID: 7, ApproverDaemonID: "dm_laptop", Statement: []byte("{}"), Signature: []byte("sig")}
	approved, err := store.ApproveConnectorRequest(request.CodeHash, grant, now)
	if err != nil {
		t.Fatal(err)
	}
	return approved, grant
}

func connectorToken(hash, kind, grantID, family string, expires time.Time) ConnectorTokenRecord {
	return ConnectorTokenRecord{
		Hash: hash, Kind: kind, GrantID: grantID, FamilyID: family, GitHubID: 7, ClientID: "https://app.example/client.json",
		Resource: "https://gateway.example/mcp", Scope: connectorScope, ExpiresAt: expires,
	}
}

func grantIDs(t *testing.T, store *Store, now time.Time) []string {
	t.Helper()
	grants, err := store.ConnectorGrants(7, now)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, grant := range grants {
		ids = append(ids, grant.ID)
	}
	return ids
}

func TestRefreshReuseHasAGraceWindow(t *testing.T) {
	t.Parallel()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, grant := approvedConnector(t, store, "a", now)
	if err := store.PutConnectorTokens(now, connectorToken("rt", connectorTokenRefresh, grant.ID, "fam_1", now.Add(time.Hour)),
		connectorToken("at", connectorTokenAccess, grant.ID, "fam_1", now.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ConsumeConnectorToken("rt", connectorTokenRefresh, now); err != nil {
		t.Fatal(err)
	}
	// A concurrent or retried refresh within the grace window succeeds.
	if _, err := store.ConsumeConnectorToken("rt", connectorTokenRefresh, now.Add(connectorRefreshGrace/2)); err != nil {
		t.Fatalf("refresh within the grace window: %v", err)
	}
	// Later, the same token is a replay: the whole family ends.
	if _, err := store.ConsumeConnectorToken("rt", connectorTokenRefresh, now.Add(connectorRefreshGrace+time.Second)); !errors.Is(err, errConnectorTokenReused) {
		t.Fatalf("replay after the grace window: %v", err)
	}
	if _, err := store.ConnectorToken("at", connectorTokenAccess, now); !errors.Is(err, errConnectorTokenInvalid) {
		t.Fatalf("the family's access token survived a replay: %v", err)
	}

	// Authorization codes have no grace: a second use is a replay.
	if err := store.PutConnectorTokens(now, connectorToken("code", connectorTokenCode, grant.ID, "fam_2", now.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ConsumeConnectorToken("code", connectorTokenCode, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ConsumeConnectorToken("code", connectorTokenCode, now.Add(time.Second)); !errors.Is(err, errConnectorTokenReused) {
		t.Fatalf("code replay: %v", err)
	}
}

func TestGrantsWithoutTokensAreDeleted(t *testing.T) {
	t.Parallel()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	// "a" was approved but its browser never finished; "b" holds a refresh
	// token, so it is a working connection.
	approvedConnector(t, store, "a", now)
	_, live := approvedConnector(t, store, "b", now)
	if err := store.PutConnectorTokens(now, connectorToken("rt", connectorTokenRefresh, live.ID, "fam_1", now.Add(24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if ids := grantIDs(t, store, now); len(ids) != 2 {
		t.Fatalf("grants while the flow may still complete: %v", ids)
	}
	later := now.Add(connectorRequestTTL + time.Minute)
	if ids := grantIDs(t, store, later); len(ids) != 1 || ids[0] != live.ID {
		t.Fatalf("grants after the request expired: %v", ids)
	}
	// Once its last token expires, a grant goes too.
	if ids := grantIDs(t, store, now.Add(25*time.Hour)); len(ids) != 0 {
		t.Fatalf("grants after every token expired: %v", ids)
	}
}

func TestCancelingAnApprovedRequestDeletesItsGrant(t *testing.T) {
	t.Parallel()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	request, grant := approvedConnector(t, store, "a", now)
	if err := store.CancelConnectorRequest(request.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ConnectorGrant(grant.ID); !errors.Is(err, errConnectorGrantNotFound) {
		t.Fatalf("the canceled request's grant: %v", err)
	}
	if record, err := store.ConnectorRequest(request.ID, now); err != nil || record.Status != connectorDenied {
		t.Fatalf("request after cancel: %+v %v", record, err)
	}
	if err := store.CancelConnectorRequest(request.ID, now); !errors.Is(err, errConnectorNotPending) {
		t.Fatalf("second cancel: %v", err)
	}
}
