//go:build integration

package test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSnapshotDeletionProtectsActiveRebuild(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{Endpoint: "objects.example.test", Secure: true, Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk", Region: "us-east-1", AddressingStyle: config.AddressingVirtual, PresignTTL: time.Hour}
		cfg.Secrets.MasterKey = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	})
	w := setupWorld(t, c)
	ctx := context.Background()
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	owner := mustUserID(t, c, w.memberA)
	inst, snap := ids.New(ids.Instance), ids.New(ids.Snapshot)
	err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		_, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{ID: inst, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner, Name: "active-delete", InstanceClass: "standard-2c4g", CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard"})
		if err != nil {
			return err
		}
		_, err = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{TenantID: w.tenantA, ID: inst, State: "stopped"})
		if err != nil {
			return err
		}
		_, err = q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{ID: snap, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: inst, OwnerID: owner, Type: "manual"})
		if err != nil {
			return err
		}
		_, err = q.CompleteSnapshot(ctx, sqlc.CompleteSnapshotParams{TenantID: w.tenantA, ID: snap, SizeBytes: 100, Segments: 1})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	r := c.do(http.MethodPost, "/instances/"+inst+":rebuild", map[string]any{"skip_snapshot": true}, bearer(w.memberA), tenantHeader(w.slugA))
	expect(t, r, http.StatusAccepted, "")
	opID := opOf(r)["id"].(string)
	expect(t, c.do(http.MethodDelete, "/instances/"+inst+"/snapshots/"+snap, nil, bearer(w.memberA), tenantHeader(w.slugA)), http.StatusConflict, "INVALID_STATE")
	err = db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		op, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: w.tenantA, ID: opID})
		if err != nil {
			return err
		}
		if !op.RestoreSnapshotID.Valid || op.RestoreSnapshotID.String != snap {
			t.Fatalf("rebuild lost its snapshot: %+v", op)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotPackGCClaimsBeforeObjectDeletion(t *testing.T) {
	ctx := context.Background()
	var tenant, inst, snapA, snapB, pack, packKey string
	var failDelete atomic.Bool
	failDelete.Store(true)
	callbacks := make(chan error, 10)
	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			if strings.HasSuffix(r.URL.Path, "/"+pack) {
				callbacks <- db.WithScopeTx(ctx, store.Scope{TenantID: tenant}, func(q *sqlc.Queries, _ pgx.Tx) error {
					if _, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: tenant, ID: inst}); err != nil {
						return err
					}
					n, err := q.CreateSnapshotPackRef(ctx, sqlc.CreateSnapshotPackRefParams{TenantID: tenant, SnapshotID: snapB, PackID: pack})
					if err != nil {
						return err
					}
					if n != 0 {
						return fmt.Errorf("claimed pack accepted a new reference: %d", n)
					}
					return nil
				})
				if failDelete.Load() {
					w.Header().Set("Content-Type", "application/xml")
					w.WriteHeader(http.StatusForbidden)
					_, _ = fmt.Fprint(w, `<Error><Code>AccessDenied</Code><Message>test deletion failure</Message></Error>`)
					return
				}
			}
			w.WriteHeader(204)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = fmt.Fprint(w, `<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>snapshots</Name><IsTruncated>false</IsTruncated></ListBucketResult>`)
	}))
	defer objects.Close()
	c := newClient(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{Endpoint: strings.TrimPrefix(objects.URL, "http://"), Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk", Region: "us-east-1", AddressingStyle: config.AddressingPath, PresignTTL: time.Hour}
	})
	world := setupWorld(t, c)
	tenant = world.tenantA
	inst = ids.New(ids.Instance)
	snapA = ids.New(ids.Snapshot)
	snapB = ids.New(ids.Snapshot)
	pack = snapA + "-00000"
	packKey = "tenants/" + tenant + "/instances/" + inst + "/packs/" + pack
	rv := useDefaultRuntime(t, c, world.super, fakeDigestImage())
	owner := mustUserID(t, c, world.memberA)
	err := db.WithScopeTx(ctx, store.Scope{TenantID: tenant}, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{ID: inst, TenantID: tenant, ProjectID: world.p1, OwnerID: owner, Name: "gc-race", InstanceClass: "standard-2c4g", CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard"})
		if err != nil {
			return err
		}
		for _, s := range []string{snapA, snapB} {
			_, err = q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{ID: s, TenantID: tenant, ProjectID: world.p1, InstanceID: inst, OwnerID: owner, Type: "manual", ObjectKey: "tenants/" + tenant + "/instances/" + inst + "/snapshots/" + s})
			if err != nil {
				return err
			}
		}
		if err = q.CreateSnapshotPack(ctx, sqlc.CreateSnapshotPackParams{ID: pack, TenantID: tenant, ProjectID: world.p1, InstanceID: inst, OwnerID: owner, ObjectKey: packKey, SizeBytes: 12345}); err != nil {
			return err
		}
		if _, err = q.CreateSnapshotPackRef(ctx, sqlc.CreateSnapshotPackRefParams{TenantID: tenant, SnapshotID: snapA, PackID: pack}); err != nil {
			return err
		}
		_, err = q.CompleteSnapshotV2(ctx, sqlc.CompleteSnapshotV2Params{TenantID: tenant, ID: snapA, IndexBytes: 10})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	remove := func() response {
		return c.do(http.MethodDelete, "/instances/"+inst+"/snapshots/"+snapA, nil, bearer(world.memberA), tenantHeader(world.slugA))
	}
	expect(t, remove(), http.StatusServiceUnavailable, "UNAVAILABLE")
	select {
	case err := <-callbacks:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("pack deletion callback not reached")
	}
	err = db.WithScope(ctx, store.Scope{TenantID: tenant}, func(q *sqlc.Queries) error {
		packs, err := q.ListInstanceSnapshotPacks(ctx, sqlc.ListInstanceSnapshotPacksParams{TenantID: tenant, InstanceID: inst})
		if err != nil {
			return err
		}
		if len(packs) != 1 || !packs[0].Deleting {
			t.Fatalf("failed deletion lost its durable claim: %v", packs)
		}
		snap, err := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: tenant, ID: snapA})
		if err != nil {
			return err
		}
		if snap.Status != "deleting" {
			t.Fatal(snap.Status)
		}
		_, err = q.LatestAvailableSnapshotV2(ctx, sqlc.LatestAvailableSnapshotV2Params{TenantID: tenant, InstanceID: inst})
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("deleting baseline selected: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A previous-version insert must also be rejected by the database, even without the new SQL predicate.
	err = db.WithScopeTx(ctx, store.Scope{TenantID: tenant}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO snapshot_pack_refs (tenant_id,snapshot_id,pack_id) VALUES ($1,$2,$3)", tenant, snapB, pack)
		return err
	})
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "23514" {
		t.Fatalf("legacy reference accepted or wrong error: %v", err)
	}
	failDelete.Store(false)
	expect(t, remove(), http.StatusNoContent, "")
	select {
	case err := <-callbacks:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("retry did not delete the claimed pack")
	}
	err = db.WithScope(ctx, store.Scope{TenantID: tenant}, func(q *sqlc.Queries) error {
		packs, err := q.ListInstanceSnapshotPacks(ctx, sqlc.ListInstanceSnapshotPacksParams{TenantID: tenant, InstanceID: inst})
		if err != nil {
			return err
		}
		if len(packs) != 0 {
			t.Fatalf("pack not collected: %v", packs)
		}
		_, err = q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: tenant, ID: snapA})
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("snapshot retry not completed: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type snapshotSweepHookStore struct {
	*store.Store
	hook func()
}

func (s *snapshotSweepHookStore) WithScope(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries) error) error {
	err := s.Store.WithScope(ctx, sc, fn)
	if err == nil && sc.Platform && s.hook != nil {
		h := s.hook
		s.hook = nil
		h()
	}
	return err
}

func TestArchiveSweepPreservesConcurrentRestoreSnapshot(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{Endpoint: "objects.example.test", Secure: true, Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk", Region: "us-east-1", AddressingStyle: config.AddressingVirtual, PresignTTL: time.Hour}
		cfg.Secrets.MasterKey = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	})
	w := setupWorld(t, c)
	ctx := context.Background()
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	owner := mustUserID(t, c, w.memberA)
	inst, snap := ids.New(ids.Instance), ids.New(ids.Snapshot)
	sc := store.Scope{TenantID: w.tenantA}
	err := db.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{ID: inst, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner, Name: "archive-sweep-race", InstanceClass: "standard-2c4g", CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard"})
		if err != nil {
			return err
		}
		_, err = q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{ID: snap, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: inst, OwnerID: owner, Type: "reclaim"})
		if err != nil {
			return err
		}
		_, err = q.CompleteSnapshot(ctx, sqlc.CompleteSnapshotParams{TenantID: w.tenantA, ID: snap, SizeBytes: 100, Segments: 1})
		if err != nil {
			return err
		}
		if err = q.SetArchiveExpiry(ctx, sqlc.SetArchiveExpiryParams{TenantID: w.tenantA, ID: inst, ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true}}); err != nil {
			return err
		}
		_, err = q.ArchiveInstance(ctx, sqlc.ArchiveInstanceParams{TenantID: w.tenantA, ID: inst, SnapshotID: pgtype.Text{String: snap, Valid: true}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var opID string
	hooked := &snapshotSweepHookStore{Store: db, hook: func() {
		r := c.do(http.MethodPost, "/instances/"+inst+":restore", nil, bearer(w.memberA), tenantHeader(w.slugA))
		expect(t, r, http.StatusAccepted, "")
		opID = opOf(r)["id"].(string)
		// Complete the restore before the sweep continues. The active-operation deletion guard must not mask a stale purge decision.
		if err := db.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error {
			if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{TenantID: w.tenantA, ID: inst, State: "running"}); err != nil {
				return err
			}
			_, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{TenantID: w.tenantA, ID: opID, Status: "succeeded"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}}
	rec := audit.NewRecorder(clock.Real{})
	svc := service.NewReclaimService(hooked, nil, nil, rec, discard)
	svc.EnableSnapshots(service.NewSnapshotService(db, rec, nil))
	if err := svc.SweepReclaim(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	err = db.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		op, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: w.tenantA, ID: opID})
		if err != nil {
			return err
		}
		if !op.RestoreSnapshotID.Valid || op.RestoreSnapshotID.String != snap {
			t.Fatal("sweep removed restore snapshot")
		}
		i, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: w.tenantA, ID: inst})
		if err != nil {
			return err
		}
		if i.State != "running" {
			t.Fatal(i.State)
		}
		saved, err := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: w.tenantA, ID: snap})
		if err != nil {
			return err
		}
		if saved.Status != "available" {
			t.Fatalf("restore snapshot changed: %s", saved.Status)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotCaptureProtectsPreviousSnapshot(t *testing.T) {
	for _, kind := range []string{lifecycle.OpSnapshot, lifecycle.OpReclaim} {
		t.Run(kind, func(t *testing.T) {
			c := newClient(t, nil)
			w := setupWorld(t, c)
			ctx := context.Background()
			rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
			owner := mustUserID(t, c, w.memberA)
			inst, baseline, upload, opID := ids.New(ids.Instance), ids.New(ids.Snapshot), ids.New(ids.Snapshot), ids.New(ids.Operation)
			err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
				_, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{ID: inst, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner, Name: "capture", InstanceClass: "standard-2c4g", CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard"})
				if err != nil {
					return err
				}
				for _, id := range []string{baseline, upload} {
					if _, err = q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{ID: id, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: inst, OwnerID: owner, Type: "manual"}); err != nil {
						return err
					}
				}
				if _, err = q.CompleteSnapshotV2(ctx, sqlc.CompleteSnapshotV2Params{TenantID: w.tenantA, ID: baseline, IndexBytes: 10}); err != nil {
					return err
				}
				if _, err = q.CreateOperation(ctx, sqlc.CreateOperationParams{ID: opID, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: inst, Type: kind, Status: "running", Phase: "snapshot_upload", ActorType: "system"}); err != nil {
					return err
				}
				_, err = q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{TenantID: w.tenantA, ID: opID, SnapshotID: pgtype.Text{String: upload, Valid: true}})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			// The baseline is not recorded on the operation and the new snapshot has no pack references yet.
			remove := func() response {
				return c.do(http.MethodDelete, "/instances/"+inst+"/snapshots/"+baseline, nil, bearer(w.memberA), tenantHeader(w.slugA))
			}
			expect(t, remove(), http.StatusConflict, "INVALID_STATE")
			err = db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
				_, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{TenantID: w.tenantA, ID: opID, Status: "failed"})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			expect(t, remove(), http.StatusNoContent, "")
		})
	}
}

func TestSnapshotRestoreMissingSourceFailsClosed(t *testing.T) {
	for _, tc := range []struct{ kind, state, phase string }{{"rebuild", "rebuilding", "rebuild_delete"}, {"rebuild", "rebuilding", "restore"}, {"restore", "provisioning", "restore"}} {
		t.Run(tc.kind+"/"+tc.phase, func(t *testing.T) {
			c := newClient(t, nil)
			w := setupWorld(t, c)
			ctx := context.Background()
			rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
			owner := mustUserID(t, c, w.memberA)
			inst, opID := ids.New(ids.Instance), ids.New(ids.Operation)
			err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
				_, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{ID: inst, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner, Name: "missing-source", InstanceClass: "standard-2c4g", CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard"})
				if err != nil {
					return err
				}
				if _, err = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{TenantID: w.tenantA, ID: inst, State: tc.state}); err != nil {
					return err
				}
				_, err = q.CreateOperation(ctx, sqlc.CreateOperationParams{ID: opID, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: inst, Type: tc.kind, Status: "running", Phase: tc.phase, ActorType: "system"})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			ctl := lifecycle.NewController(lifecycle.Options{Store: db, Audit: audit.NewRecorder(clock.Real{}), Logger: discard})
			if err := ctl.Advance(ctx, w.tenantA, opID); err != nil {
				t.Fatal(err)
			}
			err = db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
				op, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: w.tenantA, ID: opID})
				if err != nil {
					return err
				}
				if op.Status != "failed" || op.ErrorCode != lifecycle.ReasonRestoreFailed {
					t.Fatalf("missing source did not fail closed: %+v", op)
				}
				i, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: w.tenantA, ID: inst})
				if err != nil {
					return err
				}
				if i.State != "failed" {
					t.Fatalf("empty instance was started: %s", i.State)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A reference inserted by an older controller holds only the trigger's pack lock. GC must wait and then query with a fresh snapshot.
func TestSnapshotPackGCWaitsForLegacyReference(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	owner := mustUserID(t, c, w.memberA)
	inst, snap := ids.New(ids.Instance), ids.New(ids.Snapshot)
	pack := snap + "-00000"
	sc := store.Scope{TenantID: w.tenantA}
	if err := db.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{ID: inst, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner, Name: "legacy-reference", InstanceClass: "standard-2c4g", CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard"}); err != nil {
			return err
		}
		if _, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{ID: snap, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: inst, OwnerID: owner, Type: "manual"}); err != nil {
			return err
		}
		return q.CreateSnapshotPack(ctx, sqlc.CreateSnapshotPackParams{ID: pack, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: inst, OwnerID: owner, ObjectKey: "packs/" + pack, SizeBytes: 100})
	}); err != nil {
		t.Fatal(err)
	}
	inserted, commit := make(chan struct{}), make(chan struct{})
	insertDone := make(chan error, 1)
	go func() {
		insertDone <- db.WithScopeTx(ctx, sc, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "INSERT INTO snapshot_pack_refs (tenant_id,snapshot_id,pack_id) VALUES ($1,$2,$3)", w.tenantA, snap, pack); err != nil {
				return err
			}
			close(inserted)
			select {
			case <-commit:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-inserted:
	case err := <-insertDone:
		t.Fatalf("insert failed: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waiting, gcDone := make(chan struct{}), make(chan error, 1)
	go func() {
		gcDone <- db.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error {
			if _, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: w.tenantA, ID: inst}); err != nil {
				return err
			}
			close(waiting)
			if _, err := q.LockSnapshotPacksForGC(ctx, sqlc.LockSnapshotPacksForGCParams{TenantID: w.tenantA, InstanceID: inst}); err != nil {
				return err
			}
			packs, err := q.ClaimOrphanSnapshotPacks(ctx, sqlc.ClaimOrphanSnapshotPacksParams{TenantID: w.tenantA, InstanceID: inst})
			if err != nil {
				return err
			}
			if len(packs) != 0 {
				return fmt.Errorf("GC claimed a pack after its reference committed: %v", packs)
			}
			return nil
		})
	}()
	select {
	case <-waiting:
	case err := <-gcDone:
		t.Fatalf("GC failed before lock: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-gcDone:
		t.Fatalf("GC did not wait for the in-flight reference: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(commit)
	if err := <-insertDone; err != nil {
		t.Fatal(err)
	}
	if err := <-gcDone; err != nil {
		t.Fatal(err)
	}
}
