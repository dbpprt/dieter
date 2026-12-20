package gateway

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"errors"
	"slices"
	"time"

	gatewayv1 "github.com/dbpprt/dieter/internal/gen/dieter/gateway/v1"
	usercodes "github.com/dbpprt/dieter/internal/security/codes"
	"github.com/dbpprt/dieter/internal/security/connectorgrant"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// Connector RPCs: trusted machines review and approve AI app connections,
// and any signed-in device lists, revokes and orders them.

func (s *Service) connectorPrincipal(ctx context.Context) (Principal, error) {
	if !s.config.MCPEnabled {
		return Principal{}, status.Error(codes.FailedPrecondition, "MCP connectors are not enabled on this gateway (DIETER_MCP_ENABLED)")
	}
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return Principal{}, status.Error(codes.Unauthenticated, "authentication required")
	}
	return principal, nil
}

// approverPrincipal requires a machine proof: only a daemon can sign a grant
// that other daemons accept.
func (s *Service) approverPrincipal(ctx context.Context) (Principal, error) {
	principal, err := s.connectorPrincipal(ctx)
	if err != nil {
		return principal, err
	}
	if principal.DaemonID == "" {
		return principal, status.Error(codes.PermissionDenied, "approve connections on a trusted machine: dieter connector approve CODE")
	}
	return principal, nil
}

func (s *Service) pendingConnectorRequest(principal Principal, code string) (ConnectorRequestRecord, error) {
	if !validConnectorCode(code) {
		return ConnectorRequestRecord{}, status.Error(codes.InvalidArgument, "the approval code is malformed")
	}
	record, err := s.store.ConnectorRequestByCode(principal.GitHubID, s.auth.digest(usercodes.Normalize(code)), time.Now())
	if err != nil {
		return record, status.Error(codes.NotFound, "no pending connection has this approval code; it may have expired")
	}
	return record, nil
}

// validConnectorCode accepts the 16-character approval codes the gateway
// shows, typed with or without separators.
func validConnectorCode(code string) bool {
	decoded, err := usercodes.Decode(code)
	return err == nil && len(decoded) == 10 && len(usercodes.Normalize(code)) == 16
}

func (s *Service) ReviewConnectorRequest(ctx context.Context, request *gatewayv1.ConnectorCodeRequest) (*gatewayv1.ConnectorRequest, error) {
	principal, err := s.approverPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	record, err := s.pendingConnectorRequest(principal, request.GetCode())
	if err != nil {
		return nil, err
	}
	return record.proto(), nil
}

func (s *Service) ApproveConnectorRequest(ctx context.Context, request *gatewayv1.ApproveConnectorRequestRequest) (*gatewayv1.ConnectorGrant, error) {
	principal, err := s.approverPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	pending, err := s.pendingConnectorRequest(principal, request.GetCode())
	if err != nil {
		return nil, err
	}
	daemon, err := s.store.Daemon(principal.DaemonID)
	if err != nil || daemon.Revoked || daemon.GitHubID != principal.GitHubID {
		return nil, status.Error(codes.PermissionDenied, "the approving machine is not enrolled")
	}
	key, err := x509.ParsePKIXPublicKey(daemon.PublicKey)
	public, ok := key.(ed25519.PublicKey)
	if err != nil || !ok {
		return nil, status.Error(codes.Internal, "the approving machine's key is unusable")
	}
	statement, err := connectorgrant.Verify(public, request.GetGrantStatement(), request.GetGrantSignature())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if statement.Grant != pending.ID || statement.Client != pending.ClientID || statement.Approver != principal.DaemonID || statement.Gateway != s.config.IdentityOrigin() {
		return nil, status.Error(codes.InvalidArgument, "the grant statement does not match the pending connection")
	}
	grant := ConnectorGrantRecord{
		ID: pending.ID, GitHubID: principal.GitHubID, ApproverDaemonID: principal.DaemonID,
		Statement: request.GetGrantStatement(), Signature: request.GetGrantSignature(),
	}
	if _, err := s.store.ApproveConnectorRequest(pending.CodeHash, grant, time.Now()); err != nil {
		switch {
		case errors.Is(err, errConnectorGrantLimit):
			return nil, status.Error(codes.ResourceExhausted, "this account has too many connections; revoke one first")
		case errors.Is(err, errConnectorNotFound):
			return nil, status.Error(codes.NotFound, "the connection is no longer pending")
		default:
			return nil, status.Error(codes.Internal, "approve connection")
		}
	}
	record, err := s.store.ConnectorGrant(pending.ID)
	if err != nil {
		return nil, status.Error(codes.Internal, "approve connection")
	}
	return record.proto(), nil
}

func (s *Service) ListConnectorGrants(ctx context.Context, _ *emptypb.Empty) (*gatewayv1.ListConnectorGrantsResponse, error) {
	principal, err := s.connectorPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	records, err := s.store.ConnectorGrants(principal.GitHubID, time.Now())
	if err != nil {
		return nil, status.Error(codes.Internal, "list connections")
	}
	response := &gatewayv1.ListConnectorGrantsResponse{}
	for _, record := range records {
		response.Grants = append(response.Grants, record.proto())
	}
	return response, nil
}

func (s *Service) RevokeConnectorGrant(ctx context.Context, request *gatewayv1.ConnectorGrantRef) (*emptypb.Empty, error) {
	principal, err := s.connectorPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.store.DeleteConnectorGrant(principal.GitHubID, request.GetId()); err != nil {
		if errors.Is(err, errConnectorGrantNotFound) {
			return nil, status.Error(codes.NotFound, "connection not found")
		}
		return nil, status.Error(codes.Internal, "revoke connection")
	}
	return &emptypb.Empty{}, nil
}

func (s *Service) GetConnectorRouting(ctx context.Context, _ *emptypb.Empty) (*gatewayv1.ConnectorRouting, error) {
	principal, err := s.connectorPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := s.store.ConnectorRouting(principal.GitHubID)
	if err != nil {
		return nil, status.Error(codes.Internal, "read connector routing")
	}
	return &gatewayv1.ConnectorRouting{DaemonIds: ids}, nil
}

func (s *Service) SetConnectorRouting(ctx context.Context, request *gatewayv1.ConnectorRouting) (*gatewayv1.ConnectorRouting, error) {
	principal, err := s.connectorPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if len(request.GetDaemonIds()) > maxConnectorRoutingIDs {
		return nil, status.Errorf(codes.InvalidArgument, "at most %d machines may be ordered", maxConnectorRoutingIDs)
	}
	var ids []string
	for _, id := range request.GetDaemonIds() {
		record, err := s.store.Daemon(id)
		if err != nil || record.Revoked || record.GitHubID != principal.GitHubID {
			return nil, status.Errorf(codes.NotFound, "machine %s is not enrolled in this account", id)
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if err := s.store.SetConnectorRouting(principal.GitHubID, ids); err != nil {
		return nil, status.Error(codes.Internal, "write connector routing")
	}
	return &gatewayv1.ConnectorRouting{DaemonIds: ids}, nil
}
