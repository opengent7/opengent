package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type providerSweepStore struct {
	Store
	record func(context.Context) error
}

// WithScope supplies due providers in platform scope and intercepts result writes.
func (s providerSweepStore) WithScope(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	if scope.Platform {
		return fn(sqlc.New(providerSweepDB{}))
	}
	return s.record(ctx)
}

type providerSweepDB struct{ sqlc.DBTX }

// Query supplies one provider so cancellation on the last result is observable.
func (providerSweepDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &providerSweepRows{}, nil
}

type providerSweepRows struct {
	pgx.Rows
	read bool
}

// Next exposes exactly one due provider.
func (r *providerSweepRows) Next() bool {
	if r.read {
		return false
	}
	r.read = true
	return true
}

// Scan supplies the tenant and provider columns expected by the generated query.
func (*providerSweepRows) Scan(dest ...any) error {
	for i, value := range []string{"tnt_1", "mpv_1"} {
		out, ok := dest[i].(*string)
		if !ok {
			return fmt.Errorf("unexpected destination type %T", dest[i])
		}
		*out = value
	}
	return nil
}

// Close is a no-op because the fixture holds no database resources.
func (*providerSweepRows) Close() {}

// Err keeps row iteration successful so tests isolate downstream cancellation.
func (*providerSweepRows) Err() error { return nil }

type providerSweepTester func(context.Context) (gateway.ConnectionTestResult, error)

// TestModelProvider delegates cancellation and transport results to the test case.
func (f providerSweepTester) TestModelProvider(ctx context.Context, _, _ string) (gateway.ConnectionTestResult, error) {
	return f(ctx)
}

func TestSweepModelProviderTestsCancellation(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cancelTest   bool
		cancelRecord bool
		wantCanceled bool
	}{
		{name: "canceled during gateway test", cancelTest: true, wantCanceled: true},
		{name: "canceled while recording last result", cancelRecord: true, wantCanceled: true},
		{name: "gateway unavailable remains best effort"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			recorded := false
			st := providerSweepStore{record: func(ctx context.Context) error {
				recorded = true
				cancel()
				return ctx.Err()
			}}
			tester := providerSweepTester(func(ctx context.Context) (gateway.ConnectionTestResult, error) {
				if tc.cancelTest {
					cancel()
					return gateway.ConnectionTestResult{}, ctx.Err()
				}
				if tc.cancelRecord {
					return gateway.ConnectionTestResult{OK: true}, nil
				}
				return gateway.ConnectionTestResult{}, gateway.ErrModelGatewayUnavailable
			})
			s := NewModelProviderService(st, nil, nil).
				WithTester(tester).
				WithAutoTest(time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
			err := s.SweepModelProviderTests(ctx, time.Now())
			if tc.wantCanceled {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("got %v, want context cancellation", err)
				}
			} else if err != nil {
				t.Fatalf("got %v, want best-effort success", err)
			}
			if recorded != tc.cancelRecord {
				t.Fatalf("recorded = %v, want %v", recorded, tc.cancelRecord)
			}
		})
	}
}
