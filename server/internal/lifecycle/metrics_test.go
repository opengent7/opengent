package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func histogramSample(t *testing.T, reg *prometheus.Registry, metricName string, wantLabels map[string]string) (uint64, float64, bool) {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, mf := range families {
		if mf.GetName() != metricName {
			continue
		}
		for _, m := range mf.GetMetric() {
			if matchMetricLabels(m.GetLabel(), wantLabels) {
				h := m.GetHistogram()
				return h.GetSampleCount(), h.GetSampleSum(), true
			}
		}
	}
	return 0, 0, false
}

func matchMetricLabels(got []*dto.LabelPair, want map[string]string) bool {
	if len(got) != len(want) {
		return false
	}
	for _, lp := range got {
		if v, ok := want[lp.GetName()]; !ok || v != lp.GetValue() {
			return false
		}
	}
	return true
}

func TestStartupMetricsRegistrationAndNilSafety(t *testing.T) {
	var nilMetrics *StartupMetrics
	if err := nilMetrics.Register(prometheus.NewRegistry()); err != nil {
		t.Fatalf("nil Register: %v", err)
	}
	nilMetrics.ObservePhase(phaseConfigure, OpStart, "node", "", time.Second)
	nilMetrics.ObserveConfigureStep("put_config", 250*time.Millisecond)
	nilMetrics.ObserveStartup(OpStart, "node", "", OpStatusSucceeded, 5*time.Second)

	m := NewStartupMetrics()
	if err := m.Register(nil); err != nil {
		t.Fatalf("Register(nil): %v", err)
	}
	reg := prometheus.NewRegistry()
	if err := m.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := m.Register(reg); err == nil {
		t.Fatal("duplicate Register must return an error")
	}
}

func TestStartupMetricsLabelNormalizationAndObservations(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewStartupMetrics()
	if err := m.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Valid bounded observations.
	m.ObservePhase(phaseConfigure, OpWake, "sandbox", domain.SandboxWakeWarm, 1500*time.Millisecond)
	m.ObservePhase(phaseAwaitReady, OpStart, "kubernetes", "", 2*time.Second)
	// High-cardinality / empty / unknown values must clamp to bounded defaults.
	m.ObservePhase("ins_01secret_phase", "op_01secret_type", "tgt_01secret", "tnt_01secret", -5*time.Second)
	m.ObservePhase("", "", "", "", 500*time.Millisecond)

	m.ObserveConfigureStep("put_config", 400*time.Millisecond)
	m.ObserveConfigureStep("install_acp", 2500*time.Millisecond)
	m.ObserveConfigureStep("ins_01secret_step", -time.Second)
	m.ObserveConfigureStep("", 100*time.Millisecond)

	m.ObserveStartup(OpWake, "sandbox", domain.SandboxWakeWarm, OpStatusSucceeded, 4*time.Second)
	m.ObserveStartup(OpCreate, "docker", "", OpStatusFailed, 12*time.Second)
	m.ObserveStartup("op_01secret", "tgt_01secret", "wake_secret", "usr_01secret", 3*time.Second)

	// Verify phase series counts & sums.
	if n := testutil.CollectAndCount(reg, "opengent_lifecycle_phase_duration_seconds"); n != 4 {
		t.Fatalf("phase series count = %d, want 4", n)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_phase_duration_seconds", map[string]string{
		"phase":       phaseConfigure,
		"op_type":     OpWake,
		"target_type": "sandbox",
		"wake_kind":   domain.SandboxWakeWarm,
	}); !ok || cnt != 1 || sum != 1.5 {
		t.Fatalf("warm wake configure sample = (%d, %v, %v), want (1, 1.5, true)", cnt, sum, ok)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_phase_duration_seconds", map[string]string{
		"phase":       phaseAwaitReady,
		"op_type":     OpStart,
		"target_type": "kubernetes",
		"wake_kind":   labelNone,
	}); !ok || cnt != 1 || sum != 2.0 {
		t.Fatalf("k8s start await_ready sample = (%d, %v, %v), want (1, 2.0, true)", cnt, sum, ok)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_phase_duration_seconds", map[string]string{
		"phase":       labelUnknown,
		"op_type":     labelUnknown,
		"target_type": labelUnknown,
		"wake_kind":   labelUnknown,
	}); !ok || cnt != 1 || sum != 0 {
		t.Fatalf("unknown phase sample = (%d, %v, %v), want (1, 0, true)", cnt, sum, ok)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_phase_duration_seconds", map[string]string{
		"phase":       labelUnknown,
		"op_type":     labelUnknown,
		"target_type": labelUnknown,
		"wake_kind":   labelNone,
	}); !ok || cnt != 1 || sum != 0.5 {
		t.Fatalf("empty-labels phase sample = (%d, %v, %v), want (1, 0.5, true)", cnt, sum, ok)
	}

	// Verify configure step series.
	if n := testutil.CollectAndCount(reg, "opengent_lifecycle_configure_step_duration_seconds"); n != 3 {
		t.Fatalf("configure step series count = %d, want 3", n)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_configure_step_duration_seconds", map[string]string{
		"step": "put_config",
	}); !ok || cnt != 1 || sum != 0.4 {
		t.Fatalf("put_config sample = (%d, %v, %v), want (1, 0.4, true)", cnt, sum, ok)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_configure_step_duration_seconds", map[string]string{
		"step": labelUnknown,
	}); !ok || cnt != 2 || sum != 0.1 {
		t.Fatalf("unknown configure step sample = (%d, %v, %v), want (2, 0.1, true)", cnt, sum, ok)
	}

	// Verify startup series.
	if n := testutil.CollectAndCount(reg, "opengent_lifecycle_startup_duration_seconds"); n != 3 {
		t.Fatalf("startup series count = %d, want 3", n)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_startup_duration_seconds", map[string]string{
		"op_type":     OpWake,
		"target_type": "sandbox",
		"wake_kind":   domain.SandboxWakeWarm,
		"outcome":     OpStatusSucceeded,
	}); !ok || cnt != 1 || sum != 4.0 {
		t.Fatalf("warm wake startup sample = (%d, %v, %v), want (1, 4.0, true)", cnt, sum, ok)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_startup_duration_seconds", map[string]string{
		"op_type":     labelUnknown,
		"target_type": labelUnknown,
		"wake_kind":   labelUnknown,
		"outcome":     labelUnknown,
	}); !ok || cnt != 1 || sum != 3.0 {
		t.Fatalf("unknown startup sample = (%d, %v, %v), want (1, 3.0, true)", cnt, sum, ok)
	}

	// Ensure no high-cardinality / secret strings leaked into any Prometheus label value.
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, mf := range families {
		for _, metric := range mf.GetMetric() {
			for _, lp := range metric.GetLabel() {
				if strings.Contains(lp.GetValue(), "secret") || strings.Contains(lp.GetValue(), "_01") {
					t.Fatalf("high-cardinality label leaked in %s: %s=%q", mf.GetName(), lp.GetName(), lp.GetValue())
				}
			}
		}
	}
}

type noopTxStore struct{}

func (noopTxStore) WithScope(context.Context, store.Scope, func(*sqlc.Queries) error) error {
	return nil
}

func (noopTxStore) WithScopeTx(context.Context, store.Scope, func(*sqlc.Queries, pgx.Tx) error) error {
	return nil
}

type warmSandboxStubProvider struct {
	dial func(context.Context) (net.Conn, error)
	caps provider.Capabilities
}

func (p *warmSandboxStubProvider) Ensure(context.Context, provider.EnsureRequest) error { return nil }

func (p *warmSandboxStubProvider) Stop(context.Context, provider.StopRequest) error { return nil }

func (p *warmSandboxStubProvider) Delete(context.Context, provider.DeleteRequest) error { return nil }

func (p *warmSandboxStubProvider) Dial(ctx context.Context, _ provider.Instance, _ uint32) (net.Conn, error) {
	return p.dial(ctx)
}
func (p *warmSandboxStubProvider) Capabilities() provider.Capabilities { return p.caps }

func TestControllerEmitsPhaseAndStartupMetricsAndStructuredLogs(t *testing.T) {
	origNow := timeNow
	t.Cleanup(func() { timeNow = origNow })
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	timeNow = func() time.Time { return now }

	reg := prometheus.NewRegistry()
	metrics := NewStartupMetrics()
	if err := metrics.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	logs := &bytes.Buffer{}
	st := &phaseStore{}
	c := NewController(Options{
		Logger:  slog.New(slog.NewJSONHandler(logs, nil)),
		Store:   st,
		Metrics: metrics,
	})

	nodeInst := sqlc.AgentInstance{
		ID:       "ins_node",
		TenantID: "tnt_test",
		NodeID:   pgtype.Text{String: "nod_1", Valid: true},
	}

	// 1. Phase transition via setPhaseFor records phase histogram + structured log.
	opStart := sqlc.Operation{
		ID:             "op_start_1",
		TenantID:       "tnt_test",
		InstanceID:     "ins_node",
		Type:           OpStart,
		Phase:          phaseConfigure,
		PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-2500 * time.Millisecond), Valid: true},
		CreatedAt:      pgtype.Timestamptz{Time: now.Add(-10 * time.Second), Valid: true},
	}
	if _, err := c.setPhaseFor(context.Background(), opStart, nodeInst, phaseAwaitReady, 0); err != nil {
		t.Fatalf("setPhaseFor: %v", err)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_phase_duration_seconds", map[string]string{
		"phase":       phaseConfigure,
		"op_type":     OpStart,
		"target_type": "node",
		"wake_kind":   labelNone,
	}); !ok || cnt != 1 || sum != 2.5 {
		t.Fatalf("setPhaseFor phase metric = (%d, %v, %v), want (1, 2.5, true)", cnt, sum, ok)
	}
	if !strings.Contains(logs.String(), `"msg":"lifecycle phase completed"`) ||
		!strings.Contains(logs.String(), `"phase":"configure"`) ||
		!strings.Contains(logs.String(), `"next_phase":"await_ready"`) ||
		!strings.Contains(logs.String(), `"elapsed_ms":2500`) {
		t.Fatalf("missing structured phase completion log:\n%s", logs.String())
	}

	// 2. Startup failure via fail() records both phase duration and startup duration.
	opFail := sqlc.Operation{
		ID:             "op_start_fail",
		TenantID:       "tnt_test",
		InstanceID:     "ins_node",
		Type:           OpStart,
		Phase:          phaseAwaitReady,
		PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-4 * time.Second), Valid: true},
		CreatedAt:      pgtype.Timestamptz{Time: now.Add(-15 * time.Second), Valid: true},
	}
	if _, err := c.fail(context.Background(), opFail, nodeInst, ReasonRuntimeNotReady, "timed out"); err != nil {
		t.Fatalf("fail: %v", err)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_startup_duration_seconds", map[string]string{
		"op_type":     OpStart,
		"target_type": "node",
		"wake_kind":   labelNone,
		"outcome":     OpStatusFailed,
	}); !ok || cnt != 1 || sum != 15.0 {
		t.Fatalf("fail startup metric = (%d, %v, %v), want (1, 15.0, true)", cnt, sum, ok)
	}

	// 3. Non-startup operation failure via fail() records phase duration but NOT startup duration.
	opStopFail := sqlc.Operation{
		ID:             "op_stop_fail",
		TenantID:       "tnt_test",
		InstanceID:     "ins_node",
		Type:           OpStop,
		Phase:          phaseAwaitStop,
		PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-3 * time.Second), Valid: true},
		CreatedAt:      pgtype.Timestamptz{Time: now.Add(-5 * time.Second), Valid: true},
	}
	if _, err := c.fail(context.Background(), opStopFail, nodeInst, ReasonNodeTimeout, "stop timeout"); err != nil {
		t.Fatalf("fail stop: %v", err)
	}
	if _, _, ok := histogramSample(t, reg, "opengent_lifecycle_startup_duration_seconds", map[string]string{
		"op_type":     OpStop,
		"target_type": "node",
		"wake_kind":   labelNone,
		"outcome":     OpStatusFailed,
	}); ok {
		t.Fatal("non-startup op OpStop must not record opengent_lifecycle_startup_duration_seconds")
	}

	// 4. finishOp on startup op (e.g. gone instance) records both phase and startup duration.
	opGone := sqlc.Operation{
		ID:             "op_create_gone",
		TenantID:       "tnt_test",
		InstanceID:     "ins_gone",
		Type:           OpCreate,
		Phase:          phaseSchedule,
		PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-1 * time.Second), Valid: true},
		CreatedAt:      pgtype.Timestamptz{Time: now.Add(-6 * time.Second), Valid: true},
	}
	if _, err := c.finishOp(context.Background(), opGone, OpStatusFailed, ReasonInstanceNotFound, "gone"); err != nil {
		t.Fatalf("finishOp: %v", err)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_startup_duration_seconds", map[string]string{
		"op_type":     OpCreate,
		"target_type": labelUnknown,
		"wake_kind":   labelNone,
		"outcome":     OpStatusFailed,
	}); !ok || cnt != 1 || sum != 6.0 {
		t.Fatalf("finishOp startup metric = (%d, %v, %v), want (1, 6.0, true)", cnt, sum, ok)
	}

	// 5. running() on warm sandbox OpWake records phase duration and succeeded startup duration.
	warmCtrl := NewController(Options{
		Logger:  slog.New(slog.NewJSONHandler(logs, nil)),
		Store:   noopTxStore{},
		Metrics: metrics,
		ProviderFor: func(context.Context, sqlc.AgentInstance) Provider {
			return &warmSandboxStubProvider{caps: provider.Capabilities{Hibernate: provider.HibernatePause, Nodes: false}}
		},
	})
	sandboxInst := sqlc.AgentInstance{
		ID:       "ins_sb",
		TenantID: "tnt_test",
		TargetID: pgtype.Text{String: "tgt_e2b", Valid: true},
	}
	opWake := sqlc.Operation{
		ID:             "op_wake_warm",
		TenantID:       "tnt_test",
		InstanceID:     "ins_sb",
		Type:           OpWake,
		Phase:          phaseAwaitReady,
		PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-750 * time.Millisecond), Valid: true},
		CreatedAt:      pgtype.Timestamptz{Time: now.Add(-3200 * time.Millisecond), Valid: true},
	}
	if n, err := warmCtrl.running(context.Background(), opWake, sandboxInst); err != nil || !n.done {
		t.Fatalf("running: next=%+v err=%v", n, err)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_phase_duration_seconds", map[string]string{
		"phase":       phaseAwaitReady,
		"op_type":     OpWake,
		"target_type": "sandbox",
		"wake_kind":   domain.SandboxWakeWarm,
	}); !ok || cnt != 1 || sum != 0.75 {
		t.Fatalf("running phase metric = (%d, %v, %v), want (1, 0.75, true)", cnt, sum, ok)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_startup_duration_seconds", map[string]string{
		"op_type":     OpWake,
		"target_type": "sandbox",
		"wake_kind":   domain.SandboxWakeWarm,
		"outcome":     OpStatusSucceeded,
	}); !ok || cnt != 1 || sum != 3.2 {
		t.Fatalf("running startup metric = (%d, %v, %v), want (1, 3.2, true)", cnt, sum, ok)
	}

	// 6. configure() records put_config step duration on success.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/status":
			_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{})
		case "/v1/config":
			now = now.Add(600 * time.Millisecond)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgCtrl, _, _ := drainController(t, nil)
	cfgCtrl.o.Metrics = metrics
	cfgCtrl.o.PlatformCert = srv.TLS.Certificates[0]
	cfgCtrl.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider {
		return &warmSandboxStubProvider{
			caps: provider.Capabilities{Hibernate: provider.HibernateStop, Nodes: true},
			dial: func(ctx context.Context) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
			},
		}
	}
	opCfg := sqlc.Operation{
		ID:             "op_cfg_metric",
		TenantID:       "tnt_test",
		InstanceID:     "ins_node",
		Type:           OpStart,
		Phase:          phaseConfigure,
		PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-1 * time.Second), Valid: true},
	}
	if _, err := cfgCtrl.configure(context.Background(), opCfg, nodeInst); err != nil {
		t.Fatalf("configure: %v", err)
	}
	if cnt, sum, ok := histogramSample(t, reg, "opengent_lifecycle_configure_step_duration_seconds", map[string]string{
		"step": "put_config",
	}); !ok || cnt != 1 || sum != 0.6 {
		t.Fatalf("put_config step metric = (%d, %v, %v), want (1, 0.6, true)", cnt, sum, ok)
	}
}
