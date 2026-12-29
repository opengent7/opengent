package handler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type handlerSandboxStubDriver struct{}

func (handlerSandboxStubDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{}
}

func (handlerSandboxStubDriver) Check(context.Context, sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{}
}

type handlerBoolRow struct{ val bool }

func (r handlerBoolRow) Scan(dest ...any) error {
	*dest[0].(*bool) = r.val
	return nil
}

type handlerBytesRow struct{ val []byte }

func (r handlerBytesRow) Scan(dest ...any) error {
	*dest[0].(*[]byte) = append([]byte(nil), r.val...)
	return nil
}

type handlerErrRow struct{ err error }

func (r handlerErrRow) Scan(_ ...any) error { return r.err }

type handlerSandboxDB struct {
	relaySettings []byte
	allowsSaaS    bool
	allowsRelay   bool
}

func (db *handlerSandboxDB) Exec(_ context.Context, q string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", q)
}

func (db *handlerSandboxDB) Query(_ context.Context, q string, _ ...any) (pgx.Rows, error) {
	return nil, fmt.Errorf("unexpected Query: %s", q)
}

func (db *handlerSandboxDB) QueryRow(_ context.Context, q string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(q, "TenantAllowsSaaSSandbox"):
		return handlerBoolRow{val: db.allowsSaaS}
	case strings.Contains(q, "GetSandboxDriverSettings"):
		return handlerBytesRow{val: []byte(`{}`)}
	case strings.Contains(q, "GetRelaySettings"):
		return handlerBytesRow{val: db.relaySettings}
	case strings.Contains(q, "TenantAllowsRelay"):
		return handlerBoolRow{val: db.allowsRelay}
	default:
		return handlerErrRow{err: fmt.Errorf("unexpected QueryRow: %s", q)}
	}
}

type handlerSandboxBatchStore struct {
	db         *handlerSandboxDB
	batchCalls atomic.Int64
	txCalls    atomic.Int64
}

func (s *handlerSandboxBatchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *handlerSandboxBatchStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *handlerSandboxBatchStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *handlerSandboxBatchStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.txCalls.Add(1)
	return fn(sqlc.New(s.db), nil)
}

func (s *handlerSandboxBatchStore) WithScopeReadBatch(_ context.Context, _ store.Scope, steps ...func(*sqlc.Queries) error) error {
	s.batchCalls.Add(1)
	q := sqlc.New(s.db)
	for _, step := range steps {
		if err := step(q); err != nil {
			return err
		}
	}
	return nil
}

func TestAPIListSandboxDriversUsesFusedReadBatch(t *testing.T) {
	ctx := tenant.With(
		auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"}),
		tenant.Scope{
			TenantID: "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7",
			Slug:     "acme",
			Status:   domain.TenantActive,
			Role:     authz.TenantAdmin,
		},
	)

	t.Run("non_by_plan_single_batch", func(t *testing.T) {
		st := &handlerSandboxBatchStore{
			db: &handlerSandboxDB{
				allowsSaaS:    true,
				relaySettings: []byte(`{"platform_entry_chooser":"tenant_admin"}`),
			},
		}
		targets := service.NewTargetService(st, nil, clock.Real{}, service.InstallInfo{
			Relay: service.PlatformAddrs{Enroll: "relay.example.com:443"},
		}, nil)
		targets.SetSandboxDrivers(map[string]service.SandboxDriver{
			domain.SandboxDriverE2B: handlerSandboxStubDriver{},
		})
		api := &API{Targets: targets}

		resp, err := api.ListSandboxDrivers(ctx, gen.ListSandboxDriversRequestObject{})
		if err != nil {
			t.Fatalf("ListSandboxDrivers: %v", err)
		}
		dto, ok := resp.(gen.ListSandboxDrivers200JSONResponse)
		if !ok {
			t.Fatalf("unexpected response type %T", resp)
		}
		if !dto.RelayAvailable || !dto.RelaySelectable || len(dto.Items) != 1 || string(dto.Items[0].Driver) != domain.SandboxDriverE2B {
			t.Fatalf("unexpected DTO: %+v", dto)
		}
		if st.batchCalls.Load() != 1 || st.txCalls.Load() != 0 {
			t.Fatalf("expected 1 read batch and 0 write tx, got batch=%d tx=%d", st.batchCalls.Load(), st.txCalls.Load())
		}
	})

	t.Run("by_plan_two_batches", func(t *testing.T) {
		st := &handlerSandboxBatchStore{
			db: &handlerSandboxDB{
				allowsSaaS:    true,
				relaySettings: []byte(`{"platform_entry_chooser":"by_plan"}`),
				allowsRelay:   true,
			},
		}
		targets := service.NewTargetService(st, nil, clock.Real{}, service.InstallInfo{
			Relay: service.PlatformAddrs{Enroll: "relay.example.com:443"},
		}, nil)
		targets.SetSandboxDrivers(map[string]service.SandboxDriver{
			domain.SandboxDriverE2B: handlerSandboxStubDriver{},
		})
		api := &API{Targets: targets}

		resp, err := api.ListSandboxDrivers(ctx, gen.ListSandboxDriversRequestObject{})
		if err != nil {
			t.Fatalf("ListSandboxDrivers: %v", err)
		}
		dto, ok := resp.(gen.ListSandboxDrivers200JSONResponse)
		if !ok {
			t.Fatalf("unexpected response type %T", resp)
		}
		if !dto.RelayAvailable || !dto.RelaySelectable {
			t.Fatalf("unexpected relay flags: %+v", dto)
		}
		if st.batchCalls.Load() != 2 || st.txCalls.Load() != 0 {
			t.Fatalf("expected 2 read batches and 0 write tx, got batch=%d tx=%d", st.batchCalls.Load(), st.txCalls.Load())
		}
	})

	t.Run("auth_error_propagates_without_db", func(t *testing.T) {
		st := &handlerSandboxBatchStore{db: &handlerSandboxDB{}}
		targets := service.NewTargetService(st, nil, clock.Real{}, service.InstallInfo{}, nil)
		api := &API{Targets: targets}

		if _, err := api.ListSandboxDrivers(context.Background(), gen.ListSandboxDriversRequestObject{}); err == nil || errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("expected auth error, got %v", err)
		}
		if st.batchCalls.Load() != 0 {
			t.Fatalf("expected 0 DB calls on auth error, got %d", st.batchCalls.Load())
		}
	})
}
