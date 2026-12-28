//go:build integration

package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestRLSProjectMembersSelfSelectOnlyAndIsolation(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()

	tenantA := ids.New(ids.Tenant)
	tenantB := ids.New(ids.Tenant)
	tenantC := ids.New(ids.Tenant)
	userA := ids.New(ids.User)
	userB := ids.New(ids.User)
	projA1 := ids.New(ids.Project)
	projA2 := ids.New(ids.Project)
	projB1 := ids.New(ids.Project)
	projC1 := ids.New(ids.Project)

	err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, u := range []struct{ id, email, name string }{
			{userA, "alice@example.com", "Alice"},
			{userB, "bob@example.com", "Bob"},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, $3)`, u.id, u.email, u.name); err != nil {
				return err
			}
		}
		for _, tn := range []struct{ id, name, slug string }{
			{tenantA, "Tenant A", "tenant-a"},
			{tenantB, "Tenant B", "tenant-b"},
			{tenantC, "Tenant C", "tenant-c"},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id) VALUES ($1, $2, $3, 'pln_default')`, tn.id, tn.name, tn.slug); err != nil {
				return err
			}
		}
		for _, m := range []struct{ tid, uid string }{
			{tenantA, userA},
			{tenantA, userB},
			{tenantB, userA},
			{tenantB, userB},
			{tenantC, userA},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, 'member')`, m.tid, m.uid); err != nil {
				return err
			}
		}
		for _, p := range []struct{ id, tid, slug string }{
			{projA1, tenantA, "p-a1"},
			{projA2, tenantA, "p-a2"},
			{projB1, tenantB, "p-b1"},
			{projC1, tenantC, "p-c1"},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, $3, $3)`, p.id, p.tid, p.slug); err != nil {
				return err
			}
		}
		for _, pm := range []struct{ pid, tid, uid, role string }{
			{projA1, tenantA, userA, "project_admin"},
			{projA2, tenantA, userB, "project_admin"},
			{projB1, tenantB, userA, "project_member"},
			{projB1, tenantB, userB, "project_admin"},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES ($1, $2, $3, $4)`,
				pm.pid, pm.tid, pm.uid, pm.role); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := s.WithScopeTx(ctx, Scope{UserID: userA, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		ms, err := q.ListMembershipsForUser(ctx, userA)
		if err != nil {
			return err
		}
		if len(ms) != 3 {
			t.Fatalf("ListMembershipsForUser returned %d rows, want 3", len(ms))
		}
		got := make(map[string]bool, len(ms))
		for _, m := range ms {
			got[m.TenantID] = m.ManagesProjects
		}
		if !got[tenantA] || got[tenantB] || got[tenantC] {
			t.Fatalf("unexpected ManagesProjects map: got=%v, want tenantA=true tenantB=false tenantC=false", got)
		}

		var otherCount int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM project_members WHERE user_id = $1`, userB).Scan(&otherCount); err != nil {
			return err
		}
		if otherCount != 0 {
			t.Fatalf("user-only scope leaked %d project_members rows belonging to user B", otherCount)
		}

		var ownCount int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM project_members`).Scan(&ownCount); err != nil {
			return err
		}
		if ownCount != 2 {
			t.Fatalf("user-only scope saw %d project_members rows, want 2 own rows", ownCount)
		}
		return nil
	}); err != nil {
		t.Fatalf("user-only select check: %v", err)
	}

	if err := s.WithScopeTx(ctx, Scope{}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM project_members`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("empty scope saw %d project_members rows, want 0", n)
		}
		return nil
	}); err != nil {
		t.Fatalf("empty scope check: %v", err)
	}

	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, UserID: userA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM project_members WHERE tenant_id = $1 AND user_id = $2`, tenantB, userB).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("tenant A + user A scope leaked %d rows of user B in tenant B", n)
		}
		return nil
	}); err != nil {
		t.Fatalf("cross-tenant user B select check: %v", err)
	}

	err = s.WithScopeTx(ctx, Scope{UserID: userA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES ($1, $2, $3, 'project_admin')`,
			projC1, tenantC, userA)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("user-only scope INSERT into project_members must be rejected by RLS, got %v", err)
	}

	if err := s.WithScopeTx(ctx, Scope{UserID: userA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE project_members SET role = 'project_admin' WHERE project_id = $1 AND user_id = $2`, projB1, userA)
		if err != nil && !strings.Contains(err.Error(), "row-level security") {
			return err
		}
		if tag.RowsAffected() != 0 {
			t.Fatalf("user-only scope UPDATE affected %d rows, want 0", tag.RowsAffected())
		}
		tag, err = tx.Exec(ctx, `DELETE FROM project_members WHERE project_id = $1 AND user_id = $2`, projA1, userA)
		if err != nil && !strings.Contains(err.Error(), "row-level security") {
			return err
		}
		if tag.RowsAffected() != 0 {
			t.Fatalf("user-only scope DELETE affected %d rows, want 0", tag.RowsAffected())
		}
		var role string
		err = tx.QueryRow(ctx, `SELECT role FROM project_members WHERE project_id = $1 AND user_id = $2 FOR SHARE`, projA1, userA).Scan(&role)
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("user-only scope SELECT FOR SHARE must not match without tenant scope, got role=%q err=%v", role, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("user-only write checks: %v", err)
	}

	err = s.WithScopeTx(ctx, Scope{TenantID: tenantA, UserID: userA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES ($1, $2, $3, 'project_admin')`,
			projC1, tenantC, userA)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant INSERT into project_members must be rejected by RLS, got %v", err)
	}

	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, UserID: userA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE project_members SET role = 'project_admin' WHERE tenant_id = $1 AND project_id = $2 AND user_id = $3`,
			tenantB, projB1, userA)
		if err != nil && !strings.Contains(err.Error(), "row-level security") {
			return err
		}
		if tag.RowsAffected() != 0 {
			t.Fatalf("cross-tenant UPDATE on own row affected %d rows, want 0", tag.RowsAffected())
		}
		tag, err = tx.Exec(ctx, `DELETE FROM project_members WHERE tenant_id = $1 AND project_id = $2 AND user_id = $3`,
			tenantB, projB1, userA)
		if err != nil && !strings.Contains(err.Error(), "row-level security") {
			return err
		}
		if tag.RowsAffected() != 0 {
			t.Fatalf("cross-tenant DELETE on own row affected %d rows, want 0", tag.RowsAffected())
		}
		return nil
	}); err != nil {
		t.Fatalf("cross-tenant write checks: %v", err)
	}

	if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var roleB string
		if err := tx.QueryRow(ctx, `SELECT role FROM project_members WHERE project_id = $1 AND user_id = $2`, projB1, userA).Scan(&roleB); err != nil {
			return err
		}
		if roleB != "project_member" {
			t.Fatalf("user A role in tenant B mutated to %q, want project_member", roleB)
		}
		var total int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM project_members`).Scan(&total); err != nil {
			return err
		}
		if total != 4 {
			t.Fatalf("project_members row count mutated to %d, want 4", total)
		}
		return nil
	}); err != nil {
		t.Fatalf("platform verification: %v", err)
	}

	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, UserID: userA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		role, err := q.GetProjectMemberRoleForShare(ctx, sqlc.GetProjectMemberRoleForShareParams{
			TenantID: tenantA, ProjectID: projA1, UserID: userA,
		})
		if err != nil || role != "project_admin" {
			t.Fatalf("same-tenant FOR SHARE failed: role=%q err=%v", role, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES ($1, $2, $3, 'project_member')`,
			projA2, tenantA, userA); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE project_members SET role = 'project_admin' WHERE tenant_id = $1 AND project_id = $2 AND user_id = $3`,
			tenantA, projA2, userA)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("same-tenant UPDATE failed: affected=%d err=%v", tag.RowsAffected(), err)
		}
		tag, err = tx.Exec(ctx, `DELETE FROM project_members WHERE tenant_id = $1 AND project_id = $2 AND user_id = $3`,
			tenantA, projA2, userA)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("same-tenant DELETE failed: affected=%d err=%v", tag.RowsAffected(), err)
		}
		return nil
	}); err != nil {
		t.Fatalf("same-tenant positive path: %v", err)
	}
}
