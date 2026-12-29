package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type t3PolicyBenchDB struct {
	platformPolicy      []byte
	platformProvider    []byte
	packageSettings     []byte
	tenantPolicies      map[string][]byte
	tenantSecPolicies   map[string][]byte
	tenantPkgPolicies   map[string][]byte
	policyTenants       []string
	instancesByTenant   map[string][]sqlc.AgentInstance
	runtimeVersions     map[string]sqlc.RuntimeVersion
	variantsByRV        map[string][]sqlc.RuntimeVersionVariant
	overrides           []sqlc.RuntimeCliOverride
	agents              []sqlc.AgentDefinition
	agentVersions       []sqlc.AgentVersion
	tenantAgents        map[string][]sqlc.TenantAgent
	tenantProviders     map[string][]sqlc.TenantProvider
	poolTargetIDs       []string
	nodesByID           map[string]sqlc.ListNodeArchAndClusterByIDsRow
	targetTypeByID      map[string]string
	targetNodesByTarget map[string][]sqlc.ListTargetNodesArchAndClusterByTargetsRow
	customImagesByID    map[string]sqlc.CustomImage
	ensureBuildsByID    map[string]sqlc.CustomImageBuild
	verifyingBuildOwner map[string]string
	retainedBases       map[string][]sqlc.ListRetainedSandboxBasesRow
	mcpsByTenant        map[string][]sqlc.McpServer
	mcpAssignsByTenant  map[string][]sqlc.CapabilityAssignment
	mcpOverridesByInst  map[string][]sqlc.InstanceCapability
	legacyProviders     map[string][]sqlc.ListModelProvidersWithKeysRow
	gwRoutesByTenant    map[string][]sqlc.ListInstanceModelRoutesRow
	gwProvidersByTenant map[string][]sqlc.ListModelRouteProvidersRow
	gwCatalogByTenant   map[string][]sqlc.ListModelRouteCatalogEntriesRow
	gwAccountsByTenant  map[string][]sqlc.ListModelRouteAccountsRow
	projGWDefaults      map[string][]byte
	ephemeralLeases     map[string]sqlc.EphemeralInstanceLease
	evalTrials          map[string]sqlc.EvalTrial
	readyArtifacts      []sqlc.AgentArtifact

	ensureBuildQueries atomic.Int64
	batchMarkCalls     atomic.Int64
	batchClearCalls    atomic.Int64
	advanceGenCalls    atomic.Int64
}

func newT3PolicyBenchDB() *t3PolicyBenchDB {
	return &t3PolicyBenchDB{
		platformPolicy:      []byte(`{}`),
		platformProvider:    []byte(`{}`),
		packageSettings:     []byte(`{}`),
		tenantPolicies:      map[string][]byte{},
		tenantSecPolicies:   map[string][]byte{},
		tenantPkgPolicies:   map[string][]byte{},
		instancesByTenant:   map[string][]sqlc.AgentInstance{},
		runtimeVersions:     map[string]sqlc.RuntimeVersion{},
		variantsByRV:        map[string][]sqlc.RuntimeVersionVariant{},
		tenantAgents:        map[string][]sqlc.TenantAgent{},
		tenantProviders:     map[string][]sqlc.TenantProvider{},
		nodesByID:           map[string]sqlc.ListNodeArchAndClusterByIDsRow{},
		targetTypeByID:      map[string]string{},
		targetNodesByTarget: map[string][]sqlc.ListTargetNodesArchAndClusterByTargetsRow{},
		customImagesByID:    map[string]sqlc.CustomImage{},
		ensureBuildsByID:    map[string]sqlc.CustomImageBuild{},
		verifyingBuildOwner: map[string]string{},
		retainedBases:       map[string][]sqlc.ListRetainedSandboxBasesRow{},
		mcpsByTenant:        map[string][]sqlc.McpServer{},
		mcpAssignsByTenant:  map[string][]sqlc.CapabilityAssignment{},
		mcpOverridesByInst:  map[string][]sqlc.InstanceCapability{},
		legacyProviders:     map[string][]sqlc.ListModelProvidersWithKeysRow{},
		gwRoutesByTenant:    map[string][]sqlc.ListInstanceModelRoutesRow{},
		gwProvidersByTenant: map[string][]sqlc.ListModelRouteProvidersRow{},
		gwCatalogByTenant:   map[string][]sqlc.ListModelRouteCatalogEntriesRow{},
		gwAccountsByTenant:  map[string][]sqlc.ListModelRouteAccountsRow{},
		projGWDefaults:      map[string][]byte{},
		ephemeralLeases:     map[string]sqlc.EphemeralInstanceLease{},
		evalTrials:          map[string]sqlc.EvalTrial{},
	}
}

func (d *t3PolicyBenchDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(query, "-- name: AdvanceTenantPolicyGeneration"):
		d.advanceGenCalls.Add(1)
	case strings.Contains(query, "-- name: BatchMarkInstancePolicyRestartRequired"):
		d.batchMarkCalls.Add(1)
	case strings.Contains(query, "-- name: BatchSetInstanceManagedPolicyStateClearRestart"):
		d.batchClearCalls.Add(1)
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (d *t3PolicyBenchDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: ListPolicyTenantIDs"):
		return &t3StringRows{vals: d.policyTenants}, nil
	case strings.Contains(query, "-- name: ListRunningInstancesForSync"):
		tid, _ := args[0].(string)
		return &t3StructRows[sqlc.AgentInstance]{rows: d.instancesByTenant[tid]}, nil
	case strings.Contains(query, "-- name: ListRuntimeCLIOverrides"):
		return &t3StructRows[sqlc.RuntimeCliOverride]{rows: d.overrides}, nil
	case strings.Contains(query, "-- name: ListAgentDefinitions"):
		return &t3StructRows[sqlc.AgentDefinition]{rows: d.agents}, nil
	case strings.Contains(query, "-- name: ListAllAgentVersions"):
		return &t3StructRows[sqlc.AgentVersion]{rows: d.agentVersions}, nil
	case strings.Contains(query, "-- name: ListAgentVersions"):
		aid, _ := args[0].(string)
		var out []sqlc.AgentVersion
		for _, v := range d.agentVersions {
			if v.AgentID == aid {
				out = append(out, v)
			}
		}
		return &t3StructRows[sqlc.AgentVersion]{rows: out}, nil
	case strings.Contains(query, "-- name: ListPoolTargetIDs"):
		return &t3StringRows{vals: d.poolTargetIDs}, nil
	case strings.Contains(query, "-- name: ListTenantProviders"):
		tid, _ := args[0].(string)
		return &t3StructRows[sqlc.TenantProvider]{rows: d.tenantProviders[tid]}, nil
	case strings.Contains(query, "-- name: ListTenantAgents"):
		tid, _ := args[0].(string)
		return &t3StructRows[sqlc.TenantAgent]{rows: d.tenantAgents[tid]}, nil
	case strings.Contains(query, "-- name: ListRuntimeVersionsByIDs"):
		ids, _ := args[0].([]string)
		out := make([]sqlc.RuntimeVersion, 0, len(ids))
		for _, id := range ids {
			if rv, ok := d.runtimeVersions[id]; ok {
				out = append(out, rv)
			}
		}
		return &t3StructRows[sqlc.RuntimeVersion]{rows: out}, nil
	case strings.Contains(query, "-- name: ListRuntimeVersionVariantsByIDs"):
		ids, _ := args[0].([]string)
		var out []sqlc.RuntimeVersionVariant
		for _, id := range ids {
			out = append(out, d.variantsByRV[id]...)
		}
		return &t3StructRows[sqlc.RuntimeVersionVariant]{rows: out}, nil
	case strings.Contains(query, "-- name: ListRuntimeVersionVariants"):
		rvID, _ := args[0].(string)
		return &t3StructRows[sqlc.RuntimeVersionVariant]{rows: d.variantsByRV[rvID]}, nil
	case strings.Contains(query, "-- name: ListNodeArchAndClusterByIDs"):
		ids, _ := args[1].([]string)
		out := make([]sqlc.ListNodeArchAndClusterByIDsRow, 0, len(ids))
		for _, id := range ids {
			if n, ok := d.nodesByID[id]; ok {
				out = append(out, n)
			}
		}
		return &t3StructRows[sqlc.ListNodeArchAndClusterByIDsRow]{rows: out}, nil
	case strings.Contains(query, "-- name: ListTargetTypesByIDs"):
		ids, _ := args[1].([]string)
		out := make([]sqlc.ListTargetTypesByIDsRow, 0, len(ids))
		for _, id := range ids {
			if tt, ok := d.targetTypeByID[id]; ok {
				out = append(out, sqlc.ListTargetTypesByIDsRow{ID: id, Type: tt})
			}
		}
		return &t3StructRows[sqlc.ListTargetTypesByIDsRow]{rows: out}, nil
	case strings.Contains(query, "-- name: ListTargetNodesArchAndClusterByTargets"):
		ids, _ := args[1].([]string)
		var out []sqlc.ListTargetNodesArchAndClusterByTargetsRow
		for _, id := range ids {
			out = append(out, d.targetNodesByTarget[id]...)
		}
		return &t3StructRows[sqlc.ListTargetNodesArchAndClusterByTargetsRow]{rows: out}, nil
	case strings.Contains(query, "-- name: ListTargetNodesArchAndCluster"):
		targetID, _ := args[1].(string)
		src := d.targetNodesByTarget[targetID]
		out := make([]sqlc.ListTargetNodesArchAndClusterRow, 0, len(src))
		for _, r := range src {
			out = append(out, sqlc.ListTargetNodesArchAndClusterRow{Arch: r.Arch, Cluster: r.Cluster})
		}
		return &t3StructRows[sqlc.ListTargetNodesArchAndClusterRow]{rows: out}, nil
	case strings.Contains(query, "-- name: ListCustomImagesByIDs"):
		ids, _ := args[1].([]string)
		out := make([]sqlc.CustomImage, 0, len(ids))
		for _, id := range ids {
			if img, ok := d.customImagesByID[id]; ok {
				out = append(out, img)
			}
		}
		return &t3StructRows[sqlc.CustomImage]{rows: out}, nil
	case strings.Contains(query, "-- name: ListRetainedSandboxBases"):
		rvID, _ := args[1].(string)
		imageRef, _ := args[2].(string)
		projectID, _ := args[3].(string)
		key := projectID + "\x00" + rvID + "\x00" + imageRef
		return &t3StructRows[sqlc.ListRetainedSandboxBasesRow]{rows: d.retainedBases[key]}, nil
	case strings.Contains(query, "-- name: ListMcpServers"):
		tid, _ := args[0].(string)
		return &t3StructRows[sqlc.McpServer]{rows: d.mcpsByTenant[tid]}, nil
	case strings.Contains(query, "-- name: ListMCPCapabilityAssignmentsByTenant"):
		tid, _ := args[0].(string)
		return &t3StructRows[sqlc.CapabilityAssignment]{rows: d.mcpAssignsByTenant[tid]}, nil
	case strings.Contains(query, "-- name: ListMCPCapabilityAssignments"):
		tid, _ := args[0].(string)
		pid, _ := args[1].(string)
		var out []sqlc.CapabilityAssignment
		for _, a := range d.mcpAssignsByTenant[tid] {
			if a.ProjectID == "" || a.ProjectID == pid {
				out = append(out, a)
			}
		}
		return &t3StructRows[sqlc.CapabilityAssignment]{rows: out}, nil
	case strings.Contains(query, "-- name: ListInstanceMCPCapabilityOverridesByInstances"):
		ids, _ := args[1].([]string)
		var out []sqlc.InstanceCapability
		for _, id := range ids {
			out = append(out, d.mcpOverridesByInst[id]...)
		}
		return &t3StructRows[sqlc.InstanceCapability]{rows: out}, nil
	case strings.Contains(query, "-- name: ListInstanceMCPCapabilityOverrides"):
		instID, _ := args[1].(string)
		return &t3StructRows[sqlc.InstanceCapability]{rows: d.mcpOverridesByInst[instID]}, nil
	case strings.Contains(query, "-- name: ListModelProvidersWithKeys"):
		tid, _ := args[0].(string)
		return &t3StructRows[sqlc.ListModelProvidersWithKeysRow]{rows: d.legacyProviders[tid]}, nil
	case strings.Contains(query, "-- name: ListInstanceModelRoutes"):
		tid, _ := args[0].(string)
		return &t3StructRows[sqlc.ListInstanceModelRoutesRow]{rows: d.gwRoutesByTenant[tid]}, nil
	case strings.Contains(query, "-- name: ListModelRouteProviders"):
		tid, _ := args[0].(string)
		return &t3StructRows[sqlc.ListModelRouteProvidersRow]{rows: d.gwProvidersByTenant[tid]}, nil
	case strings.Contains(query, "-- name: ListModelRouteCatalogEntries"):
		tid, _ := args[0].(string)
		return &t3StructRows[sqlc.ListModelRouteCatalogEntriesRow]{rows: d.gwCatalogByTenant[tid]}, nil
	case strings.Contains(query, "-- name: ListModelRouteAccounts"):
		tid, _ := args[0].(string)
		return &t3StructRows[sqlc.ListModelRouteAccountsRow]{rows: d.gwAccountsByTenant[tid]}, nil
	case strings.Contains(query, "-- name: ListProjectModelGatewayDefaultsByIDs"):
		ids, _ := args[1].([]string)
		out := make([]sqlc.ListProjectModelGatewayDefaultsByIDsRow, 0, len(ids))
		for _, id := range ids {
			if raw, ok := d.projGWDefaults[id]; ok {
				out = append(out, sqlc.ListProjectModelGatewayDefaultsByIDsRow{ID: id, ModelGatewayDefaults: raw})
			}
		}
		return &t3StructRows[sqlc.ListProjectModelGatewayDefaultsByIDsRow]{rows: out}, nil
	case strings.Contains(query, "-- name: ListEphemeralLeasesByInstances"):
		ids, _ := args[1].([]string)
		var out []sqlc.ListEphemeralLeasesByInstancesRow
		for _, id := range ids {
			if l, ok := d.ephemeralLeases[id]; ok {
				out = append(out, sqlc.ListEphemeralLeasesByInstancesRow{
					InstanceID: l.InstanceID, OwnerKind: l.OwnerKind, OwnerRefID: l.OwnerRefID,
				})
			}
		}
		return &t3StructRows[sqlc.ListEphemeralLeasesByInstancesRow]{rows: out}, nil
	case strings.Contains(query, "-- name: ListEvalTrialsByIDs"):
		ids, _ := args[1].([]string)
		var out []sqlc.ListEvalTrialsByIDsRow
		for _, id := range ids {
			if t, ok := d.evalTrials[id]; ok {
				out = append(out, sqlc.ListEvalTrialsByIDsRow{
					ID: t.ID, RouteGroupID: t.RouteGroupID, RequestedModel: t.RequestedModel,
				})
			}
		}
		return &t3StructRows[sqlc.ListEvalTrialsByIDsRow]{rows: out}, nil
	case strings.Contains(query, "-- name: ListReadyAgentArtifacts"):
		ids, _ := args[0].([]string)
		var out []sqlc.AgentArtifact
		for _, a := range d.readyArtifacts {
			if slices.Contains(ids, a.AgentVersionID) {
				out = append(out, a)
			}
		}
		return &t3StructRows[sqlc.AgentArtifact]{rows: out}, nil
	default:
		return &secretEmptyRows{}, nil
	}
}

func (d *t3PolicyBenchDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: LockPlatformT3Policy"), strings.Contains(query, "-- name: GetPlatformT3Policy"):
		return t3BytesRow{b: d.platformPolicy}
	case strings.Contains(query, "-- name: UpdatePlatformT3Policy"):
		if len(args) > 0 {
			if b, ok := args[0].([]byte); ok {
				d.platformPolicy = append([]byte(nil), b...)
			}
		}
		return t3BytesRow{b: d.platformPolicy}
	case strings.Contains(query, "-- name: GetPlatformProviderPolicy"):
		return t3BytesRow{b: d.platformProvider}
	case strings.Contains(query, "-- name: GetAgentPackageSettings"):
		return t3BytesRow{b: d.packageSettings}
	case strings.Contains(query, "-- name: GetTenantAgentPackagePolicy"):
		tid, _ := args[0].(string)
		if b, ok := d.tenantPkgPolicies[tid]; ok {
			return t3BytesRow{b: b}
		}
		return t3BytesRow{b: []byte(`{}`)}
	case strings.Contains(query, "-- name: LockTenantT3Policy"), strings.Contains(query, "-- name: GetTenantT3Policy"):
		tid, _ := args[0].(string)
		b, ok := d.tenantPolicies[tid]
		if !ok {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3BytesRow{b: b}
	case strings.Contains(query, "-- name: GetTenantSecurityPolicy"):
		tid, _ := args[0].(string)
		if b, ok := d.tenantSecPolicies[tid]; ok {
			return t3BytesRow{b: b}
		}
		return t3BytesRow{b: []byte(`{}`)}
	case strings.Contains(query, "-- name: GetRuntimeVersionByID"):
		id, _ := args[0].(string)
		rv, ok := d.runtimeVersions[id]
		if !ok {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3StructRow[sqlc.RuntimeVersion]{val: rv}
	case strings.Contains(query, "-- name: InstanceOnPool"):
		instID, _ := args[1].(string)
		for _, rows := range d.instancesByTenant {
			for _, inst := range rows {
				if inst.ID == instID {
					return t3BoolRow{val: inst.TargetID.Valid && slices.Contains(d.poolTargetIDs, inst.TargetID.String)}
				}
			}
		}
		return t3BoolRow{val: false}
	case strings.Contains(query, "-- name: GetNodeArchAndCluster"):
		id, _ := args[1].(string)
		n, ok := d.nodesByID[id]
		if !ok {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3StructRow[sqlc.GetNodeArchAndClusterRow]{val: sqlc.GetNodeArchAndClusterRow{Arch: n.Arch, Cluster: n.Cluster}}
	case strings.Contains(query, "-- name: GetTargetType"):
		id, _ := args[1].(string)
		tt, ok := d.targetTypeByID[id]
		if !ok {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3StringRow{val: tt}
	case strings.Contains(query, "-- name: GetCustomImage"):
		id, _ := args[1].(string)
		img, ok := d.customImagesByID[id]
		if !ok {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3StructRow[sqlc.CustomImage]{val: img}
	case strings.Contains(query, "-- name: GetEnsureImageBuild"):
		d.ensureBuildQueries.Add(1)
		tenantID, _ := args[0].(string)
		buildID, _ := args[1].(string)
		customImgID, _ := args[2].(string)
		rvID, _ := args[3].(string)
		imageRef, _ := args[4].(string)
		instID, _ := args[5].(string)
		b, ok := d.ensureBuildsByID[buildID]
		if !ok || b.TenantID != tenantID || b.CustomImageID != customImgID || b.RuntimeVersionID != rvID || b.ImageRef != imageRef {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		if b.Status == domain.BuildVerifying {
			if d.verifyingBuildOwner[buildID] != instID {
				return secretSingleRow{err: pgx.ErrNoRows}
			}
		} else if b.Status != "" && b.Status != domain.BuildSucceeded {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3StructRow[sqlc.CustomImageBuild]{val: b}
	case strings.Contains(query, "-- name: GetProjectModelGatewayDefaults"):
		id, _ := args[1].(string)
		raw, ok := d.projGWDefaults[id]
		if !ok {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3BytesRow{b: raw}
	case strings.Contains(query, "-- name: GetEphemeralLeaseByInstance"):
		instID, _ := args[1].(string)
		l, ok := d.ephemeralLeases[instID]
		if !ok {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3StructRow[sqlc.EphemeralInstanceLease]{val: l}
	case strings.Contains(query, "-- name: GetEvalTrial"):
		trialID, _ := args[1].(string)
		tr, ok := d.evalTrials[trialID]
		if !ok {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3StructRow[sqlc.EvalTrial]{val: tr}
	default:
		return secretSingleRow{err: pgx.ErrNoRows}
	}
}

type t3StringRow struct{ val string }

func (r t3StringRow) Scan(dest ...any) error {
	*dest[0].(*string) = r.val
	return nil
}

type t3PolicyBenchStore struct{ db *t3PolicyBenchDB }

func (s *t3PolicyBenchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *t3PolicyBenchStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *t3PolicyBenchStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *t3PolicyBenchStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

type t3PolicyBenchOpts struct {
	numInstances     int
	numProjects      int
	numMCPs          int
	versionsPerAgent int
	uniqueOverrides  bool
	customBuilds     int
	numTenants       int
}

func buildT3PolicyBenchFixture(tb testing.TB, opts t3PolicyBenchOpts) (*t3PolicyBenchDB, *T3PolicyService, domain.EffectiveT3Policy, domain.EffectiveT3Policy) {
	tb.Helper()
	if opts.numProjects <= 0 {
		opts.numProjects = 5
	}
	if opts.numMCPs <= 0 {
		opts.numMCPs = 25
	}
	if opts.versionsPerAgent <= 0 {
		opts.versionsPerAgent = 30
	}
	if opts.numTenants <= 0 {
		opts.numTenants = 1
	}

	db := newT3PolicyBenchDB()
	baseImage := "registry.example.com/opengent/runtime@sha256:" + strings.Repeat("1", 64)
	rv := sqlc.RuntimeVersion{
		ID:                 "rv_1",
		Version:            "1.5.0",
		ImageRef:           baseImage,
		Status:             domain.RuntimePublished,
		Features:           []string{domain.RuntimeFeatureProviderHotReload, domain.RuntimeFeatureAgentPackages},
		InstalledClis:      []byte(`{"codex":"1.10.0","claude-code":"2.10.0"}`),
		InstalledClisKnown: true,
		AgentConstraints:   []byte(`{"codex":">=1.0.0 <2.0.0","claude-code":">=2.0.0 <3.0.0"}`),
	}
	db.runtimeVersions[rv.ID] = rv
	db.packageSettings = []byte(`{"cli_source":"managed"}`)

	codexDef := sqlc.AgentDefinition{ID: "agt_codex", Key: "codex", Kind: domain.AgentKindBuiltin}
	claudeDef := sqlc.AgentDefinition{ID: "agt_claude", Key: "claude-code", Kind: domain.AgentKindBuiltin}
	db.agents = []sqlc.AgentDefinition{codexDef, claudeDef}

	integrity := "sha512-" + strings.Repeat("A", 86) + "=="
	for i := 0; i < opts.versionsPerAgent; i++ {
		codexVer := fmt.Sprintf("1.%d.0", i)
		codexPkg, err := json.Marshal(domain.AgentPackages{
			NPM:       "@openai/codex@" + codexVer,
			Integrity: integrity,
		})
		if err != nil {
			tb.Fatal(err)
		}
		db.agentVersions = append(db.agentVersions, sqlc.AgentVersion{
			ID:                fmt.Sprintf("ver_codex_%02d", i),
			AgentID:           codexDef.ID,
			Version:           codexVer,
			Status:            domain.AgentVersionPublished,
			CompatibleRuntime: ">=1.0.0",
			Packages:          codexPkg,
		})

		claudeVer := fmt.Sprintf("2.%d.0", i)
		claudePkg, err := json.Marshal(domain.AgentPackages{
			NPM:       "@anthropic-ai/claude-code@" + claudeVer,
			Integrity: integrity,
		})
		if err != nil {
			tb.Fatal(err)
		}
		db.agentVersions = append(db.agentVersions, sqlc.AgentVersion{
			ID:                fmt.Sprintf("ver_claude_%02d", i),
			AgentID:           claudeDef.ID,
			Version:           claudeVer,
			Status:            domain.AgentVersionPublished,
			CompatibleRuntime: ">=1.0.0",
			Packages:          claudePkg,
		})
	}

	db.overrides = []sqlc.RuntimeCliOverride{
		{
			ID:       "ovr_codex_1",
			Driver:   domain.ProviderDriverCodex,
			Version:  "1.25.0",
			Status:   domain.CLIOverrideStatusPublished,
			Packages: db.agentVersions[0].Packages,
		},
	}

	db.targetTypeByID["tgt_1"] = "docker"
	db.nodesByID["node_1"] = sqlc.ListNodeArchAndClusterByIDsRow{ID: "node_1", Arch: "amd64"}
	db.targetNodesByTarget["tgt_1"] = []sqlc.ListTargetNodesArchAndClusterByTargetsRow{{TargetID: "tgt_1", Arch: "amd64"}}

	for tIdx := 0; tIdx < opts.numTenants; tIdx++ {
		tid := fmt.Sprintf("tnt_%d", tIdx+1)
		db.policyTenants = append(db.policyTenants, tid)
		db.tenantPolicies[tid] = []byte(`{}`)
		db.tenantSecPolicies[tid] = []byte(`{"instance_model_gateway":true}`)
		db.tenantPkgPolicies[tid] = []byte(`{}`)

		db.gwProvidersByTenant[tid] = []sqlc.ListModelRouteProvidersRow{
			{
				ID:               "mgp_1",
				Name:             "OpenAI GW",
				ProviderKind:     domain.GatewayKindExternal,
				Status:           domain.GatewayStatusActive,
				ResponsesBaseUrl: "https://api.openai.com/v1",
				AnthropicBaseUrl: "https://api.anthropic.com",
			},
		}
		db.gwCatalogByTenant[tid] = []sqlc.ListModelRouteCatalogEntriesRow{
			{ID: "cat_1", ProviderID: "mgp_1", BackendModel: "gpt-5", Protocols: []string{"responses"}},
			{ID: "cat_2", ProviderID: "mgp_1", BackendModel: "claude-sonnet-4", Protocols: []string{"anthropic"}},
		}
		enabled := true
		membersOpenAI, _ := json.Marshal([]domain.RouteMember{{ProviderID: "mgp_1", BackendModel: "gpt-5", Protocol: "responses", Enabled: &enabled}})
		membersAnthropic, _ := json.Marshal([]domain.RouteMember{{ProviderID: "mgp_1", BackendModel: "claude-sonnet-4", Protocol: "anthropic", Enabled: &enabled}})
		db.gwRoutesByTenant[tid] = []sqlc.ListInstanceModelRoutesRow{
			{RouteGroupID: "rg_openai", Name: "GPT-5", ModelSlug: "gpt-5", MembersSnapshot: membersOpenAI},
			{RouteGroupID: "rg_anthropic", Name: "Claude Sonnet", ModelSlug: "claude-sonnet-4", MembersSnapshot: membersAnthropic},
		}

		mcps := make([]sqlc.McpServer, 0, opts.numMCPs)
		assigns := make([]sqlc.CapabilityAssignment, 0, opts.numMCPs)
		for m := 0; m < opts.numMCPs; m++ {
			id := fmt.Sprintf("mcp_%s_%02d", tid, m)
			name := fmt.Sprintf("mcp-srv-%02d", m)
			scope := "tenant"
			projID := ""
			if m >= opts.numMCPs-opts.numProjects {
				scope = "project"
				projID = fmt.Sprintf("prj_%d", (m%opts.numProjects)+1)
			}
			var kind string
			var cfgBytes []byte
			var agents []string
			switch m % 4 {
			case 0:
				kind = "stdio"
				cfgBytes, _ = json.Marshal(domain.MCPConfig{
					Stdio: &domain.MCPStdio{
						Command: "npx",
						Args:    []string{"-y", "@example/mcp-" + fmt.Sprint(m)},
						Env: []domain.MCPValue{
							{Name: "LOG_LEVEL", Value: "info"},
							{Name: "API_TOKEN", SecretID: "sec_1"},
						},
					},
				})
			case 1:
				kind = "remote"
				cfgBytes, _ = json.Marshal(domain.MCPConfig{
					Remote: &domain.MCPRemote{
						Transport:    "http",
						URL:          fmt.Sprintf("https://mcp-%d.example.com", m),
						DeliveryMode: domain.MCPDeliveryGateway,
					},
				})
			case 2:
				kind = "remote"
				cfgBytes, _ = json.Marshal(domain.MCPConfig{
					Remote: &domain.MCPRemote{
						Transport: "http",
						URL:       fmt.Sprintf("https://direct-%d.example.com", m),
						Headers:   []domain.MCPValue{{Name: "X-Org", Value: "acme"}},
					},
					DisabledTools: []string{"delete_all"},
				})
				agents = []string{"codex"}
			case 3:
				kind = "stdio"
				cfgBytes, _ = json.Marshal(domain.MCPConfig{
					Stdio: &domain.MCPStdio{
						Command: "node",
						Args:    []string{"/opt/mcp/server.js"},
						Env:     []domain.MCPValue{{Name: "NODE_ENV", Value: "production"}},
					},
				})
			}
			mcps = append(mcps, sqlc.McpServer{
				ID:               id,
				TenantID:         tid,
				Scope:            scope,
				ProjectID:        projID,
				Name:             name,
				Kind:             kind,
				Status:           domain.CapabilityActive,
				Config:           cfgBytes,
				ApplicableAgents: agents,
				ConfigVersion:    1,
			})
			mode := domain.ModeDefault
			if m%5 == 0 {
				mode = domain.ModeOptional
			}
			assigns = append(assigns, sqlc.CapabilityAssignment{
				TenantID:       tid,
				ProjectID:      projID,
				CapabilityType: domain.CapabilityMCP,
				CapabilityID:   id,
				Mode:           mode,
			})
		}
		db.mcpsByTenant[tid] = mcps
		db.mcpAssignsByTenant[tid] = assigns

		if opts.customBuilds > 0 {
			for b := 0; b < opts.customBuilds; b++ {
				imgID := fmt.Sprintf("cimg_%d", b)
				bldID := fmt.Sprintf("cbld_%d", b)
				imgRef := fmt.Sprintf("registry.example.com/opengent/custom-%d@sha256:%s", b, strings.Repeat(fmt.Sprintf("%x", (b%15)+1), 64))
				db.customImagesByID[imgID] = sqlc.CustomImage{ID: imgID, TenantID: tid}
				db.ensureBuildsByID[bldID] = sqlc.CustomImageBuild{
					ID:               bldID,
					TenantID:         tid,
					CustomImageID:    imgID,
					RuntimeVersionID: rv.ID,
					BaseImageRef:     baseImage,
					Platform:         domain.PlatformAMD64,
					ImageRef:         imgRef,
					Status:           domain.BuildSucceeded,
				}
			}
		}

		instances := make([]sqlc.AgentInstance, 0, opts.numInstances)
		for i := 0; i < opts.numInstances; i++ {
			projID := fmt.Sprintf("prj_%d", (i%opts.numProjects)+1)
			instID := fmt.Sprintf("ins_%s_%05d", tid, i)
			inst := sqlc.AgentInstance{
				ID:                         instID,
				TenantID:                   tid,
				ProjectID:                  projID,
				OwnerID:                    fmt.Sprintf("usr_%04d", i%50),
				Name:                       fmt.Sprintf("inst-%05d", i),
				State:                      string(domain.StateRunning),
				DataClass:                  domain.DataClassDurable,
				RuntimeVersionID:           rv.ID,
				Image:                      baseImage,
				TargetID:                   pgtype.Text{String: "tgt_1", Valid: true},
				NodeID:                     pgtype.Text{String: "node_1", Valid: true},
				PolicyGeneration:           2,
				T3MigrationConfigSeq:       int64((i % 20) + 1),
				T3MigrationObservedRunOpID: fmt.Sprintf("op_%s_%05d", tid, i),
				CapabilitySyncRevision:     int64(i % 10),
			}
			if opts.customBuilds > 0 {
				b := i % opts.customBuilds
				bldID := fmt.Sprintf("cbld_%d", b)
				inst.CustomImageID = pgtype.Text{String: fmt.Sprintf("cimg_%d", b), Valid: true}
				inst.CustomImageBuildID = pgtype.Text{String: bldID, Valid: true}
				inst.Image = db.ensureBuildsByID[bldID].ImageRef
			}
			if opts.uniqueOverrides {
				inst.CapabilitySyncRevision = int64(i + 1)
				var ovs []sqlc.InstanceCapability
				optIdx := 0
				for _, m := range mcps {
					if m.Scope != "tenant" || strings.HasSuffix(m.ID, "0") || strings.HasSuffix(m.ID, "5") {
						continue
					}
					if (i>>optIdx)&1 == 1 {
						ovs = append(ovs, sqlc.InstanceCapability{
							TenantID:       tid,
							InstanceID:     instID,
							CapabilityType: domain.CapabilityMCP,
							CapabilityID:   m.ID,
							Enabled:        false,
						})
					}
					optIdx++
					if optIdx >= 12 {
						break
					}
				}
				if len(ovs) > 0 {
					db.mcpOverridesByInst[instID] = ovs
				}
			}
			instances = append(instances, inst)
		}
		db.instancesByTenant[tid] = instances
	}

	svc := NewT3PolicyService(&t3PolicyBenchStore{db: db}, audit.NewRecorder(clock.Real{}))
	svc.SetPolicyRuntime(nil, true)

	prevPlat := domain.DefaultPlatformT3Policy()
	nextPlat := domain.DefaultPlatformT3Policy()
	nextPlat.Organization = "Acme Corp"
	nextPlat.MaxRuntimeModeCeiling = domain.T3RuntimeModeAuto
	prevEff := domain.ResolveEffectiveT3Policy(prevPlat, domain.DefaultTenantT3Policy())
	nextEff := domain.ResolveEffectiveT3Policy(nextPlat, domain.DefaultTenantT3Policy())
	return db, svc, prevEff, nextEff
}

func BenchmarkT3PolicyReconcile(b *testing.B) {
	cases := []struct {
		name      string
		opts      t3PolicyBenchOpts
		cancelled bool
	}{
		{
			name: "normal_N100",
			opts: t3PolicyBenchOpts{numInstances: 100, numProjects: 5, numMCPs: 25, versionsPerAgent: 30},
		},
		{
			name: "huge_N1000",
			opts: t3PolicyBenchOpts{numInstances: 1000, numProjects: 5, numMCPs: 25, versionsPerAgent: 30},
		},
		{
			name: "huge_N5000",
			opts: t3PolicyBenchOpts{numInstances: 5000, numProjects: 5, numMCPs: 25, versionsPerAgent: 30},
		},
		{
			name: "worst_case_0pct_cohort_N500",
			opts: t3PolicyBenchOpts{numInstances: 500, numProjects: 5, numMCPs: 25, versionsPerAgent: 30, uniqueOverrides: true},
		},
		{
			name: "custom_image_build_N500",
			opts: t3PolicyBenchOpts{numInstances: 500, numProjects: 5, numMCPs: 25, versionsPerAgent: 30, customBuilds: 5},
		},
		{
			name:      "cancelled_ctx_N1000",
			opts:      t3PolicyBenchOpts{numInstances: 1000, numProjects: 5, numMCPs: 25, versionsPerAgent: 30},
			cancelled: true,
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			db, svc, prevEff, nextEff := buildT3PolicyBenchFixture(b, tc.opts)
			q := sqlc.New(db)
			ctx := context.Background()
			if tc.cancelled {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			db.ensureBuildQueries.Store(0)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				err := svc.reconcileTenantPolicyDigestsWithCache(ctx, q, nil, "tnt_1", prevEff, nextEff, nil)
				if tc.cancelled {
					if err != context.Canceled {
						b.Fatalf("expected context.Canceled, got %v", err)
					}
				} else if err != nil {
					b.Fatalf("reconcile failed: %v", err)
				}
			}
			b.StopTimer()
			if tc.opts.customBuilds > 0 {
				b.ReportMetric(float64(db.ensureBuildQueries.Load())/float64(b.N), "ensure_build_queries/op")
			}
		})
	}
}

func BenchmarkT3PolicyUpdatePlatformCancelled(b *testing.B) {
	db, svc, _, _ := buildT3PolicyBenchFixture(b, t3PolicyBenchOpts{
		numTenants:       20,
		numInstances:     100,
		numProjects:      5,
		numMCPs:          25,
		versionsPerAgent: 30,
	})
	ctx, cancel := context.WithCancel(t3HumanCtx("usr_super", true, "", ""))
	cancel()
	org := "Acme Updated"
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		db.platformPolicy = []byte(`{}`)
		_, err := svc.UpdatePlatformPolicy(ctx, UpdatePlatformT3PolicyInput{Organization: &org})
		if err != nil && !strings.Contains(err.Error(), context.Canceled.Error()) {
			b.Fatalf("unexpected error: %v", err)
		}
	}
}
