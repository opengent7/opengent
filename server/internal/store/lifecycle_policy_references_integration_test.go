//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type lifecyclePolicyReferenceFixture struct {
	tenantID, projectID, targetID, classID, instanceID string
}

func seedLifecyclePolicyReferences(t *testing.T, s *Store) (a, b lifecyclePolicyReferenceFixture, userID string) {
	t.Helper()
	ctx := context.Background()
	tenantA, tenantB, userID := seed(t, s)
	runtimeID := ids.New(ids.RuntimeVersion)
	if err := s.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.CreateRuntimeVersion(ctx, sqlc.CreateRuntimeVersionParams{
			ID: runtimeID, Version: runtimeID, ImageRef: "registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			T3Version: "test", AgentConstraints: []byte(`{}`), Features: []string{},
		})
		return err
	}); err != nil {
		t.Fatalf("create runtime: %v", err)
	}

	makeFixture := func(tenantID string) lifecyclePolicyReferenceFixture {
		t.Helper()
		f := lifecyclePolicyReferenceFixture{
			tenantID: tenantID, targetID: ids.New(ids.Target), classID: ids.New(ids.InstanceClass), instanceID: ids.New(ids.Instance),
		}
		err := s.WithScopeTx(ctx, Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			projects, err := q.ListProjects(ctx, tenantID)
			if err != nil {
				return err
			}
			if len(projects) != 1 {
				return fmt.Errorf("got %d projects, want 1", len(projects))
			}
			f.projectID = projects[0].ID
			if _, err := q.CreateTarget(ctx, sqlc.CreateTargetParams{
				ID: f.targetID, TenantID: tenantID, Name: f.targetID, Type: "docker", MinSandboxLevel: "standard", Labels: []byte(`{}`),
			}); err != nil {
				return err
			}
			if _, err := q.CreateInstanceClass(ctx, sqlc.CreateInstanceClassParams{
				ID: f.classID, TenantID: tenantID, Key: "test", Name: "Test", CpuMillis: 1000,
				MemoryBytes: 2 << 30, DiskBytes: 10 << 30, SandboxLevel: "standard",
				AllowedTargetTypes: []string{"docker"}, AllowedProjectIds: []string{},
			}); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `
				INSERT INTO agent_instances
				    (id, tenant_id, project_id, owner_id, name, state, target_id, instance_class,
				     cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image)
				VALUES ($1, $2, $3, $4, $5, 'purged', $6, 'test', 1000, $7, $8, $9, $10)`,
				f.instanceID, tenantID, f.projectID, userID, f.instanceID, f.targetID,
				int64(2<<30), int64(10<<30), runtimeID, "registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
			return err
		})
		if err != nil {
			t.Fatalf("seed lifecycle policy references for %s: %v", tenantID, err)
		}
		return f
	}
	return makeFixture(tenantA), makeFixture(tenantB), userID
}

func putReferencePolicy(ctx context.Context, q *sqlc.Queries, tenantID, userID, level, scopeID string) error {
	_, err := q.UpsertLifecyclePolicy(ctx, sqlc.UpsertLifecyclePolicyParams{
		ID: ids.New(ids.LifecyclePolicy), TenantID: tenantID, Level: level, ScopeID: scopeID,
		Settings: []byte(`{"idle_timeout_minutes":60}`), UpdatedBy: userID,
	})
	return err
}

func TestLifecyclePolicyReferenceCascades(t *testing.T) {
	s, _ := startPostgres(t)
	ctx := context.Background()
	a, _, userID := seedLifecyclePolicyReferences(t, s)

	if err := s.WithScopeTx(ctx, Scope{TenantID: a.tenantID, UserID: userID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		for level, scopeID := range map[string]string{
			"project": a.projectID, "target": a.targetID, "instance_class": a.classID, "instance": a.instanceID,
		} {
			if err := putReferencePolicy(ctx, q, a.tenantID, userID, level, scopeID); err != nil {
				return fmt.Errorf("put %s policy: %w", level, err)
			}
		}
		if rows, err := q.DeleteTarget(ctx, sqlc.DeleteTargetParams{TenantID: a.tenantID, ID: a.targetID}); err != nil || rows != 1 {
			return fmt.Errorf("delete target: rows=%d: %w", rows, err)
		}
		if rows, err := q.DeleteInstanceClass(ctx, sqlc.DeleteInstanceClassParams{TenantID: a.tenantID, ID: a.classID}); err != nil || rows != 1 {
			return fmt.Errorf("delete instance class: rows=%d: %w", rows, err)
		}
		// The project owns a purged instance. Deleting it physically removes both
		// the project policy and the instance policy through native cascades.
		if rows, err := q.DeleteProject(ctx, sqlc.DeleteProjectParams{TenantID: a.tenantID, ID: a.projectID}); err != nil || rows != 1 {
			return fmt.Errorf("delete project: rows=%d: %w", rows, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.WithScopeTx(ctx, Scope{TenantID: a.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var policies, instances int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM lifecycle_policies WHERE tenant_id = $1`, a.tenantID).Scan(&policies); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_instances WHERE tenant_id = $1 AND id = $2`, a.tenantID, a.instanceID).Scan(&instances); err != nil {
			return err
		}
		if policies != 0 || instances != 0 {
			return fmt.Errorf("after cascades: policies=%d instances=%d", policies, instances)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLifecyclePolicyReferencesRejectCrossTenantScopes(t *testing.T) {
	s, _ := startPostgres(t)
	ctx := context.Background()
	a, b, userID := seedLifecyclePolicyReferences(t, s)

	for level, scopeID := range map[string]string{
		"project": b.projectID, "target": b.targetID, "instance_class": b.classID, "instance": b.instanceID,
	} {
		t.Run(level, func(t *testing.T) {
			err := s.WithScopeTx(ctx, Scope{TenantID: a.tenantID, UserID: userID}, func(q *sqlc.Queries, _ pgx.Tx) error {
				return putReferencePolicy(ctx, q, a.tenantID, userID, level, scopeID)
			})
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
				t.Fatalf("cross-tenant %s reference must fail with foreign-key violation, got %v", level, err)
			}
		})
	}
}

func TestLifecyclePolicyInsertConcurrentWithScopeDeleteLeavesNoOrphan(t *testing.T) {
	s, _ := startPostgres(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, _, userID := seedLifecyclePolicyReferences(t, s)

	deleted := make(chan struct{})
	allowCommit := make(chan struct{})
	deleteDone := make(chan error, 1)
	go func() {
		deleteDone <- s.WithScopeTx(ctx, Scope{TenantID: a.tenantID, UserID: userID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			rows, err := q.DeleteProject(ctx, sqlc.DeleteProjectParams{TenantID: a.tenantID, ID: a.projectID})
			if err != nil {
				return err
			}
			if rows != 1 {
				return fmt.Errorf("deleted %d projects, want 1", rows)
			}
			close(deleted)
			select {
			case <-allowCommit:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-deleted:
	case err := <-deleteDone:
		t.Fatalf("delete failed before taking the row lock: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	insertDone := make(chan error, 1)
	go func() {
		insertDone <- s.WithScopeTx(ctx, Scope{TenantID: a.tenantID, UserID: userID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			return putReferencePolicy(ctx, q, a.tenantID, userID, "project", a.projectID)
		})
	}()
	select {
	case err := <-insertDone:
		t.Fatalf("foreign-key insert returned before the deleting transaction committed: %v", err)
	case <-time.After(250 * time.Millisecond):
		// The FK key-share check is blocked by the uncommitted delete.
	}
	close(allowCommit)
	if err := <-deleteDone; err != nil {
		t.Fatalf("commit delete: %v", err)
	}
	var pgErr *pgconn.PgError
	if err := <-insertDone; !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Fatalf("insert after concurrent delete must fail with foreign-key violation, got %v", err)
	}

	if err := s.WithScopeTx(ctx, Scope{TenantID: a.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM lifecycle_policies WHERE tenant_id = $1 AND level = 'project' AND scope_id = $2`,
			a.tenantID, a.projectID).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			return fmt.Errorf("concurrent insert left %d orphan policies", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
