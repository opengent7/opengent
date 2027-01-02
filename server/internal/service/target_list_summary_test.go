package service

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type targetListSummaryDB struct {
	*targetBatchFakeDB
	projectsByTenant        map[string]map[string]sqlc.Project
	memberRoleByProject     map[string]string
	visibleByProject        map[string][]sqlc.ExecutionTarget
	fullNodeRowsByTenant    map[string][]sqlc.TargetNode
	summaryNodeRowsByTenant map[string][]sqlc.ListTargetNodeStatusSummariesByTargetsRow
	wireClone               bool
	skipQueryLog            bool
	nodeBytesScanned        atomic.Int64
	nodeRowsScanned         atomic.Int64
}

func newTargetListSummaryDB() *targetListSummaryDB {
	return &targetListSummaryDB{
		targetBatchFakeDB:   newTargetBatchFakeDB(),
		projectsByTenant:    map[string]map[string]sqlc.Project{},
		memberRoleByProject: map[string]string{},
		visibleByProject:    map[string][]sqlc.ExecutionTarget{},
	}
}

func (db *targetListSummaryDB) resetSummaryCounters() {
	db.resetCounters()
	db.nodeBytesScanned.Store(0)
	db.nodeRowsScanned.Store(0)
}

func (db *targetListSummaryDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name := targetBatchQueryName(sql)
	if !db.skipQueryLog {
		db.recordQuery(name)
	}

	switch name {
	case "ListTargets":
		tid := args[0].(string)
		return &structRows[sqlc.ExecutionTarget]{rows: db.targetsByTenant[tid], idx: -1}, nil

	case "ListGrantedPoolTargets":
		tid := args[0].(string)
		if tid == ids.PoolTenant {
			return &structRows[sqlc.ExecutionTarget]{rows: nil, idx: -1}, nil
		}
		return &structRows[sqlc.ExecutionTarget]{rows: db.grantedPoolByTenant[tid], idx: -1}, nil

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
		return &structRows[sqlc.ExecutionTarget]{rows: out, idx: -1}, nil

	case "ListTargetNodesByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.TargetNode
		if pre, ok := db.fullNodeRowsByTenant[tid]; ok {
			out = pre
		} else {
			for _, id := range targetIDs {
				out = append(out, db.nodesByTarget[targetBatchKey{tid, id}]...)
			}
		}
		if db.wireClone {
			var bytes int64
			for i := range out {
				bytes += int64(structPayloadBytes(out[i]))
			}
			db.nodeBytesScanned.Add(bytes)
			db.nodeRowsScanned.Add(int64(len(out)))
			return &wireCloningRows[sqlc.TargetNode]{rows: out}, nil
		}
		return &structRows[sqlc.TargetNode]{rows: out, idx: -1}, nil

	case "ListTargetNodeStatusSummariesByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.ListTargetNodeStatusSummariesByTargetsRow
		if pre, ok := db.summaryNodeRowsByTenant[tid]; ok {
			out = pre
		} else {
			for _, id := range targetIDs {
				for _, n := range db.nodesByTarget[targetBatchKey{tid, id}] {
					out = append(out, sqlc.ListTargetNodeStatusSummariesByTargetsRow{
						TargetID:        n.TargetID,
						LastHeartbeatAt: n.LastHeartbeatAt,
						Cordoned:        n.Cordoned,
						FirewallStatus:  n.FirewallStatus,
					})
				}
			}
		}
		if db.wireClone {
			var bytes int64
			for i := range out {
				bytes += int64(structPayloadBytes(out[i]))
			}
			db.nodeBytesScanned.Add(bytes)
			db.nodeRowsScanned.Add(int64(len(out)))
			return &wireCloningRows[sqlc.ListTargetNodeStatusSummariesByTargetsRow]{rows: out}, nil
		}
		return &structRows[sqlc.ListTargetNodeStatusSummariesByTargetsRow]{rows: out, idx: -1}, nil
	}

	if db.skipQueryLog {
		return db.queryNoLog(ctx, name, args...)
	}
	return db.targetBatchFakeDB.Query(ctx, sql, args...)
}

func (db *targetListSummaryDB) queryNoLog(_ context.Context, name string, args ...any) (pgx.Rows, error) {
	switch name {
	case "ListTargetK8sCredentialsByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.ListTargetK8sCredentialsByTargetsRow
		for _, id := range targetIDs {
			if c, ok := db.k8sByTarget[targetBatchKey{tid, id}]; ok {
				out = append(out, sqlc.ListTargetK8sCredentialsByTargetsRow{TargetID: c.TargetID, Healthy: c.Healthy})
			}
		}
		return &structRows[sqlc.ListTargetK8sCredentialsByTargetsRow]{rows: out, idx: -1}, nil
	case "ListTargetSandboxConfigsByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.ListTargetSandboxConfigsByTargetsRow
		for _, id := range targetIDs {
			if c, ok := db.sandboxByTarget[targetBatchKey{tid, id}]; ok {
				out = append(out, sandboxConfigListRow(c))
			}
		}
		return &structRows[sqlc.ListTargetSandboxConfigsByTargetsRow]{rows: out, idx: -1}, nil
	case "ListTargetAssignmentsByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.ListTargetAssignmentsByTargetsRow
		for _, id := range targetIDs {
			for _, pid := range db.assignmentsByTarget[targetBatchKey{tid, id}] {
				out = append(out, sqlc.ListTargetAssignmentsByTargetsRow{TargetID: id, ProjectID: pid})
			}
		}
		return &structRows[sqlc.ListTargetAssignmentsByTargetsRow]{rows: out, idx: -1}, nil
	case "ListSandboxTemplatesByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.SandboxTemplate
		for _, id := range targetIDs {
			out = append(out, db.templatesByTarget[targetBatchKey{tid, id}]...)
		}
		return &structRows[sqlc.SandboxTemplate]{rows: out, idx: -1}, nil
	case "CountTargetInstancesByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.CountTargetInstancesByTargetsRow
		for _, id := range targetIDs {
			if n, ok := db.runningByTarget[targetBatchKey{tid, id}]; ok {
				out = append(out, sqlc.CountTargetInstancesByTargetsRow{TargetID: id, Total: n})
			}
		}
		return &structRows[sqlc.CountTargetInstancesByTargetsRow]{rows: out, idx: -1}, nil
	case "CountTargetInstancesOnOtherEntryByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.CountTargetInstancesOnOtherEntryByTargetsRow
		for _, id := range targetIDs {
			if n, ok := db.otherEntryByTarget[targetBatchKey{tid, id}]; ok {
				out = append(out, sqlc.CountTargetInstancesOnOtherEntryByTargetsRow{TargetID: id, Total: n})
			}
		}
		return &structRows[sqlc.CountTargetInstancesOnOtherEntryByTargetsRow]{rows: out, idx: -1}, nil
	case "CountTargetPlatformEgressPendingByTargets":
		tid, targetIDs := args[0].(string), args[1].([]string)
		var out []sqlc.CountTargetPlatformEgressPendingByTargetsRow
		for _, id := range targetIDs {
			if n, ok := db.pendingByTarget[targetBatchKey{tid, id}]; ok {
				out = append(out, sqlc.CountTargetPlatformEgressPendingByTargetsRow{TargetID: id, Total: n})
			}
		}
		return &structRows[sqlc.CountTargetPlatformEgressPendingByTargetsRow]{rows: out, idx: -1}, nil
	default:
		return nil, fmt.Errorf("unexpected Query %q", name)
	}
}

func (db *targetListSummaryDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return errRow{err: err}
	}
	name := targetBatchQueryName(sql)
	if !db.skipQueryLog {
		db.recordQuery(name)
	}

	switch name {
	case "GetProject":
		tid, pid := args[0].(string), args[1].(string)
		p, ok := db.projectsByTenant[tid][pid]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(p, dest...) }}

	case "GetProjectMemberRole":
		tid, pid, uid := args[0].(string), args[1].(string), args[2].(string)
		role, ok := db.memberRoleByProject[tid+":"+pid+":"+uid]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { *dest[0].(*string) = role; return nil }}
	}

	if db.skipQueryLog {
		switch name {
		case "GetRelaySettings":
			raw := db.relaySettingsRaw
			return funcRow{scan: func(dest ...any) error { *dest[0].(*[]byte) = raw; return nil }}
		case "TenantAllowsRelay":
			tid := args[0].(string)
			if db.tenantRelayMissing[tid] {
				return errRow{err: pgx.ErrNoRows}
			}
			ok := db.tenantAllowsRelay[tid]
			return funcRow{scan: func(dest ...any) error { *dest[0].(*bool) = ok; return nil }}
		case "GetSandboxDriverSettings":
			raw := db.driverSettingsRaw
			return funcRow{scan: func(dest ...any) error { *dest[0].(*[]byte) = raw; return nil }}
		default:
			return errRow{err: fmt.Errorf("unexpected QueryRow %q", name)}
		}
	}
	return db.targetBatchFakeDB.QueryRow(ctx, sql, args...)
}

type targetListSummaryTx struct {
	pgx.Tx
	st *targetListSummaryBaseStore
}

func (t *targetListSummaryTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.st.rtts.Add(1)
	return t.st.db.Exec(ctx, sql, args...)
}

func (t *targetListSummaryTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	t.st.rtts.Add(1)
	return t.st.db.Query(ctx, sql, args...)
}

func (t *targetListSummaryTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	t.st.rtts.Add(1)
	return t.st.db.QueryRow(ctx, sql, args...)
}

func (t *targetListSummaryTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.st.rtts.Add(1)
	t.st.txBatches.Add(1)
	return &targetListSummaryBatchResults{
		ctx:     ctx,
		db:      t.st.db,
		queries: b.QueuedQueries,
	}
}

type targetListSummaryBatchResults struct {
	pgx.BatchResults
	ctx     context.Context
	db      sqlc.DBTX
	queries []*pgx.QueuedQuery
	idx     int
}

func (r *targetListSummaryBatchResults) next() (*pgx.QueuedQuery, error) {
	if r.idx >= len(r.queries) {
		return nil, fmt.Errorf("batch results exhausted (%d)", len(r.queries))
	}
	q := r.queries[r.idx]
	r.idx++
	return q, nil
}

func (r *targetListSummaryBatchResults) Exec() (pgconn.CommandTag, error) {
	q, err := r.next()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(r.ctx, q.SQL, q.Arguments...)
}

func (r *targetListSummaryBatchResults) Query() (pgx.Rows, error) {
	q, err := r.next()
	if err != nil {
		return nil, err
	}
	return r.db.Query(r.ctx, q.SQL, q.Arguments...)
}

func (r *targetListSummaryBatchResults) QueryRow() pgx.Row {
	q, err := r.next()
	if err != nil {
		return errRow{err: err}
	}
	return r.db.QueryRow(r.ctx, q.SQL, q.Arguments...)
}

func (r *targetListSummaryBatchResults) Close() error { return nil }

type targetListSummaryBaseStore struct {
	db        *targetListSummaryDB
	txPassNil bool
	rtts      atomic.Int64
	txBatches atomic.Int64
}

func (s *targetListSummaryBaseStore) resetCounters() {
	s.db.resetSummaryCounters()
	s.rtts.Store(0)
	s.txBatches.Store(0)
}

func (s *targetListSummaryBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *targetListSummaryBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *targetListSummaryBaseStore) WithScope(ctx context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.rtts.Add(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.rtts.Add(1) }}))
	if err != nil {
		return err
	}
	s.rtts.Add(1)
	return nil
}

func (s *targetListSummaryBaseStore) WithScopeTx(ctx context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.rtts.Add(2)
	var err error
	if s.txPassNil {
		err = fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.rtts.Add(1) }}), nil)
	} else {
		tx := &targetListSummaryTx{st: s}
		err = fn(sqlc.New(tx), tx)
	}
	if err != nil {
		return err
	}
	s.rtts.Add(1)
	return nil
}

type targetListSummaryBatchedStore struct {
	targetListSummaryBaseStore
}

func (s *targetListSummaryBatchedStore) WithScopeReadBatch(ctx context.Context, _ store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	return storetest.RunReadBatch(s.db, func(_ []storetest.CapturedQuery) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		s.rtts.Add(1)
		return nil
	}, steps...)
}

type targetListSummaryFallbackStore struct {
	targetListSummaryBaseStore
}

func projectTargetViewToNodeSummary(v *TargetView) *TargetView {
	cp := *v
	cp.Nodes = make([]NodeInfo, len(v.Nodes))
	for i, n := range v.Nodes {
		cp.Nodes[i] = NodeInfo{
			Status:          n.Status,
			Cordoned:        n.Cordoned,
			FirewallStatus:  n.FirewallStatus,
			LastHeartbeatAt: n.LastHeartbeatAt,
		}
	}
	return &cp
}

func countReadyNodeInfos(nodes []NodeInfo) int {
	ready := 0
	for _, n := range nodes {
		if n.Status == domain.NodeReady {
			ready++
		}
	}
	return ready
}

func buildTargetListSummaryFixture(now time.Time) *targetListSummaryDB {
	db := newTargetListSummaryDB()
	db.wireClone = true
	freshHB := now.Add(-15 * time.Second)
	staleHB := now.Add(-10 * time.Minute)

	dockerTgt := makeTestExecutionTarget("tnt_acme", "tgt_docker", "docker-prod", "docker", AccessModeAgent, "tenant", []byte(`{"env":"prod","tier":"docker"}`), now)
	cordonedTgt := makeTestExecutionTarget("tnt_acme", "tgt_docker_cordoned", "docker-cordoned", "docker", AccessModeAgent, "tenant", []byte(`{"env":"prod"}`), now.Add(time.Second))
	sshTgt := makeTestExecutionTarget("tnt_acme", "tgt_ssh", "ssh-bastion", "ssh", AccessModeAgent, "projects", []byte(`{"env":"prod","kind":"ssh"}`), now.Add(2*time.Second))
	k8sAgentTgt := makeTestExecutionTarget("tnt_acme", "tgt_k8s_agent", "k8s-agent", "kubernetes", AccessModeAgent, "tenant", []byte(`{"cluster":"east"}`), now.Add(3*time.Second))
	k8sAPIOK := makeTestExecutionTarget("tnt_acme", "tgt_k8s_api_ok", "k8s-api-ok", "kubernetes", AccessModeAPI, "projects", []byte(`{"cluster":"west"}`), now.Add(4*time.Second))
	k8sAPIBad := makeTestExecutionTarget("tnt_acme", "tgt_k8s_api_bad", "k8s-api-bad", "kubernetes", AccessModeAPI, "tenant", []byte(`{"cluster":"broken"}`), now.Add(5*time.Second))
	sbxBuiltin := makeTestExecutionTarget("tnt_acme", "tgt_sbx_builtin", "sbx-e2b", "sandbox", AccessModeAgent, "projects", []byte(`{"kind":"sandbox"}`), now.Add(6*time.Second))
	sbxMissing := makeTestExecutionTarget("tnt_acme", "tgt_sbx_missing", "sbx-missing", "sandbox", AccessModeAgent, "tenant", []byte(`{}`), now.Add(7*time.Second))
	poolK8s := makeTestExecutionTarget(ids.PoolTenant, "tgt_pool_k8s", "pool-k8s", "kubernetes", AccessModeAgent, "tenant", []byte(`{"tier":"shared"}`), now.Add(8*time.Second))

	ownAll := []sqlc.ExecutionTarget{dockerTgt, cordonedTgt, sshTgt, k8sAgentTgt, k8sAPIOK, k8sAPIBad, sbxBuiltin, sbxMissing}
	db.targetsByTenant["tnt_acme"] = ownAll
	db.targetsByTenant[ids.PoolTenant] = []sqlc.ExecutionTarget{poolK8s}
	db.grantedPoolByTenant["tnt_acme"] = []sqlc.ExecutionTarget{poolK8s}

	db.projectsByTenant["tnt_acme"] = map[string]sqlc.Project{
		"prj_1": {ID: "prj_1", TenantID: "tnt_acme", Name: "Alpha", Slug: "alpha", Status: "active"},
		"prj_2": {ID: "prj_2", TenantID: "tnt_acme", Name: "Beta", Slug: "beta", Status: "active"},
	}
	db.memberRoleByProject["tnt_acme:prj_1:usr_mem"] = authz.ProjectMember
	db.projectRolesByUser["tnt_acme:usr_mem"] = []sqlc.ListProjectRolesOfUserRow{{ProjectID: "prj_1", Role: authz.ProjectMember}}
	db.inAnyProject["tnt_acme:usr_mem"] = true
	db.inAnyProject["tnt_acme:usr_hidden"] = false

	prj1Visible := []sqlc.ExecutionTarget{dockerTgt, cordonedTgt, sshTgt, k8sAgentTgt, k8sAPIOK, k8sAPIBad, sbxBuiltin, sbxMissing, poolK8s}
	db.visibleByProject["tnt_acme:prj_1"] = prj1Visible
	db.visibleByUser["tnt_acme:usr_mem"] = prj1Visible
	db.visibleByUser["tnt_acme:usr_hidden"] = prj1Visible

	db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_docker"}] = []sqlc.TargetNode{
		makeTestNode("tnt_acme", "tgt_docker", "nod_d1", "docker-1", "healthy", freshHB, false),
		makeTestNode("tnt_acme", "tgt_docker", "nod_d2", "docker-2", "healthy", freshHB, true),
		makeTestNode("tnt_acme", "tgt_docker", "nod_d3", "docker-3", "unhealthy", staleHB, false),
		makeTestNode("tnt_acme", "tgt_docker", "nod_d4", "docker-4", "unknown", time.Time{}, false),
	}
	db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_docker_cordoned"}] = []sqlc.TargetNode{
		makeTestNode("tnt_acme", "tgt_docker_cordoned", "nod_dc1", "docker-c1", "healthy", freshHB, true),
	}
	db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_ssh"}] = []sqlc.TargetNode{
		makeTestNode("tnt_acme", "tgt_ssh", "nod_s1", "ssh-1", "healthy", freshHB, false),
		makeTestNode("tnt_acme", "tgt_ssh", "nod_s2", "ssh-2", "unhealthy", staleHB, false),
	}

	k1 := sampleRealisticTargetNode(now, "tgt_k8s_agent", "nod_ka1", 32*1024)
	k1.TenantID = "tnt_acme"
	k2 := sampleRealisticTargetNode(now, "tgt_k8s_agent", "nod_ka2", 32*1024)
	k2.TenantID = "tnt_acme"
	k2.LastHeartbeatAt = pgtype.Timestamptz{Time: staleHB, Valid: true}
	k2.FirewallStatus = "unhealthy"
	k2.FirewallHealthy = false
	db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_k8s_agent"}] = []sqlc.TargetNode{k1, k2}

	kOK := sampleRealisticTargetNode(now, "tgt_k8s_api_ok", "nod_kapi1", 32*1024)
	kOK.TenantID = "tnt_acme"
	db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_k8s_api_ok"}] = []sqlc.TargetNode{kOK}

	kBad := sampleRealisticTargetNode(now, "tgt_k8s_api_bad", "nod_kapi2", 32*1024)
	kBad.TenantID = "tnt_acme"
	db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_k8s_api_bad"}] = []sqlc.TargetNode{kBad}

	p1 := sampleRealisticTargetNode(now, "tgt_pool_k8s", "nod_pool1", 32*1024)
	p1.TenantID = ids.PoolTenant
	p2 := sampleRealisticTargetNode(now, "tgt_pool_k8s", "nod_pool2", 32*1024)
	p2.TenantID = ids.PoolTenant
	p2.LastHeartbeatAt = pgtype.Timestamptz{Time: staleHB, Valid: true}
	db.nodesByTarget[targetBatchKey{ids.PoolTenant, "tgt_pool_k8s"}] = []sqlc.TargetNode{p1, p2}

	db.k8sByTarget[targetBatchKey{"tnt_acme", "tgt_k8s_api_ok"}] = sqlc.TargetK8sCredential{
		TenantID: "tnt_acme", TargetID: "tgt_k8s_api_ok", Healthy: true,
	}
	db.k8sByTarget[targetBatchKey{"tnt_acme", "tgt_k8s_api_bad"}] = sqlc.TargetK8sCredential{
		TenantID: "tnt_acme", TargetID: "tgt_k8s_api_bad", Healthy: false,
	}

	sbxCfg := sampleRealisticSandboxConfig(now, "tgt_sbx_builtin", 16*1024)
	sbxCfg.TenantID = "tnt_acme"
	db.sandboxByTarget[targetBatchKey{"tnt_acme", "tgt_sbx_builtin"}] = sbxCfg
	db.templatesByTarget[targetBatchKey{"tnt_acme", "tgt_sbx_builtin"}] = []sqlc.SandboxTemplate{
		{TargetID: "tgt_sbx_builtin", TenantID: "tnt_acme", Name: "base", Image: "img:1", CpuCount: 2, MemoryMb: 2048, Status: "ready", UpdatedAt: pgtype.Timestamptz{Time: now, Valid: true}},
	}
	db.runningByTarget[targetBatchKey{"tnt_acme", "tgt_sbx_builtin"}] = 3
	db.otherEntryByTarget[targetBatchKey{"tnt_acme", "tgt_sbx_builtin"}] = 1
	db.pendingByTarget[targetBatchKey{"tnt_acme", "tgt_sbx_builtin"}] = 2
	db.tenantAllowsRelay["tnt_acme"] = true

	db.assignmentsByTarget[targetBatchKey{"tnt_acme", "tgt_ssh"}] = []string{"prj_1", "prj_2"}
	db.assignmentsByTarget[targetBatchKey{"tnt_acme", "tgt_k8s_api_ok"}] = []string{"prj_1"}
	db.assignmentsByTarget[targetBatchKey{"tnt_acme", "tgt_sbx_builtin"}] = []string{"prj_1", "prj_2"}

	return db
}

func TestTargetListSummaryParityWithList(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	adminCtx := targetBatchCtx("usr_admin", false, "tnt_acme", authz.TenantAdmin)
	poolAdminCtx := targetBatchCtx("usr_root", true, ids.PoolTenant, "")
	memberCtx := targetBatchCtx("usr_mem", false, "tnt_acme", authz.Member)
	hiddenCtx := targetBatchCtx("usr_hidden", false, "tnt_acme", authz.Member)

	for _, mode := range []string{"batched", "fallback"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			db := buildTargetListSummaryFixture(now)
			var (
				st   Store
				base *targetListSummaryBaseStore
			)
			if mode == "batched" {
				bs := &targetListSummaryBatchedStore{targetListSummaryBaseStore: targetListSummaryBaseStore{db: db}}
				st, base = bs, &bs.targetListSummaryBaseStore
			} else {
				fs := &targetListSummaryFallbackStore{targetListSummaryBaseStore: targetListSummaryBaseStore{db: db, txPassNil: true}}
				st, base = fs, &fs.targetListSummaryBaseStore
			}
			svc := makeTargetBatchService(st, now)

			cases := []struct {
				name            string
				ctx             context.Context
				projectID       string
				wantNodeQueries int
				wantLen         int
				checkExtra      func(t *testing.T, full, summary []*TargetView)
			}{
				{
					name:            "admin unfiltered own plus pool",
					ctx:             adminCtx,
					projectID:       "",
					wantNodeQueries: 2,
					wantLen:         9,
					checkExtra: func(t *testing.T, full, summary []*TargetView) {
						t.Helper()
						byID := map[string]*TargetView{}
						fullByID := map[string]*TargetView{}
						for i := range summary {
							byID[summary[i].ID] = summary[i]
							fullByID[full[i].ID] = full[i]
						}
						if got := byID["tgt_docker"]; len(got.Nodes) != 4 || countReadyNodeInfos(got.Nodes) != 2 || got.Status != domain.TargetReady {
							t.Fatalf("tgt_docker summary = %+v", got)
						}
						if got := byID["tgt_docker_cordoned"]; len(got.Nodes) != 1 || countReadyNodeInfos(got.Nodes) != 1 || got.Status != domain.TargetNotReady {
							t.Fatalf("tgt_docker_cordoned summary = %+v", got)
						}
						if got := byID["tgt_ssh"]; len(got.Nodes) != 2 || countReadyNodeInfos(got.Nodes) != 1 || got.Status != domain.TargetReady || !slices.Equal(got.ProjectIDs, []string{"prj_1", "prj_2"}) {
							t.Fatalf("tgt_ssh summary = %+v", got)
						}
						if got := byID["tgt_k8s_agent"]; len(got.Nodes) != 2 || countReadyNodeInfos(got.Nodes) != 1 || got.Status != domain.TargetReady || len(got.Nodes[0].Cluster) != 0 || got.Nodes[0].Hostname != "" {
							t.Fatalf("tgt_k8s_agent summary must omit wide node fields: %+v", got)
						}
						if got := fullByID["tgt_k8s_agent"]; len(got.Nodes) != 2 || len(got.Nodes[0].Cluster) < 32*1024 || got.Nodes[0].Hostname == "" {
							t.Fatalf("TargetService.List must preserve full node fields: %+v", got.Nodes[0])
						}
						if got := byID["tgt_k8s_api_ok"]; len(got.Nodes) != 1 || countReadyNodeInfos(got.Nodes) != 1 || got.Status != domain.TargetReady {
							t.Fatalf("tgt_k8s_api_ok summary = %+v", got)
						}
						if got := byID["tgt_k8s_api_bad"]; len(got.Nodes) != 1 || countReadyNodeInfos(got.Nodes) != 1 || got.Status != domain.TargetNotReady {
							t.Fatalf("tgt_k8s_api_bad summary = %+v", got)
						}
						if got := byID["tgt_sbx_builtin"]; len(got.Nodes) != 0 || got.Status != domain.TargetReady || got.Sandbox == nil || got.Sandbox.RunningInstances != 3 {
							t.Fatalf("tgt_sbx_builtin summary = %+v", got)
						}
						if got := byID["tgt_sbx_missing"]; len(got.Nodes) != 0 || got.Status != domain.TargetNotReady || got.Sandbox != nil {
							t.Fatalf("tgt_sbx_missing summary = %+v", got)
						}
						if got := byID["tgt_pool_k8s"]; !got.Pool || got.Status != domain.TargetReady || len(got.Nodes) != 0 || len(got.Labels) != 0 {
							t.Fatalf("tgt_pool_k8s must remain redacted for non-pool tenant: %+v", got)
						}
					},
				},
				{
					name:            "pool tenant admin sees unredacted pool nodes",
					ctx:             poolAdminCtx,
					projectID:       "",
					wantNodeQueries: 1,
					wantLen:         1,
					checkExtra: func(t *testing.T, _, summary []*TargetView) {
						t.Helper()
						got := summary[0]
						if !got.Pool || got.Status != domain.TargetReady || len(got.Nodes) != 2 || countReadyNodeInfos(got.Nodes) != 1 || got.Labels["tier"] != "shared" {
							t.Fatalf("pool tenant admin summary = %+v", got)
						}
					},
				},
				{
					name:            "admin project filter",
					ctx:             adminCtx,
					projectID:       "prj_1",
					wantNodeQueries: 2,
					wantLen:         9,
					checkExtra: func(t *testing.T, _, summary []*TargetView) {
						t.Helper()
						for _, v := range summary {
							if v.ID == "tgt_ssh" && !slices.Equal(v.ProjectIDs, []string{"prj_1", "prj_2"}) {
								t.Fatalf("admin project filter should keep all project IDs, got %v", v.ProjectIDs)
							}
						}
					},
				},
				{
					name:            "member project filter",
					ctx:             memberCtx,
					projectID:       "prj_1",
					wantNodeQueries: 2,
					wantLen:         9,
					checkExtra: func(t *testing.T, _, summary []*TargetView) {
						t.Helper()
						for _, v := range summary {
							if v.ID == "tgt_ssh" && !slices.Equal(v.ProjectIDs, []string{"prj_1"}) {
								t.Fatalf("member project filter must redact unassigned projects, got %v", v.ProjectIDs)
							}
							if v.ID == "tgt_pool_k8s" && (len(v.Nodes) != 0 || len(v.Labels) != 0) {
								t.Fatalf("member pool target must be redacted: %+v", v)
							}
						}
					},
				},
				{
					name:            "member unfiltered",
					ctx:             memberCtx,
					projectID:       "",
					wantNodeQueries: 2,
					wantLen:         9,
					checkExtra: func(t *testing.T, _, summary []*TargetView) {
						t.Helper()
						for _, v := range summary {
							if v.ID == "tgt_sbx_builtin" && !slices.Equal(v.ProjectIDs, []string{"prj_1"}) {
								t.Fatalf("member unfiltered must redact unassigned projects, got %v", v.ProjectIDs)
							}
						}
					},
				},
			}

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					base.resetCounters()
					fullViews, err := svc.List(tc.ctx, tc.projectID)
					if err != nil {
						t.Fatalf("List: %v", err)
					}
					fullRTTs := base.rtts.Load()
					fullBytes := db.nodeBytesScanned.Load()
					if db.countQuery("ListTargetNodesByTargets") != tc.wantNodeQueries {
						t.Fatalf("List queried ListTargetNodesByTargets %d times, want %d", db.countQuery("ListTargetNodesByTargets"), tc.wantNodeQueries)
					}
					if db.countQuery("ListTargetNodeStatusSummariesByTargets") != 0 {
						t.Fatalf("List must not query ListTargetNodeStatusSummariesByTargets, got %d", db.countQuery("ListTargetNodeStatusSummariesByTargets"))
					}

					base.resetCounters()
					summaryViews, err := svc.ListSummary(tc.ctx, tc.projectID)
					if err != nil {
						t.Fatalf("ListSummary: %v", err)
					}
					summaryRTTs := base.rtts.Load()
					summaryBytes := db.nodeBytesScanned.Load()
					if db.countQuery("ListTargetNodeStatusSummariesByTargets") != tc.wantNodeQueries {
						t.Fatalf("ListSummary queried ListTargetNodeStatusSummariesByTargets %d times, want %d", db.countQuery("ListTargetNodeStatusSummariesByTargets"), tc.wantNodeQueries)
					}
					if db.countQuery("ListTargetNodesByTargets") != 0 {
						t.Fatalf("ListSummary must not query ListTargetNodesByTargets, got %d", db.countQuery("ListTargetNodesByTargets"))
					}
					if summaryRTTs != fullRTTs {
						t.Fatalf("RTT mismatch: summary=%d full=%d", summaryRTTs, fullRTTs)
					}
					if summaryBytes >= fullBytes {
						t.Fatalf("expected narrow scan bytes (%d) < full scan bytes (%d)", summaryBytes, fullBytes)
					}
					if len(summaryViews) != tc.wantLen || len(fullViews) != tc.wantLen {
						t.Fatalf("len(summary)=%d len(full)=%d, want %d", len(summaryViews), len(fullViews), tc.wantLen)
					}
					for i := range fullViews {
						want := projectTargetViewToNodeSummary(fullViews[i])
						if !reflect.DeepEqual(summaryViews[i], want) {
							t.Fatalf("target[%d] (%s) diverged:\ngot =%+v\nwant=%+v", i, fullViews[i].ID, summaryViews[i], want)
						}
					}
					if tc.checkExtra != nil {
						tc.checkExtra(t, fullViews, summaryViews)
					}
				})
			}

			t.Run("member hidden by security policy executes 0 node queries", func(t *testing.T) {
				db.securityPolicy["tnt_acme"] = []byte(`{"targets_require_project_membership":true}`)
				defer func() { db.securityPolicy["tnt_acme"] = []byte(`{}`) }()

				base.resetCounters()
				fullViews, err := svc.List(hiddenCtx, "")
				if err != nil {
					t.Fatalf("List(hidden): %v", err)
				}
				base.resetCounters()
				summaryViews, err := svc.ListSummary(hiddenCtx, "")
				if err != nil {
					t.Fatalf("ListSummary(hidden): %v", err)
				}
				if !reflect.DeepEqual(summaryViews, fullViews) || len(summaryViews) != 0 {
					t.Fatalf("hidden mismatch: summary=%+v full=%+v", summaryViews, fullViews)
				}
				if db.countQuery("ListTargetNodesByTargets") != 0 || db.countQuery("ListTargetNodeStatusSummariesByTargets") != 0 {
					t.Fatalf("hidden member must execute 0 node queries, got %v", db.queryNames)
				}
			})

			t.Run("empty tenant skips node queries in 1 RTT", func(t *testing.T) {
				emptyDB := newTargetListSummaryDB()
				emptyStore := &targetListSummaryBatchedStore{targetListSummaryBaseStore: targetListSummaryBaseStore{db: emptyDB}}
				emptySvc := makeTargetBatchService(emptyStore, now)

				gotFull, err := emptySvc.List(adminCtx, "")
				if err != nil {
					t.Fatalf("List(empty): %v", err)
				}
				emptyStore.resetCounters()
				gotSummary, err := emptySvc.ListSummary(adminCtx, "")
				if err != nil {
					t.Fatalf("ListSummary(empty): %v", err)
				}
				if !reflect.DeepEqual(gotSummary, gotFull) || gotSummary == nil || len(gotSummary) != 0 {
					t.Fatalf("empty mismatch: summary=%#v full=%#v", gotSummary, gotFull)
				}
				if emptyStore.rtts.Load() != 1 || emptyDB.countQuery("ListTargetNodeStatusSummariesByTargets") != 0 || emptyDB.countQuery("ListTargetNodesByTargets") != 0 {
					t.Fatalf("empty tenant rtts=%d queries=%v", emptyStore.rtts.Load(), emptyDB.queryNames)
				}
			})
		})
	}
}

func BenchmarkTargetListFullVsSummary(b *testing.B) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	adminCtx := targetBatchCtx("usr_admin", false, "tnt_acme", authz.TenantAdmin)
	staleHB := now.Add(-10 * time.Minute)

	db := newTargetListSummaryDB()
	db.wireClone = true
	db.skipQueryLog = true

	const (
		k8sTargets      = 10
		nodesPerK8s     = 20
		dockerTargets   = 2
		nodesPerDocker  = 5
		poolNodes       = 10
		clusterJSONSize = 32 * 1024
	)

	var ownFullNodes []sqlc.TargetNode
	var ownSummaryNodes []sqlc.ListTargetNodeStatusSummariesByTargetsRow
	wantReady := 0

	appendNode := func(dstFull *[]sqlc.TargetNode, dstSummary *[]sqlc.ListTargetNodeStatusSummariesByTargetsRow, n sqlc.TargetNode, countReady bool) {
		*dstFull = append(*dstFull, n)
		*dstSummary = append(*dstSummary, sqlc.ListTargetNodeStatusSummariesByTargetsRow{
			TargetID:        n.TargetID,
			LastHeartbeatAt: n.LastHeartbeatAt,
			Cordoned:        n.Cordoned,
			FirewallStatus:  n.FirewallStatus,
		})
		if countReady && domain.NodeStatus(timePtr(n.LastHeartbeatAt), now) == domain.NodeReady {
			wantReady++
		}
	}

	for i := range k8sTargets {
		tid := fmt.Sprintf("tgt_k8s_%02d", i)
		db.targetsByTenant["tnt_acme"] = append(db.targetsByTenant["tnt_acme"],
			makeTestExecutionTarget("tnt_acme", tid, tid, "kubernetes", AccessModeAgent, "tenant", nil, now.Add(time.Duration(i)*time.Second)),
		)
		for j := range nodesPerK8s {
			n := sampleRealisticTargetNode(now, tid, fmt.Sprintf("nod_k%02d_%02d", i, j), clusterJSONSize)
			n.TenantID = "tnt_acme"
			if j%5 == 0 {
				n.LastHeartbeatAt = pgtype.Timestamptz{Time: staleHB, Valid: true}
			}
			appendNode(&ownFullNodes, &ownSummaryNodes, n, true)
		}
	}

	for i := range dockerTargets {
		tid := fmt.Sprintf("tgt_docker_%02d", i)
		db.targetsByTenant["tnt_acme"] = append(db.targetsByTenant["tnt_acme"],
			makeTestExecutionTarget("tnt_acme", tid, tid, "docker", AccessModeAgent, "tenant", nil, now.Add(time.Duration(k8sTargets+i)*time.Second)),
		)
		for j := range nodesPerDocker {
			n := sampleRealisticTargetNode(now, tid, fmt.Sprintf("nod_d%02d_%02d", i, j), 0)
			n.TenantID = "tnt_acme"
			n.Cluster = []byte(`{}`)
			appendNode(&ownFullNodes, &ownSummaryNodes, n, true)
		}
	}

	sshID := "tgt_ssh_01"
	db.targetsByTenant["tnt_acme"] = append(db.targetsByTenant["tnt_acme"],
		makeTestExecutionTarget("tnt_acme", sshID, sshID, "ssh", AccessModeAgent, "tenant", nil, now.Add(time.Minute)),
	)
	for j := range 2 {
		n := sampleRealisticTargetNode(now, sshID, fmt.Sprintf("nod_s_%02d", j), 0)
		n.TenantID = "tnt_acme"
		n.Cluster = []byte(`{}`)
		appendNode(&ownFullNodes, &ownSummaryNodes, n, true)
	}

	sbxID := "tgt_sbx_01"
	db.targetsByTenant["tnt_acme"] = append(db.targetsByTenant["tnt_acme"],
		makeTestExecutionTarget("tnt_acme", sbxID, sbxID, "sandbox", AccessModeAgent, "tenant", nil, now.Add(2*time.Minute)),
	)
	sbxCfg := sampleRealisticSandboxConfig(now, sbxID, 0)
	sbxCfg.TenantID = "tnt_acme"
	db.sandboxByTarget[targetBatchKey{"tnt_acme", sbxID}] = sbxCfg
	db.tenantAllowsRelay["tnt_acme"] = true

	poolID := "tgt_pool_01"
	db.grantedPoolByTenant["tnt_acme"] = []sqlc.ExecutionTarget{
		makeTestExecutionTarget(ids.PoolTenant, poolID, poolID, "kubernetes", AccessModeAgent, "tenant", []byte(`{"tier":"shared"}`), now.Add(3*time.Minute)),
	}
	var poolFullNodes []sqlc.TargetNode
	var poolSummaryNodes []sqlc.ListTargetNodeStatusSummariesByTargetsRow
	for j := range poolNodes {
		n := sampleRealisticTargetNode(now, poolID, fmt.Sprintf("nod_p_%02d", j), clusterJSONSize)
		n.TenantID = ids.PoolTenant
		appendNode(&poolFullNodes, &poolSummaryNodes, n, false)
	}

	db.fullNodeRowsByTenant = map[string][]sqlc.TargetNode{
		"tnt_acme":     ownFullNodes,
		ids.PoolTenant: poolFullNodes,
	}
	db.summaryNodeRowsByTenant = map[string][]sqlc.ListTargetNodeStatusSummariesByTargetsRow{
		"tnt_acme":     ownSummaryNodes,
		ids.PoolTenant: poolSummaryNodes,
	}

	wantTargets := len(db.targetsByTenant["tnt_acme"]) + len(db.grantedPoolByTenant["tnt_acme"])
	totalNodes := len(ownFullNodes) + len(poolFullNodes)
	wideCols := reflect.TypeOf(sqlc.TargetNode{}).NumField()
	narrowCols := reflect.TypeOf(sqlc.ListTargetNodeStatusSummariesByTargetsRow{}).NumField()

	st := &targetListSummaryBatchedStore{targetListSummaryBaseStore: targetListSummaryBaseStore{db: db}}
	svc := makeTargetBatchService(st, now)

	b.Run("Full_List_34cols_222nodes", func(b *testing.B) {
		db.nodeBytesScanned.Store(0)
		db.nodeRowsScanned.Store(0)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			views, err := svc.List(adminCtx, "")
			if err != nil {
				b.Fatalf("List: %v", err)
			}
			if len(views) != wantTargets {
				b.Fatalf("got %d targets, want %d", len(views), wantTargets)
			}
			ready := 0
			for _, v := range views {
				ready += countReadyNodeInfos(v.Nodes)
			}
			if ready != wantReady {
				b.Fatalf("got %d ready nodes, want %d", ready, wantReady)
			}
		}
		b.StopTimer()
		bytesPerOp := float64(db.nodeBytesScanned.Load()) / float64(b.N)
		b.ReportMetric(float64(wideCols), "cols/node_row")
		b.ReportMetric(bytesPerOp, "wire_bytes/op")
		b.ReportMetric(bytesPerOp/float64(totalNodes), "wire_bytes/node_row")
	})

	b.Run("Summary_ListSummary_4cols_222nodes", func(b *testing.B) {
		db.nodeBytesScanned.Store(0)
		db.nodeRowsScanned.Store(0)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			views, err := svc.ListSummary(adminCtx, "")
			if err != nil {
				b.Fatalf("ListSummary: %v", err)
			}
			if len(views) != wantTargets {
				b.Fatalf("got %d targets, want %d", len(views), wantTargets)
			}
			ready := 0
			for _, v := range views {
				ready += countReadyNodeInfos(v.Nodes)
			}
			if ready != wantReady {
				b.Fatalf("got %d ready nodes, want %d", ready, wantReady)
			}
		}
		b.StopTimer()
		bytesPerOp := float64(db.nodeBytesScanned.Load()) / float64(b.N)
		b.ReportMetric(float64(narrowCols), "cols/node_row")
		b.ReportMetric(bytesPerOp, "wire_bytes/op")
		b.ReportMetric(bytesPerOp/float64(totalNodes), "wire_bytes/node_row")
	})
}
