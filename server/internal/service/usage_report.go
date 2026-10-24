package service

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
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

// 用量报表（需求文档 §6.9、§10.2，P1；M5 P3）。
const (
	// MaxUsageReportDays 是一次报表最长的日期范围。
	MaxUsageReportDays = 366
	defaultReportDays  = 30
)

// 用量报表的分组维度。
// target_scope 区分租户自有机器（tenant）与平台资源池（platform，M6 R）。custom_image 只统计镜像构建与镜像存储两项指标，
// 按自定义镜像分组（D-084 第 90 项；按实例分组时这两项以构建 / 镜像 ID 混在实例中，见 spec-usage-metering.md）。
var usageGroups = map[string]bool{
	"project": true, "member": true, "instance": true, "target": true, "instance_class": true, "target_scope": true, "custom_image": true,
}

// UsageMetrics 是一组用量指标的合计（单位与 usage_records 的指标一致）。
type UsageMetrics struct {
	InstanceRunningSeconds, VCPUSeconds, MemoryGiBSeconds, StorageGiBHours, WakeCount float64
	// SnapshotStorageGiBHours 是对象存储中快照的占用（GiB × 小时）。
	SnapshotStorageGiBHours float64
	// ImageBuildSeconds 是自定义镜像构建耗时（秒，含自动重建）；ImageStorageGiBHours 是镜像存储（GiB × 小时）。
	ImageBuildSeconds, ImageStorageGiBHours float64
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

// UsageReportRow 是报表的一行。
type UsageReportRow struct {
	Key, Label string
	Metrics    UsageMetrics
}

// UsageReport 是一份用量报表。From、To 是按 TZ 划分的日期（含两端）。
type UsageReport struct {
	GroupBy       string
	From, To      time.Time
	TZ            string
	Items         []UsageReportRow
	Totals        UsageMetrics
	NextPageToken string
}

// UsageReportInput 是报表的参数；From、To 为零时取默认（最近 30 天）。
type UsageReportInput struct {
	GroupBy   string
	From, To  time.Time
	TZ        string
	ProjectID string
	PageSize  int
	PageToken string
}

// SetAudit 设置审计（导出报表写审计）。
func (s *UsageService) SetAudit(a *audit.Recorder) { s.audit = a }

// Report 返回用量报表：租户管理员看全部，项目管理员只看所管理的项目。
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
	out := &UsageReport{GroupBy: in.GroupBy, From: from, To: to, TZ: win.Loc.String()}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		var projects []string // nil：租户管理员，不限项目
		if authz.CanTenant(p, authz.UsageRead) != nil {
			if projects, err = managedProjects(ctx, q, sc.TenantID, p); err != nil {
				return err
			}
			if len(projects) == 0 {
				return authz.CanTenant(p, authz.UsageRead)
			}
		}
		if in.ProjectID != "" {
			if err := projectVisible(ctx, q, sc.TenantID, in.ProjectID, p); err != nil {
				return err
			}
			if projects != nil && !containsString(projects, in.ProjectID) {
				return authz.CanTenant(p, authz.UsageRead)
			}
		}
		rows, err := q.UsageReport(ctx, sqlc.UsageReportParams{
			GroupBy: in.GroupBy, TenantID: sc.TenantID, Since: ts(since.UTC()), Until: ts(until.UTC()),
			ProjectID: optText(in.ProjectID), ProjectIds: projects,
		})
		if err != nil {
			return err
		}
		byKey := map[string]*UsageReportRow{}
		var keys []string
		for _, r := range rows {
			row, ok := byKey[r.Key]
			if !ok {
				row = &UsageReportRow{Key: r.Key, Label: r.Key}
				byKey[r.Key] = row
				keys = append(keys, r.Key)
			}
			row.Metrics.add(r.Metric, r.Total)
			out.Totals.add(r.Metric, r.Total)
		}
		labels, err := usageLabels(ctx, q, sc.TenantID, in.GroupBy, keys)
		if err != nil {
			return err
		}
		for _, k := range keys {
			if l, ok := labels[k]; ok && l != "" {
				byKey[k].Label = l
			}
			out.Items = append(out.Items, *byKey[k])
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("usage report: %w", err)
	}
	sort.SliceStable(out.Items, func(i, j int) bool {
		a, b := out.Items[i], out.Items[j]
		if a.Metrics.InstanceRunningSeconds != b.Metrics.InstanceRunningSeconds {
			return a.Metrics.InstanceRunningSeconds > b.Metrics.InstanceRunningSeconds
		}
		return a.Key < b.Key
	})
	if in.PageSize > 0 || in.PageToken != "" {
		items, next, err := paginateUsageRows(out.Items, in.PageSize, in.PageToken)
		if err != nil {
			return nil, err
		}
		out.Items, out.NextPageToken = items, next
	}
	return out, nil
}

// paginateUsageRows 对已排序的报表行分页。游标是上一页最后一行的运行时长（降序）与分组键（升序）。
func paginateUsageRows(items []UsageReportRow, requested int, token string) ([]UsageReportRow, string, error) {
	return pageReportRows(items, requested, token,
		func(r UsageReportRow) pagination.Cursor {
			return pagination.Cursor{CreatedAt: strconv.FormatFloat(r.Metrics.InstanceRunningSeconds, 'g', -1, 64), ID: r.Key}
		},
		func(r UsageReportRow, c pagination.Cursor) (bool, error) {
			v, err := strconv.ParseFloat(c.CreatedAt, 64)
			if err != nil {
				return false, err
			}
			return r.Metrics.InstanceRunningSeconds < v || (r.Metrics.InstanceRunningSeconds == v && r.Key > c.ID), nil
		})
}

// pageReportRows 对内存中已排序的报表行做游标分页（报表先全量聚合，合计不受分页影响）。page_token 是上一页最后一行的排序键；
// 下一页从排序上位于其后的第一行开始，翻页之间数据变化也不会重复或跳过未变化的行。
func pageReportRows[T any](items []T, requested int, token string, cursorOf func(T) pagination.Cursor,
	after func(T, pagination.Cursor) (bool, error),
) ([]T, string, error) {
	size := pagination.PageSize(requested)
	start := 0
	if token != "" {
		c, err := pagination.Decode(token)
		if err != nil {
			return nil, "", errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
		}
		start = len(items)
		for i, item := range items {
			ok, err := after(item, *c)
			if err != nil {
				return nil, "", errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
			}
			if ok {
				start = i
				break
			}
		}
	}
	if start >= len(items) {
		return []T{}, "", nil
	}
	end := start + size
	if end >= len(items) {
		return items[start:], "", nil
	}
	return items[start:end], pagination.Encode(cursorOf(items[end-1])), nil
}

// reportWindow 是报表的日期范围：From、To 是按 Loc 划分的日期（含两端，时间部分为 UTC 零点），[Since, Until) 是对应的时刻。
type reportWindow struct {
	From, To     time.Time
	Since, Until time.Time
	Loc          *time.Location
}

// newReportWindow 校验报表的日期范围与时区：tz 为空时为 UTC；to 为空时为 tz 下的今天，from 为空时为 to 之前 29 天；
// 范围最长 MaxUsageReportDays 天。资源用量与 LLM 用量报表共用。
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

// ExportCSV 返回报表的 CSV（第一行是表头）并写审计。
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
			row.Key, csvSafe(row.Label), num(m.InstanceRunningSeconds), num(m.VCPUSeconds), num(m.MemoryGiBSeconds),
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

// csvSafe 防止显示名在电子表格中被当作公式执行（CSV 注入）。
func csvSafe(s string) string {
	if s != "" && (s[0] == '=' || s[0] == '+' || s[0] == '-' || s[0] == '@' || s[0] == '\t' || s[0] == '\r') {
		return "'" + s
	}
	return s
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// managedProjects 返回调用者担任项目管理员的项目。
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

// usageLabels 查询分组 ID 的显示名；已删除的对象没有显示名（调用方显示 ID）。
func usageLabels(ctx context.Context, q *sqlc.Queries, tenantID, group string, keys []string) (map[string]string, error) {
	out := map[string]string{}
	if len(keys) == 0 {
		return out, nil
	}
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
		// custom_image 的键是镜像 ID（构建已删除时为构建 ID），同一查询给出镜像名称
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
