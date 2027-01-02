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

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type setAssignWriteOp struct {
	op             string
	tenantID       string
	projectID      string
	capabilityType string
	capabilityID   string
	mode           string
}

type setAssignRevokeCall struct {
	tenantID         string
	legacyKeys       []string
	keys             []string
	allowNativeSync  bool
	projectID        string
	instanceID       string
	retainedProjects []string
	optionalID       string
	optionalType     string
}

type setAssignLockCall struct {
	query    string
	tenantID string
	ids      []string
}

type setAssignAuditCall struct {
	action       string
	resourceType string
	resourceID   string
	params       map[string]any
}

type setAssignSyncCall struct {
	tenantID   string
	instanceID string
	hasTx      bool
}

type setAssignSyncer struct {
	mu    sync.Mutex
	calls []setAssignSyncCall
	err   error
}

func (s *setAssignSyncer) EnqueueCapabilitySync(_ context.Context, tx pgx.Tx, tenantID, instanceID string) error {
	if s.err != nil {
		return s.err
	}
	s.mu.Lock()
	s.calls = append(s.calls, setAssignSyncCall{
		tenantID:   tenantID,
		instanceID: instanceID,
		hasTx:      tx != nil,
	})
	s.mu.Unlock()
	return nil
}

type setAssignFakeDB struct {
	mu sync.Mutex

	projects       map[string]sqlc.Project
	userRoles      map[string][]sqlc.ListProjectRolesOfUserRow
	skills         []sqlc.Skill
	skillByID      map[string]sqlc.Skill
	skillVersions  []sqlc.SkillVersionNumbersRow
	mcps           []sqlc.McpServer
	mcpByID        map[string]sqlc.McpServer
	plugins        []sqlc.AgentPlugin
	pluginByID     map[string]sqlc.AgentPlugin
	pluginVersions []sqlc.PluginVersionNumbersRow
	instructions   []sqlc.Instruction
	instructionID  map[string]sqlc.Instruction
	subagents      []sqlc.Subagent
	subagentByID   map[string]sqlc.Subagent
	assignments    []sqlc.CapabilityAssignment
	assignByCap    map[string][]sqlc.CapabilityAssignment

	errOnQuery  map[string]error
	skipHistory bool

	queryCount  atomic.Int64
	rowsScanned atomic.Int64

	queryOrder  []string
	counts      map[string]int
	locks       []setAssignLockCall
	writes      []setAssignWriteOp
	revocations []setAssignRevokeCall
	audits      []setAssignAuditCall
}

func newSetAssignFakeDB() *setAssignFakeDB {
	return &setAssignFakeDB{
		projects:      map[string]sqlc.Project{},
		userRoles:     map[string][]sqlc.ListProjectRolesOfUserRow{},
		skillByID:     map[string]sqlc.Skill{},
		mcpByID:       map[string]sqlc.McpServer{},
		pluginByID:    map[string]sqlc.AgentPlugin{},
		instructionID: map[string]sqlc.Instruction{},
		subagentByID:  map[string]sqlc.Subagent{},
		assignByCap:   map[string][]sqlc.CapabilityAssignment{},
		counts:        map[string]int{},
	}
}

func (db *setAssignFakeDB) addSkill(r sqlc.Skill, version int32, scanReport []byte) {
	db.skills = append(db.skills, r)
	db.skillByID[r.TenantID+":"+r.ID] = r
	if r.CurrentVersionID.Valid {
		db.skillVersions = append(db.skillVersions, sqlc.SkillVersionNumbersRow{
			ID:         r.ID,
			Version:    version,
			ScanStatus: "clean",
			ScanReport: scanReport,
		})
	}
}

func (db *setAssignFakeDB) addMCP(r sqlc.McpServer) {
	db.mcps = append(db.mcps, r)
	db.mcpByID[r.TenantID+":"+r.ID] = r
}

func (db *setAssignFakeDB) addPlugin(r sqlc.AgentPlugin, version int32) {
	db.plugins = append(db.plugins, r)
	db.pluginByID[r.TenantID+":"+r.ID] = r
	if r.CurrentVersionID.Valid {
		db.pluginVersions = append(db.pluginVersions, sqlc.PluginVersionNumbersRow{
			ID:      r.ID,
			Version: version,
		})
	}
}

func (db *setAssignFakeDB) addInstruction(r sqlc.Instruction) {
	db.instructions = append(db.instructions, r)
	db.instructionID[r.TenantID+":"+r.ID] = r
}

func (db *setAssignFakeDB) addSubagent(r sqlc.Subagent) {
	db.subagents = append(db.subagents, r)
	db.subagentByID[r.TenantID+":"+r.ID] = r
}

func (db *setAssignFakeDB) setAssignmentRow(r sqlc.CapabilityAssignment) {
	replaced := false
	for i := range db.assignments {
		cur := db.assignments[i]
		if cur.TenantID == r.TenantID && cur.ProjectID == r.ProjectID &&
			cur.CapabilityType == r.CapabilityType && cur.CapabilityID == r.CapabilityID {
			db.assignments[i] = r
			replaced = true
			break
		}
	}
	if !replaced {
		db.assignments = append(db.assignments, r)
	}
	k := r.TenantID + ":" + capKey(r.CapabilityType, r.CapabilityID)
	list := db.assignByCap[k]
	found := false
	for i := range list {
		if list[i].ProjectID == r.ProjectID {
			list[i] = r
			found = true
			break
		}
	}
	if !found {
		list = append(list, r)
	}
	db.assignByCap[k] = list
}

func (db *setAssignFakeDB) deleteAssignmentRow(tenantID, projectID, capType, capID string) {
	db.assignments = slices.DeleteFunc(db.assignments, func(cur sqlc.CapabilityAssignment) bool {
		return cur.TenantID == tenantID && cur.ProjectID == projectID &&
			cur.CapabilityType == capType && cur.CapabilityID == capID
	})
	k := tenantID + ":" + capKey(capType, capID)
	db.assignByCap[k] = slices.DeleteFunc(db.assignByCap[k], func(cur sqlc.CapabilityAssignment) bool {
		return cur.ProjectID == projectID
	})
}

func (db *setAssignFakeDB) record(name string) error {
	db.queryCount.Add(1)
	if !db.skipHistory {
		db.mu.Lock()
		db.queryOrder = append(db.queryOrder, name)
		db.counts[name]++
		db.mu.Unlock()
	}
	if db.errOnQuery != nil {
		if err, ok := db.errOnQuery[name]; ok {
			return err
		}
	}
	return nil
}

func (db *setAssignFakeDB) count(name string) int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.counts[name]
}

func (db *setAssignFakeDB) resetCounters() {
	db.queryCount.Store(0)
	db.rowsScanned.Store(0)
	db.mu.Lock()
	db.queryOrder = nil
	db.counts = map[string]int{}
	db.locks = nil
	db.writes = nil
	db.revocations = nil
	db.audits = nil
	db.mu.Unlock()
}

func (db *setAssignFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	name := capSetInstSQLName(query)
	if err := db.record(name); err != nil {
		return pgconn.CommandTag{}, err
	}
	switch name {
	case "LockMcpAssignments", "LockPluginAssignments":
		if !db.skipHistory {
			ids, _ := args[1].([]string)
			db.mu.Lock()
			db.locks = append(db.locks, setAssignLockCall{
				query:    name,
				tenantID: fmt.Sprint(args[0]),
				ids:      slices.Clone(ids),
			})
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("SELECT 1"), nil

	case "UpsertCapabilityAssignment":
		row := sqlc.CapabilityAssignment{
			TenantID:       args[0].(string),
			ProjectID:      args[1].(string),
			CapabilityType: args[2].(string),
			CapabilityID:   args[3].(string),
			Mode:           args[4].(string),
		}
		db.mu.Lock()
		db.setAssignmentRow(row)
		if !db.skipHistory {
			db.writes = append(db.writes, setAssignWriteOp{
				op:             "upsert",
				tenantID:       row.TenantID,
				projectID:      row.ProjectID,
				capabilityType: row.CapabilityType,
				capabilityID:   row.CapabilityID,
				mode:           row.Mode,
			})
		}
		db.mu.Unlock()
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	case "DeleteCapabilityAssignment":
		tenantID := args[0].(string)
		projectID := args[1].(string)
		capType := args[2].(string)
		capID := args[3].(string)
		db.mu.Lock()
		db.deleteAssignmentRow(tenantID, projectID, capType, capID)
		if !db.skipHistory {
			db.writes = append(db.writes, setAssignWriteOp{
				op:             "delete",
				tenantID:       tenantID,
				projectID:      projectID,
				capabilityType: capType,
				capabilityID:   capID,
			})
		}
		db.mu.Unlock()
		return pgconn.NewCommandTag("DELETE 1"), nil

	case "RevokeCapabilityGrants":
		if !db.skipHistory {
			legacyKeys, _ := args[1].([]string)
			keys, _ := args[2].([]string)
			allowNative, _ := args[3].(bool)
			retained, _ := args[6].([]string)
			db.mu.Lock()
			db.revocations = append(db.revocations, setAssignRevokeCall{
				tenantID:         fmt.Sprint(args[0]),
				legacyKeys:       slices.Clone(legacyKeys),
				keys:             slices.Clone(keys),
				allowNativeSync:  allowNative,
				projectID:        fmt.Sprint(args[4]),
				instanceID:       fmt.Sprint(args[5]),
				retainedProjects: slices.Clone(retained),
				optionalID:       fmt.Sprint(args[7]),
				optionalType:     fmt.Sprint(args[8]),
			})
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case "InsertAuditLog":
		if !db.skipHistory {
			raw, _ := args[10].([]byte)
			var parsed map[string]any
			if len(raw) > 0 {
				_ = json.Unmarshal(raw, &parsed)
			}
			var resID string
			if t, ok := args[9].(pgtype.Text); ok && t.Valid {
				resID = t.String
			} else {
				resID = fmt.Sprint(args[9])
			}
			db.mu.Lock()
			db.audits = append(db.audits, setAssignAuditCall{
				action:       fmt.Sprint(args[7]),
				resourceType: fmt.Sprint(args[8]),
				resourceID:   resID,
				params:       parsed,
			})
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec %q: %s", name, query)
	}
}

func (db *setAssignFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	name := capSetInstSQLName(query)
	if err := db.record(name); err != nil {
		return nil, err
	}
	switch name {
	case "ListProjectRolesOfUser":
		userID := args[1].(string)
		rows := slices.Clone(db.userRoles[userID])
		db.rowsScanned.Add(int64(len(rows)))
		return &structRows[sqlc.ListProjectRolesOfUserRow]{rows: rows, idx: -1}, nil

	case "ListCapabilityAssignmentsForCapability":
		tenantID := args[0].(string)
		capType := args[1].(string)
		capID := args[2].(string)
		projectID := args[3].(string)
		db.mu.Lock()
		candidates := db.assignByCap[tenantID+":"+capKey(capType, capID)]
		var out []sqlc.CapabilityAssignment
		for _, a := range candidates {
			if a.ProjectID == "" || a.ProjectID == projectID {
				out = append(out, a)
			}
		}
		db.mu.Unlock()
		db.rowsScanned.Add(int64(len(out)))
		return &structRows[sqlc.CapabilityAssignment]{rows: out, idx: -1}, nil

	case "ListCapabilityAssignments":
		tenantID := args[0].(string)
		projectID := args[1].(string)
		db.mu.Lock()
		var out []sqlc.CapabilityAssignment
		for _, a := range db.assignments {
			if a.TenantID == tenantID && (a.ProjectID == "" || a.ProjectID == projectID) {
				out = append(out, a)
			}
		}
		db.mu.Unlock()
		db.rowsScanned.Add(int64(len(out)))
		return &structRows[sqlc.CapabilityAssignment]{rows: out, idx: -1}, nil

	case "ListSkills":
		db.rowsScanned.Add(int64(len(db.skills)))
		return &structRows[sqlc.Skill]{rows: slices.Clone(db.skills), idx: -1}, nil

	case "SkillVersionNumbers":
		db.rowsScanned.Add(int64(len(db.skillVersions)))
		return &structRows[sqlc.SkillVersionNumbersRow]{rows: slices.Clone(db.skillVersions), idx: -1}, nil

	case "ListMcpServers":
		db.rowsScanned.Add(int64(len(db.mcps)))
		return &structRows[sqlc.McpServer]{rows: slices.Clone(db.mcps), idx: -1}, nil

	case "ListAgentPlugins":
		db.rowsScanned.Add(int64(len(db.plugins)))
		return &structRows[sqlc.AgentPlugin]{rows: slices.Clone(db.plugins), idx: -1}, nil

	case "PluginVersionNumbers":
		db.rowsScanned.Add(int64(len(db.pluginVersions)))
		return &structRows[sqlc.PluginVersionNumbersRow]{rows: slices.Clone(db.pluginVersions), idx: -1}, nil

	case "ListInstructions":
		db.rowsScanned.Add(int64(len(db.instructions)))
		return &structRows[sqlc.Instruction]{rows: slices.Clone(db.instructions), idx: -1}, nil

	case "ListSubagents":
		db.rowsScanned.Add(int64(len(db.subagents)))
		return &structRows[sqlc.Subagent]{rows: slices.Clone(db.subagents), idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query %q: %s", name, query)
	}
}

func (db *setAssignFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	name := capSetInstSQLName(query)
	if err := db.record(name); err != nil {
		return errRow{err: err}
	}
	switch name {
	case "GetProject":
		tenantID := args[0].(string)
		projectID := args[1].(string)
		p, ok := db.projects[tenantID+":"+projectID]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		db.rowsScanned.Add(1)
		return funcRow{scan: func(dest ...any) error { return scanStructFields(p, dest...) }}

	case "GetProjectMemberRole":
		projectID := args[1].(string)
		userID := args[2].(string)
		for _, r := range db.userRoles[userID] {
			if r.ProjectID == projectID {
				role := r.Role
				db.rowsScanned.Add(1)
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = role
					return nil
				}}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case "GetSkill":
		r, ok := db.skillByID[args[0].(string)+":"+args[1].(string)]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		db.rowsScanned.Add(1)
		return funcRow{scan: func(dest ...any) error { return scanStructFields(r, dest...) }}

	case "GetMcpServer":
		r, ok := db.mcpByID[args[0].(string)+":"+args[1].(string)]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		db.rowsScanned.Add(1)
		return funcRow{scan: func(dest ...any) error { return scanStructFields(r, dest...) }}

	case "GetAgentPlugin":
		r, ok := db.pluginByID[args[0].(string)+":"+args[1].(string)]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		db.rowsScanned.Add(1)
		return funcRow{scan: func(dest ...any) error { return scanStructFields(r, dest...) }}

	case "GetInstruction":
		r, ok := db.instructionID[args[0].(string)+":"+args[1].(string)]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		db.rowsScanned.Add(1)
		return funcRow{scan: func(dest ...any) error { return scanStructFields(r, dest...) }}

	case "GetSubagent":
		r, ok := db.subagentByID[args[0].(string)+":"+args[1].(string)]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		db.rowsScanned.Add(1)
		return funcRow{scan: func(dest ...any) error { return scanStructFields(r, dest...) }}

	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow %q: %s", name, query)}
	}
}

type setAssignTx struct {
	pgx.Tx
	db *setAssignFakeDB
}

func (t *setAssignTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return t.db.Exec(ctx, query, args...)
}

func (t *setAssignTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return t.db.Query(ctx, query, args...)
}

func (t *setAssignTx) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return t.db.QueryRow(ctx, query, args...)
}

type setAssignStore struct {
	db *setAssignFakeDB
}

func (s *setAssignStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *setAssignStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *setAssignStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *setAssignStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	tx := &setAssignTx{db: s.db}
	return fn(sqlc.New(tx), tx)
}

func setAssignAdminCtx() context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
	return tenant.With(ctx, tenant.Scope{TenantID: "ten_1", Role: authz.TenantAdmin})
}

func setAssignMemberCtx(userID string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{TenantID: "ten_1", Role: authz.Member})
}

func newSetAssignPopulatedDB(perType int, payloadBytes int) *setAssignFakeDB {
	now := pgtype.Timestamptz{Time: time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC), Valid: true}
	db := newSetAssignFakeDB()
	db.projects["ten_1:prj_1"] = sqlc.Project{ID: "prj_1", TenantID: "ten_1", Name: "Alpha", Slug: "alpha", Status: "active", CreatedAt: now, UpdatedAt: now}
	db.projects["ten_1:prj_2"] = sqlc.Project{ID: "prj_2", TenantID: "ten_1", Name: "Beta", Slug: "beta", Status: "active", CreatedAt: now, UpdatedAt: now}
	db.userRoles["usr_prj_admin"] = []sqlc.ListProjectRolesOfUserRow{{ProjectID: "prj_1", Role: authz.ProjectAdmin}}
	db.userRoles["usr_prj_member"] = []sqlc.ListProjectRolesOfUserRow{{ProjectID: "prj_1", Role: authz.ProjectMember}}

	scanReport := []byte(strings.Repeat("x", min(payloadBytes, 4096)))
	largeText := strings.Repeat("a", payloadBytes)

	for i := range perType {
		sklID := fmt.Sprintf("skl_%03d", i)
		db.addSkill(sqlc.Skill{
			ID: sklID, TenantID: "ten_1", Scope: "tenant", Name: fmt.Sprintf("skill-%03d", i),
			Status: domain.CapabilityActive, CurrentVersionID: pgtype.Text{String: "sv_" + sklID, Valid: true},
			CreatedAt: now, UpdatedAt: now,
		}, 1, scanReport)
		db.setAssignmentRow(sqlc.CapabilityAssignment{
			TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilitySkill, CapabilityID: sklID, Mode: domain.ModeDefault,
		})

		mcpID := fmt.Sprintf("mcp_%03d", i)
		db.addMCP(sqlc.McpServer{
			ID: mcpID, TenantID: "ten_1", Scope: "tenant", Name: fmt.Sprintf("mcp-%03d", i),
			Kind: "stdio", Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
		})
		db.setAssignmentRow(sqlc.CapabilityAssignment{
			TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilityMCP, CapabilityID: mcpID, Mode: domain.ModeDefault,
		})

		plgID := fmt.Sprintf("plg_%03d", i)
		db.addPlugin(sqlc.AgentPlugin{
			ID: plgID, TenantID: "ten_1", Name: fmt.Sprintf("plugin-%03d", i), Agent: "claude-code",
			Status: domain.CapabilityActive, CurrentVersionID: pgtype.Text{String: "pv_" + plgID, Valid: true},
			CreatedAt: now, UpdatedAt: now,
		}, 1)
		db.setAssignmentRow(sqlc.CapabilityAssignment{
			TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilityPlugin, CapabilityID: plgID, Mode: domain.ModeOptional,
		})

		istID := fmt.Sprintf("ist_%03d", i)
		db.addInstruction(sqlc.Instruction{
			ID: istID, TenantID: "ten_1", Scope: "tenant", Name: fmt.Sprintf("instruction-%03d", i),
			Content: largeText, Status: domain.CapabilityActive, Version: 1, CreatedAt: now, UpdatedAt: now,
		})
		db.setAssignmentRow(sqlc.CapabilityAssignment{
			TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilityInstruction, CapabilityID: istID, Mode: domain.ModeDefault,
		})

		subID := fmt.Sprintf("sub_%03d", i)
		db.addSubagent(sqlc.Subagent{
			ID: subID, TenantID: "ten_1", Scope: "tenant", Name: fmt.Sprintf("subagent-%03d", i),
			Prompt: largeText, Status: domain.CapabilityActive, Version: 1, CreatedAt: now, UpdatedAt: now,
		})
		db.setAssignmentRow(sqlc.CapabilityAssignment{
			TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilitySubagent, CapabilityID: subID, Mode: domain.ModeDefault,
		})
	}

	db.addSkill(sqlc.Skill{
		ID: "skl_prj1", TenantID: "ten_1", Scope: "project", ProjectID: "prj_1", Name: "project-skill",
		Status: domain.CapabilityActive, CurrentVersionID: pgtype.Text{String: "sv_prj1", Valid: true},
		CreatedAt: now, UpdatedAt: now,
	}, 1, nil)
	db.addMCP(sqlc.McpServer{
		ID: "mcp_prj1", TenantID: "ten_1", Scope: "project", ProjectID: "prj_1", Name: "project-mcp",
		Kind: "stdio", Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
	})
	db.addInstruction(sqlc.Instruction{
		ID: "ist_prj1", TenantID: "ten_1", Scope: "project", ProjectID: "prj_1", Name: "project-instruction",
		Content: "project content", Status: domain.CapabilityActive, Version: 1, CreatedAt: now, UpdatedAt: now,
	})
	db.addSubagent(sqlc.Subagent{
		ID: "sub_prj1", TenantID: "ten_1", Scope: "project", ProjectID: "prj_1", Name: "project-subagent",
		Prompt: "project prompt", Status: domain.CapabilityActive, Version: 1, CreatedAt: now, UpdatedAt: now,
	})

	return db
}

var fullTenantScanQueries = []string{
	"ListSkills",
	"SkillVersionNumbers",
	"ListMcpServers",
	"ListAgentPlugins",
	"PluginVersionNumbers",
	"ListInstructions",
	"ListSubagents",
	"ListCapabilityAssignments",
}

func assertNoTenantScans(t *testing.T, db *setAssignFakeDB) {
	t.Helper()
	for _, q := range fullTenantScanQueries {
		if n := db.count(q); n != 0 {
			t.Fatalf("unexpected tenant-wide scan %s called %d times (order=%v)", q, n, db.queryOrder)
		}
	}
}

func TestSetAssignmentPointLookupQueries(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC))

	cases := []struct {
		name      string
		capType   string
		capID     string
		wantName  string
		wantGet   string
		wantLock  string
		nextMode  string
		projectID string
	}{
		{name: "tenant_skill", capType: domain.CapabilitySkill, capID: "skl_025", wantName: "skill-025", wantGet: "GetSkill", nextMode: domain.ModeOptional},
		{name: "tenant_mcp", capType: domain.CapabilityMCP, capID: "mcp_025", wantName: "mcp-025", wantGet: "GetMcpServer", wantLock: "LockMcpAssignments", nextMode: domain.ModeOptional},
		{name: "tenant_plugin", capType: domain.CapabilityPlugin, capID: "plg_025", wantName: "plugin-025", wantGet: "GetAgentPlugin", wantLock: "LockPluginAssignments", nextMode: domain.ModeDefault},
		{name: "tenant_instruction", capType: domain.CapabilityInstruction, capID: "ist_025", wantName: "instruction-025", wantGet: "GetInstruction", nextMode: domain.ModeOptional},
		{name: "tenant_subagent", capType: domain.CapabilitySubagent, capID: "sub_025", wantName: "subagent-025", wantGet: "GetSubagent", nextMode: domain.ModeOptional},
		{name: "project_skill", capType: domain.CapabilitySkill, capID: "skl_025", wantName: "skill-025", wantGet: "GetSkill", nextMode: domain.ModeDisabled, projectID: "prj_1"},
		{name: "project_mcp", capType: domain.CapabilityMCP, capID: "mcp_025", wantName: "mcp-025", wantGet: "GetMcpServer", wantLock: "LockMcpAssignments", nextMode: domain.ModeDisabled, projectID: "prj_1"},
		{name: "project_plugin", capType: domain.CapabilityPlugin, capID: "plg_025", wantName: "plugin-025", wantGet: "GetAgentPlugin", wantLock: "LockPluginAssignments", nextMode: domain.ModeDisabled, projectID: "prj_1"},
		{name: "project_instruction", capType: domain.CapabilityInstruction, capID: "ist_025", wantName: "instruction-025", wantGet: "GetInstruction", nextMode: domain.ModeDisabled, projectID: "prj_1"},
		{name: "project_subagent", capType: domain.CapabilitySubagent, capID: "sub_025", wantName: "subagent-025", wantGet: "GetSubagent", nextMode: domain.ModeDisabled, projectID: "prj_1"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := newSetAssignPopulatedDB(50, 256)
			syncer := &setAssignSyncer{}
			svc := NewCapabilityService(&setAssignStore{db: db}, audit.NewRecorder(clk), nil, nil, nil)
			svc.SetSyncer(syncer)

			got, err := svc.SetAssignment(setAssignAdminCtx(), AssignmentInput{
				ProjectID: tc.projectID,
				Type:      tc.capType,
				ID:        tc.capID,
				Mode:      tc.nextMode,
			})
			if err != nil {
				t.Fatalf("SetAssignment(%s): %v", tc.name, err)
			}

			assertNoTenantScans(t, db)
			if db.count(tc.wantGet) != 1 {
				t.Fatalf("expected 1 %s call, got %d (order=%v)", tc.wantGet, db.count(tc.wantGet), db.queryOrder)
			}
			if db.count("ListCapabilityAssignmentsForCapability") != 1 {
				t.Fatalf("expected 1 ListCapabilityAssignmentsForCapability call, got %d", db.count("ListCapabilityAssignmentsForCapability"))
			}
			lookupQueries := db.count(tc.wantGet) + db.count("ListCapabilityAssignmentsForCapability")
			if lookupQueries != 2 {
				t.Fatalf("lookupQueries=%d, want 2", lookupQueries)
			}
			if db.rowsScanned.Load() > 4 {
				t.Fatalf("expected O(1) rows scanned (<=4), got %d", db.rowsScanned.Load())
			}

			if tc.wantLock == "" {
				if len(db.locks) != 0 {
					t.Fatalf("expected 0 lock calls, got %+v", db.locks)
				}
			} else {
				if len(db.locks) != 1 || db.locks[0].query != tc.wantLock || !slices.Equal(db.locks[0].ids, []string{tc.capID}) {
					t.Fatalf("locks = %+v, want %s [%s]", db.locks, tc.wantLock, tc.capID)
				}
				lockIdx := slices.Index(db.queryOrder, tc.wantLock)
				getIdx := slices.Index(db.queryOrder, tc.wantGet)
				if lockIdx < 0 || getIdx < 0 || lockIdx >= getIdx {
					t.Fatalf("expected %s before %s, got order %v", tc.wantLock, tc.wantGet, db.queryOrder)
				}
			}

			if got.Type != tc.capType || got.ID != tc.capID || got.Name != tc.wantName || got.Scope != "tenant" || got.Mode != tc.nextMode {
				t.Fatalf("unexpected AssignmentView: %+v", got)
			}
			if len(db.audits) != 1 {
				t.Fatalf("expected 1 audit record, got %d", len(db.audits))
			}
			a := db.audits[0]
			if a.action != "setCapabilityAssignment" || a.resourceType != "capability_assignment" || a.resourceID != tc.capID {
				t.Fatalf("unexpected audit entry: %+v", a)
			}
			if a.params["capability_type"] != tc.capType || a.params["capability_id"] != tc.capID || a.params["project_id"] != tc.projectID || a.params["mode"] != tc.nextMode {
				t.Fatalf("unexpected audit params: %+v", a.params)
			}
			if len(syncer.calls) != 1 || syncer.calls[0].tenantID != "ten_1" || syncer.calls[0].instanceID != "" || !syncer.calls[0].hasTx {
				t.Fatalf("unexpected sync calls: %+v", syncer.calls)
			}
		})
	}

	t.Run("missing_id_all_types_returns_not_found", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			capType  string
			wantGet  string
			wantLock string
		}{
			{capType: domain.CapabilitySkill, wantGet: "GetSkill"},
			{capType: domain.CapabilityMCP, wantGet: "GetMcpServer", wantLock: "LockMcpAssignments"},
			{capType: domain.CapabilityPlugin, wantGet: "GetAgentPlugin", wantLock: "LockPluginAssignments"},
			{capType: domain.CapabilityInstruction, wantGet: "GetInstruction"},
			{capType: domain.CapabilitySubagent, wantGet: "GetSubagent"},
		} {
			t.Run(tc.capType, func(t *testing.T) {
				db := newSetAssignPopulatedDB(10, 64)
				syncer := &setAssignSyncer{}
				svc := NewCapabilityService(&setAssignStore{db: db}, audit.NewRecorder(clk), nil, nil, nil)
				svc.SetSyncer(syncer)

				_, err := svc.SetAssignment(setAssignAdminCtx(), AssignmentInput{
					Type: tc.capType,
					ID:   "missing_id",
					Mode: domain.ModeOptional,
				})
				var ae *errs.Error
				if !errors.As(err, &ae) || ae.Code != errs.CodeNotFound {
					t.Fatalf("expected CodeNotFound, got %v", err)
				}
				assertNoTenantScans(t, db)
				if db.count(tc.wantGet) != 1 {
					t.Fatalf("expected 1 %s call, got %d", tc.wantGet, db.count(tc.wantGet))
				}
				if db.count("ListCapabilityAssignmentsForCapability") != 0 {
					t.Fatalf("expected 0 assignment lookups on missing capability")
				}
				if tc.wantLock != "" && db.count(tc.wantLock) != 1 {
					t.Fatalf("expected 1 %s call, got %d", tc.wantLock, db.count(tc.wantLock))
				}
				if len(db.writes) != 0 || len(db.revocations) != 0 || len(db.audits) != 0 || len(syncer.calls) != 0 {
					t.Fatalf("expected zero side effects on NotFound")
				}
			})
		}
	})

	t.Run("unknown_type_returns_not_found_with_zero_lookup_queries", func(t *testing.T) {
		t.Parallel()
		for _, typ := range []string{"", "unknown", "SKILL", "secret"} {
			db := newSetAssignPopulatedDB(10, 64)
			syncer := &setAssignSyncer{}
			svc := NewCapabilityService(&setAssignStore{db: db}, audit.NewRecorder(clk), nil, nil, nil)
			svc.SetSyncer(syncer)

			_, err := svc.SetAssignment(setAssignAdminCtx(), AssignmentInput{
				Type: typ,
				ID:   "skl_000",
				Mode: domain.ModeOptional,
			})
			var ae *errs.Error
			if !errors.As(err, &ae) || ae.Code != errs.CodeNotFound {
				t.Fatalf("type %q: expected CodeNotFound, got %v", typ, err)
			}
			assertNoTenantScans(t, db)
			for _, q := range []string{"GetSkill", "GetMcpServer", "GetAgentPlugin", "GetInstruction", "GetSubagent", "ListCapabilityAssignmentsForCapability", "LockMcpAssignments", "LockPluginAssignments"} {
				if db.count(q) != 0 {
					t.Fatalf("type %q: unexpected query %s", typ, q)
				}
			}
			if len(db.writes) != 0 || len(db.revocations) != 0 || len(db.audits) != 0 || len(syncer.calls) != 0 {
				t.Fatalf("type %q: expected zero side effects", typ)
			}
		}
	})

	t.Run("project_scoped_capability_wrong_scope_returns_not_found", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			capType string
			capID   string
		}{
			{domain.CapabilitySkill, "skl_prj1"},
			{domain.CapabilityMCP, "mcp_prj1"},
			{domain.CapabilityInstruction, "ist_prj1"},
			{domain.CapabilitySubagent, "sub_prj1"},
		} {
			for _, projectID := range []string{"", "prj_2"} {
				db := newSetAssignPopulatedDB(5, 64)
				syncer := &setAssignSyncer{}
				svc := NewCapabilityService(&setAssignStore{db: db}, audit.NewRecorder(clk), nil, nil, nil)
				svc.SetSyncer(syncer)

				_, err := svc.SetAssignment(setAssignAdminCtx(), AssignmentInput{
					ProjectID: projectID,
					Type:      tc.capType,
					ID:        tc.capID,
					Mode:      domain.ModeOptional,
				})
				var ae *errs.Error
				if !errors.As(err, &ae) || ae.Code != errs.CodeNotFound {
					t.Fatalf("%s/%s project=%q: expected CodeNotFound, got %v", tc.capType, tc.capID, projectID, err)
				}
				assertNoTenantScans(t, db)
				if db.count("ListCapabilityAssignmentsForCapability") != 0 {
					t.Fatalf("%s/%s project=%q: expected 0 assignment lookups on scope mismatch", tc.capType, tc.capID, projectID)
				}
				if len(db.writes) != 0 || len(db.revocations) != 0 || len(db.audits) != 0 || len(syncer.calls) != 0 {
					t.Fatalf("%s/%s project=%q: expected zero side effects", tc.capType, tc.capID, projectID)
				}
			}
		}
	})
}

func TestSetAssignmentModeTransitionsAndRevocationMatrix(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC))

	type transitionCase struct {
		name            string
		capType         string
		capID           string
		initialTenant   string
		initialProject  string
		inProjectID     string
		inMode          string
		wantErrCode     errs.Code
		wantWriteOp     string
		wantView        AssignmentView
		wantRevoke      bool
		wantRevokeOptID string
		wantRevokeOptTy string
		wantLegacy      bool
	}

	cases := []transitionCase{
		{
			name:          "tenant_mcp_default_to_optional_revokes_with_optional_exception",
			capType:       domain.CapabilityMCP,
			capID:         "mcp_000",
			initialTenant: "",
			inProjectID:   "",
			inMode:        domain.ModeOptional,
			wantWriteOp:   "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilityMCP, ID: "mcp_000", Name: "mcp-000", Scope: "tenant",
				TenantMode: domain.ModeOptional, ProjectMode: "", Mode: domain.ModeOptional,
			},
			wantRevoke:      true,
			wantRevokeOptID: "mcp_000",
			wantRevokeOptTy: domain.CapabilityMCP,
			wantLegacy:      true,
		},
		{
			name:          "tenant_mcp_optional_to_default_no_revoke",
			capType:       domain.CapabilityMCP,
			capID:         "mcp_000",
			initialTenant: domain.ModeOptional,
			inProjectID:   "",
			inMode:        domain.ModeDefault,
			wantWriteOp:   "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilityMCP, ID: "mcp_000", Name: "mcp-000", Scope: "tenant",
				TenantMode: domain.ModeDefault, ProjectMode: "", Mode: domain.ModeDefault,
			},
		},
		{
			name:          "tenant_mcp_default_to_default_noop_no_revoke",
			capType:       domain.CapabilityMCP,
			capID:         "mcp_000",
			initialTenant: domain.ModeDefault,
			inProjectID:   "",
			inMode:        domain.ModeDefault,
			wantWriteOp:   "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilityMCP, ID: "mcp_000", Name: "mcp-000", Scope: "tenant",
				TenantMode: domain.ModeDefault, ProjectMode: "", Mode: domain.ModeDefault,
			},
		},
		{
			name:          "tenant_mcp_disabled_rejected",
			capType:       domain.CapabilityMCP,
			capID:         "mcp_000",
			initialTenant: domain.ModeDefault,
			inProjectID:   "",
			inMode:        domain.ModeDisabled,
			wantErrCode:   errs.CodeInvalidArgument,
		},
		{
			name:          "tenant_mcp_inherit_rejected",
			capType:       domain.CapabilityMCP,
			capID:         "mcp_000",
			initialTenant: domain.ModeDefault,
			inProjectID:   "",
			inMode:        domain.ModeInherit,
			wantErrCode:   errs.CodeInvalidArgument,
		},
		{
			name:          "tenant_plugin_unset_optional_to_default_no_revoke",
			capType:       domain.CapabilityPlugin,
			capID:         "plg_000",
			initialTenant: "",
			inProjectID:   "",
			inMode:        domain.ModeDefault,
			wantWriteOp:   "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilityPlugin, ID: "plg_000", Name: "plugin-000", Scope: "tenant",
				TenantMode: domain.ModeDefault, ProjectMode: "", Mode: domain.ModeDefault,
			},
		},
		{
			name:          "tenant_plugin_default_to_optional_revokes_no_legacy",
			capType:       domain.CapabilityPlugin,
			capID:         "plg_000",
			initialTenant: domain.ModeDefault,
			inProjectID:   "",
			inMode:        domain.ModeOptional,
			wantWriteOp:   "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilityPlugin, ID: "plg_000", Name: "plugin-000", Scope: "tenant",
				TenantMode: domain.ModeOptional, ProjectMode: "", Mode: domain.ModeOptional,
			},
			wantRevoke:      true,
			wantRevokeOptID: "plg_000",
			wantRevokeOptTy: domain.CapabilityPlugin,
			wantLegacy:      false,
		},
		{
			name:          "tenant_skill_default_to_optional_no_revoke",
			capType:       domain.CapabilitySkill,
			capID:         "skl_000",
			initialTenant: domain.ModeDefault,
			inProjectID:   "",
			inMode:        domain.ModeOptional,
			wantWriteOp:   "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilitySkill, ID: "skl_000", Name: "skill-000", Scope: "tenant",
				TenantMode: domain.ModeOptional, ProjectMode: "", Mode: domain.ModeOptional,
			},
		},
		{
			name:          "tenant_instruction_default_to_optional_no_revoke",
			capType:       domain.CapabilityInstruction,
			capID:         "ist_000",
			initialTenant: domain.ModeDefault,
			inProjectID:   "",
			inMode:        domain.ModeOptional,
			wantWriteOp:   "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilityInstruction, ID: "ist_000", Name: "instruction-000", Scope: "tenant",
				TenantMode: domain.ModeOptional, ProjectMode: "", Mode: domain.ModeOptional,
			},
		},
		{
			name:          "tenant_subagent_default_to_optional_no_revoke",
			capType:       domain.CapabilitySubagent,
			capID:         "sub_000",
			initialTenant: domain.ModeDefault,
			inProjectID:   "",
			inMode:        domain.ModeOptional,
			wantWriteOp:   "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilitySubagent, ID: "sub_000", Name: "subagent-000", Scope: "tenant",
				TenantMode: domain.ModeOptional, ProjectMode: "", Mode: domain.ModeOptional,
			},
		},
		{
			name:          "project_override_tenant_mcp_to_disabled_revokes_without_optional_exception",
			capType:       domain.CapabilityMCP,
			capID:         "mcp_000",
			initialTenant: domain.ModeDefault,
			inProjectID:   "prj_1",
			inMode:        domain.ModeDisabled,
			wantWriteOp:   "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilityMCP, ID: "mcp_000", Name: "mcp-000", Scope: "tenant",
				TenantMode: domain.ModeDefault, ProjectMode: domain.ModeDisabled, Mode: domain.ModeDisabled,
			},
			wantRevoke: true,
			wantLegacy: true,
		},
		{
			name:          "project_override_tenant_mcp_optional_to_disabled_revokes_all",
			capType:       domain.CapabilityMCP,
			capID:         "mcp_000",
			initialTenant: domain.ModeOptional,
			inProjectID:   "prj_1",
			inMode:        domain.ModeDisabled,
			wantWriteOp:   "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilityMCP, ID: "mcp_000", Name: "mcp-000", Scope: "tenant",
				TenantMode: domain.ModeOptional, ProjectMode: domain.ModeDisabled, Mode: domain.ModeDisabled,
			},
			wantRevoke: true,
			wantLegacy: true,
		},
		{
			name:           "project_override_tenant_mcp_disabled_to_disabled_no_revoke",
			capType:        domain.CapabilityMCP,
			capID:          "mcp_000",
			initialTenant:  domain.ModeDefault,
			initialProject: domain.ModeDisabled,
			inProjectID:    "prj_1",
			inMode:         domain.ModeDisabled,
			wantWriteOp:    "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilityMCP, ID: "mcp_000", Name: "mcp-000", Scope: "tenant",
				TenantMode: domain.ModeDefault, ProjectMode: domain.ModeDisabled, Mode: domain.ModeDisabled,
			},
		},
		{
			name:           "project_override_tenant_mcp_disabled_to_optional_no_revoke",
			capType:        domain.CapabilityMCP,
			capID:          "mcp_000",
			initialTenant:  domain.ModeDefault,
			initialProject: domain.ModeDisabled,
			inProjectID:    "prj_1",
			inMode:         domain.ModeOptional,
			wantWriteOp:    "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilityMCP, ID: "mcp_000", Name: "mcp-000", Scope: "tenant",
				TenantMode: domain.ModeDefault, ProjectMode: domain.ModeOptional, Mode: domain.ModeOptional,
			},
		},
		{
			name:           "project_inherit_tenant_mcp_from_default_to_inherited_optional_revokes_with_optional_exception",
			capType:        domain.CapabilityMCP,
			capID:          "mcp_000",
			initialTenant:  domain.ModeOptional,
			initialProject: domain.ModeDefault,
			inProjectID:    "prj_1",
			inMode:         domain.ModeInherit,
			wantWriteOp:    "delete",
			wantView: AssignmentView{
				Type: domain.CapabilityMCP, ID: "mcp_000", Name: "mcp-000", Scope: "tenant",
				TenantMode: domain.ModeOptional, ProjectMode: "", Mode: domain.ModeOptional,
			},
			wantRevoke:      true,
			wantRevokeOptID: "mcp_000",
			wantRevokeOptTy: domain.CapabilityMCP,
			wantLegacy:      true,
		},
		{
			name:           "project_inherit_tenant_plugin_from_default_to_inherited_optional_revokes",
			capType:        domain.CapabilityPlugin,
			capID:          "plg_000",
			initialTenant:  "",
			initialProject: domain.ModeDefault,
			inProjectID:    "prj_1",
			inMode:         domain.ModeInherit,
			wantWriteOp:    "delete",
			wantView: AssignmentView{
				Type: domain.CapabilityPlugin, ID: "plg_000", Name: "plugin-000", Scope: "tenant",
				TenantMode: domain.ModeOptional, ProjectMode: "", Mode: domain.ModeOptional,
			},
			wantRevoke:      true,
			wantRevokeOptID: "plg_000",
			wantRevokeOptTy: domain.CapabilityPlugin,
			wantLegacy:      false,
		},
		{
			name:           "project_inherit_tenant_mcp_from_disabled_to_inherited_default_no_revoke",
			capType:        domain.CapabilityMCP,
			capID:          "mcp_000",
			initialTenant:  domain.ModeDefault,
			initialProject: domain.ModeDisabled,
			inProjectID:    "prj_1",
			inMode:         domain.ModeInherit,
			wantWriteOp:    "delete",
			wantView: AssignmentView{
				Type: domain.CapabilityMCP, ID: "mcp_000", Name: "mcp-000", Scope: "tenant",
				TenantMode: domain.ModeDefault, ProjectMode: "", Mode: domain.ModeDefault,
			},
		},
		{
			name:        "project_scoped_mcp_default_to_optional_revokes_with_optional_exception",
			capType:     domain.CapabilityMCP,
			capID:       "mcp_prj1",
			inProjectID: "prj_1",
			inMode:      domain.ModeOptional,
			wantWriteOp: "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilityMCP, ID: "mcp_prj1", Name: "project-mcp", Scope: "project",
				TenantMode: "", ProjectMode: domain.ModeOptional, Mode: domain.ModeOptional,
			},
			wantRevoke:      true,
			wantRevokeOptID: "mcp_prj1",
			wantRevokeOptTy: domain.CapabilityMCP,
			wantLegacy:      true,
		},
		{
			name:           "project_scoped_mcp_optional_to_inherit_resets_to_default_no_revoke",
			capType:        domain.CapabilityMCP,
			capID:          "mcp_prj1",
			initialProject: domain.ModeOptional,
			inProjectID:    "prj_1",
			inMode:         domain.ModeInherit,
			wantWriteOp:    "delete",
			wantView: AssignmentView{
				Type: domain.CapabilityMCP, ID: "mcp_prj1", Name: "project-mcp", Scope: "project",
				TenantMode: "", ProjectMode: "", Mode: domain.ModeDefault,
			},
		},
		{
			name:        "project_scoped_mcp_disabled_rejected",
			capType:     domain.CapabilityMCP,
			capID:       "mcp_prj1",
			inProjectID: "prj_1",
			inMode:      domain.ModeDisabled,
			wantErrCode: errs.CodeInvalidArgument,
		},
		{
			name:        "project_scoped_skill_optional_no_revoke",
			capType:     domain.CapabilitySkill,
			capID:       "skl_prj1",
			inProjectID: "prj_1",
			inMode:      domain.ModeOptional,
			wantWriteOp: "upsert",
			wantView: AssignmentView{
				Type: domain.CapabilitySkill, ID: "skl_prj1", Name: "project-skill", Scope: "project",
				TenantMode: "", ProjectMode: domain.ModeOptional, Mode: domain.ModeOptional,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := newSetAssignPopulatedDB(3, 64)
			db.deleteAssignmentRow("ten_1", "", tc.capType, tc.capID)
			db.deleteAssignmentRow("ten_1", "prj_1", tc.capType, tc.capID)
			if tc.initialTenant != "" {
				db.setAssignmentRow(sqlc.CapabilityAssignment{
					TenantID: "ten_1", ProjectID: "", CapabilityType: tc.capType, CapabilityID: tc.capID, Mode: tc.initialTenant,
				})
			}
			if tc.initialProject != "" {
				db.setAssignmentRow(sqlc.CapabilityAssignment{
					TenantID: "ten_1", ProjectID: "prj_1", CapabilityType: tc.capType, CapabilityID: tc.capID, Mode: tc.initialProject,
				})
			}

			syncer := &setAssignSyncer{}
			svc := NewCapabilityService(&setAssignStore{db: db}, audit.NewRecorder(clk), nil, nil, nil)
			svc.SetSyncer(syncer)

			got, err := svc.SetAssignment(setAssignAdminCtx(), AssignmentInput{
				ProjectID: tc.inProjectID,
				Type:      tc.capType,
				ID:        tc.capID,
				Mode:      tc.inMode,
			})
			assertNoTenantScans(t, db)

			if tc.wantErrCode != "" {
				var ae *errs.Error
				if !errors.As(err, &ae) || ae.Code != tc.wantErrCode {
					t.Fatalf("expected error code %s, got %v", tc.wantErrCode, err)
				}
				if db.count("ListCapabilityAssignmentsForCapability") != 0 {
					t.Fatalf("expected 0 assignment lookups on validation failure")
				}
				if len(db.writes) != 0 || len(db.revocations) != 0 || len(db.audits) != 0 || len(syncer.calls) != 0 {
					t.Fatalf("expected zero side effects on validation failure")
				}
				return
			}
			if err != nil {
				t.Fatalf("SetAssignment: %v", err)
			}
			if got != tc.wantView {
				t.Fatalf("view = %+v, want %+v", got, tc.wantView)
			}
			if len(db.writes) != 1 || db.writes[0].op != tc.wantWriteOp ||
				db.writes[0].projectID != tc.inProjectID || db.writes[0].capabilityType != tc.capType || db.writes[0].capabilityID != tc.capID {
				t.Fatalf("writes = %+v, want op=%s", db.writes, tc.wantWriteOp)
			}
			if tc.wantWriteOp == "upsert" && db.writes[0].mode != tc.inMode {
				t.Fatalf("upsert mode = %q, want %q", db.writes[0].mode, tc.inMode)
			}
			if !tc.wantRevoke {
				if len(db.revocations) != 0 {
					t.Fatalf("unexpected revocations: %+v", db.revocations)
				}
			} else {
				if len(db.revocations) != 1 {
					t.Fatalf("expected 1 revocation, got %d", len(db.revocations))
				}
				rev := db.revocations[0]
				wantKey := capKey(tc.capType, tc.capID)
				if rev.tenantID != "ten_1" || rev.projectID != tc.inProjectID || !slices.Equal(rev.keys, []string{wantKey}) {
					t.Fatalf("unexpected revoke target: %+v", rev)
				}
				if rev.optionalID != tc.wantRevokeOptID || rev.optionalType != tc.wantRevokeOptTy {
					t.Fatalf("revoke optional = (%q, %q), want (%q, %q)", rev.optionalID, rev.optionalType, tc.wantRevokeOptID, tc.wantRevokeOptTy)
				}
				if tc.wantLegacy {
					if !slices.Equal(rev.legacyKeys, []string{wantKey}) {
						t.Fatalf("revoke legacyKeys = %v, want [%s]", rev.legacyKeys, wantKey)
					}
				} else if len(rev.legacyKeys) != 0 {
					t.Fatalf("expected empty legacyKeys, got %v", rev.legacyKeys)
				}
			}
			if len(db.audits) != 1 || len(syncer.calls) != 1 {
				t.Fatalf("expected 1 audit and 1 sync call, got audits=%d syncs=%d", len(db.audits), len(syncer.calls))
			}
		})
	}
}

func TestSetAssignmentLockOrderingAuthAndErrors(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC))

	t.Run("exact_query_order_tenant_mcp", func(t *testing.T) {
		t.Parallel()
		db := newSetAssignPopulatedDB(5, 64)
		syncer := &setAssignSyncer{}
		svc := NewCapabilityService(&setAssignStore{db: db}, audit.NewRecorder(clk), nil, nil, nil)
		svc.SetSyncer(syncer)

		_, err := svc.SetAssignment(setAssignAdminCtx(), AssignmentInput{
			Type: domain.CapabilityMCP, ID: "mcp_001", Mode: domain.ModeOptional,
		})
		if err != nil {
			t.Fatalf("SetAssignment: %v", err)
		}
		wantOrder := []string{
			"ListProjectRolesOfUser",
			"LockMcpAssignments",
			"GetMcpServer",
			"ListCapabilityAssignmentsForCapability",
			"UpsertCapabilityAssignment",
			"RevokeCapabilityGrants",
			"InsertAuditLog",
		}
		if !slices.Equal(db.queryOrder, wantOrder) {
			t.Fatalf("queryOrder = %v, want %v", db.queryOrder, wantOrder)
		}
	})

	t.Run("exact_query_order_project_admin_plugin", func(t *testing.T) {
		t.Parallel()
		db := newSetAssignPopulatedDB(5, 64)
		syncer := &setAssignSyncer{}
		svc := NewCapabilityService(&setAssignStore{db: db}, audit.NewRecorder(clk), nil, nil, nil)
		svc.SetSyncer(syncer)

		_, err := svc.SetAssignment(setAssignMemberCtx("usr_prj_admin"), AssignmentInput{
			ProjectID: "prj_1", Type: domain.CapabilityPlugin, ID: "plg_001", Mode: domain.ModeDisabled,
		})
		if err != nil {
			t.Fatalf("SetAssignment project admin: %v", err)
		}
		wantOrder := []string{
			"ListProjectRolesOfUser",
			"GetProject",
			"GetProjectMemberRole",
			"LockPluginAssignments",
			"GetAgentPlugin",
			"ListCapabilityAssignmentsForCapability",
			"UpsertCapabilityAssignment",
			"RevokeCapabilityGrants",
			"InsertAuditLog",
		}
		if !slices.Equal(db.queryOrder, wantOrder) {
			t.Fatalf("queryOrder = %v, want %v", db.queryOrder, wantOrder)
		}
	})

	t.Run("auth_denied_before_lock_or_lookup", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			ctx       context.Context
			projectID string
			wantCode  errs.Code
		}{
			{name: "member_tenant_level", ctx: setAssignMemberCtx("usr_prj_member"), projectID: "", wantCode: errs.CodePermissionDenied},
			{name: "member_project_level", ctx: setAssignMemberCtx("usr_prj_member"), projectID: "prj_1", wantCode: errs.CodePermissionDenied},
			{name: "missing_project", ctx: setAssignAdminCtx(), projectID: "prj_missing", wantCode: errs.CodeNotFound},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db := newSetAssignPopulatedDB(5, 64)
				syncer := &setAssignSyncer{}
				svc := NewCapabilityService(&setAssignStore{db: db}, audit.NewRecorder(clk), nil, nil, nil)
				svc.SetSyncer(syncer)

				_, err := svc.SetAssignment(tc.ctx, AssignmentInput{
					ProjectID: tc.projectID, Type: domain.CapabilityMCP, ID: "mcp_001", Mode: domain.ModeOptional,
				})
				var ae *errs.Error
				if !errors.As(err, &ae) || ae.Code != tc.wantCode {
					t.Fatalf("expected %s, got %v", tc.wantCode, err)
				}
				if db.count("LockMcpAssignments") != 0 || db.count("GetMcpServer") != 0 || db.count("ListCapabilityAssignmentsForCapability") != 0 {
					t.Fatalf("expected zero lock/lookup queries on auth failure, order=%v", db.queryOrder)
				}
				if len(syncer.calls) != 0 {
					t.Fatalf("expected zero sync calls on auth failure")
				}
			})
		}
	})

	t.Run("db_errors_propagate_without_masking", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("db failure")
		for _, tc := range []struct {
			name      string
			capType   string
			capID     string
			projectID string
			mode      string
			failOp    string
		}{
			{name: "lock_mcp_error", capType: domain.CapabilityMCP, capID: "mcp_000", failOp: "LockMcpAssignments"},
			{name: "lock_plugin_error", capType: domain.CapabilityPlugin, capID: "plg_000", failOp: "LockPluginAssignments"},
			{name: "get_skill_error", capType: domain.CapabilitySkill, capID: "skl_000", failOp: "GetSkill"},
			{name: "get_mcp_error", capType: domain.CapabilityMCP, capID: "mcp_000", failOp: "GetMcpServer"},
			{name: "get_plugin_error", capType: domain.CapabilityPlugin, capID: "plg_000", failOp: "GetAgentPlugin"},
			{name: "get_instruction_error", capType: domain.CapabilityInstruction, capID: "ist_000", failOp: "GetInstruction"},
			{name: "get_subagent_error", capType: domain.CapabilitySubagent, capID: "sub_000", failOp: "GetSubagent"},
			{name: "list_assignments_error", capType: domain.CapabilityMCP, capID: "mcp_000", failOp: "ListCapabilityAssignmentsForCapability"},
			{name: "upsert_error", capType: domain.CapabilityMCP, capID: "mcp_000", failOp: "UpsertCapabilityAssignment"},
			{name: "delete_error", capType: domain.CapabilityMCP, capID: "mcp_000", projectID: "prj_1", mode: domain.ModeInherit, failOp: "DeleteCapabilityAssignment"},
			{name: "revoke_error", capType: domain.CapabilityMCP, capID: "mcp_000", mode: domain.ModeOptional, failOp: "RevokeCapabilityGrants"},
			{name: "audit_error", capType: domain.CapabilityMCP, capID: "mcp_000", mode: domain.ModeOptional, failOp: "InsertAuditLog"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db := newSetAssignPopulatedDB(3, 64)
				db.errOnQuery = map[string]error{tc.failOp: boom}
				syncer := &setAssignSyncer{}
				svc := NewCapabilityService(&setAssignStore{db: db}, audit.NewRecorder(clk), nil, nil, nil)
				svc.SetSyncer(syncer)

				mode := tc.mode
				if mode == "" {
					mode = domain.ModeOptional
				}
				_, err := svc.SetAssignment(setAssignAdminCtx(), AssignmentInput{
					ProjectID: tc.projectID, Type: tc.capType, ID: tc.capID, Mode: mode,
				})
				if !errors.Is(err, boom) {
					t.Fatalf("expected wrapped boom error, got %v", err)
				}
				var ae *errs.Error
				if errors.As(err, &ae) && ae.Code == errs.CodeNotFound {
					t.Fatalf("DB error must not be masked as NotFound: %v", err)
				}
				if len(syncer.calls) != 0 {
					t.Fatalf("expected zero sync calls on error")
				}
			})
		}
	})

	t.Run("sync_error_propagates", func(t *testing.T) {
		t.Parallel()
		db := newSetAssignPopulatedDB(2, 64)
		boom := errors.New("sync enqueue failed")
		syncer := &setAssignSyncer{err: boom}
		svc := NewCapabilityService(&setAssignStore{db: db}, audit.NewRecorder(clk), nil, nil, nil)
		svc.SetSyncer(syncer)

		_, err := svc.SetAssignment(setAssignAdminCtx(), AssignmentInput{
			Type: domain.CapabilityMCP, ID: "mcp_000", Mode: domain.ModeOptional,
		})
		if !errors.Is(err, boom) {
			t.Fatalf("expected sync error %v, got %v", boom, err)
		}
	})

	t.Run("other_project_and_other_tenant_isolation", func(t *testing.T) {
		t.Parallel()
		db := newSetAssignPopulatedDB(2, 64)
		now := pgtype.Timestamptz{Time: time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC), Valid: true}
		db.addMCP(sqlc.McpServer{
			ID: "mcp_other_tenant", TenantID: "ten_2", Scope: "tenant", Name: "other-tenant-mcp",
			Kind: "stdio", Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
		})
		db.setAssignmentRow(sqlc.CapabilityAssignment{
			TenantID: "ten_1", ProjectID: "prj_2", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_000", Mode: domain.ModeDisabled,
		})
		syncer := &setAssignSyncer{}
		svc := NewCapabilityService(&setAssignStore{db: db}, audit.NewRecorder(clk), nil, nil, nil)
		svc.SetSyncer(syncer)

		_, err := svc.SetAssignment(setAssignAdminCtx(), AssignmentInput{
			Type: domain.CapabilityMCP, ID: "mcp_other_tenant", Mode: domain.ModeOptional,
		})
		var ae *errs.Error
		if !errors.As(err, &ae) || ae.Code != errs.CodeNotFound {
			t.Fatalf("expected CodeNotFound for other-tenant capability, got %v", err)
		}
		if len(db.writes) != 0 || len(syncer.calls) != 0 {
			t.Fatalf("expected zero side effects for other-tenant capability")
		}

		got, err := svc.SetAssignment(setAssignAdminCtx(), AssignmentInput{
			ProjectID: "prj_1", Type: domain.CapabilityMCP, ID: "mcp_000", Mode: domain.ModeOptional,
		})
		if err != nil {
			t.Fatalf("SetAssignment prj_1: %v", err)
		}
		if got.TenantMode != domain.ModeDefault || got.ProjectMode != domain.ModeOptional || got.Mode != domain.ModeOptional {
			t.Fatalf("prj_2 assignment leaked into prj_1 view: %+v", got)
		}
		if len(db.revocations) != 1 || db.revocations[0].optionalID != "mcp_000" {
			t.Fatalf("expected optional revocation for prj_1 default->optional, got %+v", db.revocations)
		}
	})

	t.Run("disabled_blocked_unpublished_capability_still_assignable", func(t *testing.T) {
		t.Parallel()
		db := newSetAssignPopulatedDB(2, 64)
		now := pgtype.Timestamptz{Time: time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC), Valid: true}
		db.addSkill(sqlc.Skill{
			ID: "skl_blocked", TenantID: "ten_1", Scope: "tenant", Name: "blocked-skill",
			Status: domain.CapabilityBlocked, CurrentVersionID: pgtype.Text{}, CreatedAt: now, UpdatedAt: now,
		}, 0, nil)
		svc := NewCapabilityService(&setAssignStore{db: db}, audit.NewRecorder(clk), nil, nil, nil)

		got, err := svc.SetAssignment(setAssignAdminCtx(), AssignmentInput{
			Type: domain.CapabilitySkill, ID: "skl_blocked", Mode: domain.ModeOptional,
		})
		if err != nil {
			t.Fatalf("SetAssignment blocked skill: %v", err)
		}
		if got.ID != "skl_blocked" || got.Name != "blocked-skill" || got.Mode != domain.ModeOptional {
			t.Fatalf("unexpected view: %+v", got)
		}
	})
}

func legacySetAssignmentLookup(ctx context.Context, q *sqlc.Queries, tenantID, projectID, capType, capID string) (capItem, domain.CapabilityModes, bool, error) {
	items, err := tenantItems(ctx, q, tenantID)
	if err != nil {
		return capItem{}, domain.CapabilityModes{}, false, err
	}
	i := slices.IndexFunc(items, func(c capItem) bool { return c.entry.Type == capType && c.id == capID })
	if i < 0 {
		return capItem{}, domain.CapabilityModes{}, false, nil
	}
	modes, err := loadModes(ctx, q, tenantID, projectID)
	if err != nil {
		return capItem{}, domain.CapabilityModes{}, false, err
	}
	return items[i], modes[capKey(capType, capID)], true, nil
}

func BenchmarkSetAssignmentLookup(b *testing.B) {
	ctx := context.Background()
	db := newSetAssignPopulatedDB(50, 4096)
	for _, pair := range []struct {
		capType string
		capID   string
	}{
		{domain.CapabilityMCP, "mcp_049"},
		{domain.CapabilitySkill, "skl_049"},
		{domain.CapabilityPlugin, "plg_049"},
		{domain.CapabilityInstruction, "ist_049"},
		{domain.CapabilitySubagent, "sub_049"},
	} {
		db.setAssignmentRow(sqlc.CapabilityAssignment{
			TenantID: "ten_1", ProjectID: "prj_1", CapabilityType: pair.capType, CapabilityID: pair.capID, Mode: domain.ModeOptional,
		})
	}
	db.skipHistory = true
	q := sqlc.New(db)

	for _, tc := range []struct {
		name    string
		capType string
		capID   string
	}{
		{name: "mcp", capType: domain.CapabilityMCP, capID: "mcp_049"},
		{name: "skill", capType: domain.CapabilitySkill, capID: "skl_049"},
		{name: "plugin", capType: domain.CapabilityPlugin, capID: "plg_049"},
		{name: "instruction", capType: domain.CapabilityInstruction, capID: "ist_049"},
		{name: "subagent", capType: domain.CapabilitySubagent, capID: "sub_049"},
	} {
		b.Run(tc.name+"/before_8_scans", func(b *testing.B) {
			db.resetCounters()
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				_, _, ok, err := legacySetAssignmentLookup(ctx, q, "ten_1", "prj_1", tc.capType, tc.capID)
				if err != nil || !ok {
					b.Fatalf("legacy lookup failed: ok=%v err=%v", ok, err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(db.queryCount.Load())/float64(b.N), "queries/op")
			b.ReportMetric(float64(db.rowsScanned.Load())/float64(b.N), "rows_scanned/op")
		})

		b.Run(tc.name+"/after_2_point_lookups", func(b *testing.B) {
			db.resetCounters()
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				_, ok, err := loadCapabilityItem(ctx, q, "ten_1", tc.capType, tc.capID)
				if err != nil || !ok {
					b.Fatalf("point item lookup failed: ok=%v err=%v", ok, err)
				}
				if _, err := loadCapabilityModes(ctx, q, "ten_1", "prj_1", tc.capType, tc.capID); err != nil {
					b.Fatalf("point mode lookup failed: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(db.queryCount.Load())/float64(b.N), "queries/op")
			b.ReportMetric(float64(db.rowsScanned.Load())/float64(b.N), "rows_scanned/op")
		})
	}
}
