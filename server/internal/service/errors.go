package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func notFoundOr(err error, resource string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound(resource)
	}
	return err
}

func notFoundOrCode(err error, code errs.Code, msg string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.New(code, msg)
	}
	return err
}

func notFoundOrWrap(err error, resource, op string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound(resource)
	}
	return fmt.Errorf("%s: %w", op, err)
}

func conflictOr(err error, msg string, field ...string) error {
	if !isUniqueViolation(err) {
		return err
	}
	e := errs.New(errs.CodeConflict, msg)
	if len(field) > 0 && field[0] != "" {
		e = e.WithDetails(map[string]any{"field": field[0]})
	}
	return e
}

// requireHumanSession 在服务层独立拒绝个人 API Token 与 Service Account 令牌（纵深防御，不依赖 HTTP 层的 sessionOnlyOperations 清单）。
func requireHumanSession(ctx context.Context) error {
	if id, ok := auth.FromContext(ctx); ok {
		return requireHumanIdentity(id)
	}
	return nil
}

func requireHumanIdentity(id auth.Identity) error {
	if id.TokenID != "" {
		return errs.New(errs.CodePermissionDenied, "this action requires a signed-in session").
			WithDetails(map[string]any{"reason": "session_required"})
	}
	return nil
}

func tenantAuth(ctx context.Context, action authz.TenantAction) (store.Scope, authz.Principal, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return store.Scope{}, authz.Principal{}, err
	}
	if err := authz.CanTenant(p, action); err != nil {
		return store.Scope{}, authz.Principal{}, err
	}
	return store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, p, nil
}

func withTenantAction(ctx context.Context, st Store, action authz.TenantAction, fn func(q *sqlc.Queries, sc store.Scope, p authz.Principal) error) error {
	sc, p, err := tenantAuth(ctx, action)
	if err != nil {
		return err
	}
	return st.WithScope(ctx, sc, func(q *sqlc.Queries) error { return fn(q, sc, p) })
}

func withTenantTx(ctx context.Context, st Store, action authz.TenantAction, fn func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, p authz.Principal) error) error {
	sc, p, err := tenantAuth(ctx, action)
	if err != nil {
		return err
	}
	return st.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error { return fn(q, tx, sc, p) })
}
