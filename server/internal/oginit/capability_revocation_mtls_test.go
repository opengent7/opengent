package oginit_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

type supervisor struct {
	server *oginit.Server
}

func (s supervisor) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	res := s.server.Handle(ctx, req)
	return &res, nil
}

func serveRevocationAgent(t *testing.T, init supervisor) *runtimeagent.Client {
	t.Helper()
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	require.NoError(t, err)
	cert, err := ca.IssuePlatformClient("control-plane", time.Hour)
	require.NoError(t, err)
	agent, err := runtimeagent.New(runtimeagent.Config{
		ControlAddr: "127.0.0.1:0", ForwardAddr: "127.0.0.1:0", CA: ca.Certificate(), Init: init,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	require.NoError(t, err)
	require.NoError(t, agent.Listen())
	_, control := agent.Addrs()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- agent.Serve(ctx) }()
	client := &runtimeagent.Client{Cert: cert, Dial: func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", control)
	}}
	t.Cleanup(func() {
		client.Close()
		cancel()
		require.NoError(t, <-done)
	})
	return client
}

func TestCapabilityRevocationMTLSRecovery(t *testing.T) {
	t.Parallel()
	s, _ := oginit.NewRevocationTestServer(t)
	init := supervisor{server: s}
	client := serveRevocationAgent(t, init)
	ctx := t.Context()
	cfg := runtimeagent.ConfigRequest{RunOpID: "run-1", ConfigSeq: 4, PolicyGeneration: 3, Capabilities: &runtimeagent.Capabilities{Revision: 7}}
	started, err := client.PutConfigWithResult(ctx, cfg)
	require.NoError(t, err)
	require.NotNil(t, started.PolicyReceipt)
	require.True(t, started.PolicyReceipt.Loaded)
	rev := domain.CapabilityRevocation{RunOpID: cfg.RunOpID, ConfigSeq: cfg.ConfigSeq, BootEpoch: started.OgInitBootEpoch, PolicyGeneration: cfg.PolicyGeneration, CapabilityRevision: cfg.Capabilities.Revision}
	stale := rev
	stale.BootEpoch = "stale"
	var conflict *runtimeagent.StatusError
	require.ErrorAs(t, client.RevokeCapabilities(ctx, stale), &conflict)
	require.Equal(t, http.StatusConflict, conflict.Code)
	require.NoError(t, client.RevokeCapabilities(ctx, rev))
	st, err := client.Status(ctx)
	require.NoError(t, err)
	require.True(t, st.RuntimeRunning)
	require.False(t, st.ConfigApplied)
	require.NotNil(t, st.PolicyReceipt)
	require.False(t, st.PolicyReceipt.Loaded)
	fresh := serveRevocationAgent(t, init)
	require.NoError(t, fresh.RevokeCapabilities(ctx, rev))
	cfg.AllowWarm = true
	_, err = fresh.PutConfigWithResult(ctx, cfg)
	require.Error(t, err)
	cfg.AllowWarm = false
	cfg.RunOpID = "run-2"
	cfg.ConfigSeq++
	cfg.Capabilities.Revision++
	recovered, err := fresh.PutConfigWithResult(ctx, cfg)
	require.NoError(t, err)
	require.False(t, recovered.Warm)
	require.NotNil(t, recovered.PolicyReceipt)
	require.True(t, recovered.PolicyReceipt.Loaded)
	require.ErrorAs(t, client.RevokeCapabilities(ctx, rev), &conflict)
	require.Equal(t, http.StatusConflict, conflict.Code)
	st, err = fresh.Status(ctx)
	require.NoError(t, err)
	require.True(t, st.ConfigApplied)
	require.Equal(t, recovered.PolicyReceipt, st.PolicyReceipt)
}
