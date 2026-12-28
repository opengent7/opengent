package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type trackingTxStore struct {
	txCalls int
}

func (s *trackingTxStore) WithScope(context.Context, store.Scope, func(*sqlc.Queries) error) error {
	s.txCalls++
	return nil
}

func (s *trackingTxStore) WithScopeTx(context.Context, store.Scope, func(*sqlc.Queries, pgx.Tx) error) error {
	s.txCalls++
	return nil
}

func TestAwaitReadyGenerationScoped(t *testing.T) {
	origNow := timeNow
	t.Cleanup(func() { timeNow = origNow })
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	timeNow = func() time.Time { return now }

	inst := sqlc.AgentInstance{
		ID:       "ins_gen",
		TenantID: "tnt_test",
		NodeID:   pgtype.Text{String: "nod_1", Valid: true},
	}

	newAwaitCtrl := func(t *testing.T, status runtimeagent.StatusResponse, st Store) *Controller {
		t.Helper()
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/status" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(status)
		}))
		t.Cleanup(srv.Close)
		logs := &bytes.Buffer{}
		return NewController(Options{
			Logger:       slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			Store:        st,
			PlatformCert: srv.TLS.Certificates[0],
			ReadyTimeout: 5 * time.Minute,
			PollInterval: 10 * time.Millisecond,
			ProviderFor: func(context.Context, sqlc.AgentInstance) Provider {
				return &warmSandboxStubProvider{
					caps: provider.Capabilities{Hibernate: provider.HibernateStop, Nodes: true},
					dial: func(ctx context.Context) (net.Conn, error) {
						var d net.Dialer
						return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
					},
				}
			},
		})
	}

	t.Run("ignores stale DrainRunID even when Ready is true", func(t *testing.T) {
		st := &trackingTxStore{}
		c := newAwaitCtrl(t, runtimeagent.StatusResponse{Ready: true, DrainRunID: "op_old_gen"}, st)
		op := sqlc.Operation{
			ID:             "op_new_gen",
			TenantID:       "tnt_test",
			InstanceID:     inst.ID,
			Type:           OpStart,
			Phase:          phaseAwaitReady,
			PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Second), Valid: true},
		}
		n, err := c.awaitReady(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("awaitReady: %v", err)
		}
		if n.done || n.wait == 0 || st.txCalls != 0 {
			t.Fatalf("stale DrainRunID must keep polling without calling running(): next=%+v txCalls=%d", n, st.txCalls)
		}
	})

	t.Run("stale DrainRunID fails once ReadyTimeout is exceeded", func(t *testing.T) {
		st := &phaseStore{}
		c := newAwaitCtrl(t, runtimeagent.StatusResponse{Ready: true, DrainRunID: "op_old_gen"}, st)
		op := sqlc.Operation{
			ID:             "op_new_gen",
			TenantID:       "tnt_test",
			InstanceID:     inst.ID,
			Type:           OpStart,
			Phase:          phaseAwaitReady,
			PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-6 * time.Minute), Valid: true},
		}
		n, err := c.awaitReady(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("awaitReady: %v", err)
		}
		if !n.done || st.finishedCode != ReasonRuntimeNotReady {
			t.Fatalf("expected timeout failure with %s, got next=%+v finishedCode=%q", ReasonRuntimeNotReady, n, st.finishedCode)
		}
	})

	t.Run("accepts empty DrainRunID for backward compatibility with older runtimes", func(t *testing.T) {
		st := &trackingTxStore{}
		c := newAwaitCtrl(t, runtimeagent.StatusResponse{Ready: true, DrainRunID: ""}, st)
		op := sqlc.Operation{
			ID:             "op_legacy_ok",
			TenantID:       "tnt_test",
			InstanceID:     inst.ID,
			Type:           OpStart,
			Phase:          phaseAwaitReady,
			PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Second), Valid: true},
		}
		n, err := c.awaitReady(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("awaitReady: %v", err)
		}
		if !n.done || st.txCalls != 1 {
			t.Fatalf("empty DrainRunID with Ready=true must succeed: next=%+v txCalls=%d", n, st.txCalls)
		}
	})

	t.Run("accepts matching DrainRunID when Ready is true", func(t *testing.T) {
		st := &trackingTxStore{}
		c := newAwaitCtrl(t, runtimeagent.StatusResponse{Ready: true, DrainRunID: "op_match"}, st)
		op := sqlc.Operation{
			ID:             "op_match",
			TenantID:       "tnt_test",
			InstanceID:     inst.ID,
			Type:           OpStart,
			Phase:          phaseAwaitReady,
			PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Second), Valid: true},
		}
		n, err := c.awaitReady(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("awaitReady: %v", err)
		}
		if !n.done || st.txCalls != 1 {
			t.Fatalf("matching DrainRunID with Ready=true must succeed: next=%+v txCalls=%d", n, st.txCalls)
		}
	})
}

func TestDetectStartupCrash(t *testing.T) {
	intPtr := func(v int) *int { return &v }

	tests := []struct {
		name         string
		opID         string
		drainRunID   string
		runRestarts  int
		lastExitCode *int
		wantCrash    bool
		wantMsg      string
	}{
		{
			name:         "empty opID never triggers",
			opID:         "",
			drainRunID:   "",
			runRestarts:  10,
			lastExitCode: intPtr(t3ExitCodeIncompatibleDatabase),
			wantCrash:    false,
		},
		{
			name:         "empty drainRunID (old runtime) never triggers",
			opID:         "op_1",
			drainRunID:   "",
			runRestarts:  10,
			lastExitCode: intPtr(t3ExitCodeIncompatibleDatabase),
			wantCrash:    false,
		},
		{
			name:         "mismatched drainRunID ignores stale generation crash",
			opID:         "op_new",
			drainRunID:   "op_old",
			runRestarts:  10,
			lastExitCode: intPtr(t3ExitCodeIncompatibleDatabase),
			wantCrash:    false,
		},
		{
			name:         "incompatible database exit code 76 fails fast immediately",
			opID:         "op_1",
			drainRunID:   "op_1",
			runRestarts:  0,
			lastExitCode: intPtr(t3ExitCodeIncompatibleDatabase),
			wantCrash:    true,
			wantMsg:      "the runtime exited with an unrecoverable database error",
		},
		{
			name:         "exit code 126 fails fast immediately",
			opID:         "op_1",
			drainRunID:   "op_1",
			runRestarts:  0,
			lastExitCode: intPtr(126),
			wantCrash:    true,
			wantMsg:      "the runtime executable failed to start",
		},
		{
			name:         "exit code 127 fails fast immediately",
			opID:         "op_1",
			drainRunID:   "op_1",
			runRestarts:  0,
			lastExitCode: intPtr(127),
			wantCrash:    true,
			wantMsg:      "the runtime executable failed to start",
		},
		{
			name:         "transient restarts below threshold do not fail fast",
			opID:         "op_1",
			drainRunID:   "op_1",
			runRestarts:  startupMaxBootRestarts - 1,
			lastExitCode: intPtr(1),
			wantCrash:    false,
		},
		{
			name:         "nil exit code below threshold does not fail fast",
			opID:         "op_1",
			drainRunID:   "op_1",
			runRestarts:  1,
			lastExitCode: nil,
			wantCrash:    false,
		},
		{
			name:         "restarts reaching threshold fails fast",
			opID:         "op_1",
			drainRunID:   "op_1",
			runRestarts:  startupMaxBootRestarts,
			lastExitCode: intPtr(1),
			wantCrash:    true,
			wantMsg:      "the runtime crashed repeatedly during startup",
		},
		{
			name:         "restarts above threshold with nil exit code fails fast",
			opID:         "op_1",
			drainRunID:   "op_1",
			runRestarts:  startupMaxBootRestarts + 2,
			lastExitCode: nil,
			wantCrash:    true,
			wantMsg:      "the runtime crashed repeatedly during startup",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotCrash, gotMsg := detectStartupCrash(tc.opID, tc.drainRunID, tc.runRestarts, tc.lastExitCode)
			if gotCrash != tc.wantCrash || gotMsg != tc.wantMsg {
				t.Fatalf("detectStartupCrash(%q, %q, %d, %v) = (%v, %q), want (%v, %q)",
					tc.opID, tc.drainRunID, tc.runRestarts, tc.lastExitCode, gotCrash, gotMsg, tc.wantCrash, tc.wantMsg)
			}
		})
	}
}

func TestConfigureAllowWarmSameRunOpIDAdoption(t *testing.T) {
	now := timeNow()
	ts := pgtype.Timestamptz{Time: now, Valid: true}

	tests := []struct {
		name          string
		opType        string
		opID          string
		drainRunID    string
		hibernateMode string
		modelRestart  bool
		capRestart    bool
		wantAllowWarm bool
		staleImage    bool
	}{
		{name: "first generation retries concurrent cold start", opType: OpStart, opID: "op_stale_start", hibernateMode: provider.HibernateStop, staleImage: true},
		{name: "first generation retries concurrent wake", opType: OpWake, opID: "op_stale_wake", hibernateMode: provider.HibernatePause, staleImage: true, wantAllowWarm: true},
		{
			name:          "retried OpStart with matching DrainRunID adopts warm runtime",
			opType:        OpStart,
			opID:          "op_retry_start",
			drainRunID:    "op_retry_start",
			hibernateMode: provider.HibernateStop,
			wantAllowWarm: true,
		},
		{
			name:          "retried OpCreate with matching DrainRunID adopts warm runtime",
			opType:        OpCreate,
			opID:          "op_retry_create",
			drainRunID:    "op_retry_create",
			hibernateMode: provider.HibernateStop,
			wantAllowWarm: true,
		},
		{
			name:          "cold OpWake with matching DrainRunID adopts warm runtime",
			opType:        OpWake,
			opID:          "op_retry_cold_wake",
			drainRunID:    "op_retry_cold_wake",
			hibernateMode: provider.HibernateStop,
			wantAllowWarm: true,
		},
		{
			name:          "mismatched DrainRunID keeps AllowWarm false",
			opType:        OpStart,
			opID:          "op_cur",
			drainRunID:    "op_prev",
			hibernateMode: provider.HibernateStop,
			wantAllowWarm: false,
		},
		{
			name:          "empty DrainRunID keeps AllowWarm false on cold start",
			opType:        OpStart,
			opID:          "op_cur",
			drainRunID:    "",
			hibernateMode: provider.HibernateStop,
			wantAllowWarm: false,
		},
		{
			name:          "ModelRestartRequiredAt forces AllowWarm false despite matching DrainRunID",
			opType:        OpStart,
			opID:          "op_model_restart",
			drainRunID:    "op_model_restart",
			hibernateMode: provider.HibernateStop,
			modelRestart:  true,
			wantAllowWarm: false,
		},
		{
			name:          "CapabilityRestartRequiredAt forces AllowWarm false despite matching DrainRunID",
			opType:        OpCreate,
			opID:          "op_cap_restart",
			drainRunID:    "op_cap_restart",
			hibernateMode: provider.HibernateStop,
			capRestart:    true,
			wantAllowWarm: false,
		},
		{
			name:          "warm sandbox OpWake stays AllowWarm true even with mismatched DrainRunID",
			opType:        OpWake,
			opID:          "op_warm_wake",
			drainRunID:    "op_previous_run",
			hibernateMode: provider.HibernatePause,
			wantAllowWarm: true,
		},
		{
			name:          "warm sandbox OpWake stays AllowWarm true with empty DrainRunID",
			opType:        OpWake,
			opID:          "op_warm_wake_empty",
			drainRunID:    "",
			hibernateMode: provider.HibernatePause,
			wantAllowWarm: true,
		},
		{
			name:          "warm sandbox OpWake respects ModelRestartRequiredAt",
			opType:        OpWake,
			opID:          "op_warm_wake_model",
			drainRunID:    "",
			hibernateMode: provider.HibernatePause,
			modelRestart:  true,
			wantAllowWarm: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotReq runtimeagent.ConfigRequest
			gotConfig := false
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/status":
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
						Ready:      true,
						DrainRunID: tc.drainRunID,
						Manifest: &domain.RuntimeManifest{
							Schema: 1, Version: "2", T3Version: "1", CLIs: map[string]string{"codex": "release_1"},
						},
					})
				case "/v1/config":
					if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					gotConfig = true
					w.WriteHeader(http.StatusNoContent)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			c, st, _ := drainController(t, nil)
			calls := 0
			c.o.Config = func(_ context.Context, _ sqlc.AgentInstance, opts ConfigOptions) (runtimeagent.ConfigRequest, error) {
				calls++
				if tc.staleImage && calls == 1 {
					return runtimeagent.ConfigRequest{}, runtimeagent.ErrStaleCapabilities
				}
				if opts.ImageManifest.ImageCLIInventory()["codex"] != "release_1" {
					t.Error("configuration missed the current runtime CLI inventory")
				}
				return runtimeagent.ConfigRequest{}, nil
			}
			c.o.PlatformCert = srv.TLS.Certificates[0]
			c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider {
				return &warmSandboxStubProvider{
					caps: provider.Capabilities{Hibernate: tc.hibernateMode, Nodes: tc.hibernateMode == provider.HibernateStop},
					dial: func(ctx context.Context) (net.Conn, error) {
						var d net.Dialer
						return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
					},
				}
			}

			inst := sqlc.AgentInstance{
				ID:       "ins_warm",
				TenantID: "tnt_test",
				TargetID: pgtype.Text{String: "tgt_1", Valid: true},
			}
			if tc.hibernateMode == provider.HibernateStop {
				inst.NodeID = pgtype.Text{String: "nod_1", Valid: true}
			}
			if tc.modelRestart {
				inst.ModelRestartRequiredAt = ts
			}
			if tc.capRestart {
				inst.CapabilityRestartRequiredAt = ts
			}
			op := sqlc.Operation{
				ID:             tc.opID,
				TenantID:       "tnt_test",
				InstanceID:     inst.ID,
				Type:           tc.opType,
				Phase:          phaseConfigure,
				PhaseStartedAt: ts,
			}

			if tc.staleImage {
				retry, err := c.configure(t.Context(), op, inst)
				if err != nil || retry.done || retry.wait <= 0 || gotConfig || len(st.phases) > 0 {
					t.Fatalf("stale startup: next=%+v err=%v sent=%t phases=%v", retry, err, gotConfig, st.phases)
				}
			}
			n, err := c.configure(context.Background(), op, inst)
			if err != nil {
				t.Fatalf("configure: %v", err)
			}
			if n.done || n.wait != 0 {
				t.Fatalf("configure next = %+v, want proceed", n)
			}
			if !gotConfig {
				t.Fatal("PUT /v1/config was not called")
			}
			if gotReq.AllowWarm != tc.wantAllowWarm {
				t.Fatalf("PUT /v1/config AllowWarm = %v, want %v", gotReq.AllowWarm, tc.wantAllowWarm)
			}
			if len(st.phases) != 1 || st.phases[0] != phaseAwaitReady {
				t.Fatalf("phases = %v, want [%s]", st.phases, phaseAwaitReady)
			}
		})
	}
}

func TestAwaitReadyEarlyCrashFailFast(t *testing.T) {
	origNow := timeNow
	t.Cleanup(func() { timeNow = origNow })
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	timeNow = func() time.Time { return now }

	intPtr := func(v int) *int { return &v }
	inst := sqlc.AgentInstance{
		ID:       "ins_crash",
		TenantID: "tnt_test",
		NodeID:   pgtype.Text{String: "nod_1", Valid: true},
	}

	newCtrl := func(t *testing.T, status runtimeagent.StatusResponse, st Store) *Controller {
		t.Helper()
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(status)
		}))
		t.Cleanup(srv.Close)
		return NewController(Options{
			Logger:       slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
			Store:        st,
			PlatformCert: srv.TLS.Certificates[0],
			ReadyTimeout: 5 * time.Minute,
			PollInterval: 10 * time.Millisecond,
			ProviderFor: func(context.Context, sqlc.AgentInstance) Provider {
				return &warmSandboxStubProvider{
					caps: provider.Capabilities{Hibernate: provider.HibernateStop, Nodes: true},
					dial: func(ctx context.Context) (net.Conn, error) {
						var d net.Dialer
						return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
					},
				}
			},
		})
	}

	t.Run("fatal exit code 76 fails fast before ReadyTimeout", func(t *testing.T) {
		st := &phaseStore{}
		c := newCtrl(t, runtimeagent.StatusResponse{
			Ready:        false,
			DrainRunID:   "op_fatal",
			RunRestarts:  1,
			LastExitCode: intPtr(t3ExitCodeIncompatibleDatabase),
		}, st)
		op := sqlc.Operation{
			ID:             "op_fatal",
			TenantID:       "tnt_test",
			InstanceID:     inst.ID,
			Type:           OpStart,
			Phase:          phaseAwaitReady,
			PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Second), Valid: true},
		}
		n, err := c.awaitReady(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("awaitReady: %v", err)
		}
		if !n.done || st.finishedCode != ReasonRuntimeNotReady {
			t.Fatalf("expected immediate fail-fast with %s, got next=%+v code=%q", ReasonRuntimeNotReady, n, st.finishedCode)
		}
	})

	t.Run("repeated boot restarts fail fast before ReadyTimeout", func(t *testing.T) {
		st := &phaseStore{}
		c := newCtrl(t, runtimeagent.StatusResponse{
			Ready:        false,
			DrainRunID:   "op_loop",
			RunRestarts:  startupMaxBootRestarts,
			LastExitCode: intPtr(1),
		}, st)
		op := sqlc.Operation{
			ID:             "op_loop",
			TenantID:       "tnt_test",
			InstanceID:     inst.ID,
			Type:           OpStart,
			Phase:          phaseAwaitReady,
			PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-4 * time.Second), Valid: true},
		}
		n, err := c.awaitReady(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("awaitReady: %v", err)
		}
		if !n.done || st.finishedCode != ReasonRuntimeNotReady {
			t.Fatalf("expected crash-loop fail-fast with %s, got next=%+v code=%q", ReasonRuntimeNotReady, n, st.finishedCode)
		}
	})

	t.Run("stale DrainRunID crash does not fail current operation", func(t *testing.T) {
		st := &phaseStore{}
		c := newCtrl(t, runtimeagent.StatusResponse{
			Ready:        false,
			DrainRunID:   "op_old",
			RunRestarts:  10,
			LastExitCode: intPtr(t3ExitCodeIncompatibleDatabase),
		}, st)
		op := sqlc.Operation{
			ID:             "op_cur",
			TenantID:       "tnt_test",
			InstanceID:     inst.ID,
			Type:           OpStart,
			Phase:          phaseAwaitReady,
			PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Second), Valid: true},
		}
		n, err := c.awaitReady(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("awaitReady: %v", err)
		}
		if n.done || st.finishedCode != "" {
			t.Fatalf("stale generation crash must keep polling, got next=%+v code=%q", n, st.finishedCode)
		}
	})
}

func TestConfigureObservesRuntimeSubStepTimings(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	ts := pgtype.Timestamptz{Time: now, Valid: true}
	ms := func(v int64) *int64 { return &v }

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/status":
			_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{Ready: false})
		case "/v1/config":
			_ = json.NewEncoder(w).Encode(runtimeagent.SyncResult{
				Timings: &oginit.ConfigureTimings{
					ACPInstallMS:   nil,
					CLIOverrideMS:  ms(45),
					ScrubMS:        ms(0),
					FilesSecretsMS: ms(18),
					CapSyncMS:      ms(90),
					StartRuntimeMS: ms(30),
					TotalMS:        ms(320),
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	reg := prometheus.NewRegistry()
	metrics := NewStartupMetrics()
	if err := metrics.Register(reg); err != nil {
		t.Fatalf("Register metrics: %v", err)
	}

	c, _, _ := drainController(t, nil)
	c.o.Metrics = metrics
	c.o.PlatformCert = srv.TLS.Certificates[0]
	c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider {
		return &warmSandboxStubProvider{
			caps: provider.Capabilities{Hibernate: provider.HibernateStop, Nodes: true},
			dial: func(ctx context.Context) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
			},
		}
	}

	inst := sqlc.AgentInstance{
		ID:       "ins_timings",
		TenantID: "tnt_test",
		NodeID:   pgtype.Text{String: "nod_1", Valid: true},
	}
	op := sqlc.Operation{
		ID:             "op_timings",
		TenantID:       "tnt_test",
		InstanceID:     inst.ID,
		Type:           OpStart,
		Phase:          phaseConfigure,
		PhaseStartedAt: ts,
	}
	n, err := c.configure(context.Background(), op, inst)
	if err != nil || n.done || n.wait != 0 {
		t.Fatalf("configure = (%+v, %v), want proceed", n, err)
	}

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	observed := map[string]uint64{}
	for _, mf := range mfs {
		if mf.GetName() != "opengent_lifecycle_configure_step_duration_seconds" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "step" {
					observed[lp.GetValue()] = m.GetHistogram().GetSampleCount()
				}
			}
		}
	}
	for _, step := range []string{"put_config", "cli_override", "scrub", "files_secrets", "cap_sync", "start_runtime", "total"} {
		if observed[step] != 1 {
			t.Fatalf("configure step %q count = %d, want 1 (all=%v)", step, observed[step], observed)
		}
	}
	if observed["acp_install"] != 0 {
		t.Fatalf("nil skipped step acp_install must not be observed: %v", observed)
	}
	if observed[labelUnknown] != 0 {
		t.Fatalf("unexpected unknown step observation: %v", observed)
	}
}

func TestConfigForIgnoresDrainRunIDChangeOnSameOpRetry(t *testing.T) {
	var builds int
	c := NewController(Options{
		Logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		Config: func(context.Context, sqlc.AgentInstance, ConfigOptions) (runtimeagent.ConfigRequest, error) {
			builds++
			return runtimeagent.ConfigRequest{Env: map[string]string{"A": "1"}}, nil
		},
	})
	inst := sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", Name: "dev"}
	if _, err := c.configFor(context.Background(), "op_retry_1", inst, ConfigOptions{Substitute: true, DrainRunID: ""}); err != nil {
		t.Fatalf("first configFor: %v", err)
	}
	if _, err := c.configFor(context.Background(), "op_retry_1", inst, ConfigOptions{Substitute: true, DrainRunID: "op_retry_1"}); err != nil {
		t.Fatalf("second configFor: %v", err)
	}
	if builds != 1 {
		t.Fatalf("ConfigSource called %d times, want 1 (DrainRunID change must not evict cache)", builds)
	}
}

type invokeScopeStore struct{}

func (invokeScopeStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(nil)
}

func (invokeScopeStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(nil, nil)
}

func TestMetricsLabelsUseTargetTypeForAndNeverDecryptSandboxCredentials(t *testing.T) {
	var decryptCalls int
	c := NewController(Options{
		Logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		Store:  invokeScopeStore{},
		TargetTypeFor: func(_ context.Context, inst sqlc.AgentInstance) string {
			if inst.TargetID.String == "tgt_k8s" {
				return "kubernetes"
			}
			return "sandbox"
		},
		ProviderFor: func(context.Context, sqlc.AgentInstance) Provider {
			return &decryptingTargetCapsStub{onCaps: func() { decryptCalls++ }}
		},
	})
	c.SetSandboxWakeKind(func(_ context.Context, _ *sqlc.Queries, _, targetID string) (string, error) {
		if targetID == "tgt_sb" {
			return domain.SandboxWakeWarm, nil
		}
		return "", nil
	})

	k8sInst := sqlc.AgentInstance{ID: "ins_k8s", TenantID: "tnt_1", TargetID: pgtype.Text{String: "tgt_k8s", Valid: true}, NodeID: pgtype.Text{String: "nod_1", Valid: true}}
	if got := c.metricsTargetType(context.Background(), k8sInst); got != "kubernetes" {
		t.Fatalf("metricsTargetType(k8s) = %q, want kubernetes", got)
	}

	sbInst := sqlc.AgentInstance{ID: "ins_sb", TenantID: "tnt_1", TargetID: pgtype.Text{String: "tgt_sb", Valid: true}}
	opWake := sqlc.Operation{ID: "op_1", Type: OpWake}
	if got := c.metricsTargetType(context.Background(), sbInst); got != "sandbox" {
		t.Fatalf("metricsTargetType(sandbox) = %q, want sandbox", got)
	}
	if got := c.metricsWakeKind(context.Background(), opWake, sbInst); got != domain.SandboxWakeWarm {
		t.Fatalf("metricsWakeKind(sandbox) = %q, want warm", got)
	}
	if decryptCalls != 0 {
		t.Fatalf("metricsWakeKind must never call TargetCapabilities.CapabilitiesFor (decrypt), got %d calls", decryptCalls)
	}
}

type decryptingTargetCapsStub struct {
	warmSandboxStubProvider
	onCaps func()
}

func (s *decryptingTargetCapsStub) CapabilitiesFor(context.Context, provider.Instance) (provider.Capabilities, error) {
	if s.onCaps != nil {
		s.onCaps()
	}
	return provider.Capabilities{Hibernate: provider.HibernatePause}, nil
}

func TestOpAuditDeduplicationPreventsDuplicateAuditOnRetry(t *testing.T) {
	c := NewController(Options{Logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))})
	rem1, scr1 := c.filterUncommittedOpAudits("op_dup_1", []string{"mcp a"}, []string{".claude/.credentials.json"})
	if len(rem1) != 1 || len(scr1) != 1 {
		t.Fatalf("first attempt must audit all receipts: rem=%v scr=%v", rem1, scr1)
	}
	c.markCommittedOpAudits("op_dup_1", rem1, scr1)

	rem2, scr2 := c.filterUncommittedOpAudits("op_dup_1", []string{"mcp a", "mcp b"}, []string{".claude/.credentials.json"})
	if len(rem2) != 1 || rem2[0] != "mcp b" || len(scr2) != 0 {
		t.Fatalf("same-op retry must suppress already-committed receipts only: rem=%v scr=%v", rem2, scr2)
	}

	c.clearConfig("op_dup_1")
	remAfterCacheEvict, scrAfterCacheEvict := c.filterUncommittedOpAudits("op_dup_1", []string{"mcp a"}, []string{".claude/.credentials.json"})
	if len(remAfterCacheEvict) != 0 || len(scrAfterCacheEvict) != 0 {
		t.Fatalf("clearConfig must preserve committed op audits across retries: rem=%v scr=%v", remAfterCacheEvict, scrAfterCacheEvict)
	}

	c.clearCommittedOpAudits("op_dup_1")
	rem3, scr3 := c.filterUncommittedOpAudits("op_dup_1", []string{"mcp a"}, []string{".claude/.credentials.json"})
	if len(rem3) != 1 || len(scr3) != 1 {
		t.Fatalf("after clearCommittedOpAudits, receipts must not be suppressed: rem=%v scr=%v", rem3, scr3)
	}
}

func TestConfigOptionsPropagateReadinessAndClearsConfigCacheOnFailure(t *testing.T) {
	origNow := timeNow
	t.Cleanup(func() { timeNow = origNow })
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	timeNow = func() time.Time { return now }
	ts := pgtype.Timestamptz{Time: now, Valid: true}

	statusReady := true
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/status" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if !statusReady {
			_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
				CredentialProxy: runtimeagent.CredentialProxyPending,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
			CredentialProxy:      runtimeagent.CredentialProxyReady,
			RuntimeIdentityReady: true,
			SecretInjectionReady: true,
			T3EphemeralReady:     true,
			ConfigApplied:        true,
			ModelGateway:         true,
			MCPGateway:           true,
			ManagedPolicy:        true,
			ProviderHotReload:    true,
			DrainRunID:           "op_prev",
		})
	}))
	defer srv.Close()

	c, _, _ := drainController(t, nil)
	c.o.PlatformCert = srv.TLS.Certificates[0]
	c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider {
		return &warmSandboxStubProvider{
			caps: provider.Capabilities{UserIsolation: true, Nodes: true},
			dial: func(ctx context.Context) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
			},
		}
	}
	inst := sqlc.AgentInstance{ID: "ins_readiness", TenantID: "tnt_1", NodeID: pgtype.Text{String: "nod_1", Valid: true}}

	opts, _, ready, err := c.configOptionsWithStatus(context.Background(), inst)
	if err != nil || !ready {
		t.Fatalf("configOptionsWithStatus = (%+v, %v, %v), want ready", opts, ready, err)
	}
	if !opts.UserIsolation || !opts.RuntimeIdentityReady || !opts.SecretInjectionReady || !opts.T3EphemeralReady || !opts.ConfigApplied || !opts.Substitute {
		t.Fatalf("readiness bits not propagated: %+v", opts)
	}

	if _, err := c.configFor(context.Background(), "op_cache_clear", inst, opts); err != nil {
		t.Fatalf("seed configFor: %v", err)
	}
	c.configMu.Lock()
	_, existsBefore := c.configByOp["op_cache_clear"]
	c.configMu.Unlock()
	if !existsBefore {
		t.Fatal("expected config entry cached before pending status")
	}

	statusReady = false
	op := sqlc.Operation{
		ID:             "op_cache_clear",
		TenantID:       "tnt_1",
		InstanceID:     inst.ID,
		Type:           OpStart,
		Phase:          phaseConfigure,
		PhaseStartedAt: ts,
	}
	n, err := c.configure(context.Background(), op, inst)
	if err != nil || n.done || n.wait == 0 {
		t.Fatalf("configure while pending = (%+v, %v), want wait", n, err)
	}
	c.configMu.Lock()
	_, existsAfter := c.configByOp["op_cache_clear"]
	c.configMu.Unlock()
	if existsAfter {
		t.Fatal("configure must immediately call clearConfig(op.ID) when configOptions is not ready")
	}
}

func TestInPlaceIdentityRepairPureReissueFastPathAndWarmColdRules(t *testing.T) {
	origNow := timeNow
	t.Cleanup(func() { timeNow = origNow })
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	timeNow = func() time.Time { return now }
	ts := pgtype.Timestamptz{Time: now, Valid: true}

	t.Run("pure reissue skips PutConfig only when curRunID and B10 handshake match", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			instRunID   string
			instSeq     int64
			instEpoch   string
			status      runtimeagent.StatusResponse
			wantFast    bool
			wantPutCall bool
		}{
			{
				name:      "exact_match_takes_fast_path",
				instRunID: "op_r1",
				instSeq:   5,
				instEpoch: "ogb_e1",
				status: runtimeagent.StatusResponse{
					Ready: true, ConfigApplied: true, DrainRunID: "op_r1",
					ObservedConfigSeq: 5, OgInitBootEpoch: "ogb_e1",
				},
				wantFast: true,
			},
			{
				name:      "empty_curRunID_cannot_take_fast_path",
				instRunID: "",
				instSeq:   5,
				instEpoch: "ogb_e1",
				status: runtimeagent.StatusResponse{
					Ready: true, ConfigApplied: true, DrainRunID: "",
					ObservedConfigSeq: 5, OgInitBootEpoch: "ogb_e1",
				},
				wantPutCall: true,
			},
			{
				name:      "mismatched_epoch_cannot_take_fast_path",
				instRunID: "op_r1",
				instSeq:   5,
				instEpoch: "ogb_e1",
				status: runtimeagent.StatusResponse{
					Ready: true, ConfigApplied: true, DrainRunID: "op_r1",
					ObservedConfigSeq: 5, OgInitBootEpoch: "ogb_e2",
				},
				wantPutCall: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var putReq *runtimeagent.ConfigRequest
				srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/v1/status":
						_ = json.NewEncoder(w).Encode(tc.status)
					case "/v1/config":
						var req runtimeagent.ConfigRequest
						_ = json.NewDecoder(r.Body).Decode(&req)
						putReq = &req
						_ = json.NewEncoder(w).Encode(runtimeagent.SyncResult{
							Warm:                 true,
							EffectiveRunOpID:     "op_r1",
							OgInitBootEpoch:      "ogb_e2",
							ObservedConfigSeq:    req.ConfigSeq,
							CurrentProcessBootID: 2,
						})
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()

				c, st, _ := drainController(t, nil)
				c.o.PlatformCert = srv.TLS.Certificates[0]
				c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider {
					return &warmSandboxStubProvider{
						caps: provider.Capabilities{UserIsolation: true, Nodes: true},
						dial: func(ctx context.Context) (net.Conn, error) {
							var d net.Dialer
							return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
						},
					}
				}
				inst := sqlc.AgentInstance{
					ID:                          "ins_repair",
					TenantID:                    "tnt_1",
					NodeID:                      pgtype.Text{String: "nod_1", Valid: true},
					RuntimeRunOpID:              pgtype.Text{String: tc.instRunID, Valid: tc.instRunID != ""},
					T3MigrationConfigSeq:        tc.instSeq,
					T3MigrationBootEpoch:        tc.instEpoch,
					ModelRestartRequiredAt:      ts,
					CapabilityRestartRequiredAt: ts,
					PolicyRestartRequiredAt:     ts,
				}
				op := sqlc.Operation{
					ID:             "op_r2",
					TenantID:       "tnt_1",
					InstanceID:     inst.ID,
					Type:           OpStart,
					ActorType:      "system",
					IdempotencyKey: pgtype.Text{String: IdentityRepairIdempotencyPrefix + "01test", Valid: true},
					Phase:          phaseConfigure,
					PhaseStartedAt: ts,
				}
				n, err := c.configure(context.Background(), op, inst)
				if err != nil || n.done || n.wait != 0 {
					t.Fatalf("configure = (%+v, %v), want proceed", n, err)
				}
				if tc.wantFast && putReq != nil {
					t.Fatal("fast path should have skipped PUT /v1/config")
				}
				if tc.wantPutCall {
					if putReq == nil {
						t.Fatal("expected PUT /v1/config on non-fast path")
					}
					if !putReq.InPlaceIdentityRepair || !putReq.AllowWarm {
						t.Fatalf("in-place repair must set InPlaceIdentityRepair=true and AllowWarm=true even with restart markers: %+v", putReq)
					}
				}
				if len(st.phases) != 1 || st.phases[0] != phaseAwaitReady {
					t.Fatalf("phases = %v, want [%s]", st.phases, phaseAwaitReady)
				}
			})
		}
	})

	t.Run("in-place repair rejects empty or boot EffectiveRunOpID", func(t *testing.T) {
		for _, badRunID := range []string{"", oginit.BootRunPrefix + "123"} {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1/status":
					_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{Ready: false})
				case "/v1/config":
					_ = json.NewEncoder(w).Encode(runtimeagent.SyncResult{EffectiveRunOpID: badRunID})
				}
			}))
			c, st, _ := drainController(t, nil)
			c.o.PlatformCert = srv.TLS.Certificates[0]
			c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider {
				return &warmSandboxStubProvider{
					caps: provider.Capabilities{UserIsolation: true, Nodes: true},
					dial: func(ctx context.Context) (net.Conn, error) {
						var d net.Dialer
						return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
					},
				}
			}
			inst := sqlc.AgentInstance{ID: "ins_bad_run", TenantID: "tnt_1", NodeID: pgtype.Text{String: "nod_1", Valid: true}}
			op := sqlc.Operation{
				ID:             "op_r2",
				TenantID:       "tnt_1",
				InstanceID:     inst.ID,
				Type:           OpStart,
				ActorType:      "system",
				IdempotencyKey: pgtype.Text{String: IdentityRepairIdempotencyPrefix + "01bad", Valid: true},
				Phase:          phaseConfigure,
				PhaseStartedAt: ts,
			}
			n, err := c.configure(context.Background(), op, inst)
			srv.Close()
			if err != nil || n.done || n.wait == 0 || len(st.phases) != 0 {
				t.Fatalf("bad EffectiveRunOpID %q must retry without committing phase: next=%+v err=%v phases=%v", badRunID, n, err, st.phases)
			}
		}
	})
}
