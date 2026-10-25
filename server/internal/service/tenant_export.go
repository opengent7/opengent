package service

import (
	"archive/zip"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 租户数据导出（需求文档 §6.8.2，P1；M5 T2）。
const (
	defaultExportAuditDays = 90
	maxExportAuditDays     = 366
	// maxExportAuditRows 限制一次导出的审计条数，超出时在清单中标记 truncated。
	maxExportAuditRows = 500_000
	exportPage         = 1000
)

// TenantExportService 导出租户的成员列表、项目、实例元数据与审计日志（ZIP，内含 CSV 与清单）。不包含密钥、会话内容与
// Workspace 文件（Workspace 由成员自行下载）。
type TenantExportService struct {
	store Store
	audit *audit.Recorder
	clock clock.Clock
}

// NewTenantExportService 创建 TenantExportService。
func NewTenantExportService(s Store, rec *audit.Recorder, c clock.Clock) *TenantExportService {
	return &TenantExportService{store: s, audit: rec, clock: c}
}

// TenantExportInput 是导出的参数：审计日志的时间范围 [From, To)，为零时取最近 90 天，最长 366 天。
type TenantExportInput struct {
	From, To time.Time
}

// ExportManifest 是导出包中的 manifest.json。
type ExportManifest struct {
	TenantID   string    `json:"tenant_id"`
	Slug       string    `json:"slug"`
	Name       string    `json:"name"`
	ExportedAt time.Time `json:"exported_at"`
	AuditFrom  time.Time `json:"audit_from"`
	AuditTo    time.Time `json:"audit_to"`
	Counts     struct {
		Members   int `json:"members"`
		Projects  int `json:"projects"`
		Instances int `json:"instances"`
		AuditLogs int `json:"audit_logs"`
	} `json:"counts"`
	AuditTruncated bool `json:"audit_truncated"`
}

// Export 把当前租户的数据写成 ZIP（租户管理员或超级管理员），写审计 exportTenantData。返回清单与文件名用的 slug。
func (s *TenantExportService) Export(ctx context.Context, in TenantExportInput, w io.Writer) (*ExportManifest, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantUpdate); err != nil {
		return nil, err
	}
	now := s.clock.Now().UTC()
	to, from := in.To, in.From
	if to.IsZero() {
		to = now
	}
	if from.IsZero() {
		from = to.Add(-defaultExportAuditDays * 24 * time.Hour)
	}
	if !from.Before(to) {
		return nil, invalidArgument("from", errors.New("from must be before to"))
	}
	if to.Sub(from) > maxExportAuditDays*24*time.Hour {
		return nil, invalidArgument("from", fmt.Errorf("the audit range must not exceed %d days", maxExportAuditDays))
	}
	m := &ExportManifest{ExportedAt: now, AuditFrom: from, AuditTo: to}
	zw := zip.NewWriter(w)
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		t, err := q.GetTenant(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		m.TenantID, m.Slug, m.Name = t.ID, t.Slug, t.Name
		if m.Counts.Members, err = s.members(ctx, q, zw, t.ID); err != nil {
			return err
		}
		if m.Counts.Projects, err = s.projects(ctx, q, zw, t.ID); err != nil {
			return err
		}
		if m.Counts.Instances, err = s.instances(ctx, q, zw, t.ID); err != nil {
			return err
		}
		if m.Counts.AuditLogs, m.AuditTruncated, err = s.auditLogs(ctx, q, zw, t.ID, from, to); err != nil {
			return err
		}
		mf, err := zw.Create("manifest.json")
		if err != nil {
			return err
		}
		enc := json.NewEncoder(mf)
		enc.SetIndent("", "  ")
		if err := enc.Encode(m); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "exportTenantData", ResourceType: "tenant", ResourceID: t.ID,
			Params: map[string]any{
				"audit_from": from, "audit_to": to, "members": m.Counts.Members, "projects": m.Counts.Projects,
				"instances": m.Counts.Instances, "audit_logs": m.Counts.AuditLogs, "audit_truncated": m.AuditTruncated,
			},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("export tenant %s: %w", sc.TenantID, err)
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("close tenant %s export archive: %w", sc.TenantID, err)
	}
	return m, nil
}

func csvFile(zw *zip.Writer, name string, header []string) (*csv.Writer, error) {
	f, err := zw.Create(name)
	if err != nil {
		return nil, err
	}
	w := csv.NewWriter(f)
	return w, w.Write(header)
}

func tsText(t pgtype.Timestamptz) string {
	if !t.Valid {
		return ""
	}
	return t.Time.UTC().Format(time.RFC3339)
}

func (s *TenantExportService) members(ctx context.Context, q *sqlc.Queries, zw *zip.Writer, tenantID string) (int, error) {
	w, err := csvFile(zw, "members.csv", []string{"user_id", "email", "name", "role", "status", "joined_at", "last_login_at"})
	if err != nil {
		return 0, err
	}
	n := 0
	arg := sqlc.ListMembersPageParams{TenantID: tenantID, PageLimit: exportPage}
	for {
		rows, err := q.ListMembersPage(ctx, arg)
		if err != nil {
			return n, err
		}
		for _, r := range rows {
			if err := w.Write([]string{r.UserID, csvSafe(r.Email), csvSafe(r.Name), r.Role, r.Status, tsText(r.CreatedAt), tsText(r.LastLoginAt)}); err != nil {
				return n, err
			}
			n++
		}
		if len(rows) < exportPage {
			break
		}
		last := rows[len(rows)-1]
		arg.AfterCreatedAt, arg.AfterID = last.CreatedAt, text(last.UserID)
	}
	w.Flush()
	return n, w.Error()
}

func (s *TenantExportService) projects(ctx context.Context, q *sqlc.Queries, zw *zip.Writer, tenantID string) (int, error) {
	w, err := csvFile(zw, "projects.csv", []string{"id", "slug", "name", "status", "created_at"})
	if err != nil {
		return 0, err
	}
	rows, err := q.ListProjects(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	for _, r := range rows {
		if err := w.Write([]string{r.ID, r.Slug, csvSafe(r.Name), r.Status, tsText(r.CreatedAt)}); err != nil {
			return 0, err
		}
	}
	w.Flush()
	return len(rows), w.Error()
}

func (s *TenantExportService) instances(ctx context.Context, q *sqlc.Queries, zw *zip.Writer, tenantID string) (int, error) {
	w, err := csvFile(zw, "instances.csv", []string{
		"id", "name", "project_id", "owner_id", "state", "instance_class", "cpu_millis", "memory_bytes", "disk_bytes",
		"sandbox_level", "runtime_version_id", "target_id", "created_at", "last_active_at",
	})
	if err != nil {
		return 0, err
	}
	n := 0
	arg := sqlc.ListInstancesPageParams{TenantID: tenantID, PageLimit: exportPage}
	for {
		rows, err := q.ListInstancesPage(ctx, arg)
		if err != nil {
			return n, err
		}
		for _, r := range rows {
			if err := w.Write([]string{
				r.ID, csvSafe(r.Name), r.ProjectID, r.OwnerID, r.State, r.InstanceClass, strconv.FormatInt(r.CpuMillis, 10),
				strconv.FormatInt(r.MemoryBytes, 10), strconv.FormatInt(r.DiskBytes, 10), r.SandboxLevel, r.RuntimeVersionID,
				r.TargetID.String, tsText(r.CreatedAt), tsText(r.LastActiveAt),
			}); err != nil {
				return n, err
			}
			n++
		}
		if len(rows) < exportPage {
			break
		}
		last := rows[len(rows)-1]
		arg.AfterCreatedAt, arg.AfterID = last.CreatedAt, text(last.ID)
	}
	w.Flush()
	return n, w.Error()
}

func (s *TenantExportService) auditLogs(ctx context.Context, q *sqlc.Queries, zw *zip.Writer, tenantID string, from, to time.Time) (int, bool, error) {
	w, err := csvFile(zw, "audit_logs.csv", []string{
		"created_at", "actor_type", "actor_id", "actor_role", "action", "resource_type", "resource_id", "result", "ip", "params",
	})
	if err != nil {
		return 0, false, err
	}
	n := 0
	arg := sqlc.ListAuditLogsPageParams{TenantID: text(tenantID), Since: ts(from), Until: ts(to), PageLimit: exportPage}
	for {
		rows, err := q.ListAuditLogsPage(ctx, arg)
		if err != nil {
			return n, false, err
		}
		for _, r := range rows {
			if n >= maxExportAuditRows {
				w.Flush()
				return n, true, w.Error()
			}
			if err := w.Write([]string{
				tsText(r.CreatedAt), r.ActorType, r.ActorID, r.ActorRole, r.Action, r.ResourceType, r.ResourceID, r.Result,
				r.Ip, csvSafe(string(r.ParamsDigest)),
			}); err != nil {
				return n, false, err
			}
			n++
		}
		if len(rows) < exportPage {
			break
		}
		last := rows[len(rows)-1]
		arg.BeforeCreatedAt, arg.BeforeID = last.CreatedAt, text(last.ID)
	}
	w.Flush()
	return n, false, w.Error()
}
