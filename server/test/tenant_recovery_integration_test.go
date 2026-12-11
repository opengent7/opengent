//go:build integration

package test

import (
	"context"
	"encoding/xml"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestTenantDeletionPreservesUnfinishedRecovery(t *testing.T) {
	ctx := context.Background()
	var objectDeletes atomic.Int32
	var objects sync.Map
	objectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			objectDeletes.Add(1)
			objects.Delete(strings.TrimPrefix(r.URL.Path, "/snapshots/"))
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		listing := struct {
			XMLName     xml.Name `xml:"ListBucketResult"`
			Name        string
			IsTruncated bool
			Contents    []struct{ Key string }
		}{Name: "snapshots"}
		objects.Range(func(key, _ any) bool {
			if strings.HasPrefix(key.(string), r.URL.Query().Get("prefix")) {
				listing.Contents = append(listing.Contents, struct{ Key string }{Key: key.(string)})
			}
			return true
		})
		_ = xml.NewEncoder(w).Encode(listing)
	}))
	t.Cleanup(objectServer.Close)
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{Endpoint: strings.TrimPrefix(objectServer.URL, "http://"), Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk", Region: "us-east-1", AddressingStyle: config.AddressingPath, PresignTTL: time.Hour}
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "tenant-recovery", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	waitOp := func(opID, status string) {
		t.Helper()
		eventually(t, "operation reaches "+status, func() bool {
			return c.do(http.MethodGet, "/operations/"+opID, nil, bearer(w.super), h).str("status") == status
		})
	}
	r = c.do(http.MethodPost, "/instances/"+id+":snapshot", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	source := opOf(r)["snapshot_id"].(string)
	waitOp(opOf(r)["id"].(string), "succeeded")
	lp.waitState(t, id, "running")
	f.rt.restoreFails.Store(true)
	r = c.do(http.MethodPost, "/instances/"+id+":rebuild", map[string]any{"snapshot_id": source}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	backup := opOf(r)["snapshot_id"].(string)
	if backup == source {
		t.Fatal("the original recovery source and pre-rebuild backup must be distinct")
	}
	waitOp(opOf(r)["id"].(string), "failed")
	lp.waitState(t, id, "failed")
	wantObjects := map[string]string{}
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		for _, snapshotID := range []string{source, backup} {
			snap, err := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: w.tenantA, ID: snapshotID})
			if err != nil {
				return err
			}
			key := snap.ObjectKey + "/00000"
			wantObjects[key] = "ciphertext-" + snapshotID
			objects.Store(key, wantObjects[key])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	providerDeletes := f.count(f.deletes, id)
	// Even with platform default deletion_grace_hours=0, member delete on a D-068 protected instance falls back to 24h delete_pending and remains undeletable.
	delResp := c.do(http.MethodDelete, "/instances/"+id, nil, bearer(w.memberA), h)
	expect(t, delResp, http.StatusAccepted, "")
	deleteAfter, _ := time.Parse(time.RFC3339, instOf(delResp)["delete_after"].(string))
	if instOf(delResp)["state"] != "delete_pending" || time.Until(deleteAfter) < 23*time.Hour {
		t.Fatalf("protected delete under grace=0 must keep a 24h undeletable window: %v", delResp.body)
	}
	waitOp(opOf(delResp)["id"].(string), "succeeded")
	undelResp := c.do(http.MethodPost, "/instances/"+id+":undelete", nil, bearer(w.memberA), h)
	expect(t, undelResp, http.StatusAccepted, "")
	if instOf(undelResp)["state"] != "stopped" {
		t.Fatalf("protected instance could not be undeleted: %v", undelResp.body)
	}

	r = c.do(http.MethodPost, "/tenants/"+w.slugA+":delete", map[string]any{"confirm_slug": w.slugA}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	later := time.Now().Add(31 * 24 * time.Hour)
	if err := lp.built.TenantDeletion.SweepDeletions(ctx, later); err != nil {
		t.Fatal(err)
	}
	eventually(t, "instance soft-deleted in suspended tenant", func() bool {
		return c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.super), h).str("state") == "delete_pending"
	})
	eventually(t, "soft deletion finishes before purge retries", func() bool {
		var active bool
		err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
			_, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: w.tenantA, InstanceID: id})
			active = err == nil
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return !active
	})
	for range 3 {
		if err := lp.built.TenantDeletion.SweepDeletions(ctx, later); err != nil {
			t.Fatal(err)
		}
		if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
			pin, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: w.tenantA, InstanceID: id})
			if err != nil {
				return err
			}
			if pin.SnapshotID.String != source || pin.BackupSnapshotID.String != backup {
				t.Fatalf("tenant purge changed the recovery sources: %+v", pin)
			}
			for _, snapshotID := range []string{source, backup} {
				snap, err := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: w.tenantA, ID: snapshotID})
				if err != nil {
					return err
				}
				if snap.Status != "available" {
					t.Fatalf("tenant purge changed snapshot %s to %s", snapshotID, snap.Status)
				}
				pinned, err := q.SnapshotRecoveryReferenced(ctx, sqlc.SnapshotRecoveryReferencedParams{TenantID: w.tenantA, InstanceID: id, SnapshotID: pgtype.Text{String: snapshotID, Valid: true}})
				if err != nil {
					return err
				}
				if !pinned {
					t.Fatalf("snapshot %s lost its recovery protection", snapshotID)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		r = c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.super), h)
		expect(t, r, http.StatusOK, "")
		if r.str("state") != "delete_pending" {
			t.Fatalf("protected instance was purged: %v", r.body)
		}
		r = c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.super))
		expect(t, r, http.StatusOK, "")
		if r.str("status") != "deleting" {
			t.Fatalf("tenant deletion state changed: %v", r.body)
		}
	}
	if f.count(f.deletes, id) != providerDeletes {
		t.Fatal("tenant expiry deleted the protected instance's data")
	}
	for key, want := range wantObjects {
		if got, ok := objects.Load(key); !ok || got != want {
			t.Fatalf("tenant expiry changed recovery object %s", key)
		}
	}
	if got := objectDeletes.Load(); got != 0 {
		t.Fatalf("tenant expiry deleted recovery objects: %d delete calls", got)
	}
}
