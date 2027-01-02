package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	MaxUsageReportDays      = 366
	defaultReportDays       = 30
	usageCSVExportChunkSize = 500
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

func usageRowFromPageRow(r sqlc.UsageReportPageRow) UsageReportRow {
	return UsageReportRow{
		Key:   r.Key,
		Label: r.Key,
		Metrics: UsageMetrics{
			InstanceRunningSeconds:  r.InstanceRunningSeconds,
			VCPUSeconds:             r.VcpuSeconds,
			MemoryGiBSeconds:        r.MemoryGibSeconds,
			StorageGiBHours:         r.StorageGibHours,
			WakeCount:               r.WakeCount,
			SnapshotStorageGiBHours: r.SnapshotStorageGibHours,
			ImageBuildSeconds:       r.ImageBuildSeconds,
			ImageStorageGiBHours:    r.ImageStorageGibHours,
		},
	}
}

func usageTotalsFromPageRow(r sqlc.UsageReportPageRow) UsageMetrics {
	return UsageMetrics{
		InstanceRunningSeconds:  r.TotalInstanceRunningSeconds,
		VCPUSeconds:             r.TotalVcpuSeconds,
		MemoryGiBSeconds:        r.TotalMemoryGibSeconds,
		StorageGiBHours:         r.TotalStorageGibHours,
		WakeCount:               r.TotalWakeCount,
		SnapshotStorageGiBHours: r.TotalSnapshotStorageGibHours,
		ImageBuildSeconds:       r.TotalImageBuildSeconds,
		ImageStorageGiBHours:    r.TotalImageStorageGibHours,
	}
}

func attachUsageLabelsWithQueries(ctx context.Context, q *sqlc.Queries, tenantID, groupBy string, items []UsageReportRow) error {
	if !usageGroupNeedsLabels(groupBy) || len(items) == 0 {
		return nil
	}
	pageKeys := make([]string, len(items))
	for i := range items {
		pageKeys[i] = items[i].Key
	}
	labels, err := usageLabels(ctx, q, tenantID, groupBy, pageKeys)
	if err != nil {
		return err
	}
	for i := range items {
		if l, ok := labels[items[i].Key]; ok && l != "" {
			items[i].Label = l
		}
	}
	return nil
}

func (s *UsageService) attachUsageLabels(ctx context.Context, readScope store.Scope, tenantID, groupBy string, items []UsageReportRow) error {
	if !usageGroupNeedsLabels(groupBy) || len(items) == 0 {
		return nil
	}
	return withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		return attachUsageLabelsWithQueries(ctx, q, tenantID, groupBy, items)
	})
}

func (s *UsageService) reportFallbackNaN(
	ctx context.Context, readScope store.Scope, tenantID string, in UsageReportInput, win reportWindow, projects []string,
) (*UsageReport, error) {
	var rows []sqlc.UsageReportRow
	if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.UsageReport(ctx, sqlc.UsageReportParams{
			GroupBy: in.GroupBy, TenantID: tenantID, Since: ts(win.Since.UTC()), Until: ts(win.Until.UTC()),
			ProjectID: optText(in.ProjectID), ProjectIds: projects,
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("usage report: %w", err)
	}
	out := &UsageReport{GroupBy: in.GroupBy, From: win.From, To: win.To, TZ: win.Loc.String()}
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
	if err := s.attachUsageLabels(ctx, readScope, tenantID, in.GroupBy, out.Items); err != nil {
		return nil, fmt.Errorf("usage report: %w", err)
	}
	return out, nil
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

	paginated := in.PageSize > 0 || in.PageToken != ""
	pageSize := 0
	params := sqlc.UsageReportPageParams{
		GroupBy:    in.GroupBy,
		TenantID:   sc.TenantID,
		Since:      ts(since.UTC()),
		Until:      ts(until.UTC()),
		ProjectID:  optText(in.ProjectID),
		ProjectIds: projects,
	}
	var cursorParseErr error
	if paginated {
		pageSize = pagination.PageSize(in.PageSize)
		params.PageLimit = pgtype.Int8{Int64: int64(pageSize + 1), Valid: true}
		if in.PageToken != "" {
			c, err := decodeReportCursor(in.PageToken)
			if err != nil {
				return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
			}
			v, err := strconv.ParseFloat(c.CreatedAt, 64)
			if err != nil {
				cursorParseErr = err
				params.SkipPage = true
			} else if math.IsNaN(v) {
				params.SkipPage = true
			} else {
				params.AfterKey = pgtype.Text{String: c.ID, Valid: true}
				params.AfterRunningSeconds = pgtype.Float8{Float64: v, Valid: true}
			}
		}
	}

	var pageRows []sqlc.UsageReportPageRow
	if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		var err error
		pageRows, err = q.UsageReportPage(ctx, params)
		return err
	}); err != nil {
		return nil, fmt.Errorf("usage report: %w", err)
	}

	out := &UsageReport{GroupBy: in.GroupBy, From: from, To: to, TZ: win.Loc.String()}
	if len(pageRows) > 0 {
		if math.IsNaN(pageRows[0].TotalInstanceRunningSeconds) {
			return s.reportFallbackNaN(ctx, readScope, sc.TenantID, in, win, projects)
		}
		if cursorParseErr != nil {
			return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", cursorParseErr)
		}
		out.Totals = usageTotalsFromPageRow(pageRows[0])
		if pageRows[0].HasItem {
			hasMore := paginated && len(pageRows) > pageSize
			limit := len(pageRows)
			if hasMore {
				limit = pageSize
			}
			out.Items = make([]UsageReportRow, limit)
			for i := range limit {
				out.Items[i] = usageRowFromPageRow(pageRows[i])
			}
			if hasMore {
				last := out.Items[limit-1]
				out.NextPageToken = encodeReportCursor(pagination.Cursor{
					CreatedAt: strconv.FormatFloat(last.Metrics.InstanceRunningSeconds, 'g', -1, 64),
					ID:        last.Key,
				})
			}
		} else if paginated {
			out.Items = []UsageReportRow{}
		}
	} else if paginated {
		out.Items = []UsageReportRow{}
	}
	if err := s.attachUsageLabels(ctx, readScope, sc.TenantID, in.GroupBy, out.Items); err != nil {
		return nil, fmt.Errorf("usage report: %w", err)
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

func usageCSVHeader(groupBy string) []string {
	return []string{
		groupBy, "label", "instance_running_seconds", "vcpu_seconds", "memory_gib_seconds", "storage_gib_hours", "wake_count",
		"snapshot_storage_gib_hours", "image_build_seconds", "image_storage_gib_hours",
	}
}

func usageCSVRecord(row UsageReportRow) []string {
	num := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	m := row.Metrics
	return []string{
		csvSafe(row.Key), csvSafe(row.Label), num(m.InstanceRunningSeconds), num(m.VCPUSeconds), num(m.MemoryGiBSeconds),
		num(m.StorageGiBHours), num(m.WakeCount), num(m.SnapshotStorageGiBHours), num(m.ImageBuildSeconds), num(m.ImageStorageGiBHours),
	}
}

const exportSnapshotSetScopeSQL = "SELECT set_config('app.tenant_id', $1, true), set_config('app.user_id', $2, true), set_config('app.platform_scope', $3, true)"

type exportSnapshotTx struct {
	mu     sync.Mutex
	tx     pgx.Tx
	q      *sqlc.Queries
	closed bool
}

func openExportSnapshotTx(ctx context.Context, st Store, scope store.Scope) (*exportSnapshotTx, error) {
	concrete, ok := st.(*store.Store)
	if !ok || concrete == nil || concrete.Pool() == nil {
		return nil, nil
	}
	tx, err := concrete.Pool().BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("begin export snapshot tx: %w", err)
	}
	platformArg := ""
	if scope.Platform {
		platformArg = "on"
	}
	if _, err := tx.Exec(ctx, exportSnapshotSetScopeSQL, scope.TenantID, scope.UserID, platformArg); err != nil {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = tx.Rollback(rbCtx)
		cancel()
		return nil, fmt.Errorf("set export snapshot scope: %w", err)
	}
	return &exportSnapshotTx{tx: tx, q: sqlc.New(tx)}, nil
}

func (e *exportSnapshotTx) queries() *sqlc.Queries {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.q
}

func (e *exportSnapshotTx) Close(ctx context.Context) {
	if e == nil {
		return
	}
	e.mu.Lock()
	if e.closed || e.tx == nil {
		e.mu.Unlock()
		return
	}
	e.closed = true
	tx := e.tx
	e.tx = nil
	e.q = nil
	e.mu.Unlock()
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	rbCtx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
	defer cancel()
	_ = tx.Rollback(rbCtx)
}

type PreparedUsageCSVExport struct {
	GroupBy   string
	From, To  time.Time
	TZ        string
	Totals    UsageMetrics
	TotalRows int64

	readScope        store.Scope
	tenantID         string
	since, until     time.Time
	projectID        string
	projects         []string
	firstChunk       []UsageReportRow
	hasMore          bool
	nextAfterRunning float64
	nextAfterKey     string
	chunkSize        int
	snap             *exportSnapshotTx
}

func (p *PreparedUsageCSVExport) Close() {
	if p == nil {
		return
	}
	p.snap.Close(context.Background())
}

func (s *UsageService) PrepareExportCSV(ctx context.Context, in UsageReportInput, now time.Time) (*PreparedUsageCSVExport, error) {
	if !usageGroups[in.GroupBy] {
		return nil, invalidArgument("group_by", errors.New("group_by must be project, member, instance, target, instance_class, target_scope or custom_image"))
	}
	win, err := newReportWindow(in.From, in.To, in.TZ, now)
	if err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	projects, err := s.resolveReportProjects(ctx, readScope, sc.TenantID, in.ProjectID, p)
	if err != nil {
		return nil, fmt.Errorf("usage report: %w", err)
	}

	snap, err := openExportSnapshotTx(ctx, s.store, readScope)
	if err != nil {
		return nil, fmt.Errorf("usage report: %w", err)
	}
	keepSnap := false
	defer func() {
		if !keepSnap {
			snap.Close(ctx)
		}
	}()

	chunkSize := usageCSVExportChunkSize
	pageParams := sqlc.UsageReportPageParams{
		GroupBy:    in.GroupBy,
		TenantID:   sc.TenantID,
		Since:      ts(win.Since.UTC()),
		Until:      ts(win.Until.UTC()),
		ProjectID:  optText(in.ProjectID),
		ProjectIds: projects,
		PageLimit:  pgtype.Int8{Int64: int64(chunkSize + 1), Valid: true},
	}
	var pageRows []sqlc.UsageReportPageRow
	if snap != nil {
		pageRows, err = snap.queries().UsageReportPage(ctx, pageParams)
	} else {
		err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			var qerr error
			pageRows, qerr = q.UsageReportPage(ctx, pageParams)
			return qerr
		})
	}
	if err != nil {
		return nil, fmt.Errorf("usage report: %w", err)
	}

	prep := &PreparedUsageCSVExport{
		GroupBy:   in.GroupBy,
		From:      win.From,
		To:        win.To,
		TZ:        win.Loc.String(),
		readScope: readScope,
		tenantID:  sc.TenantID,
		since:     win.Since.UTC(),
		until:     win.Until.UTC(),
		projectID: in.ProjectID,
		projects:  projects,
		chunkSize: chunkSize,
	}
	if len(pageRows) > 0 {
		if math.IsNaN(pageRows[0].TotalInstanceRunningSeconds) {
			snap.Close(ctx)
			fallbackIn := in
			fallbackIn.PageSize = 0
			fallbackIn.PageToken = ""
			fallback, err := s.reportFallbackNaN(ctx, readScope, sc.TenantID, fallbackIn, win, projects)
			if err != nil {
				return nil, err
			}
			prep.Totals = fallback.Totals
			prep.TotalRows = int64(len(fallback.Items))
			prep.firstChunk = fallback.Items
		} else {
			prep.Totals = usageTotalsFromPageRow(pageRows[0])
			prep.TotalRows = pageRows[0].TotalGroups
			if pageRows[0].HasItem {
				prep.hasMore = len(pageRows) > chunkSize
				limit := min(len(pageRows), chunkSize)
				prep.firstChunk = make([]UsageReportRow, limit)
				for i := range limit {
					prep.firstChunk[i] = usageRowFromPageRow(pageRows[i])
				}
				if prep.hasMore {
					last := prep.firstChunk[limit-1]
					prep.nextAfterRunning = last.Metrics.InstanceRunningSeconds
					prep.nextAfterKey = last.Key
				}
				if snap != nil {
					err = attachUsageLabelsWithQueries(ctx, snap.queries(), sc.TenantID, in.GroupBy, prep.firstChunk)
				} else {
					err = s.attachUsageLabels(ctx, readScope, sc.TenantID, in.GroupBy, prep.firstChunk)
				}
				if err != nil {
					return nil, fmt.Errorf("usage report: %w", err)
				}
			}
		}
	}
	if !prep.hasMore {
		snap.Close(ctx)
	}

	if s.audit != nil {
		if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
			return s.audit.Record(ctx, q, audit.Entry{
				Action: "exportUsageReport", ResourceType: "tenant", ResourceID: sc.TenantID,
				Params: map[string]any{
					"group_by": prep.GroupBy, "from": prep.From.Format(time.DateOnly), "to": prep.To.Format(time.DateOnly),
					"tz": prep.TZ, "project_id": in.ProjectID, "rows": prep.TotalRows,
				},
			})
		}); err != nil {
			return nil, fmt.Errorf("audit usage export: %w", err)
		}
	}
	if prep.hasMore && snap != nil {
		prep.snap = snap
		keepSnap = true
	}
	return prep, nil
}

func flushCSVStream(cw *csv.Writer, bw *bufio.Writer, raw io.Writer) error {
	cw.Flush()
	if err := cw.Error(); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if flusher, ok := raw.(interface{ FlushError() error }); ok {
		return flusher.FlushError()
	}
	return nil
}

func (s *UsageService) WritePreparedExportCSV(ctx context.Context, prep *PreparedUsageCSVExport, w io.Writer) error {
	if prep == nil {
		return errors.New("usage csv export not prepared")
	}
	defer prep.snap.Close(ctx)
	bw := bufio.NewWriterSize(w, exportStreamBufferBytes)
	cw := csv.NewWriter(bw)
	if err := cw.Write(usageCSVHeader(prep.GroupBy)); err != nil {
		return fmt.Errorf("write usage csv header: %w", err)
	}
	for _, row := range prep.firstChunk {
		if err := cw.Write(usageCSVRecord(row)); err != nil {
			return fmt.Errorf("write usage csv row: %w", err)
		}
	}
	if err := flushCSVStream(cw, bw, w); err != nil {
		return fmt.Errorf("flush usage csv: %w", err)
	}

	chunkSize := prep.chunkSize
	if chunkSize <= 0 {
		chunkSize = usageCSVExportChunkSize
	}
	hasMore := prep.hasMore
	afterRunning := prep.nextAfterRunning
	afterKey := prep.nextAfterKey
	chunkBuf := make([]UsageReportRow, 0, chunkSize)
	for hasMore {
		if err := ctx.Err(); err != nil {
			return err
		}
		pageParams := sqlc.UsageReportPageParams{
			GroupBy:             prep.GroupBy,
			TenantID:            prep.tenantID,
			Since:               ts(prep.since),
			Until:               ts(prep.until),
			ProjectID:           optText(prep.projectID),
			ProjectIds:          prep.projects,
			AfterKey:            pgtype.Text{String: afterKey, Valid: true},
			AfterRunningSeconds: pgtype.Float8{Float64: afterRunning, Valid: true},
			PageLimit:           pgtype.Int8{Int64: int64(chunkSize + 1), Valid: true},
		}
		var pageRows []sqlc.UsageReportPageRow
		var err error
		if prep.snap != nil {
			q := prep.snap.queries()
			if q == nil {
				return errors.New("usage csv export snapshot closed")
			}
			pageRows, err = q.UsageReportPage(ctx, pageParams)
		} else {
			err = withScopeReadBatch(ctx, s.store, prep.readScope, func(q *sqlc.Queries) error {
				var qerr error
				pageRows, qerr = q.UsageReportPage(ctx, pageParams)
				return qerr
			})
		}
		if err != nil {
			return fmt.Errorf("usage report: %w", err)
		}
		if len(pageRows) == 0 || !pageRows[0].HasItem {
			break
		}
		hasMore = len(pageRows) > chunkSize
		limit := min(len(pageRows), chunkSize)
		chunkBuf = chunkBuf[:0]
		for i := range limit {
			chunkBuf = append(chunkBuf, usageRowFromPageRow(pageRows[i]))
		}
		if prep.snap != nil {
			q := prep.snap.queries()
			if q == nil {
				return errors.New("usage csv export snapshot closed")
			}
			err = attachUsageLabelsWithQueries(ctx, q, prep.tenantID, prep.GroupBy, chunkBuf)
		} else {
			err = s.attachUsageLabels(ctx, prep.readScope, prep.tenantID, prep.GroupBy, chunkBuf)
		}
		if err != nil {
			return fmt.Errorf("usage report: %w", err)
		}
		for _, row := range chunkBuf {
			if err := cw.Write(usageCSVRecord(row)); err != nil {
				return fmt.Errorf("write usage csv row: %w", err)
			}
		}
		if err := flushCSVStream(cw, bw, w); err != nil {
			return fmt.Errorf("flush usage csv: %w", err)
		}
		last := chunkBuf[limit-1]
		afterRunning = last.Metrics.InstanceRunningSeconds
		afterKey = last.Key
	}
	return nil
}

func (s *UsageService) StreamExportCSV(ctx context.Context, in UsageReportInput, now time.Time, w io.Writer) (*UsageReport, error) {
	prep, err := s.PrepareExportCSV(ctx, in, now)
	if err != nil {
		return nil, err
	}
	defer prep.snap.Close(ctx)
	if err := s.WritePreparedExportCSV(ctx, prep, w); err != nil {
		return nil, err
	}
	return &UsageReport{
		GroupBy: prep.GroupBy,
		From:    prep.From,
		To:      prep.To,
		TZ:      prep.TZ,
		Totals:  prep.Totals,
	}, nil
}

func (s *UsageService) ExportCSV(ctx context.Context, in UsageReportInput, now time.Time) ([]byte, *UsageReport, error) {
	r, err := s.Report(ctx, in, now)
	if err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write(usageCSVHeader(r.GroupBy))
	for _, row := range r.Items {
		_ = w.Write(usageCSVRecord(row))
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
