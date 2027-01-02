//go:build integration

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type captureMailer struct {
	mu       sync.Mutex
	messages []notify.Message
}

func (m *captureMailer) Send(_ context.Context, msg notify.Message) error {
	m.mu.Lock()
	m.messages = append(m.messages, msg)
	m.mu.Unlock()
	return nil
}

func (m *captureMailer) snapshot() []notify.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.messages)
}

func TestCreateNotificationsBatchTenantRLSAndSetSecurityPolicyPG18(t *testing.T) {
	ctx := context.Background()
	db, _ := openIntegrationDB(t)

	tenantA := ids.New(ids.Tenant)
	tenantB := ids.New(ids.Tenant)
	adminID := ids.New(ids.User)
	suspendedMemberID := ids.New(ids.User)
	disabledUserID := ids.New(ids.User)
	serviceAcctID := ids.New(ids.ServiceAccount)
	otherTenantUserID := ids.New(ids.User)

	const extraActiveMembers = 519
	activeMembers := make([]struct {
		id     string
		email  string
		locale string
	}, 0, extraActiveMembers+1)
	activeMembers = append(activeMembers, struct {
		id     string
		email  string
		locale string
	}{id: adminID, email: "admin-rls@example.test", locale: "en-US"})
	for i := range extraActiveMembers {
		loc := "zh-CN"
		switch i % 3 {
		case 0:
			loc = "en-US"
		case 2:
			loc = ""
		}
		activeMembers = append(activeMembers, struct {
			id     string
			email  string
			locale string
		}{
			id:     ids.New(ids.User),
			email:  fmt.Sprintf("member-%04d@example.test", i),
			locale: loc,
		})
	}

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id) VALUES ($1, 'Alpha RLS Corp', 'alpha-rls', 'active', 'pln_default')`, tenantA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id) VALUES ($1, 'Beta RLS Corp', 'beta-rls', 'active', 'pln_default')`, tenantB); err != nil {
			return err
		}
		for i, m := range activeMembers {
			var loc any
			if m.locale != "" {
				loc = m.locale
			}
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status, locale) VALUES ($1, $2, $3, 'human', 'active', $4)`,
				m.id, m.email, m.id, loc); err != nil {
				return err
			}
			role := authz.Member
			if i == 0 {
				role = authz.TenantAdmin
			}
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, $3, 'active')`,
				tenantA, m.id, role); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status, locale) VALUES ($1, 'suspended@example.test', 'Suspended', 'human', 'active', 'en-US')`, suspendedMemberID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'disabled')`, tenantA, suspendedMemberID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status, locale) VALUES ($1, 'disabled@example.test', 'Disabled', 'human', 'disabled', 'en-US')`, disabledUserID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, tenantA, disabledUserID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status) VALUES ($1, 'sa@service-accounts.opengent.invalid', 'SA', 'service_account', 'active')`, serviceAcctID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, tenantA, serviceAcctID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status, locale) VALUES ($1, 'other-tenant@example.test', 'Other', 'human', 'active', 'en-US')`, otherTenantUserID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, tenantB, otherTenantUserID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed notification RLS fixture: %v", err)
	}

	mailer := &captureMailer{}
	notifier := notify.New(mailer, i18n.MustNew(), "https://console.example.test")
	svc := NewTenantService(db, audit.NewRecorder(clock.Real{}), nil, nil)
	svc.SetNotifier(notifier, slog.New(slog.NewTextHandler(io.Discard, nil)))

	adminCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: adminID}),
		tenant.Scope{TenantID: tenantA, Slug: "alpha-rls", Status: domain.TenantActive, Role: authz.TenantAdmin},
	)

	_, err := svc.SetSecurityPolicy(adminCtx, domain.SecurityPolicy{
		MinSandboxLevel:    "standard",
		BreakGlassApproval: domain.BreakGlassOwnerApproval,
	}, SecurityPolicyOptions{})
	if err != nil {
		t.Fatalf("SetSecurityPolicy under tenant RLS (>500 members): %v", err)
	}
	if err := svc.WaitPolicyNotifications(ctx); err != nil {
		t.Fatalf("WaitPolicyNotifications: %v", err)
	}

	if got := len(mailer.snapshot()); got != len(activeMembers) {
		t.Fatalf("post-commit mails sent = %d, want %d", got, len(activeMembers))
	}

	var rows []sqlc.Notification
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		r, err := tx.Query(ctx, `SELECT id, user_id, tenant_id, type, title, body, data, read_at, created_at, updated_at FROM notifications WHERE tenant_id = $1`, tenantA)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var n sqlc.Notification
			if err := r.Scan(&n.ID, &n.UserID, &n.TenantID, &n.Type, &n.Title, &n.Body, &n.Data, &n.ReadAt, &n.CreatedAt, &n.UpdatedAt); err != nil {
				return err
			}
			rows = append(rows, n)
		}
		return r.Err()
	}); err != nil {
		t.Fatalf("inspect persisted notifications: %v", err)
	}

	if len(rows) != len(activeMembers) {
		t.Fatalf("persisted notifications = %d, want %d", len(rows), len(activeMembers))
	}
	byUser := make(map[string]sqlc.Notification, len(rows))
	seenIDs := make(map[string]struct{}, len(rows))
	var firstCreatedAt time.Time
	for i, n := range rows {
		if !ids.Valid(ids.Notification, n.ID) {
			t.Fatalf("notification[%d].ID = %q, invalid ULID", i, n.ID)
		}
		if _, dup := seenIDs[n.ID]; dup {
			t.Fatalf("duplicate notification id %q", n.ID)
		}
		seenIDs[n.ID] = struct{}{}
		if n.Type != "break_glass.policy_changed" {
			t.Fatalf("notification[%d].Type = %q", i, n.Type)
		}
		if string(n.Data) != "{}" {
			t.Fatalf("notification[%d].Data = %q, want {}", i, string(n.Data))
		}
		if i == 0 {
			firstCreatedAt = n.CreatedAt.Time
		} else if !n.CreatedAt.Time.Equal(firstCreatedAt) {
			t.Fatalf("notification[%d].CreatedAt = %v, want %v", i, n.CreatedAt.Time, firstCreatedAt)
		}
		byUser[n.UserID] = n
	}

	for _, excluded := range []string{suspendedMemberID, disabledUserID, serviceAcctID, otherTenantUserID} {
		if _, found := byUser[excluded]; found {
			t.Fatalf("excluded user %s unexpectedly received notification", excluded)
		}
	}
	tplData := map[string]any{"Tenant": "Alpha RLS Corp", "URL": "https://console.example.test/", "OwnerApproval": true}
	for _, m := range activeMembers {
		got, ok := byUser[m.id]
		if !ok {
			t.Fatalf("missing notification for active member %s", m.id)
		}
		wantTitle, wantBody, err := notifier.Render("break_glass_policy_changed", i18n.Resolve(m.locale), tplData)
		if err != nil {
			t.Fatalf("render reference: %v", err)
		}
		if got.Title != wantTitle || got.Body != wantBody {
			t.Fatalf("member %s locale %q notification mismatch: got (%q, %q), want (%q, %q)", m.id, m.locale, got.Title, got.Body, wantTitle, wantBody)
		}
	}

	recipientID := activeMembers[1].id
	if err := db.WithScope(ctx, store.Scope{UserID: recipientID, ReadOnly: true}, func(q *sqlc.Queries) error {
		page, err := q.ListNotificationsPage(ctx, sqlc.ListNotificationsPageParams{UserID: recipientID, PageLimit: 10})
		if err != nil {
			return err
		}
		if len(page) != 1 || page[0].UserID != recipientID {
			t.Fatalf("recipient %s read %d notifications, want 1", recipientID, len(page))
		}
		return nil
	}); err != nil {
		t.Fatalf("recipient user scope read: %v", err)
	}

	err = db.WithScope(ctx, store.Scope{TenantID: tenantA, UserID: adminID}, func(q *sqlc.Queries) error {
		return q.CreateNotificationsBatch(ctx, sqlc.CreateNotificationsBatchParams{
			Ids:       []string{ids.New(ids.Notification)},
			UserIds:   []string{otherTenantUserID},
			TenantID:  text(tenantB),
			Type:      "break_glass.policy_changed",
			Titles:    []string{"Cross Tenant"},
			Bodies:    []string{"Should be blocked"},
			Data:      [][]byte{[]byte(`{}`)},
			CreatedAt: ts(time.Now().UTC()),
		})
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("cross-tenant CreateNotificationsBatch err = %v, want RLS 42501", err)
	}

	mailsBeforeRollback := len(mailer.snapshot())
	allowMCP := true
	_, err = svc.SetSecurityPolicy(adminCtx, domain.SecurityPolicy{
		MinSandboxLevel:    "kata",
		BreakGlassApproval: domain.BreakGlassOwnerApproval,
	}, SecurityPolicyOptions{AllowMCP: &allowMCP})
	if errs.From(err).Code != errs.CodeInvalidState {
		t.Fatalf("SetSecurityPolicy weaker-class rollback err = %v, want InvalidState", err)
	}
	if err := svc.WaitPolicyNotifications(ctx); err != nil {
		t.Fatalf("WaitPolicyNotifications after rollback: %v", err)
	}
	if got := len(mailer.snapshot()); got != mailsBeforeRollback {
		t.Fatalf("mails sent after rolled-back SetSecurityPolicy = %d, want %d", got, mailsBeforeRollback)
	}
	var rolledBackCount int64
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE tenant_id = $1 AND type = 'mcp_endpoint.policy_changed'`, tenantA).Scan(&rolledBackCount)
	}); err != nil {
		t.Fatalf("count rolled back notifications: %v", err)
	}
	if rolledBackCount != 0 {
		t.Fatalf("rolledBackCount = %d, want 0", rolledBackCount)
	}
}

func TestMarkImageBuildFailuresNotifiedBatchConcurrencyAndRLSPG18(t *testing.T) {
	ctx := context.Background()
	db, _ := openIntegrationDB(t)

	tenantA := ids.New(ids.Tenant)
	tenantB := ids.New(ids.Tenant)
	adminA1 := ids.New(ids.User)
	adminA2 := ids.New(ids.User)
	memberA := ids.New(ids.User)
	adminB1 := ids.New(ids.User)
	rtvID := ids.New(ids.RuntimeVersion)
	imgA := ids.New(ids.CustomImage)
	imgB := ids.New(ids.CustomImage)
	digest := strings.Repeat("a", 64)
	specHash := strings.Repeat("b", 64)
	baseRef := "registry.example.test/opengent/runtime@sha256:" + digest
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	unnotifiedA := make([]string, 12)
	for i := range unnotifiedA {
		unnotifiedA[i] = ids.New(ids.CustomImageBuild)
	}
	alreadyNotifiedA := ids.New(ids.CustomImageBuild)
	manualFailedA := ids.New(ids.CustomImageBuild)
	unnotifiedB := []string{ids.New(ids.CustomImageBuild), ids.New(ids.CustomImageBuild)}

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id) VALUES ($1, 'Build A', 'build-a', 'active', 'pln_default'), ($2, 'Build B', 'build-b', 'active', 'pln_default')`, tenantA, tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status, locale) VALUES
			($1, 'a1@example.test', 'A1', 'human', 'active', 'en-US'),
			($2, 'a2@example.test', 'A2', 'human', 'active', 'zh-CN'),
			($3, 'm1@example.test', 'M1', 'human', 'active', 'en-US'),
			($4, 'b1@example.test', 'B1', 'human', 'active', 'en-US')`, adminA1, adminA2, memberA, adminB1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES
			($1, $2, 'tenant_admin', 'active'),
			($1, $3, 'tenant_admin', 'active'),
			($1, $4, 'member', 'active'),
			($5, $6, 'tenant_admin', 'active')`, tenantA, adminA1, adminA2, memberA, tenantB, adminB1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, '9.9.0', $2, '1.0.0', 'published')`, rtvID, baseRef); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_images (id, tenant_id, key, name) VALUES ($1, $2, 'dev-a', 'Dev Image A'), ($3, $4, 'dev-b', 'Dev Image B')`, imgA, tenantA, imgB, tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_image_revisions (tenant_id, custom_image_id, revision, spec, spec_hash, dockerfile, approval_status) VALUES
			($1, $2, 1, '{}'::jsonb, $3, 'FROM scratch', 'not_required'),
			($4, $5, 1, '{}'::jsonb, $3, 'FROM scratch', 'not_required')`, tenantA, imgA, specHash, tenantB, imgB); err != nil {
			return err
		}
		for i, bid := range unnotifiedA {
			trigger := "runtime_published"
			status := "failed"
			if i%2 == 1 {
				trigger = "runtime_blocked"
				status = "rejected"
			}
			if _, err := tx.Exec(ctx, `INSERT INTO custom_image_builds
				(id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, trigger, status, error_code, finished_at)
				VALUES ($1, $2, $3, 1, $4, $5, $6, $7, $8, $9)`,
				bid, tenantA, imgA, rtvID, baseRef, trigger, status, fmt.Sprintf("ERR_%02d", i), now.Add(time.Duration(i)*time.Second)); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_image_builds
			(id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, trigger, status, error_code, finished_at, failure_notified_at)
			VALUES ($1, $2, $3, 1, $4, $5, 'runtime_published', 'failed', 'OLD_ERR', $6, $6)`,
			alreadyNotifiedA, tenantA, imgA, rtvID, baseRef, now.Add(-time.Hour)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_image_builds
			(id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, trigger, status, error_code, finished_at)
			VALUES ($1, $2, $3, 1, $4, $5, 'manual', 'failed', 'MANUAL_ERR', $6)`,
			manualFailedA, tenantA, imgA, rtvID, baseRef, now); err != nil {
			return err
		}
		for i, bid := range unnotifiedB {
			if _, err := tx.Exec(ctx, `INSERT INTO custom_image_builds
				(id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, trigger, status, error_code, finished_at)
				VALUES ($1, $2, $3, 1, $4, $5, 'runtime_published', 'failed', $6, $7)`,
				bid, tenantB, imgB, rtvID, baseRef, fmt.Sprintf("ERR_B_%d", i), now.Add(time.Duration(i)*time.Second)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed failed auto-build fixture: %v", err)
	}

	if err := db.WithScope(ctx, store.Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		claimed, err := q.MarkImageBuildFailuresNotifiedBatch(ctx, sqlc.MarkImageBuildFailuresNotifiedBatchParams{
			NotifiedAt: ts(now),
			TenantID:   tenantA,
			Ids:        unnotifiedB,
		})
		if err != nil {
			return err
		}
		if len(claimed) != 0 {
			t.Fatalf("cross-tenant claim returned %v, want empty", claimed)
		}
		return nil
	}); err != nil {
		t.Fatalf("cross-tenant claim check: %v", err)
	}

	notifier := notify.New(nil, i18n.MustNew(), "https://console.example.test")
	svc := &RuntimeRolloutService{
		store:    db,
		notifier: notifier,
		logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errsCh := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errsCh <- svc.notifyFailedAutoBuilds(ctx, now)
		}()
	}
	close(start)
	wg.Wait()
	close(errsCh)
	for err := range errsCh {
		if err != nil {
			t.Fatalf("concurrent notifyFailedAutoBuilds: %v", err)
		}
	}

	var notifs []sqlc.Notification
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		r, err := tx.Query(ctx, `SELECT id, user_id, tenant_id, type, title, body, data, read_at, created_at, updated_at FROM notifications WHERE type = 'custom_image.build_failed'`)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var n sqlc.Notification
			if err := r.Scan(&n.ID, &n.UserID, &n.TenantID, &n.Type, &n.Title, &n.Body, &n.Data, &n.ReadAt, &n.CreatedAt, &n.UpdatedAt); err != nil {
				return err
			}
			notifs = append(notifs, n)
		}
		return r.Err()
	}); err != nil {
		t.Fatalf("query persisted build failure notifications: %v", err)
	}

	wantTotal := len(unnotifiedA)*2 + len(unnotifiedB)*1
	if len(notifs) != wantTotal {
		t.Fatalf("persisted build notifications = %d, want %d (concurrent sweeps must not duplicate)", len(notifs), wantTotal)
	}

	seenPair := make(map[string]struct{}, len(notifs))
	for _, n := range notifs {
		if n.UserID == memberA {
			t.Fatal("non-admin member received custom image build failure notification")
		}
		var payload map[string]any
		if err := json.Unmarshal(n.Data, &payload); err != nil {
			t.Fatalf("invalid notification JSON %q: %v", string(n.Data), err)
		}
		buildID, _ := payload["build_id"].(string)
		pair := n.UserID + ":" + buildID
		if _, dup := seenPair[pair]; dup {
			t.Fatalf("duplicate notification for %s", pair)
		}
		seenPair[pair] = struct{}{}
		if !n.CreatedAt.Time.Equal(now) {
			t.Fatalf("CreatedAt = %v, want %v", n.CreatedAt.Time, now)
		}
	}

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var notifiedCount int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM custom_image_builds WHERE id = ANY($1::text[]) AND failure_notified_at = $2`,
			append(slices.Clone(unnotifiedA), unnotifiedB...), now).Scan(&notifiedCount); err != nil {
			return err
		}
		if notifiedCount != len(unnotifiedA)+len(unnotifiedB) {
			t.Fatalf("notifiedCount = %d, want %d", notifiedCount, len(unnotifiedA)+len(unnotifiedB))
		}
		var manualNull bool
		if err := tx.QueryRow(ctx, `SELECT failure_notified_at IS NULL FROM custom_image_builds WHERE id = $1`, manualFailedA).Scan(&manualNull); err != nil {
			return err
		}
		if !manualNull {
			t.Fatal("manual failed build unexpectedly marked notified")
		}
		return nil
	}); err != nil {
		t.Fatalf("verify failure_notified_at state: %v", err)
	}

	rollbackBuildID := ids.New(ids.CustomImageBuild)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO custom_image_builds
			(id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, trigger, status, error_code, finished_at)
			VALUES ($1, $2, $3, 1, $4, $5, 'runtime_published', 'failed', 'RB_ERR', $6)`,
			rollbackBuildID, tenantA, imgA, rtvID, baseRef, now)
		return err
	}); err != nil {
		t.Fatalf("seed rollback build: %v", err)
	}
	err := db.WithScope(ctx, store.Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		claimed, err := q.MarkImageBuildFailuresNotifiedBatch(ctx, sqlc.MarkImageBuildFailuresNotifiedBatchParams{
			NotifiedAt: ts(now),
			TenantID:   tenantA,
			Ids:        []string{rollbackBuildID},
		})
		if err != nil {
			return err
		}
		if !slices.Equal(claimed, []string{rollbackBuildID}) {
			t.Fatalf("claimed = %v, want [%s]", claimed, rollbackBuildID)
		}
		return errors.New("simulated notification failure")
	})
	if err == nil {
		t.Fatal("expected rollback error")
	}
	var stillNull bool
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT failure_notified_at IS NULL FROM custom_image_builds WHERE id = $1`, rollbackBuildID).Scan(&stillNull)
	}); err != nil {
		t.Fatalf("check rollback build state: %v", err)
	}
	if !stillNull {
		t.Fatal("claim was not rolled back when transaction failed")
	}
}

func TestAddTargetAssignmentsBatchTenantRLSPG18(t *testing.T) {
	ctx := context.Background()
	db, _ := openIntegrationDB(t)

	tenantA := ids.New(ids.Tenant)
	tenantB := ids.New(ids.Tenant)
	adminA := ids.New(ids.User)

	projectsA := make([]string, 200)
	for i := range projectsA {
		projectsA[i] = ids.New(ids.Project)
	}
	projectB := ids.New(ids.Project)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id) VALUES ($1, 'Target A', 'target-a', 'active', 'pln_default'), ($2, 'Target B', 'target-b', 'active', 'pln_default')`, tenantA, tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status) VALUES ($1, 'target-admin@example.test', 'Admin', 'human', 'active')`, adminA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'tenant_admin', 'active')`, tenantA, adminA); err != nil {
			return err
		}
		for i, pid := range projectsA {
			if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, $3, $4)`,
				pid, tenantA, fmt.Sprintf("Project %03d", i), fmt.Sprintf("proj-%03d", i)); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'Other Proj', 'other-proj')`, projectB, tenantB); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed target assignments fixture: %v", err)
	}

	svc := NewTargetService(db, audit.NewRecorder(clock.Real{}), clock.Real{}, InstallInfo{}, nil)
	adminCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: adminA}),
		tenant.Scope{TenantID: tenantA, Slug: "target-a", Status: domain.TenantActive, Role: authz.TenantAdmin},
	)

	createProjects := append(slices.Clone(projectsA[:15]), projectsA[0], " "+projectsA[1]+" ")
	created, err := svc.Create(adminCtx, CreateTargetInput{
		Name: "batch-target",
		Type: "docker",
		Visibility: &TargetVisibilityInput{
			Mode:       "projects",
			ProjectIDs: createProjects,
		},
	})
	if err != nil {
		t.Fatalf("TargetService.Create with projects visibility: %v", err)
	}
	wantInitial := slices.Clone(projectsA[:15])
	slices.Sort(wantInitial)
	if created.Visibility != "projects" || !slices.Equal(created.ProjectIDs, wantInitial) {
		t.Fatalf("created target view mismatch: vis=%q len=%d", created.Visibility, len(created.ProjectIDs))
	}

	updated, err := svc.SetVisibility(adminCtx, created.ID, "projects", projectsA)
	if err != nil {
		t.Fatalf("TargetService.SetVisibility(200 projects): %v", err)
	}
	wantAll := slices.Clone(projectsA)
	slices.Sort(wantAll)
	if updated.Visibility != "projects" || !slices.Equal(updated.ProjectIDs, wantAll) {
		t.Fatalf("SetVisibility(200) mismatch: vis=%q len=%d", updated.Visibility, len(updated.ProjectIDs))
	}

	_, err = svc.SetVisibility(adminCtx, created.ID, "projects", []string{projectsA[0], projectB})
	if errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("cross-tenant project err = %v, want NotFound", err)
	}

	err = db.WithScope(ctx, store.Scope{TenantID: tenantA, UserID: adminA}, func(q *sqlc.Queries) error {
		return q.AddTargetAssignmentsBatch(ctx, sqlc.AddTargetAssignmentsBatchParams{
			TargetID:   created.ID,
			ProjectIds: []string{projectsA[0]},
			TenantID:   tenantA,
		})
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("duplicate AddTargetAssignmentsBatch err = %v, want PK violation 23505", err)
	}

	err = db.WithScope(ctx, store.Scope{TenantID: tenantA, UserID: adminA}, func(q *sqlc.Queries) error {
		return q.AddTargetAssignmentsBatch(ctx, sqlc.AddTargetAssignmentsBatchParams{
			TargetID:   created.ID,
			ProjectIds: []string{projectB},
			TenantID:   tenantB,
		})
	})
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("cross-tenant AddTargetAssignmentsBatch err = %v, want RLS 42501", err)
	}

	tenantWide, err := svc.SetVisibility(adminCtx, created.ID, "tenant", nil)
	if err != nil {
		t.Fatalf("TargetService.SetVisibility(tenant): %v", err)
	}
	if tenantWide.Visibility != "tenant" || len(tenantWide.ProjectIDs) != 0 {
		t.Fatalf("tenant-wide view mismatch: vis=%q projectIDs=%v", tenantWide.Visibility, tenantWide.ProjectIDs)
	}

	var remaining int
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM target_project_assignments WHERE target_id = $1`, created.ID).Scan(&remaining)
	}); err != nil {
		t.Fatalf("count remaining target assignments: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("remaining assignments after tenant mode = %d, want 0", remaining)
	}
}
