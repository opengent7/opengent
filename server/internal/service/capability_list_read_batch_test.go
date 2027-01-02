package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type capListFakeDB struct {
	mu sync.Mutex

	projects         map[string]sqlc.Project
	instances        map[string]sqlc.AgentInstance
	userRoles        map[string]map[string]string
	skills           []sqlc.Skill
	skillVersions    []sqlc.SkillVersionNumbersRow
	mcps             []sqlc.McpServer
	plugins          []sqlc.AgentPlugin
	pluginVersions   []sqlc.PluginVersionNumbersRow
	instructions     []sqlc.Instruction
	subagents        []sqlc.Subagent
	assignments      []sqlc.CapabilityAssignment
	overrides        map[string][]sqlc.InstanceCapability
	securityPolicies map[string][]byte

	failByQuery map[string]error
	skipHistory bool

	queriesExecuted []string
	queries         atomic.Int64
}

func capListSQLName(query string) string {
	line, _, _ := strings.Cut(query, "\n")
	line = strings.TrimPrefix(line, "-- name: ")
	name, _, _ := strings.Cut(line, " ")
	return strings.TrimSpace(name)
}

func (d *capListFakeDB) record(name string) error {
	d.queries.Add(1)
	if !d.skipHistory {
		d.mu.Lock()
		d.queriesExecuted = append(d.queriesExecuted, name)
		d.mu.Unlock()
	}
	if d.failByQuery != nil {
		if err, ok := d.failByQuery[name]; ok {
			return err
		}
	}
	return nil
}

func (d *capListFakeDB) executedSnapshot() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.queriesExecuted)
}

func (d *capListFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in capListFakeDB: %s", query)
}

func (d *capListFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	name := capListSQLName(query)
	if err := d.record(name); err != nil {
		return nil, err
	}
	switch name {
	case "ListProjectRolesOfUser":
		tenantID, userID := args[0].(string), args[1].(string)
		roles := d.userRoles[tenantID+":"+userID]
		out := make([]sqlc.ListProjectRolesOfUserRow, 0, len(roles))
		for pid, role := range roles {
			out = append(out, sqlc.ListProjectRolesOfUserRow{ProjectID: pid, Role: role})
		}
		slices.SortFunc(out, func(a, b sqlc.ListProjectRolesOfUserRow) int {
			return strings.Compare(a.ProjectID, b.ProjectID)
		})
		return &structRows[sqlc.ListProjectRolesOfUserRow]{rows: out, idx: -1}, nil

	case "ListSkills":
		tenantID := args[0].(string)
		var out []sqlc.Skill
		for _, r := range d.skills {
			if r.TenantID == tenantID {
				out = append(out, r)
			}
		}
		return &structRows[sqlc.Skill]{rows: out, idx: -1}, nil

	case "SkillVersionNumbers":
		tenantID := args[0].(string)
		allowed := make(map[string]bool, len(d.skills))
		for _, r := range d.skills {
			if r.TenantID == tenantID {
				allowed[r.ID] = true
			}
		}
		var out []sqlc.SkillVersionNumbersRow
		for _, r := range d.skillVersions {
			if allowed[r.ID] {
				out = append(out, r)
			}
		}
		return &structRows[sqlc.SkillVersionNumbersRow]{rows: out, idx: -1}, nil

	case "ListMcpServers":
		tenantID := args[0].(string)
		var out []sqlc.McpServer
		for _, r := range d.mcps {
			if r.TenantID == tenantID {
				out = append(out, r)
			}
		}
		return &structRows[sqlc.McpServer]{rows: out, idx: -1}, nil

	case "ListAgentPlugins":
		tenantID := args[0].(string)
		var out []sqlc.AgentPlugin
		for _, r := range d.plugins {
			if r.TenantID == tenantID {
				out = append(out, r)
			}
		}
		return &structRows[sqlc.AgentPlugin]{rows: out, idx: -1}, nil

	case "PluginVersionNumbers":
		tenantID := args[0].(string)
		allowed := make(map[string]bool, len(d.plugins))
		for _, r := range d.plugins {
			if r.TenantID == tenantID {
				allowed[r.ID] = true
			}
		}
		var out []sqlc.PluginVersionNumbersRow
		for _, r := range d.pluginVersions {
			if allowed[r.ID] {
				out = append(out, r)
			}
		}
		return &structRows[sqlc.PluginVersionNumbersRow]{rows: out, idx: -1}, nil

	case "ListInstructions":
		tenantID := args[0].(string)
		var out []sqlc.Instruction
		for _, r := range d.instructions {
			if r.TenantID == tenantID {
				out = append(out, r)
			}
		}
		return &structRows[sqlc.Instruction]{rows: out, idx: -1}, nil

	case "ListSubagents":
		tenantID := args[0].(string)
		var out []sqlc.Subagent
		for _, r := range d.subagents {
			if r.TenantID == tenantID {
				out = append(out, r)
			}
		}
		return &structRows[sqlc.Subagent]{rows: out, idx: -1}, nil

	case "ListCapabilityAssignments":
		tenantID, projectID := args[0].(string), args[1].(string)
		var out []sqlc.CapabilityAssignment
		for _, r := range d.assignments {
			if r.TenantID == tenantID && (r.ProjectID == "" || r.ProjectID == projectID) {
				out = append(out, r)
			}
		}
		return &structRows[sqlc.CapabilityAssignment]{rows: out, idx: -1}, nil

	case "ListInstanceCapabilityOverrides":
		tenantID, instanceID := args[0].(string), args[1].(string)
		var out []sqlc.InstanceCapability
		for _, r := range d.overrides[tenantID+":"+instanceID] {
			if r.TenantID == tenantID && r.InstanceID == instanceID {
				out = append(out, r)
			}
		}
		return &structRows[sqlc.InstanceCapability]{rows: out, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query %q: %s", name, query)
	}
}

func (d *capListFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	name := capListSQLName(query)
	if err := d.record(name); err != nil {
		return errRow{err: err}
	}
	switch name {
	case "GetProject":
		tenantID, projectID := args[0].(string), args[1].(string)
		p, ok := d.projects[projectID]
		if !ok || p.TenantID != tenantID {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error {
			return scanStructFields(p, dest...)
		}}

	case "GetProjectMemberRole":
		tenantID, projectID, userID := args[0].(string), args[1].(string), args[2].(string)
		role, ok := d.userRoles[tenantID+":"+userID][projectID]
		if !ok || role == "" {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = role
			return nil
		}}

	case "GetInstance":
		tenantID, instanceID := args[0].(string), args[1].(string)
		inst, ok := d.instances[instanceID]
		if !ok || inst.TenantID != tenantID || inst.State == "purged" {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error {
			return scanStructFields(inst, dest...)
		}}

	case "GetTenantSecurityPolicy":
		tenantID := args[0].(string)
		raw, ok := d.securityPolicies[tenantID]
		if !ok {
			raw = []byte(`{}`)
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = slices.Clone(raw)
			return nil
		}}

	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow %q: %s", name, query)}
	}
}

type capListDispatchDBTX struct {
	db      sqlc.DBTX
	onQuery func(sql string) error
}

func (d *capListDispatchDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if d.onQuery != nil {
		if err := d.onQuery(sql); err != nil {
			return pgconn.CommandTag{}, err
		}
	}
	return d.db.Exec(ctx, sql, args...)
}

func (d *capListDispatchDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if d.onQuery != nil {
		if err := d.onQuery(sql); err != nil {
			return nil, err
		}
	}
	return d.db.Query(ctx, sql, args...)
}

func (d *capListDispatchDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if d.onQuery != nil {
		if err := d.onQuery(sql); err != nil {
			return errRow{err: err}
		}
	}
	return d.db.QueryRow(ctx, sql, args...)
}

type capListBatchStore struct {
	db                 *capListFakeDB
	rttDelay           time.Duration
	skipHistory        bool
	dispatchErrByQuery map[string]error

	mu                   sync.Mutex
	batchScopes          []store.Scope
	batchStepCounts      []int
	withScopeScopes      []store.Scope
	withScopeTxScopes    []store.Scope
	dispatchedQueryNames []string

	batchCalls        atomic.Int64
	withScopeCalls    atomic.Int64
	withScopeTxCalls  atomic.Int64
	readOnlyTxs       atomic.Int64
	readWriteTxs      atomic.Int64
	dispatchedQueries atomic.Int64
	rtts              atomic.Int64
}

func (s *capListBatchStore) chargeRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 && n > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *capListBatchStore) recordTxMode(readOnly bool) {
	if readOnly {
		s.readOnlyTxs.Add(1)
	} else {
		s.readWriteTxs.Add(1)
	}
}

func (s *capListBatchStore) recordDispatched(name string) {
	s.dispatchedQueries.Add(1)
	if s.skipHistory {
		return
	}
	s.mu.Lock()
	s.dispatchedQueryNames = append(s.dispatchedQueryNames, name)
	s.mu.Unlock()
}

func (s *capListBatchStore) dispatchedSnapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.dispatchedQueryNames)
}

func (s *capListBatchStore) dispatchedCount(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, q := range s.dispatchedQueryNames {
		if q == name {
			n++
		}
	}
	return n
}

func (s *capListBatchStore) dispatchedCountAny(names ...string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, q := range s.dispatchedQueryNames {
		if slices.Contains(names, q) {
			n++
		}
	}
	return n
}

func (s *capListBatchStore) dispatchCallback() func(sql string) error {
	return func(sql string) error {
		name := capListSQLName(sql)
		s.recordDispatched(name)
		s.chargeRTT(1)
		if s.dispatchErrByQuery != nil {
			if err, ok := s.dispatchErrByQuery[name]; ok {
				return err
			}
		}
		return nil
	}
}

func (s *capListBatchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *capListBatchStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *capListBatchStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.recordTxMode(scope.ReadOnly)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.chargeRTT(2)
	err := fn(sqlc.New(&capListDispatchDBTX{db: s.db, onQuery: s.dispatchCallback()}))
	s.chargeRTT(1)
	return err
}

func (s *capListBatchStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withScopeTxCalls.Add(1)
	s.recordTxMode(scope.ReadOnly)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScopes = append(s.withScopeTxScopes, scope)
		s.mu.Unlock()
	}
	s.chargeRTT(2)
	err := fn(sqlc.New(&capListDispatchDBTX{db: s.db, onQuery: s.dispatchCallback()}), nil)
	s.chargeRTT(1)
	return err
}

func (s *capListBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	s.recordTxMode(true)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}

	return storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		s.dispatchedQueries.Add(int64(len(captured)))
		if !s.skipHistory {
			s.mu.Lock()
			for _, cq := range captured {
				s.dispatchedQueryNames = append(s.dispatchedQueryNames, capListSQLName(cq.SQL))
			}
			s.mu.Unlock()
		}
		s.chargeRTT(1)
		if s.dispatchErrByQuery != nil {
			for _, cq := range captured {
				if err, ok := s.dispatchErrByQuery[capListSQLName(cq.SQL)]; ok {
					return err
				}
			}
		}
		return nil
	}, steps...)
}

type capListFallbackStore struct {
	inner *capListBatchStore
}

func (s *capListFallbackStore) Queries() *sqlc.Queries { return s.inner.Queries() }

func (s *capListFallbackStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.inner.WithTx(ctx, fn)
}

func (s *capListFallbackStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	return s.inner.WithScope(ctx, scope, fn)
}

func (s *capListFallbackStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.inner.WithScopeTx(ctx, scope, fn)
}

type capListStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *capListFakeDB) (Store, *capListBatchStore)
}

func capListStoreModes() []capListStoreMode {
	return []capListStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *capListFakeDB) (Store, *capListBatchStore) {
				st := &capListBatchStore{db: db}
				return st, st
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *capListFakeDB) (Store, *capListBatchStore) {
				inner := &capListBatchStore{db: db}
				return &capListFallbackStore{inner: inner}, inner
			},
		},
	}
}

func capListCtx(tenantID, userID, tenantRole string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID, IsSuperAdmin: superAdmin})
	return tenant.With(ctx, tenant.Scope{TenantID: tenantID, Role: tenantRole, SuperAdmin: superAdmin})
}

func runLegacyCapabilityListAssignments(ctx context.Context, s *CapabilityService, projectID string) ([]AssignmentView, error) {
	var out []AssignmentView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if err := s.assignmentAccess(ctx, q, a, projectID); err != nil {
			return err
		}
		items, err := tenantItems(ctx, q, a.tenantID)
		if err != nil {
			return err
		}
		modes, err := loadModes(ctx, q, a.tenantID, projectID)
		if err != nil {
			return err
		}
		for _, it := range items {
			if (projectID == "" && it.entry.Scope != "tenant") || (projectID != "" && it.entry.Scope == "project" && it.entry.ProjectID != projectID) {
				continue
			}
			out = append(out, assignmentView(it, projectID, modes[capKey(it.entry.Type, it.id)]))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list capability assignments: %w", err)
	}
	return out, nil
}

func runLegacyCapabilityListInstance(ctx context.Context, s *CapabilityService, instanceID string) (InstanceCapabilityList, error) {
	var out InstanceCapabilityList
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		inst, err := ownerOfInstance(ctx, q, a.tenantID, instanceID, a.p)
		if err != nil {
			return err
		}
		out, err = instanceCapabilityList(ctx, q, inst)
		return err
	})
	if err != nil {
		return InstanceCapabilityList{}, fmt.Errorf("list instance capabilities: %w", err)
	}
	return out, nil
}

var capListDataQueries = []string{
	"ListSkills",
	"SkillVersionNumbers",
	"ListMcpServers",
	"ListAgentPlugins",
	"PluginVersionNumbers",
	"ListInstructions",
	"ListSubagents",
	"ListCapabilityAssignments",
	"ListInstanceCapabilityOverrides",
	"GetTenantSecurityPolicy",
}

func newCapListFixtureDB(managedOnly bool) *capListFakeDB {
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC), Valid: true}
	secPolicy := []byte(`{"allow_member_capabilities":true}`)
	if managedOnly {
		secPolicy = []byte(`{"allow_member_capabilities":false}`)
	}
	mcpCfg, _ := json.Marshal(domain.MCPConfig{
		Remote: &domain.MCPRemote{URL: "https://mcp.example.com/sse", Transport: "streamable_http"},
	})

	return &capListFakeDB{
		projects: map[string]sqlc.Project{
			"prj_a":     {ID: "prj_a", TenantID: "ten_1", Name: "Project A", Slug: "prj-a", Status: "active"},
			"prj_b":     {ID: "prj_b", TenantID: "ten_1", Name: "Project B", Slug: "prj-b", Status: "active"},
			"prj_other": {ID: "prj_other", TenantID: "ten_2", Name: "Other Tenant Project", Slug: "prj-other", Status: "active"},
		},
		instances: map[string]sqlc.AgentInstance{
			"ins_member_a": {
				ID: "ins_member_a", TenantID: "ten_1", ProjectID: "prj_a", OwnerID: "usr_member_a", Name: "member-a-box", State: "running",
			},
			"ins_padmin_a": {
				ID: "ins_padmin_a", TenantID: "ten_1", ProjectID: "prj_a", OwnerID: "usr_padmin_a", Name: "padmin-a-box", State: "running",
			},
			"ins_tadmin_member": {
				ID: "ins_tadmin_member", TenantID: "ten_1", ProjectID: "prj_a", OwnerID: "usr_tadmin_member", Name: "tadmin-member-box", State: "running",
			},
			"ins_tadmin_nomem": {
				ID: "ins_tadmin_nomem", TenantID: "ten_1", ProjectID: "prj_a", OwnerID: "usr_tadmin_nomem", Name: "tadmin-nomem-box", State: "running",
			},
			"ins_root_member": {
				ID: "ins_root_member", TenantID: "ten_1", ProjectID: "prj_a", OwnerID: "usr_root_member", Name: "root-member-box", State: "running",
			},
			"ins_root_nomem": {
				ID: "ins_root_nomem", TenantID: "ten_1", ProjectID: "prj_a", OwnerID: "usr_root_nomem", Name: "root-nomem-box", State: "running",
			},
			"ins_revoked_member": {
				ID: "ins_revoked_member", TenantID: "ten_1", ProjectID: "prj_a", OwnerID: "usr_nonmember", Name: "revoked-member-box", State: "running",
			},
			"ins_auditor_a": {
				ID: "ins_auditor_a", TenantID: "ten_1", ProjectID: "prj_a", OwnerID: "usr_auditor_a", Name: "auditor-a-box", State: "running",
			},
			"ins_deleted_a": {
				ID: "ins_deleted_a", TenantID: "ten_1", ProjectID: "prj_a", OwnerID: "usr_member_a", Name: "deleted-a-box", State: "deleted",
			},
			"ins_purged_a": {
				ID: "ins_purged_a", TenantID: "ten_1", ProjectID: "prj_a", OwnerID: "usr_member_a", Name: "purged-a-box", State: "purged",
			},
			"ins_other_tenant": {
				ID: "ins_other_tenant", TenantID: "ten_2", ProjectID: "prj_other", OwnerID: "usr_member_a", Name: "other-tenant-box", State: "running",
			},
		},
		userRoles: map[string]map[string]string{
			"ten_1:usr_root_member":   {"prj_a": authz.ProjectAdmin},
			"ten_1:usr_tadmin_member": {"prj_a": authz.ProjectMember},
			"ten_1:usr_padmin_a":      {"prj_a": authz.ProjectAdmin},
			"ten_1:usr_member_a":      {"prj_a": authz.ProjectMember},
			"ten_1:usr_member_b":      {"prj_b": authz.ProjectMember},
			"ten_1:usr_auditor_a":     {"prj_a": authz.ProjectMember},
			"ten_1:usr_auditor_pa":    {"prj_a": authz.ProjectAdmin},
			"ten_1:usr_weird":         {"prj_a": "weird_role"},
			"ten_1:usr_nonmember":     {},
		},
		skills: []sqlc.Skill{
			{
				ID: "skl_t_pub", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "tenant-skill-pub",
				Status: domain.CapabilityActive, CurrentVersionID: text("skv_1"), CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "skl_t_unpub", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "tenant-skill-unpub",
				Status: domain.CapabilityActive, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "skl_p_a", TenantID: "ten_1", Scope: "project", ProjectID: "prj_a", Name: "project-a-skill",
				Status: domain.CapabilityActive, CurrentVersionID: text("skv_2"), CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "skl_p_b", TenantID: "ten_1", Scope: "project", ProjectID: "prj_b", Name: "project-b-skill",
				Status: domain.CapabilityActive, CurrentVersionID: text("skv_3"), CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "skl_other", TenantID: "ten_2", Scope: "tenant", ProjectID: "", Name: "other-tenant-skill",
				Status: domain.CapabilityActive, CurrentVersionID: text("skv_other"), CreatedAt: now, UpdatedAt: now,
			},
		},
		skillVersions: []sqlc.SkillVersionNumbersRow{
			{ID: "skl_t_pub", Version: 7},
			{ID: "skl_p_a", Version: 4},
			{ID: "skl_p_b", Version: 9},
		},
		mcps: []sqlc.McpServer{
			{
				ID: "mcp_t_1", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "tenant-mcp",
				Kind: "remote", Config: mcpCfg, ConfigVersion: 5, Status: domain.CapabilityActive, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "mcp_p_a", TenantID: "ten_1", Scope: "project", ProjectID: "prj_a", Name: "project-a-mcp",
				Kind: "remote", Config: mcpCfg, ConfigVersion: 2, Status: domain.CapabilityActive, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "mcp_p_b", TenantID: "ten_1", Scope: "project", ProjectID: "prj_b", Name: "project-b-mcp",
				Kind: "remote", Config: mcpCfg, ConfigVersion: 3, Status: domain.CapabilityActive, CreatedAt: now, UpdatedAt: now,
			},
		},
		plugins: []sqlc.AgentPlugin{
			{
				ID: "plg_t_1", TenantID: "ten_1", Name: "tenant-plugin", Agent: "claude_code",
				Status: domain.CapabilityActive, CurrentVersionID: text("plv_1"), CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "plg_t_blocked", TenantID: "ten_1", Name: "blocked-plugin", Agent: "claude_code",
				Status: domain.CapabilityBlocked, CurrentVersionID: text("plv_2"), CreatedAt: now, UpdatedAt: now,
			},
		},
		pluginVersions: []sqlc.PluginVersionNumbersRow{
			{ID: "plg_t_1", Version: 11},
			{ID: "plg_t_blocked", Version: 2},
		},
		instructions: []sqlc.Instruction{
			{
				ID: "ins_cap_t", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "tenant-instr",
				Content: "hello", Version: 3, Status: domain.CapabilityActive, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "ins_cap_pa", TenantID: "ten_1", Scope: "project", ProjectID: "prj_a", Name: "project-a-instr",
				Content: "world", Version: 6, Status: domain.CapabilityActive, CreatedAt: now, UpdatedAt: now,
			},
		},
		subagents: []sqlc.Subagent{
			{
				ID: "sub_t_1", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "  Tenant-Sub  ",
				Prompt: "be helpful", Version: 8, Status: domain.CapabilityActive, CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "sub_p_a", TenantID: "ten_1", Scope: "project", ProjectID: "prj_a", Name: "project-a-sub",
				Prompt: "project help", Version: 2, Status: domain.CapabilityActive, CreatedAt: now, UpdatedAt: now,
			},
		},
		assignments: []sqlc.CapabilityAssignment{
			{TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilitySkill, CapabilityID: "skl_t_pub", Mode: domain.ModeOptional},
			{TenantID: "ten_1", ProjectID: "prj_a", CapabilityType: domain.CapabilitySkill, CapabilityID: "skl_t_pub", Mode: domain.ModeDefault},
			{TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_t_1", Mode: domain.ModeOptional},
			{TenantID: "ten_1", ProjectID: "prj_a", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_p_a", Mode: domain.ModeOptional},
			{TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilityPlugin, CapabilityID: "plg_t_1", Mode: domain.ModeDefault},
			{TenantID: "ten_1", ProjectID: "prj_a", CapabilityType: domain.CapabilityInstruction, CapabilityID: "ins_cap_t", Mode: domain.ModeDisabled},
			{TenantID: "ten_1", ProjectID: "prj_b", CapabilityType: domain.CapabilitySkill, CapabilityID: "skl_t_pub", Mode: domain.ModeDisabled},
		},
		overrides: map[string][]sqlc.InstanceCapability{
			"ten_1:ins_member_a": {
				{TenantID: "ten_1", InstanceID: "ins_member_a", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_t_1", Enabled: true},
				{TenantID: "ten_1", InstanceID: "ins_member_a", CapabilityType: domain.CapabilitySkill, CapabilityID: "skl_t_pub", Enabled: false},
			},
			"ten_1:ins_tadmin_member": {
				{TenantID: "ten_1", InstanceID: "ins_tadmin_member", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_p_a", Enabled: true},
			},
		},
		securityPolicies: map[string][]byte{
			"ten_1": secPolicy,
		},
	}
}

func TestCapabilityServiceListAssignmentsReadBatch(t *testing.T) {
	t.Parallel()

	expectedDataQueries := []string{
		"ListSkills",
		"ListMcpServers",
		"ListAgentPlugins",
		"ListInstructions",
		"ListSubagents",
		"ListCapabilityAssignments",
	}

	t.Run("AuthorizedParityAndNoVersionQueries", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name            string
			userID          string
			tenantRole      string
			superAdmin      bool
			projectID       string
			emptyTenant     bool
			wantBatchRTTs   int64
			wantStepCounts  []int
			wantScopes      []store.Scope
			wantDispatched  []string
			wantLegacyRTTs  int64
			wantLegacyQuery int64
		}{
			{
				name:           "tenant_scope_super_admin",
				userID:         "usr_root_nomem",
				superAdmin:     true,
				projectID:      "",
				wantBatchRTTs:  1,
				wantStepCounts: []int{6},
				wantScopes: []store.Scope{
					{TenantID: "ten_1", UserID: "usr_root_nomem", ReadOnly: true, RepeatableRead: true},
				},
				wantDispatched:  expectedDataQueries,
				wantLegacyRTTs:  12,
				wantLegacyQuery: 9,
			},
			{
				name:           "tenant_scope_tenant_admin",
				userID:         "usr_tadmin_nomem",
				tenantRole:     authz.TenantAdmin,
				projectID:      "",
				wantBatchRTTs:  1,
				wantStepCounts: []int{6},
				wantScopes: []store.Scope{
					{TenantID: "ten_1", UserID: "usr_tadmin_nomem", ReadOnly: true, RepeatableRead: true},
				},
				wantDispatched:  expectedDataQueries,
				wantLegacyRTTs:  12,
				wantLegacyQuery: 9,
			},
			{
				name:           "tenant_scope_empty_catalog",
				userID:         "usr_tadmin_nomem",
				tenantRole:     authz.TenantAdmin,
				projectID:      "",
				emptyTenant:    true,
				wantBatchRTTs:  1,
				wantStepCounts: []int{6},
				wantScopes: []store.Scope{
					{TenantID: "ten_1", UserID: "usr_tadmin_nomem", ReadOnly: true, RepeatableRead: true},
				},
				wantDispatched:  expectedDataQueries,
				wantLegacyRTTs:  12,
				wantLegacyQuery: 9,
			},
			{
				name:           "project_scope_super_admin_skips_role_lookup",
				userID:         "usr_root_nomem",
				superAdmin:     true,
				projectID:      "prj_a",
				wantBatchRTTs:  2,
				wantStepCounts: []int{1, 6},
				wantScopes: []store.Scope{
					{TenantID: "ten_1", UserID: "usr_root_nomem", ReadOnly: true, RepeatableRead: false},
					{TenantID: "ten_1", UserID: "usr_root_nomem", ReadOnly: true, RepeatableRead: true},
				},
				wantDispatched:  append([]string{"GetProject"}, expectedDataQueries...),
				wantLegacyRTTs:  14,
				wantLegacyQuery: 11,
			},
			{
				name:           "project_scope_tenant_admin_no_membership_skips_role_lookup",
				userID:         "usr_tadmin_nomem",
				tenantRole:     authz.TenantAdmin,
				projectID:      "prj_a",
				wantBatchRTTs:  2,
				wantStepCounts: []int{1, 6},
				wantScopes: []store.Scope{
					{TenantID: "ten_1", UserID: "usr_tadmin_nomem", ReadOnly: true, RepeatableRead: false},
					{TenantID: "ten_1", UserID: "usr_tadmin_nomem", ReadOnly: true, RepeatableRead: true},
				},
				wantDispatched:  append([]string{"GetProject"}, expectedDataQueries...),
				wantLegacyRTTs:  14,
				wantLegacyQuery: 11,
			},
			{
				name:           "project_scope_member_project_admin",
				userID:         "usr_padmin_a",
				tenantRole:     authz.Member,
				projectID:      "prj_a",
				wantBatchRTTs:  2,
				wantStepCounts: []int{2, 6},
				wantScopes: []store.Scope{
					{TenantID: "ten_1", UserID: "usr_padmin_a", ReadOnly: true, RepeatableRead: true},
					{TenantID: "ten_1", UserID: "usr_padmin_a", ReadOnly: true, RepeatableRead: true},
				},
				wantDispatched:  append([]string{"GetProject", "GetProjectMemberRole"}, expectedDataQueries...),
				wantLegacyRTTs:  14,
				wantLegacyQuery: 11,
			},
			{
				name:           "project_scope_auditor_project_admin",
				userID:         "usr_auditor_pa",
				tenantRole:     authz.Auditor,
				projectID:      "prj_a",
				wantBatchRTTs:  2,
				wantStepCounts: []int{2, 6},
				wantScopes: []store.Scope{
					{TenantID: "ten_1", UserID: "usr_auditor_pa", ReadOnly: true, RepeatableRead: true},
					{TenantID: "ten_1", UserID: "usr_auditor_pa", ReadOnly: true, RepeatableRead: true},
				},
				wantDispatched:  append([]string{"GetProject", "GetProjectMemberRole"}, expectedDataQueries...),
				wantLegacyRTTs:  14,
				wantLegacyQuery: 11,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := capListCtx("ten_1", tc.userID, tc.tenantRole, tc.superAdmin)
				makeDB := func() *capListFakeDB {
					db := newCapListFixtureDB(false)
					if tc.emptyTenant {
						db.skills = nil
						db.mcps = nil
						db.plugins = nil
						db.instructions = nil
						db.subagents = nil
						db.assignments = nil
					}
					return db
				}

				legacyDB := makeDB()
				legacySt := &capListBatchStore{db: legacyDB}
				legacyOut, err := runLegacyCapabilityListAssignments(ctx, NewCapabilityService(legacySt, nil, nil, nil, nil), tc.projectID)
				require.NoError(t, err)
				require.Equal(t, tc.wantLegacyRTTs, legacySt.rtts.Load())
				require.Equal(t, tc.wantLegacyQuery, legacySt.dispatchedQueries.Load())
				require.Equal(t, int64(1), legacySt.readWriteTxs.Load())

				results := make(map[string][]AssignmentView, 2)
				for _, mode := range capListStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := makeDB()
						st, baseSt := mode.make(db)
						got, err := NewCapabilityService(st, nil, nil, nil, nil).ListAssignments(ctx, tc.projectID)
						require.NoError(t, err)
						require.Equal(t, legacyOut, got)
						results[mode.name] = got

						require.Equal(t, int64(0), baseSt.readWriteTxs.Load(), "read path must never open RW tx")
						require.Equal(t, int64(0), baseSt.withScopeTxCalls.Load())
						require.Equal(t, 0, baseSt.dispatchedCount("ListProjectRolesOfUser"))
						require.Equal(t, 0, baseSt.dispatchedCount("SkillVersionNumbers"))
						require.Equal(t, 0, baseSt.dispatchedCount("PluginVersionNumbers"))
						require.Equal(t, tc.wantDispatched, baseSt.dispatchedSnapshot())
						require.Equal(t, tc.wantDispatched, db.executedSnapshot())

						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, baseSt.rtts.Load())
							require.Equal(t, tc.wantBatchRTTs, baseSt.batchCalls.Load())
							require.Equal(t, tc.wantBatchRTTs, baseSt.readOnlyTxs.Load())
							require.Equal(t, tc.wantStepCounts, baseSt.batchStepCounts)
							require.Equal(t, tc.wantScopes, baseSt.batchScopes)
						} else {
							require.Equal(t, int64(0), baseSt.batchCalls.Load())
							require.Equal(t, tc.wantBatchRTTs, baseSt.withScopeCalls.Load())
							require.Equal(t, tc.wantBatchRTTs, baseSt.readOnlyTxs.Load())
							require.Equal(t, tc.wantScopes, baseSt.withScopeScopes)
						}
					})
				}
				require.Equal(t, results["WithScopeReadBatch"], results["FallbackWithScope"])
			})
		}
	})

	t.Run("AuthAndVisibilityGuardsZeroDataQueries", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name                   string
			ctx                    context.Context
			projectID              string
			wantCode               errs.Code
			wantErrSubstr          string
			wantBatchRTTs          int64
			wantDispatchedBatch    []string
			wantDispatchedFallback []string
			wantExecuted           []string
		}{
			{
				name:          "missing_context_tenant_scope",
				ctx:           context.Background(),
				projectID:     "",
				wantErrSubstr: "tenant scope missing from context",
				wantBatchRTTs: 0,
			},
			{
				name:          "missing_context_project_scope",
				ctx:           context.Background(),
				projectID:     "prj_a",
				wantErrSubstr: "tenant scope missing from context",
				wantBatchRTTs: 0,
			},
			{
				name:          "empty_tenant_role_tenant_scope",
				ctx:           capListCtx("ten_1", "usr_outside", "", false),
				projectID:     "",
				wantCode:      errs.CodeNotFound,
				wantBatchRTTs: 0,
			},
			{
				name:          "empty_tenant_role_project_scope",
				ctx:           capListCtx("ten_1", "usr_outside", "", false),
				projectID:     "prj_a",
				wantCode:      errs.CodeNotFound,
				wantBatchRTTs: 0,
			},
			{
				name:          "unknown_tenant_role_tenant_scope",
				ctx:           capListCtx("ten_1", "usr_outside", "guest", false),
				projectID:     "",
				wantCode:      errs.CodePermissionDenied,
				wantBatchRTTs: 0,
			},
			{
				name:          "unknown_tenant_role_project_scope",
				ctx:           capListCtx("ten_1", "usr_outside", "guest", false),
				projectID:     "prj_a",
				wantCode:      errs.CodePermissionDenied,
				wantBatchRTTs: 0,
			},
			{
				name:          "tenant_scope_denied_for_project_admin_zero_queries",
				ctx:           capListCtx("ten_1", "usr_padmin_a", authz.Member, false),
				projectID:     "",
				wantCode:      errs.CodePermissionDenied,
				wantBatchRTTs: 0,
			},
			{
				name:          "tenant_scope_denied_for_project_member_zero_queries",
				ctx:           capListCtx("ten_1", "usr_member_a", authz.Member, false),
				projectID:     "",
				wantCode:      errs.CodePermissionDenied,
				wantBatchRTTs: 0,
			},
			{
				name:          "tenant_scope_denied_for_auditor_zero_queries",
				ctx:           capListCtx("ten_1", "usr_auditor_pa", authz.Auditor, false),
				projectID:     "",
				wantCode:      errs.CodePermissionDenied,
				wantBatchRTTs: 0,
			},
			{
				name:                   "project_scope_super_admin_missing_project",
				ctx:                    capListCtx("ten_1", "usr_root_nomem", "", true),
				projectID:              "prj_missing",
				wantCode:               errs.CodeNotFound,
				wantBatchRTTs:          1,
				wantDispatchedBatch:    []string{"GetProject"},
				wantDispatchedFallback: []string{"GetProject"},
				wantExecuted:           []string{"GetProject"},
			},
			{
				name:                   "project_scope_super_admin_cross_tenant_project",
				ctx:                    capListCtx("ten_1", "usr_root_nomem", "", true),
				projectID:              "prj_other",
				wantCode:               errs.CodeNotFound,
				wantBatchRTTs:          1,
				wantDispatchedBatch:    []string{"GetProject"},
				wantDispatchedFallback: []string{"GetProject"},
				wantExecuted:           []string{"GetProject"},
			},
			{
				name:                   "project_scope_tenant_admin_missing_project",
				ctx:                    capListCtx("ten_1", "usr_tadmin_nomem", authz.TenantAdmin, false),
				projectID:              "prj_missing",
				wantCode:               errs.CodeNotFound,
				wantBatchRTTs:          1,
				wantDispatchedBatch:    []string{"GetProject"},
				wantDispatchedFallback: []string{"GetProject"},
				wantExecuted:           []string{"GetProject"},
			},
			{
				name:                   "project_scope_member_missing_project",
				ctx:                    capListCtx("ten_1", "usr_member_a", authz.Member, false),
				projectID:              "prj_missing",
				wantCode:               errs.CodeNotFound,
				wantBatchRTTs:          1,
				wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
				wantDispatchedFallback: []string{"GetProject"},
				wantExecuted:           []string{"GetProject"},
			},
			{
				name:                   "project_scope_member_cross_tenant_project",
				ctx:                    capListCtx("ten_1", "usr_member_a", authz.Member, false),
				projectID:              "prj_other",
				wantCode:               errs.CodeNotFound,
				wantBatchRTTs:          1,
				wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
				wantDispatchedFallback: []string{"GetProject"},
				wantExecuted:           []string{"GetProject"},
			},
			{
				name:                   "project_scope_non_member_hidden_project",
				ctx:                    capListCtx("ten_1", "usr_nonmember", authz.Member, false),
				projectID:              "prj_a",
				wantCode:               errs.CodeNotFound,
				wantBatchRTTs:          1,
				wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
				wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole"},
				wantExecuted:           []string{"GetProject", "GetProjectMemberRole"},
			},
			{
				name:                   "project_scope_other_project_member_hidden_project",
				ctx:                    capListCtx("ten_1", "usr_member_b", authz.Member, false),
				projectID:              "prj_a",
				wantCode:               errs.CodeNotFound,
				wantBatchRTTs:          1,
				wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
				wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole"},
				wantExecuted:           []string{"GetProject", "GetProjectMemberRole"},
			},
			{
				name:                   "project_scope_project_member_forbidden",
				ctx:                    capListCtx("ten_1", "usr_member_a", authz.Member, false),
				projectID:              "prj_a",
				wantCode:               errs.CodePermissionDenied,
				wantBatchRTTs:          1,
				wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
				wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole"},
				wantExecuted:           []string{"GetProject", "GetProjectMemberRole"},
			},
			{
				name:                   "project_scope_auditor_project_member_forbidden",
				ctx:                    capListCtx("ten_1", "usr_auditor_a", authz.Auditor, false),
				projectID:              "prj_a",
				wantCode:               errs.CodePermissionDenied,
				wantBatchRTTs:          1,
				wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
				wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole"},
				wantExecuted:           []string{"GetProject", "GetProjectMemberRole"},
			},
			{
				name:                   "project_scope_unrecognized_project_role_preserves_project_read_action",
				ctx:                    capListCtx("ten_1", "usr_weird", authz.Member, false),
				projectID:              "prj_a",
				wantCode:               errs.CodePermissionDenied,
				wantBatchRTTs:          1,
				wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
				wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole"},
				wantExecuted:           []string{"GetProject", "GetProjectMemberRole"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				legacyDB := newCapListFixtureDB(false)
				legacySt := &capListBatchStore{db: legacyDB}
				_, legacyErr := runLegacyCapabilityListAssignments(tc.ctx, NewCapabilityService(legacySt, nil, nil, nil, nil), tc.projectID)
				require.Error(t, legacyErr)
				legacyAppErr := errs.From(legacyErr)

				for _, mode := range capListStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newCapListFixtureDB(false)
						st, baseSt := mode.make(db)
						out, err := NewCapabilityService(st, nil, nil, nil, nil).ListAssignments(tc.ctx, tc.projectID)
						require.Error(t, err)
						require.Nil(t, out)
						require.NotErrorIs(t, err, storetest.ErrBatchQueued)
						require.Equal(t, legacyErr.Error(), err.Error())
						require.Equal(t, legacyAppErr.Code, errs.From(err).Code)
						require.Equal(t, legacyAppErr.Details, errs.From(err).Details)
						if tc.wantCode != "" {
							require.Equal(t, tc.wantCode, errs.From(err).Code)
						}
						if tc.wantErrSubstr != "" {
							require.Contains(t, err.Error(), tc.wantErrSubstr)
						}

						require.Equal(t, 0, baseSt.dispatchedCountAny(capListDataQueries...), "denied/missing request must dispatch 0 capability data queries")
						require.Equal(t, int64(0), baseSt.readWriteTxs.Load())
						require.Equal(t, tc.wantExecuted, db.executedSnapshot())
						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, baseSt.rtts.Load())
							require.Equal(t, tc.wantDispatchedBatch, baseSt.dispatchedSnapshot())
						} else {
							require.Equal(t, tc.wantDispatchedFallback, baseSt.dispatchedSnapshot())
						}
					})
				}
			})
		}
	})

	t.Run("ErrorAndStage2DispatchPrecedence", func(t *testing.T) {
		t.Parallel()
		getProjErr := errors.New("get project failed")
		roleErr := errors.New("get role failed")
		stage2DispatchErr := errors.New("stage 2 dispatch failed")
		subagentErr := errors.New("list subagents failed")

		cases := []struct {
			name               string
			userID             string
			tenantRole         string
			superAdmin         bool
			projectID          string
			failByQuery        map[string]error
			dispatchErrByQuery map[string]error
			wantErr            error
			wantCode           errs.Code
			wantBatchRTTs      int64
			wantDataDispatches int
		}{
			{
				name:               "stage1_get_project_error_beats_role_and_skips_stage2",
				userID:             "usr_padmin_a",
				tenantRole:         authz.Member,
				projectID:          "prj_a",
				failByQuery:        map[string]error{"GetProject": getProjErr, "GetProjectMemberRole": roleErr},
				dispatchErrByQuery: map[string]error{"ListSkills": stage2DispatchErr},
				wantErr:            getProjErr,
				wantBatchRTTs:      1,
				wantDataDispatches: 0,
			},
			{
				name:               "stage1_missing_project_beats_role_error_and_skips_stage2",
				userID:             "usr_padmin_a",
				tenantRole:         authz.Member,
				projectID:          "prj_missing",
				failByQuery:        map[string]error{"GetProjectMemberRole": roleErr},
				dispatchErrByQuery: map[string]error{"ListSkills": stage2DispatchErr},
				wantCode:           errs.CodeNotFound,
				wantBatchRTTs:      1,
				wantDataDispatches: 0,
			},
			{
				name:               "stage1_role_error_skips_stage2_dispatch",
				userID:             "usr_padmin_a",
				tenantRole:         authz.Member,
				projectID:          "prj_a",
				failByQuery:        map[string]error{"GetProjectMemberRole": roleErr},
				dispatchErrByQuery: map[string]error{"ListSkills": stage2DispatchErr},
				wantErr:            roleErr,
				wantBatchRTTs:      1,
				wantDataDispatches: 0,
			},
			{
				name:               "stage1_project_member_denied_skips_stage2_dispatch",
				userID:             "usr_member_a",
				tenantRole:         authz.Member,
				projectID:          "prj_a",
				dispatchErrByQuery: map[string]error{"ListSkills": stage2DispatchErr},
				wantCode:           errs.CodePermissionDenied,
				wantBatchRTTs:      1,
				wantDataDispatches: 0,
			},
			{
				name:               "stage1_super_admin_missing_project_skips_stage2_dispatch",
				userID:             "usr_root_nomem",
				superAdmin:         true,
				projectID:          "prj_missing",
				dispatchErrByQuery: map[string]error{"ListSkills": stage2DispatchErr},
				wantCode:           errs.CodeNotFound,
				wantBatchRTTs:      1,
				wantDataDispatches: 0,
			},
			{
				name:               "stage1_tenant_admin_get_project_error_skips_stage2_dispatch",
				userID:             "usr_tadmin_nomem",
				tenantRole:         authz.TenantAdmin,
				projectID:          "prj_a",
				failByQuery:        map[string]error{"GetProject": getProjErr},
				dispatchErrByQuery: map[string]error{"ListSkills": stage2DispatchErr},
				wantErr:            getProjErr,
				wantBatchRTTs:      1,
				wantDataDispatches: 0,
			},
			{
				name:               "authorized_project_admin_propagates_stage2_dispatch_error",
				userID:             "usr_padmin_a",
				tenantRole:         authz.Member,
				projectID:          "prj_a",
				dispatchErrByQuery: map[string]error{"ListSkills": stage2DispatchErr},
				wantErr:            stage2DispatchErr,
				wantBatchRTTs:      2,
				wantDataDispatches: 6,
			},
			{
				name:               "authorized_tenant_admin_project_scope_propagates_stage2_dispatch_error",
				userID:             "usr_tadmin_nomem",
				tenantRole:         authz.TenantAdmin,
				projectID:          "prj_a",
				dispatchErrByQuery: map[string]error{"ListSkills": stage2DispatchErr},
				wantErr:            stage2DispatchErr,
				wantBatchRTTs:      2,
				wantDataDispatches: 6,
			},
			{
				name:               "authorized_super_admin_project_scope_propagates_stage2_query_error",
				userID:             "usr_root_nomem",
				superAdmin:         true,
				projectID:          "prj_a",
				failByQuery:        map[string]error{"ListSubagents": subagentErr},
				wantErr:            subagentErr,
				wantBatchRTTs:      2,
				wantDataDispatches: 6,
			},
			{
				name:               "authorized_tenant_scope_propagates_data_dispatch_error",
				userID:             "usr_tadmin_nomem",
				tenantRole:         authz.TenantAdmin,
				projectID:          "",
				dispatchErrByQuery: map[string]error{"ListSkills": stage2DispatchErr},
				wantErr:            stage2DispatchErr,
				wantBatchRTTs:      1,
				wantDataDispatches: 6,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := capListCtx("ten_1", tc.userID, tc.tenantRole, tc.superAdmin)
				errTexts := make(map[string]string, 2)
				for _, mode := range capListStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newCapListFixtureDB(false)
						db.failByQuery = tc.failByQuery
						st, baseSt := mode.make(db)
						baseSt.dispatchErrByQuery = tc.dispatchErrByQuery
						out, err := NewCapabilityService(st, nil, nil, nil, nil).ListAssignments(ctx, tc.projectID)
						require.Error(t, err)
						require.Nil(t, out)
						require.NotErrorIs(t, err, storetest.ErrBatchQueued)
						require.Contains(t, err.Error(), "list capability assignments:")
						if tc.wantErr != nil {
							require.ErrorIs(t, err, tc.wantErr)
						}
						if tc.wantCode != "" {
							require.Equal(t, tc.wantCode, errs.From(err).Code)
						}
						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, baseSt.rtts.Load())
							require.Equal(t, tc.wantDataDispatches, baseSt.dispatchedCountAny(capListDataQueries...))
						} else if tc.wantDataDispatches == 0 {
							require.Equal(t, 0, baseSt.dispatchedCountAny(capListDataQueries...))
						}
						errTexts[mode.name] = err.Error()
					})
				}
				require.Equal(t, errTexts["WithScopeReadBatch"], errTexts["FallbackWithScope"])
			})
		}
	})
}

func TestCapabilityServiceListInstanceReadBatch(t *testing.T) {
	t.Parallel()

	expectedStage3Queries := []string{
		"ListSkills",
		"SkillVersionNumbers",
		"ListMcpServers",
		"ListAgentPlugins",
		"PluginVersionNumbers",
		"ListInstructions",
		"ListSubagents",
		"ListCapabilityAssignments",
		"ListInstanceCapabilityOverrides",
		"GetTenantSecurityPolicy",
	}
	expectedAllDispatched := append([]string{"GetInstance", "GetProjectMemberRole"}, expectedStage3Queries...)

	t.Run("AuthorizedOwnerParityAndVersionsPopulated", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name        string
			userID      string
			tenantRole  string
			superAdmin  bool
			instanceID  string
			managedOnly bool
			emptyCaps   bool
		}{
			{
				name:       "super_admin_owner_with_project_admin_role",
				userID:     "usr_root_member",
				superAdmin: true,
				instanceID: "ins_root_member",
			},
			{
				name:        "tenant_admin_owner_with_project_member_role_managed_only",
				userID:      "usr_tadmin_member",
				tenantRole:  authz.TenantAdmin,
				instanceID:  "ins_tadmin_member",
				managedOnly: true,
			},
			{
				name:       "member_owner_with_project_admin_role",
				userID:     "usr_padmin_a",
				tenantRole: authz.Member,
				instanceID: "ins_padmin_a",
			},
			{
				name:       "member_owner_with_project_member_role",
				userID:     "usr_member_a",
				tenantRole: authz.Member,
				instanceID: "ins_member_a",
			},
			{
				name:       "auditor_owner_with_project_member_role",
				userID:     "usr_auditor_a",
				tenantRole: authz.Auditor,
				instanceID: "ins_auditor_a",
			},
			{
				name:       "soft_deleted_non_purged_instance_owner_parity",
				userID:     "usr_member_a",
				tenantRole: authz.Member,
				instanceID: "ins_deleted_a",
			},
			{
				name:       "empty_capabilities_non_nil_slice_parity",
				userID:     "usr_member_a",
				tenantRole: authz.Member,
				instanceID: "ins_member_a",
				emptyCaps:  true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := capListCtx("ten_1", tc.userID, tc.tenantRole, tc.superAdmin)
				makeDB := func() *capListFakeDB {
					db := newCapListFixtureDB(tc.managedOnly)
					if tc.emptyCaps {
						db.skills = nil
						db.skillVersions = nil
						db.mcps = nil
						db.plugins = nil
						db.pluginVersions = nil
						db.instructions = nil
						db.subagents = nil
						db.assignments = nil
						db.overrides = nil
					}
					return db
				}

				legacyDB := makeDB()
				legacySt := &capListBatchStore{db: legacyDB}
				legacyOut, err := runLegacyCapabilityListInstance(ctx, NewCapabilityService(legacySt, nil, nil, nil, nil), tc.instanceID)
				require.NoError(t, err)
				require.Equal(t, int64(16), legacySt.rtts.Load())
				require.Equal(t, int64(13), legacySt.dispatchedQueries.Load())
				require.Equal(t, int64(1), legacySt.readWriteTxs.Load())

				wantScopes := []store.Scope{
					{TenantID: "ten_1", UserID: tc.userID, ReadOnly: true, RepeatableRead: false},
					{TenantID: "ten_1", UserID: tc.userID, ReadOnly: true, RepeatableRead: false},
					{TenantID: "ten_1", UserID: tc.userID, ReadOnly: true, RepeatableRead: true},
				}

				results := make(map[string]InstanceCapabilityList, 2)
				for _, mode := range capListStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := makeDB()
						st, baseSt := mode.make(db)
						got, err := NewCapabilityService(st, nil, nil, nil, nil).ListInstance(ctx, tc.instanceID)
						require.NoError(t, err)
						require.Equal(t, legacyOut, got)
						require.Equal(t, tc.managedOnly, got.ManagedOnly)
						require.NotNil(t, got.Items)
						if !tc.emptyCaps {
							versionsByKey := make(map[string]int32, len(got.Items))
							for _, item := range got.Items {
								versionsByKey[capKey(item.Type, item.ID)] = item.Version
							}
							require.Equal(t, int32(7), versionsByKey[capKey(domain.CapabilitySkill, "skl_t_pub")])
							require.Equal(t, int32(4), versionsByKey[capKey(domain.CapabilitySkill, "skl_p_a")])
							require.Equal(t, int32(11), versionsByKey[capKey(domain.CapabilityPlugin, "plg_t_1")])
							require.Equal(t, int32(5), versionsByKey[capKey(domain.CapabilityMCP, "mcp_t_1")])
							require.Equal(t, int32(6), versionsByKey[capKey(domain.CapabilityInstruction, "ins_cap_pa")])
							require.Equal(t, int32(8), versionsByKey[capKey(domain.CapabilitySubagent, "sub_t_1")])
						}
						results[mode.name] = got

						require.Equal(t, int64(0), baseSt.readWriteTxs.Load())
						require.Equal(t, int64(0), baseSt.withScopeTxCalls.Load())
						require.Equal(t, 0, baseSt.dispatchedCount("ListProjectRolesOfUser"))
						require.Equal(t, 1, baseSt.dispatchedCount("SkillVersionNumbers"))
						require.Equal(t, 1, baseSt.dispatchedCount("PluginVersionNumbers"))
						require.Equal(t, expectedAllDispatched, baseSt.dispatchedSnapshot())
						require.Equal(t, expectedAllDispatched, db.executedSnapshot())

						if mode.usesBatch {
							require.Equal(t, int64(3), baseSt.rtts.Load())
							require.Equal(t, int64(3), baseSt.batchCalls.Load())
							require.Equal(t, int64(3), baseSt.readOnlyTxs.Load())
							require.Equal(t, []int{1, 1, 10}, baseSt.batchStepCounts)
							require.Equal(t, wantScopes, baseSt.batchScopes)
						} else {
							require.Equal(t, int64(0), baseSt.batchCalls.Load())
							require.Equal(t, int64(3), baseSt.withScopeCalls.Load())
							require.Equal(t, int64(3), baseSt.readOnlyTxs.Load())
							require.Equal(t, wantScopes, baseSt.withScopeScopes)
						}
					})
				}
				require.Equal(t, results["WithScopeReadBatch"], results["FallbackWithScope"])
			})
		}
	})

	t.Run("AuthMissingPurgedNotOwnerAndRevokedGuardsZeroDataQueries", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name           string
			ctx            context.Context
			instanceID     string
			wantCode       errs.Code
			wantErrSubstr  string
			wantBatchRTTs  int64
			wantDispatched []string
		}{
			{
				name:          "missing_context",
				ctx:           context.Background(),
				instanceID:    "ins_member_a",
				wantErrSubstr: "tenant scope missing from context",
				wantBatchRTTs: 0,
			},
			{
				name:          "empty_tenant_role",
				ctx:           capListCtx("ten_1", "usr_member_a", "", false),
				instanceID:    "ins_member_a",
				wantCode:      errs.CodeNotFound,
				wantBatchRTTs: 0,
			},
			{
				name:          "unknown_tenant_role",
				ctx:           capListCtx("ten_1", "usr_member_a", "guest", false),
				instanceID:    "ins_member_a",
				wantCode:      errs.CodePermissionDenied,
				wantBatchRTTs: 0,
			},
			{
				name:           "missing_instance_super_admin",
				ctx:            capListCtx("ten_1", "usr_root_member", "", true),
				instanceID:     "ins_missing",
				wantCode:       errs.CodeNotFound,
				wantBatchRTTs:  1,
				wantDispatched: []string{"GetInstance"},
			},
			{
				name:           "purged_instance_owner_returns_404_stage1",
				ctx:            capListCtx("ten_1", "usr_member_a", authz.Member, false),
				instanceID:     "ins_purged_a",
				wantCode:       errs.CodeNotFound,
				wantBatchRTTs:  1,
				wantDispatched: []string{"GetInstance"},
			},
			{
				name:           "cross_tenant_instance_super_admin_returns_404_stage1",
				ctx:            capListCtx("ten_1", "usr_root_member", "", true),
				instanceID:     "ins_other_tenant",
				wantCode:       errs.CodeNotFound,
				wantBatchRTTs:  1,
				wantDispatched: []string{"GetInstance"},
			},
			{
				name:           "cross_tenant_instance_member_returns_404_stage1",
				ctx:            capListCtx("ten_1", "usr_member_a", authz.Member, false),
				instanceID:     "ins_other_tenant",
				wantCode:       errs.CodeNotFound,
				wantBatchRTTs:  1,
				wantDispatched: []string{"GetInstance"},
			},
			{
				name:           "super_admin_not_owner_with_project_role_forbidden",
				ctx:            capListCtx("ten_1", "usr_root_member", "", true),
				instanceID:     "ins_member_a",
				wantCode:       errs.CodePermissionDenied,
				wantErrSubstr:  "only the owner can manage the secrets of an instance",
				wantBatchRTTs:  2,
				wantDispatched: []string{"GetInstance", "GetProjectMemberRole"},
			},
			{
				name:           "super_admin_not_owner_without_project_role_forbidden",
				ctx:            capListCtx("ten_1", "usr_root_nomem", "", true),
				instanceID:     "ins_member_a",
				wantCode:       errs.CodePermissionDenied,
				wantErrSubstr:  "only the owner can manage the secrets of an instance",
				wantBatchRTTs:  2,
				wantDispatched: []string{"GetInstance", "GetProjectMemberRole"},
			},
			{
				name:           "tenant_admin_not_owner_with_project_role_forbidden",
				ctx:            capListCtx("ten_1", "usr_tadmin_member", authz.TenantAdmin, false),
				instanceID:     "ins_member_a",
				wantCode:       errs.CodePermissionDenied,
				wantErrSubstr:  "only the owner can manage the secrets of an instance",
				wantBatchRTTs:  2,
				wantDispatched: []string{"GetInstance", "GetProjectMemberRole"},
			},
			{
				name:           "tenant_admin_not_owner_without_project_role_forbidden",
				ctx:            capListCtx("ten_1", "usr_tadmin_nomem", authz.TenantAdmin, false),
				instanceID:     "ins_member_a",
				wantCode:       errs.CodePermissionDenied,
				wantErrSubstr:  "only the owner can manage the secrets of an instance",
				wantBatchRTTs:  2,
				wantDispatched: []string{"GetInstance", "GetProjectMemberRole"},
			},
			{
				name:           "project_admin_not_owner_forbidden",
				ctx:            capListCtx("ten_1", "usr_padmin_a", authz.Member, false),
				instanceID:     "ins_member_a",
				wantCode:       errs.CodePermissionDenied,
				wantErrSubstr:  "only the owner can manage the secrets of an instance",
				wantBatchRTTs:  2,
				wantDispatched: []string{"GetInstance", "GetProjectMemberRole"},
			},
			{
				name:           "project_member_not_owner_hidden_404",
				ctx:            capListCtx("ten_1", "usr_member_a", authz.Member, false),
				instanceID:     "ins_padmin_a",
				wantCode:       errs.CodeNotFound,
				wantBatchRTTs:  2,
				wantDispatched: []string{"GetInstance", "GetProjectMemberRole"},
			},
			{
				name:           "non_member_not_owner_hidden_404",
				ctx:            capListCtx("ten_1", "usr_nonmember", authz.Member, false),
				instanceID:     "ins_member_a",
				wantCode:       errs.CodeNotFound,
				wantBatchRTTs:  2,
				wantDispatched: []string{"GetInstance", "GetProjectMemberRole"},
			},
			{
				name:           "super_admin_owner_without_project_membership_revoked_403",
				ctx:            capListCtx("ten_1", "usr_root_nomem", "", true),
				instanceID:     "ins_root_nomem",
				wantCode:       errs.CodePermissionDenied,
				wantErrSubstr:  "access to this instance has been revoked",
				wantBatchRTTs:  2,
				wantDispatched: []string{"GetInstance", "GetProjectMemberRole"},
			},
			{
				name:           "tenant_admin_owner_without_project_membership_revoked_403",
				ctx:            capListCtx("ten_1", "usr_tadmin_nomem", authz.TenantAdmin, false),
				instanceID:     "ins_tadmin_nomem",
				wantCode:       errs.CodePermissionDenied,
				wantErrSubstr:  "access to this instance has been revoked",
				wantBatchRTTs:  2,
				wantDispatched: []string{"GetInstance", "GetProjectMemberRole"},
			},
			{
				name:           "member_owner_without_project_membership_hidden_404",
				ctx:            capListCtx("ten_1", "usr_nonmember", authz.Member, false),
				instanceID:     "ins_revoked_member",
				wantCode:       errs.CodeNotFound,
				wantBatchRTTs:  2,
				wantDispatched: []string{"GetInstance", "GetProjectMemberRole"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				legacyDB := newCapListFixtureDB(false)
				legacySt := &capListBatchStore{db: legacyDB}
				_, legacyErr := runLegacyCapabilityListInstance(tc.ctx, NewCapabilityService(legacySt, nil, nil, nil, nil), tc.instanceID)
				require.Error(t, legacyErr)
				legacyAppErr := errs.From(legacyErr)

				for _, mode := range capListStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newCapListFixtureDB(false)
						st, baseSt := mode.make(db)
						out, err := NewCapabilityService(st, nil, nil, nil, nil).ListInstance(tc.ctx, tc.instanceID)
						require.Error(t, err)
						require.Equal(t, InstanceCapabilityList{}, out)
						require.NotErrorIs(t, err, storetest.ErrBatchQueued)
						require.Equal(t, legacyErr.Error(), err.Error())
						require.Equal(t, legacyAppErr.Code, errs.From(err).Code)
						require.Equal(t, legacyAppErr.Details, errs.From(err).Details)
						if tc.wantCode != "" {
							require.Equal(t, tc.wantCode, errs.From(err).Code)
						}
						if tc.wantErrSubstr != "" {
							require.Contains(t, err.Error(), tc.wantErrSubstr)
						}

						require.Equal(t, 0, baseSt.dispatchedCountAny(capListDataQueries...), "denied/missing instance must dispatch 0 capability data queries")
						require.Equal(t, int64(0), baseSt.readWriteTxs.Load())
						require.Equal(t, tc.wantDispatched, baseSt.dispatchedSnapshot())
						require.Equal(t, tc.wantDispatched, db.executedSnapshot())
						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, baseSt.rtts.Load())
						}
					})
				}
			})
		}
	})

	t.Run("StageErrorAndDispatchPrecedence", func(t *testing.T) {
		t.Parallel()
		getInstErr := errors.New("get instance failed")
		roleErr := errors.New("get role failed")
		roleDispatchErr := errors.New("stage 2 dispatch failed")
		stage3DispatchErr := errors.New("stage 3 dispatch failed")
		skillsErr := errors.New("list skills failed")
		skillVerErr := errors.New("skill version numbers failed")
		policyErr := errors.New("security policy query failed")

		cases := []struct {
			name               string
			userID             string
			tenantRole         string
			superAdmin         bool
			instanceID         string
			failByQuery        map[string]error
			dispatchErrByQuery map[string]error
			badPolicyJSON      bool
			wantErr            error
			wantCode           errs.Code
			wantErrSubstr      string
			wantBatchRTTs      int64
			wantRoleDispatches int
			wantDataDispatches int
		}{
			{
				name:               "stage1_get_instance_error_skips_stage2_and_stage3",
				userID:             "usr_member_a",
				tenantRole:         authz.Member,
				instanceID:         "ins_member_a",
				failByQuery:        map[string]error{"GetInstance": getInstErr},
				dispatchErrByQuery: map[string]error{"GetProjectMemberRole": roleDispatchErr, "ListSkills": stage3DispatchErr},
				wantErr:            getInstErr,
				wantBatchRTTs:      1,
				wantRoleDispatches: 0,
				wantDataDispatches: 0,
			},
			{
				name:               "stage1_purged_instance_skips_stage2_and_stage3",
				userID:             "usr_member_a",
				tenantRole:         authz.Member,
				instanceID:         "ins_purged_a",
				dispatchErrByQuery: map[string]error{"GetProjectMemberRole": roleDispatchErr, "ListSkills": stage3DispatchErr},
				wantCode:           errs.CodeNotFound,
				wantBatchRTTs:      1,
				wantRoleDispatches: 0,
				wantDataDispatches: 0,
			},
			{
				name:               "stage2_role_error_skips_stage3",
				userID:             "usr_member_a",
				tenantRole:         authz.Member,
				instanceID:         "ins_member_a",
				failByQuery:        map[string]error{"GetProjectMemberRole": roleErr},
				dispatchErrByQuery: map[string]error{"ListSkills": stage3DispatchErr},
				wantErr:            roleErr,
				wantBatchRTTs:      2,
				wantRoleDispatches: 1,
				wantDataDispatches: 0,
			},
			{
				name:               "stage2_role_dispatch_error_skips_stage3",
				userID:             "usr_tadmin_member",
				tenantRole:         authz.TenantAdmin,
				instanceID:         "ins_tadmin_member",
				dispatchErrByQuery: map[string]error{"GetProjectMemberRole": roleDispatchErr, "ListSkills": stage3DispatchErr},
				wantErr:            roleDispatchErr,
				wantBatchRTTs:      2,
				wantRoleDispatches: 1,
				wantDataDispatches: 0,
			},
			{
				name:               "stage2_revoked_admin_owner_skips_stage3_dispatch",
				userID:             "usr_root_nomem",
				superAdmin:         true,
				instanceID:         "ins_root_nomem",
				dispatchErrByQuery: map[string]error{"ListSkills": stage3DispatchErr},
				wantCode:           errs.CodePermissionDenied,
				wantBatchRTTs:      2,
				wantRoleDispatches: 1,
				wantDataDispatches: 0,
			},
			{
				name:               "stage2_not_owner_skips_stage3_dispatch",
				userID:             "usr_padmin_a",
				tenantRole:         authz.Member,
				instanceID:         "ins_member_a",
				dispatchErrByQuery: map[string]error{"ListSkills": stage3DispatchErr},
				wantCode:           errs.CodePermissionDenied,
				wantBatchRTTs:      2,
				wantRoleDispatches: 1,
				wantDataDispatches: 0,
			},
			{
				name:               "authorized_owner_propagates_stage3_dispatch_error",
				userID:             "usr_member_a",
				tenantRole:         authz.Member,
				instanceID:         "ins_member_a",
				dispatchErrByQuery: map[string]error{"ListSkills": stage3DispatchErr},
				wantErr:            stage3DispatchErr,
				wantBatchRTTs:      3,
				wantRoleDispatches: 1,
				wantDataDispatches: 10,
			},
			{
				name:               "stage3_list_skills_error_beats_security_policy_error",
				userID:             "usr_member_a",
				tenantRole:         authz.Member,
				instanceID:         "ins_member_a",
				failByQuery:        map[string]error{"ListSkills": skillsErr, "GetTenantSecurityPolicy": policyErr},
				badPolicyJSON:      true,
				wantErr:            skillsErr,
				wantBatchRTTs:      3,
				wantRoleDispatches: 1,
				wantDataDispatches: 10,
			},
			{
				name:               "stage3_skill_version_numbers_error_propagates",
				userID:             "usr_member_a",
				tenantRole:         authz.Member,
				instanceID:         "ins_member_a",
				failByQuery:        map[string]error{"SkillVersionNumbers": skillVerErr},
				wantErr:            skillVerErr,
				wantBatchRTTs:      3,
				wantRoleDispatches: 1,
				wantDataDispatches: 10,
			},
			{
				name:               "stage3_security_policy_query_error_matches_legacy_wrapping",
				userID:             "usr_member_a",
				tenantRole:         authz.Member,
				instanceID:         "ins_member_a",
				failByQuery:        map[string]error{"GetTenantSecurityPolicy": policyErr},
				wantErr:            policyErr,
				wantErrSubstr:      "list instance capabilities: load security policy:",
				wantBatchRTTs:      3,
				wantRoleDispatches: 1,
				wantDataDispatches: 10,
			},
			{
				name:               "stage3_malformed_security_policy_json_matches_legacy",
				userID:             "usr_member_a",
				tenantRole:         authz.Member,
				instanceID:         "ins_member_a",
				badPolicyJSON:      true,
				wantErrSubstr:      "list instance capabilities:",
				wantBatchRTTs:      3,
				wantRoleDispatches: 1,
				wantDataDispatches: 10,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := capListCtx("ten_1", tc.userID, tc.tenantRole, tc.superAdmin)
				makeDB := func() *capListFakeDB {
					db := newCapListFixtureDB(false)
					db.failByQuery = tc.failByQuery
					if tc.badPolicyJSON {
						db.securityPolicies["ten_1"] = []byte(`{bad-json`)
					}
					return db
				}

				var legacyErrText string
				if len(tc.dispatchErrByQuery) == 0 {
					legacyDB := makeDB()
					legacySt := &capListBatchStore{db: legacyDB}
					_, lerr := runLegacyCapabilityListInstance(ctx, NewCapabilityService(legacySt, nil, nil, nil, nil), tc.instanceID)
					require.Error(t, lerr)
					legacyErrText = lerr.Error()
				}

				errTexts := make(map[string]string, 2)
				for _, mode := range capListStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := makeDB()
						st, baseSt := mode.make(db)
						baseSt.dispatchErrByQuery = tc.dispatchErrByQuery
						out, err := NewCapabilityService(st, nil, nil, nil, nil).ListInstance(ctx, tc.instanceID)
						require.Error(t, err)
						require.Equal(t, InstanceCapabilityList{}, out)
						require.NotErrorIs(t, err, storetest.ErrBatchQueued)
						require.Contains(t, err.Error(), "list instance capabilities:")
						if tc.wantErr != nil {
							require.ErrorIs(t, err, tc.wantErr)
						}
						if tc.wantCode != "" {
							require.Equal(t, tc.wantCode, errs.From(err).Code)
						}
						if tc.wantErrSubstr != "" {
							require.Contains(t, err.Error(), tc.wantErrSubstr)
						}
						if legacyErrText != "" {
							require.Equal(t, legacyErrText, err.Error())
						}
						require.Equal(t, tc.wantRoleDispatches, baseSt.dispatchedCount("GetProjectMemberRole"))
						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, baseSt.rtts.Load())
							require.Equal(t, tc.wantDataDispatches, baseSt.dispatchedCountAny(capListDataQueries...))
						} else if tc.wantDataDispatches == 0 {
							require.Equal(t, 0, baseSt.dispatchedCountAny(capListDataQueries...))
						}
						errTexts[mode.name] = err.Error()
					})
				}
				require.Equal(t, errTexts["WithScopeReadBatch"], errTexts["FallbackWithScope"])
			})
		}
	})
}

func BenchmarkCapabilityListReadsBatch(b *testing.B) {
	tAdminCtx := capListCtx("ten_1", "usr_tadmin_nomem", authz.TenantAdmin, false)
	pAdminCtx := capListCtx("ten_1", "usr_padmin_a", authz.Member, false)
	memberOwnerCtx := capListCtx("ten_1", "usr_member_a", authz.Member, false)
	tAdminOwnerCtx := capListCtx("ten_1", "usr_tadmin_member", authz.TenantAdmin, false)

	newBenchHarness := func(rttDelay time.Duration) (*capListBatchStore, *CapabilityService) {
		db := newCapListFixtureDB(false)
		db.skipHistory = true
		st := &capListBatchStore{db: db, rttDelay: rttDelay, skipHistory: true}
		return st, NewCapabilityService(st, nil, nil, nil, nil)
	}

	report := func(b *testing.B, st *capListBatchStore) {
		b.Helper()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(st.readWriteTxs.Load())/float64(b.N), "rw_tx/op")
		b.ReportMetric(float64(st.readOnlyTxs.Load())/float64(b.N), "ro_tx/op")
		b.ReportMetric(float64(st.dispatchedQueries.Load())/float64(b.N), "queries/op")
	}

	for _, rttDelay := range []time.Duration{0, time.Millisecond} {
		suffix := "0ms"
		if rttDelay > 0 {
			suffix = "1ms"
		}

		b.Run("ListAssignments/TenantScope/TenantAdmin/before-RW-12rtt-"+suffix, func(b *testing.B) {
			st, svc := newBenchHarness(rttDelay)
			b.ResetTimer()
			for b.Loop() {
				if _, err := runLegacyCapabilityListAssignments(tAdminCtx, svc, ""); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			report(b, st)
		})

		b.Run("ListAssignments/TenantScope/TenantAdmin/after-RO-1rtt-"+suffix, func(b *testing.B) {
			st, svc := newBenchHarness(rttDelay)
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.ListAssignments(tAdminCtx, ""); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			report(b, st)
		})

		b.Run("ListAssignments/ProjectScope/TenantAdmin/before-RW-14rtt-"+suffix, func(b *testing.B) {
			st, svc := newBenchHarness(rttDelay)
			b.ResetTimer()
			for b.Loop() {
				if _, err := runLegacyCapabilityListAssignments(tAdminCtx, svc, "prj_a"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			report(b, st)
		})

		b.Run("ListAssignments/ProjectScope/TenantAdmin/after-RO-2rtt-"+suffix, func(b *testing.B) {
			st, svc := newBenchHarness(rttDelay)
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.ListAssignments(tAdminCtx, "prj_a"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			report(b, st)
		})

		b.Run("ListAssignments/ProjectScope/ProjectAdmin/before-RW-14rtt-"+suffix, func(b *testing.B) {
			st, svc := newBenchHarness(rttDelay)
			b.ResetTimer()
			for b.Loop() {
				if _, err := runLegacyCapabilityListAssignments(pAdminCtx, svc, "prj_a"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			report(b, st)
		})

		b.Run("ListAssignments/ProjectScope/ProjectAdmin/after-RO-2rtt-"+suffix, func(b *testing.B) {
			st, svc := newBenchHarness(rttDelay)
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.ListAssignments(pAdminCtx, "prj_a"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			report(b, st)
		})

		b.Run("ListInstance/ProjectMemberOwner/before-RW-16rtt-"+suffix, func(b *testing.B) {
			st, svc := newBenchHarness(rttDelay)
			b.ResetTimer()
			for b.Loop() {
				if _, err := runLegacyCapabilityListInstance(memberOwnerCtx, svc, "ins_member_a"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			report(b, st)
		})

		b.Run("ListInstance/ProjectMemberOwner/after-RO-3rtt-"+suffix, func(b *testing.B) {
			st, svc := newBenchHarness(rttDelay)
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.ListInstance(memberOwnerCtx, "ins_member_a"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			report(b, st)
		})

		b.Run("ListInstance/TenantAdminOwner/before-RW-16rtt-"+suffix, func(b *testing.B) {
			st, svc := newBenchHarness(rttDelay)
			b.ResetTimer()
			for b.Loop() {
				if _, err := runLegacyCapabilityListInstance(tAdminOwnerCtx, svc, "ins_tadmin_member"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			report(b, st)
		})

		b.Run("ListInstance/TenantAdminOwner/after-RO-3rtt-"+suffix, func(b *testing.B) {
			st, svc := newBenchHarness(rttDelay)
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.ListInstance(tAdminOwnerCtx, "ins_tadmin_member"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			report(b, st)
		})
	}
}
