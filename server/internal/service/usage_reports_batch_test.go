package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type usageReportsErrorRow struct{ err error }

func (r usageReportsErrorRow) Scan(_ ...any) error { return r.err }

type usageReportsBaseRows struct{}

func (usageReportsBaseRows) Close()                                       {}
func (usageReportsBaseRows) Err() error                                   { return nil }
func (usageReportsBaseRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (usageReportsBaseRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (usageReportsBaseRows) RawValues() [][]byte                          { return nil }
func (usageReportsBaseRows) Conn() *pgx.Conn                              { return nil }
func (usageReportsBaseRows) TypeMap() *pgtype.Map                         { return nil }
func (usageReportsBaseRows) Values() ([]any, error)                       { return nil, nil }

type usageReportsProjectRow struct{ p sqlc.Project }

func (r usageReportsProjectRow) Scan(dest ...any) error {
	if len(dest) != 16 {
		return fmt.Errorf("GetProject scan dests = %d, want 16", len(dest))
	}
	*dest[0].(*string) = r.p.ID
	*dest[1].(*string) = r.p.TenantID
	*dest[2].(*string) = r.p.Name
	*dest[3].(*string) = r.p.Slug
	*dest[4].(*string) = r.p.Description
	*dest[5].(*string) = r.p.Status
	*dest[6].(*[]byte) = r.p.QuotaOverrides
	*dest[7].(*[]string) = r.p.AllowedInstanceClasses
	*dest[8].(*pgtype.Text) = r.p.CreatedBy
	*dest[9].(*pgtype.Timestamptz) = r.p.CreatedAt
	*dest[10].(*pgtype.Timestamptz) = r.p.UpdatedAt
	*dest[11].(*pgtype.Text) = r.p.DefaultCustomImageID
	*dest[12].(*bool) = r.p.MemberImageChoice
	*dest[13].(*bool) = r.p.StandardImageChoice
	*dest[14].(*string) = r.p.ModelKeyIssuers
	*dest[15].(*[]byte) = r.p.ModelGatewayDefaults
	return nil
}

type usageReportsStringRow struct{ val string }

func (r usageReportsStringRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("string row scan dests = %d, want 1", len(dest))
	}
	*dest[0].(*string) = r.val
	return nil
}

type usageReportsProjectRolesRows struct {
	usageReportsBaseRows
	rows []sqlc.ListMyProjectRolesRow
	idx  int
}

func (r *usageReportsProjectRolesRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *usageReportsProjectRolesRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	*dest[0].(*string) = row.ProjectID
	*dest[1].(*string) = row.Role
	return nil
}

type usageReportsLLMReportRows struct {
	usageReportsBaseRows
	rows []sqlc.LLMUsageReportRow
	idx  int
}

func (r *usageReportsLLMReportRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *usageReportsLLMReportRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	*dest[0].(*string) = row.Key
	*dest[1].(*string) = row.RequestedModel
	*dest[2].(*string) = row.ServedModel
	*dest[3].(*string) = row.CostCurrency
	*dest[4].(*bool) = row.Estimated
	*dest[5].(*bool) = row.Subscription
	*dest[6].(*int64) = row.RequestCount
	*dest[7].(*int64) = row.FailedCount
	*dest[8].(*int64) = row.DeniedCount
	*dest[9].(*int64) = row.AbortedCount
	*dest[10].(*int64) = row.LatencyMs
	*dest[11].(*int64) = row.UsageReportedCount
	*dest[12].(*int64) = row.InputTokens
	*dest[13].(*int64) = row.OutputTokens
	*dest[14].(*int64) = row.CacheReadTokens
	*dest[15].(*int64) = row.CacheWriteTokens
	*dest[16].(*int64) = row.CacheWrite1hTokens
	*dest[17].(*int64) = row.ReasoningTokens
	*dest[18].(*int64) = row.WebSearchRequests
	*dest[19].(*string) = row.CostAmount
	*dest[20].(*int64) = row.AttemptCount
	return nil
}

type usageReportsUsagePageRows struct {
	usageReportsBaseRows
	rows []sqlc.UsageReportPageRow
	idx  int
}

func (r *usageReportsUsagePageRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *usageReportsUsagePageRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	*dest[0].(*bool) = row.HasItem
	*dest[1].(*string) = row.Key
	*dest[2].(*float64) = row.InstanceRunningSeconds
	*dest[3].(*float64) = row.VcpuSeconds
	*dest[4].(*float64) = row.MemoryGibSeconds
	*dest[5].(*float64) = row.StorageGibHours
	*dest[6].(*float64) = row.WakeCount
	*dest[7].(*float64) = row.SnapshotStorageGibHours
	*dest[8].(*float64) = row.ImageBuildSeconds
	*dest[9].(*float64) = row.ImageStorageGibHours
	*dest[10].(*float64) = row.TotalInstanceRunningSeconds
	*dest[11].(*float64) = row.TotalVcpuSeconds
	*dest[12].(*float64) = row.TotalMemoryGibSeconds
	*dest[13].(*float64) = row.TotalStorageGibHours
	*dest[14].(*float64) = row.TotalWakeCount
	*dest[15].(*float64) = row.TotalSnapshotStorageGibHours
	*dest[16].(*float64) = row.TotalImageBuildSeconds
	*dest[17].(*float64) = row.TotalImageStorageGibHours
	*dest[18].(*int64) = row.TotalGroups
	return nil
}

type usageReportsLLMExportPageRows struct {
	usageReportsBaseRows
	rows []sqlc.LLMUsageReportExportPageRow
	idx  int
}

func (r *usageReportsLLMExportPageRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *usageReportsLLMExportPageRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	*dest[0].(*bool) = row.HasItem
	*dest[1].(*string) = row.Key
	*dest[2].(*string) = row.RequestedModel
	*dest[3].(*string) = row.ServedModel
	*dest[4].(*int64) = row.RequestCount
	*dest[5].(*int64) = row.FailedCount
	*dest[6].(*int64) = row.DeniedCount
	*dest[7].(*int64) = row.AbortedCount
	*dest[8].(*int64) = row.LatencyMs
	*dest[9].(*int64) = row.UsageReportedCount
	*dest[10].(*int64) = row.InputTokens
	*dest[11].(*int64) = row.OutputTokens
	*dest[12].(*int64) = row.CacheReadTokens
	*dest[13].(*int64) = row.CacheWriteTokens
	*dest[14].(*int64) = row.CacheWrite1hTokens
	*dest[15].(*int64) = row.ReasoningTokens
	*dest[16].(*int64) = row.WebSearchRequests
	*dest[17].(*int64) = row.AttemptCount
	*dest[18].(*int64) = row.SubscriptionRequestCount
	*dest[19].(*int64) = row.UnpricedRequestCount
	*dest[20].(*[]byte) = row.EstimatedCosts
	*dest[21].(*int64) = row.TotalGroups
	*dest[22].(*[]string) = row.Currencies
	return nil
}

func emulateUsageReportPage(raw []sqlc.UsageReportRow, skipPage bool, afterKey pgtype.Text, afterRunning pgtype.Float8, pageLimit pgtype.Int8) []sqlc.UsageReportPageRow {
	if len(raw) == 0 {
		return nil
	}
	byKey := make(map[string]int, len(raw))
	grouped := make([]UsageReportRow, 0, len(raw))
	var totals UsageMetrics
	for _, r := range raw {
		idx, ok := byKey[r.Key]
		if !ok {
			idx = len(grouped)
			byKey[r.Key] = idx
			grouped = append(grouped, UsageReportRow{Key: r.Key})
		}
		grouped[idx].Metrics.add(r.Metric, r.Total)
		totals.add(r.Metric, r.Total)
	}
	sort.SliceStable(grouped, func(i, j int) bool {
		a, b := grouped[i], grouped[j]
		aNaN, bNaN := math.IsNaN(a.Metrics.InstanceRunningSeconds), math.IsNaN(b.Metrics.InstanceRunningSeconds)
		if aNaN != bNaN {
			return aNaN
		}
		if !aNaN && a.Metrics.InstanceRunningSeconds != b.Metrics.InstanceRunningSeconds {
			return a.Metrics.InstanceRunningSeconds > b.Metrics.InstanceRunningSeconds
		}
		return a.Key < b.Key
	})
	totalGroups := int64(len(grouped))
	makeRow := func(hasItem bool, item UsageReportRow) sqlc.UsageReportPageRow {
		return sqlc.UsageReportPageRow{
			HasItem:                      hasItem,
			Key:                          item.Key,
			InstanceRunningSeconds:       item.Metrics.InstanceRunningSeconds,
			VcpuSeconds:                  item.Metrics.VCPUSeconds,
			MemoryGibSeconds:             item.Metrics.MemoryGiBSeconds,
			StorageGibHours:              item.Metrics.StorageGiBHours,
			WakeCount:                    item.Metrics.WakeCount,
			SnapshotStorageGibHours:      item.Metrics.SnapshotStorageGiBHours,
			ImageBuildSeconds:            item.Metrics.ImageBuildSeconds,
			ImageStorageGibHours:         item.Metrics.ImageStorageGiBHours,
			TotalInstanceRunningSeconds:  totals.InstanceRunningSeconds,
			TotalVcpuSeconds:             totals.VCPUSeconds,
			TotalMemoryGibSeconds:        totals.MemoryGiBSeconds,
			TotalStorageGibHours:         totals.StorageGiBHours,
			TotalWakeCount:               totals.WakeCount,
			TotalSnapshotStorageGibHours: totals.SnapshotStorageGiBHours,
			TotalImageBuildSeconds:       totals.ImageBuildSeconds,
			TotalImageStorageGibHours:    totals.ImageStorageGiBHours,
			TotalGroups:                  totalGroups,
		}
	}
	if skipPage {
		return []sqlc.UsageReportPageRow{makeRow(false, UsageReportRow{})}
	}
	var filtered []UsageReportRow
	for _, g := range grouped {
		if afterKey.Valid {
			if !(g.Metrics.InstanceRunningSeconds < afterRunning.Float64 ||
				(g.Metrics.InstanceRunningSeconds == afterRunning.Float64 && g.Key > afterKey.String)) {
				continue
			}
		}
		filtered = append(filtered, g)
		if pageLimit.Valid && int64(len(filtered)) >= pageLimit.Int64 {
			break
		}
	}
	if len(filtered) == 0 {
		return []sqlc.UsageReportPageRow{makeRow(false, UsageReportRow{})}
	}
	out := make([]sqlc.UsageReportPageRow, len(filtered))
	for i, g := range filtered {
		out[i] = makeRow(true, g)
	}
	return out
}

func emulateLLMUsageExportPage(groupBy string, raw []sqlc.LLMUsageReportRow, afterKey pgtype.Text, afterReq pgtype.Int8, pageLimit int64) ([]sqlc.LLMUsageReportExportPageRow, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	type agg struct {
		key        string
		reqModel   string
		served     map[string]struct{}
		metrics    LLMUsageMetrics
		subCount   int64
		unpCount   int64
		estAmounts map[string]*big.Rat
	}
	byKey := map[string]*agg{}
	allCurrencies := map[string]struct{}{}
	for _, r := range raw {
		a, ok := byKey[r.Key]
		if !ok {
			a = &agg{
				key:        r.Key,
				served:     map[string]struct{}{},
				estAmounts: map[string]*big.Rat{},
			}
			if groupBy == LLMGroupModel {
				a.reqModel = r.Key
			}
			byKey[r.Key] = a
		}
		if groupBy == LLMGroupModel {
			a.served[r.ServedModel] = struct{}{}
		}
		a.metrics.add(r)
		switch {
		case r.Subscription:
			a.subCount += r.RequestCount
		case !r.Estimated || r.CostCurrency == "":
			a.unpCount += r.RequestCount
		default:
			rat, ok := new(big.Rat).SetString(r.CostAmount)
			if !ok {
				return nil, fmt.Errorf("decode cost amount %q", r.CostAmount)
			}
			if a.estAmounts[r.CostCurrency] == nil {
				a.estAmounts[r.CostCurrency] = new(big.Rat)
			}
			a.estAmounts[r.CostCurrency].Add(a.estAmounts[r.CostCurrency], rat)
			allCurrencies[r.CostCurrency] = struct{}{}
		}
	}
	currencies := make([]string, 0, len(allCurrencies))
	for c := range allCurrencies {
		currencies = append(currencies, c)
	}
	slices.Sort(currencies)

	groups := make([]*agg, 0, len(byKey))
	for _, a := range byKey {
		groups = append(groups, a)
	}
	sort.SliceStable(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		if groupBy == LLMGroupDay {
			return a.key < b.key
		}
		if a.metrics.RequestCount != b.metrics.RequestCount {
			return a.metrics.RequestCount > b.metrics.RequestCount
		}
		return a.key < b.key
	})
	totalGroups := int64(len(groups))
	var filtered []*agg
	for _, a := range groups {
		if afterKey.Valid {
			if groupBy == LLMGroupDay {
				if a.key <= afterKey.String {
					continue
				}
			} else if a.metrics.RequestCount > afterReq.Int64 || (a.metrics.RequestCount == afterReq.Int64 && a.key <= afterKey.String) {
				continue
			}
		}
		filtered = append(filtered, a)
		if int64(len(filtered)) >= pageLimit {
			break
		}
	}
	if len(filtered) == 0 {
		return []sqlc.LLMUsageReportExportPageRow{{
			HasItem:     false,
			TotalGroups: totalGroups,
			Currencies:  currencies,
		}}, nil
	}
	out := make([]sqlc.LLMUsageReportExportPageRow, len(filtered))
	for i, a := range filtered {
		served := ""
		if groupBy == LLMGroupModel && len(a.served) == 1 {
			for s := range a.served {
				served = s
			}
		}
		estMap := make(map[string]string, len(a.estAmounts))
		for cur, rat := range a.estAmounts {
			estMap[cur] = rat.FloatString(20)
		}
		estJSON, _ := json.Marshal(estMap)
		out[i] = sqlc.LLMUsageReportExportPageRow{
			HasItem:                  true,
			Key:                      a.key,
			RequestedModel:           a.reqModel,
			ServedModel:              served,
			RequestCount:             a.metrics.RequestCount,
			FailedCount:              a.metrics.FailedCount,
			DeniedCount:              a.metrics.DeniedCount,
			AbortedCount:             a.metrics.AbortedCount,
			LatencyMs:                a.metrics.LatencyMS,
			UsageReportedCount:       a.metrics.UsageReportedCount,
			InputTokens:              a.metrics.InputTokens,
			OutputTokens:             a.metrics.OutputTokens,
			CacheReadTokens:          a.metrics.CacheReadTokens,
			CacheWriteTokens:         a.metrics.CacheWriteTokens,
			CacheWrite1hTokens:       a.metrics.CacheWrite1hTokens,
			ReasoningTokens:          a.metrics.ReasoningTokens,
			WebSearchRequests:        a.metrics.WebSearchRequests,
			AttemptCount:             a.metrics.AttemptCount,
			SubscriptionRequestCount: a.subCount,
			UnpricedRequestCount:     a.unpCount,
			EstimatedCosts:           estJSON,
			TotalGroups:              totalGroups,
			Currencies:               currencies,
		}
	}
	return out, nil
}

type usageReportsUsageRows struct {
	usageReportsBaseRows
	rows []sqlc.UsageReportRow
	idx  int
}

func (r *usageReportsUsageRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *usageReportsUsageRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	*dest[0].(*string) = row.Key
	*dest[1].(*string) = row.Metric
	*dest[2].(*float64) = row.Total
	return nil
}

type usageReportsIDNameRows struct {
	usageReportsBaseRows
	rows [][2]string
	idx  int
}

func (r *usageReportsIDNameRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *usageReportsIDNameRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	*dest[0].(*string) = row[0]
	*dest[1].(*string) = row[1]
	return nil
}

type usageReportsTripletRows struct {
	usageReportsBaseRows
	rows [][3]string
	idx  int
}

func (r *usageReportsTripletRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *usageReportsTripletRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	*dest[0].(*string) = row[0]
	*dest[1].(*string) = row[1]
	*dest[2].(*string) = row[2]
	return nil
}

type recordedLLMReportCall struct {
	groupBy    string
	tenantID   string
	projectID  pgtype.Text
	projectIDs []string
	userID     pgtype.Text
}

type recordedUsageReportCall struct {
	groupBy    string
	tenantID   string
	projectID  pgtype.Text
	projectIDs []string
}

type usageReportsFakeDB struct {
	mu sync.Mutex

	projects         map[string]sqlc.Project
	projectRoles     map[string]string
	myProjectRoles   []sqlc.ListMyProjectRolesRow
	llmMainRows      []sqlc.LLMUsageReportRow
	llmHourlyRows    []sqlc.LLMUsageReportRow
	usageRows        []sqlc.UsageReportRow
	projectLabels    [][2]string
	instanceLabels   [][2]string
	targetLabels     [][2]string
	providerLabels   [][2]string
	memberLabels     [][3]string
	routeGroupLabels [][3]string

	getProjectErr           error
	getProjectMemberRoleErr error
	listMyProjectRolesErr   error
	llmMainErr              error
	llmHourlyErr            error
	usageReportErr          error
	labelsErr               error

	queries          atomic.Int64
	queryLog         []string
	llmReportCalls   []recordedLLMReportCall
	usageReportCalls []recordedUsageReportCall
	labelIDsCalls    [][]string
}

func (db *usageReportsFakeDB) record(name string) {
	db.mu.Lock()
	db.queryLog = append(db.queryLog, name)
	db.mu.Unlock()
}

func (db *usageReportsFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	db.queries.Add(1)
	return pgconn.CommandTag{}, errors.New("unexpected Exec in read-only usage report test")
}

func (db *usageReportsFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return usageReportsErrorRow{err: err}
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: GetProject :one"):
		db.record("GetProject")
		if db.getProjectErr != nil {
			return usageReportsErrorRow{err: db.getProjectErr}
		}
		id := args[1].(string)
		p, ok := db.projects[id]
		if !ok {
			return usageReportsErrorRow{err: pgx.ErrNoRows}
		}
		return usageReportsProjectRow{p: p}
	case strings.Contains(query, "-- name: GetProjectMemberRole :one"):
		db.record("GetProjectMemberRole")
		if db.getProjectMemberRoleErr != nil {
			return usageReportsErrorRow{err: db.getProjectMemberRoleErr}
		}
		id := args[1].(string)
		role, ok := db.projectRoles[id]
		if !ok {
			return usageReportsErrorRow{err: pgx.ErrNoRows}
		}
		return usageReportsStringRow{val: role}
	default:
		return usageReportsErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

func (db *usageReportsFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: ListMyProjectRoles :many"):
		db.record("ListMyProjectRoles")
		if db.listMyProjectRolesErr != nil {
			return nil, db.listMyProjectRolesErr
		}
		return &usageReportsProjectRolesRows{rows: db.myProjectRoles}, nil
	case strings.Contains(query, "-- name: LLMUsageReport :many"):
		groupBy := args[0].(string)
		var projectIDs []string
		if raw, ok := args[6].([]string); ok && raw != nil {
			projectIDs = append([]string(nil), raw...)
		}

		db.mu.Lock()
		db.queryLog = append(db.queryLog, "LLMUsageReport:"+groupBy)
		db.llmReportCalls = append(db.llmReportCalls, recordedLLMReportCall{
			groupBy:    groupBy,
			tenantID:   args[2].(string),
			projectID:  args[5].(pgtype.Text),
			projectIDs: projectIDs,
			userID:     args[7].(pgtype.Text),
		})
		db.mu.Unlock()

		if groupBy == LLMGroupHour {
			if db.llmHourlyErr != nil {
				return nil, db.llmHourlyErr
			}
			return &usageReportsLLMReportRows{rows: db.llmHourlyRows}, nil
		}
		if db.llmMainErr != nil {
			return nil, db.llmMainErr
		}
		return &usageReportsLLMReportRows{rows: db.llmMainRows}, nil
	case strings.Contains(query, "-- name: UsageReportPage :many"):
		groupBy := args[0].(string)
		var projectIDs []string
		if raw, ok := args[5].([]string); ok && raw != nil {
			projectIDs = append([]string(nil), raw...)
		}
		skipPage := args[6].(bool)
		afterKey := args[7].(pgtype.Text)
		afterRunning := args[8].(pgtype.Float8)
		pageLimit := args[9].(pgtype.Int8)

		db.mu.Lock()
		db.queryLog = append(db.queryLog, "UsageReport:"+groupBy)
		db.usageReportCalls = append(db.usageReportCalls, recordedUsageReportCall{
			groupBy:    groupBy,
			tenantID:   args[1].(string),
			projectID:  args[4].(pgtype.Text),
			projectIDs: projectIDs,
		})
		db.mu.Unlock()

		if db.usageReportErr != nil {
			return nil, db.usageReportErr
		}
		return &usageReportsUsagePageRows{rows: emulateUsageReportPage(db.usageRows, skipPage, afterKey, afterRunning, pageLimit)}, nil
	case strings.Contains(query, "-- name: LLMUsageReportExportPage :many"):
		groupBy := args[0].(string)
		var projectIDs []string
		if raw, ok := args[6].([]string); ok && raw != nil {
			projectIDs = append([]string(nil), raw...)
		}
		afterKey := args[8].(pgtype.Text)
		afterReq := args[9].(pgtype.Int8)
		pageLimit := args[10].(int64)

		db.mu.Lock()
		db.queryLog = append(db.queryLog, "LLMUsageReportExportPage:"+groupBy)
		db.llmReportCalls = append(db.llmReportCalls, recordedLLMReportCall{
			groupBy:    groupBy,
			tenantID:   args[2].(string),
			projectID:  args[5].(pgtype.Text),
			projectIDs: projectIDs,
			userID:     args[7].(pgtype.Text),
		})
		db.mu.Unlock()

		if db.llmMainErr != nil {
			return nil, db.llmMainErr
		}
		rows, err := emulateLLMUsageExportPage(groupBy, db.llmMainRows, afterKey, afterReq, pageLimit)
		if err != nil {
			return nil, err
		}
		return &usageReportsLLMExportPageRows{rows: rows}, nil
	case strings.Contains(query, "-- name: UsageReport :many"):
		groupBy := args[0].(string)
		var projectIDs []string
		if raw, ok := args[5].([]string); ok && raw != nil {
			projectIDs = append([]string(nil), raw...)
		}

		db.mu.Lock()
		db.queryLog = append(db.queryLog, "UsageReport:"+groupBy)
		db.usageReportCalls = append(db.usageReportCalls, recordedUsageReportCall{
			groupBy:    groupBy,
			tenantID:   args[1].(string),
			projectID:  args[4].(pgtype.Text),
			projectIDs: projectIDs,
		})
		db.mu.Unlock()

		if db.usageReportErr != nil {
			return nil, db.usageReportErr
		}
		return &usageReportsUsageRows{rows: db.usageRows}, nil
	case strings.Contains(query, "-- name: LLMUsageProviderLabels :many"):
		db.recordLabels("LLMUsageProviderLabels", args[1].([]string))
		if db.labelsErr != nil {
			return nil, db.labelsErr
		}
		return &usageReportsIDNameRows{rows: db.providerLabels}, nil
	case strings.Contains(query, "-- name: LLMUsageRouteGroupLabels :many"):
		db.recordLabels("LLMUsageRouteGroupLabels", args[1].([]string))
		if db.labelsErr != nil {
			return nil, db.labelsErr
		}
		return &usageReportsTripletRows{rows: db.routeGroupLabels}, nil
	case strings.Contains(query, "-- name: UsageProjectLabels :many"):
		db.recordLabels("UsageProjectLabels", args[1].([]string))
		if db.labelsErr != nil {
			return nil, db.labelsErr
		}
		return &usageReportsIDNameRows{rows: db.projectLabels}, nil
	case strings.Contains(query, "-- name: UsageInstanceLabels :many"):
		db.recordLabels("UsageInstanceLabels", args[1].([]string))
		if db.labelsErr != nil {
			return nil, db.labelsErr
		}
		return &usageReportsIDNameRows{rows: db.instanceLabels}, nil
	case strings.Contains(query, "-- name: UsageTargetLabels :many"):
		db.recordLabels("UsageTargetLabels", args[1].([]string))
		if db.labelsErr != nil {
			return nil, db.labelsErr
		}
		return &usageReportsIDNameRows{rows: db.targetLabels}, nil
	case strings.Contains(query, "-- name: UsageMemberLabels :many"):
		db.recordLabels("UsageMemberLabels", args[1].([]string))
		if db.labelsErr != nil {
			return nil, db.labelsErr
		}
		return &usageReportsTripletRows{rows: db.memberLabels}, nil
	default:
		return nil, fmt.Errorf("unexpected Query: %s", query)
	}
}

func (db *usageReportsFakeDB) recordLabels(name string, ids []string) {
	db.mu.Lock()
	db.queryLog = append(db.queryLog, name)
	db.labelIDsCalls = append(db.labelIDsCalls, append([]string(nil), ids...))
	db.mu.Unlock()
}

type usageReportsBaseStore struct {
	db *usageReportsFakeDB

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	txs            atomic.Int64
	rtts           atomic.Int64
}

func (s *usageReportsBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
}

func (s *usageReportsBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *usageReportsBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *usageReportsBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	s.txs.Add(1)

	s.mu.Lock()
	s.withScopeScopes = append(s.withScopeScopes, scope)
	s.mu.Unlock()

	s.addRTT(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *usageReportsBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	s.txs.Add(1)

	s.mu.Lock()
	s.withScopeScopes = append(s.withScopeScopes, scope)
	s.mu.Unlock()

	return fn(sqlc.New(s.db), nil)
}

type usageReportsFallbackStore struct {
	usageReportsBaseStore
}

type usageReportsBatchStore struct {
	usageReportsBaseStore
}

func (s *usageReportsBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	return storetest.RunReadBatch(s.db, func(_ []storetest.CapturedQuery) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		s.batchCalls.Add(1)
		s.txs.Add(1)

		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()

		s.addRTT(1)
		return nil
	}, steps...)
}

type usageReportsStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *usageReportsFakeDB) (Store, *usageReportsBaseStore)
}

func usageReportsStoreModes() []usageReportsStoreMode {
	return []usageReportsStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *usageReportsFakeDB) (Store, *usageReportsBaseStore) {
				st := &usageReportsBatchStore{usageReportsBaseStore: usageReportsBaseStore{db: db}}
				return st, &st.usageReportsBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *usageReportsFakeDB) (Store, *usageReportsBaseStore) {
				st := &usageReportsFallbackStore{usageReportsBaseStore: usageReportsBaseStore{db: db}}
				return st, &st.usageReportsBaseStore
			},
		},
	}
}

func usageReportsCtx(tenantID, userID, role string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Slug:       "acme",
		Status:     "active",
		Role:       role,
		SuperAdmin: superAdmin,
	})
}

func sampleLLMMainRows(groupBy string) []sqlc.LLMUsageReportRow {
	switch groupBy {
	case LLMGroupDay:
		return []sqlc.LLMUsageReportRow{
			{
				Key: "2026-10-20", CostCurrency: "USD", Estimated: true, CostAmount: "1.25",
				RequestCount: 5, InputTokens: 1000, OutputTokens: 400, AttemptCount: 5,
			},
		}
	case LLMGroupModel:
		return []sqlc.LLMUsageReportRow{
			{
				Key: "gpt-5", RequestedModel: "gpt-5", ServedModel: "gpt-5-2026",
				CostCurrency: "USD", Estimated: true, CostAmount: "2.50",
				RequestCount: 8, InputTokens: 2000, OutputTokens: 800, AttemptCount: 9,
			},
		}
	case LLMGroupMember:
		return []sqlc.LLMUsageReportRow{
			{Key: "usr_a", CostCurrency: "USD", Estimated: true, CostAmount: "0.75", RequestCount: 3},
			{Key: "usr_b", Subscription: true, RequestCount: 2},
		}
	case LLMGroupProject:
		return []sqlc.LLMUsageReportRow{
			{Key: "prj_a", CostCurrency: "USD", Estimated: true, CostAmount: "3.00", RequestCount: 6},
		}
	case LLMGroupProvider:
		return []sqlc.LLMUsageReportRow{
			{Key: "prv_openai", CostCurrency: "USD", Estimated: true, CostAmount: "4.50", RequestCount: 8},
			{Key: "prv_openai", Subscription: true, RequestCount: 2},
			{Key: "prv_anthropic", CostCurrency: "USD", Estimated: true, CostAmount: "1.50", RequestCount: 4},
		}
	case LLMGroupRouteGroup:
		return []sqlc.LLMUsageReportRow{
			{Key: "rg_fast", CostCurrency: "USD", Estimated: true, CostAmount: "0.90", RequestCount: 7},
		}
	default:
		return nil
	}
}

func sampleLLMHourlyRows() []sqlc.LLMUsageReportRow {
	return []sqlc.LLMUsageReportRow{
		{
			Key: "2026-10-20T09:00:00Z", CostCurrency: "USD", Estimated: true, CostAmount: "0.50",
			RequestCount: 2, InputTokens: 300, OutputTokens: 100, AttemptCount: 2,
		},
		{
			Key: "2026-10-20T10:00:00Z", CostCurrency: "USD", Estimated: true, CostAmount: "0.75",
			RequestCount: 3, InputTokens: 700, OutputTokens: 300, AttemptCount: 3,
		},
	}
}

func newRichUsageReportsDB(groupBy string) *usageReportsFakeDB {
	return &usageReportsFakeDB{
		projects: map[string]sqlc.Project{
			"prj_a": {ID: "prj_a", TenantID: "tnt_1", Name: "Project Alpha"},
			"prj_b": {ID: "prj_b", TenantID: "tnt_1", Name: "Project Beta"},
		},
		projectRoles: map[string]string{
			"prj_a": authz.ProjectAdmin,
			"prj_b": authz.ProjectMember,
		},
		myProjectRoles: []sqlc.ListMyProjectRolesRow{
			{ProjectID: "prj_a", Role: authz.ProjectAdmin},
			{ProjectID: "prj_b", Role: authz.ProjectMember},
		},
		llmMainRows:      sampleLLMMainRows(groupBy),
		llmHourlyRows:    sampleLLMHourlyRows(),
		projectLabels:    [][2]string{{"prj_a", "Project Alpha"}, {"prj_b", "Project Beta"}},
		instanceLabels:   [][2]string{{"inst_1", "Dev Box"}, {"img_1", "Base Image"}},
		targetLabels:     [][2]string{{"tgt_1", "Cluster East"}},
		providerLabels:   [][2]string{{"prv_openai", "OpenAI"}, {"prv_anthropic", "Anthropic"}},
		memberLabels:     [][3]string{{"usr_a", "Alice", "alice@example.com"}, {"usr_b", "", "bob@example.com"}},
		routeGroupLabels: [][3]string{{"rg_fast", "Fast Tier", "gpt-5-mini"}},
	}
}

func TestUsageReportsBatch_LLMMyUsage(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.October, 20, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, time.October, 20, 0, 0, 0, 0, time.UTC)

	t.Run("unfiltered_day_1RTT_zero_auth_queries", func(t *testing.T) {
		t.Parallel()
		var results []*LLMUsageReport
		for _, mode := range usageReportsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newRichUsageReportsDB(LLMGroupDay)
				st, base := mode.make(db)
				svc := NewLLMUsageService(st, nil)

				got, err := svc.MyUsage(usageReportsCtx("tnt_1", "usr_self", authz.Member, false), LLMUsageReportInput{
					GroupBy: LLMGroupProvider,
					From:    day, To: day, TZ: "UTC",
				}, now)
				if err != nil {
					t.Fatalf("MyUsage: %v", err)
				}
				if got.GroupBy != LLMGroupDay {
					t.Fatalf("GroupBy = %q, want %q", got.GroupBy, LLMGroupDay)
				}
				if !reflect.DeepEqual(db.queryLog, []string{"LLMUsageReport:day"}) {
					t.Fatalf("queryLog = %v, want [LLMUsageReport:day]", db.queryLog)
				}
				if len(db.llmReportCalls) != 1 || !db.llmReportCalls[0].userID.Valid || db.llmReportCalls[0].userID.String != "usr_self" {
					t.Fatalf("llmReportCalls = %+v, want UserID=usr_self", db.llmReportCalls)
				}
				if db.llmReportCalls[0].projectIDs != nil || db.llmReportCalls[0].projectID.Valid {
					t.Fatalf("unexpected project filter on unfiltered MyUsage: %+v", db.llmReportCalls[0])
				}
				if mode.usesBatch {
					if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("rtts=%d batch=%d withScope=%d, want 1/1/0", base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_self", ReadOnly: true}
					if !reflect.DeepEqual(base.batchScopes, []store.Scope{wantScope}) || !reflect.DeepEqual(base.batchStepCounts, []int{1}) {
						t.Fatalf("batchScopes=%+v steps=%v", base.batchScopes, base.batchStepCounts)
					}
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch:\nbatch=%+v\nfallback=%+v", results[0], results[1])
		}
	})

	t.Run("unfiltered_hourly_1RTT_repeatable_read", func(t *testing.T) {
		t.Parallel()
		var results []*LLMUsageReport
		for _, mode := range usageReportsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newRichUsageReportsDB(LLMGroupDay)
				st, base := mode.make(db)
				svc := NewLLMUsageService(st, nil)

				got, err := svc.MyUsage(usageReportsCtx("tnt_1", "usr_self", authz.Member, false), LLMUsageReportInput{
					Granularity: LLMGranularityHour,
					From:        day, To: day, TZ: "UTC",
				}, now)
				if err != nil {
					t.Fatalf("MyUsage(hour): %v", err)
				}
				if !reflect.DeepEqual(db.queryLog, []string{"LLMUsageReport:day", "LLMUsageReport:hour"}) {
					t.Fatalf("queryLog = %v", db.queryLog)
				}
				if len(db.llmReportCalls) != 2 {
					t.Fatalf("len(llmReportCalls) = %d, want 2 (%+v)", len(db.llmReportCalls), db.llmReportCalls)
				}
				for i, wantGroup := range []string{LLMGroupDay, LLMGroupHour} {
					call := db.llmReportCalls[i]
					if call.groupBy != wantGroup {
						t.Fatalf("llmReportCalls[%d].groupBy = %q, want %q", i, call.groupBy, wantGroup)
					}
					if !call.userID.Valid || call.userID.String != "usr_self" {
						t.Fatalf("llmReportCalls[%d].userID = %+v, want usr_self", i, call.userID)
					}
					if call.projectIDs != nil || call.projectID.Valid {
						t.Fatalf("unexpected project filter on unfiltered MyUsage(hour) call[%d]: %+v", i, call)
					}
				}
				if len(got.Hourly) != 13 {
					t.Fatalf("len(Hourly) = %d, want 13", len(got.Hourly))
				}
				if mode.usesBatch {
					if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("rtts=%d batch=%d withScope=%d, want 1/1/0", base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_self", ReadOnly: true, RepeatableRead: true}
					if !reflect.DeepEqual(base.batchScopes, []store.Scope{wantScope}) || !reflect.DeepEqual(base.batchStepCounts, []int{2}) {
						t.Fatalf("batchScopes=%+v steps=%v", base.batchScopes, base.batchStepCounts)
					}
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch:\nbatch=%+v\nfallback=%+v", results[0], results[1])
		}
	})

	t.Run("unauthorized_outsider_zero_db_queries", func(t *testing.T) {
		t.Parallel()
		for _, projectID := range []string{"", "prj_a"} {
			for _, mode := range usageReportsStoreModes() {
				db := newRichUsageReportsDB(LLMGroupDay)
				st, base := mode.make(db)
				svc := NewLLMUsageService(st, nil)

				got, err := svc.MyUsage(usageReportsCtx("tnt_1", "usr_out", "", false), LLMUsageReportInput{
					ProjectID: projectID, From: day, To: day, TZ: "UTC",
				}, now)
				if err == nil || got != nil {
					t.Fatalf("expected error for outsider, got (%+v, %v)", got, err)
				}
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeNotFound, err)
				}
				if db.queries.Load() != 0 || base.rtts.Load() != 0 {
					t.Fatalf("expected 0 DB queries/RTTs, got queries=%d rtts=%d", db.queries.Load(), base.rtts.Load())
				}
			}
		}
	})

	t.Run("filtered_projectVisible_runs_before_aggregation", func(t *testing.T) {
		t.Parallel()
		for _, mode := range usageReportsStoreModes() {
			t.Run(mode.name+"/allowed", func(t *testing.T) {
				db := newRichUsageReportsDB(LLMGroupDay)
				st, base := mode.make(db)
				svc := NewLLMUsageService(st, nil)

				got, err := svc.MyUsage(usageReportsCtx("tnt_1", "usr_self", authz.Member, false), LLMUsageReportInput{
					ProjectID: "prj_b", From: day, To: day, TZ: "UTC",
				}, now)
				if err != nil {
					t.Fatalf("MyUsage(filtered): %v", err)
				}
				if got.Totals.RequestCount != 5 {
					t.Fatalf("RequestCount = %d, want 5", got.Totals.RequestCount)
				}
				wantLog := []string{"GetProject", "GetProjectMemberRole", "LLMUsageReport:day"}
				if !reflect.DeepEqual(db.queryLog, wantLog) {
					t.Fatalf("queryLog = %v, want %v", db.queryLog, wantLog)
				}
				if !db.llmReportCalls[0].userID.Valid || db.llmReportCalls[0].userID.String != "usr_self" {
					t.Fatalf("expected UserID=usr_self, got %+v", db.llmReportCalls[0])
				}
				if !db.llmReportCalls[0].projectID.Valid || db.llmReportCalls[0].projectID.String != "prj_b" {
					t.Fatalf("expected ProjectID=prj_b, got %+v", db.llmReportCalls[0])
				}
				if mode.usesBatch {
					if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 1 {
						t.Fatalf("withScope=%d batch=%d, want 1/1", base.withScopeCalls.Load(), base.batchCalls.Load())
					}
					if !base.withScopeScopes[0].ReadOnly {
						t.Fatalf("auth scope must be ReadOnly: %+v", base.withScopeScopes[0])
					}
				}
			})

			t.Run(mode.name+"/denied_zero_aggregation", func(t *testing.T) {
				db := newRichUsageReportsDB(LLMGroupDay)
				db.projectRoles = map[string]string{}
				st, base := mode.make(db)
				svc := NewLLMUsageService(st, nil)

				got, err := svc.MyUsage(usageReportsCtx("tnt_1", "usr_self", authz.Member, false), LLMUsageReportInput{
					ProjectID: "prj_b", From: day, To: day, TZ: "UTC",
				}, now)
				if err == nil || got != nil {
					t.Fatalf("expected error, got (%+v, %v)", got, err)
				}
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeNotFound, err)
				}
				wantLog := []string{"GetProject", "GetProjectMemberRole"}
				if !reflect.DeepEqual(db.queryLog, wantLog) {
					t.Fatalf("queryLog = %v, want %v (must not run aggregation)", db.queryLog, wantLog)
				}
				if base.batchCalls.Load() != 0 {
					t.Fatalf("expected 0 aggregation batches on auth failure, got %d", base.batchCalls.Load())
				}
			})
		}
	})
}

func TestUsageReportsBatch_LLMReport_UnfilteredAdminMatrix(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.October, 20, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, time.October, 20, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name           string
		role           string
		groupBy        string
		granularity    string
		emptyRows      bool
		wantBatchCalls int64
		wantSteps      []int
		wantRepeatable []bool
		wantQueries    []string
		wantLabelIDs   [][]string
		wantFirstLabel string
	}{
		{
			name:           "day_no_hour",
			role:           authz.TenantAdmin,
			groupBy:        LLMGroupDay,
			wantBatchCalls: 1,
			wantSteps:      []int{1},
			wantRepeatable: []bool{false},
			wantQueries:    []string{"LLMUsageReport:day"},
			wantFirstLabel: "2026-10-20",
		},
		{
			name:           "day_with_hour",
			role:           authz.TenantAdmin,
			groupBy:        LLMGroupDay,
			granularity:    LLMGranularityHour,
			wantBatchCalls: 1,
			wantSteps:      []int{2},
			wantRepeatable: []bool{true},
			wantQueries:    []string{"LLMUsageReport:day", "LLMUsageReport:hour"},
			wantFirstLabel: "2026-10-20",
		},
		{
			name:           "model_no_hour",
			role:           authz.Auditor,
			groupBy:        LLMGroupModel,
			wantBatchCalls: 1,
			wantSteps:      []int{1},
			wantRepeatable: []bool{false},
			wantQueries:    []string{"LLMUsageReport:model"},
			wantFirstLabel: "gpt-5",
		},
		{
			name:           "model_with_hour",
			role:           authz.TenantAdmin,
			groupBy:        LLMGroupModel,
			granularity:    LLMGranularityHour,
			wantBatchCalls: 1,
			wantSteps:      []int{2},
			wantRepeatable: []bool{true},
			wantQueries:    []string{"LLMUsageReport:model", "LLMUsageReport:hour"},
			wantFirstLabel: "gpt-5",
		},
		{
			name:           "provider_no_hour",
			role:           authz.TenantAdmin,
			groupBy:        LLMGroupProvider,
			wantBatchCalls: 2,
			wantSteps:      []int{1, 1},
			wantRepeatable: []bool{false, false},
			wantQueries:    []string{"LLMUsageReport:provider", "LLMUsageProviderLabels"},
			wantLabelIDs:   [][]string{{"prv_openai", "prv_anthropic"}},
			wantFirstLabel: "OpenAI",
		},
		{
			name:           "provider_no_hour_empty_skips_labels",
			role:           authz.TenantAdmin,
			groupBy:        LLMGroupProvider,
			emptyRows:      true,
			wantBatchCalls: 1,
			wantSteps:      []int{1},
			wantRepeatable: []bool{false},
			wantQueries:    []string{"LLMUsageReport:provider"},
		},
		{
			name:           "provider_with_hour",
			role:           authz.TenantAdmin,
			groupBy:        LLMGroupProvider,
			granularity:    LLMGranularityHour,
			wantBatchCalls: 2,
			wantSteps:      []int{1, 2},
			wantRepeatable: []bool{false, false},
			wantQueries:    []string{"LLMUsageReport:provider", "LLMUsageProviderLabels", "LLMUsageReport:hour"},
			wantLabelIDs:   [][]string{{"prv_openai", "prv_anthropic"}},
			wantFirstLabel: "OpenAI",
		},
		{
			name:           "provider_with_hour_empty_skips_labels",
			role:           authz.TenantAdmin,
			groupBy:        LLMGroupProvider,
			granularity:    LLMGranularityHour,
			emptyRows:      true,
			wantBatchCalls: 2,
			wantSteps:      []int{1, 1},
			wantRepeatable: []bool{false, false},
			wantQueries:    []string{"LLMUsageReport:provider", "LLMUsageReport:hour"},
		},
		{
			name:           "member_with_hour",
			role:           authz.TenantAdmin,
			groupBy:        LLMGroupMember,
			granularity:    LLMGranularityHour,
			wantBatchCalls: 2,
			wantSteps:      []int{1, 2},
			wantRepeatable: []bool{false, false},
			wantQueries:    []string{"LLMUsageReport:member", "UsageMemberLabels", "LLMUsageReport:hour"},
			wantLabelIDs:   [][]string{{"usr_a", "usr_b"}},
			wantFirstLabel: "Alice <alice@example.com>",
		},
		{
			name:           "project_with_hour",
			role:           authz.TenantAdmin,
			groupBy:        LLMGroupProject,
			granularity:    LLMGranularityHour,
			wantBatchCalls: 2,
			wantSteps:      []int{1, 2},
			wantRepeatable: []bool{false, false},
			wantQueries:    []string{"LLMUsageReport:project", "UsageProjectLabels", "LLMUsageReport:hour"},
			wantLabelIDs:   [][]string{{"prj_a"}},
			wantFirstLabel: "Project Alpha",
		},
		{
			name:           "route_group_with_hour",
			role:           authz.TenantAdmin,
			groupBy:        LLMGroupRouteGroup,
			granularity:    LLMGranularityHour,
			wantBatchCalls: 2,
			wantSteps:      []int{1, 2},
			wantRepeatable: []bool{false, false},
			wantQueries:    []string{"LLMUsageReport:route_group", "LLMUsageRouteGroupLabels", "LLMUsageReport:hour"},
			wantLabelIDs:   [][]string{{"rg_fast"}},
			wantFirstLabel: "Fast Tier (gpt-5-mini)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var results []*LLMUsageReport
			for _, mode := range usageReportsStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := newRichUsageReportsDB(tc.groupBy)
					if tc.emptyRows {
						db.llmMainRows = nil
						db.llmHourlyRows = nil
					}
					st, base := mode.make(db)
					svc := NewLLMUsageService(st, nil)

					got, err := svc.Report(usageReportsCtx("tnt_1", "usr_admin", tc.role, false), LLMUsageReportInput{
						GroupBy:     tc.groupBy,
						Granularity: tc.granularity,
						From:        day, To: day, TZ: "UTC",
					}, now)
					if err != nil {
						t.Fatalf("Report: %v", err)
					}
					if !reflect.DeepEqual(db.queryLog, tc.wantQueries) {
						t.Fatalf("queryLog = %v, want %v", db.queryLog, tc.wantQueries)
					}
					if !reflect.DeepEqual(db.labelIDsCalls, tc.wantLabelIDs) {
						t.Fatalf("labelIDsCalls = %v, want %v", db.labelIDsCalls, tc.wantLabelIDs)
					}
					if tc.wantFirstLabel != "" {
						if len(got.Items) == 0 || got.Items[0].Label != tc.wantFirstLabel {
							t.Fatalf("first item = %+v, want label %q", got.Items, tc.wantFirstLabel)
						}
					}
					if mode.usesBatch {
						if base.withScopeCalls.Load() != 0 {
							t.Fatalf("withScopeCalls = %d, want 0 (unfiltered admin needs 0 auth txs)", base.withScopeCalls.Load())
						}
						if base.batchCalls.Load() != tc.wantBatchCalls || base.rtts.Load() != tc.wantBatchCalls {
							t.Fatalf("batchCalls=%d rtts=%d, want %d", base.batchCalls.Load(), base.rtts.Load(), tc.wantBatchCalls)
						}
						if !reflect.DeepEqual(base.batchStepCounts, tc.wantSteps) {
							t.Fatalf("batchStepCounts = %v, want %v", base.batchStepCounts, tc.wantSteps)
						}
						for i, wantRR := range tc.wantRepeatable {
							wantScope := store.Scope{
								TenantID:       "tnt_1",
								UserID:         "usr_admin",
								ReadOnly:       true,
								RepeatableRead: wantRR,
							}
							if base.batchScopes[i] != wantScope {
								t.Fatalf("batchScopes[%d] = %+v, want %+v", i, base.batchScopes[i], wantScope)
							}
						}
					}
					results = append(results, got)
				})
			}
			if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
				t.Fatalf("batch vs fallback mismatch:\nbatch=%+v\nfallback=%+v", results[0], results[1])
			}
		})
	}
}

func TestUsageReportsBatch_LLMReport_ErrorPrecedence(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.October, 20, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, time.October, 20, 0, 0, 0, 0, time.UTC)

	mainErr := errors.New("main llm report query failed")
	labelsErr := errors.New("provider labels query failed")
	hourlyErr := errors.New("hourly llm report query failed")

	badCostMain := func(key string) []sqlc.LLMUsageReportRow {
		return []sqlc.LLMUsageReportRow{
			{Key: key, CostCurrency: "USD", Estimated: true, CostAmount: "not-a-decimal", RequestCount: 1},
		}
	}
	badCostHourly := []sqlc.LLMUsageReportRow{
		{Key: "2026-10-20T09:00:00Z", CostCurrency: "USD", Estimated: true, CostAmount: "bad-hour-cost", RequestCount: 1},
	}

	cases := []struct {
		name        string
		groupBy     string
		granularity string
		setup       func(db *usageReportsFakeDB)
		wantErr     error
		wantSubstr  string
		forbidErrs  []error
		wantNoStage []string
	}{
		{
			name:        "day_hour_main_beats_hourly",
			groupBy:     LLMGroupDay,
			granularity: LLMGranularityHour,
			setup: func(db *usageReportsFakeDB) {
				db.llmMainErr = mainErr
				db.llmHourlyErr = hourlyErr
			},
			wantErr:    mainErr,
			forbidErrs: []error{hourlyErr},
		},
		{
			name:        "day_hour_cost_decode_beats_hourly",
			groupBy:     LLMGroupDay,
			granularity: LLMGranularityHour,
			setup: func(db *usageReportsFakeDB) {
				db.llmMainRows = badCostMain("2026-10-20")
				db.llmHourlyErr = hourlyErr
			},
			wantSubstr: `decode cost amount "not-a-decimal"`,
			forbidErrs: []error{hourlyErr},
		},
		{
			name:        "model_hour_cost_decode_beats_hourly",
			groupBy:     LLMGroupModel,
			granularity: LLMGranularityHour,
			setup: func(db *usageReportsFakeDB) {
				db.llmMainRows = badCostMain("gpt-5")
				db.llmHourlyErr = hourlyErr
			},
			wantSubstr: `decode cost amount "not-a-decimal"`,
			forbidErrs: []error{hourlyErr},
		},
		{
			name:        "day_hour_hourly_sql_error",
			groupBy:     LLMGroupDay,
			granularity: LLMGranularityHour,
			setup: func(db *usageReportsFakeDB) {
				db.llmHourlyErr = hourlyErr
			},
			wantErr: hourlyErr,
		},
		{
			name:        "day_hour_hourly_cost_decode_error",
			groupBy:     LLMGroupDay,
			granularity: LLMGranularityHour,
			setup: func(db *usageReportsFakeDB) {
				db.llmHourlyRows = badCostHourly
			},
			wantSubstr: `decode cost amount "bad-hour-cost"`,
		},
		{
			name:        "provider_hour_main_beats_labels_and_hourly",
			groupBy:     LLMGroupProvider,
			granularity: LLMGranularityHour,
			setup: func(db *usageReportsFakeDB) {
				db.llmMainErr = mainErr
				db.labelsErr = labelsErr
				db.llmHourlyErr = hourlyErr
			},
			wantErr:     mainErr,
			forbidErrs:  []error{labelsErr, hourlyErr},
			wantNoStage: []string{"LLMUsageProviderLabels", "LLMUsageReport:hour"},
		},
		{
			name:        "provider_hour_cost_decode_beats_labels_and_hourly",
			groupBy:     LLMGroupProvider,
			granularity: LLMGranularityHour,
			setup: func(db *usageReportsFakeDB) {
				db.llmMainRows = badCostMain("prv_openai")
				db.labelsErr = labelsErr
				db.llmHourlyErr = hourlyErr
			},
			wantSubstr:  `decode cost amount "not-a-decimal"`,
			forbidErrs:  []error{labelsErr, hourlyErr},
			wantNoStage: []string{"LLMUsageProviderLabels", "LLMUsageReport:hour"},
		},
		{
			name:        "provider_hour_labels_beats_hourly",
			groupBy:     LLMGroupProvider,
			granularity: LLMGranularityHour,
			setup: func(db *usageReportsFakeDB) {
				db.labelsErr = labelsErr
				db.llmHourlyErr = hourlyErr
			},
			wantErr:    labelsErr,
			forbidErrs: []error{hourlyErr},
		},
		{
			name:        "provider_hour_hourly_after_labels_succeeds",
			groupBy:     LLMGroupProvider,
			granularity: LLMGranularityHour,
			setup: func(db *usageReportsFakeDB) {
				db.llmHourlyErr = hourlyErr
			},
			wantErr: hourlyErr,
		},
		{
			name:        "provider_hour_hourly_cost_decode_after_labels",
			groupBy:     LLMGroupProvider,
			granularity: LLMGranularityHour,
			setup: func(db *usageReportsFakeDB) {
				db.llmHourlyRows = badCostHourly
			},
			wantSubstr: `decode cost amount "bad-hour-cost"`,
		},
		{
			name:    "provider_no_hour_labels_error",
			groupBy: LLMGroupProvider,
			setup: func(db *usageReportsFakeDB) {
				db.labelsErr = labelsErr
			},
			wantErr: labelsErr,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var errMsgs []string
			for _, mode := range usageReportsStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := newRichUsageReportsDB(tc.groupBy)
					tc.setup(db)
					st, _ := mode.make(db)
					svc := NewLLMUsageService(st, nil)

					got, err := svc.Report(usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false), LLMUsageReportInput{
						GroupBy: tc.groupBy, Granularity: tc.granularity, From: day, To: day, TZ: "UTC",
					}, now)
					if err == nil || got != nil {
						t.Fatalf("expected error, got (%+v, %v)", got, err)
					}
					if !strings.HasPrefix(err.Error(), "llm usage report: ") {
						t.Fatalf("error %q missing prefix %q", err.Error(), "llm usage report: ")
					}
					if errors.Is(err, storetest.ErrBatchQueued) {
						t.Fatalf("internal batch-queued sentinel leaked: %v", err)
					}
					if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
						t.Fatalf("errors.Is(%v, %v) = false", err, tc.wantErr)
					}
					if tc.wantSubstr != "" && !strings.Contains(err.Error(), tc.wantSubstr) {
						t.Fatalf("error %q does not contain %q", err.Error(), tc.wantSubstr)
					}
					for _, forbidden := range tc.forbidErrs {
						if errors.Is(err, forbidden) {
							t.Fatalf("lower-precedence error %v masked expected error: %v", forbidden, err)
						}
					}
					for _, qname := range tc.wantNoStage {
						if slices.Contains(db.queryLog, qname) {
							t.Fatalf("query %q should not have executed; log=%v", qname, db.queryLog)
						}
					}
					errMsgs = append(errMsgs, err.Error())
				})
			}
			if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
				t.Fatalf("batch vs fallback error string mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
			}
		})
	}
}

func TestUsageReportsBatch_LLMReport_FilteredAndNonAdminAuthFirst(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.October, 20, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, time.October, 20, 0, 0, 0, 0, time.UTC)

	t.Run("filtered_admin_projectExists_missing_zero_aggregation", func(t *testing.T) {
		t.Parallel()
		for _, mode := range usageReportsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newRichUsageReportsDB(LLMGroupDay)
				st, base := mode.make(db)
				svc := NewLLMUsageService(st, nil)

				got, err := svc.Report(usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false), LLMUsageReportInput{
					GroupBy: LLMGroupDay, ProjectID: "prj_missing", From: day, To: day, TZ: "UTC",
				}, now)
				if err == nil || got != nil {
					t.Fatalf("expected not found, got (%+v, %v)", got, err)
				}
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeNotFound, err)
				}
				if !reflect.DeepEqual(db.queryLog, []string{"GetProject"}) {
					t.Fatalf("queryLog = %v, want [GetProject]", db.queryLog)
				}
				if mode.usesBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("batchCalls=%d rtts=%d, want 1/1", base.batchCalls.Load(), base.rtts.Load())
				}
			})
		}
	})

	t.Run("filtered_admin_projectExists_then_aggregation", func(t *testing.T) {
		t.Parallel()
		for _, mode := range usageReportsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newRichUsageReportsDB(LLMGroupDay)
				st, base := mode.make(db)
				svc := NewLLMUsageService(st, nil)

				got, err := svc.Report(usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false), LLMUsageReportInput{
					GroupBy: LLMGroupDay, ProjectID: "prj_a", From: day, To: day, TZ: "UTC",
				}, now)
				if err != nil {
					t.Fatalf("Report: %v", err)
				}
				if got.Totals.RequestCount != 5 {
					t.Fatalf("RequestCount = %d, want 5", got.Totals.RequestCount)
				}
				if !reflect.DeepEqual(db.queryLog, []string{"GetProject", "LLMUsageReport:day"}) {
					t.Fatalf("queryLog = %v, want [GetProject LLMUsageReport:day]", db.queryLog)
				}
				if mode.usesBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("batchCalls=%d rtts=%d, want 2/2", base.batchCalls.Load(), base.rtts.Load())
				}
			})
		}
	})

	t.Run("non_admin_unfiltered_empty_roles_deny_zero_aggregation", func(t *testing.T) {
		t.Parallel()
		for _, mode := range usageReportsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newRichUsageReportsDB(LLMGroupDay)
				db.myProjectRoles = []sqlc.ListMyProjectRolesRow{
					{ProjectID: "prj_b", Role: authz.ProjectMember},
				}
				st, base := mode.make(db)
				svc := NewLLMUsageService(st, nil)

				got, err := svc.Report(usageReportsCtx("tnt_1", "usr_mem", authz.Member, false), LLMUsageReportInput{
					GroupBy: LLMGroupDay, From: day, To: day, TZ: "UTC",
				}, now)
				if err == nil || got != nil {
					t.Fatalf("expected permission denied, got (%+v, %v)", got, err)
				}
				if errs.From(err).Code != errs.CodePermissionDenied {
					t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodePermissionDenied, err)
				}
				if !reflect.DeepEqual(db.queryLog, []string{"ListMyProjectRoles"}) {
					t.Fatalf("queryLog = %v, want [ListMyProjectRoles]", db.queryLog)
				}
				if mode.usesBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("batchCalls=%d rtts=%d, want 1/1", base.batchCalls.Load(), base.rtts.Load())
				}
			})
		}
	})

	t.Run("non_admin_unfiltered_passes_non_nil_project_ids", func(t *testing.T) {
		t.Parallel()
		var results []*LLMUsageReport
		for _, mode := range usageReportsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newRichUsageReportsDB(LLMGroupDay)
				st, base := mode.make(db)
				svc := NewLLMUsageService(st, nil)

				got, err := svc.Report(usageReportsCtx("tnt_1", "usr_mem", authz.Member, false), LLMUsageReportInput{
					GroupBy: LLMGroupDay, Granularity: LLMGranularityHour, From: day, To: day, TZ: "UTC",
				}, now)
				if err != nil {
					t.Fatalf("Report: %v", err)
				}
				wantLog := []string{"ListMyProjectRoles", "LLMUsageReport:day", "LLMUsageReport:hour"}
				if !reflect.DeepEqual(db.queryLog, wantLog) {
					t.Fatalf("queryLog = %v, want %v", db.queryLog, wantLog)
				}
				for i, call := range db.llmReportCalls {
					if call.projectIDs == nil {
						t.Fatalf("call[%d] passed nil ProjectIds for non-admin (opens full tenant scope!)", i)
					}
					if !reflect.DeepEqual(call.projectIDs, []string{"prj_a"}) {
						t.Fatalf("call[%d].projectIDs = %v, want [prj_a]", i, call.projectIDs)
					}
				}
				if mode.usesBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("batchCalls=%d rtts=%d, want 2/2", base.batchCalls.Load(), base.rtts.Load())
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch:\nbatch=%+v\nfallback=%+v", results[0], results[1])
		}
	})

	t.Run("non_admin_filtered_member_project_denied_zero_aggregation", func(t *testing.T) {
		t.Parallel()
		for _, mode := range usageReportsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newRichUsageReportsDB(LLMGroupDay)
				st, base := mode.make(db)
				svc := NewLLMUsageService(st, nil)

				got, err := svc.Report(usageReportsCtx("tnt_1", "usr_mem", authz.Member, false), LLMUsageReportInput{
					GroupBy: LLMGroupDay, ProjectID: "prj_b", From: day, To: day, TZ: "UTC",
				}, now)
				if err == nil || got != nil {
					t.Fatalf("expected permission denied, got (%+v, %v)", got, err)
				}
				if errs.From(err).Code != errs.CodePermissionDenied {
					t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodePermissionDenied, err)
				}
				wantLog := []string{"ListMyProjectRoles", "GetProject", "GetProjectMemberRole"}
				if !reflect.DeepEqual(db.queryLog, wantLog) {
					t.Fatalf("queryLog = %v, want %v", db.queryLog, wantLog)
				}
				if base.batchCalls.Load() != 0 {
					t.Fatalf("expected 0 aggregation batches on auth failure, got %d", base.batchCalls.Load())
				}
			})
		}
	})

	t.Run("non_admin_filtered_admin_project_allowed", func(t *testing.T) {
		t.Parallel()
		for _, mode := range usageReportsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newRichUsageReportsDB(LLMGroupDay)
				st, base := mode.make(db)
				svc := NewLLMUsageService(st, nil)

				got, err := svc.Report(usageReportsCtx("tnt_1", "usr_mem", authz.Member, false), LLMUsageReportInput{
					GroupBy: LLMGroupDay, ProjectID: "prj_a", From: day, To: day, TZ: "UTC",
				}, now)
				if err != nil {
					t.Fatalf("Report: %v", err)
				}
				if got.Totals.RequestCount != 5 {
					t.Fatalf("RequestCount = %d, want 5", got.Totals.RequestCount)
				}
				wantLog := []string{"ListMyProjectRoles", "GetProject", "GetProjectMemberRole", "LLMUsageReport:day"}
				if !reflect.DeepEqual(db.queryLog, wantLog) {
					t.Fatalf("queryLog = %v, want %v", db.queryLog, wantLog)
				}
				if !reflect.DeepEqual(db.llmReportCalls[0].projectIDs, []string{"prj_a"}) {
					t.Fatalf("projectIDs = %v, want [prj_a]", db.llmReportCalls[0].projectIDs)
				}
				if mode.usesBatch {
					if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 1 {
						t.Fatalf("withScope=%d batch=%d, want 1/1", base.withScopeCalls.Load(), base.batchCalls.Load())
					}
					if !base.withScopeScopes[0].ReadOnly {
						t.Fatalf("auth scope must be ReadOnly: %+v", base.withScopeScopes[0])
					}
				}
			})
		}
	})
}

func TestUsageReportsBatch_UsageServiceReport(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.October, 20, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, time.October, 20, 0, 0, 0, 0, time.UTC)

	t.Run("unfiltered_admin_all_groups_parity_and_rtts", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			groupBy        string
			rows           []sqlc.UsageReportRow
			wantBatchCalls int64
			wantQueries    []string
			wantLabelIDs   [][]string
			wantLabel      string
		}{
			{
				groupBy: "instance_class",
				rows: []sqlc.UsageReportRow{
					{Key: "small", Metric: "instance_running_seconds", Total: 120},
					{Key: "small", Metric: "vcpu_seconds", Total: 240},
				},
				wantBatchCalls: 1,
				wantQueries:    []string{"UsageReport:instance_class"},
				wantLabel:      "small",
			},
			{
				groupBy: "target_scope",
				rows: []sqlc.UsageReportRow{
					{Key: "tenant", Metric: "instance_running_seconds", Total: 60},
				},
				wantBatchCalls: 1,
				wantQueries:    []string{"UsageReport:target_scope"},
				wantLabel:      "tenant",
			},
			{
				groupBy: "project",
				rows: []sqlc.UsageReportRow{
					{Key: "prj_a", Metric: "instance_running_seconds", Total: 300},
					{Key: "prj_a", Metric: "vcpu_seconds", Total: 600},
				},
				wantBatchCalls: 2,
				wantQueries:    []string{"UsageReport:project", "UsageProjectLabels"},
				wantLabelIDs:   [][]string{{"prj_a"}},
				wantLabel:      "Project Alpha",
			},
			{
				groupBy:        "project",
				rows:           nil,
				wantBatchCalls: 1,
				wantQueries:    []string{"UsageReport:project"},
			},
			{
				groupBy: "member",
				rows: []sqlc.UsageReportRow{
					{Key: "usr_a", Metric: "instance_running_seconds", Total: 200},
					{Key: "usr_b", Metric: "instance_running_seconds", Total: 100},
					{Key: "usr_a", Metric: "vcpu_seconds", Total: 400},
				},
				wantBatchCalls: 2,
				wantQueries:    []string{"UsageReport:member", "UsageMemberLabels"},
				wantLabelIDs:   [][]string{{"usr_a", "usr_b"}},
				wantLabel:      "Alice <alice@example.com>",
			},
			{
				groupBy: "instance",
				rows: []sqlc.UsageReportRow{
					{Key: "inst_1", Metric: "instance_running_seconds", Total: 90},
				},
				wantBatchCalls: 2,
				wantQueries:    []string{"UsageReport:instance", "UsageInstanceLabels"},
				wantLabelIDs:   [][]string{{"inst_1"}},
				wantLabel:      "Dev Box",
			},
			{
				groupBy: "custom_image",
				rows: []sqlc.UsageReportRow{
					{Key: "img_1", Metric: "image_build_seconds", Total: 45},
				},
				wantBatchCalls: 2,
				wantQueries:    []string{"UsageReport:custom_image", "UsageInstanceLabels"},
				wantLabelIDs:   [][]string{{"img_1"}},
				wantLabel:      "Base Image",
			},
			{
				groupBy: "target",
				rows: []sqlc.UsageReportRow{
					{Key: "tgt_1", Metric: "instance_running_seconds", Total: 150},
				},
				wantBatchCalls: 2,
				wantQueries:    []string{"UsageReport:target", "UsageTargetLabels"},
				wantLabelIDs:   [][]string{{"tgt_1"}},
				wantLabel:      "Cluster East",
			},
		}

		for _, tc := range cases {
			name := tc.groupBy
			if len(tc.rows) == 0 {
				name += "_empty"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var results []*UsageReport
				for _, mode := range usageReportsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newRichUsageReportsDB("")
						db.usageRows = tc.rows
						st, base := mode.make(db)
						svc := NewUsageService(st, nil)

						got, err := svc.Report(usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false), UsageReportInput{
							GroupBy: tc.groupBy, From: day, To: day, TZ: "UTC",
						}, now)
						if err != nil {
							t.Fatalf("UsageService.Report: %v", err)
						}
						if !reflect.DeepEqual(db.queryLog, tc.wantQueries) {
							t.Fatalf("queryLog = %v, want %v", db.queryLog, tc.wantQueries)
						}
						if !reflect.DeepEqual(db.labelIDsCalls, tc.wantLabelIDs) {
							t.Fatalf("labelIDsCalls = %v, want %v", db.labelIDsCalls, tc.wantLabelIDs)
						}
						if tc.wantLabel != "" && (len(got.Items) == 0 || got.Items[0].Label != tc.wantLabel) {
							t.Fatalf("items = %+v, want first label %q", got.Items, tc.wantLabel)
						}
						if mode.usesBatch {
							if base.withScopeCalls.Load() != 0 {
								t.Fatalf("withScopeCalls = %d, want 0", base.withScopeCalls.Load())
							}
							if base.batchCalls.Load() != tc.wantBatchCalls || base.rtts.Load() != tc.wantBatchCalls {
								t.Fatalf("batchCalls=%d rtts=%d, want %d", base.batchCalls.Load(), base.rtts.Load(), tc.wantBatchCalls)
							}
							for i, sc := range base.batchScopes {
								wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}
								if sc != wantScope {
									t.Fatalf("batchScopes[%d] = %+v, want %+v", i, sc, wantScope)
								}
							}
						}
						results = append(results, got)
					})
				}
				if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
					t.Fatalf("batch vs fallback mismatch:\nbatch=%+v\nfallback=%+v", results[0], results[1])
				}
			})
		}
	})

	t.Run("filtered_admin_uses_full_projectVisible_not_GetProject", func(t *testing.T) {
		t.Parallel()
		roleErr := errors.New("project member role lookup failed")

		for _, mode := range usageReportsStoreModes() {
			t.Run(mode.name+"/role_err_stops_before_usage_report", func(t *testing.T) {
				db := newRichUsageReportsDB("")
				db.getProjectMemberRoleErr = roleErr
				db.usageRows = []sqlc.UsageReportRow{{Key: "small", Metric: "instance_running_seconds", Total: 10}}
				st, base := mode.make(db)
				svc := NewUsageService(st, nil)

				got, err := svc.Report(usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false), UsageReportInput{
					GroupBy: "instance_class", ProjectID: "prj_a", From: day, To: day, TZ: "UTC",
				}, now)
				if err == nil || got != nil {
					t.Fatalf("expected error from GetProjectMemberRole, got (%+v, %v)", got, err)
				}
				if !errors.Is(err, roleErr) {
					t.Fatalf("expected errors.Is(err, roleErr), got %v", err)
				}
				wantLog := []string{"GetProject", "GetProjectMemberRole"}
				if !reflect.DeepEqual(db.queryLog, wantLog) {
					t.Fatalf("queryLog = %v, want %v (admin must still call projectVisible)", db.queryLog, wantLog)
				}
				if base.batchCalls.Load() != 0 {
					t.Fatalf("expected 0 aggregation batches when projectVisible fails, got %d", base.batchCalls.Load())
				}
			})

			t.Run(mode.name+"/happy_path_runs_projectVisible_first", func(t *testing.T) {
				db := newRichUsageReportsDB("")
				db.projectRoles = map[string]string{}
				db.usageRows = []sqlc.UsageReportRow{{Key: "small", Metric: "instance_running_seconds", Total: 10}}
				st, base := mode.make(db)
				svc := NewUsageService(st, nil)

				got, err := svc.Report(usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false), UsageReportInput{
					GroupBy: "instance_class", ProjectID: "prj_a", From: day, To: day, TZ: "UTC",
				}, now)
				if err != nil {
					t.Fatalf("Report: %v", err)
				}
				if got.Totals.InstanceRunningSeconds != 10 {
					t.Fatalf("totals = %+v, want 10", got.Totals)
				}
				wantLog := []string{"GetProject", "GetProjectMemberRole", "UsageReport:instance_class"}
				if !reflect.DeepEqual(db.queryLog, wantLog) {
					t.Fatalf("queryLog = %v, want %v", db.queryLog, wantLog)
				}
				if mode.usesBatch {
					if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 1 {
						t.Fatalf("withScope=%d batch=%d, want 1/1", base.withScopeCalls.Load(), base.batchCalls.Load())
					}
					if !base.withScopeScopes[0].ReadOnly {
						t.Fatalf("auth scope must be ReadOnly: %+v", base.withScopeScopes[0])
					}
				}
			})
		}
	})

	t.Run("non_admin_managedProjects_empty_set_deny_before_UsageReport", func(t *testing.T) {
		t.Parallel()
		for _, projectID := range []string{"", "prj_a"} {
			for _, mode := range usageReportsStoreModes() {
				t.Run(fmt.Sprintf("%s/project=%q", mode.name, projectID), func(t *testing.T) {
					db := newRichUsageReportsDB("")
					db.myProjectRoles = []sqlc.ListMyProjectRolesRow{
						{ProjectID: "prj_b", Role: authz.ProjectMember},
					}
					db.usageRows = []sqlc.UsageReportRow{{Key: "prj_a", Metric: "instance_running_seconds", Total: 50}}
					st, _ := mode.make(db)
					svc := NewUsageService(st, nil)

					got, err := svc.Report(usageReportsCtx("tnt_1", "usr_mem", authz.Member, false), UsageReportInput{
						GroupBy: "project", ProjectID: projectID, From: day, To: day, TZ: "UTC",
					}, now)
					if err == nil || got != nil {
						t.Fatalf("expected permission denied, got (%+v, %v)", got, err)
					}
					if errs.From(err).Code != errs.CodePermissionDenied {
						t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodePermissionDenied, err)
					}
					if !reflect.DeepEqual(db.queryLog, []string{"ListMyProjectRoles"}) {
						t.Fatalf("queryLog = %v, want [ListMyProjectRoles]", db.queryLog)
					}
				})
			}
		}
	})

	t.Run("non_admin_managedProjects_passes_non_nil_project_ids", func(t *testing.T) {
		t.Parallel()
		for _, mode := range usageReportsStoreModes() {
			t.Run(mode.name+"/unfiltered", func(t *testing.T) {
				db := newRichUsageReportsDB("")
				db.usageRows = []sqlc.UsageReportRow{{Key: "prj_a", Metric: "instance_running_seconds", Total: 75}}
				st, base := mode.make(db)
				svc := NewUsageService(st, nil)

				got, err := svc.Report(usageReportsCtx("tnt_1", "usr_mem", authz.Member, false), UsageReportInput{
					GroupBy: "project", From: day, To: day, TZ: "UTC",
				}, now)
				if err != nil {
					t.Fatalf("Report: %v", err)
				}
				if len(got.Items) != 1 || got.Items[0].Label != "Project Alpha" {
					t.Fatalf("items = %+v", got.Items)
				}
				wantLog := []string{"ListMyProjectRoles", "UsageReport:project", "UsageProjectLabels"}
				if !reflect.DeepEqual(db.queryLog, wantLog) {
					t.Fatalf("queryLog = %v, want %v", db.queryLog, wantLog)
				}
				if db.usageReportCalls[0].projectIDs == nil || !reflect.DeepEqual(db.usageReportCalls[0].projectIDs, []string{"prj_a"}) {
					t.Fatalf("projectIDs = %#v, want []string{\"prj_a\"}", db.usageReportCalls[0].projectIDs)
				}
				if mode.usesBatch && (base.batchCalls.Load() != 3 || base.rtts.Load() != 3) {
					t.Fatalf("batchCalls=%d rtts=%d, want 3/3", base.batchCalls.Load(), base.rtts.Load())
				}
			})

			t.Run(mode.name+"/filtered_unmanaged_denied_zero_aggregation", func(t *testing.T) {
				db := newRichUsageReportsDB("")
				db.usageRows = []sqlc.UsageReportRow{{Key: "prj_b", Metric: "instance_running_seconds", Total: 75}}
				st, base := mode.make(db)
				svc := NewUsageService(st, nil)

				got, err := svc.Report(usageReportsCtx("tnt_1", "usr_mem", authz.Member, false), UsageReportInput{
					GroupBy: "project", ProjectID: "prj_b", From: day, To: day, TZ: "UTC",
				}, now)
				if err == nil || got != nil {
					t.Fatalf("expected permission denied, got (%+v, %v)", got, err)
				}
				if errs.From(err).Code != errs.CodePermissionDenied {
					t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodePermissionDenied, err)
				}
				wantLog := []string{"ListMyProjectRoles", "GetProject", "GetProjectMemberRole"}
				if !reflect.DeepEqual(db.queryLog, wantLog) {
					t.Fatalf("queryLog = %v, want %v", db.queryLog, wantLog)
				}
				if base.batchCalls.Load() != 0 {
					t.Fatalf("expected 0 aggregation batches, got %d", base.batchCalls.Load())
				}
			})
		}
	})

	t.Run("error_propagation_report_and_labels", func(t *testing.T) {
		t.Parallel()
		reportErr := errors.New("usage report query failed")
		labelsErr := errors.New("usage labels query failed")

		for _, mode := range usageReportsStoreModes() {
			t.Run(mode.name+"/report_err_skips_labels", func(t *testing.T) {
				db := newRichUsageReportsDB("")
				db.usageReportErr = reportErr
				db.labelsErr = labelsErr
				st, _ := mode.make(db)
				svc := NewUsageService(st, nil)

				_, err := svc.Report(usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false), UsageReportInput{
					GroupBy: "project", From: day, To: day, TZ: "UTC",
				}, now)
				if !errors.Is(err, reportErr) || errors.Is(err, labelsErr) {
					t.Fatalf("err = %v, want reportErr only", err)
				}
				if !reflect.DeepEqual(db.queryLog, []string{"UsageReport:project"}) {
					t.Fatalf("queryLog = %v, want [UsageReport:project]", db.queryLog)
				}
			})

			t.Run(mode.name+"/labels_err", func(t *testing.T) {
				db := newRichUsageReportsDB("")
				db.usageRows = []sqlc.UsageReportRow{{Key: "prj_a", Metric: "instance_running_seconds", Total: 10}}
				db.labelsErr = labelsErr
				st, _ := mode.make(db)
				svc := NewUsageService(st, nil)

				_, err := svc.Report(usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false), UsageReportInput{
					GroupBy: "project", From: day, To: day, TZ: "UTC",
				}, now)
				if !errors.Is(err, labelsErr) {
					t.Fatalf("err = %v, want labelsErr", err)
				}
			})
		}
	})
}

func TestUsageReportsBatch_ContextCanceled(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.October, 20, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, time.October, 20, 0, 0, 0, 0, time.UTC)

	for _, mode := range usageReportsStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false))
			cancel()

			db1 := newRichUsageReportsDB(LLMGroupDay)
			st1, base1 := mode.make(db1)
			if got, err := NewLLMUsageService(st1, nil).MyUsage(ctx, LLMUsageReportInput{From: day, To: day, TZ: "UTC"}, now); !errors.Is(err, context.Canceled) || got != nil {
				t.Fatalf("MyUsage canceled = (%+v, %v), want context.Canceled", got, err)
			}
			if db1.queries.Load() != 0 || base1.txs.Load() != 0 {
				t.Fatalf("MyUsage canceled touched DB: queries=%d txs=%d", db1.queries.Load(), base1.txs.Load())
			}

			db2 := newRichUsageReportsDB(LLMGroupProvider)
			st2, base2 := mode.make(db2)
			if got, err := NewLLMUsageService(st2, nil).Report(ctx, LLMUsageReportInput{GroupBy: LLMGroupProvider, Granularity: LLMGranularityHour, From: day, To: day, TZ: "UTC"}, now); !errors.Is(err, context.Canceled) || got != nil {
				t.Fatalf("LLMUsage.Report canceled = (%+v, %v), want context.Canceled", got, err)
			}
			if db2.queries.Load() != 0 || base2.txs.Load() != 0 {
				t.Fatalf("LLMUsage.Report canceled touched DB: queries=%d txs=%d", db2.queries.Load(), base2.txs.Load())
			}

			db3 := newRichUsageReportsDB("")
			st3, base3 := mode.make(db3)
			if got, err := NewUsageService(st3, nil).Report(ctx, UsageReportInput{GroupBy: "project", From: day, To: day, TZ: "UTC"}, now); !errors.Is(err, context.Canceled) || got != nil {
				t.Fatalf("Usage.Report canceled = (%+v, %v), want context.Canceled", got, err)
			}
			if db3.queries.Load() != 0 || base3.txs.Load() != 0 {
				t.Fatalf("Usage.Report canceled touched DB: queries=%d txs=%d", db3.queries.Load(), base3.txs.Load())
			}
		})
	}
}
