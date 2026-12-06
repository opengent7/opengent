//go:build integration

package lifecycle

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestCheckRestartOperationPersistedRequiresInstanceRowLock 直接驱动同步对账路径 checkRestartOperationPersisted，
// 验证必须先获取与原重启事务相同的实例行锁（LockInstance），再查询 operation ID（D-126）：
//  1. 原事务持续持锁且同步对账上下文超时时，必须返回 persisted=false, known=false（绝不把在途 COMMIT 误判为已回滚）；
//  2. 原事务持锁并在对账等待期间 COMMIT 后，必须返回 persisted=true, known=true；
//  3. 原事务持锁并在对账等待期间 ROLLBACK 后，必须返回 persisted=false, known=true。
func TestCheckRestartOperationPersistedRequiresInstanceRowLock(t *testing.T) {
	ctx := context.Background()
	db, logger := startQueueDB(t)
	c := NewController(Options{Logger: logger, Store: db})

	planID := ids.New(ids.Plan)
	tntID := ids.New(ids.Tenant)
	prjID := ids.New(ids.Project)
	usrID := ids.New(ids.User)
	rtvID := ids.New(ids.RuntimeVersion)
	instID := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Test Plan')`, planID, "p-"+planID[4:10]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'Test Tenant', $3)`, tntID, "t-"+tntID[4:10], planID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, 'User')`, usrID, "u-"+usrID[4:10]+"@example.com"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name, created_by) VALUES ($1, $2, 'proj', 'proj', $3)`, prjID, tntID, usrID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, '1.0.0', 'img@sha256:0000000000000000000000000000000000000000000000000000000000000001', '1.0.0', 'published')`, rtvID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, runtime_version_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image)
			VALUES ($1, $2, $3, $4, 'inst-lock-test', 'running', 'running', $5, 'standard-2c4g', 2000, 4294967296, 10737418240, 'img@sha256:0000000000000000000000000000000000000000000000000000000000000001')
		`, instID, tntID, prjID, usrID, rtvID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	holdAndFinish := func(opID string, commit bool, hold time.Duration) (lockHeld <-chan struct{}, done <-chan error) {
		held := make(chan struct{})
		fin := make(chan error, 1)
		go func() {
			fin <- db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(q *sqlc.Queries, tx pgx.Tx) error {
				if _, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tntID, ID: instID}); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, created_at, finished_at)
					VALUES ($1, $2, $3, $4, 'restart', 'succeeded', 'done', 'system', now(), now())
				`, opID, tntID, prjID, instID); err != nil {
					return err
				}
				close(held)
				time.Sleep(hold)
				if !commit {
					return errors.New("intentional rollback")
				}
				return nil
			})
		}()
		return held, fin
	}

	// 1) 行锁等待超时：原事务仍在执行 COMMIT（持有 LockInstance），同步对账必须超时返回 persisted=false, known=false。
	opTimeout := ids.New(ids.Operation)
	held1, done1 := holdAndFinish(opTimeout, true, 700*time.Millisecond)
	select {
	case <-held1:
	case err := <-done1:
		t.Fatalf("tx1 exited before holding lock: %v", err)
	}
	shortCtx, cancel1 := context.WithTimeout(ctx, 200*time.Millisecond)
	persisted1, known1 := c.checkRestartOperationPersisted(shortCtx, tntID, instID, opTimeout)
	cancel1()
	if persisted1 || known1 {
		t.Fatalf("while original tx holds LockInstance and check times out: got persisted=%v known=%v, want false/false (LockInstance missing?)", persisted1, known1)
	}
	if err := <-done1; err != nil {
		t.Fatalf("tx1 commit failed: %v", err)
	}
	// 原事务提交后再次对账，必须看到 persisted=true, known=true。
	persistedAfter, knownAfter := c.checkRestartOperationPersisted(ctx, tntID, instID, opTimeout)
	if !persistedAfter || !knownAfter {
		t.Fatalf("after tx1 committed: got persisted=%v known=%v, want true/true", persistedAfter, knownAfter)
	}

	// 2) 原事务在同步对账等待期间提交：必须阻塞等待直到锁释放并看到新操作（persisted=true, known=true）。
	opCommit := ids.New(ids.Operation)
	held2, done2 := holdAndFinish(opCommit, true, 350*time.Millisecond)
	select {
	case <-held2:
	case err := <-done2:
		t.Fatalf("tx2 exited before holding lock: %v", err)
	}
	start2 := time.Now()
	persisted2, known2 := c.checkRestartOperationPersisted(ctx, tntID, instID, opCommit)
	elapsed2 := time.Since(start2)
	if err := <-done2; err != nil {
		t.Fatalf("tx2 commit failed: %v", err)
	}
	if !persisted2 || !known2 || elapsed2 < 250*time.Millisecond {
		t.Fatalf("wait-for-commit: persisted=%v known=%v elapsed=%v, want true/true and waited for lock", persisted2, known2, elapsed2)
	}

	// 3) 原事务在同步对账等待期间回滚：必须等待锁释放并确认操作不存在（persisted=false, known=true）。
	opRollback := ids.New(ids.Operation)
	held3, done3 := holdAndFinish(opRollback, false, 350*time.Millisecond)
	select {
	case <-held3:
	case err := <-done3:
		t.Fatalf("tx3 exited before holding lock: %v", err)
	}
	start3 := time.Now()
	persisted3, known3 := c.checkRestartOperationPersisted(ctx, tntID, instID, opRollback)
	elapsed3 := time.Since(start3)
	<-done3
	if persisted3 || !known3 || elapsed3 < 250*time.Millisecond {
		t.Fatalf("wait-for-rollback: persisted=%v known=%v elapsed=%v, want false/true and waited for lock", persisted3, known3, elapsed3)
	}
}
