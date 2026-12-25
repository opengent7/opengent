package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fixedPlatformClock struct{ t time.Time }

func (c fixedPlatformClock) Now() time.Time { return c.t }

type fakePlatformEgressDriver struct {
	applied []provider.NativeEgress
	onApply func(pol provider.NativeEgress) error
}

func (d *fakePlatformEgressDriver) EgressSpecOf(driver string) (provider.EgressSpec, bool) {
	if driver != "opensandbox" {
		return provider.EgressSpec{}, false
	}
	return provider.EgressSpec{Domains: true, PrivateDenied: true}, true
}

func (d *fakePlatformEgressDriver) ApplyEgress(_ context.Context, _ provider.Instance, pol provider.NativeEgress) error {
	d.applied = append(d.applied, pol)
	if d.onApply != nil {
		return d.onApply(pol)
	}
	return nil
}

type fakePlatformLeaseRow struct {
	appliedPolicy []byte
	appliedDigest string
	pendingDigest string
	pendingSince  pgtype.Timestamptz
	leaseOwner    string
	leaseUntil    time.Time
	leaseVersion  int64
}

type fakePlatformEgressDB struct {
	egressMode         string
	row                *fakePlatformLeaseRow
	failNextInvalidate bool
	invalidateCalls    int
}

func (db *fakePlatformEgressDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(query, "-- name: RecordInstancePlatformEgressAppliedFenced"):
		owner := args[6].(pgtype.Text).String
		ver := args[7].(int64)
		if db.row == nil || db.row.leaseOwner != owner || db.row.leaseVersion != ver {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		db.row.appliedPolicy = args[1].([]byte)
		db.row.appliedDigest = args[2].(string)
		db.row.pendingDigest = ""
		db.row.pendingSince = pgtype.Timestamptz{}
		db.row.leaseVersion++
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "-- name: DeleteInstancePlatformEgressFenced"):
		owner := args[2].(pgtype.Text).String
		ver := args[3].(int64)
		if db.row == nil || db.row.leaseOwner != owner || db.row.leaseVersion != ver {
			return pgconn.NewCommandTag("DELETE 0"), nil
		}
		db.row = nil
		return pgconn.NewCommandTag("DELETE 1"), nil
	case strings.Contains(query, "-- name: InvalidateInstancePlatformEgressOnLeaseLoss"):
		db.invalidateCalls++
		if db.failNextInvalidate {
			db.failNextInvalidate = false
			return pgconn.CommandTag{}, errors.New("db lock wait timeout")
		}
		digest := args[1].(string)
		now := args[2].(pgtype.Timestamptz)
		if db.row == nil {
			db.row = &fakePlatformLeaseRow{pendingDigest: digest, pendingSince: now, leaseVersion: 1}
		} else {
			db.row.pendingDigest = digest
			if !db.row.pendingSince.Valid {
				db.row.pendingSince = now
			}
			db.row.leaseVersion++
		}
		return pgconn.NewCommandTag("INSERT 1"), nil
	case strings.Contains(query, "-- name: ReleaseInstancePlatformEgressLease"):
		owner := args[2].(pgtype.Text).String
		if db.row != nil && db.row.leaseOwner == owner {
			db.row.leaseOwner = ""
			db.row.leaseUntil = time.Time{}
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "-- name: ClearInstanceEgressWarning"):
		return pgconn.NewCommandTag("UPDATE 1"), nil
	default:
		return pgconn.CommandTag{}, errors.New("unexpected exec: " + query)
	}
}

func (db *fakePlatformEgressDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "ListEgressRules"):
		return &fakeEgressRuleRows{
			rules: []sqlc.EgressRule{{
				ID: "egr_1", TenantID: "tnt_1", Domain: "allowed.example.com", Action: "allow", Source: "manual",
			}},
			idx: -1,
		}, nil
	case strings.Contains(query, "ListEgressPresetSettings"),
		strings.Contains(query, "ListModelProviderEndpoints"),
		strings.Contains(query, "ListAgentDefinitions"),
		strings.Contains(query, "ListTenantAgents"),
		strings.Contains(query, "ListTenantProviders"),
		strings.Contains(query, "ListEgressPackageRuntimes"),
		strings.Contains(query, "ListEgressPackageTargets"),
		strings.Contains(query, "ListAllAgentVersions"),
		strings.Contains(query, "ListRuntimeCLIOverrides"):
		return &stringTupleRows{idx: -1}, nil
	default:
		return nil, errors.New("unexpected query: " + query)
	}
}

func (db *fakePlatformEgressDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	if strings.Contains(query, "GetAgentPackageSettings") || strings.Contains(query, "GetTenantAgentPackagePolicy") {
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = []byte("{}")
			return nil
		}}
	}
	switch {
	case strings.Contains(query, "-- name: GetPlatformEgressInstance "):
		if db.egressMode != domain.SandboxEgressModePlatform && db.row == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = "ins_1"
			*dest[1].(*string) = "tnt_1"
			*dest[2].(*string) = "prj_1"
			*dest[3].(*string) = "tgt_1"
			*dest[4].(*string) = ""
			*dest[5].(*string) = db.egressMode
			return nil
		}}
	case strings.Contains(query, "-- name: GetPlatformEgressInstanceForce "):
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = "ins_1"
			*dest[1].(*string) = "tnt_1"
			*dest[2].(*string) = "prj_1"
			*dest[3].(*string) = "tgt_1"
			*dest[4].(*string) = ""
			*dest[5].(*string) = db.egressMode
			return nil
		}}
	case strings.Contains(query, "-- name: AcquireInstancePlatformEgressLease "):
		owner := args[4].(pgtype.Text).String
		until := args[5].(pgtype.Timestamptz).Time
		now := args[6].(pgtype.Timestamptz).Time
		if db.row == nil {
			db.row = &fakePlatformLeaseRow{leaseOwner: owner, leaseUntil: until, leaseVersion: 1}
		} else if db.row.leaseUntil.IsZero() || !db.row.leaseUntil.After(now) || db.row.leaseOwner == owner {
			db.row.leaseOwner = owner
			db.row.leaseUntil = until
			db.row.leaseVersion++
		} else {
			return errRow{err: pgx.ErrNoRows}
		}
		ver := db.row.leaseVersion
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = ver
			return nil
		}}
	case strings.Contains(query, "-- name: GetTargetSandboxConfig "):
		return funcRow{scan: func(dest ...any) error {
			*dest[2].(*string) = "opensandbox"
			return nil
		}}
	case strings.Contains(query, "-- name: GetInstancePlatformEgress "):
		if db.row == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		r := *db.row
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = "ins_1"
			*dest[1].(*string) = "tnt_1"
			*dest[2].(*string) = "prj_1"
			*dest[3].(*string) = "tgt_1"
			*dest[4].(*[]byte) = r.appliedPolicy
			*dest[5].(*string) = r.appliedDigest
			*dest[7].(*string) = r.pendingDigest
			*dest[8].(*pgtype.Timestamptz) = r.pendingSince
			*dest[13].(*pgtype.Text) = pgtype.Text{String: r.leaseOwner, Valid: r.leaseOwner != ""}
			*dest[14].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: r.leaseUntil, Valid: !r.leaseUntil.IsZero()}
			*dest[15].(*int64) = r.leaseVersion
			return nil
		}}
	case strings.Contains(query, "-- name: MarkInstancePlatformEgressInFlight "):
		digest := args[0].(string)
		now := args[1].(pgtype.Timestamptz)
		until := args[2].(pgtype.Timestamptz).Time
		owner := args[5].(pgtype.Text).String
		ver := args[6].(int64)
		if db.row == nil || db.row.leaseOwner != owner || db.row.leaseVersion != ver || !db.row.leaseUntil.After(now.Time) {
			return errRow{err: pgx.ErrNoRows}
		}
		if db.row.pendingDigest == "" {
			db.row.pendingSince = now
		}
		db.row.pendingDigest = digest
		db.row.leaseUntil = until
		db.row.leaseVersion++
		newVer := db.row.leaseVersion
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = newVer
			return nil
		}}
	default:
		return errRow{err: errors.New("unexpected queryrow: " + query)}
	}
}

type fakeEgressRuleRows struct {
	rules []sqlc.EgressRule
	idx   int
}

func (*fakeEgressRuleRows) Close()                                       {}
func (*fakeEgressRuleRows) Err() error                                   { return nil }
func (*fakeEgressRuleRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*fakeEgressRuleRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*fakeEgressRuleRows) RawValues() [][]byte                          { return nil }
func (*fakeEgressRuleRows) Conn() *pgx.Conn                              { return nil }
func (*fakeEgressRuleRows) TypeMap() *pgtype.Map                         { return nil }
func (*fakeEgressRuleRows) Values() ([]any, error)                       { return nil, nil }

func (r *fakeEgressRuleRows) Next() bool {
	r.idx++
	return r.idx < len(r.rules)
}

func (r *fakeEgressRuleRows) Scan(dest ...any) error {
	rule := r.rules[r.idx]
	*dest[0].(*string) = rule.ID
	*dest[1].(*string) = rule.TenantID
	*dest[2].(*pgtype.Text) = rule.ProjectID
	*dest[3].(*string) = rule.Domain
	*dest[4].(*string) = rule.Cidr
	*dest[5].(*[]int32) = rule.Ports
	*dest[6].(*string) = rule.Action
	*dest[7].(*pgtype.Timestamptz) = rule.ExpiresAt
	*dest[8].(*string) = rule.Description
	*dest[9].(*string) = rule.Source
	*dest[10].(*string) = rule.CreatedBy
	*dest[11].(*pgtype.Timestamptz) = rule.CreatedAt
	*dest[12].(*pgtype.Timestamptz) = rule.UpdatedAt
	return nil
}

type fakePlatformEgressStore struct{ db *fakePlatformEgressDB }

func (s *fakePlatformEgressStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *fakePlatformEgressStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakePlatformEgressStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakePlatformEgressStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func TestPlatformEgressForceRetryRestoresMinimalAfterTunnelDeleteAndInvalidateTimeout(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	db := &fakePlatformEgressDB{
		egressMode:         domain.SandboxEgressModePlatform,
		failNextInvalidate: true,
	}
	drv := &fakePlatformEgressDriver{}
	drv.onApply = func(_ provider.NativeEgress) error {
		if db.egressMode == domain.SandboxEgressModePlatform {
			db.egressMode = domain.SandboxEgressModeTunnel
			db.row = nil
		}
		return nil
	}

	svc := NewEgressService(&fakePlatformEgressStore{db: db}, nil, fixedPlatformClock{t: now}, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.SetPlatformEgress(drv, func(_ string) (PlatformAddrs, error) {
		return PlatformAddrs{Enroll: "https://api.opengent.example"}, nil
	})

	if _, err := svc.SyncPlatformEgressInstance(context.Background(), "tnt_1", "ins_1", now, false); err == nil {
		t.Fatal("expected error when invalidateOnLeaseLoss fails so River retries")
	}
	if db.invalidateCalls != 1 {
		t.Fatalf("invalidateCalls = %d, want 1", db.invalidateCalls)
	}
	if db.row != nil {
		t.Fatalf("expected state row still absent after failed invalidate UPSERT, got %+v", db.row)
	}

	retry, err := svc.SyncPlatformEgressInstance(context.Background(), "tnt_1", "ins_1", now.Add(time.Second), true)
	if err != nil {
		t.Fatalf("force retry failed: %v", err)
	}
	if retry != 0 {
		t.Fatalf("force retry snooze = %v, want 0", retry)
	}
	if len(drv.applied) != 2 {
		t.Fatalf("ApplyEgress calls = %d, want 2 (stale wide push + forced minimal restore)", len(drv.applied))
	}
	if drv.applied[0].Minimal || !slices.Contains(drv.applied[0].AllowDomains, "allowed.example.com") {
		t.Fatalf("first ApplyEgress policy = %+v, want non-minimal policy allowing allowed.example.com", drv.applied[0])
	}
	if !drv.applied[1].Minimal {
		t.Fatalf("second ApplyEgress policy Minimal = false, want true (restored minimal policy)")
	}
	if db.row != nil {
		t.Fatalf("expected state row deleted after minimal restore on tunnel mode, got %+v", db.row)
	}
}
