package lifecycle

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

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
	now := timeNow()
	c := NewController(Options{PollInterval: time.Second})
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
		t.Fatalf("aged phase = %v, want %v", got, time.Second)
	}

	fastTestController := NewController(Options{PollInterval: 50 * time.Millisecond})
	if got := fastTestController.startupPollInterval(sqlc.Operation{
		PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-5 * time.Second), Valid: true},
	}); got != 50*time.Millisecond {
		t.Fatalf("smaller configured PollInterval = %v, want 50ms", got)
	}
}
