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
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// AuditLogFilter 是审计查询的筛选条件；零值字段表示不过滤。
type AuditLogFilter struct {
	TenantID     string // 只用于跨租户查询
	Since, Until time.Time
	ActorID      string
	Action       string
	ResourceType string
	ResourceID   string
	Result       string
}

// params 返回写入审计的筛选摘要（只含非空项）。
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

// AuditLogPage 是一页审计日志（按时间倒序）。
type AuditLogPage struct {
	Items         []AuditLogView
	NextPageToken string
}

// AuditLogService 查询审计日志（需求文档 §6.7、§10.2.11）。
type AuditLogService struct {
	store *store.Store
	audit *audit.Recorder
}

// NewAuditLogService 创建 AuditLogService。
func NewAuditLogService(s *store.Store, rec *audit.Recorder) *AuditLogService {
	return &AuditLogService{store: s, audit: rec}
}

// List 返回当前租户的审计日志（租户管理员、审计员）。超级管理员的查询始终写入审计。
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
	before, size, err := auditCursor(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var rows []sqlc.AuditLog
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		rows, err = q.ListAuditLogsPage(ctx, sqlc.ListAuditLogsPageParams{
			TenantID: text(sc.TenantID), Since: optTime(f.Since), Until: optTime(f.Until),
			ActorID: optText(f.ActorID), Action: optText(f.Action), ResourceType: optText(f.ResourceType),
			ResourceID: optText(f.ResourceID), Result: optText(f.Result),
			BeforeCreatedAt: before.at, BeforeID: before.id,
			PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		if sc.ActorRole() != "super_admin" {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "listAuditLogs", ResourceType: "tenant", ResourceID: sc.TenantID, Params: f.params(),
		})
	})
	if err != nil {
		return nil, fmt.Errorf("list audit logs in %s: %w", sc.TenantID, err)
	}
	return auditPage(rows, size), nil
}

// ListPlatform 跨租户查询审计日志（超级管理员）。每次查询都写入审计；指定租户时记在该租户下，
// 使该租户的管理员也能看到。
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
	before, size, err := auditCursor(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var rows []sqlc.AuditLog
	err = s.store.WithScope(ctx, store.Scope{Platform: true, UserID: id.UserID}, func(q *sqlc.Queries) error {
		rows, err = q.ListPlatformAuditLogsPage(ctx, sqlc.ListPlatformAuditLogsPageParams{
			TenantID: optText(f.TenantID), Since: optTime(f.Since), Until: optTime(f.Until),
			ActorID: optText(f.ActorID), Action: optText(f.Action), ResourceType: optText(f.ResourceType),
			ResourceID: optText(f.ResourceID), Result: optText(f.Result),
			BeforeCreatedAt: before.at, BeforeID: before.id,
			PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		if f.TenantID != "" {
			// 不存在的租户 ID 不能写入审计（外键）；查询结果本身为空，因此只在租户存在时记在该租户下。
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
	return auditPage(rows, size), nil
}

type auditBefore struct {
	at pgtype.Timestamptz
	id pgtype.Text
}

// validate 校验筛选条件中的枚举值（生成的服务端不校验查询参数的枚举）。
func (f AuditLogFilter) validate() error {
	switch f.Result {
	case "", audit.ResultSuccess, audit.ResultFailure:
		return nil
	}
	return invalidArgument("result", errors.New("result must be success or failure"))
}

func auditCursor(pageToken string, pageSize int) (auditBefore, int, error) {
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return auditBefore{}, 0, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	at, id, err := cursorArgs(cur)
	if err != nil {
		return auditBefore{}, 0, err
	}
	return auditBefore{at: at, id: id}, pagination.PageSize(pageSize), nil
}

func auditPage(rows []sqlc.AuditLog, size int) *AuditLogPage {
	page := &AuditLogPage{}
	if len(rows) > size {
		rows = rows[:size]
		last := rows[size-1]
		page.NextPageToken = pagination.Encode(pagination.Cursor{
			CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.ID,
		})
	}
	page.Items = make([]AuditLogView, 0, len(rows))
	for _, r := range rows {
		page.Items = append(page.Items, newAuditLogView(r))
	}
	return page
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
