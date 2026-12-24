package lifecycle

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestConfigForImageInventory(t *testing.T) {
	var calls int
	c := NewController(Options{ReadyTimeout: time.Minute, Config: func(context.Context, sqlc.AgentInstance, ConfigOptions) (runtimeagent.ConfigRequest, error) {
		calls++
		return runtimeagent.ConfigRequest{}, nil
	}})
	defer c.clearConfig("op_image")
	for _, tc := range []struct {
		epoch    string
		manifest *domain.RuntimeManifest
		want     int
	}{
		{"a", nil, 1},
		{"a", &domain.RuntimeManifest{}, 1},
		{"a", &domain.RuntimeManifest{CLIsKnown: true}, 2},
		{"a", &domain.RuntimeManifest{Variant: "base"}, 2},
		{"a", &domain.RuntimeManifest{CLIs: map[string]string{"codex": "1"}}, 3},
		{"a", &domain.RuntimeManifest{CLIs: map[string]string{"codex": "1"}}, 3},
		{"a", &domain.RuntimeManifest{CLIs: map[string]string{"codex": "2"}}, 4},
		{"b", &domain.RuntimeManifest{CLIs: map[string]string{"codex": "2"}}, 5},
		{"b", nil, 6},
	} {
		opts := ConfigOptions{ImageManifest: tc.manifest, BootEpoch: tc.epoch}
		if _, err := c.configFor(t.Context(), "op_image", sqlc.AgentInstance{ID: "ins_image"}, opts); err != nil || calls != tc.want {
			t.Fatalf("configFor(%+v): calls %d, want %d, error %v", opts, calls, tc.want, err)
		}
	}
}

func TestConfigForReusesSnapshotAndWaiterCanCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls int
	c := NewController(Options{Config: func(context.Context, sqlc.AgentInstance, ConfigOptions) (runtimeagent.ConfigRequest, error) {
		calls++
		close(started)
		<-release
		return runtimeagent.ConfigRequest{Env: map[string]string{"OPENAI_API_KEY": "secret"}}, nil
	}})
	op := sqlc.AgentInstance{ID: "ins_test"}

	ownerDone := make(chan struct{})
	var ownerCfg runtimeagent.ConfigRequest
	var ownerErr error
	go func() {
		ownerCfg, ownerErr = c.configFor(context.Background(), "op_test", op, ConfigOptions{})
		close(ownerDone)
	}()
	<-started

	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.configFor(waitCtx, "op_test", op, ConfigOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter error = %v, want context canceled", err)
	}
	close(release)
	<-ownerDone
	if ownerErr != nil {
		t.Fatal(ownerErr)
	}
	got, err := c.configFor(context.Background(), "op_test", op, ConfigOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !reflect.DeepEqual(ownerCfg, got) {
		t.Fatalf("Config calls = %d, configs = %#v and %#v; want one equal snapshot", calls, ownerCfg, got)
	}
}

func TestConfigForDifferentOperationsRunInParallel(t *testing.T) {
	started := make(chan string, 2)
	release := make(chan struct{})
	c := NewController(Options{Config: func(_ context.Context, inst sqlc.AgentInstance, _ ConfigOptions) (runtimeagent.ConfigRequest, error) {
		started <- inst.ID
		<-release
		return runtimeagent.ConfigRequest{}, nil
	}})

	var wg sync.WaitGroup
	for _, id := range []string{"ins_a", "ins_b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if _, err := c.configFor(context.Background(), "op_"+id, sqlc.AgentInstance{ID: id}, ConfigOptions{}); err != nil {
				t.Errorf("configFor(%s): %v", id, err)
			}
		}(id)
	}
	for range 2 {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("second operation did not enter ConfigSource while first was blocked")
		}
	}
	close(release)
	wg.Wait()
}

func TestConfigForErrorIsNotCached(t *testing.T) {
	wantErr := errors.New("temporary config failure")
	var calls int
	c := NewController(Options{Config: func(context.Context, sqlc.AgentInstance, ConfigOptions) (runtimeagent.ConfigRequest, error) {
		calls++
		if calls == 1 {
			return runtimeagent.ConfigRequest{}, wantErr
		}
		return runtimeagent.ConfigRequest{Env: map[string]string{"READY": "1"}}, nil
	}})
	op := sqlc.AgentInstance{ID: "ins_test"}
	if _, err := c.configFor(context.Background(), "op_test", op, ConfigOptions{}); !errors.Is(err, wantErr) {
		t.Fatalf("first error = %v, want %v", err, wantErr)
	}
	if _, err := c.configFor(context.Background(), "op_test", op, ConfigOptions{}); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if calls != 2 {
		t.Fatalf("Config calls = %d, want 2", calls)
	}
}

func TestConfigForAddsEnvironmentIDFile(t *testing.T) {
	sourceEnv := map[string]string{"EXISTING": "1"}
	c := NewController(Options{Config: func(context.Context, sqlc.AgentInstance, ConfigOptions) (runtimeagent.ConfigRequest, error) {
		return runtimeagent.ConfigRequest{Env: sourceEnv}, nil
	}})
	cfg, err := c.configFor(context.Background(), "op_env", sqlc.AgentInstance{
		ID:   "ins_01j9z3k6x8q2w5e7r9t1y3u5i7",
		Name: "  test2  ",
	}, ConfigOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := runtimeagent.EnvironmentIDFile("ea59a095-3a71-56f1-bba3-3f5fb120672c")
	if len(cfg.Files) != 1 || !reflect.DeepEqual(cfg.Files[0], want) {
		t.Fatalf("files = %+v, want %+v", cfg.Files, want)
	}
	if cfg.Env[runtimeagent.EnvEnvironmentLabel] != "test2" || cfg.Env["EXISTING"] != "1" {
		t.Fatalf("env = %+v, want %s=test2 and EXISTING=1", cfg.Env, runtimeagent.EnvEnvironmentLabel)
	}
	if _, mutated := sourceEnv[runtimeagent.EnvEnvironmentLabel]; mutated {
		t.Fatalf("source env map must not be mutated: %+v", sourceEnv)
	}
}

func TestStartupPollIntervalAdaptsToPhaseAge(t *testing.T) {
	origNow := timeNow
	t.Cleanup(func() { timeNow = origNow })
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	timeNow = func() time.Time { return now }

	identity := func(d time.Duration) time.Duration { return d }
	c := NewController(Options{PollInterval: time.Second, PollJitter: identity})
	if got := c.startupPollInterval(sqlc.Operation{}); got != fastStartupPollInterval {
		t.Fatalf("unset phase start = %v, want %v", got, fastStartupPollInterval)
	}
	if got := c.startupPollInterval(sqlc.Operation{
		PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-5 * time.Second), Valid: true},
	}); got != fastStartupPollInterval {
		t.Fatalf("fresh phase = %v, want %v", got, fastStartupPollInterval)
	}
	if got := c.startupPollInterval(sqlc.Operation{
		PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-fastStartupPollWindow - 5*time.Second), Valid: true},
	}); got != time.Second {
		t.Fatalf("tail phase 35s = %v, want %v", got, time.Second)
	}
	if got := c.startupPollInterval(sqlc.Operation{
		PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-65 * time.Second), Valid: true},
	}); got != 2*time.Second {
		t.Fatalf("tail phase 65s = %v, want 2s", got)
	}
	if got := c.startupPollInterval(sqlc.Operation{
		PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-95 * time.Second), Valid: true},
	}); got != 4*time.Second {
		t.Fatalf("tail phase 95s = %v, want 4s", got)
	}
	if got := c.startupPollInterval(sqlc.Operation{
		PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-150 * time.Second), Valid: true},
	}); got != tailStartupPollCap {
		t.Fatalf("tail phase 150s = %v, want cap %v", got, tailStartupPollCap)
	}

	slowCtrl := NewController(Options{PollInterval: 10 * time.Second, PollJitter: identity})
	if got := slowCtrl.startupPollInterval(sqlc.Operation{
		PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-150 * time.Second), Valid: true},
	}); got != 10*time.Second {
		t.Fatalf("slow PollInterval tail = %v, want 10s", got)
	}

	tinyCtrl := NewController(Options{PollInterval: 25 * time.Millisecond})
	for range 20 {
		if got := tinyCtrl.startupPollInterval(sqlc.Operation{
			PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-5 * time.Second), Valid: true},
		}); got != 25*time.Millisecond {
			t.Fatalf("tiny PollInterval = %v, want exact 25ms without jitter", got)
		}
	}

	jitterCtrl := NewController(Options{PollInterval: time.Second})
	for _, tc := range []struct {
		name string
		op   sqlc.Operation
		base time.Duration
	}{
		{
			name: "fast window",
			op:   sqlc.Operation{PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-5 * time.Second), Valid: true}},
			base: fastStartupPollInterval,
		},
		{
			name: "tail initial",
			op:   sqlc.Operation{PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-35 * time.Second), Valid: true}},
			base: time.Second,
		},
		{
			name: "tail capped",
			op:   sqlc.Operation{PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-180 * time.Second), Valid: true}},
			base: tailStartupPollCap,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			minWant := tc.base - tc.base/4
			maxWant := tc.base + tc.base/4
			seen := make(map[time.Duration]struct{})
			for range 100 {
				got := jitterCtrl.startupPollInterval(tc.op)
				if got < minWant || got > maxWant {
					t.Fatalf("startupPollInterval() = %v, want within [%v, %v]", got, minWant, maxWant)
				}
				seen[got] = struct{}{}
			}
			if len(seen) < 2 {
				t.Fatalf("jitter produced constant interval %v across 100 samples", tc.base)
			}
		})
	}
}
