//go:build integration

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type ssoPGFixture struct {
	db       *store.Store
	svc      *SSOService
	tenantID string
	slug     string
	issuer   string
	revision string
	users    []string
}

func setupSSOPGFixture(tb testing.TB, userCount int) *ssoPGFixture {
	tb.Helper()
	ctx := context.Background()
	pgURL := sharedPGPool.FreshMigratedDB(tb)
	db, err := store.Open(ctx, pgURL, 64, "opengent_app")
	if err != nil {
		tb.Fatalf("open store: %v", err)
	}
	tb.Cleanup(db.Close)

	clk := clock.Real{}
	box, err := secret.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		tb.Fatal(err)
	}
	signer, err := auth.NewTokenSigner([]byte("0123456789abcdef0123456789abcdef"), 15*time.Minute, clk)
	if err != nil {
		tb.Fatal(err)
	}
	aud := audit.NewRecorder(clk)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authSvc := &AuthService{
		store:   db,
		signer:  signer,
		audit:   aud,
		clock:   clk,
		limiter: allowAllLimiter{},
		cfg:     AuthConfig{RefreshTokenTTL: 24 * time.Hour},
	}
	svc := NewSSOService(db, aud, box, authSvc, allowAllLimiter{}, clk, "https://opengent.test", logger, nil, true)
	svc.SetFlowV2(true)

	tenantID := ids.New(ids.Tenant)
	slug := "sso-perf-" + tenantID[len(tenantID)-6:]
	issuer := "https://idp." + slug + ".example.com"
	sealed, err := box.Seal([]byte("secret-value-1234"), "tenant_sso:"+tenantID)
	if err != nil {
		tb.Fatal(err)
	}
	mappings, err := json.Marshal([]domain.RoleMapping{
		{Group: "admins", Role: authz.TenantAdmin},
		{Group: "eng", Role: authz.Member},
	})
	if err != nil {
		tb.Fatal(err)
	}
	users := make([]string, userCount)
	var revision string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id) VALUES ($1, $2, $3, 'active', 'pln_default')`, tenantID, slug, slug); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO tenant_sso_providers (id, tenant_id, issuer, client_id, client_secret_enc, client_secret_last4,
				groups_claim, role_mappings, default_role, enabled, protocol, org_id, agent_id)
			VALUES ($1, $2, $3, 'client_1', $4, '1234', 'groups', $5, 'member', true, 'oidc', '', '')
			RETURNING identity_revision`,
			ids.New(ids.SSOProvider), tenantID, issuer, sealed, mappings,
		).Scan(&revision); err != nil {
			return err
		}
		for i := range userCount {
			uid := ids.New(ids.User)
			users[i] = uid
			email := fmt.Sprintf("u%03d@%s.example.com", i, slug)
			role := authz.Member
			if i < 2 {
				role = authz.TenantAdmin
			}
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status, is_super_admin) VALUES ($1, $2, $3, 'human', 'active', false)`, uid, email, email); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, $3, 'active')`, tenantID, uid, role); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO oidc_identities (tenant_id, issuer, subject, user_id) VALUES ($1, $2, $3, $4)`, tenantID, issuer, fmt.Sprintf("sub-%03d", i), uid); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		tb.Fatalf("seed sso fixture: %v", err)
	}
	return &ssoPGFixture{
		db:       db,
		svc:      svc,
		tenantID: tenantID,
		slug:     slug,
		issuer:   issuer,
		revision: revision,
		users:    users,
	}
}

func (f *ssoPGFixture) seedCompletionBatch(tb testing.TB, wave int, userIndices []int, groups []string) (codes, bindings []string) {
	tb.Helper()
	ctx := context.Background()
	groupsJSON, err := json.Marshal(groups)
	if err != nil {
		tb.Fatal(err)
	}
	codes = make([]string, len(userIndices))
	bindings = make([]string, len(userIndices))
	if err := f.db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		for j, idx := range userIndices {
			code := fmt.Sprintf("%s.w%d-u%d-%s", f.slug, wave, idx, randomToken())
			binding := fmt.Sprintf("bind-%d-%d", wave, idx)
			codes[j] = code
			bindings[j] = binding
			batch.Queue(`
				INSERT INTO oidc_login_states (
					tenant_id, state_hash, code_verifier, nonce, return_to, expires_at,
					flow_version, status, browser_binding_hash, completion_code_hash,
					completion_user_id, completion_kind, completion_issuer, completion_subject,
					completion_groups, completion_email, completion_name, identity_revision
				) VALUES (
					$1, $2, 'verifier', 'nonce', '/projects', now() + interval '5 minutes',
					2, 'pending_completion', $3, $4,
					$5, 'bound', $6, $7,
					$8, $9, 'User', $10
				)`,
				f.tenantID,
				auth.HashToken("state-"+code),
				auth.HashToken(binding),
				auth.HashToken(code),
				f.users[idx],
				f.issuer,
				fmt.Sprintf("sub-%03d", idx),
				groupsJSON,
				fmt.Sprintf("u%03d@%s.example.com", idx, f.slug),
				f.revision,
			)
		}
		br := tx.SendBatch(ctx, batch)
		for range userIndices {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return err
			}
		}
		return br.Close()
	}); err != nil {
		tb.Fatalf("seed completion batch: %v", err)
	}
	return codes, bindings
}

func BenchmarkSSOConcurrentLoginsPG18(b *testing.B) {
	const workers = 32
	f := setupSSOPGFixture(b, workers+2)
	indices := make([]int, workers)
	for i := range workers {
		indices[i] = i + 2
	}

	b.Run("32ConcurrentUsers", func(b *testing.B) {
		ctx := context.Background()
		var totalDuration atomic.Int64
		b.ResetTimer()
		for wave := range b.N {
			b.StopTimer()
			codes, bindings := f.seedCompletionBatch(b, wave, indices, []string{"eng"})
			start := make(chan struct{})
			var wg sync.WaitGroup
			errCh := make(chan error, workers)
			b.StartTimer()
			t0 := time.Now()
			for i := range workers {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					<-start
					res, err := f.svc.CompleteLogin(ctx, codes[idx], bindings[idx])
					if err != nil {
						errCh <- err
						return
					}
					if res == nil || res.Tokens == nil {
						errCh <- fmt.Errorf("missing tokens for worker %d", idx)
					}
				}(i)
			}
			close(start)
			wg.Wait()
			totalDuration.Add(int64(time.Since(t0)))
			b.StopTimer()
			close(errCh)
			for err := range errCh {
				b.Fatalf("CompleteLogin failed: %v", err)
			}
		}
		elapsed := time.Duration(totalDuration.Load())
		if elapsed > 0 {
			b.ReportMetric(float64(b.N*workers)/elapsed.Seconds(), "logins/s")
		}
	})

	b.Run("32ConcurrentUsersDuringAdminLock25ms", func(b *testing.B) {
		ctx := context.Background()
		var totalDuration atomic.Int64
		b.ResetTimer()
		for wave := range b.N {
			b.StopTimer()
			codes, bindings := f.seedCompletionBatch(b, 100000+wave, indices, []string{"eng"})
			lockHeld := make(chan struct{})
			lockRelease := make(chan struct{})
			lockErr := make(chan error, 1)
			go func() {
				lockErr <- f.db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
					if err := q.LockTenantAdmins(ctx, f.tenantID); err != nil {
						return err
					}
					close(lockHeld)
					<-lockRelease
					return nil
				})
			}()
			waitForAdminLock(b, lockHeld, lockErr, lockRelease)
			start := make(chan struct{})
			var wg sync.WaitGroup
			errCh := make(chan error, workers)
			b.StartTimer()
			t0 := time.Now()
			go func() {
				time.Sleep(25 * time.Millisecond)
				close(lockRelease)
			}()
			for i := range workers {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					<-start
					res, err := f.svc.CompleteLogin(ctx, codes[idx], bindings[idx])
					if err != nil {
						errCh <- err
						return
					}
					if res == nil || res.Tokens == nil {
						errCh <- fmt.Errorf("missing tokens for worker %d", idx)
					}
				}(i)
			}
			close(start)
			wg.Wait()
			totalDuration.Add(int64(time.Since(t0)))
			b.StopTimer()
			if err := <-lockErr; err != nil {
				b.Fatalf("admin lock holder failed: %v", err)
			}
			close(errCh)
			for err := range errCh {
				b.Fatalf("CompleteLogin failed: %v", err)
			}
		}
		elapsed := time.Duration(totalDuration.Load())
		if elapsed > 0 {
			b.ReportMetric(float64(b.N*workers)/elapsed.Seconds(), "logins/s")
		}
	})
}

func waitForAdminLock(tb testing.TB, lockHeld <-chan struct{}, lockErr <-chan error, release chan struct{}) {
	tb.Helper()
	select {
	case <-lockHeld:
		return
	case err := <-lockErr:
		close(release)
		tb.Fatalf("admin lock holder failed before acquiring lock: %v", err)
	case <-time.After(10 * time.Second):
		close(release)
		tb.Fatal("timed out waiting for admin lock holder")
	}
}

func (f *ssoPGFixture) memberRoleStatus(t *testing.T, userID string) (role, status string, exists bool) {
	t.Helper()
	ctx := context.Background()
	err := f.db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: f.tenantID, UserID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		role, status, exists = m.Role, m.Status, true
		return nil
	})
	if err != nil {
		t.Fatalf("get membership: %v", err)
	}
	return role, status, exists
}

func TestSSOSyncMembershipBoundaryMatrixPG18(t *testing.T) {
	f := setupSSOPGFixture(t, 6)
	ctx := context.Background()

	t.Run("unchanged active member and admin bypass LockTenantAdmins completely", func(t *testing.T) {
		lockHeld := make(chan struct{})
		releaseLock := make(chan struct{})
		lockErr := make(chan error, 1)
		go func() {
			lockErr <- f.db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
				if err := q.LockTenantAdmins(ctx, f.tenantID); err != nil {
					return err
				}
				close(lockHeld)
				<-releaseLock
				return nil
			})
		}()
		waitForAdminLock(t, lockHeld, lockErr, releaseLock)
		defer func() {
			close(releaseLock)
			if err := <-lockErr; err != nil {
				t.Fatalf("lock holder failed: %v", err)
			}
		}()

		loginCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()

		codesM, bindsM := f.seedCompletionBatch(t, 1, []int{2}, []string{"eng"})
		resM, err := f.svc.CompleteLogin(loginCtx, codesM[0], bindsM[0])
		if err != nil || resM == nil || resM.Tokens == nil {
			t.Fatalf("unchanged active member blocked or failed under LockTenantAdmins: res=%+v err=%v", resM, err)
		}

		codesA, bindsA := f.seedCompletionBatch(t, 2, []int{0}, []string{"admins"})
		resA, err := f.svc.CompleteLogin(loginCtx, codesA[0], bindsA[0])
		if err != nil || resA == nil || resA.Tokens == nil {
			t.Fatalf("unchanged active tenant_admin blocked or failed under LockTenantAdmins: res=%+v err=%v", resA, err)
		}
	})

	t.Run("role promotion and demotion enforce last-admin guard", func(t *testing.T) {
		codesUp, bindsUp := f.seedCompletionBatch(t, 3, []int{2}, []string{"admins"})
		if res, err := f.svc.CompleteLogin(ctx, codesUp[0], bindsUp[0]); err != nil || res.Tokens == nil {
			t.Fatalf("promote member->admin err = %v", err)
		}
		if role, status, ok := f.memberRoleStatus(t, f.users[2]); !ok || role != authz.TenantAdmin || status != "active" {
			t.Fatalf("after promotion got ok=%v role=%s status=%s", ok, role, status)
		}

		for _, idx := range []int{2, 1} {
			codesDown, bindsDown := f.seedCompletionBatch(t, 10+idx, []int{idx}, []string{"eng"})
			if res, err := f.svc.CompleteLogin(ctx, codesDown[0], bindsDown[0]); err != nil || res.Tokens == nil {
				t.Fatalf("demote user[%d] err = %v", idx, err)
			}
			if role, _, _ := f.memberRoleStatus(t, f.users[idx]); role != authz.Member {
				t.Fatalf("user[%d] role = %s, want member", idx, role)
			}
		}

		codesLast, bindsLast := f.seedCompletionBatch(t, 20, []int{0}, []string{"eng"})
		if res, err := f.svc.CompleteLogin(ctx, codesLast[0], bindsLast[0]); err != nil || res.Tokens == nil {
			t.Fatalf("last admin login err = %v", err)
		}
		if role, _, _ := f.memberRoleStatus(t, f.users[0]); role != authz.TenantAdmin {
			t.Fatalf("last tenant admin was demoted to %s", role)
		}
	})

	t.Run("disabled membership missing membership and invalid user kinds rejected cleanly", func(t *testing.T) {
		if err := f.db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE memberships SET status = 'disabled' WHERE tenant_id = $1 AND user_id = $2`, f.tenantID, f.users[3]); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM memberships WHERE tenant_id = $1 AND user_id = $2`, f.tenantID, f.users[4]); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE users SET is_super_admin = true WHERE id = $1`, f.users[5]); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		for _, tc := range []struct {
			name string
			wave int
			idx  int
		}{
			{"disabled membership", 30, 3},
			{"missing membership", 31, 4},
			{"superadmin user", 32, 5},
		} {
			codes, binds := f.seedCompletionBatch(t, tc.wave, []int{tc.idx}, []string{"eng"})
			_, err := f.svc.CompleteLogin(ctx, codes[0], binds[0])
			if err == nil || errs.From(err).Code != errs.CodeUnauthenticated {
				t.Fatalf("%s: err = %v, want UNAUTHENTICATED", tc.name, err)
			}
		}
		if _, status, ok := f.memberRoleStatus(t, f.users[3]); !ok || status != "disabled" {
			t.Fatalf("disabled membership resurrected: ok=%v status=%s", ok, status)
		}
		if _, _, ok := f.memberRoleStatus(t, f.users[4]); ok {
			t.Fatal("missing membership must not be created on bound login")
		}
	})

	t.Run("VerifyEmail fast path and slow path new-user rollback retry", func(t *testing.T) {
		existingTok := "ogv_existing_" + randomToken()
		newTok := "ogv_new_" + randomToken()
		if err := f.db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
				INSERT INTO oidc_email_verifications (token_hash, tenant_id, issuer, subject, email, name, groups, return_to, expires_at, flow_version, identity_revision)
				VALUES ($1, $2, $3, 'sub-verify-existing', $4, 'Existing', '["eng"]', '/admin', now() + interval '5 minutes', 1, $5),
				       ($6, $2, $3, 'sub-verify-new', $7, 'New User', '["eng"]', '/admin', now() + interval '5 minutes', 1, $5)`,
				auth.HashToken(existingTok), f.tenantID, f.issuer, fmt.Sprintf("u002@%s.example.com", f.slug), f.revision,
				auth.HashToken(newTok), fmt.Sprintf("brandnew@%s.example.com", f.slug),
			); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		lockHeld := make(chan struct{})
		releaseLock := make(chan struct{})
		lockErr := make(chan error, 1)
		go func() {
			lockErr <- f.db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
				if err := q.LockTenantAdmins(ctx, f.tenantID); err != nil {
					return err
				}
				close(lockHeld)
				<-releaseLock
				return nil
			})
		}()
		waitForAdminLock(t, lockHeld, lockErr, releaseLock)
		verifyCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		resExisting, err := f.svc.VerifyEmail(verifyCtx, existingTok, "")
		cancel()
		close(releaseLock)
		if lerr := <-lockErr; lerr != nil {
			t.Fatal(lerr)
		}
		if err != nil || resExisting == nil || resExisting.Tokens == nil {
			t.Fatalf("VerifyEmail existing active member failed under LockTenantAdmins: %v", err)
		}

		resNew, err := f.svc.VerifyEmail(ctx, newTok, "")
		if err != nil || resNew == nil || resNew.Tokens == nil {
			t.Fatalf("VerifyEmail new user slow-path retry failed: %v", err)
		}
		if _, err := f.svc.VerifyEmail(ctx, newTok, ""); err == nil || errs.From(err).Code != errs.CodeUnauthenticated {
			t.Fatalf("VerifyEmail replay must fail with UNAUTHENTICATED, got %v", err)
		}
	})
}

func TestSSOSyncMembershipConcurrencyAndDeadlockStressPG18(t *testing.T) {
	const (
		loginWorkers = 32
		loginWaves   = 4
		adminWorkers = 4
		adminOpsEach = 20
	)
	f := setupSSOPGFixture(t, loginWorkers+4)
	ctx := context.Background()

	toggleUsers := []string{f.users[1], f.users[2], f.users[3], f.users[4]}
	indices := make([]int, loginWorkers)
	for i := range loginWorkers {
		indices[i] = i + 2
	}

	waveCodes := make([][]string, loginWaves)
	waveBinds := make([][]string, loginWaves)
	for w := range loginWaves {
		waveCodes[w], waveBinds[w] = f.seedCompletionBatch(t, 500+w, indices, []string{"eng"})
	}

	var (
		wg           sync.WaitGroup
		deadlocks    atomic.Int64
		otherErrors  atomic.Int64
		loginSuccess atomic.Int64
		adminSuccess atomic.Int64
		start        = make(chan struct{})
		stopAdmins   = make(chan struct{})
		errMu        sync.Mutex
		firstErr     error
	)
	recordErr := func(err error) {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
			deadlocks.Add(1)
		} else {
			otherErrors.Add(1)
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}

	for a := range adminWorkers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			targetUID := toggleUsers[worker%len(toggleUsers)]
			for op := range adminOpsEach {
				select {
				case <-stopAdmins:
					return
				default:
				}
				nextRole := authz.TenantAdmin
				if op%2 == 1 {
					nextRole = authz.Member
				}
				err := f.db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
					if err := q.LockTenantAdmins(ctx, f.tenantID); err != nil {
						return err
					}
					m, err := q.GetSSOMembershipForUpdate(ctx, sqlc.GetSSOMembershipForUpdateParams{TenantID: f.tenantID, UserID: targetUID})
					if err != nil {
						return err
					}
					admins, err := q.CountActiveTenantAdmins(ctx, f.tenantID)
					if err != nil {
						return err
					}
					if domain.CheckTenantAdminChange(admins, m.Role, m.Status, nextRole, m.Status) != nil {
						return nil
					}
					return q.UpdateMembership(ctx, sqlc.UpdateMembershipParams{
						TenantID: f.tenantID, UserID: targetUID, Role: nextRole, Status: m.Status,
					})
				})
				if err != nil {
					recordErr(err)
					return
				}
				adminSuccess.Add(1)
			}
		}(a)
	}

	var loginWG sync.WaitGroup
	for w := range loginWorkers {
		loginWG.Add(1)
		go func(worker int) {
			defer loginWG.Done()
			<-start
			for wave := range loginWaves {
				res, err := f.svc.CompleteLogin(ctx, waveCodes[wave][worker], waveBinds[wave][worker])
				if err != nil {
					recordErr(fmt.Errorf("worker=%d wave=%d: %w", worker, wave, err))
					return
				}
				if res == nil || res.Tokens == nil {
					recordErr(fmt.Errorf("worker=%d wave=%d: nil tokens", worker, wave))
					return
				}
				loginSuccess.Add(1)
			}
		}(w)
	}

	close(start)
	loginWG.Wait()
	close(stopAdmins)
	wg.Wait()

	if deadlocks.Load() != 0 {
		t.Fatalf("detected %d PostgreSQL deadlocks (40P01); firstErr=%v", deadlocks.Load(), firstErr)
	}
	if otherErrors.Load() != 0 {
		t.Fatalf("unexpected %d errors during concurrent SSO stress; firstErr=%v", otherErrors.Load(), firstErr)
	}
	if got, want := loginSuccess.Load(), int64(loginWorkers*loginWaves); got != want {
		t.Fatalf("loginSuccess = %d, want %d", got, want)
	}
	if adminSuccess.Load() == 0 {
		t.Fatal("expected concurrent admin role updates to execute")
	}

	var activeAdmins int64
	if err := f.db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		var err error
		activeAdmins, err = q.CountActiveTenantAdmins(ctx, f.tenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if activeAdmins < 1 {
		t.Fatalf("last-admin invariant broken: activeAdmins = %d", activeAdmins)
	}
}
