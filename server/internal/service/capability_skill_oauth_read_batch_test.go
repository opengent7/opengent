package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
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

func capSkillOAuthQueryName(sql string) string {
	switch {
	case strings.Contains(sql, "-- name: ListProjectRolesOfUser"):
		return "ListProjectRolesOfUser"
	case strings.Contains(sql, "-- name: ListCapabilityAssignmentsForProjects"):
		return "ListCapabilityAssignmentsForProjects"
	case strings.Contains(sql, "-- name: GetSkill :one"):
		return "GetSkill"
	case strings.Contains(sql, "-- name: ListSkillVersions"):
		return "ListSkillVersions"
	case strings.Contains(sql, "-- name: GetMcpServer :one"):
		return "GetMcpServer"
	case strings.Contains(sql, "-- name: GetMCPOAuthToken :one"):
		return "GetMCPOAuthToken"
	case strings.Contains(sql, "-- name: DeleteMCPOAuthToken"):
		return "DeleteMCPOAuthToken"
	default:
		return "unknown"
	}
}

type capSkillOAuthFakeDB struct {
	userRoles     map[string]map[string]string
	skills        map[string]sqlc.Skill
	skillVersions map[string][]sqlc.ListSkillVersionsRow
	mcps          map[string]sqlc.McpServer
	oauthTokens   map[string]sqlc.McpOauthToken
	assignments   []sqlc.CapabilityAssignment

	failByQuery map[string]error
	skipHistory bool

	queries atomic.Int64

	mu             sync.Mutex
	executed       []string
	oauthTokenArgs []sqlc.GetMCPOAuthTokenParams
	assignProjects [][]string
}

func (d *capSkillOAuthFakeDB) record(op string) error {
	d.queries.Add(1)
	if !d.skipHistory {
		d.mu.Lock()
		d.executed = append(d.executed, op)
		d.mu.Unlock()
	}
	if d.failByQuery != nil {
		if err, ok := d.failByQuery[op]; ok {
			return err
		}
	}
	return nil
}

func (d *capSkillOAuthFakeDB) executedCount(op string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, q := range d.executed {
		if q == op {
			n++
		}
	}
	return n
}

func (d *capSkillOAuthFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, fmt.Errorf("unexpected write Exec on read path: %s", sql)
}

func (d *capSkillOAuthFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch capSkillOAuthQueryName(sql) {
	case "ListProjectRolesOfUser":
		if err := d.record("ListProjectRolesOfUser"); err != nil {
			return nil, err
		}
		userID := args[1].(string)
		out := make([]sqlc.ListProjectRolesOfUserRow, 0, len(d.userRoles[userID]))
		for pid, role := range d.userRoles[userID] {
			out = append(out, sqlc.ListProjectRolesOfUserRow{ProjectID: pid, Role: role})
		}
		slices.SortFunc(out, func(a, b sqlc.ListProjectRolesOfUserRow) int {
			return strings.Compare(a.ProjectID, b.ProjectID)
		})
		return &capReadRoleRows{items: out, idx: -1}, nil

	case "ListCapabilityAssignmentsForProjects":
		if err := d.record("ListCapabilityAssignmentsForProjects"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		projectIDs := args[1].([]string)
		if !d.skipHistory {
			d.mu.Lock()
			d.assignProjects = append(d.assignProjects, slices.Clone(projectIDs))
			d.mu.Unlock()
		}
		var out []sqlc.CapabilityAssignment
		for _, a := range d.assignments {
			if a.TenantID == tenantID && (a.ProjectID == "" || slices.Contains(projectIDs, a.ProjectID)) {
				out = append(out, a)
			}
		}
		return &fakePluginAssignmentRows{items: out, idx: -1}, nil

	case "ListSkillVersions":
		if err := d.record("ListSkillVersions"); err != nil {
			return nil, err
		}
		tenantID, skillID := args[0].(string), args[1].(string)
		var out []sqlc.ListSkillVersionsRow
		for _, v := range d.skillVersions[skillID] {
			if v.TenantID == tenantID {
				out = append(out, v)
			}
		}
		return &capSkillVersionRows{items: out, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *capSkillOAuthFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch capSkillOAuthQueryName(sql) {
	case "GetSkill":
		if err := d.record("GetSkill"); err != nil {
			return capReadErrorRow{err: err}
		}
		tenantID, id := args[0].(string), args[1].(string)
		r, ok := d.skills[id]
		if !ok || r.TenantID != tenantID {
			return capReadErrorRow{err: pgx.ErrNoRows}
		}
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = r.ID
			*dest[1].(*string) = r.TenantID
			*dest[2].(*string) = r.Scope
			*dest[3].(*string) = r.ProjectID
			*dest[4].(*string) = r.Name
			*dest[5].(*string) = r.Description
			*dest[6].(*[]string) = r.ApplicableAgents
			*dest[7].(*string) = r.Status
			*dest[8].(*pgtype.Text) = r.CurrentVersionID
			*dest[9].(*pgtype.Text) = r.CreatedBy
			*dest[10].(*pgtype.Timestamptz) = r.CreatedAt
			*dest[11].(*pgtype.Timestamptz) = r.UpdatedAt
			*dest[12].(*pgtype.Text) = r.ProjectRefID
			return nil
		}}

	case "GetMcpServer":
		if err := d.record("GetMcpServer"); err != nil {
			return capReadErrorRow{err: err}
		}
		tenantID, id := args[0].(string), args[1].(string)
		r, ok := d.mcps[id]
		if !ok || r.TenantID != tenantID {
			return capReadErrorRow{err: pgx.ErrNoRows}
		}
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = r.ID
			*dest[1].(*string) = r.TenantID
			*dest[2].(*string) = r.Scope
			*dest[3].(*string) = r.ProjectID
			*dest[4].(*string) = r.Name
			*dest[5].(*string) = r.Description
			*dest[6].(*string) = r.Kind
			*dest[7].(*[]byte) = r.Config
			*dest[8].(*[]string) = r.SecretIds
			*dest[9].(*[]string) = r.ApplicableAgents
			*dest[10].(*int32) = r.ConfigVersion
			*dest[11].(*string) = r.Status
			*dest[12].(*pgtype.Text) = r.CreatedBy
			*dest[13].(*pgtype.Timestamptz) = r.CreatedAt
			*dest[14].(*pgtype.Timestamptz) = r.UpdatedAt
			*dest[15].(*string) = r.ScanStatus
			*dest[16].(*[]byte) = r.ScanReport
			*dest[17].(*pgtype.Text) = r.ProjectRefID
			return nil
		}}

	case "GetMCPOAuthToken":
		if err := d.record("GetMCPOAuthToken"); err != nil {
			return capReadErrorRow{err: err}
		}
		param := sqlc.GetMCPOAuthTokenParams{
			TenantID:    args[0].(string),
			McpServerID: args[1].(string),
			UserID:      args[2].(string),
		}
		if !d.skipHistory {
			d.mu.Lock()
			d.oauthTokenArgs = append(d.oauthTokenArgs, param)
			d.mu.Unlock()
		}
		tok, ok := d.oauthTokens[param.TenantID+":"+param.McpServerID+":"+param.UserID]
		if !ok {
			return capReadErrorRow{err: pgx.ErrNoRows}
		}
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = tok.TenantID
			*dest[1].(*string) = tok.McpServerID
			*dest[2].(*string) = tok.UserID
			*dest[3].(*[]byte) = tok.AccessTokenEnc
			*dest[4].(*[]byte) = tok.RefreshTokenEnc
			*dest[5].(*string) = tok.TokenType
			*dest[6].(*string) = tok.Scope
			*dest[7].(*pgtype.Timestamptz) = tok.ExpiresAt
			*dest[8].(*pgtype.Timestamptz) = tok.CreatedAt
			*dest[9].(*pgtype.Timestamptz) = tok.UpdatedAt
			return nil
		}}

	default:
		return capReadErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type capSkillVersionRows struct {
	fakeEmptyRows
	items []sqlc.ListSkillVersionsRow
	idx   int
}

func (r *capSkillVersionRows) Next() bool {
	r.idx++
	return r.idx < len(r.items)
}

func (r *capSkillVersionRows) Scan(dest ...any) error {
	it := r.items[r.idx]
	*dest[0].(*string) = it.ID
	*dest[1].(*string) = it.TenantID
	*dest[2].(*string) = it.SkillID
	*dest[3].(*int32) = it.Version
	*dest[4].(*string) = it.Sha256
	*dest[5].(*int64) = it.SizeBytes
	*dest[6].(*[]byte) = it.Source
	*dest[7].(*string) = it.GitCommit
	*dest[8].(*string) = it.ScanStatus
	*dest[9].(*[]byte) = it.ScanReport
	*dest[10].(*pgtype.Text) = it.CreatedBy
	*dest[11].(*pgtype.Timestamptz) = it.CreatedAt
	return nil
}

type capSkillOAuthDispatchDBTX struct {
	base *capSkillOAuthBaseStore
}

func (d *capSkillOAuthDispatchDBTX) beforeDispatch(sql string) error {
	name := capSkillOAuthQueryName(sql)
	d.base.recordDispatched(name)
	d.base.addRTT(1)
	if d.base.dispatchErrByQuery != nil {
		if err, ok := d.base.dispatchErrByQuery[name]; ok {
			return err
		}
	}
	return nil
}

func (d *capSkillOAuthDispatchDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := d.beforeDispatch(sql); err != nil {
		return pgconn.CommandTag{}, err
	}
	return d.base.db.Exec(ctx, sql, args...)
}

func (d *capSkillOAuthDispatchDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := d.beforeDispatch(sql); err != nil {
		return nil, err
	}
	return d.base.db.Query(ctx, sql, args...)
}

func (d *capSkillOAuthDispatchDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := d.beforeDispatch(sql); err != nil {
		return capReadErrorRow{err: err}
	}
	return d.base.db.QueryRow(ctx, sql, args...)
}

type capSkillOAuthBaseStore struct {
	db                 *capSkillOAuthFakeDB
	rttDelay           time.Duration
	skipHistory        bool
	dispatchErrByQuery map[string]error

	batchCalls        atomic.Int64
	withScopeCalls    atomic.Int64
	withScopeTxCalls  atomic.Int64
	readOnlyTxs       atomic.Int64
	readWriteTxs      atomic.Int64
	rtts              atomic.Int64
	dispatchedQueries atomic.Int64

	mu         sync.Mutex
	scopes     []store.Scope
	dispatched []string
}

func (s *capSkillOAuthBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 && n > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *capSkillOAuthBaseStore) recordScope(sc store.Scope) {
	if s.skipHistory {
		return
	}
	s.mu.Lock()
	s.scopes = append(s.scopes, sc)
	s.mu.Unlock()
}

func (s *capSkillOAuthBaseStore) recordDispatched(name string) {
	s.dispatchedQueries.Add(1)
	if s.skipHistory {
		return
	}
	s.mu.Lock()
	s.dispatched = append(s.dispatched, name)
	s.mu.Unlock()
}

func (s *capSkillOAuthBaseStore) dispatchedCount(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, q := range s.dispatched {
		if q == name {
			n++
		}
	}
	return n
}

func (s *capSkillOAuthBaseStore) Queries() *sqlc.Queries {
	return sqlc.New(s.db)
}

func (s *capSkillOAuthBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *capSkillOAuthBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if scope.ReadOnly {
		s.readOnlyTxs.Add(1)
	} else {
		s.readWriteTxs.Add(1)
	}
	s.recordScope(scope)
	s.addRTT(2)
	err := fn(sqlc.New(&capSkillOAuthDispatchDBTX{base: s}))
	s.addRTT(1)
	return err
}

func (s *capSkillOAuthBaseStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withScopeTxCalls.Add(1)
	if scope.ReadOnly {
		s.readOnlyTxs.Add(1)
	} else {
		s.readWriteTxs.Add(1)
	}
	s.recordScope(scope)
	s.addRTT(2)
	err := fn(sqlc.New(&capSkillOAuthDispatchDBTX{base: s}), nil)
	s.addRTT(1)
	return err
}

type capSkillOAuthFallbackStore struct {
	capSkillOAuthBaseStore
}

type capSkillOAuthBatchStore struct {
	capSkillOAuthBaseStore
}

func (s *capSkillOAuthBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	s.readOnlyTxs.Add(1)
	s.recordScope(scope)

	return storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		s.dispatchedQueries.Add(int64(len(captured)))
		var dispatchErr error
		for _, cq := range captured {
			name := capSkillOAuthQueryName(cq.SQL)
			if !s.skipHistory {
				s.mu.Lock()
				s.dispatched = append(s.dispatched, name)
				s.mu.Unlock()
			}
			if dispatchErr == nil && s.dispatchErrByQuery != nil {
				if err, ok := s.dispatchErrByQuery[name]; ok {
					dispatchErr = err
				}
			}
		}
		s.addRTT(1)
		return dispatchErr
	}, steps...)
}

type capSkillOAuthStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *capSkillOAuthFakeDB) (Store, *capSkillOAuthBaseStore)
}

func capSkillOAuthStoreModes() []capSkillOAuthStoreMode {
	return []capSkillOAuthStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *capSkillOAuthFakeDB) (Store, *capSkillOAuthBaseStore) {
				st := &capSkillOAuthBatchStore{capSkillOAuthBaseStore: capSkillOAuthBaseStore{db: db}}
				return st, &st.capSkillOAuthBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *capSkillOAuthFakeDB) (Store, *capSkillOAuthBaseStore) {
				st := &capSkillOAuthFallbackStore{capSkillOAuthBaseStore: capSkillOAuthBaseStore{db: db}}
				return st, &st.capSkillOAuthBaseStore
			},
		},
	}
}

func capSkillOAuthCtx(userID, tenantRole string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   "ten_1",
		Slug:       "acme",
		Status:     domain.TenantActive,
		Role:       tenantRole,
		SuperAdmin: superAdmin,
	})
}

func runLegacyListSkillVersions(ctx context.Context, s *CapabilityService, id string) ([]SkillVersionView, error) {
	var rows []sqlc.ListSkillVersionsRow
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if _, err := loadSkill(ctx, q, a, id, false); err != nil {
			return err
		}
		var err error
		rows, err = q.ListSkillVersions(ctx, sqlc.ListSkillVersionsParams{TenantID: a.tenantID, SkillID: id})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list skill versions: %w", err)
	}
	return mapRowsErr(rows, newSkillVersionView)
}

func runLegacyGetMCPOAuthStatus(ctx context.Context, s *CapabilityService, mcpID string) (MCPOAuthTokenStatusView, error) {
	var out MCPOAuthTokenStatusView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		r, _, tokenScope, tokenUserID, err := loadMCPOAuthAccess(ctx, q, a, mcpID, false, false)
		if err != nil {
			return err
		}
		out.TokenScope = tokenScope
		tok, err := q.GetMCPOAuthToken(ctx, sqlc.GetMCPOAuthTokenParams{
			TenantID:    a.tenantID,
			McpServerID: r.ID,
			UserID:      tokenUserID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out.Connected = true
		out.Scope = tok.Scope
		out.HasRefreshToken = len(tok.RefreshTokenEnc) > 0
		out.ExpiresAt = utcTimePtr(tok.ExpiresAt)
		out.UpdatedAt = utcTimePtr(tok.UpdatedAt)
		return nil
	})
	if err != nil {
		return MCPOAuthTokenStatusView{}, fmt.Errorf("get mcp oauth status: %w", err)
	}
	return out, nil
}

func newCapSkillOAuthFixtureDB() *capSkillOAuthFakeDB {
	baseTime := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	now := ts(baseTime)
	exp := ts(baseTime.Add(2 * time.Hour))
	upd := ts(baseTime.Add(5 * time.Minute))

	mustJSON := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		return b
	}

	sharedOAuthCfg := mustJSON(domain.MCPConfig{
		Remote: &domain.MCPRemote{
			URL:          "https://mcp.shared.example/v1",
			Transport:    "streamable_http",
			DeliveryMode: domain.MCPDeliveryGateway,
			OAuth: &domain.MCPRemoteOAuth{
				AuthorizationURL: "https://idp.example/authorize",
				TokenURL:         "https://idp.example/token",
				ClientID:         "cid_shared",
				TokenScope:       domain.MCPOAuthTokenScopeShared,
			},
		},
	})
	perUserOAuthCfg := mustJSON(domain.MCPConfig{
		Remote: &domain.MCPRemote{
			URL:          "https://mcp.user.example/v1",
			Transport:    "streamable_http",
			DeliveryMode: domain.MCPDeliveryGateway,
			OAuth: &domain.MCPRemoteOAuth{
				AuthorizationURL: "https://idp.example/authorize",
				TokenURL:         "https://idp.example/token",
				ClientID:         "cid_per_user",
				TokenScope:       domain.MCPOAuthTokenScopePerUser,
			},
		},
	})
	noOAuthRemoteCfg := mustJSON(domain.MCPConfig{
		Remote: &domain.MCPRemote{
			URL:          "https://mcp.plain.example/v1",
			Transport:    "streamable_http",
			DeliveryMode: domain.MCPDeliveryDirect,
		},
	})
	stdioCfg := mustJSON(domain.MCPConfig{
		Stdio: &domain.MCPStdio{Command: "npx"},
	})

	scanReport := []byte(`{"status":"low","score":10,"findings":[{"rule_id":"r1","severity":"low","file":"SKILL.md","line":1,"message":"note"}]}`)
	gitSource := []byte(`{"type":"git","url":"https://git.example/repo","ref":"main","commit":"abc123"}`)
	uploadSource := []byte(`{"type":"upload"}`)

	return &capSkillOAuthFakeDB{
		userRoles: map[string]map[string]string{
			"usr_tadmin":    {},
			"usr_super":     {},
			"usr_padmin_a":  {"prj_a": authz.ProjectAdmin},
			"usr_member_a":  {"prj_a": authz.ProjectMember},
			"usr_member_b":  {"prj_b": authz.ProjectMember},
			"usr_member_ab": {"prj_b": authz.ProjectMember, "prj_a": authz.ProjectMember},
			"usr_zero":      {},
		},
		skills: map[string]sqlc.Skill{
			"skl_t_assigned": {
				ID: "skl_t_assigned", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "skill-assigned",
				Status: domain.CapabilityActive, CurrentVersionID: text("skv_2"), CreatedAt: now, UpdatedAt: now,
			},
			"skl_t_optin": {
				ID: "skl_t_optin", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "skill-optin",
				Status: domain.CapabilityActive, CurrentVersionID: text("skv_opt_1"), CreatedAt: now, UpdatedAt: now,
			},
			"skl_t_dis_a": {
				ID: "skl_t_dis_a", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "skill-disabled-in-a",
				Status: domain.CapabilityActive, CurrentVersionID: text("skv_dis_1"), CreatedAt: now, UpdatedAt: now,
			},
			"skl_t_blocked": {
				ID: "skl_t_blocked", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "skill-blocked",
				Status: domain.CapabilityBlocked, CurrentVersionID: text("skv_blk_1"), CreatedAt: now, UpdatedAt: now,
			},
			"skl_p_a": {
				ID: "skl_p_a", TenantID: "ten_1", Scope: "project", ProjectID: "prj_a", Name: "skill-proj-a",
				Status: domain.CapabilityActive, CurrentVersionID: text("skv_pa_1"), CreatedAt: now, UpdatedAt: now,
			},
			"skl_p_a_blocked": {
				ID: "skl_p_a_blocked", TenantID: "ten_1", Scope: "project", ProjectID: "prj_a", Name: "skill-proj-a-blocked",
				Status: domain.CapabilityBlocked, CurrentVersionID: text("skv_pab_1"), CreatedAt: now, UpdatedAt: now,
			},
			"skl_p_b": {
				ID: "skl_p_b", TenantID: "ten_1", Scope: "project", ProjectID: "prj_b", Name: "skill-proj-b",
				Status: domain.CapabilityActive, CurrentVersionID: text("skv_pb_1"), CreatedAt: now, UpdatedAt: now,
			},
			"skl_t_empty": {
				ID: "skl_t_empty", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "skill-empty",
				Status: domain.CapabilityActive, CreatedAt: now, UpdatedAt: now,
			},
		},
		skillVersions: map[string][]sqlc.ListSkillVersionsRow{
			"skl_t_assigned": {
				{
					ID: "skv_2", TenantID: "ten_1", SkillID: "skl_t_assigned", Version: 2, Sha256: "sha_2",
					SizeBytes: 2048, Source: gitSource, GitCommit: "abc123", ScanStatus: "low", ScanReport: scanReport,
					CreatedBy: text("usr_tadmin"), CreatedAt: upd,
				},
				{
					ID: "skv_1", TenantID: "ten_1", SkillID: "skl_t_assigned", Version: 1, Sha256: "sha_1",
					SizeBytes: 1024, Source: uploadSource, GitCommit: "", ScanStatus: "clean",
					CreatedBy: text("usr_tadmin"), CreatedAt: now,
				},
			},
			"skl_t_optin": {
				{
					ID: "skv_opt_1", TenantID: "ten_1", SkillID: "skl_t_optin", Version: 1, Sha256: "sha_opt",
					SizeBytes: 512, Source: uploadSource, ScanStatus: "clean", CreatedBy: text("usr_tadmin"), CreatedAt: now,
				},
			},
			"skl_t_dis_a": {
				{
					ID: "skv_dis_1", TenantID: "ten_1", SkillID: "skl_t_dis_a", Version: 1, Sha256: "sha_dis",
					SizeBytes: 512, Source: uploadSource, ScanStatus: "clean", CreatedBy: text("usr_tadmin"), CreatedAt: now,
				},
			},
			"skl_t_blocked": {
				{
					ID: "skv_blk_1", TenantID: "ten_1", SkillID: "skl_t_blocked", Version: 1, Sha256: "sha_blk",
					SizeBytes: 256, Source: uploadSource, ScanStatus: "high", CreatedBy: text("usr_tadmin"), CreatedAt: now,
				},
			},
			"skl_p_a": {
				{
					ID: "skv_pa_1", TenantID: "ten_1", SkillID: "skl_p_a", Version: 1, Sha256: "sha_pa",
					SizeBytes: 768, Source: uploadSource, ScanStatus: "clean", CreatedBy: text("usr_padmin_a"), CreatedAt: now,
				},
			},
			"skl_p_a_blocked": {
				{
					ID: "skv_pab_1", TenantID: "ten_1", SkillID: "skl_p_a_blocked", Version: 1, Sha256: "sha_pab",
					SizeBytes: 128, Source: uploadSource, ScanStatus: "high", CreatedBy: text("usr_padmin_a"), CreatedAt: now,
				},
			},
			"skl_p_b": {
				{
					ID: "skv_pb_1", TenantID: "ten_1", SkillID: "skl_p_b", Version: 1, Sha256: "sha_pb",
					SizeBytes: 384, Source: uploadSource, ScanStatus: "clean", CreatedBy: text("usr_member_b"), CreatedAt: now,
				},
			},
		},
		mcps: map[string]sqlc.McpServer{
			"mcp_t_shared": {
				ID: "mcp_t_shared", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "mcp-shared",
				Kind: "remote", Config: sharedOAuthCfg, Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			"mcp_t_shared_unconn": {
				ID: "mcp_t_shared_unconn", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "mcp-shared-unconn",
				Kind: "remote", Config: sharedOAuthCfg, Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			"mcp_t_peruser": {
				ID: "mcp_t_peruser", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "mcp-peruser",
				Kind: "remote", Config: perUserOAuthCfg, Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			"mcp_t_optin": {
				ID: "mcp_t_optin", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "mcp-optin",
				Kind: "remote", Config: sharedOAuthCfg, Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			"mcp_t_dis_a": {
				ID: "mcp_t_dis_a", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "mcp-disabled-in-a",
				Kind: "remote", Config: sharedOAuthCfg, Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			"mcp_t_dis_a_nooauth": {
				ID: "mcp_t_dis_a_nooauth", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "mcp-disabled-nooauth",
				Kind: "remote", Config: noOAuthRemoteCfg, Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			"mcp_t_dis_a_badcfg": {
				ID: "mcp_t_dis_a_badcfg", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "mcp-disabled-badcfg",
				Kind: "remote", Config: []byte(`{malformed`), Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			"mcp_t_nooauth": {
				ID: "mcp_t_nooauth", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "mcp-no-oauth",
				Kind: "remote", Config: noOAuthRemoteCfg, Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			"mcp_t_stdio": {
				ID: "mcp_t_stdio", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "mcp-stdio",
				Kind: "stdio", Config: stdioCfg, Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			"mcp_t_badcfg": {
				ID: "mcp_t_badcfg", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "mcp-badcfg",
				Kind: "remote", Config: []byte(`{malformed`), Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			"mcp_t_blocked": {
				ID: "mcp_t_blocked", TenantID: "ten_1", Scope: "tenant", ProjectID: "", Name: "mcp-blocked",
				Kind: "remote", Config: sharedOAuthCfg, Status: domain.CapabilityBlocked, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			"mcp_p_a_peruser": {
				ID: "mcp_p_a_peruser", TenantID: "ten_1", Scope: "project", ProjectID: "prj_a", Name: "mcp-proj-a-peruser",
				Kind: "remote", Config: perUserOAuthCfg, Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			"mcp_p_a_blocked": {
				ID: "mcp_p_a_blocked", TenantID: "ten_1", Scope: "project", ProjectID: "prj_a", Name: "mcp-proj-a-blocked",
				Kind: "remote", Config: sharedOAuthCfg, Status: domain.CapabilityBlocked, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
			"mcp_p_b": {
				ID: "mcp_p_b", TenantID: "ten_1", Scope: "project", ProjectID: "prj_b", Name: "mcp-proj-b",
				Kind: "remote", Config: sharedOAuthCfg, Status: domain.CapabilityActive, ConfigVersion: 1, CreatedAt: now, UpdatedAt: now,
			},
		},
		oauthTokens: map[string]sqlc.McpOauthToken{
			"ten_1:mcp_t_shared:": {
				TenantID: "ten_1", McpServerID: "mcp_t_shared", UserID: "",
				AccessTokenEnc: []byte("enc_access"), RefreshTokenEnc: []byte("enc_refresh"),
				TokenType: "Bearer", Scope: "read write", ExpiresAt: exp, CreatedAt: now, UpdatedAt: upd,
			},
			"ten_1:mcp_t_optin:": {
				TenantID: "ten_1", McpServerID: "mcp_t_optin", UserID: "",
				AccessTokenEnc: []byte("enc_access_opt"), RefreshTokenEnc: nil,
				TokenType: "Bearer", Scope: "read", ExpiresAt: pgtype.Timestamptz{}, CreatedAt: now, UpdatedAt: upd,
			},
			"ten_1:mcp_t_peruser:usr_member_a": {
				TenantID: "ten_1", McpServerID: "mcp_t_peruser", UserID: "usr_member_a",
				AccessTokenEnc: []byte("enc_u_access"), RefreshTokenEnc: []byte("enc_u_refresh"),
				TokenType: "Bearer", Scope: "user:read", ExpiresAt: exp, CreatedAt: now, UpdatedAt: upd,
			},
			"ten_1:mcp_t_peruser:usr_tadmin": {
				TenantID: "ten_1", McpServerID: "mcp_t_peruser", UserID: "usr_tadmin",
				AccessTokenEnc: []byte("enc_a_access"), RefreshTokenEnc: nil,
				TokenType: "Bearer", Scope: "admin:read", ExpiresAt: exp, CreatedAt: now, UpdatedAt: upd,
			},
			"ten_1:mcp_p_a_peruser:usr_member_a": {
				TenantID: "ten_1", McpServerID: "mcp_p_a_peruser", UserID: "usr_member_a",
				AccessTokenEnc: []byte("enc_pa_access"), RefreshTokenEnc: []byte("enc_pa_refresh"),
				TokenType: "Bearer", Scope: "project:read", ExpiresAt: exp, CreatedAt: now, UpdatedAt: upd,
			},
			"ten_1:mcp_t_dis_a:": {
				TenantID: "ten_1", McpServerID: "mcp_t_dis_a", UserID: "",
				AccessTokenEnc: []byte("enc_dis"), RefreshTokenEnc: []byte("enc_dis_r"),
				TokenType: "Bearer", Scope: "dis", ExpiresAt: exp, CreatedAt: now, UpdatedAt: upd,
			},
			"ten_1:mcp_t_blocked:": {
				TenantID: "ten_1", McpServerID: "mcp_t_blocked", UserID: "",
				AccessTokenEnc: []byte("enc_blk"), RefreshTokenEnc: nil,
				TokenType: "Bearer", Scope: "blk", ExpiresAt: exp, CreatedAt: now, UpdatedAt: upd,
			},
			"ten_1:mcp_p_a_blocked:": {
				TenantID: "ten_1", McpServerID: "mcp_p_a_blocked", UserID: "",
				AccessTokenEnc: []byte("enc_pab"), RefreshTokenEnc: nil,
				TokenType: "Bearer", Scope: "pab", ExpiresAt: exp, CreatedAt: now, UpdatedAt: upd,
			},
			"ten_1:mcp_p_b:": {
				TenantID: "ten_1", McpServerID: "mcp_p_b", UserID: "",
				AccessTokenEnc: []byte("enc_pb"), RefreshTokenEnc: nil,
				TokenType: "Bearer", Scope: "pb", ExpiresAt: exp, CreatedAt: now, UpdatedAt: upd,
			},
		},
		assignments: []sqlc.CapabilityAssignment{
			{TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilitySkill, CapabilityID: "skl_t_assigned", Mode: domain.ModeDefault},
			{TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilitySkill, CapabilityID: "skl_t_optin", Mode: domain.ModeOptional},
			{TenantID: "ten_1", ProjectID: "prj_a", CapabilityType: domain.CapabilitySkill, CapabilityID: "skl_t_dis_a", Mode: domain.ModeDisabled},
			{TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_t_shared", Mode: domain.ModeDefault},
			{TenantID: "ten_1", ProjectID: "", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_t_optin", Mode: domain.ModeOptional},
			{TenantID: "ten_1", ProjectID: "prj_a", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_t_dis_a", Mode: domain.ModeDisabled},
			{TenantID: "ten_1", ProjectID: "prj_a", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_t_dis_a_nooauth", Mode: domain.ModeDisabled},
			{TenantID: "ten_1", ProjectID: "prj_a", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_t_dis_a_badcfg", Mode: domain.ModeDisabled},
		},
	}
}

func assertSkillOAuthReadOnlyScopes(t *testing.T, base *capSkillOAuthBaseStore, wantUserID string, wantStage1RR bool) {
	t.Helper()
	require.Equal(t, int64(0), base.withScopeTxCalls.Load(), "must not use WithScopeTx")
	require.Equal(t, int64(0), base.readWriteTxs.Load(), "must not open RW transactions")
	base.mu.Lock()
	scopes := slices.Clone(base.scopes)
	base.mu.Unlock()
	require.NotEmpty(t, scopes)
	for i, sc := range scopes {
		require.True(t, sc.ReadOnly, "scope[%d].ReadOnly must be true", i)
		require.Equal(t, "ten_1", sc.TenantID, "scope[%d].TenantID", i)
		require.Equal(t, wantUserID, sc.UserID, "scope[%d].UserID", i)
		if i == 0 {
			require.Equal(t, wantStage1RR, sc.RepeatableRead, "scope[0].RepeatableRead")
		} else {
			require.False(t, sc.RepeatableRead, "scope[%d].RepeatableRead", i)
		}
	}
}

func TestCapabilitySkillVersionsStagedReadBatch(t *testing.T) {
	t.Parallel()

	type tcSpec struct {
		name              string
		userID            string
		tenantRole        string
		superAdmin        bool
		skillID           string
		wantErrCode       errs.Code
		wantCount         int
		wantStage1RR      bool
		wantBatchRTTs     int64
		wantListVersions  int
		wantAssignQueries int
		wantRoleQueries   int
	}

	cases := []tcSpec{
		{
			name: "super_admin_tenant_assigned", userID: "usr_super", superAdmin: true,
			skillID: "skl_t_assigned", wantCount: 2, wantBatchRTTs: 2, wantListVersions: 1,
		},
		{
			name: "tenant_admin_tenant_blocked", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
			skillID: "skl_t_blocked", wantCount: 1, wantBatchRTTs: 2, wantListVersions: 1,
		},
		{
			name: "tenant_admin_empty_versions", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
			skillID: "skl_t_empty", wantCount: 0, wantBatchRTTs: 2, wantListVersions: 1,
		},
		{
			name: "tenant_admin_missing_skill", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
			skillID: "skl_missing", wantErrCode: errs.CodeNotFound, wantBatchRTTs: 1, wantListVersions: 0,
		},
		{
			name: "project_admin_tenant_disabled_allowed", userID: "usr_padmin_a", tenantRole: authz.Member,
			skillID: "skl_t_dis_a", wantCount: 1, wantStage1RR: true, wantBatchRTTs: 3, wantListVersions: 1, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "project_admin_project_blocked_allowed", userID: "usr_padmin_a", tenantRole: authz.Member,
			skillID: "skl_p_a_blocked", wantCount: 1, wantStage1RR: true, wantBatchRTTs: 2, wantListVersions: 1, wantRoleQueries: 1,
		},
		{
			name: "project_admin_tenant_blocked_hidden", userID: "usr_padmin_a", tenantRole: authz.Member,
			skillID: "skl_t_blocked", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 1, wantRoleQueries: 1,
		},
		{
			name: "member_tenant_assigned", userID: "usr_member_a", tenantRole: authz.Member,
			skillID: "skl_t_assigned", wantCount: 2, wantStage1RR: true, wantBatchRTTs: 3, wantListVersions: 1, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "member_tenant_optin", userID: "usr_member_a", tenantRole: authz.Member,
			skillID: "skl_t_optin", wantCount: 1, wantStage1RR: true, wantBatchRTTs: 3, wantListVersions: 1, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "member_tenant_disabled_hidden", userID: "usr_member_a", tenantRole: authz.Member,
			skillID: "skl_t_dis_a", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 2, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "multi_project_member_disabled_in_a_visible_in_b", userID: "usr_member_ab", tenantRole: authz.Member,
			skillID: "skl_t_dis_a", wantCount: 1, wantStage1RR: true, wantBatchRTTs: 3, wantListVersions: 1, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "member_project_a_visible_skips_assignments", userID: "usr_member_a", tenantRole: authz.Member,
			skillID: "skl_p_a", wantCount: 1, wantStage1RR: true, wantBatchRTTs: 2, wantListVersions: 1, wantRoleQueries: 1,
		},
		{
			name: "member_project_a_blocked_hidden", userID: "usr_member_a", tenantRole: authz.Member,
			skillID: "skl_p_a_blocked", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 1, wantRoleQueries: 1,
		},
		{
			name: "member_other_project_hidden", userID: "usr_member_a", tenantRole: authz.Member,
			skillID: "skl_p_b", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 1, wantRoleQueries: 1,
		},
		{
			name: "member_missing_skill", userID: "usr_member_a", tenantRole: authz.Member,
			skillID: "skl_missing", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 1, wantRoleQueries: 1,
		},
		{
			name: "zero_project_non_member_tenant_skill_hidden", userID: "usr_zero", tenantRole: authz.Member,
			skillID: "skl_t_assigned", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 1, wantRoleQueries: 1,
		},
		{
			name: "zero_project_non_member_project_skill_hidden", userID: "usr_zero", tenantRole: authz.Member,
			skillID: "skl_p_a", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 1, wantRoleQueries: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := capSkillOAuthCtx(tc.userID, tc.tenantRole, tc.superAdmin)

			legacyDB := newCapSkillOAuthFixtureDB()
			legacySt := &capSkillOAuthFallbackStore{capSkillOAuthBaseStore: capSkillOAuthBaseStore{db: legacyDB}}
			wantViews, wantErr := runLegacyListSkillVersions(ctx, NewCapabilityService(legacySt, nil, nil, nil, nil), tc.skillID)

			for _, mode := range capSkillOAuthStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := newCapSkillOAuthFixtureDB()
					st, base := mode.make(db)
					svc := NewCapabilityService(st, nil, nil, nil, nil)

					gotViews, gotErr := svc.ListSkillVersions(ctx, tc.skillID)
					if tc.wantErrCode != "" {
						require.Error(t, gotErr)
						require.Equal(t, tc.wantErrCode, errs.From(gotErr).Code)
						require.Error(t, wantErr)
						require.Equal(t, wantErr.Error(), gotErr.Error())
						require.Nil(t, gotViews)
					} else {
						require.NoError(t, wantErr)
						require.NoError(t, gotErr)
						require.Len(t, gotViews, tc.wantCount)
						require.True(t, reflect.DeepEqual(wantViews, gotViews), "got=%+v want=%+v", gotViews, wantViews)
					}

					assertSkillOAuthReadOnlyScopes(t, base, tc.userID, tc.wantStage1RR)
					require.Equal(t, tc.wantListVersions, base.dispatchedCount("ListSkillVersions"))
					require.Equal(t, tc.wantListVersions, db.executedCount("ListSkillVersions"))
					require.Equal(t, tc.wantAssignQueries, base.dispatchedCount("ListCapabilityAssignmentsForProjects"))
					require.Equal(t, tc.wantRoleQueries, base.dispatchedCount("ListProjectRolesOfUser"))
					if mode.usesBatch {
						require.Equal(t, tc.wantBatchRTTs, base.rtts.Load())
						require.Equal(t, tc.wantBatchRTTs, base.batchCalls.Load())
					}
					if tc.userID == "usr_member_ab" && tc.wantAssignQueries > 0 {
						require.Equal(t, [][]string{{"prj_a", "prj_b"}}, db.assignProjects)
					}
				})
			}
		})
	}

	t.Run("AuthFail_NoDBCalls", func(t *testing.T) {
		t.Parallel()
		ctx := capSkillOAuthCtx("usr_outsider", "", false)
		legacyDB := newCapSkillOAuthFixtureDB()
		legacySt := &capSkillOAuthFallbackStore{capSkillOAuthBaseStore: capSkillOAuthBaseStore{db: legacyDB}}
		_, wantErr := runLegacyListSkillVersions(ctx, NewCapabilityService(legacySt, nil, nil, nil, nil), "skl_t_assigned")
		require.Error(t, wantErr)
		for _, mode := range capSkillOAuthStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newCapSkillOAuthFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				_, err := svc.ListSkillVersions(ctx, "skl_t_assigned")
				require.Error(t, err)
				require.Equal(t, errs.CodeNotFound, errs.From(err).Code)
				require.Equal(t, wantErr.Error(), err.Error())
				require.Equal(t, int64(0), base.rtts.Load())
				require.Equal(t, int64(0), base.dispatchedQueries.Load())
			})
		}
	})

	t.Run("StageDispatchErrorPrecedence", func(t *testing.T) {
		t.Parallel()
		roleErr := errors.New("stage1 roles failed")
		getErr := errors.New("stage1 get skill failed")
		assignErr := errors.New("stage2 assignments failed")
		versionsDispatchErr := errors.New("stage3 list versions dispatch failed")

		dispatchCases := []struct {
			name            string
			userID          string
			tenantRole      string
			superAdmin      bool
			skillID         string
			failByQuery     map[string]error
			wantErr         error
			wantCode        errs.Code
			wantBatchRTTs   int64
			wantVersionsDis int
			wantAssignDis   int
		}{
			{
				name: "admin_missing_skips_stage2", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
				skillID: "skl_missing", wantCode: errs.CodeNotFound, wantBatchRTTs: 1,
			},
			{
				name: "admin_stage1_error_skips_stage2", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
				skillID: "skl_t_assigned", failByQuery: map[string]error{"GetSkill": getErr},
				wantErr: getErr, wantBatchRTTs: 1,
			},
			{
				name: "member_stage1_role_error_beats_get_and_skips_later", userID: "usr_member_a", tenantRole: authz.Member,
				skillID: "skl_t_assigned", failByQuery: map[string]error{"ListProjectRolesOfUser": roleErr, "GetSkill": getErr},
				wantErr: roleErr, wantBatchRTTs: 1,
			},
			{
				name: "member_stage1_get_error_skips_later", userID: "usr_member_a", tenantRole: authz.Member,
				skillID: "skl_t_assigned", failByQuery: map[string]error{"GetSkill": getErr},
				wantErr: getErr, wantBatchRTTs: 1,
			},
			{
				name: "member_blocked_skips_stage2_and_stage3", userID: "usr_member_a", tenantRole: authz.Member,
				skillID: "skl_t_blocked", wantCode: errs.CodeNotFound, wantBatchRTTs: 1,
			},
			{
				name: "zero_project_skips_stage2_and_stage3", userID: "usr_zero", tenantRole: authz.Member,
				skillID: "skl_t_assigned", wantCode: errs.CodeNotFound, wantBatchRTTs: 1,
			},
			{
				name: "member_stage2_assign_error_skips_stage3", userID: "usr_member_a", tenantRole: authz.Member,
				skillID: "skl_t_assigned", failByQuery: map[string]error{"ListCapabilityAssignmentsForProjects": assignErr},
				wantErr: assignErr, wantBatchRTTs: 2, wantAssignDis: 1,
			},
			{
				name: "member_stage2_disabled_skips_stage3", userID: "usr_member_a", tenantRole: authz.Member,
				skillID: "skl_t_dis_a", wantCode: errs.CodeNotFound, wantBatchRTTs: 2, wantAssignDis: 1,
			},
			{
				name: "admin_authorized_propagates_stage2_dispatch_error", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
				skillID: "skl_t_assigned", wantErr: versionsDispatchErr, wantBatchRTTs: 2, wantVersionsDis: 1,
			},
			{
				name: "member_authorized_propagates_stage3_dispatch_error", userID: "usr_member_a", tenantRole: authz.Member,
				skillID: "skl_t_assigned", wantErr: versionsDispatchErr, wantBatchRTTs: 3, wantAssignDis: 1, wantVersionsDis: 1,
			},
		}

		for _, tc := range dispatchCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := capSkillOAuthCtx(tc.userID, tc.tenantRole, tc.superAdmin)
				errTexts := make(map[string]string, 2)
				for _, mode := range capSkillOAuthStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newCapSkillOAuthFixtureDB()
						db.failByQuery = tc.failByQuery
						st, base := mode.make(db)
						base.dispatchErrByQuery = map[string]error{"ListSkillVersions": versionsDispatchErr}

						views, err := NewCapabilityService(st, nil, nil, nil, nil).ListSkillVersions(ctx, tc.skillID)
						require.Error(t, err)
						require.NotErrorIs(t, err, storetest.ErrBatchQueued)
						require.Nil(t, views)
						require.Equal(t, tc.wantVersionsDis, base.dispatchedCount("ListSkillVersions"))
						require.Equal(t, tc.wantAssignDis, base.dispatchedCount("ListCapabilityAssignmentsForProjects"))
						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, base.rtts.Load())
						}
						if tc.wantErr != nil {
							require.ErrorIs(t, err, tc.wantErr)
						}
						if tc.wantCode != "" {
							require.Equal(t, tc.wantCode, errs.From(err).Code)
						}
						errTexts[mode.name] = err.Error()
					})
				}
				require.Equal(t, errTexts["WithScopeReadBatch"], errTexts["FallbackWithScope"])
			})
		}
	})
}

func TestCapabilityMCPOAuthStatusStagedReadBatch(t *testing.T) {
	t.Parallel()

	type tcSpec struct {
		name              string
		userID            string
		tenantRole        string
		superAdmin        bool
		mcpID             string
		wantErrCode       errs.Code
		wantErrSubstr     string
		wantConnected     bool
		wantTokenScope    string
		wantTokenUserID   string
		wantHasRefresh    bool
		wantStage1RR      bool
		wantBatchRTTs     int64
		wantTokenQueries  int
		wantAssignQueries int
		wantRoleQueries   int
	}

	cases := []tcSpec{
		{
			name: "super_admin_shared_connected", userID: "usr_super", superAdmin: true,
			mcpID: "mcp_t_shared", wantConnected: true, wantTokenScope: domain.MCPOAuthTokenScopeShared,
			wantTokenUserID: "", wantHasRefresh: true, wantBatchRTTs: 2, wantTokenQueries: 1,
		},
		{
			name: "tenant_admin_shared_disconnected_errnorows", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
			mcpID: "mcp_t_shared_unconn", wantConnected: false, wantTokenScope: domain.MCPOAuthTokenScopeShared,
			wantTokenUserID: "", wantBatchRTTs: 2, wantTokenQueries: 1,
		},
		{
			name: "tenant_admin_peruser_connected", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
			mcpID: "mcp_t_peruser", wantConnected: true, wantTokenScope: domain.MCPOAuthTokenScopePerUser,
			wantTokenUserID: "usr_tadmin", wantHasRefresh: false, wantBatchRTTs: 2, wantTokenQueries: 1,
		},
		{
			name: "super_admin_peruser_disconnected_errnorows", userID: "usr_super", superAdmin: true,
			mcpID: "mcp_t_peruser", wantConnected: false, wantTokenScope: domain.MCPOAuthTokenScopePerUser,
			wantTokenUserID: "usr_super", wantBatchRTTs: 2, wantTokenQueries: 1,
		},
		{
			name: "super_admin_empty_userid_peruser_unauthenticated", userID: "", superAdmin: true,
			mcpID: "mcp_t_peruser", wantErrCode: errs.CodeUnauthenticated, wantBatchRTTs: 1,
		},
		{
			name: "tenant_admin_non_oauth_remote_invalid_argument", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
			mcpID: "mcp_t_nooauth", wantErrCode: errs.CodeInvalidArgument, wantBatchRTTs: 1,
		},
		{
			name: "tenant_admin_stdio_invalid_argument", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
			mcpID: "mcp_t_stdio", wantErrCode: errs.CodeInvalidArgument, wantBatchRTTs: 1,
		},
		{
			name: "tenant_admin_bad_config_json", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
			mcpID: "mcp_t_badcfg", wantErrSubstr: "decode mcp mcp_t_badcfg", wantBatchRTTs: 1,
		},
		{
			name: "tenant_admin_missing_mcp", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
			mcpID: "mcp_missing", wantErrCode: errs.CodeNotFound, wantBatchRTTs: 1,
		},
		{
			name: "tenant_admin_tenant_blocked_allowed", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
			mcpID: "mcp_t_blocked", wantConnected: true, wantTokenScope: domain.MCPOAuthTokenScopeShared,
			wantTokenUserID: "", wantBatchRTTs: 2, wantTokenQueries: 1,
		},
		{
			name: "project_admin_tenant_disabled_allowed", userID: "usr_padmin_a", tenantRole: authz.Member,
			mcpID: "mcp_t_dis_a", wantConnected: true, wantTokenScope: domain.MCPOAuthTokenScopeShared,
			wantTokenUserID: "", wantHasRefresh: true, wantStage1RR: true, wantBatchRTTs: 3, wantTokenQueries: 1, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "project_admin_project_blocked_allowed", userID: "usr_padmin_a", tenantRole: authz.Member,
			mcpID: "mcp_p_a_blocked", wantConnected: true, wantTokenScope: domain.MCPOAuthTokenScopeShared,
			wantTokenUserID: "", wantStage1RR: true, wantBatchRTTs: 2, wantTokenQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "project_admin_tenant_blocked_hidden", userID: "usr_padmin_a", tenantRole: authz.Member,
			mcpID: "mcp_t_blocked", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 1, wantRoleQueries: 1,
		},
		{
			name: "member_tenant_shared_assigned", userID: "usr_member_a", tenantRole: authz.Member,
			mcpID: "mcp_t_shared", wantConnected: true, wantTokenScope: domain.MCPOAuthTokenScopeShared,
			wantTokenUserID: "", wantHasRefresh: true, wantStage1RR: true, wantBatchRTTs: 3, wantTokenQueries: 1, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "member_tenant_optin_shared", userID: "usr_member_a", tenantRole: authz.Member,
			mcpID: "mcp_t_optin", wantConnected: true, wantTokenScope: domain.MCPOAuthTokenScopeShared,
			wantTokenUserID: "", wantHasRefresh: false, wantStage1RR: true, wantBatchRTTs: 3, wantTokenQueries: 1, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "member_tenant_peruser_connected", userID: "usr_member_a", tenantRole: authz.Member,
			mcpID: "mcp_t_peruser", wantConnected: true, wantTokenScope: domain.MCPOAuthTokenScopePerUser,
			wantTokenUserID: "usr_member_a", wantHasRefresh: true, wantStage1RR: true, wantBatchRTTs: 3, wantTokenQueries: 1, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "member_tenant_peruser_disconnected_errnorows", userID: "usr_member_b", tenantRole: authz.Member,
			mcpID: "mcp_t_peruser", wantConnected: false, wantTokenScope: domain.MCPOAuthTokenScopePerUser,
			wantTokenUserID: "usr_member_b", wantStage1RR: true, wantBatchRTTs: 3, wantTokenQueries: 1, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "member_tenant_disabled_hidden", userID: "usr_member_a", tenantRole: authz.Member,
			mcpID: "mcp_t_dis_a", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 2, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "member_tenant_disabled_nooauth_returns_notfound_not_invalid_arg", userID: "usr_member_a", tenantRole: authz.Member,
			mcpID: "mcp_t_dis_a_nooauth", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 2, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "member_tenant_disabled_badcfg_returns_notfound_not_decode_err", userID: "usr_member_a", tenantRole: authz.Member,
			mcpID: "mcp_t_dis_a_badcfg", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 2, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "multi_project_member_disabled_in_a_visible_in_b", userID: "usr_member_ab", tenantRole: authz.Member,
			mcpID: "mcp_t_dis_a", wantConnected: true, wantTokenScope: domain.MCPOAuthTokenScopeShared,
			wantTokenUserID: "", wantHasRefresh: true, wantStage1RR: true, wantBatchRTTs: 3, wantTokenQueries: 1, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "member_visible_non_oauth_returns_invalid_argument_0_token_queries", userID: "usr_member_a", tenantRole: authz.Member,
			mcpID: "mcp_t_nooauth", wantErrCode: errs.CodeInvalidArgument, wantStage1RR: true, wantBatchRTTs: 2, wantAssignQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "member_project_a_peruser_skips_assignments", userID: "usr_member_a", tenantRole: authz.Member,
			mcpID: "mcp_p_a_peruser", wantConnected: true, wantTokenScope: domain.MCPOAuthTokenScopePerUser,
			wantTokenUserID: "usr_member_a", wantHasRefresh: true, wantStage1RR: true, wantBatchRTTs: 2, wantTokenQueries: 1, wantRoleQueries: 1,
		},
		{
			name: "member_project_a_blocked_hidden", userID: "usr_member_a", tenantRole: authz.Member,
			mcpID: "mcp_p_a_blocked", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 1, wantRoleQueries: 1,
		},
		{
			name: "member_other_project_hidden", userID: "usr_member_a", tenantRole: authz.Member,
			mcpID: "mcp_p_b", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 1, wantRoleQueries: 1,
		},
		{
			name: "zero_project_non_member_tenant_mcp_hidden", userID: "usr_zero", tenantRole: authz.Member,
			mcpID: "mcp_t_shared", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 1, wantRoleQueries: 1,
		},
		{
			name: "zero_project_non_member_project_mcp_hidden", userID: "usr_zero", tenantRole: authz.Member,
			mcpID: "mcp_p_a_peruser", wantErrCode: errs.CodeNotFound, wantStage1RR: true, wantBatchRTTs: 1, wantRoleQueries: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := capSkillOAuthCtx(tc.userID, tc.tenantRole, tc.superAdmin)

			legacyDB := newCapSkillOAuthFixtureDB()
			legacySt := &capSkillOAuthFallbackStore{capSkillOAuthBaseStore: capSkillOAuthBaseStore{db: legacyDB}}
			wantView, wantErr := runLegacyGetMCPOAuthStatus(ctx, NewCapabilityService(legacySt, nil, nil, nil, nil), tc.mcpID)

			for _, mode := range capSkillOAuthStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := newCapSkillOAuthFixtureDB()
					st, base := mode.make(db)
					svc := NewCapabilityService(st, nil, nil, nil, nil)

					gotView, gotErr := svc.GetMCPOAuthStatus(ctx, tc.mcpID)
					if tc.wantErrCode != "" || tc.wantErrSubstr != "" {
						require.Error(t, gotErr)
						require.Error(t, wantErr)
						require.Equal(t, wantErr.Error(), gotErr.Error())
						if tc.wantErrCode != "" {
							require.Equal(t, tc.wantErrCode, errs.From(gotErr).Code)
						}
						if tc.wantErrSubstr != "" {
							require.Contains(t, gotErr.Error(), tc.wantErrSubstr)
						}
						require.Equal(t, MCPOAuthTokenStatusView{}, gotView)
					} else {
						require.NoError(t, wantErr)
						require.NoError(t, gotErr)
						require.Equal(t, tc.wantConnected, gotView.Connected)
						require.Equal(t, tc.wantTokenScope, gotView.TokenScope)
						require.Equal(t, tc.wantHasRefresh, gotView.HasRefreshToken)
						require.True(t, reflect.DeepEqual(wantView, gotView), "got=%+v want=%+v", gotView, wantView)
						require.Len(t, db.oauthTokenArgs, 1)
						require.Equal(t, tc.wantTokenUserID, db.oauthTokenArgs[0].UserID)
						require.Equal(t, tc.mcpID, db.oauthTokenArgs[0].McpServerID)
					}

					assertSkillOAuthReadOnlyScopes(t, base, tc.userID, tc.wantStage1RR)
					require.Equal(t, tc.wantTokenQueries, base.dispatchedCount("GetMCPOAuthToken"))
					require.Equal(t, tc.wantTokenQueries, db.executedCount("GetMCPOAuthToken"))
					require.Equal(t, tc.wantAssignQueries, base.dispatchedCount("ListCapabilityAssignmentsForProjects"))
					require.Equal(t, tc.wantRoleQueries, base.dispatchedCount("ListProjectRolesOfUser"))
					if mode.usesBatch {
						require.Equal(t, tc.wantBatchRTTs, base.rtts.Load())
						require.Equal(t, tc.wantBatchRTTs, base.batchCalls.Load())
					}
				})
			}
		})
	}

	t.Run("AuthFail_NoDBCalls", func(t *testing.T) {
		t.Parallel()
		ctx := capSkillOAuthCtx("usr_outsider", "", false)
		legacyDB := newCapSkillOAuthFixtureDB()
		legacySt := &capSkillOAuthFallbackStore{capSkillOAuthBaseStore: capSkillOAuthBaseStore{db: legacyDB}}
		_, wantErr := runLegacyGetMCPOAuthStatus(ctx, NewCapabilityService(legacySt, nil, nil, nil, nil), "mcp_t_shared")
		require.Error(t, wantErr)
		for _, mode := range capSkillOAuthStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newCapSkillOAuthFixtureDB()
				st, base := mode.make(db)
				svc := NewCapabilityService(st, nil, nil, nil, nil)

				_, err := svc.GetMCPOAuthStatus(ctx, "mcp_t_shared")
				require.Error(t, err)
				require.Equal(t, errs.CodeNotFound, errs.From(err).Code)
				require.Equal(t, wantErr.Error(), err.Error())
				require.Equal(t, int64(0), base.rtts.Load())
				require.Equal(t, int64(0), base.dispatchedQueries.Load())
			})
		}
	})

	t.Run("StageDispatchErrorPrecedence", func(t *testing.T) {
		t.Parallel()
		roleErr := errors.New("stage1 roles failed")
		getErr := errors.New("stage1 get mcp failed")
		assignErr := errors.New("stage2 assignments failed")
		tokenDispatchErr := errors.New("stage3 oauth token dispatch failed")

		dispatchCases := []struct {
			name          string
			userID        string
			tenantRole    string
			superAdmin    bool
			mcpID         string
			failByQuery   map[string]error
			wantErr       error
			wantCode      errs.Code
			wantBatchRTTs int64
			wantTokenDis  int
			wantAssignDis int
		}{
			{
				name: "admin_missing_skips_token_stage", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
				mcpID: "mcp_missing", wantCode: errs.CodeNotFound, wantBatchRTTs: 1,
			},
			{
				name: "admin_non_oauth_skips_token_stage", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
				mcpID: "mcp_t_nooauth", wantCode: errs.CodeInvalidArgument, wantBatchRTTs: 1,
			},
			{
				name: "admin_stage1_error_skips_token_stage", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
				mcpID: "mcp_t_shared", failByQuery: map[string]error{"GetMcpServer": getErr},
				wantErr: getErr, wantBatchRTTs: 1,
			},
			{
				name: "member_stage1_role_error_beats_get_and_skips_later", userID: "usr_member_a", tenantRole: authz.Member,
				mcpID: "mcp_t_shared", failByQuery: map[string]error{"ListProjectRolesOfUser": roleErr, "GetMcpServer": getErr},
				wantErr: roleErr, wantBatchRTTs: 1,
			},
			{
				name: "member_stage1_get_error_skips_later", userID: "usr_member_a", tenantRole: authz.Member,
				mcpID: "mcp_t_shared", failByQuery: map[string]error{"GetMcpServer": getErr},
				wantErr: getErr, wantBatchRTTs: 1,
			},
			{
				name: "member_other_project_skips_assign_and_token", userID: "usr_member_a", tenantRole: authz.Member,
				mcpID: "mcp_p_b", wantCode: errs.CodeNotFound, wantBatchRTTs: 1,
			},
			{
				name: "zero_project_skips_assign_and_token", userID: "usr_zero", tenantRole: authz.Member,
				mcpID: "mcp_t_shared", wantCode: errs.CodeNotFound, wantBatchRTTs: 1,
			},
			{
				name: "member_stage2_assign_error_skips_token", userID: "usr_member_a", tenantRole: authz.Member,
				mcpID: "mcp_t_shared", failByQuery: map[string]error{"ListCapabilityAssignmentsForProjects": assignErr},
				wantErr: assignErr, wantBatchRTTs: 2, wantAssignDis: 1,
			},
			{
				name: "member_stage2_disabled_skips_token", userID: "usr_member_a", tenantRole: authz.Member,
				mcpID: "mcp_t_dis_a", wantCode: errs.CodeNotFound, wantBatchRTTs: 2, wantAssignDis: 1,
			},
			{
				name: "member_stage2_non_oauth_skips_token", userID: "usr_member_a", tenantRole: authz.Member,
				mcpID: "mcp_t_nooauth", wantCode: errs.CodeInvalidArgument, wantBatchRTTs: 2, wantAssignDis: 1,
			},
			{
				name: "admin_authorized_propagates_token_dispatch_error", userID: "usr_tadmin", tenantRole: authz.TenantAdmin,
				mcpID: "mcp_t_shared", wantErr: tokenDispatchErr, wantBatchRTTs: 2, wantTokenDis: 1,
			},
			{
				name: "member_authorized_propagates_token_dispatch_error", userID: "usr_member_a", tenantRole: authz.Member,
				mcpID: "mcp_t_peruser", wantErr: tokenDispatchErr, wantBatchRTTs: 3, wantAssignDis: 1, wantTokenDis: 1,
			},
		}

		for _, tc := range dispatchCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := capSkillOAuthCtx(tc.userID, tc.tenantRole, tc.superAdmin)
				errTexts := make(map[string]string, 2)
				for _, mode := range capSkillOAuthStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newCapSkillOAuthFixtureDB()
						db.failByQuery = tc.failByQuery
						st, base := mode.make(db)
						base.dispatchErrByQuery = map[string]error{"GetMCPOAuthToken": tokenDispatchErr}

						view, err := NewCapabilityService(st, nil, nil, nil, nil).GetMCPOAuthStatus(ctx, tc.mcpID)
						require.Error(t, err)
						require.NotErrorIs(t, err, storetest.ErrBatchQueued)
						require.Equal(t, MCPOAuthTokenStatusView{}, view)
						require.Equal(t, tc.wantTokenDis, base.dispatchedCount("GetMCPOAuthToken"))
						require.Equal(t, tc.wantAssignDis, base.dispatchedCount("ListCapabilityAssignmentsForProjects"))
						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, base.rtts.Load())
						}
						if tc.wantErr != nil {
							require.ErrorIs(t, err, tc.wantErr)
						}
						if tc.wantCode != "" {
							require.Equal(t, tc.wantCode, errs.From(err).Code)
						}
						errTexts[mode.name] = err.Error()
					})
				}
				require.Equal(t, errTexts["WithScopeReadBatch"], errTexts["FallbackWithScope"])
			})
		}
	})

	t.Run("WritePathRevokeKeepsWithScopeTx", func(t *testing.T) {
		t.Parallel()
		db := newCapSkillOAuthFixtureDB()
		st := &capSkillOAuthBatchStore{capSkillOAuthBaseStore: capSkillOAuthBaseStore{db: db}}
		svc := NewCapabilityService(st, nil, nil, nil, nil)

		err := svc.RevokeMCPOAuthToken(capSkillOAuthCtx("usr_tadmin", authz.TenantAdmin, false), "mcp_t_shared")
		require.Error(t, err)
		require.Equal(t, int64(0), st.batchCalls.Load())
		require.Equal(t, int64(1), st.withScopeTxCalls.Load())
		require.Equal(t, int64(1), st.readWriteTxs.Load())
		require.Equal(t, int64(0), st.readOnlyTxs.Load())
	})
}

func BenchmarkCapabilitySkillOAuthReadsBatch(b *testing.B) {
	adminCtx := capSkillOAuthCtx("usr_tadmin", authz.TenantAdmin, false)
	memberCtx := capSkillOAuthCtx("usr_member_a", authz.Member, false)

	newHarness := func(rttDelay time.Duration) (*capSkillOAuthBatchStore, *CapabilityService) {
		db := newCapSkillOAuthFixtureDB()
		db.skipHistory = true
		st := &capSkillOAuthBatchStore{
			capSkillOAuthBaseStore: capSkillOAuthBaseStore{
				db:          db,
				rttDelay:    rttDelay,
				skipHistory: true,
			},
		}
		return st, NewCapabilityService(st, nil, nil, nil, nil)
	}

	report := func(b *testing.B, st *capSkillOAuthBatchStore) {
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

		for _, actor := range []struct {
			name        string
			ctx         context.Context
			beforeLabel string
			afterLabel  string
		}{
			{name: "TenantAdmin", ctx: adminCtx, beforeLabel: "before-RW-6rtt-", afterLabel: "after-RO-2rtt-"},
			{name: "ProjectMember", ctx: memberCtx, beforeLabel: "before-RW-7rtt-", afterLabel: "after-RO-3rtt-"},
		} {
			b.Run("ListSkillVersions/"+actor.name+"/"+actor.beforeLabel+suffix, func(b *testing.B) {
				st, svc := newHarness(rttDelay)
				b.ResetTimer()
				for b.Loop() {
					if _, err := runLegacyListSkillVersions(actor.ctx, svc, "skl_t_assigned"); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				report(b, st)
			})

			b.Run("ListSkillVersions/"+actor.name+"/"+actor.afterLabel+suffix, func(b *testing.B) {
				st, svc := newHarness(rttDelay)
				b.ResetTimer()
				for b.Loop() {
					if _, err := svc.ListSkillVersions(actor.ctx, "skl_t_assigned"); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				report(b, st)
			})

			b.Run("GetMCPOAuthStatus/"+actor.name+"/"+actor.beforeLabel+suffix, func(b *testing.B) {
				st, svc := newHarness(rttDelay)
				b.ResetTimer()
				for b.Loop() {
					if _, err := runLegacyGetMCPOAuthStatus(actor.ctx, svc, "mcp_t_peruser"); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				report(b, st)
			})

			b.Run("GetMCPOAuthStatus/"+actor.name+"/"+actor.afterLabel+suffix, func(b *testing.B) {
				st, svc := newHarness(rttDelay)
				b.ResetTimer()
				for b.Loop() {
					if _, err := svc.GetMCPOAuthStatus(actor.ctx, "mcp_t_peruser"); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				report(b, st)
			})
		}
	}
}
