package service

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	defaultExportAuditDays  = 90
	maxExportAuditDays      = 366
	maxExportAuditRows      = 500_000
	exportPage              = 1000
	exportStreamBufferBytes = 64 * 1024
	exportAbortAuditTimeout = 5 * time.Second
)

type TenantExportService struct {
	store Store
	audit *audit.Recorder
	clock clock.Clock
}

func NewTenantExportService(s Store, rec *audit.Recorder, c clock.Clock) *TenantExportService {
	return &TenantExportService{store: s, audit: rec, clock: c}
}

type TenantExportInput struct {
	From, To time.Time
}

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

type PreparedTenantExport struct {
	scope      store.Scope
	exportID   string
	TenantID   string
	Slug       string
	Name       string
	ExportedAt time.Time
	AuditFrom  time.Time
	AuditTo    time.Time
}

func (s *TenantExportService) PrepareExport(ctx context.Context, in TenantExportInput) (*PreparedTenantExport, error) {
	sc, _, err := tenantAuth(ctx, authz.TenantUpdate)
	if err != nil {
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
	exportID := ids.New(ids.AuditLog)
	var t sqlc.Tenant
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		var err error
		if t, err = q.GetTenant(ctx, sc.TenantID); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "exportTenantData", ResourceType: "tenant", ResourceID: t.ID,
			Result: audit.ResultSuccess,
			Params: map[string]any{
				"phase": "started", "export_id": exportID,
				"audit_from": from, "audit_to": to,
			},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("export tenant %s: %w", sc.TenantID, err)
	}
	return &PreparedTenantExport{
		scope:      sc,
		exportID:   exportID,
		TenantID:   t.ID,
		Slug:       t.Slug,
		Name:       t.Name,
		ExportedAt: now,
		AuditFrom:  from,
		AuditTo:    to,
	}, nil
}

func (s *TenantExportService) StreamExport(ctx context.Context, prep *PreparedTenantExport, w io.Writer) (*ExportManifest, error) {
	m := &ExportManifest{
		TenantID:   prep.TenantID,
		Slug:       prep.Slug,
		Name:       prep.Name,
		ExportedAt: prep.ExportedAt,
		AuditFrom:  prep.AuditFrom,
		AuditTo:    prep.AuditTo,
	}
	roScope := prep.scope
	roScope.ReadOnly = true
	bw := bufio.NewWriterSize(w, exportStreamBufferBytes)
	zw := zip.NewWriter(bw)

	recordAudit := func(auditCtx context.Context, result, phase string, aborted bool) error {
		params := map[string]any{
			"phase": phase, "export_id": prep.exportID,
			"audit_from": prep.AuditFrom, "audit_to": prep.AuditTo, "members": m.Counts.Members, "projects": m.Counts.Projects,
			"instances": m.Counts.Instances, "audit_logs": m.Counts.AuditLogs, "audit_truncated": m.AuditTruncated,
		}
		if aborted {
			params["aborted"] = true
		}
		return s.store.WithScope(auditCtx, prep.scope, func(q *sqlc.Queries) error {
			return s.audit.Record(auditCtx, q, audit.Entry{
				Action: "exportTenantData", ResourceType: "tenant", ResourceID: prep.TenantID,
				Result: result, Params: params,
			})
		})
	}

	streamErr := func() error {
		var err error
		if m.Counts.Members, err = s.members(ctx, roScope, zw, bw, prep.TenantID); err != nil {
			return err
		}
		if m.Counts.Projects, err = s.projects(ctx, roScope, zw, bw, prep.TenantID); err != nil {
			return err
		}
		if m.Counts.Instances, err = s.instances(ctx, roScope, zw, bw, prep.TenantID); err != nil {
			return err
		}
		if m.Counts.AuditLogs, m.AuditTruncated, err = s.auditLogs(ctx, roScope, zw, bw, prep.TenantID, prep.AuditFrom, prep.AuditTo); err != nil {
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
		if err := zw.Close(); err != nil {
			return fmt.Errorf("close archive: %w", err)
		}
		if err := bw.Flush(); err != nil {
			return fmt.Errorf("flush archive: %w", err)
		}
		if flusher, ok := w.(interface{ FlushError() error }); ok {
			if err := flusher.FlushError(); err != nil {
				return fmt.Errorf("flush response: %w", err)
			}
		}
		return nil
	}()
	if streamErr != nil {
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), exportAbortAuditTimeout)
		auditErr := recordAudit(auditCtx, audit.ResultFailure, "failed", true)
		cancel()
		if auditErr != nil {
			slog.ErrorContext(ctx, "record failed tenant export audit", "tenant_id", prep.TenantID, "export_id", prep.exportID, "error", auditErr)
			return nil, fmt.Errorf("export tenant %s: %w", prep.TenantID, errors.Join(streamErr, auditErr))
		}
		return nil, fmt.Errorf("export tenant %s: %w", prep.TenantID, streamErr)
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), exportAbortAuditTimeout)
	auditErr := recordAudit(auditCtx, audit.ResultSuccess, "completed", false)
	cancel()
	if auditErr != nil {
		slog.ErrorContext(ctx, "record completed tenant export audit", "tenant_id", prep.TenantID, "export_id", prep.exportID, "error", auditErr)
		return nil, fmt.Errorf("export tenant %s: %w", prep.TenantID, auditErr)
	}
	return m, nil
}

func (s *TenantExportService) Export(ctx context.Context, in TenantExportInput, w io.Writer) (*ExportManifest, error) {
	prep, err := s.PrepareExport(ctx, in)
	if err != nil {
		return nil, err
	}
	return s.StreamExport(ctx, prep, w)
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

func (s *TenantExportService) members(ctx context.Context, roScope store.Scope, zw *zip.Writer, bw *bufio.Writer, tenantID string) (int, error) {
	w, err := csvFile(zw, "members.csv", []string{"user_id", "email", "name", "role", "status", "joined_at", "last_login_at"})
	if err != nil {
		return 0, err
	}
	n := 0
	arg := sqlc.ListMembersPageParams{TenantID: tenantID, PageLimit: exportPage}
	for {
		if err := ctx.Err(); err != nil {
			return n, err
		}
		var rows []sqlc.ListMembersPageRow
		if err := s.store.WithScope(ctx, roScope, func(q *sqlc.Queries) error {
			var err error
			rows, err = q.ListMembersPage(ctx, arg)
			return err
		}); err != nil {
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
	if err := w.Error(); err != nil {
		return n, err
	}
	return n, bw.Flush()
}

func (s *TenantExportService) projects(ctx context.Context, roScope store.Scope, zw *zip.Writer, bw *bufio.Writer, tenantID string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	w, err := csvFile(zw, "projects.csv", []string{"id", "slug", "name", "status", "created_at"})
	if err != nil {
		return 0, err
	}
	var rows []sqlc.Project
	if err := s.store.WithScope(ctx, roScope, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListProjects(ctx, tenantID)
		return err
	}); err != nil {
		return 0, err
	}
	for _, r := range rows {
		if err := w.Write([]string{r.ID, r.Slug, csvSafe(r.Name), r.Status, tsText(r.CreatedAt)}); err != nil {
			return 0, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return len(rows), err
	}
	return len(rows), bw.Flush()
}

func (s *TenantExportService) instances(ctx context.Context, roScope store.Scope, zw *zip.Writer, bw *bufio.Writer, tenantID string) (int, error) {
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
		if err := ctx.Err(); err != nil {
			return n, err
		}
		var rows []sqlc.AgentInstance
		if err := s.store.WithScope(ctx, roScope, func(q *sqlc.Queries) error {
			var err error
			rows, err = q.ListInstancesPage(ctx, arg)
			return err
		}); err != nil {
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
	if err := w.Error(); err != nil {
		return n, err
	}
	return n, bw.Flush()
}

func (s *TenantExportService) auditLogs(ctx context.Context, roScope store.Scope, zw *zip.Writer, bw *bufio.Writer, tenantID string, from, to time.Time) (int, bool, error) {
	w, err := csvFile(zw, "audit_logs.csv", []string{
		"created_at", "actor_type", "actor_id", "actor_role", "action", "resource_type", "resource_id", "result", "ip", "params",
	})
	if err != nil {
		return 0, false, err
	}
	n := 0
	arg := sqlc.ListAuditLogsPageParams{TenantID: text(tenantID), Since: ts(from), Until: ts(to), PageLimit: exportPage}
	for {
		if err := ctx.Err(); err != nil {
			return n, false, err
		}
		if n >= maxExportAuditRows {
			arg.PageLimit = 1
		}
		var rows []sqlc.AuditLog
		if err := s.store.WithScope(ctx, roScope, func(q *sqlc.Queries) error {
			var err error
			rows, err = q.ListAuditLogsPage(ctx, arg)
			return err
		}); err != nil {
			return n, false, err
		}
		for _, r := range rows {
			if n >= maxExportAuditRows {
				w.Flush()
				if err := w.Error(); err != nil {
					return n, true, err
				}
				return n, true, bw.Flush()
			}
			if err := w.Write([]string{
				tsText(r.CreatedAt), r.ActorType, r.ActorID, r.ActorRole, r.Action, r.ResourceType, r.ResourceID, r.Result,
				r.Ip, csvSafe(string(r.ParamsDigest)),
			}); err != nil {
				return n, false, err
			}
			n++
		}
		if len(rows) < int(arg.PageLimit) {
			break
		}
		last := rows[len(rows)-1]
		arg.BeforeCreatedAt, arg.BeforeID = last.CreatedAt, text(last.ID)
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return n, false, err
	}
	return n, false, bw.Flush()
}
