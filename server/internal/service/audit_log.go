package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type AuditLogFilter struct {
	TenantID     string
	Since, Until time.Time
	ActorID      string
	Action       string
	ResourceType string
	ResourceID   string
	Result       string
}

func (f AuditLogFilter) params() map[string]any {
	m := map[string]any{}
	for k, v := range map[string]string{
		"tenant_id": f.TenantID, "actor_id": f.ActorID, "action": f.Action,
		"resource_type": f.ResourceType, "resource_id": f.ResourceID, "result": f.Result,
	} {
		if v != "" {
			m[k] = v
		}
	}
	if !f.Since.IsZero() {
		m["since"] = f.Since.UTC().Format(time.RFC3339)
	}
	if !f.Until.IsZero() {
		m["until"] = f.Until.UTC().Format(time.RFC3339)
	}
	return m
}

type AuditLogPage = Page[AuditLogView]

type AuditLogService struct {
	store Store
	audit *audit.Recorder
}

func NewAuditLogService(s Store, rec *audit.Recorder) *AuditLogService {
	return &AuditLogService{store: s, audit: rec}
}

func (s *AuditLogService) List(ctx context.Context, f AuditLogFilter, pageSize int, pageToken string) (*AuditLogPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.AuditRead); err != nil {
		return nil, err
	}
	if err := f.validate(); err != nil {
		return nil, err
	}
	beforeAt, beforeID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	params := sqlc.ListAuditLogsPageParams{
		TenantID: text(sc.TenantID), Since: optTime(f.Since), Until: optTime(f.Until),
		ActorID: optText(f.ActorID), Action: optText(f.Action), ResourceType: optText(f.ResourceType),
		ResourceID: optText(f.ResourceID), Result: optText(f.Result),
		BeforeCreatedAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
	}
	var rows []sqlc.AuditLog
	if sc.ActorRole() == "super_admin" {
		err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
			var qerr error
			rows, qerr = q.ListAuditLogsPage(ctx, params)
			if qerr != nil {
				return qerr
			}
			return s.audit.Record(ctx, q, audit.Entry{
				Action: "listAuditLogs", ResourceType: "tenant", ResourceID: sc.TenantID, Params: f.params(),
			})
		})
	} else {
		err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
			got, qerr := q.ListAuditLogsPage(ctx, params)
			if qerr == nil {
				rows = got
			}
			return qerr
		})
	}
	if err != nil {
		return nil, fmt.Errorf("list audit logs in %s: %w", sc.TenantID, err)
	}
	page := buildPage(rows, size, func(r sqlc.AuditLog) (time.Time, string) { return r.CreatedAt.Time, r.ID }, newAuditLogView)
	return &page, nil
}

func (s *AuditLogService) ListPlatform(ctx context.Context, f AuditLogFilter, pageSize int, pageToken string) (*AuditLogPage, error) {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return nil, errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, authz.PlatformReadAudit); err != nil {
		return nil, err
	}
	if err := f.validate(); err != nil {
		return nil, err
	}
	beforeAt, beforeID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var rows []sqlc.AuditLog
	err = s.store.WithScope(ctx, store.Scope{Platform: true, UserID: id.UserID}, func(q *sqlc.Queries) error {
		rows, err = q.ListPlatformAuditLogsPage(ctx, sqlc.ListPlatformAuditLogsPageParams{
			TenantID: optText(f.TenantID), Since: optTime(f.Since), Until: optTime(f.Until),
			ActorID: optText(f.ActorID), Action: optText(f.Action), ResourceType: optText(f.ResourceType),
			ResourceID: optText(f.ResourceID), Result: optText(f.Result),
			BeforeCreatedAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		if f.TenantID != "" {
			switch _, err := q.GetTenant(ctx, f.TenantID); {
			case errors.Is(err, pgx.ErrNoRows):
				f.TenantID = ""
			case err != nil:
				return err
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: f.TenantID, ActorRole: "super_admin",
			Action: "listPlatformAuditLogs", ResourceType: "audit_log", Params: f.params(),
		})
	})
	if err != nil {
		return nil, fmt.Errorf("list platform audit logs: %w", err)
	}
	page := buildPage(rows, size, func(r sqlc.AuditLog) (time.Time, string) { return r.CreatedAt.Time, r.ID }, newAuditLogView)
	return &page, nil
}

func (f AuditLogFilter) validate() error {
	switch f.Result {
	case "", audit.ResultSuccess, audit.ResultFailure:
		return nil
	}
	return invalidArgument("result", errors.New("result must be success or failure"))
}

func optText(s string) pgtype.Text {
	if s == "" {
		return pgtype.Text{}
	}
	return text(s)
}

func optTime(t time.Time) pgtype.Timestamptz {
	if t.IsZero() {
		return pgtype.Timestamptz{}
	}
	return ts(t)
}
