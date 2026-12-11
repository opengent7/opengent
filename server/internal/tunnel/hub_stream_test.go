package tunnel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/url"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type pendingDataStream struct {
	grpc.ServerStream
	ctx   context.Context
	first *tunnelv1.DataFrame
}

func (s *pendingDataStream) Context() context.Context           { return s.ctx }
func (s *pendingDataStream) Recv() (*tunnelv1.DataFrame, error) { return s.first, nil }
func (*pendingDataStream) Send(*tunnelv1.DataFrame) error       { return nil }

func TestOpenDataAbandonedRequest(t *testing.T) {
	for _, failed := range []bool{false, true} {
		name := "connection"
		if failed {
			name = "dial error"
		}
		t.Run(name, func(t *testing.T) {
			nodeID := ids.New(ids.Node)
			cert := &x509.Certificate{
				Subject: pkix.Name{CommonName: nodeID}, SerialNumber: big.NewInt(1),
				URIs: []*url.URL{pki.NodeURI(nodeID)},
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx = peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{
				State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}},
			}})
			p := &pendingStream{nodeID: nodeID, ready: make(chan openResult), done: make(chan struct{})}
			close(p.done)
			h := NewHub(HubConfig{})
			h.pending["abandoned"] = p
			first := &tunnelv1.DataFrame{StreamId: "abandoned"}
			if failed {
				first.Error = "dial failed"
			}
			finished := make(chan error, 1)
			go func() { finished <- h.OpenData(&pendingDataStream{ctx: ctx, first: first}) }()
			select {
			case err := <-finished:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("OpenData retained a stream whose opening request had ended")
			}
		})
	}
}

func TestOpenStreamFailsFastWhenSessionCloses(t *testing.T) {
	nodeID := ids.New(ids.Instance)
	h := NewHub(HubConfig{})
	s := &session{
		nodeID:   nodeID,
		instance: true,
		send:     make(chan queuedControl, sendQueueDepth),
		done:     make(chan struct{}),
		cancel:   func() {},
	}
	h.sessions[nodeID] = s

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		_, err := h.OpenStream(ctx, nodeID, nodeID, 3774)
		errCh <- err
	}()

	// Ensure OpenStream has enqueued its control request on the stale session.
	select {
	case <-s.send:
	case <-time.After(time.Second):
		t.Fatal("OpenStream did not enqueue control message")
	}

	// Simulate the stale pre-pause session closing/being replaced.
	close(s.done)

	select {
	case err := <-errCh:
		if !errors.Is(err, ErrNodeOffline) {
			t.Fatalf("OpenStream error = %v, want ErrNodeOffline", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("OpenStream hung after session closed instead of failing fast")
	}
}

func TestAgentReconnectBreaksBackoffAndRespectsFreshGuard(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test-ca", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	agent := NewAgent(AgentConfig{
		// Closed port so connect fails immediately and enters long backoff.
		Address:    "127.0.0.1:1",
		ServerName: "localhost",
		CA:         ca.Certificate(),
		Certs:      NewMemoryCertStore(cert),
		Backoff:    Backoff{Initial: 10 * time.Second, Max: 30 * time.Second},
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()

	// Give Run a moment to enter its 10s backoff wait, then kick it and verify immediate retry/debounce.
	time.Sleep(100 * time.Millisecond)
	if !agent.Reconnect() {
		t.Fatal("expected first Reconnect during backoff to be accepted")
	}
	if agent.Reconnect() {
		t.Fatal("expected duplicate Reconnect within 2s rate-limit window to be debounced")
	}

	// Fresh session guard: an active session connected <2s ago (wall clock) must ignore Reconnect.
	agent.mu.Lock()
	agent.current = &agentSession{send: make(chan outbound, 1), done: make(chan struct{})}
	agent.connectedAt = time.Now().Round(0)
	agent.lastKickAt = time.Time{}
	agent.mu.Unlock()
	if agent.Reconnect() {
		t.Fatal("expected Reconnect on a <2s fresh session to be ignored")
	}

	// Once wall-clock session age exceeds 2s (e.g. after VM pause/resume), Reconnect is accepted.
	agent.mu.Lock()
	agent.connectedAt = time.Now().Round(0).Add(-3 * time.Second)
	agent.lastKickAt = time.Time{}
	agent.mu.Unlock()
	if !agent.Reconnect() {
		t.Fatal("expected Reconnect on a >2s old session to be accepted")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Agent.Run did not exit on cancel")
	}
}
