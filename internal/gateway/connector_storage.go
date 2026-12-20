package gateway

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	gatewayv1 "github.com/dbpprt/dieter/internal/gen/dieter/gateway/v1"
)

// Connector bounds: pending requests and grants per account, live refresh
// families per grant, how long a browser waits for a device approval, and
// how long a rotated refresh token may still be presented by a client that
// refreshed concurrently or lost the response.
const (
	maxConnectorRequests   = 8
	maxConnectorGrants     = 16
	maxConnectorFamilies   = 4
	connectorRequestTTL    = 10 * time.Minute
	connectorCodeTTL       = 60 * time.Second
	connectorAccessTTL     = time.Hour
	connectorRefreshGrace  = time.Minute
	maxConnectorRoutingIDs = 64
)

// Connector request states.
const (
	connectorPending   = "pending"
	connectorApproved  = "approved"
	connectorDenied    = "denied"
	connectorCompleted = "completed"
)

// Connector token kinds.
const (
	connectorTokenCode    = "code"
	connectorTokenAccess  = "access"
	connectorTokenRefresh = "refresh"
)

var (
	errConnectorNotFound      = errors.New("connector request not found")
	errConnectorLimit         = errors.New("too many pending connector requests")
	errConnectorGrantLimit    = errors.New("too many connector grants")
	errConnectorNotPending    = errors.New("connector request is no longer pending")
	errConnectorGrantNotFound = errors.New("connector grant not found")
	errConnectorTokenInvalid  = errors.New("connector token is invalid or expired")
	errConnectorTokenReused   = errors.New("connector refresh token was reused")
)

// ConnectorRequestRecord is one authorization a person started in the
// browser, waiting for a trusted device to approve it.
type ConnectorRequestRecord struct {
	ID, Login, CodeHash, BrowserHash                 string
	GitHubID                                         int64
	ClientID, ClientName, RedirectURI, CodeChallenge string
	Resource, Scope, State, Status, GrantID          string
	CreatedAt, ExpiresAt                             time.Time
}

func (r ConnectorRequestRecord) proto() *gatewayv1.ConnectorRequest {
	return &gatewayv1.ConnectorRequest{
		Id: r.ID, ClientId: r.ClientID, ClientHost: clientHost(r.ClientID), ClientName: r.ClientName, RedirectUri: r.RedirectURI,
		Login: r.Login, CreatedAt: r.CreatedAt.UTC().Format(time.RFC3339), ExpiresAt: r.ExpiresAt.UTC().Format(time.RFC3339),
	}
}

// ConnectorGrantRecord is what a daemon approved: the statement it signed
// travels with every connector call to the daemon that serves it.
type ConnectorGrantRecord struct {
	ID, Login, ClientID, ClientName, ApproverDaemonID string
	GitHubID                                          int64
	Statement, Signature                              []byte
	CreatedAt, LastUsedAt                             time.Time
	LastDaemonID                                      string
}

func (r ConnectorGrantRecord) proto() *gatewayv1.ConnectorGrant {
	grant := &gatewayv1.ConnectorGrant{
		Id: r.ID, ClientId: r.ClientID, ClientHost: clientHost(r.ClientID), ClientName: r.ClientName,
		ApproverDaemonId: r.ApproverDaemonID, Login: r.Login, CreatedAt: r.CreatedAt.UTC().Format(time.RFC3339), LastDaemonId: r.LastDaemonID,
	}
	if !r.LastUsedAt.IsZero() {
		grant.LastUsedAt = r.LastUsedAt.UTC().Format(time.RFC3339)
	}
	return grant
}

// ConnectorTokenRecord is one authorization code, access token or refresh
// token, stored by digest.
type ConnectorTokenRecord struct {
	Hash, Kind, GrantID, FamilyID        string
	GitHubID                             int64
	ClientID, RedirectURI, CodeChallenge string
	Resource, Scope                      string
	// UsedAt is when a code or refresh token was consumed; zero while unused.
	UsedAt    time.Time
	ExpiresAt time.Time
}

const connectorRequestColumns = `id, github_id, login, code_hash, browser_hash, client_id, client_name, redirect_uri, code_challenge, resource, scope, state, status, grant_id, created_at, expires_at`

func scanConnectorRequest(scan func(...any) error) (ConnectorRequestRecord, error) {
	var record ConnectorRequestRecord
	var created, expires int64
	err := scan(&record.ID, &record.GitHubID, &record.Login, &record.CodeHash, &record.BrowserHash, &record.ClientID, &record.ClientName,
		&record.RedirectURI, &record.CodeChallenge, &record.Resource, &record.Scope, &record.State, &record.Status, &record.GrantID, &created, &expires)
	record.CreatedAt, record.ExpiresAt = time.Unix(0, created), time.Unix(0, expires)
	return record, err
}

// PutConnectorRequest records a new request; at most maxConnectorRequests
// are pending per account.
func (s *Store) PutConnectorRequest(record ConnectorRequestRecord, now time.Time) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := purgeConnectors(tx, now); err != nil {
		return err
	}
	var live int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM connector_requests WHERE github_id=? AND status=?`, record.GitHubID, connectorPending).Scan(&live); err != nil {
		return err
	}
	if live >= maxConnectorRequests {
		return errConnectorLimit
	}
	if _, err := tx.Exec(`INSERT INTO connector_requests(`+connectorRequestColumns+`) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.ID, record.GitHubID, record.Login, record.CodeHash, record.BrowserHash, record.ClientID, record.ClientName, record.RedirectURI,
		record.CodeChallenge, record.Resource, record.Scope, record.State, record.Status, record.GrantID, record.CreatedAt.UnixNano(), record.ExpiresAt.UnixNano()); err != nil {
		return err
	}
	return tx.Commit()
}

// ConnectorRequest returns a live request by ID.
func (s *Store) ConnectorRequest(id string, now time.Time) (ConnectorRequestRecord, error) {
	record, err := scanConnectorRequest(s.DB.QueryRow(`SELECT `+connectorRequestColumns+` FROM connector_requests WHERE id=? AND expires_at>?`, id, now.UnixNano()).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return record, errConnectorNotFound
	}
	return record, err
}

// ConnectorRequestByCode returns an account's live pending request by the
// digest of its approval code.
func (s *Store) ConnectorRequestByCode(githubID int64, codeHash string, now time.Time) (ConnectorRequestRecord, error) {
	record, err := scanConnectorRequest(s.DB.QueryRow(`SELECT `+connectorRequestColumns+` FROM connector_requests WHERE github_id=? AND code_hash=? AND status=? AND expires_at>?`,
		githubID, codeHash, connectorPending, now.UnixNano()).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return record, errConnectorNotFound
	}
	return record, err
}

// purgeConnectors deletes expired requests and tokens and the grants no
// token remains for, once their request had time to complete: approvals
// whose browser flow never finished, failed code exchanges, revoked or
// idle-expired families. A grant only lives as long as one of its tokens.
func purgeConnectors(db interface {
	Exec(string, ...any) (sql.Result, error)
}, now time.Time,
) error {
	if _, err := db.Exec(`DELETE FROM connector_requests WHERE expires_at<=?`, now.UnixNano()); err != nil {
		return err
	}
	if _, err := db.Exec(`DELETE FROM connector_tokens WHERE expires_at<=?`, now.UnixNano()); err != nil {
		return err
	}
	_, err := db.Exec(`DELETE FROM connector_grants WHERE created_at<=? AND NOT EXISTS (SELECT 1 FROM connector_tokens WHERE connector_tokens.grant_id=connector_grants.id)`,
		now.Add(-connectorRequestTTL).UnixNano())
	return err
}

// CancelConnectorRequest cancels a request the browser started, before or
// after a machine approved it; an approved request's grant is deleted.
func (s *Store) CancelConnectorRequest(id string, now time.Time) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var grantID string
	err = tx.QueryRow(`SELECT grant_id FROM connector_requests WHERE id=? AND status IN (?, ?) AND expires_at>?`, id, connectorPending, connectorApproved, now.UnixNano()).Scan(&grantID)
	if errors.Is(err, sql.ErrNoRows) {
		return errConnectorNotPending
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE connector_requests SET status=? WHERE id=?`, connectorDenied, id); err != nil {
		return err
	}
	if grantID != "" {
		if _, err := tx.Exec(`DELETE FROM connector_tokens WHERE grant_id=?`, grantID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM connector_grants WHERE id=?`, grantID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetConnectorRequestStatus moves a live request from one state to another.
func (s *Store) SetConnectorRequestStatus(id, from, to string, now time.Time) error {
	result, err := s.DB.Exec(`UPDATE connector_requests SET status=? WHERE id=? AND status=? AND expires_at>?`, to, id, from, now.UnixNano())
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return errConnectorNotPending
	}
	return nil
}

// ApproveConnectorRequest records the grant a daemon signed for an
// account's pending request and marks the request approved, atomically.
func (s *Store) ApproveConnectorRequest(codeHash string, grant ConnectorGrantRecord, now time.Time) (ConnectorRequestRecord, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return ConnectorRequestRecord{}, err
	}
	defer tx.Rollback()
	if err := purgeConnectors(tx, now); err != nil {
		return ConnectorRequestRecord{}, err
	}
	request, err := scanConnectorRequest(tx.QueryRow(`SELECT `+connectorRequestColumns+` FROM connector_requests WHERE github_id=? AND code_hash=? AND status=? AND expires_at>?`,
		grant.GitHubID, codeHash, connectorPending, now.UnixNano()).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return request, errConnectorNotFound
	}
	if err != nil {
		return request, err
	}
	var grants int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM connector_grants WHERE github_id=?`, grant.GitHubID).Scan(&grants); err != nil {
		return request, err
	}
	if grants >= maxConnectorGrants {
		return request, errConnectorGrantLimit
	}
	if _, err := tx.Exec(`INSERT INTO connector_grants(id, github_id, login, client_id, client_name, approver_daemon_id, statement, signature, created_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		grant.ID, grant.GitHubID, request.Login, request.ClientID, request.ClientName, grant.ApproverDaemonID, grant.Statement, grant.Signature, now.UnixNano()); err != nil {
		return request, err
	}
	if _, err := tx.Exec(`UPDATE connector_requests SET status=?, grant_id=? WHERE id=?`, connectorApproved, grant.ID, request.ID); err != nil {
		return request, err
	}
	request.Status, request.GrantID = connectorApproved, grant.ID
	return request, tx.Commit()
}

const connectorGrantColumns = `id, github_id, login, client_id, client_name, approver_daemon_id, statement, signature, created_at, last_used_at, last_daemon_id`

func scanConnectorGrant(scan func(...any) error) (ConnectorGrantRecord, error) {
	var record ConnectorGrantRecord
	var created, used int64
	err := scan(&record.ID, &record.GitHubID, &record.Login, &record.ClientID, &record.ClientName, &record.ApproverDaemonID,
		&record.Statement, &record.Signature, &created, &used, &record.LastDaemonID)
	record.CreatedAt = time.Unix(0, created)
	if used != 0 {
		record.LastUsedAt = time.Unix(0, used)
	}
	return record, err
}

// ConnectorGrant returns a grant by ID.
func (s *Store) ConnectorGrant(id string) (ConnectorGrantRecord, error) {
	record, err := scanConnectorGrant(s.DB.QueryRow(`SELECT `+connectorGrantColumns+` FROM connector_grants WHERE id=?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return record, errConnectorGrantNotFound
	}
	return record, err
}

// ConnectorGrants lists an account's live grants, oldest first.
func (s *Store) ConnectorGrants(githubID int64, now time.Time) ([]ConnectorGrantRecord, error) {
	if err := purgeConnectors(s.DB, now); err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(`SELECT `+connectorGrantColumns+` FROM connector_grants WHERE github_id=? ORDER BY created_at, id`, githubID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []ConnectorGrantRecord
	for rows.Next() {
		record, err := scanConnectorGrant(rows.Scan)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

// DeleteConnectorGrant revokes an account's grant and every token issued
// for it.
func (s *Store) DeleteConnectorGrant(githubID int64, id string) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`DELETE FROM connector_grants WHERE id=? AND github_id=?`, id, githubID)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return errConnectorGrantNotFound
	}
	if _, err := tx.Exec(`DELETE FROM connector_tokens WHERE grant_id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteDaemonConnectorGrants revokes the grants a daemon approved, when the
// daemon itself is revoked or unenrolled: daemons no longer trust its key.
func (s *Store) DeleteDaemonConnectorGrants(daemonID string) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM connector_tokens WHERE grant_id IN (SELECT id FROM connector_grants WHERE approver_daemon_id=?)`, daemonID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM connector_grants WHERE approver_daemon_id=?`, daemonID); err != nil {
		return err
	}
	return tx.Commit()
}

// TouchConnectorGrant records the last use of a grant, at most once a minute.
func (s *Store) TouchConnectorGrant(id, daemonID string, now time.Time) error {
	_, err := s.DB.Exec(`UPDATE connector_grants SET last_used_at=?, last_daemon_id=? WHERE id=? AND (last_used_at<? OR last_daemon_id<>?)`,
		now.UnixNano(), daemonID, id, now.Add(-time.Minute).UnixNano(), daemonID)
	return err
}

const connectorTokenColumns = `token_hash, kind, grant_id, family_id, github_id, client_id, redirect_uri, code_challenge, resource, scope, used_at, expires_at`

func scanConnectorToken(scan func(...any) error) (ConnectorTokenRecord, error) {
	var record ConnectorTokenRecord
	var used, expires int64
	err := scan(&record.Hash, &record.Kind, &record.GrantID, &record.FamilyID, &record.GitHubID, &record.ClientID,
		&record.RedirectURI, &record.CodeChallenge, &record.Resource, &record.Scope, &used, &expires)
	record.ExpiresAt = time.Unix(0, expires)
	if used != 0 {
		record.UsedAt = time.Unix(0, used)
	}
	return record, err
}

// PutConnectorTokens stores tokens of one grant together. A new refresh
// family beyond maxConnectorFamilies replaces the grant's oldest families.
func (s *Store) PutConnectorTokens(now time.Time, tokens ...ConnectorTokenRecord) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM connector_tokens WHERE expires_at<=?`, now.UnixNano()); err != nil {
		return err
	}
	for _, token := range tokens {
		var grants int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM connector_grants WHERE id=?`, token.GrantID).Scan(&grants); err != nil {
			return err
		}
		if grants != 1 {
			return errConnectorGrantNotFound
		}
		if _, err := tx.Exec(`INSERT INTO connector_tokens(`+connectorTokenColumns+`) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
			token.Hash, token.Kind, token.GrantID, token.FamilyID, token.GitHubID, token.ClientID, token.RedirectURI, token.CodeChallenge,
			token.Resource, token.Scope, token.ExpiresAt.UnixNano()); err != nil {
			return err
		}
		if token.Kind != connectorTokenRefresh {
			continue
		}
		// Keep the newest families: each family's refresh tokens share its ID.
		rows, err := tx.Query(`SELECT family_id FROM connector_tokens WHERE grant_id=? AND kind=? GROUP BY family_id ORDER BY MAX(expires_at) DESC`, token.GrantID, connectorTokenRefresh)
		if err != nil {
			return err
		}
		var families []string
		for rows.Next() {
			var family string
			if err := rows.Scan(&family); err != nil {
				rows.Close()
				return err
			}
			families = append(families, family)
		}
		rows.Close()
		for _, family := range families[min(len(families), maxConnectorFamilies):] {
			if _, err := tx.Exec(`DELETE FROM connector_tokens WHERE family_id=?`, family); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// ConnectorToken returns a live, unused token of kind by digest.
func (s *Store) ConnectorToken(hash, kind string, now time.Time) (ConnectorTokenRecord, error) {
	record, err := scanConnectorToken(s.DB.QueryRow(`SELECT `+connectorTokenColumns+` FROM connector_tokens WHERE token_hash=? AND kind=? AND used_at=0 AND expires_at>?`, hash, kind, now.UnixNano()).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return record, errConnectorTokenInvalid
	}
	return record, err
}

// ConsumeConnectorToken marks a single-use code or refresh token used and
// returns it. A code or refresh token presented again revokes its whole
// family (errConnectorTokenReused), as OAuth 2.1 requires for public
// clients, except a refresh token within connectorRefreshGrace of its first
// use: AI apps refresh from several workers at once and retry lost
// responses, and the caller then issues a sibling pair in the same family.
func (s *Store) ConsumeConnectorToken(hash, kind string, now time.Time) (ConnectorTokenRecord, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return ConnectorTokenRecord{}, err
	}
	defer tx.Rollback()
	record, err := scanConnectorToken(tx.QueryRow(`SELECT `+connectorTokenColumns+` FROM connector_tokens WHERE token_hash=? AND kind=?`, hash, kind).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return record, errConnectorTokenInvalid
	}
	if err != nil {
		return record, err
	}
	if !record.UsedAt.IsZero() {
		if kind == connectorTokenRefresh && now.Sub(record.UsedAt) <= connectorRefreshGrace && record.ExpiresAt.After(now) {
			return record, nil
		}
		if _, err := tx.Exec(`DELETE FROM connector_tokens WHERE family_id=?`, record.FamilyID); err != nil {
			return record, err
		}
		if err := tx.Commit(); err != nil {
			return record, err
		}
		return record, errConnectorTokenReused
	}
	if !record.ExpiresAt.After(now) {
		return record, errConnectorTokenInvalid
	}
	// A consumed token stays until it expires, so a replay is recognized.
	if _, err := tx.Exec(`UPDATE connector_tokens SET used_at=? WHERE token_hash=?`, now.UnixNano(), hash); err != nil {
		return record, err
	}
	return record, tx.Commit()
}

// DeleteConnectorFamily revokes one refresh family and its access tokens.
func (s *Store) DeleteConnectorFamily(familyID string) error {
	_, err := s.DB.Exec(`DELETE FROM connector_tokens WHERE family_id=?`, familyID)
	return err
}

// ConnectorRouting returns an account's daemon order for connector calls.
func (s *Store) ConnectorRouting(githubID int64) ([]string, error) {
	var raw string
	err := s.DB.QueryRow(`SELECT daemon_ids FROM connector_routing WHERE github_id=?`, githubID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || raw == "" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return strings.Split(raw, ","), nil
}

// SetConnectorRouting replaces an account's daemon order; empty clears it.
func (s *Store) SetConnectorRouting(githubID int64, daemonIDs []string) error {
	if len(daemonIDs) == 0 {
		_, err := s.DB.Exec(`DELETE FROM connector_routing WHERE github_id=?`, githubID)
		return err
	}
	_, err := s.DB.Exec(`INSERT INTO connector_routing(github_id, daemon_ids) VALUES(?, ?) ON CONFLICT(github_id) DO UPDATE SET daemon_ids=excluded.daemon_ids`,
		githubID, strings.Join(daemonIDs, ","))
	return err
}

// DeleteConnectorFamilyByToken revokes the family of a token, when clientID
// is empty or matches the client the token was issued to.
func (s *Store) DeleteConnectorFamilyByToken(hash, clientID string) error {
	_, err := s.DB.Exec(`DELETE FROM connector_tokens WHERE family_id IN (SELECT family_id FROM connector_tokens WHERE token_hash=? AND (?='' OR client_id=?))`, hash, clientID, clientID)
	return err
}
