package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type handlerTargetStubDriver struct{}

func (handlerTargetStubDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{Egress: provider.EgressTunnel}
}

func (handlerTargetStubDriver) Check(context.Context, sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{}
}

type handlerTargetKey struct {
	tenantID string
	targetID string
}

type targetListSummaryRows[T any] struct {
	rows []T
	idx  int
}

func (*targetListSummaryRows[T]) Close()                                       {}
func (*targetListSummaryRows[T]) Err() error                                   { return nil }
func (*targetListSummaryRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*targetListSummaryRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*targetListSummaryRows[T]) RawValues() [][]byte                          { return nil }
func (*targetListSummaryRows[T]) Conn() *pgx.Conn                              { return nil }
func (*targetListSummaryRows[T]) TypeMap() *pgtype.Map                         { return nil }
func (*targetListSummaryRows[T]) Values() ([]any, error)                       { return nil, nil }
func (r *targetListSummaryRows[T]) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}

func (r *targetListSummaryRows[T]) Scan(dest ...any) error {
	return targetListSummaryScanStruct(r.rows[r.idx], dest...)
}

func targetListSummaryScanStruct(src any, dest ...any) error {
	rv := reflect.ValueOf(src)
	if len(dest) != rv.NumField() {
		return fmt.Errorf("scan dest len %d != %d fields on %T", len(dest), rv.NumField(), src)
	}
	for i := range dest {
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() != reflect.Pointer {
			return errors.New("scan dest is not pointer")
		}
		dv.Elem().Set(rv.Field(i))
	}
	return nil
}

type targetListSummaryFuncRow struct {
	scan func(dest ...any) error
}

func (r targetListSummaryFuncRow) Scan(dest ...any) error { return r.scan(dest...) }

type targetListSummaryErrRow struct {
	err error
}

func (r targetListSummaryErrRow) Scan(...any) error { return r.err }

type handlerTargetListDB struct {
	mu                  sync.Mutex
	queryNames          []string
	targetsByTenant     map[string][]sqlc.ExecutionTarget
	grantedPoolByTenant map[string][]sqlc.ExecutionTarget
	visibleByProject    map[string][]sqlc.ExecutionTarget
	visibleByUser       map[string][]sqlc.ExecutionTarget
	nodesByTarget       map[handlerTargetKey][]sqlc.TargetNode
	k8sByTarget         map[handlerTargetKey]sqlc.TargetK8sCredential
	sandboxByTarget     map[handlerTargetKey]sqlc.TargetSandboxConfig
	assignmentsByTarget map[handlerTargetKey][]string
	templatesByTarget   map[handlerTargetKey][]sqlc.SandboxTemplate
	runningByTarget     map[handlerTargetKey]int64
	otherEntryByTarget  map[handlerTargetKey]int64
	pendingByTarget     map[handlerTargetKey]int64
	projectsByTenant    map[string]map[string]sqlc.Project
	memberRoleByProject map[string]string
	projectRolesByUser  map[string][]sqlc.ListProjectRolesOfUserRow
	securityPolicy      map[string][]byte
	inAnyProject        map[string]bool
	tenantAllowsRelay   map[string]bool
}

func handlerQueryName(sql string) string {
	const prefix = "-- name: "
	idx := strings.Index(sql, prefix)
	if idx < 0 {
		return sql
	}
	rest := sql[idx+len(prefix):]
	if sp := strings.IndexAny(rest, " \t\n"); sp >= 0 {
		return rest[:sp]
	}
	return rest
}

func (db *handlerTargetListDB) record(name string) {
	db.mu.Lock()
	db.queryNames = append(db.queryNames, name)
	db.mu.Unlock()
}

func (db *handlerTargetListDB) reset() {
	db.mu.Lock()
	db.queryNames = nil
	db.mu.Unlock()
}

func (db *handlerTargetListDB) count(name string) int {
	db.mu.Lock()
	defer db.mu.Unlock()
	n := 0
	for _, q := range db.queryNames {
		if q == name {
			n++
		}
	}
	return n
}

func (db *handlerTargetListDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("OK"), nil
}

func (db *handlerTargetListDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name := handlerQueryName(sql)
	db.record(name)

	switch name {
	case "ListTargets":
		tid := args[0].(string)
		return &targetListSummaryRows[sqlc.ExecutionTarget]{rows: slices.Clone(db.targetsByTenant[tid]), idx: -1}, nil

	case "ListGrantedPoolTargets":
		tid := args[0].(string)
		if tid == ids.PoolTenant {
			return &targetListSummaryRows[sqlc.ExecutionTarget]{rows: nil, idx: -1}, nil
		}
		return &targetListSummaryRows[sqlc.ExecutionTarget]{rows: slices.Clone(db.grantedPoolByTenant[tid]), idx: -1}, nil

	case "ListVisibleTargets":
		targetID, _ := args[0].(pgtype.Text)
		tid := args[1].(string)
		projectIDs, _ := args[2].([]string)
		userID, _ := args[3].(pgtype.Text)
		var src []sqlc.ExecutionTarget
		if len(projectIDs) > 0 {
			seen := map[string]bool{}
			for _, pid := range projectIDs {
				for _, t := range db.visibleByProject[tid+":"+pid] {
					if !seen[t.ID] {
						seen[t.ID] = true
						src = append(src, t)
					}
				}
			}
		} else {
			src = db.visibleByUser[tid+":"+userID.String]
		}
		var out []sqlc.ExecutionTarget
		for _, t := range src {
			if targetID.Valid && t.ID != targetID.String {
				continue
			}
			out = append(out, t)
		}
		return &targetListSummaryRows[sqlc.ExecutionTarget]{rows: out, idx: -1}, nil

	case "ListTargetNodesByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.TargetNode
		for _, id := range targetIDs {
			out = append(out, db.nodesByTarget[handlerTargetKey{tid, id}]...)
		}
		return &targetListSummaryRows[sqlc.TargetNode]{rows: out, idx: -1}, nil

	case "ListTargetNodeStatusSummariesByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.ListTargetNodeStatusSummariesByTargetsRow
		for _, id := range targetIDs {
			for _, n := range db.nodesByTarget[handlerTargetKey{tid, id}] {
				out = append(out, sqlc.ListTargetNodeStatusSummariesByTargetsRow{
					TargetID:        n.TargetID,
					LastHeartbeatAt: n.LastHeartbeatAt,
					Cordoned:        n.Cordoned,
					FirewallStatus:  n.FirewallStatus,
				})
			}
		}
		return &targetListSummaryRows[sqlc.ListTargetNodeStatusSummariesByTargetsRow]{rows: out, idx: -1}, nil

	case "ListTargetK8sCredentialsByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.ListTargetK8sCredentialsByTargetsRow
		for _, id := range targetIDs {
			if c, ok := db.k8sByTarget[handlerTargetKey{tid, id}]; ok {
				out = append(out, sqlc.ListTargetK8sCredentialsByTargetsRow{TargetID: c.TargetID, Healthy: c.Healthy})
			}
		}
		return &targetListSummaryRows[sqlc.ListTargetK8sCredentialsByTargetsRow]{rows: out, idx: -1}, nil

	case "ListTargetAssignmentsByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.ListTargetAssignmentsByTargetsRow
		for _, id := range targetIDs {
			for _, pid := range db.assignmentsByTarget[handlerTargetKey{tid, id}] {
				out = append(out, sqlc.ListTargetAssignmentsByTargetsRow{TargetID: id, ProjectID: pid})
			}
		}
		return &targetListSummaryRows[sqlc.ListTargetAssignmentsByTargetsRow]{rows: out, idx: -1}, nil

	case "ListTargetSandboxConfigsByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.ListTargetSandboxConfigsByTargetsRow
		for _, id := range targetIDs {
			if c, ok := db.sandboxByTarget[handlerTargetKey{tid, id}]; ok {
				out = append(out, sqlc.ListTargetSandboxConfigsByTargetsRow{
					TargetID: c.TargetID, TenantID: c.TenantID, Driver: c.Driver, Hosting: c.Hosting,
					Endpoint: c.Endpoint, Region: c.Region, DataProcessor: c.DataProcessor,
					MaxConcurrency: c.MaxConcurrency, KeyLast4: c.KeyLast4, CheckResult: c.CheckResult,
					CheckedAt: c.CheckedAt, Healthy: c.Healthy, CreatedBy: c.CreatedBy,
					CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, SandboxUrl: c.SandboxUrl,
					EgressPolicy: c.EgressPolicy, PlatformEntry: c.PlatformEntry, Options: c.Options,
					EgressMode: c.EgressMode, PlatformEntryMigration: c.PlatformEntryMigration,
					Settings: c.Settings, ExtraOptions: c.ExtraOptions,
					ConfigurationRevision: c.ConfigurationRevision, CredentialRevision: c.CredentialRevision,
					CurrentCredentialVersionID: c.CurrentCredentialVersionID, CredentialChangedAt: c.CredentialChangedAt,
					HasCredential: len(c.CredentialEnc) > 0 || c.KeyLast4 != "",
				})
			}
		}
		return &targetListSummaryRows[sqlc.ListTargetSandboxConfigsByTargetsRow]{rows: out, idx: -1}, nil

	case "ListSandboxTemplatesByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.SandboxTemplate
		for _, id := range targetIDs {
			out = append(out, db.templatesByTarget[handlerTargetKey{tid, id}]...)
		}
		return &targetListSummaryRows[sqlc.SandboxTemplate]{rows: out, idx: -1}, nil

	case "CountTargetInstancesByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.CountTargetInstancesByTargetsRow
		for _, id := range targetIDs {
			if n, ok := db.runningByTarget[handlerTargetKey{tid, id}]; ok {
				out = append(out, sqlc.CountTargetInstancesByTargetsRow{TargetID: id, Total: n})
			}
		}
		return &targetListSummaryRows[sqlc.CountTargetInstancesByTargetsRow]{rows: out, idx: -1}, nil

	case "CountTargetInstancesOnOtherEntryByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.CountTargetInstancesOnOtherEntryByTargetsRow
		for _, id := range targetIDs {
			if n, ok := db.otherEntryByTarget[handlerTargetKey{tid, id}]; ok {
				out = append(out, sqlc.CountTargetInstancesOnOtherEntryByTargetsRow{TargetID: id, Total: n})
			}
		}
		return &targetListSummaryRows[sqlc.CountTargetInstancesOnOtherEntryByTargetsRow]{rows: out, idx: -1}, nil

	case "CountTargetPlatformEgressPendingByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.CountTargetPlatformEgressPendingByTargetsRow
		for _, id := range targetIDs {
			if n, ok := db.pendingByTarget[handlerTargetKey{tid, id}]; ok {
				out = append(out, sqlc.CountTargetPlatformEgressPendingByTargetsRow{TargetID: id, Total: n})
			}
		}
		return &targetListSummaryRows[sqlc.CountTargetPlatformEgressPendingByTargetsRow]{rows: out, idx: -1}, nil

	case "ListProjectRolesOfUser":
		tid, uid := args[0].(string), args[1].(string)
		return &targetListSummaryRows[sqlc.ListProjectRolesOfUserRow]{rows: slices.Clone(db.projectRolesByUser[tid+":"+uid]), idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query %q", name)
	}
}

func (db *handlerTargetListDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return targetListSummaryErrRow{err: err}
	}
	name := handlerQueryName(sql)
	db.record(name)

	switch name {
	case "GetProject":
		tid, pid := args[0].(string), args[1].(string)
		p, ok := db.projectsByTenant[tid][pid]
		if !ok {
			return targetListSummaryErrRow{err: pgx.ErrNoRows}
		}
		return targetListSummaryFuncRow{scan: func(dest ...any) error { return targetListSummaryScanStruct(p, dest...) }}

	case "GetProjectMemberRole":
		tid, pid, uid := args[0].(string), args[1].(string), args[2].(string)
		role, ok := db.memberRoleByProject[tid+":"+pid+":"+uid]
		if !ok {
			return targetListSummaryErrRow{err: pgx.ErrNoRows}
		}
		return targetListSummaryFuncRow{scan: func(dest ...any) error { *dest[0].(*string) = role; return nil }}

	case "GetRelaySettings":
		raw := []byte(`{"platform_entry_chooser":"by_plan"}`)
		return targetListSummaryFuncRow{scan: func(dest ...any) error { *dest[0].(*[]byte) = raw; return nil }}

	case "TenantAllowsRelay":
		tid := args[0].(string)
		ok := db.tenantAllowsRelay[tid]
		return targetListSummaryFuncRow{scan: func(dest ...any) error { *dest[0].(*bool) = ok; return nil }}

	case "GetSandboxDriverSettings":
		raw := []byte(`{"offered_drivers":["e2b","opensandbox"]}`)
		return targetListSummaryFuncRow{scan: func(dest ...any) error { *dest[0].(*[]byte) = raw; return nil }}

	case "GetTenantSecurityPolicy":
		tid := args[0].(string)
		raw := db.securityPolicy[tid]
		if len(raw) == 0 {
			raw = []byte(`{}`)
		}
		return targetListSummaryFuncRow{scan: func(dest ...any) error { *dest[0].(*[]byte) = raw; return nil }}

	case "UserInAnyProject":
		tid, uid := args[0].(string), args[1].(string)
		ok := db.inAnyProject[tid+":"+uid]
		return targetListSummaryFuncRow{scan: func(dest ...any) error { *dest[0].(*bool) = ok; return nil }}

	default:
		return targetListSummaryErrRow{err: fmt.Errorf("unexpected QueryRow %q", name)}
	}
}

type handlerTargetListStore struct {
	db *handlerTargetListDB
}

func (s *handlerTargetListStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *handlerTargetListStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *handlerTargetListStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *handlerTargetListStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func (s *handlerTargetListStore) WithScopeReadBatch(_ context.Context, _ store.Scope, steps ...func(q *sqlc.Queries) error) error {
	return storetest.RunReadBatch(s.db, nil, steps...)
}

func handlerTargetCtx(userID string, superAdmin bool, tenantID, role string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID, IsSuperAdmin: superAdmin})
	return tenant.With(ctx, tenant.Scope{TenantID: tenantID, Slug: "acme", Status: "active", Role: role, SuperAdmin: superAdmin})
}

func makeHandlerTarget(tenantID, id, name, typ, accessMode, visibility string, labels []byte, now time.Time) sqlc.ExecutionTarget {
	return sqlc.ExecutionTarget{
		ID: id, TenantID: tenantID, Name: name, Type: typ, Visibility: visibility,
		MinSandboxLevel: "standard", Labels: labels, Config: []byte(`{}`),
		CreatedAt:  pgtype.Timestamptz{Time: now, Valid: true},
		UpdatedAt:  pgtype.Timestamptz{Time: now, Valid: true},
		AccessMode: accessMode, Role: "instances",
	}
}

func makeHandlerNode(tenantID, targetID, nodeID string, hb time.Time, cordoned bool, clusterSize int) sqlc.TargetNode {
	var cluster []byte
	if clusterSize > 0 {
		cluster = []byte(`{"nodes":"` + strings.Repeat("k", clusterSize) + `"}`)
	} else {
		cluster = []byte(`{}`)
	}
	return sqlc.TargetNode{
		ID: nodeID, TenantID: tenantID, TargetID: targetID, Hostname: "host-" + nodeID,
		AgentVersion: "1.0.0", Os: "linux", Arch: "amd64", Capacity: []byte(`{"cpu":8}`), Used: []byte(`{"cpu":2}`),
		Cluster: cluster, External: []byte(`{}`), FirewallHealthy: true, FirewallStatus: "healthy",
		Cordoned: cordoned, LastHeartbeatAt: pgtype.Timestamptz{Time: hb, Valid: !hb.IsZero()},
		CreatedAt: pgtype.Timestamptz{Time: hb.Add(-time.Hour), Valid: !hb.IsZero()},
	}
}

func TestListTargetsHTTPUsesNarrowNodeSummaryWithByteIdenticalDTOParity(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	freshHB := now.Add(-15 * time.Second)
	staleHB := now.Add(-10 * time.Minute)

	dockerTgt := makeHandlerTarget("tnt_acme", "tgt_docker", "docker-prod", "docker", service.AccessModeAgent, "tenant", []byte(`{"env":"prod"}`), now)
	cordonedTgt := makeHandlerTarget("tnt_acme", "tgt_docker_cordoned", "docker-cordoned", "docker", service.AccessModeAgent, "tenant", []byte(`{"env":"prod"}`), now.Add(time.Second))
	sshTgt := makeHandlerTarget("tnt_acme", "tgt_ssh", "ssh-prod", "ssh", service.AccessModeAgent, "projects", []byte(`{"env":"prod"}`), now.Add(2*time.Second))
	k8sAgentTgt := makeHandlerTarget("tnt_acme", "tgt_k8s_agent", "k8s-agent", "kubernetes", service.AccessModeAgent, "tenant", []byte(`{"cluster":"east"}`), now.Add(3*time.Second))
	k8sAPIOK := makeHandlerTarget("tnt_acme", "tgt_k8s_api_ok", "k8s-api-ok", "kubernetes", service.AccessModeAPI, "projects", []byte(`{"cluster":"west"}`), now.Add(4*time.Second))
	k8sAPIBad := makeHandlerTarget("tnt_acme", "tgt_k8s_api_bad", "k8s-api-bad", "kubernetes", service.AccessModeAPI, "tenant", []byte(`{"cluster":"down"}`), now.Add(5*time.Second))
	sbxTgt := makeHandlerTarget("tnt_acme", "tgt_sbx", "sbx-e2b", "sandbox", service.AccessModeAgent, "projects", []byte(`{"kind":"sandbox"}`), now.Add(6*time.Second))
	sbxExtTgt := makeHandlerTarget("tnt_acme", "tgt_sbx_ext", "sbx-ext", "sandbox", service.AccessModeAgent, "tenant", []byte(`{"kind":"ext"}`), now.Add(7*time.Second))
	poolTgt := makeHandlerTarget(ids.PoolTenant, "tgt_pool", "pool-k8s", "kubernetes", service.AccessModeAgent, "tenant", []byte(`{"tier":"shared"}`), now.Add(8*time.Second))

	ownAll := []sqlc.ExecutionTarget{dockerTgt, cordonedTgt, sshTgt, k8sAgentTgt, k8sAPIOK, k8sAPIBad, sbxTgt, sbxExtTgt}
	prj1Visible := append(slices.Clone(ownAll), poolTgt)

	db := &handlerTargetListDB{
		targetsByTenant: map[string][]sqlc.ExecutionTarget{
			"tnt_acme":     ownAll,
			ids.PoolTenant: {poolTgt},
		},
		grantedPoolByTenant: map[string][]sqlc.ExecutionTarget{
			"tnt_acme": {poolTgt},
		},
		visibleByProject: map[string][]sqlc.ExecutionTarget{
			"tnt_acme:prj_1": prj1Visible,
		},
		visibleByUser: map[string][]sqlc.ExecutionTarget{
			"tnt_acme:usr_mem":    prj1Visible,
			"tnt_acme:usr_hidden": prj1Visible,
		},
		nodesByTarget: map[handlerTargetKey][]sqlc.TargetNode{
			{"tnt_acme", "tgt_docker"}: {
				makeHandlerNode("tnt_acme", "tgt_docker", "n_d1", freshHB, false, 0),
				makeHandlerNode("tnt_acme", "tgt_docker", "n_d2", freshHB, true, 0),
				makeHandlerNode("tnt_acme", "tgt_docker", "n_d3", staleHB, false, 0),
				makeHandlerNode("tnt_acme", "tgt_docker", "n_d4", time.Time{}, false, 0),
			},
			{"tnt_acme", "tgt_docker_cordoned"}: {
				makeHandlerNode("tnt_acme", "tgt_docker_cordoned", "n_dc1", freshHB, true, 0),
			},
			{"tnt_acme", "tgt_ssh"}: {
				makeHandlerNode("tnt_acme", "tgt_ssh", "n_s1", freshHB, false, 0),
				makeHandlerNode("tnt_acme", "tgt_ssh", "n_s2", staleHB, false, 0),
			},
			{"tnt_acme", "tgt_k8s_agent"}: {
				makeHandlerNode("tnt_acme", "tgt_k8s_agent", "n_k1", freshHB, false, 32*1024),
				makeHandlerNode("tnt_acme", "tgt_k8s_agent", "n_k2", staleHB, false, 32*1024),
			},
			{"tnt_acme", "tgt_k8s_api_ok"}: {
				makeHandlerNode("tnt_acme", "tgt_k8s_api_ok", "n_ka1", freshHB, false, 32*1024),
			},
			{"tnt_acme", "tgt_k8s_api_bad"}: {
				makeHandlerNode("tnt_acme", "tgt_k8s_api_bad", "n_ka2", freshHB, false, 32*1024),
			},
			{ids.PoolTenant, "tgt_pool"}: {
				makeHandlerNode(ids.PoolTenant, "tgt_pool", "n_p1", freshHB, false, 32*1024),
				makeHandlerNode(ids.PoolTenant, "tgt_pool", "n_p2", staleHB, false, 32*1024),
			},
		},
		k8sByTarget: map[handlerTargetKey]sqlc.TargetK8sCredential{
			{"tnt_acme", "tgt_k8s_api_ok"}:  {TenantID: "tnt_acme", TargetID: "tgt_k8s_api_ok", Healthy: true},
			{"tnt_acme", "tgt_k8s_api_bad"}: {TenantID: "tnt_acme", TargetID: "tgt_k8s_api_bad", Healthy: false},
		},
		sandboxByTarget: map[handlerTargetKey]sqlc.TargetSandboxConfig{
			{"tnt_acme", "tgt_sbx"}: {
				TargetID: "tgt_sbx", TenantID: "tnt_acme", Driver: "e2b", Hosting: "saas",
				Endpoint: "https://api.e2b.dev", Region: "us-east-1", DataProcessor: "E2B",
				MaxConcurrency: 20, CredentialEnc: []byte("sealed"), KeyLast4: "4242",
				CheckResult: []byte(`{"reachable":true,"authorized":true}`),
				CheckedAt:   pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true}, Healthy: true,
				PlatformEntry: domain.PlatformEntryRelay, PlatformEntryMigration: domain.PlatformEntryKeepUntilRebuild,
				EgressPolicy: domain.SandboxEgressCluster, EgressMode: domain.SandboxEgressModeTunnel,
				Options: []byte(`{"team_id":"team_1"}`), Settings: []byte(`{}`), ExtraOptions: []byte(`{"tier":"dedicated"}`),
				ConfigurationRevision: 5,
			},
			{"tnt_acme", "tgt_sbx_ext"}: {
				TargetID: "tgt_sbx_ext", TenantID: "tnt_acme", Driver: "acme-v2", Hosting: "self_hosted",
				Endpoint: "https://acme.example.com", MaxConcurrency: 10, CredentialEnc: []byte("sealed"),
				KeyLast4: "9999", CheckResult: []byte(`{}`), Healthy: true,
				PlatformEntry: domain.PlatformEntryDirect, PlatformEntryMigration: domain.PlatformEntryKeepUntilRebuild,
				EgressMode: domain.SandboxEgressModeTunnel, Options: []byte(`{}`), Settings: []byte(`{}`), ExtraOptions: []byte(`{"workspace":"eng"}`),
				ConfigurationRevision: 2,
			},
		},
		assignmentsByTarget: map[handlerTargetKey][]string{
			{"tnt_acme", "tgt_ssh"}:        {"prj_1", "prj_2"},
			{"tnt_acme", "tgt_k8s_api_ok"}: {"prj_1"},
			{"tnt_acme", "tgt_sbx"}:        {"prj_1", "prj_2"},
		},
		templatesByTarget: map[handlerTargetKey][]sqlc.SandboxTemplate{
			{"tnt_acme", "tgt_sbx"}: {
				{TargetID: "tgt_sbx", TenantID: "tnt_acme", Name: "default", Image: "img:v1", CpuCount: 2, MemoryMb: 2048, Status: "ready", UpdatedAt: pgtype.Timestamptz{Time: now, Valid: true}},
			},
		},
		runningByTarget:    map[handlerTargetKey]int64{{"tnt_acme", "tgt_sbx"}: 3},
		otherEntryByTarget: map[handlerTargetKey]int64{{"tnt_acme", "tgt_sbx"}: 1},
		pendingByTarget:    map[handlerTargetKey]int64{{"tnt_acme", "tgt_sbx"}: 2},
		projectsByTenant: map[string]map[string]sqlc.Project{
			"tnt_acme": {
				"prj_1": {ID: "prj_1", TenantID: "tnt_acme", Name: "Alpha", Slug: "alpha", Status: "active"},
			},
		},
		memberRoleByProject: map[string]string{
			"tnt_acme:prj_1:usr_mem": authz.ProjectMember,
		},
		projectRolesByUser: map[string][]sqlc.ListProjectRolesOfUserRow{
			"tnt_acme:usr_mem": {{ProjectID: "prj_1", Role: authz.ProjectMember}},
		},
		securityPolicy:    map[string][]byte{},
		inAnyProject:      map[string]bool{"tnt_acme:usr_mem": true, "tnt_acme:usr_hidden": false},
		tenantAllowsRelay: map[string]bool{"tnt_acme": true},
	}

	targetSvc := service.NewTargetService(&handlerTargetListStore{db: db}, nil, clocktest.New(now), service.InstallInfo{
		Relay: service.PlatformAddrs{Enroll: "relay.example.com:443"},
	}, nil)
	targetSvc.SetSandboxDrivers(map[string]service.SandboxDriver{
		"e2b":     handlerTargetStubDriver{},
		"acme-v2": handlerTargetStubDriver{},
	})
	api := &API{Targets: targetSvc}

	adminCtx := handlerTargetCtx("usr_admin", false, "tnt_acme", authz.TenantAdmin)
	poolAdminCtx := handlerTargetCtx("usr_root", true, ids.PoolTenant, "")
	memberCtx := handlerTargetCtx("usr_mem", false, "tnt_acme", authz.Member)
	hiddenCtx := handlerTargetCtx("usr_hidden", false, "tnt_acme", authz.Member)

	for _, tc := range []struct {
		name            string
		ctx             context.Context
		projectID       string
		securityPolicy  []byte
		wantNodeQueries int
		verify          func(t *testing.T, items []gen.Target)
	}{
		{
			name:            "admin unfiltered mixed fleet",
			ctx:             adminCtx,
			projectID:       "",
			wantNodeQueries: 2,
			verify: func(t *testing.T, items []gen.Target) {
				t.Helper()
				byID := map[string]gen.Target{}
				for _, it := range items {
					byID[it.Id] = it
				}
				if got := byID["tgt_docker"]; got.NodesTotal != 4 || got.NodesReady != 2 || got.Status != gen.TargetStatusReady {
					t.Fatalf("tgt_docker = %+v", got)
				}
				if got := byID["tgt_docker_cordoned"]; got.NodesTotal != 1 || got.NodesReady != 1 || got.Status != gen.TargetStatusNotReady {
					t.Fatalf("tgt_docker_cordoned = %+v", got)
				}
				if got := byID["tgt_ssh"]; got.NodesTotal != 2 || got.NodesReady != 1 || got.Status != gen.TargetStatusReady {
					t.Fatalf("tgt_ssh = %+v", got)
				}
				if got := byID["tgt_k8s_agent"]; got.NodesTotal != 2 || got.NodesReady != 1 || got.Status != gen.TargetStatusReady {
					t.Fatalf("tgt_k8s_agent = %+v", got)
				}
				if got := byID["tgt_k8s_api_ok"]; got.NodesTotal != 1 || got.NodesReady != 1 || got.Status != gen.TargetStatusReady {
					t.Fatalf("tgt_k8s_api_ok = %+v", got)
				}
				if got := byID["tgt_k8s_api_bad"]; got.NodesTotal != 1 || got.NodesReady != 1 || got.Status != gen.TargetStatusNotReady {
					t.Fatalf("tgt_k8s_api_bad = %+v", got)
				}
				if got := byID["tgt_sbx"]; got.NodesTotal != 0 || got.NodesReady != 0 || got.Sandbox == nil || got.Sandbox.RunningInstances != 3 {
					t.Fatalf("tgt_sbx = %+v", got)
				}
				if got := byID["tgt_sbx_ext"]; got.NodesTotal != 0 || got.NodesReady != 0 || got.Sandbox != nil || got.ExtensionSandbox == nil {
					t.Fatalf("tgt_sbx_ext = %+v", got)
				}
				if got := byID["tgt_pool"]; !got.Pool || got.Status != gen.TargetStatusReady || got.NodesTotal != 0 || got.NodesReady != 0 || len(got.Labels) != 0 {
					t.Fatalf("tgt_pool must hide nodes and labels for non-pool tenant: %+v", got)
				}
			},
		},
		{
			name:            "pool tenant admin sees pool counts and labels",
			ctx:             poolAdminCtx,
			projectID:       "",
			wantNodeQueries: 1,
			verify: func(t *testing.T, items []gen.Target) {
				t.Helper()
				if len(items) != 1 || !items[0].Pool || items[0].NodesTotal != 2 || items[0].NodesReady != 1 || items[0].Labels["tier"] != "shared" {
					t.Fatalf("pool tenant admin items = %+v", items)
				}
			},
		},
		{
			name:            "admin project filter",
			ctx:             adminCtx,
			projectID:       "prj_1",
			wantNodeQueries: 2,
			verify: func(t *testing.T, items []gen.Target) {
				t.Helper()
				for _, it := range items {
					if it.Id == "tgt_ssh" && !slices.Equal(it.ProjectIds, []string{"prj_1", "prj_2"}) {
						t.Fatalf("admin project filter ProjectIds = %v", it.ProjectIds)
					}
				}
			},
		},
		{
			name:            "member project filter redacts foreign project ids",
			ctx:             memberCtx,
			projectID:       "prj_1",
			wantNodeQueries: 2,
			verify: func(t *testing.T, items []gen.Target) {
				t.Helper()
				for _, it := range items {
					if it.Id == "tgt_ssh" && !slices.Equal(it.ProjectIds, []string{"prj_1"}) {
						t.Fatalf("member project filter ProjectIds = %v", it.ProjectIds)
					}
				}
			},
		},
		{
			name:            "member unfiltered",
			ctx:             memberCtx,
			projectID:       "",
			wantNodeQueries: 2,
		},
		{
			name:            "member hidden by security policy",
			ctx:             hiddenCtx,
			projectID:       "",
			securityPolicy:  []byte(`{"targets_require_project_membership":true}`),
			wantNodeQueries: 0,
			verify: func(t *testing.T, items []gen.Target) {
				t.Helper()
				if len(items) != 0 {
					t.Fatalf("expected 0 items for hidden member, got %d", len(items))
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.securityPolicy != nil {
				db.securityPolicy["tnt_acme"] = tc.securityPolicy
				defer func() { db.securityPolicy["tnt_acme"] = []byte(`{}`) }()
			}

			var req gen.ListTargetsRequestObject
			if tc.projectID != "" {
				req.Params.ProjectId = ptr(tc.projectID)
			}

			db.reset()
			resp, err := api.ListTargets(tc.ctx, req)
			if err != nil {
				t.Fatalf("api.ListTargets: %v", err)
			}
			if db.count("ListTargetNodeStatusSummariesByTargets") != tc.wantNodeQueries {
				t.Fatalf("api.ListTargets queried ListTargetNodeStatusSummariesByTargets %d times, want %d", db.count("ListTargetNodeStatusSummariesByTargets"), tc.wantNodeQueries)
			}
			if db.count("ListTargetNodesByTargets") != 0 {
				t.Fatalf("api.ListTargets must not query ListTargetNodesByTargets, got %d", db.count("ListTargetNodesByTargets"))
			}

			gotResp := resp.(gen.ListTargets200JSONResponse)
			gotJSON, err := json.Marshal(gotResp)
			if err != nil {
				t.Fatalf("marshal gotResp: %v", err)
			}

			db.reset()
			fullViews, err := targetSvc.List(tc.ctx, tc.projectID)
			if err != nil {
				t.Fatalf("targetSvc.List: %v", err)
			}
			if db.count("ListTargetNodesByTargets") != tc.wantNodeQueries {
				t.Fatalf("targetSvc.List queried ListTargetNodesByTargets %d times, want %d", db.count("ListTargetNodesByTargets"), tc.wantNodeQueries)
			}
			wantItems, err := mapSliceErr(fullViews, targetDTO)
			if err != nil {
				t.Fatalf("mapSliceErr(targetDTO): %v", err)
			}
			wantResp := gen.ListTargets200JSONResponse{Items: wantItems}
			wantJSON, err := json.Marshal(wantResp)
			if err != nil {
				t.Fatalf("marshal wantResp: %v", err)
			}

			if !reflect.DeepEqual(gotResp.Items, wantResp.Items) {
				t.Fatalf("DTO mismatch:\ngot =%+v\nwant=%+v", gotResp.Items, wantResp.Items)
			}
			if !bytes.Equal(gotJSON, wantJSON) {
				t.Fatalf("JSON bytes diverged:\ngot =%s\nwant=%s", gotJSON, wantJSON)
			}
			if tc.verify != nil {
				tc.verify(t, gotResp.Items)
			}
		})
	}
}
