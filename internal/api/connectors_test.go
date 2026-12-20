package api

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"connectrpc.com/connect"

	gatewayv1 "github.com/dbpprt/dieter/internal/gen/dieter/gateway/v1"
	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/testkit"
	"github.com/dbpprt/dieter/internal/transport/dieterclient"
)

// fakeConnectorTrust records the connector operations that reached it.
type fakeConnectorTrust struct{ calls []string }

func (f *fakeConnectorTrust) ReviewConnector(_ context.Context, code string) (*gatewayv1.ConnectorRequest, error) {
	f.calls = append(f.calls, "review "+code)
	return &gatewayv1.ConnectorRequest{Id: "creq_1", ClientName: "Claude", Login: "octocat"}, nil
}

func (f *fakeConnectorTrust) ApproveConnector(_ context.Context, code string) (*gatewayv1.ConnectorGrant, error) {
	f.calls = append(f.calls, "approve "+code)
	return &gatewayv1.ConnectorGrant{Id: "conn_1", ClientName: "Claude"}, nil
}

func (f *fakeConnectorTrust) ListConnectors(context.Context) ([]*gatewayv1.ConnectorGrant, error) {
	f.calls = append(f.calls, "list")
	return []*gatewayv1.ConnectorGrant{{Id: "conn_1", ClientName: "Claude", ClientHost: "claude.ai"}}, nil
}

func (f *fakeConnectorTrust) RevokeConnector(_ context.Context, id string) error {
	f.calls = append(f.calls, "revoke "+id)
	return nil
}

func (f *fakeConnectorTrust) ConnectorRouting(context.Context) ([]string, error) {
	f.calls = append(f.calls, "routing")
	return nil, nil
}

func (f *fakeConnectorTrust) SetConnectorRouting(_ context.Context, ids []string) ([]string, error) {
	f.calls = append(f.calls, "set routing")
	return ids, nil
}

func newConnectorsClient(t *testing.T, trust ConnectorTrust) dieterclient.ConnectClient {
	t.Helper()
	data := testkit.Store(t)
	application := NewWithOptions(data, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{Runner: newFakeRunner(), Catalog: testkit.MockCatalog(), Connectors: trust})
	server := testkit.HTTPServer(application.Handler())
	t.Cleanup(server.Close)
	return dieterclient.NewConnect(localHTTPClient(server.Client(), data.Root), server.URL)
}

func TestConnectorsRefuseAgentTurns(t *testing.T) {
	t.Parallel()
	trust := &fakeConnectorTrust{}
	client := newConnectorsClient(t, trust)
	// Refused by presence: even a token that would not verify never reaches
	// the trust store, for reads too (a review reveals who is connecting).
	agent := withHeaders(t.Context(), map[string]string{turnTokenMetadata: "dtt1:c_agent:turn:any"})
	for name, call := range map[string]func() error{
		"list": func() error {
			_, err := client.ListConnectors(agent, &dieterv1.ListConnectorsRequest{})
			return err
		},
		"review": func() error {
			_, err := client.ReviewConnectorRequest(agent, &dieterv1.ReviewConnectorRequestRequest{Code: "ABCD-EFGH-JKMN-PQRS"})
			return err
		},
		"approve": func() error {
			_, err := client.ApproveConnectorRequest(agent, &dieterv1.ApproveConnectorRequestRequest{Code: "ABCD-EFGH-JKMN-PQRS"})
			return err
		},
		"revoke": func() error {
			_, err := client.RevokeConnector(agent, &dieterv1.RevokeConnectorRequest{Id: "conn_1"})
			return err
		},
		"routing": func() error {
			_, err := client.GetConnectorRouting(agent, &dieterv1.GetConnectorRoutingRequest{})
			return err
		},
		"set routing": func() error {
			_, err := client.SetConnectorRouting(agent, &dieterv1.SetConnectorRoutingRequest{DaemonIds: []string{"dm_1"}})
			return err
		},
		"calls": func() error {
			_, err := client.ListConnectorCalls(agent, &dieterv1.ListConnectorCallsRequest{})
			return err
		},
	} {
		wantCode(t, call(), connect.CodePermissionDenied, name)
	}
	if len(trust.calls) != 0 {
		t.Fatalf("agent calls reached the trust store: %v", trust.calls)
	}

	listed, err := client.ListConnectors(t.Context(), &dieterv1.ListConnectorsRequest{})
	if err != nil || len(listed.GetConnectors()) != 1 || listed.GetConnectors()[0].GetClientHost() != "claude.ai" {
		t.Fatalf("operator list = %v, %v", listed, err)
	}
	if _, err := client.ApproveConnectorRequest(t.Context(), &dieterv1.ApproveConnectorRequestRequest{Code: "abcd"}); err != nil {
		t.Fatal(err)
	}
	if got := trust.calls[len(trust.calls)-1]; got != "approve abcd" {
		t.Fatalf("approve reached the trust store as %q", got)
	}
}

func TestConnectorsNeedAnEnrolledMachine(t *testing.T) {
	t.Parallel()
	client := newConnectorsClient(t, nil)
	_, err := client.ListConnectors(t.Context(), &dieterv1.ListConnectorsRequest{})
	wantCode(t, err, connect.CodeFailedPrecondition, "list without enrollment")
}
