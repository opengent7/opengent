package oginit

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
)

func TestProcRunSerializesBeforeStartAcrossGenerations(t *testing.T) {
	t.Parallel()
	p := NewProc("test", io.Discard, slog.New(slog.NewTextHandler(io.Discard, nil)))
	p.skipCredentials = true
	t.Cleanup(func() { p.Stop(time.Second) })

	firstEntered := make(chan struct{})
	firstRelease := make(chan struct{})
	secondEntered := make(chan struct{})
	var firstFinished atomic.Bool

	p.Run(ProcSpec{
		Path: "/bin/true",
		BeforeStart: func(ctx context.Context) ([]byte, error) {
			close(firstEntered)
			<-ctx.Done()
			<-firstRelease
			firstFinished.Store(true)
			return nil, ctx.Err()
		},
	}, time.Second)

	<-firstEntered

	p.Run(ProcSpec{
		Path: "/bin/sh",
		Args: []string{"-c", "exec sleep 30"},
		BeforeStart: func(context.Context) ([]byte, error) {
			if !firstFinished.Load() {
				t.Error("second generation BeforeStart ran before first generation BeforeStart finished")
			}
			close(secondEntered)
			return nil, nil
		},
	}, time.Second)

	select {
	case <-secondEntered:
		t.Fatal("second generation BeforeStart started while first generation BeforeStart was still running")
	case <-time.After(30 * time.Millisecond):
	}
	close(firstRelease)
	select {
	case <-secondEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("second generation BeforeStart did not run after first generation finished")
	}
}

type fakeStatusIDE struct {
	running bool
	port    int
}

func (f *fakeStatusIDE) Start(context.Context, map[string]string, IDEOptions) (IDEStatus, error) {
	return IDEStatus{Running: f.running, Port: f.port}, nil
}

func (f *fakeStatusIDE) Status() IDEStatus {
	return IDEStatus{Running: f.running, Port: f.port}
}

func TestOpStatusIncludesRunningIDEPortAndMigrateResetsDrain(t *testing.T) {
	t.Parallel()
	rt := &fakeRuntime{running: true}
	ag := &fakeAgent{subscriptions: []string{".claude/.credentials.json"}}
	srv := &Server{
		Runtime: rt,
		Agent:   ag,
		IDE:     &fakeStatusIDE{running: true, port: IDEPort},
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	_, _ = srv.drain.StartRun("op_old")
	srv.setCapabilityBaseline(json.RawMessage(`{"nonce":"old"}`))

	st := srv.Handle(t.Context(), Request{Op: OpStatus})
	if !st.OK || st.IDE == nil || !st.IDE.Running || st.IDE.Port != IDEPort {
		t.Fatalf("OpStatus IDE = %+v, want running on %d", st.IDE, IDEPort)
	}

	if _, err := srv.migrateSubscriptionState(t.Context(), nil); err != nil {
		t.Fatalf("migrateSubscriptionState: %v", err)
	}
	if got := srv.drain.RunOpID(); got != "" {
		t.Fatalf("expected drain runOpID reset after migrateSubscriptionState stop, got %q", got)
	}
	if got := srv.getCapabilityBaseline(); len(got) != 0 {
		t.Fatalf("expected capability baseline cleared after migrateSubscriptionState stop, got %s", string(got))
	}
}
