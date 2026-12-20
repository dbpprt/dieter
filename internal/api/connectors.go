package api

import (
	"context"
	"strings"
	"time"

	gatewayv1 "github.com/dbpprt/dieter/internal/gen/dieter/gateway/v1"
	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/host/connectors"
	"github.com/dbpprt/dieter/internal/platform/fault"
)

// ConnectorTrust approves and manages AI app connections (internal/link).
type ConnectorTrust interface {
	ReviewConnector(ctx context.Context, code string) (*gatewayv1.ConnectorRequest, error)
	ApproveConnector(ctx context.Context, code string) (*gatewayv1.ConnectorGrant, error)
	ListConnectors(ctx context.Context) ([]*gatewayv1.ConnectorGrant, error)
	RevokeConnector(ctx context.Context, id string) error
	ConnectorRouting(ctx context.Context) ([]string, error)
	SetConnectorRouting(ctx context.Context, daemonIDs []string) ([]string, error)
}

// ConnectorAudit reads the connector calls this machine served.
type ConnectorAudit interface {
	List(connectorID string, limit int) ([]connectors.Entry, error)
}

// Connector rules:
//   - Agent turns never approve, revoke or reorder connections: a call that
//     carries a turn token is refused for every connector operation. A
//     connection hands an AI app the operator's CLI, so only the operator
//     grants one.
//   - Approving signs a grant with this machine's roster key, so it requires
//     a trusted, enrolled machine.

func (api *connectorsAPI) admit(ctx context.Context) (ConnectorTrust, error) {
	if requestHeader(ctx, turnTokenMetadata) != "" {
		return nil, fault.New(fault.PermissionDenied, "agents cannot manage connectors; ask the user to run the command")
	}
	if api.server.connectors == nil {
		return nil, fault.New(fault.FailedPrecondition, "this machine is not enrolled; run `dieter daemon enroll`")
	}
	return api.server.connectors, nil
}

func connectorProto(grant *gatewayv1.ConnectorGrant) *dieterv1.Connector {
	return &dieterv1.Connector{
		Id: grant.GetId(), ClientId: grant.GetClientId(), ClientHost: grant.GetClientHost(), ClientName: grant.GetClientName(),
		ApproverDaemonId: grant.GetApproverDaemonId(), Login: grant.GetLogin(), CreatedAt: grant.GetCreatedAt(),
		LastUsedAt: grant.GetLastUsedAt(), LastDaemonId: grant.GetLastDaemonId(),
	}
}

func (api *connectorsAPI) ListConnectors(ctx context.Context, _ *dieterv1.ListConnectorsRequest) (*dieterv1.ListConnectorsResponse, error) {
	trust, err := api.admit(ctx)
	if err != nil {
		return nil, err
	}
	grants, err := trust.ListConnectors(ctx)
	if err != nil {
		return nil, err
	}
	response := &dieterv1.ListConnectorsResponse{}
	for _, grant := range grants {
		response.Connectors = append(response.Connectors, connectorProto(grant))
	}
	return response, nil
}

func (api *connectorsAPI) ReviewConnectorRequest(ctx context.Context, request *dieterv1.ReviewConnectorRequestRequest) (*dieterv1.ConnectorRequestInfo, error) {
	trust, err := api.admit(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(request.GetCode()) == "" {
		return nil, fault.New(fault.Invalid, "the approval code is required")
	}
	pending, err := trust.ReviewConnector(ctx, request.GetCode())
	if err != nil {
		return nil, err
	}
	return &dieterv1.ConnectorRequestInfo{
		Id: pending.GetId(), ClientId: pending.GetClientId(), ClientHost: pending.GetClientHost(), ClientName: pending.GetClientName(),
		RedirectUri: pending.GetRedirectUri(), Login: pending.GetLogin(), CreatedAt: pending.GetCreatedAt(), ExpiresAt: pending.GetExpiresAt(),
	}, nil
}

func (api *connectorsAPI) ApproveConnectorRequest(ctx context.Context, request *dieterv1.ApproveConnectorRequestRequest) (*dieterv1.Connector, error) {
	trust, err := api.admit(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(request.GetCode()) == "" {
		return nil, fault.New(fault.Invalid, "the approval code is required")
	}
	grant, err := trust.ApproveConnector(ctx, request.GetCode())
	if err != nil {
		return nil, err
	}
	return connectorProto(grant), nil
}

func (api *connectorsAPI) RevokeConnector(ctx context.Context, request *dieterv1.RevokeConnectorRequest) (*dieterv1.RevokeConnectorResponse, error) {
	trust, err := api.admit(ctx)
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(request.GetId())
	if id == "" {
		return nil, fault.New(fault.Invalid, "the connector ID is required")
	}
	if err := trust.RevokeConnector(ctx, id); err != nil {
		return nil, err
	}
	return &dieterv1.RevokeConnectorResponse{Id: id}, nil
}

func (api *connectorsAPI) GetConnectorRouting(ctx context.Context, _ *dieterv1.GetConnectorRoutingRequest) (*dieterv1.ConnectorRouting, error) {
	trust, err := api.admit(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := trust.ConnectorRouting(ctx)
	if err != nil {
		return nil, err
	}
	return &dieterv1.ConnectorRouting{DaemonIds: ids}, nil
}

func (api *connectorsAPI) SetConnectorRouting(ctx context.Context, request *dieterv1.SetConnectorRoutingRequest) (*dieterv1.ConnectorRouting, error) {
	trust, err := api.admit(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := trust.SetConnectorRouting(ctx, request.GetDaemonIds())
	if err != nil {
		return nil, err
	}
	return &dieterv1.ConnectorRouting{DaemonIds: ids}, nil
}

func (api *connectorsAPI) ListConnectorCalls(ctx context.Context, request *dieterv1.ListConnectorCallsRequest) (*dieterv1.ListConnectorCallsResponse, error) {
	if _, err := api.admit(ctx); err != nil {
		return nil, err
	}
	if api.server.connectorAudit == nil {
		return &dieterv1.ListConnectorCallsResponse{}, nil
	}
	if request.GetLimit() < 0 {
		return nil, fault.New(fault.Invalid, "limit must not be negative")
	}
	entries, err := api.server.connectorAudit.List(strings.TrimSpace(request.GetConnectorId()), int(request.GetLimit()))
	if err != nil {
		return nil, err
	}
	response := &dieterv1.ListConnectorCallsResponse{}
	for _, entry := range entries {
		response.Calls = append(response.Calls, &dieterv1.ConnectorCall{
			At: entry.At.UTC().Format(time.RFC3339), ConnectorId: entry.ConnectorID, Args: entry.Args, ExitCode: int32(entry.ExitCode),
			DurationMillis: entry.DurationMillis, OutputBytes: entry.OutputBytes, TimedOut: entry.TimedOut, ClientHost: entry.ClientHost,
		})
	}
	return response, nil
}
