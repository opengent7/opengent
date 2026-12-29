package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	MaxUsageReportDays = 366
	defaultReportDays  = 30
)

var usageGroups = map[string]bool{
	"project": true, "member": true, "instance": true, "target": true, "instance_class": true, "target_scope": true, "custom_image": true,
}

type UsageMetrics struct {
	InstanceRunningSeconds, VCPUSeconds, MemoryGiBSeconds, StorageGiBHours, WakeCount float64
	SnapshotStorageGiBHours                                                           float64
	ImageBuildSeconds, ImageStorageGiBHours                                           float64
}

func (m *UsageMetrics) add(metric string, v float64) {
	switch metric {
	case "instance_running_seconds":
		m.InstanceRunningSeconds += v
	case "vcpu_seconds":
		m.VCPUSeconds += v
	case "memory_gib_seconds":
		m.MemoryGiBSeconds += v
	case "storage_gib_hours":
		m.StorageGiBHours += v
	case "wake_count":
		m.WakeCount += v
	case "snapshot_storage_gib_hours":
		m.SnapshotStorageGiBHours += v
	case "image_build_seconds":
		m.ImageBuildSeconds += v
	case "image_storage_gib_hours":
		m.ImageStorageGiBHours += v
	}
}

type UsageReportRow struct {
	Key, Label string
	Metrics    UsageMetrics
}

type UsageReport struct {
	GroupBy       string
	From, To      time.Time
	TZ            string
	Items         []UsageReportRow
	Totals        UsageMetrics
	NextPageToken string
}

type UsageReportInput struct {
	GroupBy   string
	From, To  time.Time
	TZ        string
	ProjectID string
	PageSize  int
	PageToken string
}

func (s *UsageService) SetAudit(a *audit.Recorder) { s.audit = a }

func usageGroupNeedsLabels(groupBy string) bool {
	switch groupBy {
	case "project", "member", "instance", "custom_image", "target":
		return true
	default:
		return false
	}
}

func (s *UsageService) resolveReportProjects(
	ctx context.Context, readScope store.Scope, tenantID, projectID string, p authz.Principal,
) ([]string, error) {
	hasTenantUsageRead := authz.CanTenant(p, authz.UsageRead) == nil
	switch {
	case hasTenantUsageRead && projectID == "":
		return nil, nil
	case hasTenantUsageRead:
		err := s.store.WithScope(ctx, readScope, func(q *sqlc.Queries) error {
			return projectVisible(ctx, q, tenantID, projectID, p)
		})
		return nil, err
	case projectID == "":
		var projects []string
		err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			var err error
			if projects, err = managedProjects(ctx, q, tenantID, p); err != nil {
				return err
			}
			if len(projects) == 0 {
				return authz.CanTenant(p, authz.UsageRead)
			}
			return nil
		})
		return projects, err
	default:
		var projects []string
		err := s.store.WithScope(ctx, readScope, func(q *sqlc.Queries) error {
			var err error
			if projects, err = managedProjects(ctx, q, tenantID, p); err != nil {
				return err
			}
			if len(projects) == 0 {
				return authz.CanTenant(p, authz.UsageRead)
			}
			if err := projectVisible(ctx, q, tenantID, projectID, p); err != nil {
				return err
			}
			if !slices.Contains(projects, projectID) {
				return authz.CanTenant(p, authz.UsageRead)
			}
			return nil
		})
		return projects, err
	}
}

func (s *UsageService) Report(ctx context.Context, in UsageReportInput, now time.Time) (*UsageReport, error) {
	if !usageGroups[in.GroupBy] {
		return nil, invalidArgument("group_by", errors.New("group_by must be project, member, instance, target, instance_class, target_scope or custom_image"))
	}
	win, err := newReportWindow(in.From, in.To, in.TZ, now)
	if err != nil {
		return nil, err
	}
	from, to, since, until := win.From, win.To, win.Since, win.Until

	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	projects, err := s.resolveReportProjects(ctx, readScope, sc.TenantID, in.ProjectID, p)
	if err != nil {
		return nil, fmt.Errorf("usage report: %w", err)
	}

	var rows []sqlc.UsageReportRow
	if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.UsageReport(ctx, sqlc.UsageReportParams{
			GroupBy: in.GroupBy, TenantID: sc.TenantID, Since: ts(since.UTC()), Until: ts(until.UTC()),
			ProjectID: optText(in.ProjectID), ProjectIds: projects,
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("usage report: %w", err)
	}

	out := &UsageReport{GroupBy: in.GroupBy, From: from, To: to, TZ: win.Loc.String()}
	if len(rows) > 0 {
		byKey := make(map[string]int, len(rows))
		out.Items = make([]UsageReportRow, 0, len(rows))
		for _, r := range rows {
			idx, ok := byKey[r.Key]
			if !ok {
				idx = len(out.Items)
				byKey[r.Key] = idx
				out.Items = append(out.Items, UsageReportRow{Key: r.Key, Label: r.Key})
			}
			out.Items[idx].Metrics.add(r.Metric, r.Total)
			out.Totals.add(r.Metric, r.Total)
		}
		sort.SliceStable(out.Items, func(i, j int) bool {
			a, b := out.Items[i], out.Items[j]
			if a.Metrics.InstanceRunningSeconds != b.Metrics.InstanceRunningSeconds {
				return a.Metrics.InstanceRunningSeconds > b.Metrics.InstanceRunningSeconds
			}
			return a.Key < b.Key
		})
	}
	if in.PageSize > 0 || in.PageToken != "" {
		items, next, err := paginateUsageRowsMode(out.Items, in.PageSize, in.PageToken, math.IsNaN(out.Totals.InstanceRunningSeconds))
		if err != nil {
			return nil, err
		}
		out.Items, out.NextPageToken = items, next
	}
	if usageGroupNeedsLabels(in.GroupBy) && len(out.Items) > 0 {
		pageKeys := make([]string, len(out.Items))
		for i := range out.Items {
			pageKeys[i] = out.Items[i].Key
		}
		var labels map[string]string
		if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			var err error
			labels, err = usageLabels(ctx, q, sc.TenantID, in.GroupBy, pageKeys)
			return err
		}); err != nil {
			return nil, fmt.Errorf("usage report: %w", err)
		}
		for i := range out.Items {
			if l, ok := labels[out.Items[i].Key]; ok && l != "" {
				out.Items[i].Label = l
			}
		}
	}
	return out, nil
}

type usageReportCursor struct {
	runningSeconds float64
	key            string
}

func hasNaNUsageRows(items []UsageReportRow) bool {
	for i := range items {
		if math.IsNaN(items[i].Metrics.InstanceRunningSeconds) {
			return true
		}
	}
	return false
}

func paginateUsageRows(items []UsageReportRow, requested int, token string) ([]UsageReportRow, string, error) {
	return paginateUsageRowsMode(items, requested, token, hasNaNUsageRows(items))
}

func paginateUsageRowsMode(items []UsageReportRow, requested int, token string, linear bool) ([]UsageReportRow, string, error) {
	return pageReportRows(items, requested, token, linear,
		func(r UsageReportRow) pagination.Cursor {
			return pagination.Cursor{CreatedAt: strconv.FormatFloat(r.Metrics.InstanceRunningSeconds, 'g', -1, 64), ID: r.Key}
		},
		func(c pagination.Cursor) (usageReportCursor, error) {
			v, err := strconv.ParseFloat(c.CreatedAt, 64)
			if err != nil {
				return usageReportCursor{}, err
			}
			return usageReportCursor{runningSeconds: v, key: c.ID}, nil
		},
		func(r UsageReportRow, c usageReportCursor) bool {
			return r.Metrics.InstanceRunningSeconds < c.runningSeconds ||
				(r.Metrics.InstanceRunningSeconds == c.runningSeconds && r.Key > c.key)
		})
}

type reportCursor struct {
	CreatedAt string  `json:"c,omitempty"`
	ID        *string `json:"i"`
}

func encodeReportCursor(c pagination.Cursor) string {
	id := c.ID
	b, _ := json.Marshal(reportCursor{CreatedAt: c.CreatedAt, ID: &id})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeReportCursor(token string) (*pagination.Cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, fmt.Errorf("decode page token: %w", err)
	}
	var c reportCursor
	if err := json.Unmarshal(b, &c); err != nil || c.ID == nil {
		return nil, fmt.Errorf("invalid page token")
	}
	return &pagination.Cursor{CreatedAt: c.CreatedAt, ID: *c.ID}, nil
}

func pageReportRows[T any, C any](
	items []T,
	requested int,
	token string,
	linear bool,
	cursorOf func(T) pagination.Cursor,
	parseCursor func(pagination.Cursor) (C, error),
	after func(T, C) bool,
) ([]T, string, error) {
	size := pagination.PageSize(requested)
	start := 0
	if token != "" {
		c, err := decodeReportCursor(token)
		if err != nil {
			return nil, "", errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
		}
		if len(items) == 0 {
			return []T{}, "", nil
		}
		parsed, err := parseCursor(*c)
		if err != nil {
			return nil, "", errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
		}
		if linear {
			start = len(items)
			for i := range items {
				if after(items[i], parsed) {
					start = i
					break
				}
			}
		} else {
			start = sort.Search(len(items), func(i int) bool {
				return after(items[i], parsed)
			})
		}
	}
	if start >= len(items) {
		return []T{}, "", nil
	}
	end := start + size
	if end >= len(items) {
		return items[start:], "", nil
	}
	return items[start:end], encodeReportCursor(cursorOf(items[end-1])), nil
}

type reportWindow struct {
	From, To     time.Time
	Since, Until time.Time
	Loc          *time.Location
}

func newReportWindow(from, to time.Time, tz string, now time.Time) (reportWindow, error) {
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return reportWindow{}, invalidArgument("tz", errors.New("unknown time zone"))
	}
	local := now.In(loc)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	if to.IsZero() {
		to = today
	}
	if from.IsZero() {
		from = to.AddDate(0, 0, -(defaultReportDays - 1))
	}
	if from.After(to) {
		return reportWindow{}, invalidArgument("from", errors.New("from must not be after to"))
	}
	if days := int(to.Sub(from).Hours()/24) + 1; days > MaxUsageReportDays {
		return reportWindow{}, invalidArgument("from", fmt.Errorf("the range must not exceed %d days", MaxUsageReportDays))
	}
	return reportWindow{
		From: from, To: to, Loc: loc,
		Since: time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc).UTC(),
		Until: time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1).UTC(),
	}, nil
}

func (s *UsageService) ExportCSV(ctx context.Context, in UsageReportInput, now time.Time) ([]byte, *UsageReport, error) {
	r, err := s.Report(ctx, in, now)
	if err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	num := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	_ = w.Write([]string{
		r.GroupBy, "label", "instance_running_seconds", "vcpu_seconds", "memory_gib_seconds", "storage_gib_hours", "wake_count",
		"snapshot_storage_gib_hours", "image_build_seconds", "image_storage_gib_hours",
	})
	for _, row := range r.Items {
		m := row.Metrics
		_ = w.Write([]string{
			csvSafe(row.Key), csvSafe(row.Label), num(m.InstanceRunningSeconds), num(m.VCPUSeconds), num(m.MemoryGiBSeconds),
			num(m.StorageGiBHours), num(m.WakeCount), num(m.SnapshotStorageGiBHours), num(m.ImageBuildSeconds), num(m.ImageStorageGiBHours),
		})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, nil, err
	}
	if s.audit != nil {
		sc, p, err := scopeAndPrincipal(ctx)
		if err != nil {
			return nil, nil, err
		}
		if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
			return s.audit.Record(ctx, q, audit.Entry{
				Action: "exportUsageReport", ResourceType: "tenant", ResourceID: sc.TenantID,
				Params: map[string]any{
					"group_by": r.GroupBy, "from": r.From.Format(time.DateOnly), "to": r.To.Format(time.DateOnly),
					"tz": r.TZ, "project_id": in.ProjectID, "rows": len(r.Items),
				},
			})
		}); err != nil {
			return nil, nil, fmt.Errorf("audit usage export: %w", err)
		}
	}
	return buf.Bytes(), r, nil
}

func csvSafe(s string) string {
	if s != "" && (s[0] == '=' || s[0] == '+' || s[0] == '-' || s[0] == '@' || s[0] == '\t' || s[0] == '\r') {
		return "'" + s
	}
	return s
}

func managedProjects(ctx context.Context, q *sqlc.Queries, tenantID string, p authz.Principal) ([]string, error) {
	roles, err := q.ListMyProjectRoles(ctx, sqlc.ListMyProjectRolesParams{TenantID: tenantID, UserID: p.UserID})
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, r := range roles {
		if r.Role == authz.ProjectAdmin {
			out = append(out, r.ProjectID)
		}
	}
	return out, nil
}

func usageLabels(ctx context.Context, q *sqlc.Queries, tenantID, group string, keys []string) (map[string]string, error) {
	if len(keys) == 0 {
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(keys))
	switch group {
	case "project":
		rows, err := q.UsageProjectLabels(ctx, sqlc.UsageProjectLabelsParams{TenantID: tenantID, Ids: keys})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.ID] = r.Name
		}
	case "instance", "custom_image":
		rows, err := q.UsageInstanceLabels(ctx, sqlc.UsageInstanceLabelsParams{TenantID: tenantID, Ids: keys})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.ID] = r.Name
		}
	case "target":
		rows, err := q.UsageTargetLabels(ctx, sqlc.UsageTargetLabelsParams{TenantID: tenantID, Ids: keys})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.ID] = r.Name
		}
	case "member":
		rows, err := q.UsageMemberLabels(ctx, sqlc.UsageMemberLabelsParams{TenantID: tenantID, Ids: keys})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.Name != "" {
				out[r.ID] = r.Name + " <" + r.Email + ">"
			} else {
				out[r.ID] = r.Email
			}
		}
	}
	return out, nil
}
