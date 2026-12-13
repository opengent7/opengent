package gateway

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/replay"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/telemetry"
)

type staticLeaseResolver struct {
	lease *EphemeralLeaseBinding
	calls int
}

func (r *staticLeaseResolver) ResolveEphemeralLease(_ context.Context, _, _ string) (*EphemeralLeaseBinding, error) {
	r.calls++
	return r.lease, nil
}

func TestRuntimeVerificationLeaseLocksToReplayZeroBodyCaptureAndBlocksSpoof(t *testing.T) {
	reqBody := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"verify"}]}`)
	fixture := replay.Fixture{
		FixtureVersion: "gate-b-v1",
		FixtureID:      "rv-lock-test",
		Protocol:       wire.Anthropic,
		Steps: []replay.Step{{
			Seq:                   0,
			Method:                http.MethodPost,
			Path:                  "v1/messages",
			ExpectedRequestDigest: replay.CanonicalRequestDigest(wire.Anthropic, http.MethodPost, "v1/messages", reqBody),
			ResponseBody:          `{"id":"msg_rep","type":"message","role":"assistant","content":[{"type":"text","text":"replayed"}]}`,
			Usage:                 meter.Usage{Input: 7, Output: 4},
		}},
	}
	digest, err := fixture.Digest()
	if err != nil {
		t.Fatal(err)
	}
	mem := replay.NewMemorySessionStore()
	rp := replay.New(replay.Options{Sessions: mem, Fixtures: []replay.Fixture{fixture}})

	upstreamHit := false
	e, _, sink := attemptEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		upstreamHit = true
		w.WriteHeader(http.StatusOK)
	})
	metrics := NewModelGatewayMetrics(nil)
	reg := prometheus.NewRegistry()
	if err := metrics.Register(reg); err != nil {
		t.Fatal(err)
	}
	e.proxy.ModelGateway.Metrics = metrics
	e.proxy.ModelGateway.Plugins[replay.PluginKey] = rp
	e.proxy.ModelGateway.EphemeralLeases = &staticLeaseResolver{
		lease: &EphemeralLeaseBinding{
			OwnerKind:     domain.EphemeralOwnerRuntimeVerification,
			OwnerRefID:    "rvf_lock_1",
			FixtureDigest: digest,
		},
	}

	// Send request WITH a forged X-OpenGent-Trial-Id header: must strip, increment invariant metric,
	// route ONLY to replay (never real upstream), and write ZERO body payload previews!
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		e.srv.URL+"/m/anthropic/v1/messages", strings.NewReader(string(reqBody)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-OpenGent-Trial-Id", "forged_trial_123")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 from replay", resp.StatusCode)
	}
	if upstreamHit {
		t.Fatal("real upstream was contacted by a runtime_verification ephemeral instance!")
	}
	ev := nextEvent(t, sink)
	if ev.Payload != nil {
		t.Fatalf("runtime_verification MUST hard-off body capture, got payload: %+v", ev.Payload)
	}
	if got := testutil.ToFloat64(metrics.invariants.Counter(telemetry.InvariantTrialHeaderSpoof)); got != 1 {
		t.Fatalf("trial header spoof metric = %v, want 1", got)
	}
}
