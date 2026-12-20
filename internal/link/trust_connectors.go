package link

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"strings"
	"time"

	"github.com/dbpprt/dieter/internal/platform/fault"
	"github.com/dbpprt/dieter/internal/security/connectorgrant"

	gatewayv1 "github.com/dbpprt/dieter/internal/gen/dieter/gateway/v1"
	"google.golang.org/protobuf/types/known/emptypb"
)

// Connector grants: a trusted machine approves an AI app's connection by
// signing a grant statement with its roster key. Every daemon verifies that
// signature against its pinned roster on each connector call, so the gateway
// cannot add connections on its own.

// ReviewConnector returns the pending connection that shows code.
func (t *Trust) ReviewConnector(ctx context.Context, code string) (*gatewayv1.ConnectorRequest, error) {
	if _, err := t.trusted(); err != nil {
		return nil, err
	}
	client, err := t.client(ctx)
	if err != nil {
		return nil, err
	}
	request, err := client.ReviewConnectorRequest(ctx, &gatewayv1.ConnectorCodeRequest{Code: strings.TrimSpace(code)})
	if err != nil {
		return nil, gatewayFailure("review the connection", err)
	}
	return request, nil
}

// ApproveConnector signs a grant for the pending connection that shows code.
func (t *Trust) ApproveConnector(ctx context.Context, code string) (*gatewayv1.ConnectorGrant, error) {
	request, err := t.ReviewConnector(ctx, code)
	if err != nil {
		return nil, err
	}
	statement, signature, err := connectorgrant.Sign(t.identity.PrivateKey, connectorgrant.Statement{
		Version: connectorgrant.Version, Grant: request.GetId(), Gateway: t.identity.Issuer(), Client: request.GetClientId(),
		Approver: t.identity.ID, Created: time.Now().Unix(),
	})
	if err != nil {
		return nil, fault.Wrap(fault.Invalid, err)
	}
	client, err := t.client(ctx)
	if err != nil {
		return nil, err
	}
	grant, err := client.ApproveConnectorRequest(ctx, &gatewayv1.ApproveConnectorRequestRequest{
		Code: strings.TrimSpace(code), GrantStatement: statement, GrantSignature: signature,
	})
	if err != nil {
		return nil, gatewayFailure("approve the connection", err)
	}
	return grant, nil
}

// ListConnectors returns the account's approved connections.
func (t *Trust) ListConnectors(ctx context.Context) ([]*gatewayv1.ConnectorGrant, error) {
	client, err := t.client(ctx)
	if err != nil {
		return nil, err
	}
	response, err := client.ListConnectorGrants(ctx, &emptypb.Empty{})
	if err != nil {
		return nil, gatewayFailure("list connections", err)
	}
	return response.GetGrants(), nil
}

// RevokeConnector ends a connection at the gateway: its tokens stop working.
func (t *Trust) RevokeConnector(ctx context.Context, id string) error {
	client, err := t.client(ctx)
	if err != nil {
		return err
	}
	if _, err := client.RevokeConnectorGrant(ctx, &gatewayv1.ConnectorGrantRef{Id: id}); err != nil {
		return gatewayFailure("revoke the connection", err)
	}
	return nil
}

// ConnectorRouting returns the order of machines that serve connector calls.
func (t *Trust) ConnectorRouting(ctx context.Context) ([]string, error) {
	client, err := t.client(ctx)
	if err != nil {
		return nil, err
	}
	routing, err := client.GetConnectorRouting(ctx, &emptypb.Empty{})
	if err != nil {
		return nil, gatewayFailure("read the connector machine order", err)
	}
	return routing.GetDaemonIds(), nil
}

// SetConnectorRouting replaces the order; empty restores the default.
func (t *Trust) SetConnectorRouting(ctx context.Context, daemonIDs []string) ([]string, error) {
	client, err := t.client(ctx)
	if err != nil {
		return nil, err
	}
	routing, err := client.SetConnectorRouting(ctx, &gatewayv1.ConnectorRouting{DaemonIds: daemonIDs})
	if err != nil {
		return nil, gatewayFailure("set the connector machine order", err)
	}
	return routing.GetDaemonIds(), nil
}

// VerifyConnectorGrant checks a grant forwarded with a connector call: an
// active daemon of the pinned roster signed it for this gateway.
func (t *Trust) VerifyConnectorGrant(encoded, signature []byte) (connectorgrant.Statement, error) {
	statement, err := connectorgrant.Parse(encoded)
	if err != nil {
		return statement, fault.Wrap(fault.Unauthenticated, err)
	}
	if t.identity == nil || statement.Gateway != t.identity.Issuer() {
		return statement, fault.New(fault.Unauthenticated, "the connection was approved for another gateway")
	}
	der, err := t.DaemonKey(statement.Approver)
	if err != nil {
		return statement, fault.New(fault.Unauthenticated, "the machine that approved this connection is no longer a trusted device")
	}
	// Roster descriptors hold PKIX keys; daemons sign with Ed25519.
	parsed, err := x509.ParsePKIXPublicKey(der)
	key, ok := parsed.(ed25519.PublicKey)
	if err != nil || !ok {
		return statement, fault.New(fault.Unauthenticated, "the approving machine's roster key is not an Ed25519 key")
	}
	if _, err := connectorgrant.Verify(key, encoded, signature); err != nil {
		return statement, fault.Wrap(fault.Unauthenticated, err)
	}
	return statement, nil
}
