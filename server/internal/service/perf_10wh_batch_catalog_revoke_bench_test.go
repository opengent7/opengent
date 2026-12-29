package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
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
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type perf10WHFakeDB struct {
	rttDelay time.Duration
	sqlCalls atomic.Int64

	provider     sqlc.ModelGatewayProvider
	syncEntries  []sqlc.ListModelCatalogEntriesForSyncRow
	revokedKeys  []string
	entryByID    map[string]sqlc.ModelCatalogEntry
	syncEntryMap map[string]sqlc.ListModelCatalogEntriesForSyncRow
}

func (db *perf10WHFakeDB) hit() {
	db.sqlCalls.Add(1)
	if db.rttDelay > 0 {
		time.Sleep(db.rttDelay)
	}
}

func (db *perf10WHFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	db.hit()
	if strings.Contains(query, "pg_notify") {
		return pgconn.NewCommandTag("SELECT 1"), nil
	}
	switch catalogSQLName(query) {
	case "LockTenantModelRouteAutoGroups",
		"CreateModelCatalogEntriesBatch",
		"InsertAuditLog",
		"InsertAuditLogsBatch",
		"InsertModelVirtualKeyEvent",
		"InsertModelVirtualKeyEventsBatch",
		"NotifyModelGatewayCache":
		return pgconn.NewCommandTag("OK 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec %q", catalogSQLName(query))
	}
}

type perf3StringRow struct {
	a, b, c string
}

type perf3StringRows struct {
	rows []perf3StringRow
	idx  int
}

func (*perf3StringRows) Close()                                       {}
func (*perf3StringRows) Err() error                                   { return nil }
func (*perf3StringRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*perf3StringRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*perf3StringRows) RawValues() [][]byte                          { return nil }
func (*perf3StringRows) Conn() *pgx.Conn                              { return nil }
func (*perf3StringRows) TypeMap() *pgtype.Map                         { return nil }
func (r *perf3StringRows) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }
func (r *perf3StringRows) Values() ([]any, error)                     { return nil, nil }
func (r *perf3StringRows) Scan(dest ...any) error {
	row := r.rows[r.idx]
	*dest[0].(*string) = row.a
	*dest[1].(*string) = row.b
	*dest[2].(*string) = row.c
	return nil
}

func (db *perf10WHFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	db.hit()
	switch catalogSQLName(query) {
	case "ListModelCatalogEntriesForSync":
		return &structRows[sqlc.ListModelCatalogEntriesForSyncRow]{rows: slices.Clone(db.syncEntries), idx: -1}, nil
	case "AutoDisableModelCatalogEntriesBatch":
		ids := args[3].([]string)
		out := make([]perf3StringRow, 0, len(ids))
		for _, id := range ids {
			if e, ok := db.syncEntryMap[id]; ok && e.Enabled {
				out = append(out, perf3StringRow{a: e.ID, b: e.BackendModel, c: e.ModelSlug})
			}
		}
		return &perf3StringRows{rows: out, idx: -1}, nil
	case "RevokeModelVirtualKeysFor":
		return &catalogStringRows{rows: slices.Clone(db.revokedKeys), idx: -1}, nil
	default:
		return nil, fmt.Errorf("unexpected Query %q", catalogSQLName(query))
	}
}

func (db *perf10WHFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.hit()
	switch catalogSQLName(query) {
	case "GetTenantModelGatewayPluginState":
		row := sqlc.GetTenantModelGatewayPluginStateRow{
			ID:                  "mgp_opengent",
			PluginKey:           domain.GatewayPluginOpenGent,
			PlatformStatus:      domain.GatewayPluginAllowed,
			TenantDefaultStatus: domain.GatewayPluginEnabled,
			TenantStatus:        pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	case "CreateModelGatewayProvider":
		p := db.provider
		p.ID = args[0].(string)
		p.TenantID = args[1].(string)
		return funcRow{scan: func(dest ...any) error { return scanProviderRow(p, dest...) }}
	case "GetModelGatewayProviderForUpdate":
		p := db.provider
		return funcRow{scan: func(dest ...any) error { return scanProviderRow(p, dest...) }}
	case "RecordModelGatewayProviderSync":
		p := db.provider
		p.LastSyncedAt = args[0].(pgtype.Timestamptz)
		p.LastSyncResult = args[1].(string)
		if raw, ok := args[2].([]byte); ok {
			p.LastSyncModels = raw
		}
		return funcRow{scan: func(dest ...any) error { return scanProviderRow(p, dest...) }}
	case "CreateModelCatalogEntry":
		e := sqlc.ModelCatalogEntry{
			ID:              args[0].(string),
			TenantID:        args[1].(string),
			ProviderID:      args[2].(string),
			BackendModel:    args[3].(string),
			BackendRouteRef: args[4].(string),
			ModelSlug:       args[5].(string),
			DisplayName:     args[6].(string),
			Protocols:       args[7].([]string),
			ContextTokens:   args[8].(pgtype.Int4),
			Source:          args[9].(string),
			Enabled:         args[10].(bool),
			CreatedBy:       args[11].(pgtype.Text),
			PriceSource:     args[13].(string),
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(e, dest...) }}
	case "AutoDisableModelCatalogEntry":
		id := args[3].(string)
		e, ok := db.entryByID[id]
		if !ok || !e.Enabled {
			return errRow{err: pgx.ErrNoRows}
		}
		e.Enabled = false
		e.DisabledReason = domain.CatalogDisabledUpstreamMissing
		e.DisabledAt = args[0].(pgtype.Timestamptz)
		return funcRow{scan: func(dest ...any) error { return scanStructFields(e, dest...) }}
	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow %q", catalogSQLName(query))}
	}
}

type perf10WHFakeTx struct {
	pgx.Tx
	db *perf10WHFakeDB
}

func (t *perf10WHFakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.db.Exec(ctx, sql, args...)
}

func (t *perf10WHFakeTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.db.Query(ctx, sql, args...)
}

func (t *perf10WHFakeTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.db.QueryRow(ctx, sql, args...)
}

type perf10WHFakeStore struct {
	db *perf10WHFakeDB
}

func (s *perf10WHFakeStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *perf10WHFakeStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *perf10WHFakeStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *perf10WHFakeStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), &perf10WHFakeTx{db: s.db})
}

type perf10WHSyncTester struct {
	res gateway.ModelDiscoveryResult
}

func (t *perf10WHSyncTester) TestModelConnection(context.Context, string, string) (gateway.ConnectionTestResult, error) {
	return gateway.ConnectionTestResult{}, nil
}

func (t *perf10WHSyncTester) ListUpstreamModels(context.Context, string, string) (gateway.ModelDiscoveryResult, error) {
	return t.res, nil
}

func perf10WHAdminCtx() context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_bench_admin"})
	return tenant.With(ctx, tenant.Scope{TenantID: "tnt_bench", Role: authz.TenantAdmin, Status: domain.TenantActive})
}

func BenchmarkProviderCreateInlineModels(b *testing.B) {
	cases := []struct {
		name string
		n    int
		rtt  time.Duration
	}{
		{name: "N=1/rtt=0ms", n: 1},
		{name: "N=50/rtt=0ms", n: 50},
		{name: "N=500/rtt=0ms", n: 500},
		{name: "N=50/rtt=1ms", n: 50, rtt: time.Millisecond},
		{name: "N=500/rtt=1ms", n: 500, rtt: time.Millisecond},
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	ctx := perf10WHAdminCtx()
	baseURL := "https://api.openai.com/v1"
	provName := "Bench OpenAI"
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			models := make([]CatalogEntryInput, tc.n)
			protos := []string{domain.GatewayProtocolChat, domain.GatewayProtocolResponses}
			ctxTok := int64(128000)
			for i := range tc.n {
				name := fmt.Sprintf("bench-model-%04d", i)
				slug := name
				disp := fmt.Sprintf("Bench Model %d", i)
				models[i] = CatalogEntryInput{
					BackendModel:  name,
					ModelSlug:     &slug,
					DisplayName:   &disp,
					Protocols:     &protos,
					ContextTokens: &ctxTok,
				}
			}
			in := GatewayProviderInput{
				PluginKey:        domain.GatewayPluginOpenGent,
				UpstreamProvider: domain.UpstreamOpenAI,
				Name:             &provName,
				UpstreamBaseURL:  &baseURL,
				Models:           models,
			}
			db := &perf10WHFakeDB{
				rttDelay: tc.rtt,
				provider: sqlc.ModelGatewayProvider{
					TenantID:         "tnt_bench",
					PluginKey:        domain.GatewayPluginOpenGent,
					ProviderKind:     domain.GatewayKindNative,
					Name:             "Bench OpenAI",
					UpstreamProvider: domain.UpstreamOpenAI,
					UpstreamBaseUrl:  baseURL,
					Status:           domain.GatewayStatusActive,
					ModelSync:        domain.ModelSyncOff,
					CreatedAt:        pgtype.Timestamptz{Time: now, Valid: true},
					UpdatedAt:        pgtype.Timestamptz{Time: now, Valid: true},
				},
			}
			svc := NewModelGatewayService(&perf10WHFakeStore{db: db}, audit.NewRecorder(clocktest.New(now)), nil)
			db.sqlCalls.Store(0)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.CreateProvider(ctx, in); err != nil {
					b.Fatalf("CreateProvider: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(db.sqlCalls.Load())/float64(b.N), "sql-calls/op")
		})
	}
}

func BenchmarkSyncProviderAutoDisable(b *testing.B) {
	cases := []struct {
		name string
		n    int
		rtt  time.Duration
	}{
		{name: "N=1/rtt=0ms", n: 1},
		{name: "N=50/rtt=0ms", n: 50},
		{name: "N=500/rtt=0ms", n: 500},
		{name: "N=50/rtt=1ms", n: 50, rtt: time.Millisecond},
		{name: "N=500/rtt=1ms", n: 500, rtt: time.Millisecond},
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	ctx := perf10WHAdminCtx()
	scope := store.Scope{TenantID: "tnt_bench"}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			syncRows := make([]sqlc.ListModelCatalogEntriesForSyncRow, 0, tc.n+1)
			entryByID := make(map[string]sqlc.ModelCatalogEntry, tc.n+1)
			syncMap := make(map[string]sqlc.ListModelCatalogEntriesForSyncRow, tc.n+1)
			keep := sqlc.ListModelCatalogEntriesForSyncRow{
				ID: "mce_keep", BackendModel: "keep-model", ModelSlug: "keep-model", Enabled: true,
			}
			syncRows = append(syncRows, keep)
			syncMap[keep.ID] = keep
			entryByID[keep.ID] = sqlc.ModelCatalogEntry{
				ID: keep.ID, TenantID: "tnt_bench", ProviderID: "mgw_bench",
				BackendModel: keep.BackendModel, ModelSlug: keep.ModelSlug, Enabled: true,
			}
			for i := range tc.n {
				id := fmt.Sprintf("mce_miss_%04d", i)
				bm := fmt.Sprintf("missing-model-%04d", i)
				row := sqlc.ListModelCatalogEntriesForSyncRow{
					ID: id, BackendModel: bm, ModelSlug: bm, Enabled: true,
				}
				syncRows = append(syncRows, row)
				syncMap[id] = row
				entryByID[id] = sqlc.ModelCatalogEntry{
					ID: id, TenantID: "tnt_bench", ProviderID: "mgw_bench",
					BackendModel: bm, ModelSlug: bm, Enabled: true,
				}
			}
			db := &perf10WHFakeDB{
				rttDelay: tc.rtt,
				provider: sqlc.ModelGatewayProvider{
					ID:                 "mgw_bench",
					TenantID:           "tnt_bench",
					PluginKey:          domain.GatewayPluginOpenGent,
					ProviderKind:       domain.GatewayKindNative,
					Name:               "Bench Sync",
					Status:             domain.GatewayStatusActive,
					FetchModels:        true,
					ModelSync:          domain.ModelSyncOn,
					AutoDisableMissing: true,
					CreatedAt:          pgtype.Timestamptz{Time: now, Valid: true},
					UpdatedAt:          pgtype.Timestamptz{Time: now, Valid: true},
				},
				syncEntries:  syncRows,
				entryByID:    entryByID,
				syncEntryMap: syncMap,
			}
			clk := clocktest.New(now)
			svc := NewModelGatewayService(&perf10WHFakeStore{db: db}, audit.NewRecorder(clk), nil).
				WithConnectionTester(&perf10WHSyncTester{
					res: gateway.ModelDiscoveryResult{
						Models: []modelgateway.UpstreamModel{{ID: "keep-model"}},
					},
				}).
				WithModelSync(nil, clk, DefaultModelSyncInterval, nil)
			db.sqlCalls.Store(0)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				out, err := svc.syncProvider(ctx, "tnt_bench", "mgw_bench", scope, true)
				if err != nil {
					b.Fatalf("syncProvider: %v", err)
				}
				if len(out.Disabled) != tc.n {
					b.Fatalf("disabled = %d, want %d", len(out.Disabled), tc.n)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(db.sqlCalls.Load())/float64(b.N), "sql-calls/op")
		})
	}
}

func BenchmarkRevokeModelVirtualKeysFor(b *testing.B) {
	cases := []struct {
		name string
		n    int
		rtt  time.Duration
	}{
		{name: "N=1/rtt=0ms", n: 1},
		{name: "N=100/rtt=0ms", n: 100},
		{name: "N=1000/rtt=0ms", n: 1000},
		{name: "N=100/rtt=1ms", n: 100, rtt: time.Millisecond},
		{name: "N=100/rtt=2ms", n: 100, rtt: 2 * time.Millisecond},
		{name: "N=1000/rtt=1ms", n: 1000, rtt: time.Millisecond},
	}
	ctx := context.Background()
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			keys := make([]string, tc.n)
			for i := range tc.n {
				keys[i] = fmt.Sprintf("mvk_%06d", i)
			}
			db := &perf10WHFakeDB{
				rttDelay:    tc.rtt,
				revokedKeys: keys,
			}
			q := sqlc.New(db)
			db.sqlCalls.Store(0)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				got, err := RevokeModelVirtualKeysFor(ctx, q, "tnt_bench", "prj_bench", "usr_bench", domain.VirtualKeyRevokedProjectArchive, "usr_admin")
				if err != nil {
					b.Fatalf("RevokeModelVirtualKeysFor: %v", err)
				}
				if got != tc.n {
					b.Fatalf("revoked = %d, want %d", got, tc.n)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(db.sqlCalls.Load())/float64(b.N), "sql-calls/op")
		})
	}
}

func BenchmarkListTenantAgentsCatalogGrouping(b *testing.B) {
	cases := []struct {
		name     string
		agents   int
		versions int
	}{
		{name: "10x5", agents: 10, versions: 5},
		{name: "200x100", agents: 200, versions: 100},
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	ctx := perf10WHAdminCtx()
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			agents := make([]sqlc.AgentDefinition, tc.agents)
			tenantAgents := make([]sqlc.TenantAgent, tc.agents)
			versions := make([]sqlc.AgentVersion, 0, tc.agents*tc.versions)
			for i := range tc.agents {
				aid := fmt.Sprintf("agt_%04d", i)
				agents[i] = sqlc.AgentDefinition{
					ID:            aid,
					Key:           fmt.Sprintf("agent-%04d", i),
					DisplayName:   fmt.Sprintf("Agent %d", i),
					Kind:          domain.AgentKindBuiltin,
					VersionPolicy: []byte(`{"range":">=1.0.0"}`),
				}
				tenantAgents[i] = sqlc.TenantAgent{
					TenantID:      "tnt_bench",
					AgentID:       aid,
					Enabled:       true,
					Channel:       "stable",
					UpgradePolicy: domain.TenantAgentUpgradeFollowLatest,
					UpdatedAt:     pgtype.Timestamptz{Time: now, Valid: true},
				}
				for j := range tc.versions {
					versions = append(versions, sqlc.AgentVersion{
						ID:       fmt.Sprintf("agv_%04d_%04d", i, j),
						AgentID:  aid,
						Version:  fmt.Sprintf("1.%d.0", j),
						Status:   domain.AgentVersionPublished,
						Channel:  pgtype.Text{String: "stable", Valid: true},
						Packages: []byte(`{"npm":"@bench/agent@1.0.0"}`),
					})
				}
			}
			db := &catalogTenantFakeDB{
				agents:              agents,
				tenantAgents:        tenantAgents,
				agentVersions:       versions,
				rawPolicy:           []byte(`{"instance_model_gateway":false}`),
				legacyProviderTypes: []string{"openai", "anthropic"},
			}
			st := &catalogTenantStore{db: db}
			svc := NewCatalogService(st, audit.NewRecorder(clocktest.New(now)), clocktest.New(now))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				got, err := svc.ListTenantAgents(ctx)
				if err != nil {
					b.Fatalf("ListTenantAgents: %v", err)
				}
				if len(got) != tc.agents {
					b.Fatalf("len = %d, want %d", len(got), tc.agents)
				}
			}
		})
	}
}

func BenchmarkVersionsForAgentGroupingDirect(b *testing.B) {
	cases := []struct {
		name     string
		agents   int
		versions int
	}{
		{name: "10x5", agents: 10, versions: 5},
		{name: "200x100", agents: 200, versions: 100},
	}
	for _, tc := range cases {
		agentIDs := make([]string, tc.agents)
		versions := make([]sqlc.AgentVersion, 0, tc.agents*tc.versions)
		for i := range tc.agents {
			aid := fmt.Sprintf("agt_%04d", i)
			agentIDs[i] = aid
			for j := range tc.versions {
				versions = append(versions, sqlc.AgentVersion{
					ID:      fmt.Sprintf("agv_%04d_%04d", i, j),
					AgentID: aid,
					Version: fmt.Sprintf("1.%d.0", j),
					Status:  domain.AgentVersionPublished,
				})
			}
		}
		b.Run(tc.name+"/scan_per_agent", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				total := 0
				for _, aid := range agentIDs {
					total += len(versionsForAgent(versions, aid))
				}
				if total != len(versions) {
					b.Fatalf("total = %d, want %d", total, len(versions))
				}
			}
		})
		b.Run(tc.name+"/pre_grouped", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				grouped := groupVersionsByAgent(versions)
				total := 0
				for _, aid := range agentIDs {
					total += len(grouped[aid])
				}
				if total != len(versions) {
					b.Fatalf("total = %d, want %d", total, len(versions))
				}
			}
		})
	}
}

func makeProjectIDs(prefix string, n int) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = fmt.Sprintf("%s_%05d", prefix, i)
	}
	return out
}

func reverseStrings(in []string) []string {
	out := slices.Clone(in)
	slices.Reverse(out)
	return out
}

func BenchmarkIntersectAllowedProjects(b *testing.B) {
	sorted5A := makeProjectIDs("prj", 5)
	sorted5B := []string{"prj_00002", "prj_00003", "prj_00004", "prj_00005", "prj_00006"}
	unsorted5DupsA := []string{"prj_00004", "prj_00001", "prj_00002", "prj_00004", "prj_00000"}
	unsorted5DupsB := []string{"prj_00005", "prj_00002", "prj_00004", "prj_00002", "prj_00006"}

	sorted500A := makeProjectIDs("prj_a", 500)
	sorted500B := makeProjectIDs("prj_b", 500)
	unsorted500A := reverseStrings(sorted500A)
	unsorted500B := reverseStrings(sorted500B)
	halfMatch500A := append(makeProjectIDs("prj_shared", 250), makeProjectIDs("prj_only_a", 250)...)
	halfMatch500B := append(makeProjectIDs("prj_only_b", 250), makeProjectIDs("prj_shared", 250)...)
	unsortedHalf500A := reverseStrings(halfMatch500A)
	unsortedHalf500B := reverseStrings(halfMatch500B)
	dups500A := append(reverseStrings(makeProjectIDs("prj_shared", 250)), makeProjectIDs("prj_shared", 250)...)
	dups500B := append(makeProjectIDs("prj_shared", 250), reverseStrings(makeProjectIDs("prj_only_b", 250))...)

	sorted2000A := makeProjectIDs("prj_a", 2000)
	sorted2000B := makeProjectIDs("prj_b", 2000)
	sorted2000Match := makeProjectIDs("prj_m", 2000)
	unsorted2000A := reverseStrings(sorted2000A)
	unsorted2000B := reverseStrings(sorted2000B)
	unsorted2000MatchA := reverseStrings(sorted2000Match)
	unsorted2000MatchB := slices.Clone(sorted2000Match)

	cases := []struct {
		name string
		a, b []string
	}{
		{name: "5x5/sorted_overlap", a: sorted5A, b: sorted5B},
		{name: "5x5/unsorted_dups", a: unsorted5DupsA, b: unsorted5DupsB},
		{name: "500x500/sorted_disjoint", a: sorted500A, b: sorted500B},
		{name: "500x500/unsorted_disjoint", a: unsorted500A, b: unsorted500B},
		{name: "500x500/unsorted_half_match", a: unsortedHalf500A, b: unsortedHalf500B},
		{name: "500x500/unsorted_dups", a: dups500A, b: dups500B},
		{name: "2000x2000/sorted_disjoint", a: sorted2000A, b: sorted2000B},
		{name: "2000x2000/sorted_all_match", a: sorted2000Match, b: sorted2000Match},
		{name: "2000x2000/unsorted_disjoint", a: unsorted2000A, b: unsorted2000B},
		{name: "2000x2000/unsorted_all_match", a: unsorted2000MatchA, b: unsorted2000MatchB},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				out, conflict := intersectAllowedProjects(tc.a, tc.b)
				if strings.Contains(tc.name, "disjoint") && !conflict {
					b.Fatalf("expected conflict")
				}
				if !strings.Contains(tc.name, "disjoint") && (conflict || len(out) == 0) {
					b.Fatalf("expected overlap, got len=%d conflict=%v", len(out), conflict)
				}
			}
		})
	}
}

func BenchmarkProjectScopesOverlap(b *testing.B) {
	sorted5A := makeProjectIDs("prj_a", 5)
	sorted5B := makeProjectIDs("prj_b", 5)
	sorted500A := makeProjectIDs("prj_a", 500)
	sorted500B := makeProjectIDs("prj_b", 500)
	unsorted500A := reverseStrings(sorted500A)
	unsorted500B := reverseStrings(sorted500B)
	sorted2000A := makeProjectIDs("prj_a", 2000)
	sorted2000B := makeProjectIDs("prj_b", 2000)
	unsorted2000A := reverseStrings(sorted2000A)
	unsorted2000B := reverseStrings(sorted2000B)
	unsorted2000TailHit := append(reverseStrings(makeProjectIDs("prj_b", 1999)), "prj_a_00000")

	cases := []struct {
		name string
		a, b []string
		want bool
	}{
		{name: "5x5/disjoint", a: sorted5A, b: sorted5B, want: false},
		{name: "500x500/sorted_disjoint", a: sorted500A, b: sorted500B, want: false},
		{name: "500x500/unsorted_disjoint", a: unsorted500A, b: unsorted500B, want: false},
		{name: "2000x2000/sorted_disjoint", a: sorted2000A, b: sorted2000B, want: false},
		{name: "2000x2000/unsorted_disjoint", a: unsorted2000A, b: unsorted2000B, want: false},
		{name: "2000x2000/unsorted_tail_hit", a: unsorted2000A, b: unsorted2000TailHit, want: true},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if got := projectScopesOverlap(tc.a, tc.b); got != tc.want {
					b.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
}
