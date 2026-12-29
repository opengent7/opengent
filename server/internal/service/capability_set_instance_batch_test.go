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

type capSetInstWriteOp struct {
	op             string
	capabilityType string
	capabilityID   string
	enabled        bool
}

type capSetInstAuditRecord struct {
	action       string
	resourceType string
	resourceID   string
	paramsRaw    []byte
	params       map[string]any
}

type capSetInstRevokeCall struct {
	tenantID   string
	instanceID string
	keys       []string
	legacyKeys []string
}

type capSetInstSyncCall struct {
	tenantID   string
	instanceID string
	hasTx      bool
}

type capSetInstSyncer struct {
	mu    sync.Mutex
	calls []capSetInstSyncCall
	err   error
}

func (s *capSetInstSyncer) EnqueueCapabilitySync(_ context.Context, tx pgx.Tx, tenantID, instanceID string) error {
	if s.err != nil {
		return s.err
	}
	s.mu.Lock()
	s.calls = append(s.calls, capSetInstSyncCall{
		tenantID:   tenantID,
		instanceID: instanceID,
		hasTx:      tx != nil,
	})
	s.mu.Unlock()
	return nil
}

type capSetInstFakeDB struct {
	mu sync.Mutex

	instance       sqlc.AgentInstance
	userRoles      []sqlc.ListProjectRolesOfUserRow
	skills         []sqlc.Skill
	skillVersions  []sqlc.SkillVersionNumbersRow
	mcps           []sqlc.McpServer
	plugins        []sqlc.AgentPlugin
	pluginVersions []sqlc.PluginVersionNumbersRow
	instructions   []sqlc.Instruction
	subagents      []sqlc.Subagent
	assignments    []sqlc.CapabilityAssignment
	securityPolicy []byte

	overrides map[string]bool

	failToggleWriteAt int
	failToggleErr     error
	toggleWriteCalls  int

	skipHistory bool

	writeOps    []capSetInstWriteOp
	audits      []capSetInstAuditRecord
	revocations []capSetInstRevokeCall
}

func capSetInstSQLName(query string) string {
	line, _, _ := strings.Cut(query, "\n")
	line = strings.TrimPrefix(line, "-- name: ")
	name, _, _ := strings.Cut(line, " ")
	return strings.TrimSpace(name)
}

func isCapSetInstToggleWrite(name string) bool {
	return name == "UpsertInstanceCapability" || name == "DeleteInstanceCapability"
}

func (db *capSetInstFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	name := capSetInstSQLName(query)
	switch name {
	case "LockMcpAssignments", "LockPluginAssignments":
		return pgconn.NewCommandTag("SELECT 0"), nil

	case "UpsertInstanceCapability":
		db.mu.Lock()
		defer db.mu.Unlock()
		db.toggleWriteCalls++
		if db.failToggleWriteAt > 0 && db.toggleWriteCalls == db.failToggleWriteAt {
			return pgconn.CommandTag{}, db.failToggleErr
		}
		capType := args[2].(string)
		capID := args[3].(string)
		enabled := args[4].(bool)
		if db.overrides == nil {
			db.overrides = map[string]bool{}
		}
		db.overrides[capKey(capType, capID)] = enabled
		if !db.skipHistory {
			db.writeOps = append(db.writeOps, capSetInstWriteOp{
				op:             "upsert",
				capabilityType: capType,
				capabilityID:   capID,
				enabled:        enabled,
			})
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	case "DeleteInstanceCapability":
		db.mu.Lock()
		defer db.mu.Unlock()
		db.toggleWriteCalls++
		if db.failToggleWriteAt > 0 && db.toggleWriteCalls == db.failToggleWriteAt {
			return pgconn.CommandTag{}, db.failToggleErr
		}
		capType := args[2].(string)
		capID := args[3].(string)
		delete(db.overrides, capKey(capType, capID))
		if !db.skipHistory {
			db.writeOps = append(db.writeOps, capSetInstWriteOp{
				op:             "delete",
				capabilityType: capType,
				capabilityID:   capID,
			})
		}
		return pgconn.NewCommandTag("DELETE 1"), nil

	case "RevokeCapabilityGrants":
		if !db.skipHistory {
			legacyKeys, _ := args[1].([]string)
			keys, _ := args[2].([]string)
			db.mu.Lock()
			db.revocations = append(db.revocations, capSetInstRevokeCall{
				tenantID:   fmt.Sprint(args[0]),
				instanceID: fmt.Sprint(args[5]),
				keys:       slices.Clone(keys),
				legacyKeys: slices.Clone(legacyKeys),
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
			db.audits = append(db.audits, capSetInstAuditRecord{
				action:       fmt.Sprint(args[7]),
				resourceType: fmt.Sprint(args[8]),
				resourceID:   resID,
				paramsRaw:    slices.Clone(raw),
				params:       parsed,
			})
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec %q: %s", name, query)
	}
}

func (db *capSetInstFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	name := capSetInstSQLName(query)
	switch name {
	case "ListProjectRolesOfUser":
		return &structRows[sqlc.ListProjectRolesOfUserRow]{rows: slices.Clone(db.userRoles), idx: -1}, nil
	case "ListSkills":
		return &structRows[sqlc.Skill]{rows: slices.Clone(db.skills), idx: -1}, nil
	case "SkillVersionNumbers":
		return &structRows[sqlc.SkillVersionNumbersRow]{rows: slices.Clone(db.skillVersions), idx: -1}, nil
	case "ListMcpServers":
		return &structRows[sqlc.McpServer]{rows: slices.Clone(db.mcps), idx: -1}, nil
	case "ListAgentPlugins":
		return &structRows[sqlc.AgentPlugin]{rows: slices.Clone(db.plugins), idx: -1}, nil
	case "PluginVersionNumbers":
		return &structRows[sqlc.PluginVersionNumbersRow]{rows: slices.Clone(db.pluginVersions), idx: -1}, nil
	case "ListInstructions":
		return &structRows[sqlc.Instruction]{rows: slices.Clone(db.instructions), idx: -1}, nil
	case "ListSubagents":
		return &structRows[sqlc.Subagent]{rows: slices.Clone(db.subagents), idx: -1}, nil
	case "ListCapabilityAssignments":
		projectID := ""
		if len(args) > 1 {
			projectID = fmt.Sprint(args[1])
		}
		var out []sqlc.CapabilityAssignment
		for _, a := range db.assignments {
			if a.ProjectID == "" || a.ProjectID == projectID {
				out = append(out, a)
			}
		}
		return &structRows[sqlc.CapabilityAssignment]{rows: out, idx: -1}, nil
	case "ListInstanceCapabilityOverrides":
		db.mu.Lock()
		rows := make([]sqlc.InstanceCapability, 0, len(db.overrides))
		for k, enabled := range db.overrides {
			typ, id, _ := strings.Cut(k, ":")
			rows = append(rows, sqlc.InstanceCapability{
				TenantID:       db.instance.TenantID,
				InstanceID:     db.instance.ID,
				CapabilityType: typ,
				CapabilityID:   id,
				Enabled:        enabled,
			})
		}
		db.mu.Unlock()
		return &structRows[sqlc.InstanceCapability]{rows: rows, idx: -1}, nil
	default:
		return nil, fmt.Errorf("unexpected Query %q: %s", name, query)
	}
}

func (db *capSetInstFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	name := capSetInstSQLName(query)
	switch name {
	case "GetInstance":
		tenantID := fmt.Sprint(args[0])
		instID := fmt.Sprint(args[1])
		if db.instance.TenantID != tenantID || db.instance.ID != instID {
			return errRow{err: pgx.ErrNoRows}
		}
		inst := db.instance
		return funcRow{scan: func(dest ...any) error {
			return scanStructFields(inst, dest...)
		}}
	case "GetProjectMemberRole":
		projectID := fmt.Sprint(args[1])
		for _, r := range db.userRoles {
			if r.ProjectID == projectID {
				role := r.Role
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = role
					return nil
				}}
			}
		}
		return errRow{err: pgx.ErrNoRows}
	case "GetTenantSecurityPolicy":
		raw := db.securityPolicy
		if len(raw) == 0 {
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

type capSetInstStore struct {
	db          *capSetInstFakeDB
	enableTx    bool
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	batchQueryNames [][]string

	totalRTTs        atomic.Int64
	toggleRTTs       atomic.Int64
	directToggleExec atomic.Int64
	sendBatchCalls   atomic.Int64
	openBatches      atomic.Int64
	closedBatches    atomic.Int64
}

func (s *capSetInstStore) addRTT(n int64, isToggle bool) {
	s.totalRTTs.Add(n)
	if isToggle {
		s.toggleRTTs.Add(n)
	}
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *capSetInstStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *capSetInstStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *capSetInstStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	s.addRTT(2, false)
	err := fn(sqlc.New(&capSetInstDirectDBTX{store: s}))
	s.addRTT(1, false)
	return err
}

func (s *capSetInstStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.addRTT(2, false)
	var err error
	if s.enableTx {
		tx := &capSetInstTx{store: s}
		err = fn(sqlc.New(tx), tx)
	} else {
		err = fn(sqlc.New(&capSetInstDirectDBTX{store: s}), nil)
	}
	s.addRTT(1, false)
	return err
}

type capSetInstDirectDBTX struct {
	store *capSetInstStore
}

func (d *capSetInstDirectDBTX) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	isToggle := isCapSetInstToggleWrite(capSetInstSQLName(query))
	if isToggle {
		d.store.directToggleExec.Add(1)
	}
	d.store.addRTT(1, isToggle)
	return d.store.db.Exec(ctx, query, args...)
}

func (d *capSetInstDirectDBTX) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	d.store.addRTT(1, false)
	return d.store.db.Query(ctx, query, args...)
}

func (d *capSetInstDirectDBTX) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	d.store.addRTT(1, false)
	return d.store.db.QueryRow(ctx, query, args...)
}

type capSetInstTx struct {
	pgx.Tx
	store *capSetInstStore
}

func (t *capSetInstTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return (&capSetInstDirectDBTX{store: t.store}).Exec(ctx, query, args...)
}

func (t *capSetInstTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return (&capSetInstDirectDBTX{store: t.store}).Query(ctx, query, args...)
}

func (t *capSetInstTx) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return (&capSetInstDirectDBTX{store: t.store}).QueryRow(ctx, query, args...)
}

func (t *capSetInstTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.store.sendBatchCalls.Add(1)
	t.store.openBatches.Add(1)
	hasToggle := false
	for _, qq := range b.QueuedQueries {
		if isCapSetInstToggleWrite(capSetInstSQLName(qq.SQL)) {
			hasToggle = true
			break
		}
	}
	t.store.addRTT(1, hasToggle)
	if !t.store.skipHistory {
		names := make([]string, 0, len(b.QueuedQueries))
		for _, qq := range b.QueuedQueries {
			names = append(names, capSetInstSQLName(qq.SQL))
		}
		t.store.mu.Lock()
		t.store.batchQueryNames = append(t.store.batchQueryNames, names)
		t.store.mu.Unlock()
	}
	return &capSetInstBatchResults{
		ctx:     ctx,
		store:   t.store,
		queries: b.QueuedQueries,
	}
}

type capSetInstBatchResults struct {
	pgx.BatchResults
	ctx     context.Context
	store   *capSetInstStore
	queries []*pgx.QueuedQuery
	idx     int
	closed  bool
}

func (r *capSetInstBatchResults) nextQuery() (*pgx.QueuedQuery, error) {
	if r.idx >= len(r.queries) {
		return nil, fmt.Errorf("batch replay consumed more queries than queued (%d)", len(r.queries))
	}
	qq := r.queries[r.idx]
	r.idx++
	return qq, nil
}

func (r *capSetInstBatchResults) Exec() (pgconn.CommandTag, error) {
	qq, err := r.nextQuery()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.store.db.Exec(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *capSetInstBatchResults) Query() (pgx.Rows, error) {
	qq, err := r.nextQuery()
	if err != nil {
		return nil, err
	}
	return r.store.db.Query(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *capSetInstBatchResults) QueryRow() pgx.Row {
	qq, err := r.nextQuery()
	if err != nil {
		return errRow{err: err}
	}
	return r.store.db.QueryRow(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *capSetInstBatchResults) Close() error {
	if !r.closed {
		r.closed = true
		r.store.closedBatches.Add(1)
	}
	return nil
}

func capSetInstOwnerCtx() context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_owner"})
	return tenant.With(ctx, tenant.Scope{TenantID: "ten_1", Role: authz.Member})
}

func newCapSetInstFixtureDB(count int) (*capSetInstFakeDB, []InstanceToggle) {
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 30, 6, 0, 0, 0, time.UTC), Valid: true}
	db := &capSetInstFakeDB{
		instance: sqlc.AgentInstance{
			ID:        "ins_1",
			TenantID:  "ten_1",
			ProjectID: "prj_1",
			OwnerID:   "usr_owner",
			State:     string(domain.StateRunning),
		},
		userRoles:      []sqlc.ListProjectRolesOfUserRow{{ProjectID: "prj_1", Role: authz.ProjectMember}},
		overrides:      map[string]bool{},
		securityPolicy: []byte(`{}`),
	}

	on := true
	off := false
	toggles := make([]InstanceToggle, 0, count)
	for i := range count {
		switch i % 5 {
		case 0:
			id := fmt.Sprintf("skl_%03d", i)
			db.skills = append(db.skills, sqlc.Skill{
				ID: id, TenantID: "ten_1", Scope: "tenant", Name: fmt.Sprintf("skill-%03d", i),
				Status: domain.CapabilityActive, CurrentVersionID: pgtype.Text{String: "ver_" + id, Valid: true},
				CreatedAt: now, UpdatedAt: now,
			})
			db.skillVersions = append(db.skillVersions, sqlc.SkillVersionNumbersRow{ID: id, Version: 1})
			db.assignments = append(db.assignments, sqlc.CapabilityAssignment{
				TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilitySkill, CapabilityID: id, Mode: domain.ModeOptional,
			})
			toggles = append(toggles, InstanceToggle{Type: domain.CapabilitySkill, ID: id, Enabled: &on})
		case 1:
			id := fmt.Sprintf("mcp_%03d", i)
			db.mcps = append(db.mcps, sqlc.McpServer{
				ID: id, TenantID: "ten_1", Scope: "tenant", Name: fmt.Sprintf("mcp-%03d", i),
				Kind: "stdio", Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			})
			db.assignments = append(db.assignments, sqlc.CapabilityAssignment{
				TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilityMCP, CapabilityID: id, Mode: domain.ModeDefault,
			})
			toggles = append(toggles, InstanceToggle{Type: domain.CapabilityMCP, ID: id, Enabled: &off})
		case 2:
			id := fmt.Sprintf("plg_%03d", i)
			db.plugins = append(db.plugins, sqlc.AgentPlugin{
				ID: id, TenantID: "ten_1", Name: fmt.Sprintf("plugin-%03d", i),
				Status: domain.CapabilityActive, CurrentVersionID: pgtype.Text{String: "ver_" + id, Valid: true},
				CreatedAt: now, UpdatedAt: now,
			})
			db.pluginVersions = append(db.pluginVersions, sqlc.PluginVersionNumbersRow{ID: id, Version: 1})
			db.assignments = append(db.assignments, sqlc.CapabilityAssignment{
				TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilityPlugin, CapabilityID: id, Mode: domain.ModeOptional,
			})
			db.overrides[capKey(domain.CapabilityPlugin, id)] = true
			toggles = append(toggles, InstanceToggle{Type: domain.CapabilityPlugin, ID: id, Enabled: nil})
		case 3:
			id := fmt.Sprintf("ist_%03d", i)
			db.instructions = append(db.instructions, sqlc.Instruction{
				ID: id, TenantID: "ten_1", Scope: "tenant", Name: fmt.Sprintf("instruction-%03d", i),
				Status: domain.CapabilityActive, Version: 1, CreatedAt: now, UpdatedAt: now,
			})
			db.assignments = append(db.assignments, sqlc.CapabilityAssignment{
				TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilityInstruction, CapabilityID: id, Mode: domain.ModeOptional,
			})
			toggles = append(toggles, InstanceToggle{Type: domain.CapabilityInstruction, ID: id, Enabled: &on})
		case 4:
			id := fmt.Sprintf("sub_%03d", i)
			db.subagents = append(db.subagents, sqlc.Subagent{
				ID: id, TenantID: "ten_1", Scope: "tenant", Name: fmt.Sprintf("subagent-%03d", i),
				Status: domain.CapabilityActive, Version: 1, CreatedAt: now, UpdatedAt: now,
			})
			db.assignments = append(db.assignments, sqlc.CapabilityAssignment{
				TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilitySubagent, CapabilityID: id, Mode: domain.ModeDefault,
			})
			db.overrides[capKey(domain.CapabilitySubagent, id)] = false
			toggles = append(toggles, InstanceToggle{Type: domain.CapabilitySubagent, ID: id, Enabled: nil})
		}
	}
	return db, toggles
}

func TestCapabilityServiceSetInstanceBatchingAndSemantics(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(time.Date(2026, 12, 30, 6, 0, 0, 0, time.UTC))
	on, off := true, false

	t.Run("empty_toggles_n0", func(t *testing.T) {
		t.Parallel()
		db, _ := newCapSetInstFixtureDB(5)
		st := &capSetInstStore{db: db, enableTx: true}
		syncer := &capSetInstSyncer{}
		svc := NewCapabilityService(st, audit.NewRecorder(clk), nil, nil, nil)
		svc.SetSyncer(syncer)

		got, err := svc.SetInstance(capSetInstOwnerCtx(), "ins_1", []InstanceToggle{})
		if err != nil {
			t.Fatalf("SetInstance empty: %v", err)
		}
		if len(got.Items) != 5 {
			t.Fatalf("got %d items, want 5", len(got.Items))
		}
		if st.sendBatchCalls.Load() != 0 || st.directToggleExec.Load() != 0 || st.toggleRTTs.Load() != 0 {
			t.Fatalf("expected zero toggle writes: sendBatch=%d direct=%d rtts=%d", st.sendBatchCalls.Load(), st.directToggleExec.Load(), st.toggleRTTs.Load())
		}
		if len(db.audits) != 1 || db.audits[0].action != "setInstanceCapabilities" {
			t.Fatalf("unexpected audits: %+v", db.audits)
		}
		items, ok := db.audits[0].params["items"].([]any)
		if !ok || len(items) != 0 {
			t.Fatalf("expected empty JSON array for audit items, got raw=%s", string(db.audits[0].paramsRaw))
		}
		if len(syncer.calls) != 1 || syncer.calls[0].instanceID != "ins_1" || !syncer.calls[0].hasTx {
			t.Fatalf("unexpected sync calls: %+v", syncer.calls)
		}
	})

	t.Run("single_toggle_n1_direct_no_batch", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			idx         int
			enabled     *bool
			wantEnabled bool
			wantMember  bool
			wantRevoke  []string
		}{
			{name: "enable_skill", idx: 0, enabled: &on, wantEnabled: true, wantMember: true},
			{name: "disable_mcp_revokes", idx: 1, enabled: &off, wantEnabled: false, wantMember: true, wantRevoke: []string{"mcp:mcp_001"}},
			{name: "clear_plugin_revokes", idx: 2, enabled: nil, wantEnabled: false, wantMember: false, wantRevoke: []string{"plugin:plg_002"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db, toggles := newCapSetInstFixtureDB(5)
				st := &capSetInstStore{db: db, enableTx: true}
				syncer := &capSetInstSyncer{}
				svc := NewCapabilityService(st, audit.NewRecorder(clk), nil, nil, nil)
				svc.SetSyncer(syncer)

				req := InstanceToggle{Type: toggles[tc.idx].Type, ID: toggles[tc.idx].ID, Enabled: tc.enabled}
				got, err := svc.SetInstance(capSetInstOwnerCtx(), "ins_1", []InstanceToggle{req})
				if err != nil {
					t.Fatalf("SetInstance n=1: %v", err)
				}
				if st.sendBatchCalls.Load() != 0 {
					t.Fatalf("expected 0 SendBatch calls for n=1, got %d", st.sendBatchCalls.Load())
				}
				if st.directToggleExec.Load() != 1 || st.toggleRTTs.Load() != 1 {
					t.Fatalf("expected 1 direct toggle exec and 1 toggle RTT, got direct=%d rtts=%d", st.directToggleExec.Load(), st.toggleRTTs.Load())
				}
				found := false
				for _, item := range got.Items {
					if item.Type == req.Type && item.ID == req.ID {
						found = true
						if item.Enabled != tc.wantEnabled || item.MemberSet != tc.wantMember {
							t.Fatalf("item state = (enabled=%v memberSet=%v), want (%v, %v)", item.Enabled, item.MemberSet, tc.wantEnabled, tc.wantMember)
						}
					}
				}
				if !found {
					t.Fatalf("capability %s:%s missing from output", req.Type, req.ID)
				}
				if len(tc.wantRevoke) == 0 {
					if len(db.revocations) != 0 {
						t.Fatalf("unexpected revocations: %+v", db.revocations)
					}
				} else if len(db.revocations) != 1 || !slices.Equal(db.revocations[0].keys, tc.wantRevoke) {
					t.Fatalf("revocations = %+v, want %v", db.revocations, tc.wantRevoke)
				}
				if len(db.audits) != 1 || len(syncer.calls) != 1 {
					t.Fatalf("audits=%d syncs=%d, want 1 and 1", len(db.audits), len(syncer.calls))
				}
			})
		}
	})

	t.Run("batch_200_mixed_toggles_single_rtt", func(t *testing.T) {
		t.Parallel()
		db, toggles := newCapSetInstFixtureDB(200)
		st := &capSetInstStore{db: db, enableTx: true}
		syncer := &capSetInstSyncer{}
		svc := NewCapabilityService(st, audit.NewRecorder(clk), nil, nil, nil)
		svc.SetSyncer(syncer)

		got, err := svc.SetInstance(capSetInstOwnerCtx(), "ins_1", toggles)
		if err != nil {
			t.Fatalf("SetInstance n=200: %v", err)
		}
		if len(got.Items) != 200 {
			t.Fatalf("got %d items, want 200", len(got.Items))
		}
		if st.sendBatchCalls.Load() != 1 {
			t.Fatalf("sendBatchCalls=%d, want 1", st.sendBatchCalls.Load())
		}
		if st.directToggleExec.Load() != 0 {
			t.Fatalf("directToggleExec=%d, want 0", st.directToggleExec.Load())
		}
		if st.toggleRTTs.Load() != 1 {
			t.Fatalf("toggleRTTs=%d, want 1", st.toggleRTTs.Load())
		}
		if st.openBatches.Load() != st.closedBatches.Load() {
			t.Fatalf("unclosed batches: open=%d closed=%d", st.openBatches.Load(), st.closedBatches.Load())
		}
		if len(st.batchQueryNames) != 1 || len(st.batchQueryNames[0]) != 200 {
			t.Fatalf("expected 1 batch of 200 queries, got %d batches", len(st.batchQueryNames))
		}
		if len(db.writeOps) != 200 {
			t.Fatalf("writeOps=%d, want 200", len(db.writeOps))
		}
		byKey := make(map[string]InstanceCapability, len(got.Items))
		for _, item := range got.Items {
			byKey[capKey(item.Type, item.ID)] = item
		}
		var wantRevokedMCP, wantRevokedPlugin []string
		for i, tg := range toggles {
			item := byKey[capKey(tg.Type, tg.ID)]
			switch i % 5 {
			case 0, 3:
				if !item.Enabled || !item.MemberSet {
					t.Fatalf("idx %d expected enabled=true memberSet=true, got %+v", i, item)
				}
			case 1:
				if item.Enabled || !item.MemberSet {
					t.Fatalf("idx %d expected enabled=false memberSet=true, got %+v", i, item)
				}
				wantRevokedMCP = append(wantRevokedMCP, capKey(tg.Type, tg.ID))
			case 2:
				if item.Enabled || item.MemberSet {
					t.Fatalf("idx %d expected enabled=false memberSet=false (inherited optional), got %+v", i, item)
				}
				wantRevokedPlugin = append(wantRevokedPlugin, capKey(tg.Type, tg.ID))
			case 4:
				if !item.Enabled || item.MemberSet {
					t.Fatalf("idx %d expected enabled=true memberSet=false (inherited default), got %+v", i, item)
				}
			}
		}
		wantRevoked := append(wantRevokedMCP, wantRevokedPlugin...)
		if len(db.revocations) != 1 {
			t.Fatalf("expected 1 revocation call, got %d", len(db.revocations))
		}
		if !slices.Equal(db.revocations[0].keys, wantRevoked) {
			t.Fatalf("revoked keys mismatch: got=%v want=%v", db.revocations[0].keys, wantRevoked)
		}
		if !slices.Equal(db.revocations[0].legacyKeys, wantRevokedMCP) {
			t.Fatalf("legacy revoked keys mismatch: got=%v want=%v", db.revocations[0].legacyKeys, wantRevokedMCP)
		}
		if len(db.audits) != 1 {
			t.Fatalf("expected 1 audit record, got %d", len(db.audits))
		}
		items, ok := db.audits[0].params["items"].([]any)
		if !ok || len(items) != 200 {
			t.Fatalf("audit items len=%d, want 200", len(items))
		}
		for i, rawItem := range items {
			m := rawItem.(map[string]any)
			if m["type"] != toggles[i].Type || m["id"] != toggles[i].ID {
				t.Fatalf("audit item[%d] = %+v, want %s/%s", i, m, toggles[i].Type, toggles[i].ID)
			}
			if toggles[i].Enabled == nil {
				if m["enabled"] != nil {
					t.Fatalf("audit item[%d] enabled=%v, want nil", i, m["enabled"])
				}
			} else if m["enabled"] != *toggles[i].Enabled {
				t.Fatalf("audit item[%d] enabled=%v, want %v", i, m["enabled"], *toggles[i].Enabled)
			}
		}
		if len(syncer.calls) != 1 || syncer.calls[0].instanceID != "ins_1" {
			t.Fatalf("unexpected sync calls: %+v", syncer.calls)
		}
	})

	t.Run("duplicate_capability_keys_last_write_wins_and_audit_parity", func(t *testing.T) {
		t.Parallel()
		db, _ := newCapSetInstFixtureDB(5)
		st := &capSetInstStore{db: db, enableTx: true}
		syncer := &capSetInstSyncer{}
		svc := NewCapabilityService(st, audit.NewRecorder(clk), nil, nil, nil)
		svc.SetSyncer(syncer)

		toggles := []InstanceToggle{
			{Type: domain.CapabilitySkill, ID: "skl_000", Enabled: &off},
			{Type: domain.CapabilitySkill, ID: "skl_000", Enabled: &on},
			{Type: domain.CapabilityMCP, ID: "mcp_001", Enabled: &on},
			{Type: domain.CapabilityMCP, ID: "mcp_001", Enabled: &off},
			{Type: domain.CapabilityPlugin, ID: "plg_002", Enabled: &on},
			{Type: domain.CapabilityPlugin, ID: "plg_002", Enabled: nil},
			{Type: domain.CapabilitySubagent, ID: "sub_004", Enabled: nil},
			{Type: domain.CapabilitySubagent, ID: "sub_004", Enabled: &off},
		}
		got, err := svc.SetInstance(capSetInstOwnerCtx(), "ins_1", toggles)
		if err != nil {
			t.Fatalf("SetInstance duplicates: %v", err)
		}
		if st.sendBatchCalls.Load() != 1 || st.toggleRTTs.Load() != 1 {
			t.Fatalf("expected 1 batched RTT, got sendBatch=%d toggleRTTs=%d", st.sendBatchCalls.Load(), st.toggleRTTs.Load())
		}
		byKey := map[string]InstanceCapability{}
		for _, item := range got.Items {
			byKey[capKey(item.Type, item.ID)] = item
		}
		if it := byKey["skill:skl_000"]; !it.Enabled || !it.MemberSet {
			t.Fatalf("skill duplicate final state = %+v, want enabled=true memberSet=true", it)
		}
		if it := byKey["mcp:mcp_001"]; it.Enabled || !it.MemberSet {
			t.Fatalf("mcp duplicate final state = %+v, want enabled=false memberSet=true", it)
		}
		if it := byKey["plugin:plg_002"]; it.Enabled || it.MemberSet {
			t.Fatalf("plugin duplicate final state = %+v, want enabled=false memberSet=false", it)
		}
		if it := byKey["subagent:sub_004"]; it.Enabled || !it.MemberSet {
			t.Fatalf("subagent duplicate final state = %+v, want enabled=false memberSet=true", it)
		}
		if len(db.revocations) != 1 || !slices.Equal(db.revocations[0].keys, []string{"mcp:mcp_001", "plugin:plg_002"}) {
			t.Fatalf("revocations = %+v, want [mcp:mcp_001 plugin:plg_002]", db.revocations)
		}
		items := db.audits[0].params["items"].([]any)
		if len(items) != len(toggles) {
			t.Fatalf("audit items len=%d, want %d", len(items), len(toggles))
		}
	})

	t.Run("invalid_toggle_fails_before_any_write", func(t *testing.T) {
		t.Parallel()
		db, _ := newCapSetInstFixtureDB(5)
		st := &capSetInstStore{db: db, enableTx: true}
		syncer := &capSetInstSyncer{}
		svc := NewCapabilityService(st, audit.NewRecorder(clk), nil, nil, nil)
		svc.SetSyncer(syncer)

		toggles := []InstanceToggle{
			{Type: domain.CapabilitySkill, ID: "skl_000", Enabled: &on},
			{Type: domain.CapabilityMCP, ID: "mcp_001", Enabled: &off},
			{Type: domain.CapabilitySkill, ID: "skl_missing_first", Enabled: &on},
			{Type: domain.CapabilityMCP, ID: "mcp_missing_second", Enabled: &off},
		}
		_, err := svc.SetInstance(capSetInstOwnerCtx(), "ins_1", toggles)
		if err == nil {
			t.Fatalf("expected invalid argument error")
		}
		var ae *errs.Error
		if !errors.As(err, &ae) || ae.Code != errs.CodeInvalidArgument {
			t.Fatalf("expected CodeInvalidArgument, got %v", err)
		}
		if !strings.Contains(err.Error(), "skill skl_missing_first is not available to this instance") {
			t.Fatalf("expected first invalid toggle in error, got %v", err)
		}
		if len(db.writeOps) != 0 || st.sendBatchCalls.Load() != 0 || st.directToggleExec.Load() != 0 || st.toggleRTTs.Load() != 0 {
			t.Fatalf("expected zero toggle writes on validation failure: ops=%d batch=%d direct=%d rtts=%d",
				len(db.writeOps), st.sendBatchCalls.Load(), st.directToggleExec.Load(), st.toggleRTTs.Load())
		}
		if len(db.audits) != 0 || len(db.revocations) != 0 || len(syncer.calls) != 0 {
			t.Fatalf("expected zero side effects on validation failure: audits=%d rev=%d sync=%d",
				len(db.audits), len(db.revocations), len(syncer.calls))
		}
	})

	t.Run("batch_write_error_closes_batch_and_skips_post_steps", func(t *testing.T) {
		t.Parallel()
		db, toggles := newCapSetInstFixtureDB(5)
		db.failToggleWriteAt = 3
		db.failToggleErr = errors.New("boom write failure")
		st := &capSetInstStore{db: db, enableTx: true}
		syncer := &capSetInstSyncer{}
		svc := NewCapabilityService(st, audit.NewRecorder(clk), nil, nil, nil)
		svc.SetSyncer(syncer)

		_, err := svc.SetInstance(capSetInstOwnerCtx(), "ins_1", toggles)
		if !errors.Is(err, db.failToggleErr) {
			t.Fatalf("expected write error %v, got %v", db.failToggleErr, err)
		}
		if st.openBatches.Load() != st.closedBatches.Load() {
			t.Fatalf("batch not closed on error: open=%d closed=%d", st.openBatches.Load(), st.closedBatches.Load())
		}
		if len(db.audits) != 0 || len(db.revocations) != 0 || len(syncer.calls) != 0 {
			t.Fatalf("expected zero post-write effects on batch error: audits=%d rev=%d sync=%d",
				len(db.audits), len(db.revocations), len(syncer.calls))
		}
	})

	t.Run("nil_tx_fallback_preserves_behavior", func(t *testing.T) {
		t.Parallel()
		db, toggles := newCapSetInstFixtureDB(5)
		st := &capSetInstStore{db: db, enableTx: false}
		syncer := &capSetInstSyncer{}
		svc := NewCapabilityService(st, audit.NewRecorder(clk), nil, nil, nil)
		svc.SetSyncer(syncer)

		got, err := svc.SetInstance(capSetInstOwnerCtx(), "ins_1", toggles)
		if err != nil {
			t.Fatalf("SetInstance nil tx fallback: %v", err)
		}
		if len(got.Items) != 5 || len(db.writeOps) != 5 || st.sendBatchCalls.Load() != 0 {
			t.Fatalf("unexpected fallback result: items=%d ops=%d batches=%d", len(got.Items), len(db.writeOps), st.sendBatchCalls.Load())
		}
		if len(db.audits) != 1 || len(db.revocations) != 1 || len(syncer.calls) != 1 {
			t.Fatalf("unexpected fallback side effects: audits=%d rev=%d sync=%d", len(db.audits), len(db.revocations), len(syncer.calls))
		}
	})
}

func BenchmarkCapabilityServiceSetInstanceToggleWrites(b *testing.B) {
	clk := clocktest.New(time.Date(2026, 12, 30, 6, 0, 0, 0, time.UTC))
	ctx := capSetInstOwnerCtx()

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "rtt0ms", delay: 0},
		{name: "rtt2ms", delay: 2 * time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			for _, n := range []int{1, 5, 50, 200} {
				b.Run(fmt.Sprintf("n%d", n), func(b *testing.B) {
					db, toggles := newCapSetInstFixtureDB(n)
					db.skipHistory = true
					st := &capSetInstStore{
						db:          db,
						enableTx:    true,
						rttDelay:    rtt.delay,
						skipHistory: true,
					}
					svc := NewCapabilityService(st, audit.NewRecorder(clk), nil, nil, nil)

					b.ReportAllocs()
					b.ResetTimer()
					for range b.N {
						if _, err := svc.SetInstance(ctx, "ins_1", toggles); err != nil {
							b.Fatalf("SetInstance: %v", err)
						}
					}
					b.StopTimer()
					b.ReportMetric(float64(st.toggleRTTs.Load())/float64(b.N), "toggle-rtts/op")
					b.ReportMetric(float64(st.totalRTTs.Load())/float64(b.N), "total-rtts/op")
					b.ReportMetric(float64(st.sendBatchCalls.Load())/float64(b.N), "sendbatch/op")
				})
			}
		})
	}
}
