package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type fullMockStore struct {
	Store
	q *sqlc.Queries
}

func (m fullMockStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(m.q)
}

func (m fullMockStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(m.q, nil)
}

// 回归验证 AUTHZ-02：个人 API Token 在 personal_tokens_manage_model_keys=false 时不得通过租户管理端 UpdateTenant/RevokeTenant 绕过限制。
func TestModelVirtualKeyTenantAdminRejectsPersonalAPIToken(t *testing.T) {
	now := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	settingsJSON := func(allow bool) []byte {
		b, _ := json.Marshal(map[string]any{"personal_tokens_manage_model_keys": allow})
		return b
	}

	makeSvc := func(allow bool) *ModelVirtualKeyService {
		q := sqlc.New(mockExecQueryDB{
			exec: func(string, ...any) (pgconn.CommandTag, error) { return pgconn.CommandTag{}, nil },
			queryRow: func(query string, _ ...any) pgx.Row {
				if strings.Contains(query, "-- name: GetModelGatewaySettings ") {
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*[]byte) = settingsJSON(allow)
						return nil
					}}
				}
				return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
			},
		})
		return NewModelVirtualKeyService(fullMockStore{q: q}, audit.NewRecorder(fixedClock(now)), fixedClock(now), true, "https://models.example.test")
	}

	personalTokenCtx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:  "usr_admin",
		TokenID: "apt_01j9z3k6x8q2w5e7r9t1y3u5i7",
		Scopes:  []string{"read", "write"},
	})
	personalTokenCtx = tenant.With(personalTokenCtx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

	svc := makeSvc(false)
	name := "taken-over-by-token"
	if _, err := svc.UpdateTenant(personalTokenCtx, "mvk_01j9z3k6x8q2w5e7r9t1y3u5i7", UpdateModelVirtualKeyInput{Name: &name}); err == nil {
		t.Fatal("UpdateTenant with personal API token must be rejected when personal_tokens_manage_model_keys=false")
	} else if e := errs.From(err); e.Code != errs.CodePermissionDenied || e.Details["reason"] != "personal_token" {
		t.Fatalf("UpdateTenant err = %v (code=%q details=%v), want PERMISSION_DENIED reason=personal_token", err, e.Code, e.Details)
	}

	if _, err := svc.RevokeTenant(personalTokenCtx, "mvk_01j9z3k6x8q2w5e7r9t1y3u5i7"); err == nil {
		t.Fatal("RevokeTenant with personal API token must be rejected when personal_tokens_manage_model_keys=false")
	} else if e := errs.From(err); e.Code != errs.CodePermissionDenied || e.Details["reason"] != "personal_token" {
		t.Fatalf("RevokeTenant err = %v (code=%q details=%v), want PERMISSION_DENIED reason=personal_token", err, e.Code, e.Details)
	}

	// 开启开关后个人 API Token 应通过前置策略校验（落入查库 NOT_FOUND 而非 PERMISSION_DENIED）。
	svcAllowed := makeSvc(true)
	if _, err := svcAllowed.RevokeTenant(personalTokenCtx, "mvk_01j9z3k6x8q2w5e7r9t1y3u5i7"); errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("RevokeTenant when personal_tokens_manage_model_keys=true got err=%v, want NOT_FOUND past policy guard", err)
	}

	// 服务账号 Key（sa_）不受 personal_tokens_manage_model_keys 限制。
	saCtx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:  "sa_01j9z3k6x8q2w5e7r9t1y3u5i7",
		TokenID: "sak_01j9z3k6x8q2w5e7r9t1y3u5i7",
		Scopes:  []string{"read", "write"},
	})
	saCtx = tenant.With(saCtx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})
	if _, err := svc.RevokeTenant(saCtx, "mvk_01j9z3k6x8q2w5e7r9t1y3u5i7"); errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("RevokeTenant with service account key got err=%v, want NOT_FOUND past personal-token guard", err)
	}
}
