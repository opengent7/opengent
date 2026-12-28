package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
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
	"github.com/opengent7/opengent/server/internal/capability/magpiemarket"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errCapReadBatchQueued = errors.New("test: capability read batch query queued")

type capReadCapturedQuery struct {
	kind string
	sql  string
	args []any
}

type capReadCaptureDBTX struct {
	queries []capReadCapturedQuery
}

func (c *capReadCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, capReadCapturedQuery{kind: "exec", sql: sql, args: args})
	return pgconn.CommandTag{}, errCapReadBatchQueued
}

func (c *capReadCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, capReadCapturedQuery{kind: "query", sql: sql, args: args})
	return nil, errCapReadBatchQueued
}

func (c *capReadCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, capReadCapturedQuery{kind: "query_row", sql: sql, args: args})
	return capReadCaptureRow{}
}

type capReadCaptureRow struct{}

func (capReadCaptureRow) Scan(_ ...any) error { return errCapReadBatchQueued }

type capReadReplayDBTX struct {
	ctx      context.Context
	db       sqlc.DBTX
	captured []capReadCapturedQuery
	used     int
}

func (r *capReadReplayDBTX) next(kind, sql string) (capReadCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return capReadCapturedQuery{}, fmt.Errorf("replay consumed more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	if q.kind != kind || q.sql != sql {
		return capReadCapturedQuery{}, fmt.Errorf("replay mismatch at %d: got (%s) want (%s)", r.used-1, kind, q.kind)
	}
	return q, nil
}

func (r *capReadReplayDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if _, err := r.next("exec", sql); err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, sql, args...)
}

func (r *capReadReplayDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if _, err := r.next("query", sql); err != nil {
		return nil, err
	}
	return r.db.Query(ctx, sql, args...)
}

func (r *capReadReplayDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if _, err := r.next("query_row", sql); err != nil {
		return capReadErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, sql, args...)
}

type capReadErrorRow struct{ err error }

func (r capReadErrorRow) Scan(_ ...any) error { return r.err }

type capReadCountingDBTX struct {
	db     sqlc.DBTX
	onCall func()
}

func (c *capReadCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *capReadCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *capReadCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type capReadBaseStore struct {
	db          *capReadFakeDB
	rttDelay    time.Duration
	skipHistory bool

	batchCalls       atomic.Int64
	withScopeCalls   atomic.Int64
	withScopeTxCalls atomic.Int64
	txCalls          atomic.Int64
	rtts             atomic.Int64

	mu     sync.Mutex
	scopes []store.Scope
}

func (s *capReadBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *capReadBaseStore) recordScope(scope store.Scope) {
	if s.skipHistory {
		return
	}
	s.mu.Lock()
	s.scopes = append(s.scopes, scope)
	s.mu.Unlock()
}

func (s *capReadBaseStore) Queries() *sqlc.Queries {
	return sqlc.New(s.db)
}

func (s *capReadBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *capReadBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.txCalls.Add(1)
	s.recordScope(scope)
	s.addRTT(2)
	err := fn(sqlc.New(&capReadCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *capReadBaseStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withScopeTxCalls.Add(1)
	s.txCalls.Add(1)
	s.recordScope(scope)
	s.addRTT(2)
	err := fn(sqlc.New(&capReadCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), nil)
	s.addRTT(1)
	return err
}

type capReadFallbackStore struct {
	capReadBaseStore
}

type capReadBatchStore struct {
	capReadBaseStore
}

func (s *capReadBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	s.txCalls.Add(1)
	s.recordScope(scope)

	capDB := &capReadCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errCapReadBatchQueued) {
			return err
		}
		delta := len(capDB.queries) - before
		if delta > 1 {
			return fmt.Errorf("store.WithScopeReadBatch: step %d queued %d queries (max 1)", i, delta)
		}
		capturedCounts[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	s.addRTT(1)

	repDB := &capReadReplayDBTX{ctx: ctx, db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	if repDB.used != totalQueued {
		return fmt.Errorf("store.WithScopeReadBatch: consumed %d queries on replay, want %d", repDB.used, totalQueued)
	}
	return nil
}

type capReadFakeDB struct {
	projects           map[string]sqlc.Project
	userRoles          map[string]map[string]string
	memberRoleOverride map[string]map[string]string
	skills             []sqlc.Skill
	skillVersions      []sqlc.SkillVersionNumbersRow
	mcps               []sqlc.McpServer
	plugins            []sqlc.AgentPlugin
	pluginVersions     []sqlc.PluginVersionNumbersRow
	instructions       []sqlc.Instruction
	subagents          []sqlc.Subagent
	assignments        []sqlc.CapabilityAssignment

	errOnQuery  map[string]error
	skipHistory bool

	queries atomic.Int64
	mu      sync.Mutex
	counts  map[string]int64
}

func (d *capReadFakeDB) record(op string) error {
	d.queries.Add(1)
	if !d.skipHistory {
		d.mu.Lock()
		if d.counts == nil {
			d.counts = map[string]int64{}
		}
		d.counts[op]++
		d.mu.Unlock()
	}
	if d.errOnQuery != nil {
		if err, ok := d.errOnQuery[op]; ok {
			return err
		}
	}
	return nil
}

func (d *capReadFakeDB) count(op string) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.counts[op]
}

func (d *capReadFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, fmt.Errorf("unexpected write Exec on read path: %s", sql)
}

func (d *capReadFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "-- name: ListProjectRolesOfUser"):
		if err := d.record("ListProjectRolesOfUser"); err != nil {
			return nil, err
		}
		userID := args[1].(string)
		var out []sqlc.ListProjectRolesOfUserRow
		for pid, role := range d.userRoles[userID] {
			out = append(out, sqlc.ListProjectRolesOfUserRow{ProjectID: pid, Role: role})
		}
		slices.SortFunc(out, func(a, b sqlc.ListProjectRolesOfUserRow) int { return strings.Compare(a.ProjectID, b.ProjectID) })
		return &capReadRoleRows{items: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListCapabilityAssignmentsForProjects"):
		if err := d.record("ListCapabilityAssignmentsForProjects"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		projectIDs := args[1].([]string)
		var out []sqlc.CapabilityAssignment
		for _, a := range d.assignments {
			if a.TenantID == tenantID && (a.ProjectID == "" || slices.Contains(projectIDs, a.ProjectID)) {
				out = append(out, a)
			}
		}
		return &fakePluginAssignmentRows{items: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListCapabilityAssignments :many"):
		if err := d.record("ListCapabilityAssignments"); err != nil {
			return nil, err
		}
		tenantID, projectID := args[0].(string), args[1].(string)
		var out []sqlc.CapabilityAssignment
		for _, a := range d.assignments {
			if a.TenantID == tenantID && (a.ProjectID == "" || a.ProjectID == projectID) {
				out = append(out, a)
			}
		}
		return &fakePluginAssignmentRows{items: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListSkills"):
		if err := d.record("ListSkills"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		var out []sqlc.Skill
		for _, r := range d.skills {
			if r.TenantID == tenantID {
				out = append(out, r)
			}
		}
		return &capReadSkillRows{items: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: SkillVersionNumbers"):
		if err := d.record("SkillVersionNumbers"); err != nil {
			return nil, err
		}
		return &capReadSkillVersionRows{items: d.skillVersions, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListMcpServers"):
		if err := d.record("ListMcpServers"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		var out []sqlc.McpServer
		for _, r := range d.mcps {
			if r.TenantID == tenantID {
				out = append(out, r)
			}
		}
		return &capReadMCPRows{items: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListAgentPlugins"):
		if err := d.record("ListAgentPlugins"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		var out []sqlc.AgentPlugin
		for _, r := range d.plugins {
			if r.TenantID == tenantID {
				out = append(out, r)
			}
		}
		return &capReadPluginRows{items: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: PluginVersionNumbers"):
		if err := d.record("PluginVersionNumbers"); err != nil {
			return nil, err
		}
		return &fakePluginVersionNumberRows{items: d.pluginVersions, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListInstructions"):
		if err := d.record("ListInstructions"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		var out []sqlc.Instruction
		for _, r := range d.instructions {
			if r.TenantID == tenantID {
				out = append(out, r)
			}
		}
		return &capReadInstructionRows{items: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListSubagents"):
		if err := d.record("ListSubagents"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		var out []sqlc.Subagent
		for _, r := range d.subagents {
			if r.TenantID == tenantID {
				out = append(out, r)
			}
		}
		return &capReadSubagentRows{items: out, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *capReadFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "-- name: GetProject :one"):
		if err := d.record("GetProject"); err != nil {
			return capReadErrorRow{err: err}
		}
		tenantID, projectID := args[0].(string), args[1].(string)
		p, ok := d.projects[projectID]
		if !ok || p.TenantID != tenantID {
			return capReadErrorRow{err: pgx.ErrNoRows}
		}
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = p.ID
			*dest[1].(*string) = p.TenantID
			*dest[2].(*string) = p.Name
			*dest[3].(*string) = p.Slug
			*dest[4].(*string) = p.Description
			*dest[5].(*string) = p.Status
			*dest[6].(*[]byte) = p.QuotaOverrides
			*dest[7].(*[]string) = p.AllowedInstanceClasses
			*dest[8].(*pgtype.Text) = p.CreatedBy
			*dest[9].(*pgtype.Timestamptz) = p.CreatedAt
			*dest[10].(*pgtype.Timestamptz) = p.UpdatedAt
			*dest[11].(*pgtype.Text) = p.DefaultCustomImageID
			*dest[12].(*bool) = p.MemberImageChoice
			*dest[13].(*bool) = p.StandardImageChoice
			*dest[14].(*string) = p.ModelKeyIssuers
			*dest[15].(*[]byte) = p.ModelGatewayDefaults
			return nil
		}}

	case strings.Contains(sql, "-- name: GetProjectMemberRole :one"):
		if err := d.record("GetProjectMemberRole"); err != nil {
			return capReadErrorRow{err: err}
		}
		projectID, userID := args[1].(string), args[2].(string)
		var role string
		var ok bool
		if d.memberRoleOverride != nil {
			if m, hasUser := d.memberRoleOverride[userID]; hasUser {
				role, ok = m[projectID]
				if !ok || role == "" {
					return capReadErrorRow{err: pgx.ErrNoRows}
				}
			}
		}
		if !ok {
			role, ok = d.userRoles[userID][projectID]
		}
		if !ok || role == "" {
			return capReadErrorRow{err: pgx.ErrNoRows}
		}
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = role
			return nil
		}}

	case strings.Contains(sql, "-- name: GetSkill :one"):
		if err := d.record("GetSkill"); err != nil {
			return capReadErrorRow{err: err}
		}
		tenantID, id := args[0].(string), args[1].(string)
		for _, r := range d.skills {
			if r.TenantID == tenantID && r.ID == id {
				row := r
				return fakeSingleRow{scanFn: func(dest ...any) error { return scanSkillRow(row, dest...) }}
			}
		}
		return capReadErrorRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "-- name: GetMcpServer :one"):
		if err := d.record("GetMcpServer"); err != nil {
			return capReadErrorRow{err: err}
		}
		tenantID, id := args[0].(string), args[1].(string)
		for _, r := range d.mcps {
			if r.TenantID == tenantID && r.ID == id {
				row := r
				return fakeSingleRow{scanFn: func(dest ...any) error { return scanMCPRow(row, dest...) }}
			}
		}
		return capReadErrorRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "-- name: GetAgentPlugin :one"):
		if err := d.record("GetAgentPlugin"); err != nil {
			return capReadErrorRow{err: err}
		}
		tenantID, id := args[0].(string), args[1].(string)
		for _, r := range d.plugins {
			if r.TenantID == tenantID && r.ID == id {
				row := r
				return fakeSingleRow{scanFn: func(dest ...any) error { return scanPluginRow(row, dest...) }}
			}
		}
		return capReadErrorRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "-- name: GetInstruction :one"):
		if err := d.record("GetInstruction"); err != nil {
			return capReadErrorRow{err: err}
		}
		tenantID, id := args[0].(string), args[1].(string)
		for _, r := range d.instructions {
			if r.TenantID == tenantID && r.ID == id {
				row := r
				return fakeSingleRow{scanFn: func(dest ...any) error { return scanInstructionRow(row, dest...) }}
			}
		}
		return capReadErrorRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "-- name: GetSubagent :one"):
		if err := d.record("GetSubagent"); err != nil {
			return capReadErrorRow{err: err}
		}
		tenantID, id := args[0].(string), args[1].(string)
		for _, r := range d.subagents {
			if r.TenantID == tenantID && r.ID == id {
				row := r
				return fakeSingleRow{scanFn: func(dest ...any) error { return scanSubagentRow(row, dest...) }}
			}
		}
		return capReadErrorRow{err: pgx.ErrNoRows}

	default:
		return capReadErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

func scanSkillRow(row sqlc.Skill, dest ...any) error {
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Scope
	*dest[3].(*string) = row.ProjectID
	*dest[4].(*string) = row.Name
	*dest[5].(*string) = row.Description
	*dest[6].(*[]string) = row.ApplicableAgents
	*dest[7].(*string) = row.Status
	*dest[8].(*pgtype.Text) = row.CurrentVersionID
	*dest[9].(*pgtype.Text) = row.CreatedBy
	*dest[10].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[11].(*pgtype.Timestamptz) = row.UpdatedAt
	*dest[12].(*pgtype.Text) = row.ProjectRefID
	return nil
}

func scanMCPRow(row sqlc.McpServer, dest ...any) error {
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Scope
	*dest[3].(*string) = row.ProjectID
	*dest[4].(*string) = row.Name
	*dest[5].(*string) = row.Description
	*dest[6].(*string) = row.Kind
	*dest[7].(*[]byte) = row.Config
	*dest[8].(*[]string) = row.SecretIds
	*dest[9].(*[]string) = row.ApplicableAgents
	*dest[10].(*int32) = row.ConfigVersion
	*dest[11].(*string) = row.Status
	*dest[12].(*pgtype.Text) = row.CreatedBy
	*dest[13].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[14].(*pgtype.Timestamptz) = row.UpdatedAt
	*dest[15].(*string) = row.ScanStatus
	*dest[16].(*[]byte) = row.ScanReport
	*dest[17].(*pgtype.Text) = row.ProjectRefID
	return nil
}

func scanPluginRow(row sqlc.AgentPlugin, dest ...any) error {
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Name
	*dest[3].(*string) = row.Description
	*dest[4].(*string) = row.Agent
	*dest[5].(*string) = row.Status
	*dest[6].(*pgtype.Text) = row.CurrentVersionID
	*dest[7].(*[]byte) = row.SecretRefs
	*dest[8].(*[]string) = row.SecretIds
	*dest[9].(*pgtype.Text) = row.CreatedBy
	*dest[10].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[11].(*pgtype.Timestamptz) = row.UpdatedAt
	return nil
}

func scanInstructionRow(row sqlc.Instruction, dest ...any) error {
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Scope
	*dest[3].(*string) = row.ProjectID
	*dest[4].(*string) = row.Name
	*dest[5].(*string) = row.Description
	*dest[6].(*string) = row.Content
	*dest[7].(*[]string) = row.ApplicableAgents
	*dest[8].(*string) = row.Status
	*dest[9].(*int32) = row.Version
	*dest[10].(*string) = row.CreatedBy
	*dest[11].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[12].(*pgtype.Timestamptz) = row.UpdatedAt
	*dest[13].(*pgtype.Text) = row.ProjectRefID
	return nil
}

func scanSubagentRow(row sqlc.Subagent, dest ...any) error {
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Scope
	*dest[3].(*string) = row.ProjectID
	*dest[4].(*string) = row.Name
	*dest[5].(*string) = row.Description
	*dest[6].(*string) = row.Model
	*dest[7].(*[]string) = row.Tools
	*dest[8].(*string) = row.Prompt
	*dest[9].(*[]string) = row.ApplicableAgents
	*dest[10].(*string) = row.Status
	*dest[11].(*int32) = row.Version
	*dest[12].(*string) = row.CreatedBy
	*dest[13].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[14].(*pgtype.Timestamptz) = row.UpdatedAt
	*dest[15].(*string) = row.Effort
	*dest[16].(*pgtype.Text) = row.ProjectRefID
	return nil
}

type capReadRoleRows struct {
	fakeEmptyRows
	items []sqlc.ListProjectRolesOfUserRow
	idx   int
}

func (r *capReadRoleRows) Next() bool { r.idx++; return r.idx < len(r.items) }
func (r *capReadRoleRows) Scan(dest ...any) error {
	row := r.items[r.idx]
	*dest[0].(*string) = row.ProjectID
	*dest[1].(*string) = row.Role
	return nil
}

type capReadSkillRows struct {
	fakeEmptyRows
	items []sqlc.Skill
	idx   int
}

func (r *capReadSkillRows) Next() bool             { r.idx++; return r.idx < len(r.items) }
func (r *capReadSkillRows) Scan(dest ...any) error { return scanSkillRow(r.items[r.idx], dest...) }

type capReadSkillVersionRows struct {
	fakeEmptyRows
	items []sqlc.SkillVersionNumbersRow
	idx   int
}

func (r *capReadSkillVersionRows) Next() bool { r.idx++; return r.idx < len(r.items) }
func (r *capReadSkillVersionRows) Scan(dest ...any) error {
	row := r.items[r.idx]
	*dest[0].(*string) = row.ID
	*dest[1].(*int32) = row.Version
	*dest[2].(*string) = row.ScanStatus
	*dest[3].(*[]byte) = row.ScanReport
	return nil
}

type capReadMCPRows struct {
	fakeEmptyRows
	items []sqlc.McpServer
	idx   int
}

func (r *capReadMCPRows) Next() bool             { r.idx++; return r.idx < len(r.items) }
func (r *capReadMCPRows) Scan(dest ...any) error { return scanMCPRow(r.items[r.idx], dest...) }

type capReadPluginRows struct {
	fakeEmptyRows
	items []sqlc.AgentPlugin
	idx   int
}

func (r *capReadPluginRows) Next() bool             { r.idx++; return r.idx < len(r.items) }
func (r *capReadPluginRows) Scan(dest ...any) error { return scanPluginRow(r.items[r.idx], dest...) }

type capReadInstructionRows struct {
	fakeEmptyRows
	items []sqlc.Instruction
	idx   int
}

func (r *capReadInstructionRows) Next() bool { r.idx++; return r.idx < len(r.items) }
func (r *capReadInstructionRows) Scan(dest ...any) error {
	return scanInstructionRow(r.items[r.idx], dest...)
}

type capReadSubagentRows struct {
	fakeEmptyRows
	items []sqlc.Subagent
	idx   int
}

func (r *capReadSubagentRows) Next() bool { r.idx++; return r.idx < len(r.items) }
func (r *capReadSubagentRows) Scan(dest ...any) error {
	return scanSubagentRow(r.items[r.idx], dest...)
}

type capReadStoreMode struct {
	name  string
	batch bool
	make  func(db *capReadFakeDB) (Store, *capReadBaseStore)
}

func capReadStoreModes() []capReadStoreMode {
	return []capReadStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *capReadFakeDB) (Store, *capReadBaseStore) {
				st := &capReadBatchStore{capReadBaseStore: capReadBaseStore{db: db}}
				return st, &st.capReadBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *capReadFakeDB) (Store, *capReadBaseStore) {
				st := &capReadFallbackStore{capReadBaseStore: capReadBaseStore{db: db}}
				return st, &st.capReadBaseStore
			},
		},
	}
}

func capReadCtx(userID, tenantRole string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID, IsSuperAdmin: superAdmin})
	return tenant.With(ctx, tenant.Scope{TenantID: "ten_1", Role: tenantRole, SuperAdmin: superAdmin})
}

func newCapReadFixtureDB() *capReadFakeDB {
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC), Valid: true}

	mcpSearch := magpiemarket.Search(context.Background(), magpiemarket.KindMCP, "", "", nil)
	skillSearch := magpiemarket.Search(context.Background(), magpiemarket.KindSkill, "", "", nil)
	pluginSearch := magpiemarket.Search(context.Background(), magpiemarket.KindPlugin, "", "", nil)

	marketMCPName := "demo-mcp"
	if len(mcpSearch.Items) > 0 {
		marketMCPName = mcpSearch.Items[0].SuggestedName
	}
	marketSkillName := "demo-skill"
	if len(skillSearch.Items) > 0 {
		marketSkillName = skillSearch.Items[0].SuggestedName
	}
	marketPluginPublishedName := "demo-plugin-pub"
	marketPluginUnpublishedName := "demo-plugin-unpub"
	if len(pluginSearch.Items) > 0 {
		marketPluginPublishedName = pluginSearch.Items[0].SuggestedName
	}
	if len(pluginSearch.Items) > 1 {
		marketPluginUnpublishedName = pluginSearch.Items[1].SuggestedName
	}

	tenantMCPCfg, _ := json.Marshal(domain.MCPConfig{
		Remote: &domain.MCPRemote{
			URL:          "https://mcp.example.com/sse",
			Transport:    "streamable_http",
			DeliveryMode: domain.MCPDeliveryDirect,
			Headers:      []domain.MCPValue{{Name: "X-Custom", Value: "plain-secret-val"}},
		},
	})
	projAMCPCfg, _ := json.Marshal(domain.MCPConfig{
		Stdio: &domain.MCPStdio{
			Command: "npx",
			Args:    []string{"-y", "@demo/mcp"},
			Env:     []domain.MCPValue{{Name: "CUSTOM_TOKEN", Value: "proj-a-literal"}},
		},
	})
	scanReportJSON := []byte(`{"status":"low","findings":[{"rule":"R1","severity":"low","path":"SKILL.md","message":"note"}]}`)

	return &capReadFakeDB{
		projects: map[string]sqlc.Project{
			"prj_a": {ID: "prj_a", TenantID: "ten_1", Name: "Project A", Slug: "prj-a", Status: "active"},
			"prj_b": {ID: "prj_b", TenantID: "ten_1", Name: "Project B", Slug: "prj-b", Status: "active"},
		},
		userRoles: map[string]map[string]string{
			"usr_member_a":  {"prj_a": authz.ProjectMember},
			"usr_member_ab": {"prj_a": authz.ProjectMember, "prj_b": authz.ProjectMember},
			"usr_padmin_a":  {"prj_a": authz.ProjectAdmin},
			"usr_zero":      {},
		},
		skills: []sqlc.Skill{
			{
				ID: "skl_t_open", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: marketSkillName,
				Status: domain.CapabilityActive, CurrentVersionID: text("skv_1"), CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "skl_t_dis_a", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "tenant-disabled-in-a",
				Status: domain.CapabilityActive, CurrentVersionID: text("skv_2"), CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "skl_p_a", TenantID: "ten_1", Scope: "project", ProjectID: "prj_a", Name: "project-a-skill",
				Status: domain.CapabilityActive, CurrentVersionID: text("skv_3"), CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "skl_p_b", TenantID: "ten_1", Scope: "project", ProjectID: "prj_b", Name: "project-b-skill",
				Status: domain.CapabilityActive, CurrentVersionID: text("skv_4"), CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "skl_p_a_blk", TenantID: "ten_1", Scope: "project", ProjectID: "prj_a", Name: "project-a-blocked",
				Status: domain.CapabilityBlocked, CurrentVersionID: text("skv_5"), CreatedAt: now, UpdatedAt: now,
			},
		},
		skillVersions: []sqlc.SkillVersionNumbersRow{
			{ID: "skl_t_open", Version: 3, ScanStatus: "low", ScanReport: scanReportJSON},
			{ID: "skl_t_dis_a", Version: 2, ScanStatus: "clean", ScanReport: []byte(`{"status":"clean","findings":[]}`)},
			{ID: "skl_p_a", Version: 1, ScanStatus: "clean", ScanReport: []byte(`{"status":"clean","findings":[]}`)},
		},
		mcps: []sqlc.McpServer{
			{
				ID: "mcp_t_open", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: marketMCPName,
				Kind: "remote", Config: tenantMCPCfg, Status: domain.CapabilityActive, ConfigVersion: 2, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "mcp_t_dis_a_badcfg", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "mcp-hidden-bad-json",
				Kind: "remote", Config: []byte(`{malformed-json`), Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "mcp_p_a", TenantID: "ten_1", Scope: "project", ProjectID: "prj_a", Name: "project-a-mcp",
				Kind: "stdio", Config: projAMCPCfg, Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "mcp_p_b_badcfg", TenantID: "ten_1", Scope: "project", ProjectID: "prj_b", Name: "project-b-bad-json",
				Kind: "remote", Config: []byte(`{malformed-json`), Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
		},
		plugins: []sqlc.AgentPlugin{
			{
				ID: "plg_pub", TenantID: "ten_1", Name: marketPluginPublishedName, Agent: "claude-code",
				Status: domain.CapabilityActive, CurrentVersionID: text("plv_1"), SecretRefs: []byte(`[]`), CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "plg_unpub", TenantID: "ten_1", Name: marketPluginUnpublishedName, Agent: "claude-code",
				Status: domain.CapabilityActive, CurrentVersionID: pgtype.Text{}, SecretRefs: []byte(`[]`), CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "plg_disabled", TenantID: "ten_1", Name: "plugin-disabled-badref", Agent: "claude-code",
				Status: domain.CapabilityDisabled, CurrentVersionID: text("plv_3"), SecretRefs: []byte(`{bad-json`), CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "plg_dis_a", TenantID: "ten_1", Name: "plugin-disabled-in-a", Agent: "claude-code",
				Status: domain.CapabilityActive, CurrentVersionID: text("plv_4"), SecretRefs: []byte(`[]`), CreatedAt: now, UpdatedAt: now,
			},
		},
		pluginVersions: []sqlc.PluginVersionNumbersRow{
			{ID: "plg_pub", Version: 4},
			{ID: "plg_dis_a", Version: 2},
		},
		instructions: []sqlc.Instruction{
			{
				ID: "ins_t_open", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "tenant-inst",
				Content: "TOP-SECRET-TENANT-INST", Status: domain.CapabilityActive, Version: 1, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "ins_t_dis_a", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "tenant-inst-dis-a",
				Content: "SENSITIVE-HIDDEN-BODY", Status: domain.CapabilityActive, Version: 1, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "ins_p_a", TenantID: "ten_1", Scope: "project", ProjectID: "prj_a", Name: "proj-a-inst",
				Content: "PROJ-A-BODY", Status: domain.CapabilityActive, Version: 2, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "ins_p_b", TenantID: "ten_1", Scope: "project", ProjectID: "prj_b", Name: "proj-b-inst",
				Content: "PROJ-B-SECRET-BODY", Status: domain.CapabilityActive, Version: 1, CreatedAt: now, UpdatedAt: now,
			},
		},
		subagents: []sqlc.Subagent{
			{
				ID: "sub_t_open", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "tenant-sub",
				Model: "sonnet", Tools: []string{"Read"}, Prompt: "TENANT-PROMPT", Status: domain.CapabilityActive, Version: 1, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "sub_t_dis_a", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "tenant-sub-dis-a",
				Model: "opus", Tools: []string{"Bash", "Write"}, Prompt: "HIDDEN-SUBAGENT-PROMPT", Status: domain.CapabilityActive, Version: 1, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "sub_p_a", TenantID: "ten_1", Scope: "project", ProjectID: "prj_a", Name: "proj-a-sub",
				Model: "haiku", Tools: []string{"Grep"}, Prompt: "PROJ-A-PROMPT", Status: domain.CapabilityActive, Version: 2, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "sub_p_b", TenantID: "ten_1", Scope: "project", ProjectID: "prj_b", Name: "proj-b-sub",
				Model: "opus", Tools: []string{"Bash"}, Prompt: "PROJ-B-SECRET-PROMPT", Status: domain.CapabilityActive, Version: 1, CreatedAt: now, UpdatedAt: now,
			},
		},
		assignments: []sqlc.CapabilityAssignment{
			{TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilitySkill, CapabilityID: "skl_t_open", Mode: domain.ModeOptional},
			{TenantID: "ten_1", ProjectID: "prj_a", CapabilityType: domain.CapabilitySkill, CapabilityID: "skl_t_open", Mode: domain.ModeDefault},
			{TenantID: "ten_1", ProjectID: "prj_a", CapabilityType: domain.CapabilitySkill, CapabilityID: "skl_t_dis_a", Mode: domain.ModeDisabled},
			{TenantID: "ten_1", ProjectID: "prj_a", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_t_dis_a_badcfg", Mode: domain.ModeDisabled},
			{TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilityPlugin, CapabilityID: "plg_pub", Mode: domain.ModeDefault},
			{TenantID: "ten_1", ProjectID: "prj_a", CapabilityType: domain.CapabilityPlugin, CapabilityID: "plg_dis_a", Mode: domain.ModeDisabled},
			{TenantID: "ten_1", ProjectID: "prj_a", CapabilityType: domain.CapabilityInstruction, CapabilityID: "ins_t_dis_a", Mode: domain.ModeDisabled},
			{TenantID: "ten_1", ProjectID: "prj_a", CapabilityType: domain.CapabilitySubagent, CapabilityID: "sub_t_dis_a", Mode: domain.ModeDisabled},
		},
	}
}

func capReadErrCode(err error, code errs.Code) bool {
	var ae *errs.Error
	return errors.As(err, &ae) && ae.Code == code
}

func assertZeroTxAndReadOnlyScope(t *testing.T, base *capReadBaseStore, wantUserID string) {
	t.Helper()
	if got := base.withScopeTxCalls.Load(); got != 0 {
		t.Fatalf("expected 0 WithScopeTx calls on read path, got %d", got)
	}
	base.mu.Lock()
	defer base.mu.Unlock()
	if len(base.scopes) == 0 {
		t.Fatalf("expected at least one scoped DB call")
	}
	for i, sc := range base.scopes {
		if !sc.ReadOnly {
			t.Fatalf("scope[%d].ReadOnly = false, want true", i)
		}
		if sc.TenantID != "ten_1" || sc.UserID != wantUserID {
			t.Fatalf("scope[%d] = %+v, want TenantID=ten_1 UserID=%s", i, sc, wantUserID)
		}
	}
}

func TestCapabilityReadsBatchSkills(t *testing.T) {
	t.Parallel()

	for _, mode := range capReadStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("TenantAdmin_Unscoped_1RTT_NoRoleQuery", func(t *testing.T) {
				db := newCapReadFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				views, err := svc.ListSkills(capReadCtx("usr_tadmin", authz.TenantAdmin, false), "")
				if err != nil {
					t.Fatalf("ListSkills admin unscoped: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base, "usr_tadmin")
				if len(views) != 5 {
					t.Fatalf("got %d skills, want 5", len(views))
				}
				if db.count("ListProjectRolesOfUser") != 0 {
					t.Fatalf("expected TenantAdmin to skip ListProjectRolesOfUser, got %d", db.count("ListProjectRolesOfUser"))
				}
				if db.count("ListCapabilityAssignments") != 1 {
					t.Fatalf("expected TenantAdmin to still load display modes via ListCapabilityAssignments, got %d", db.count("ListCapabilityAssignments"))
				}
				if mode.batch && base.batchCalls.Load() != 1 {
					t.Fatalf("batchCalls=%d, want 1", base.batchCalls.Load())
				}
				var open SkillView
				for _, v := range views {
					if v.ID == "skl_t_open" {
						open = v
					}
				}
				if open.CurrentVersion != 3 || open.ScanStatus != "low" || open.ScanFindingsCount != 1 || open.Mode != domain.ModeOptional {
					t.Fatalf("unexpected skl_t_open view: %+v", open)
				}
			})

			t.Run("SuperAdmin_ProjectScoped_ChecksProjectVisible_SkipsListRoles", func(t *testing.T) {
				db := newCapReadFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				views, err := svc.ListSkills(capReadCtx("usr_super", "", true), "prj_a")
				if err != nil {
					t.Fatalf("ListSkills superadmin project: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base, "usr_super")
				if db.count("GetProject") != 1 || db.count("GetProjectMemberRole") != 1 {
					t.Fatalf("expected SuperAdmin to run GetProject=1 and GetProjectMemberRole=1 for projectID != '', got getProject=%d memberRole=%d",
						db.count("GetProject"), db.count("GetProjectMemberRole"))
				}
				if db.count("ListProjectRolesOfUser") != 0 {
					t.Fatalf("expected SuperAdmin to skip ListProjectRolesOfUser, got %d", db.count("ListProjectRolesOfUser"))
				}
				if mode.batch && base.batchCalls.Load() != 1 {
					t.Fatalf("batchCalls=%d, want 1", base.batchCalls.Load())
				}
				var ids []string
				for _, v := range views {
					ids = append(ids, v.ID)
					if v.ID == "skl_t_open" && v.Mode != domain.ModeDefault {
						t.Fatalf("skl_t_open mode in prj_a = %q, want default", v.Mode)
					}
				}
				if slices.Contains(ids, "skl_p_b") {
					t.Fatalf("project-b skill leaked into prj_a list: %v", ids)
				}
			})

			t.Run("Admin_ProjectVisible_ErrorPrecedenceAndErrNoRowsPass", func(t *testing.T) {
				memberRoleErr := errors.New("project_members db timeout")
				downstreamErr := errors.New("downstream query boom")

				for _, admin := range []struct {
					name   string
					userID string
					ctx    context.Context
				}{
					{name: "TenantAdmin", userID: "usr_tadmin", ctx: capReadCtx("usr_tadmin", authz.TenantAdmin, false)},
					{name: "SuperAdmin", userID: "usr_super", ctx: capReadCtx("usr_super", "", true)},
				} {
					t.Run(admin.name+"/ErrNoRowsPassesCanProject", func(t *testing.T) {
						db := newCapReadFixtureDB()
						st, base := mode.make(db)
						svc := NewCapabilityService(st, nil, nil, nil, nil)

						views, err := svc.ListSkills(admin.ctx, "prj_a")
						if err != nil {
							t.Fatalf("ListSkills %s project with ErrNoRows member role: %v", admin.name, err)
						}
						assertZeroTxAndReadOnlyScope(t, base, admin.userID)
						if db.count("ListProjectRolesOfUser") != 0 {
							t.Fatalf("expected %s to skip ListProjectRolesOfUser, got %d", admin.name, db.count("ListProjectRolesOfUser"))
						}
						if db.count("GetProject") != 1 || db.count("GetProjectMemberRole") != 1 {
							t.Fatalf("expected GetProject=1 & GetProjectMemberRole=1, got %d & %d",
								db.count("GetProject"), db.count("GetProjectMemberRole"))
						}
						if mode.batch && base.batchCalls.Load() != 1 {
							t.Fatalf("batchCalls=%d, want 1", base.batchCalls.Load())
						}
						if len(views) == 0 {
							t.Fatalf("expected visible skills for %s", admin.name)
						}
					})

					t.Run(admin.name+"/MemberRoleDBErrorBeatsDownstream", func(t *testing.T) {
						db := newCapReadFixtureDB()
						db.errOnQuery = map[string]error{
							"GetProjectMemberRole":      memberRoleErr,
							"ListSkills":                downstreamErr,
							"ListCapabilityAssignments": downstreamErr,
							"SkillVersionNumbers":       downstreamErr,
						}
						st, base := mode.make(db)
						svc := NewCapabilityService(st, nil, nil, nil, nil)

						_, err := svc.ListSkills(admin.ctx, "prj_a")
						if !errors.Is(err, memberRoleErr) {
							t.Fatalf("err = %v, want %v", err, memberRoleErr)
						}
						assertZeroTxAndReadOnlyScope(t, base, admin.userID)
					})

					t.Run(admin.name+"/MissingProjectNotFoundBeatsMemberRoleAndDownstream", func(t *testing.T) {
						db := newCapReadFixtureDB()
						db.errOnQuery = map[string]error{
							"GetProjectMemberRole":      memberRoleErr,
							"ListSkills":                downstreamErr,
							"ListCapabilityAssignments": downstreamErr,
							"SkillVersionNumbers":       downstreamErr,
						}
						st, base := mode.make(db)
						svc := NewCapabilityService(st, nil, nil, nil, nil)

						_, err := svc.ListSkills(admin.ctx, "prj_missing")
						if !capReadErrCode(err, errs.CodeNotFound) {
							t.Fatalf("err = %v, want NotFound", err)
						}
						assertZeroTxAndReadOnlyScope(t, base, admin.userID)
					})
				}
			})

			t.Run("ProjectScopedMember_1RTT_ReusesForProjects", func(t *testing.T) {
				db := newCapReadFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				views, err := svc.ListSkills(capReadCtx("usr_member_a", authz.Member, false), "prj_a")
				if err != nil {
					t.Fatalf("ListSkills member prj_a: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base, "usr_member_a")
				if mode.batch && base.batchCalls.Load() != 1 {
					t.Fatalf("batchCalls=%d, want 1", base.batchCalls.Load())
				}
				if db.count("GetProject") != 1 || db.count("GetProjectMemberRole") != 1 {
					t.Fatalf("expected GetProject=1 & GetProjectMemberRole=1, got %d & %d",
						db.count("GetProject"), db.count("GetProjectMemberRole"))
				}
				if db.count("ListCapabilityAssignmentsForProjects") != 1 || db.count("ListCapabilityAssignments") != 0 {
					t.Fatalf("expected single ListCapabilityAssignmentsForProjects reuse on projectID != '', got forProjects=%d list=%d",
						db.count("ListCapabilityAssignmentsForProjects"), db.count("ListCapabilityAssignments"))
				}
				var gotIDs []string
				for _, v := range views {
					gotIDs = append(gotIDs, v.ID)
					if v.ID == "skl_t_open" && v.Mode != domain.ModeDefault {
						t.Fatalf("skl_t_open mode in prj_a = %q, want default", v.Mode)
					}
				}
				slices.Sort(gotIDs)
				want := []string{"skl_p_a", "skl_t_open"}
				if !slices.Equal(gotIDs, want) {
					t.Fatalf("got IDs %v, want %v", gotIDs, want)
				}
			})

			t.Run("UnscopedMember_TenantDefaultsDisplay_MemberProjectsVisibility", func(t *testing.T) {
				db := newCapReadFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				views, err := svc.ListSkills(capReadCtx("usr_member_ab", authz.Member, false), "")
				if err != nil {
					t.Fatalf("ListSkills member ab unscoped: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base, "usr_member_ab")
				if mode.batch && base.batchCalls.Load() != 2 {
					t.Fatalf("batchCalls=%d, want 2 (Stage 1 + member projects Stage 2)", base.batchCalls.Load())
				}
				if db.count("ListCapabilityAssignments") != 1 || db.count("ListCapabilityAssignmentsForProjects") != 1 {
					t.Fatalf("expected separate display & member-visibility assignment queries, got list=%d forProjects=%d",
						db.count("ListCapabilityAssignments"), db.count("ListCapabilityAssignmentsForProjects"))
				}
				byID := map[string]SkillView{}
				for _, v := range views {
					byID[v.ID] = v
				}
				if _, ok := byID["skl_t_dis_a"]; !ok {
					t.Fatalf("expected skl_t_dis_a visible via prj_b, got %+v", byID)
				}
				if byID["skl_t_open"].Mode != domain.ModeOptional {
					t.Fatalf("unscoped display mode for skl_t_open = %q, want tenant default optional", byID["skl_t_open"].Mode)
				}
				if _, ok := byID["skl_p_a_blk"]; ok {
					t.Fatalf("blocked project skill must not be visible to non-admin project_member")
				}
			})

			t.Run("ZeroProjectMember_NoVisibilityFromTenantDefaults", func(t *testing.T) {
				db := newCapReadFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				views, err := svc.ListSkills(capReadCtx("usr_zero", authz.Member, false), "")
				if err != nil {
					t.Fatalf("ListSkills zero-project: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base, "usr_zero")
				if len(views) != 0 {
					t.Fatalf("zero-project member must see 0 skills, got %+v", views)
				}
				if mode.batch && base.batchCalls.Load() != 1 {
					t.Fatalf("zero-project member batchCalls=%d, want 1", base.batchCalls.Load())
				}
				if db.count("ListCapabilityAssignmentsForProjects") != 0 {
					t.Fatalf("zero-project member must not query ListCapabilityAssignmentsForProjects")
				}

				_, err = svc.GetSkill(capReadCtx("usr_zero", authz.Member, false), "skl_t_open")
				if !capReadErrCode(err, errs.CodeNotFound) {
					t.Fatalf("GetSkill zero-project err = %v, want NotFound", err)
				}
			})

			t.Run("AuthzErrorPrecedence_NeverMaskedByDownstreamErrors", func(t *testing.T) {
				boom := errors.New("downstream db boom")
				for _, tc := range []struct {
					name       string
					ctx        context.Context
					projectID  string
					override   map[string]map[string]string
					wantCode   errs.Code
					errQueries map[string]error
				}{
					{
						name:      "MissingProject_Admin",
						ctx:       capReadCtx("usr_tadmin", authz.TenantAdmin, false),
						projectID: "prj_missing",
						wantCode:  errs.CodeNotFound,
						errQueries: map[string]error{
							"ListSkills":                boom,
							"ListCapabilityAssignments": boom,
							"SkillVersionNumbers":       boom,
						},
					},
					{
						name:      "UnauthorizedMember_NotFoundNotPermissionDenied",
						ctx:       capReadCtx("usr_member_a", authz.Member, false),
						projectID: "prj_b",
						wantCode:  errs.CodeNotFound,
						errQueries: map[string]error{
							"ListSkills":                           boom,
							"ListCapabilityAssignmentsForProjects": boom,
							"SkillVersionNumbers":                  boom,
						},
					},
					{
						name:      "ConcurrentlyRevokedMember_GetProjectMemberRoleEnforced",
						ctx:       capReadCtx("usr_member_a", authz.Member, false),
						projectID: "prj_a",
						override:  map[string]map[string]string{"usr_member_a": {}},
						wantCode:  errs.CodeNotFound,
						errQueries: map[string]error{
							"ListSkills":                           boom,
							"ListCapabilityAssignmentsForProjects": boom,
							"SkillVersionNumbers":                  boom,
						},
					},
				} {
					t.Run(tc.name, func(t *testing.T) {
						db := newCapReadFixtureDB()
						db.memberRoleOverride = tc.override
						db.errOnQuery = tc.errQueries
						st, base := mode.make(db)
						svc := NewCapabilityService(st, nil, nil, nil, nil)

						_, err := svc.ListSkills(tc.ctx, tc.projectID)
						if !capReadErrCode(err, tc.wantCode) {
							t.Fatalf("err = %v, want code %s", err, tc.wantCode)
						}
						if base.withScopeTxCalls.Load() != 0 {
							t.Fatalf("unexpected WithScopeTx call")
						}
					})
				}

				db := newCapReadFixtureDB()
				db.errOnQuery = map[string]error{
					"ListCapabilityAssignments": boom,
					"SkillVersionNumbers":       boom,
				}
				st, _ := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)
				if _, err := svc.GetSkill(capReadCtx("usr_member_a", authz.Member, false), "skl_t_dis_a"); !capReadErrCode(err, errs.CodeNotFound) {
					t.Fatalf("GetSkill hidden tenant err = %v, want NotFound (not masked by downstream error)", err)
				}
			})

			t.Run("GetSkill_Admin_1RTT_And_Member_2RTT", func(t *testing.T) {
				db := newCapReadFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				v, err := svc.GetSkill(capReadCtx("usr_tadmin", authz.TenantAdmin, false), "skl_t_open")
				if err != nil {
					t.Fatalf("GetSkill admin: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base, "usr_tadmin")
				if v.CurrentVersion != 3 || v.ScanStatus != "low" || v.ScanFindingsCount != 1 || v.Mode != domain.ModeOptional {
					t.Fatalf("unexpected admin GetSkill view: %+v", v)
				}
				if mode.batch && base.batchCalls.Load() != 1 {
					t.Fatalf("admin GetSkill batchCalls=%d, want 1", base.batchCalls.Load())
				}

				db2 := newCapReadFixtureDB()
				st2, base2 := mode.make(db2)
				svc2 := NewCapabilityService(st2, nil, nil, nil, nil)
				v2, err := svc2.GetSkill(capReadCtx("usr_member_a", authz.Member, false), "skl_t_open")
				if err != nil {
					t.Fatalf("GetSkill member: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base2, "usr_member_a")
				if v2.ID != "skl_t_open" || v2.CurrentVersion != 3 || v2.Mode != domain.ModeOptional {
					t.Fatalf("unexpected member GetSkill view: %+v", v2)
				}
				if mode.batch && base2.batchCalls.Load() != 2 {
					t.Fatalf("member GetSkill batchCalls=%d, want 2", base2.batchCalls.Load())
				}
			})
		})
	}
}

func TestCapabilityReadsBatchMCPVisibilityBeforeDecodeAndRedaction(t *testing.T) {
	t.Parallel()

	for _, mode := range capReadStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("ListMcpServers_Member_SkipsMalformedHiddenAndRedacts", func(t *testing.T) {
				db := newCapReadFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				views, err := svc.ListMcpServers(capReadCtx("usr_member_a", authz.Member, false), "prj_a")
				if err != nil {
					t.Fatalf("ListMcpServers member prj_a failed (visibility must run before decode): %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base, "usr_member_a")
				if len(views) != 2 {
					t.Fatalf("got %d MCPs, want 2", len(views))
				}
				for _, v := range views {
					if v.ID == "mcp_t_open" && v.Config.Remote.Headers[0].Value == "plain-secret-val" {
						t.Fatalf("expected tenant MCP header to be redacted for member, got %+v", v.Config.Remote.Headers)
					}
					if v.ID == "mcp_p_a" && v.Config.Stdio.Env[0].Value == "proj-a-literal" {
						t.Fatalf("expected project MCP env to be redacted for regular project_member, got %+v", v.Config.Stdio.Env)
					}
				}
			})

			t.Run("ListMcpServers_ProjectAdmin_RedactsTenantOnly", func(t *testing.T) {
				db := newCapReadFixtureDB()
				db.mcps[1].Config = db.mcps[0].Config
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				views, err := svc.ListMcpServers(capReadCtx("usr_padmin_a", authz.Member, false), "prj_a")
				if err != nil {
					t.Fatalf("ListMcpServers project_admin: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base, "usr_padmin_a")
				for _, v := range views {
					if v.ID == "mcp_t_open" && v.Config.Remote.Headers[0].Value == "plain-secret-val" {
						t.Fatalf("project_admin must still get redacted tenant MCP config")
					}
					if v.ID == "mcp_p_a" && v.Config.Stdio.Env[0].Value != "proj-a-literal" {
						t.Fatalf("project_admin must see unredacted own project MCP config, got %+v", v.Config.Stdio.Env)
					}
				}
			})

			t.Run("GetMcpServer_HiddenMalformedReturnsNotFound_AdminUnredacted", func(t *testing.T) {
				db := newCapReadFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				if _, err := svc.GetMcpServer(capReadCtx("usr_member_a", authz.Member, false), "mcp_t_dis_a_badcfg"); !capReadErrCode(err, errs.CodeNotFound) {
					t.Fatalf("GetMcpServer hidden malformed err = %v, want NotFound", err)
				}
				if _, err := svc.GetMcpServer(capReadCtx("usr_member_a", authz.Member, false), "mcp_p_b_badcfg"); !capReadErrCode(err, errs.CodeNotFound) {
					t.Fatalf("GetMcpServer other-project malformed err = %v, want NotFound", err)
				}
				if _, err := svc.GetMcpServer(capReadCtx("usr_zero", authz.Member, false), "mcp_t_open"); !capReadErrCode(err, errs.CodeNotFound) {
					t.Fatalf("GetMcpServer zero-project err = %v, want NotFound", err)
				}
				if base.withScopeTxCalls.Load() != 0 {
					t.Fatalf("unexpected WithScopeTx call")
				}

				db2 := newCapReadFixtureDB()
				st2, base2 := mode.make(db2)
				svc2 := NewCapabilityService(st2, nil, nil, nil, nil)
				v, err := svc2.GetMcpServer(capReadCtx("usr_tadmin", authz.TenantAdmin, false), "mcp_t_open")
				if err != nil {
					t.Fatalf("GetMcpServer admin: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base2, "usr_tadmin")
				if mode.batch && base2.batchCalls.Load() != 1 {
					t.Fatalf("admin GetMcpServer batchCalls=%d, want 1", base2.batchCalls.Load())
				}
				if v.Config.Remote.Headers[0].Value != "plain-secret-val" {
					t.Fatalf("admin must see unredacted MCP config, got %+v", v.Config.Remote.Headers)
				}
			})
		})
	}
}

func TestCapabilityReadsBatchPluginsAndMarketplace(t *testing.T) {
	t.Parallel()

	for _, mode := range capReadStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("ListAgentPlugins_And_GetAgentPlugin_ActivePublishedFilter", func(t *testing.T) {
				db := newCapReadFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				views, err := svc.ListAgentPlugins(capReadCtx("usr_member_a", authz.Member, false), "prj_a")
				if err != nil {
					t.Fatalf("ListAgentPlugins member prj_a: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base, "usr_member_a")
				if len(views) != 1 || views[0].ID != "plg_pub" || views[0].CurrentVersion != 4 || views[0].Mode != domain.ModeDefault {
					t.Fatalf("unexpected member plugins: %+v", views)
				}

				for _, hiddenID := range []string{"plg_unpub", "plg_disabled", "plg_dis_a"} {
					if _, err := svc.GetAgentPlugin(capReadCtx("usr_member_a", authz.Member, false), hiddenID); !capReadErrCode(err, errs.CodeNotFound) {
						t.Fatalf("GetAgentPlugin(%s) member err = %v, want NotFound", hiddenID, err)
					}
				}

				zeroViews, err := svc.ListAgentPlugins(capReadCtx("usr_zero", authz.Member, false), "")
				if err != nil || len(zeroViews) != 0 {
					t.Fatalf("zero-project ListAgentPlugins = (%v, %v), want empty", zeroViews, err)
				}
				if _, err := svc.GetAgentPlugin(capReadCtx("usr_zero", authz.Member, false), "plg_pub"); !capReadErrCode(err, errs.CodeNotFound) {
					t.Fatalf("zero-project GetAgentPlugin err = %v, want NotFound", err)
				}

				dbAdmin := newCapReadFixtureDB()
				dbAdmin.plugins[2].SecretRefs = []byte(`[]`)
				stAdmin, baseAdmin := mode.make(dbAdmin)
				svcAdmin := NewCapabilityService(stAdmin, nil, nil, nil, nil)
				adminViews, err := svcAdmin.ListAgentPlugins(capReadCtx("usr_tadmin", authz.TenantAdmin, false), "")
				if err != nil {
					t.Fatalf("ListAgentPlugins admin: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, baseAdmin, "usr_tadmin")
				if len(adminViews) != 4 {
					t.Fatalf("admin got %d plugins, want 4", len(adminViews))
				}
				if mode.batch && baseAdmin.batchCalls.Load() != 1 {
					t.Fatalf("admin ListAgentPlugins batchCalls=%d, want 1", baseAdmin.batchCalls.Load())
				}
			})

			t.Run("ListMarketplace_InstalledMapKeepsUnpublishedPlugin_And_NoOnlineSearchOnAuthFail", func(t *testing.T) {
				db := newCapReadFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				var onlineCalls atomic.Int64
				svc.SetOnlineMarketplace(magpiemarket.NewOnlineClient(&http.Client{
					Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
						onlineCalls.Add(1)
						return nil, errors.New("should not be called")
					}),
				}))

				_, err := svc.ListMarketplace(capReadCtx("usr_member_a", authz.Member, false), ListMarketplaceInput{
					ProjectID: "prj_b",
					Query:     "github",
				})
				if !capReadErrCode(err, errs.CodeNotFound) {
					t.Fatalf("ListMarketplace unauthorized err = %v, want NotFound", err)
				}
				if onlineCalls.Load() != 0 {
					t.Fatalf("online marketplace was called %d times on auth failure, want 0", onlineCalls.Load())
				}
				assertZeroTxAndReadOnlyScope(t, base, "usr_member_a")

				db2 := newCapReadFixtureDB()
				st2, base2 := mode.make(db2)
				svc2 := NewCapabilityService(st2, nil, nil, nil, nil)
				res, err := svc2.ListMarketplace(capReadCtx("usr_member_a", authz.Member, false), ListMarketplaceInput{
					Kind:      magpiemarket.KindPlugin,
					ProjectID: "prj_a",
					PageSize:  maxMarketplacePageSize,
				})
				if err != nil {
					t.Fatalf("ListMarketplace plugin kind: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base2, "usr_member_a")
				if mode.batch && base2.batchCalls.Load() != 1 {
					t.Fatalf("ListMarketplace member project batchCalls=%d, want 1", base2.batchCalls.Load())
				}
				if db2.count("ListMcpServers") != 0 || db2.count("ListSkills") != 0 || db2.count("ListAgentPlugins") != 1 {
					t.Fatalf("kind=plugin queried wrong tables: mcp=%d skill=%d plugin=%d",
						db2.count("ListMcpServers"), db2.count("ListSkills"), db2.count("ListAgentPlugins"))
				}
				installedIDs := map[string]bool{}
				for _, it := range res.Items {
					if it.Installed {
						installedIDs[it.InstalledID] = true
					}
				}
				if !installedIDs["plg_pub"] || !installedIDs["plg_unpub"] {
					t.Fatalf("expected both plg_pub and unpublished plg_unpub in marketplace installed map, got %+v", installedIDs)
				}

				dbZero := newCapReadFixtureDB()
				stZero, baseZero := mode.make(dbZero)
				svcZero := NewCapabilityService(stZero, nil, nil, nil, nil)
				zeroRes, err := svcZero.ListMarketplace(capReadCtx("usr_zero", authz.Member, false), ListMarketplaceInput{PageSize: maxMarketplacePageSize})
				if err != nil {
					t.Fatalf("ListMarketplace zero-project: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, baseZero, "usr_zero")
				if mode.batch && baseZero.batchCalls.Load() != 1 {
					t.Fatalf("zero-project ListMarketplace batchCalls=%d, want 1", baseZero.batchCalls.Load())
				}
				for _, it := range zeroRes.Items {
					if it.Installed {
						t.Fatalf("zero-project member saw installed item %+v", it)
					}
				}
			})
		})
	}
}

func TestCapabilityReadsBatchInstructionsAndSubagents(t *testing.T) {
	t.Parallel()

	for _, mode := range capReadStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("Instructions_FilterAndZeroLeakageOnHiddenGet", func(t *testing.T) {
				db := newCapReadFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				views, err := svc.ListInstructions(capReadCtx("usr_member_a", authz.Member, false), "prj_a")
				if err != nil {
					t.Fatalf("ListInstructions member prj_a: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base, "usr_member_a")
				var gotIDs []string
				for _, v := range views {
					gotIDs = append(gotIDs, v.ID)
				}
				slices.Sort(gotIDs)
				if !slices.Equal(gotIDs, []string{"ins_p_a", "ins_t_open"}) {
					t.Fatalf("ListInstructions got %v, want [ins_p_a ins_t_open]", gotIDs)
				}

				for _, hiddenID := range []string{"ins_t_dis_a", "ins_p_b"} {
					v, err := svc.GetInstruction(capReadCtx("usr_member_a", authz.Member, false), hiddenID)
					if !capReadErrCode(err, errs.CodeNotFound) {
						t.Fatalf("GetInstruction(%s) err = %v, want NotFound", hiddenID, err)
					}
					if v.Content != "" || v.ID != "" || v.Name != "" {
						t.Fatalf("GetInstruction(%s) leaked view data on NotFound: %+v", hiddenID, v)
					}
				}

				if _, err := svc.ListInstructions(capReadCtx("usr_member_a", authz.Member, false), "prj_b"); !capReadErrCode(err, errs.CodeNotFound) {
					t.Fatalf("ListInstructions unauth err = %v, want NotFound", err)
				}

				zv, err := svc.ListInstructions(capReadCtx("usr_zero", authz.Member, false), "")
				if err != nil || len(zv) != 0 {
					t.Fatalf("zero-project ListInstructions = (%v, %v), want empty", zv, err)
				}
				if v, err := svc.GetInstruction(capReadCtx("usr_zero", authz.Member, false), "ins_t_open"); !capReadErrCode(err, errs.CodeNotFound) || v.Content != "" {
					t.Fatalf("zero-project GetInstruction = (%+v, %v), want empty NotFound", v, err)
				}
			})

			t.Run("Subagents_FilterAndZeroLeakageOnHiddenGet", func(t *testing.T) {
				db := newCapReadFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				views, err := svc.ListSubagents(capReadCtx("usr_member_a", authz.Member, false), "prj_a")
				if err != nil {
					t.Fatalf("ListSubagents member prj_a: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, base, "usr_member_a")
				var gotIDs []string
				for _, v := range views {
					gotIDs = append(gotIDs, v.ID)
				}
				slices.Sort(gotIDs)
				if !slices.Equal(gotIDs, []string{"sub_p_a", "sub_t_open"}) {
					t.Fatalf("ListSubagents got %v, want [sub_p_a sub_t_open]", gotIDs)
				}

				for _, hiddenID := range []string{"sub_t_dis_a", "sub_p_b"} {
					v, err := svc.GetSubagent(capReadCtx("usr_member_a", authz.Member, false), hiddenID)
					if !capReadErrCode(err, errs.CodeNotFound) {
						t.Fatalf("GetSubagent(%s) err = %v, want NotFound", hiddenID, err)
					}
					if v.Prompt != "" || len(v.Tools) != 0 || v.Model != "" || v.ID != "" {
						t.Fatalf("GetSubagent(%s) leaked view data on NotFound: %+v", hiddenID, v)
					}
				}

				if _, err := svc.ListSubagents(capReadCtx("usr_member_a", authz.Member, false), "prj_b"); !capReadErrCode(err, errs.CodeNotFound) {
					t.Fatalf("ListSubagents unauth err = %v, want NotFound", err)
				}

				dbAdmin := newCapReadFixtureDB()
				stAdmin, baseAdmin := mode.make(dbAdmin)
				svcAdmin := NewCapabilityService(stAdmin, nil, nil, nil, nil)
				av, err := svcAdmin.GetSubagent(capReadCtx("usr_tadmin", authz.TenantAdmin, false), "sub_t_open")
				if err != nil {
					t.Fatalf("GetSubagent admin: %v", err)
				}
				assertZeroTxAndReadOnlyScope(t, baseAdmin, "usr_tadmin")
				if mode.batch && baseAdmin.batchCalls.Load() != 1 {
					t.Fatalf("admin GetSubagent batchCalls=%d, want 1", baseAdmin.batchCalls.Load())
				}
				if av.Prompt != "TENANT-PROMPT" || !slices.Equal(av.Tools, []string{"Read"}) {
					t.Fatalf("unexpected admin subagent view: %+v", av)
				}
			})
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func legacyBeforeListSkills(ctx context.Context, s *CapabilityService, projectID string) ([]SkillView, error) {
	var out []SkillView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if projectID != "" {
			if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
				return err
			}
		}
		rows, err := q.ListSkills(ctx, a.tenantID)
		if err != nil {
			return err
		}
		pm, err := loadMemberProjectModes(ctx, q, a, projectID)
		if err != nil {
			return err
		}
		var kept []sqlc.Skill
		for _, r := range rows {
			if a.capabilityVisible(skillEntry(r), r.ID, projectID, pm) && (projectID == "" || r.Scope == "tenant" || r.ProjectID == projectID) {
				kept = append(kept, r)
			}
		}
		out, err = skillViews(ctx, q, a.tenantID, projectID, kept)
		return err
	})
	return out, err
}

func legacyBeforeListMarketplace(ctx context.Context, s *CapabilityService, in ListMarketplaceInput) (MarketplaceListView, error) {
	kind := strings.TrimSpace(in.Kind)
	if kind != "" && kind != magpiemarket.KindMCP && kind != magpiemarket.KindSkill && kind != magpiemarket.KindPlugin {
		return MarketplaceListView{}, invalidArgument("kind", errors.New("must be mcp, skill or plugin"))
	}
	pageSize := in.PageSize
	if pageSize <= 0 {
		pageSize = defaultMarketplacePageSize
	}
	if pageSize > maxMarketplacePageSize {
		pageSize = maxMarketplacePageSize
	}
	var afterID string
	if tok := strings.TrimSpace(in.PageToken); tok != "" {
		var err error
		afterID, err = decodeMarketplaceCursor(tok)
		if err != nil {
			return MarketplaceListView{}, invalidArgument("page_token", err)
		}
	}

	var tenantID string
	installed := map[string]string{}
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		tenantID = a.tenantID
		if in.ProjectID != "" {
			if err := projectVisible(ctx, q, a.tenantID, in.ProjectID, a.p); err != nil {
				return err
			}
		}
		pm, err := loadMemberProjectModes(ctx, q, a, in.ProjectID)
		if err != nil {
			return err
		}
		if kind == "" || kind == magpiemarket.KindMCP {
			rows, err := q.ListMcpServers(ctx, a.tenantID)
			if err != nil {
				return err
			}
			for _, r := range rows {
				if !a.capabilityVisible(mcpEntry(r), r.ID, in.ProjectID, pm) {
					continue
				}
				if in.ProjectID == "" || r.Scope == "tenant" || r.ProjectID == in.ProjectID {
					installed[magpiemarket.KindMCP+":"+r.Name] = r.ID
				}
			}
		}
		if kind == "" || kind == magpiemarket.KindSkill {
			rows, err := q.ListSkills(ctx, a.tenantID)
			if err != nil {
				return err
			}
			for _, r := range rows {
				if !a.capabilityVisible(skillEntry(r), r.ID, in.ProjectID, pm) {
					continue
				}
				if in.ProjectID == "" || r.Scope == "tenant" || r.ProjectID == in.ProjectID {
					installed[magpiemarket.KindSkill+":"+r.Name] = r.ID
				}
			}
		}
		if kind == "" || kind == magpiemarket.KindPlugin {
			rows, err := q.ListAgentPlugins(ctx, a.tenantID)
			if err != nil {
				return err
			}
			for _, r := range rows {
				if !a.capabilityVisible(pluginEntry(r), r.ID, in.ProjectID, pm) {
					continue
				}
				installed[magpiemarket.KindPlugin+":"+r.Name] = r.ID
			}
		}
		return nil
	}); err != nil {
		return MarketplaceListView{}, err
	}

	onlineClient := s.onlineMarketplace
	rateDegraded := false
	if onlineClient != nil && strings.TrimSpace(in.Query) != "" && !s.allowOnlineMarket(ctx, tenantID) {
		onlineClient = nil
		rateDegraded = true
	}
	searchRes := magpiemarket.Search(ctx, kind, in.Category, in.Query, onlineClient)
	if rateDegraded {
		searchRes.Degraded = true
	}
	all := searchRes.Items
	total := len(all)

	startIdx := 0
	if afterID != "" {
		found := false
		for i, it := range all {
			if it.ID == afterID {
				startIdx = i + 1
				found = true
				break
			}
		}
		if !found {
			startIdx = total
		}
	}

	endIdx := min(startIdx+pageSize, total)
	slice := all[startIdx:endIdx]
	views := make([]MarketplaceItemView, len(slice))
	for i, it := range slice {
		instID := installed[it.Kind+":"+it.SuggestedName]
		views[i] = MarketplaceItemView{
			Item:        it,
			Installed:   instID != "",
			InstalledID: instID,
		}
	}

	nextToken := ""
	if endIdx < total && len(slice) > 0 {
		nextToken = encodeMarketplaceCursor(slice[len(slice)-1].ID)
	}

	mcpCount, skillCount, pluginCount := magpiemarket.Counts()
	categories := magpiemarket.Categories(kind)
	if categories == nil {
		categories = []string{}
	}
	return MarketplaceListView{
		Items:         views,
		NextPageToken: nextToken,
		Categories:    categories,
		Total:         total,
		MCPCount:      mcpCount,
		SkillCount:    skillCount,
		PluginCount:   pluginCount,
		Custom:        searchRes.Custom,
		Degraded:      searchRes.Degraded,
		Source:        searchRes.Source,
	}, nil
}

func legacyBeforeGetMcpServer(ctx context.Context, s *CapabilityService, id string) (McpView, error) {
	var out McpView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		r, err := loadMcp(ctx, q, a, id, false)
		if err != nil {
			return err
		}
		views, err := mcpViews(ctx, q, a.tenantID, "", []sqlc.McpServer{r})
		if err == nil {
			out = views[0]
			if a.canManage(r.Scope, r.ProjectID) != nil {
				out.Config = domain.RedactMCPConfigForViewer(out.Config)
			}
		}
		return err
	})
	if err != nil {
		return McpView{}, err
	}
	out.UncoveredDomains = s.uncovered(ctx, out.ProjectID, mcpTargets(out.row))
	return out, nil
}

func BenchmarkCapabilityReadsBatch(b *testing.B) {
	const simulatedRTT = time.Millisecond

	runCase := func(b *testing.B, name string, useBatch bool, fn func(svc *CapabilityService) error) {
		b.Run(name, func(b *testing.B) {
			db := newCapReadFixtureDB()
			db.skipHistory = true
			var st Store
			var base *capReadBaseStore
			if useBatch {
				bs := &capReadBatchStore{capReadBaseStore: capReadBaseStore{db: db, rttDelay: simulatedRTT, skipHistory: true}}
				st, base = bs, &bs.capReadBaseStore
			} else {
				fs := &capReadFallbackStore{capReadBaseStore: capReadBaseStore{db: db, rttDelay: simulatedRTT, skipHistory: true}}
				st, base = fs, &fs.capReadBaseStore
			}
			svc := NewCapabilityService(st, nil, nil, nil, nil)

			b.ResetTimer()
			for range b.N {
				if err := fn(svc); err != nil {
					b.Fatalf("%s failed: %v", name, err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(base.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			b.ReportMetric(float64(base.txCalls.Load())/float64(b.N), "txs/op")
		})
	}

	adminCtx := capReadCtx("usr_tadmin", authz.TenantAdmin, false)
	memberCtx := capReadCtx("usr_member_a", authz.Member, false)

	runCase(b, "ListSkills_Admin/Before_WithScopeTx", false, func(svc *CapabilityService) error {
		_, err := legacyBeforeListSkills(adminCtx, svc, "prj_a")
		return err
	})
	runCase(b, "ListSkills_Admin/After_WithScopeReadBatch", true, func(svc *CapabilityService) error {
		_, err := svc.ListSkills(adminCtx, "prj_a")
		return err
	})

	runCase(b, "ListSkills_ProjectMember/Before_WithScopeTx", false, func(svc *CapabilityService) error {
		_, err := legacyBeforeListSkills(memberCtx, svc, "prj_a")
		return err
	})
	runCase(b, "ListSkills_ProjectMember/After_WithScopeReadBatch", true, func(svc *CapabilityService) error {
		_, err := svc.ListSkills(memberCtx, "prj_a")
		return err
	})

	runCase(b, "ListMarketplace_Admin/Before_WithScopeTx", false, func(svc *CapabilityService) error {
		_, err := legacyBeforeListMarketplace(adminCtx, svc, ListMarketplaceInput{ProjectID: "prj_a"})
		return err
	})
	runCase(b, "ListMarketplace_Admin/After_WithScopeReadBatch", true, func(svc *CapabilityService) error {
		_, err := svc.ListMarketplace(adminCtx, ListMarketplaceInput{ProjectID: "prj_a"})
		return err
	})

	runCase(b, "GetMcpServer_Admin/Before_WithScopeTx", false, func(svc *CapabilityService) error {
		_, err := legacyBeforeGetMcpServer(adminCtx, svc, "mcp_t_open")
		return err
	})
	runCase(b, "GetMcpServer_Admin/After_WithScopeReadBatch", true, func(svc *CapabilityService) error {
		_, err := svc.GetMcpServer(adminCtx, "mcp_t_open")
		return err
	})
}
