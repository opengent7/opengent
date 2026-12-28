//go:build integration

package pubsub

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/opengent7/opengent/server/internal/store/storetest"
)

var sharedPGPool = storetest.NewPostgresPool(nil)

func TestMain(m *testing.M) {
	flag.Parse()
	if f := flag.Lookup("test.list"); f != nil && f.Value.String() != "" {
		os.Exit(m.Run())
	}
	code := m.Run()
	if err := sharedPGPool.Close(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "storetest: close shared postgres pool: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func startBus(t *testing.T) (*Postgres, *pgxpool.Pool) {
	t.Helper()
	url := sharedPGPool.FreshEmptyDB(t)
	pool, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	bus := NewPostgres(pool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(bus.Close)
	return bus, pool
}

func notify(t *testing.T, pool *pgxpool.Pool, channel, payload string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), "SELECT pg_notify($1, $2)", channel, payload); err != nil {
		t.Fatal(err)
	}
}

func receive(t *testing.T, ch <-chan []byte, want string) {
	t.Helper()
	select {
	case got, ok := <-ch:
		if !ok || string(got) != want {
			t.Fatalf("received %q (open %v), want %q", got, ok, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("notification %q sent after Subscribe returned was not delivered", want)
	}
}

func TestSubscribeReturnsAfterListenIsActive(t *testing.T) {
	t.Parallel()
	bus, pool := startBus(t)
	for i := range 20 {
		channel := "first_" + strconv.Itoa(i)
		ch, err := bus.Subscribe(t.Context(), channel)
		if err != nil {
			t.Fatal(err)
		}
		notify(t, pool, channel, "hello")
		receive(t, ch, "hello")
	}
}

func TestSubscribeDuringListenerOutageWaitsForListen(t *testing.T) {
	t.Parallel()
	bus, pool := startBus(t)
	old, err := bus.Subscribe(t.Context(), "events")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(),
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database() AND query LIKE 'LISTEN%' AND pid <> pg_backend_pid()"); err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-old:
		if ok {
			t.Fatal("unexpected notification")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("subscription was not closed after the listener connection dropped")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ch, err := bus.Subscribe(ctx, "events")
	if err != nil {
		t.Fatal(err)
	}
	notify(t, pool, "events", "after-outage")
	receive(t, ch, "after-outage")
}
