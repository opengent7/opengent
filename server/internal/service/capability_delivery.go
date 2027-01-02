package service

import (
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/capability/skillscan"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type CapabilitySyncer interface {
	EnqueueCapabilitySync(ctx context.Context, tx pgx.Tx, tenantID, instanceID string) error
}

func (s *CapabilityService) SetSyncer(syncer CapabilitySyncer) { s.sync = syncer }

func (s *CapabilityService) withChange(ctx context.Context, instanceID string, fn func(*sqlc.Queries, capAccess) error) error {
	return s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if err := fn(q, a); err != nil {
			return err
		}
		if s.sync != nil {
			return s.sync.EnqueueCapabilitySync(ctx, a.tx, a.tenantID, instanceID)
		}
		return nil
	})
}

const (
	capZipCacheMaxBytes   = 64 << 20
	capZipCacheMaxEntries = 256
)

type capZipKind uint8

const (
	capZipKindSkill capZipKind = iota + 1
	capZipKindPlugin
)

type capZipCacheKey struct {
	kind      capZipKind
	tenantID  string
	versionID string
	sha256    string
}

type capZipCacheEntry struct {
	key capZipCacheKey
	zip []byte
}

type capZipLRU struct {
	mu         sync.Mutex
	maxBytes   int
	maxEntries int
	totalBytes int
	entries    map[capZipCacheKey]*list.Element
	order      *list.List
}

func newCapZipLRU(maxBytes, maxEntries int) *capZipLRU {
	return &capZipLRU{
		maxBytes:   maxBytes,
		maxEntries: maxEntries,
		entries:    make(map[capZipCacheKey]*list.Element),
		order:      list.New(),
	}
}

func (c *capZipLRU) Get(key capZipCacheKey) ([]byte, bool) {
	if c == nil || key.tenantID == "" || key.versionID == "" || key.sha256 == "" {
		return nil, false
	}
	c.mu.Lock()
	elem, ok := c.entries[key]
	if !ok {
		c.mu.Unlock()
		return nil, false
	}
	c.order.MoveToFront(elem)
	stored := elem.Value.(*capZipCacheEntry).zip
	c.mu.Unlock()
	out := make([]byte, len(stored))
	copy(out, stored)
	return out[:len(out):len(out)], true
}

func (c *capZipLRU) Put(key capZipCacheKey, zip []byte) {
	if c == nil || key.tenantID == "" || key.versionID == "" || key.sha256 == "" || len(zip) > c.maxBytes {
		return
	}
	immutable := make([]byte, len(zip))
	copy(immutable, zip)
	immutable = immutable[:len(immutable):len(immutable)]

	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		c.order.MoveToFront(elem)
		return
	}
	for c.order.Len() > 0 && (len(c.entries) >= c.maxEntries || c.totalBytes+len(immutable) > c.maxBytes) {
		back := c.order.Back()
		if back == nil {
			break
		}
		evicted := back.Value.(*capZipCacheEntry)
		c.order.Remove(back)
		delete(c.entries, evicted.key)
		c.totalBytes -= len(evicted.zip)
	}
	if len(immutable) > c.maxBytes {
		return
	}
	elem := c.order.PushFront(&capZipCacheEntry{key: key, zip: immutable})
	c.entries[key] = elem
	c.totalBytes += len(immutable)
}

func parsePersistedSHA256(hexSum string) ([]byte, bool) {
	if len(hexSum) != sha256.Size*2 {
		return nil, false
	}
	decoded, err := hex.DecodeString(hexSum)
	if err != nil || len(decoded) != sha256.Size {
		return nil, false
	}
	return decoded, true
}

var errServiceBatchQueued = errors.New("service: sqlc query queued into pgx.Batch")

type serviceBatchCaptureDBTX struct {
	batch *pgx.Batch
}

func (c *serviceBatchCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.batch.Queue(sql, args...)
	return pgconn.CommandTag{}, errServiceBatchQueued
}

func (c *serviceBatchCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.batch.Queue(sql, args...)
	return nil, errServiceBatchQueued
}

func (c *serviceBatchCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.batch.Queue(sql, args...)
	return serviceBatchCaptureRow{}
}

type serviceBatchCaptureRow struct{}

func (serviceBatchCaptureRow) Scan(_ ...any) error { return errServiceBatchQueued }

type serviceBatchReplayDBTX struct {
	br pgx.BatchResults
}

func (r *serviceBatchReplayDBTX) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return r.br.Exec()
}

func (r *serviceBatchReplayDBTX) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return r.br.Query()
}

func (r *serviceBatchReplayDBTX) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return r.br.QueryRow()
}

type skillVersionMeta struct {
	skillID    string
	versionID  string
	version    int32
	sha256     string
	scanStatus string
}

type pluginVersionMeta struct {
	pluginID  string
	versionID string
	version   int32
	sha256    string
	manifest  []byte
}

const (
	capDeliverySkillVersionMetaSQL = `
SELECT s.id, v.id, v.version, v.sha256, v.scan_status
FROM skills s
JOIN skill_versions v ON v.tenant_id = s.tenant_id AND v.id = s.current_version_id
WHERE s.tenant_id = $1`

	capDeliveryPluginVersionMetaSQL = `
SELECT p.id, v.id, v.version, v.sha256, v.manifest
FROM agent_plugins p
JOIN agent_plugin_versions v ON v.tenant_id = p.tenant_id AND v.id = p.current_version_id
WHERE p.tenant_id = $1`
)

func (s *CapabilityService) instancePayloadPooled(
	ctx context.Context,
	pool *pgxpool.Pool,
	inst sqlc.AgentInstance,
	managed bool,
	mcpGatewaySupported bool,
	readiness domain.SecretDeliveryReadiness,
	out *runtimeagent.Capabilities,
) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer conn.Release()

	pgxConn := conn.Conn()
	committed := false
	defer func() {
		if !committed {
			cleanupPooledTxConn(ctx, pgxConn)
		}
	}()

	batch := &pgx.Batch{}
	batch.Queue("begin isolation level repeatable read")
	batch.Queue(instanceAccessSetScopeSQL, inst.TenantID, "", "")
	capQ := sqlc.New(&serviceBatchCaptureDBTX{batch: batch})
	_, _ = capQ.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
	if !managed {
		_, _ = capQ.NextCapabilitySyncRevision(ctx)
	}
	_, _ = capQ.GetTenantSecurityPolicy(ctx, inst.TenantID)
	_, _ = capQ.ListSkills(ctx, inst.TenantID)
	_, _ = capQ.ListMcpServers(ctx, inst.TenantID)
	_, _ = capQ.ListAgentPlugins(ctx, inst.TenantID)
	_, _ = capQ.ListInstructions(ctx, inst.TenantID)
	_, _ = capQ.ListSubagents(ctx, inst.TenantID)
	_, _ = capQ.ListCapabilityAssignments(ctx, sqlc.ListCapabilityAssignmentsParams{TenantID: inst.TenantID, ProjectID: inst.ProjectID})
	_, _ = capQ.ListInstanceCapabilityOverrides(ctx, sqlc.ListInstanceCapabilityOverridesParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	batch.Queue(capDeliverySkillVersionMetaSQL, inst.TenantID)
	batch.Queue(capDeliveryPluginVersionMetaSQL, inst.TenantID)

	br := pgxConn.SendBatch(ctx, batch)
	if _, err := br.Exec(); err != nil {
		_ = br.Close()
		return fmt.Errorf("begin tx: %w", err)
	}
	if _, err := br.Exec(); err != nil {
		_ = br.Close()
		return fmt.Errorf("set scope: %w", err)
	}
	repQ := sqlc.New(&serviceBatchReplayDBTX{br: br})
	cur, err := repQ.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
	if err != nil {
		_ = br.Close()
		return err
	}
	if cur.PolicyGeneration != inst.PolicyGeneration || cur.T3MigrationConfigSeq != inst.T3MigrationConfigSeq ||
		cur.RuntimeRunOpID != inst.RuntimeRunOpID || cur.ProjectID != inst.ProjectID || cur.OwnerID != inst.OwnerID {
		_ = br.Close()
		return runtimeagent.ErrStaleCapabilities
	}

	q := sqlc.New(pgxConn)
	d := delivery{s: s, q: q, conn: pgxConn, inst: cur, mcpGateway: mcpGatewaySupported, readiness: readiness}
	if err := d.populateFromBatch(ctx, br, repQ, managed, out); err != nil {
		return err
	}
	if !managed {
		if err := d.trackLegacyMCPGrants(ctx, out); err != nil {
			return err
		}
	} else {
		if err := d.assignRevision(ctx, out, inst.CapabilityDesiredRevision); err != nil {
			return err
		}
	}

	tag, commitErr := pgxConn.Exec(ctx, "commit")
	if commitErr != nil {
		return fmt.Errorf("commit tx: %w", commitErr)
	}
	if tag.String() == "ROLLBACK" {
		return fmt.Errorf("commit tx: %w", pgx.ErrTxCommitRollback)
	}
	if tag.String() != "COMMIT" {
		return fmt.Errorf("commit tx: unexpected command tag %q", tag.String())
	}
	committed = true
	return nil
}

func (s *CapabilityService) InstancePayloadWithReadiness(ctx context.Context, inst sqlc.AgentInstance, mcpGatewaySupported bool, readiness domain.SecretDeliveryReadiness) (*runtimeagent.Capabilities, error) {
	managed := inst.PolicyGeneration > 0
	scope := store.Scope{TenantID: inst.TenantID, RepeatableRead: true}
	pool := storePool(s.store)
	for attempt := 0; ; attempt++ {
		out := &runtimeagent.Capabilities{
			Skills:             []capsync.Skill{},
			ManagedSkillStates: []capsync.ManagedSkillState{},
			MCP:                []runtimeagent.MCPPayload{},
			Plugins:            []runtimeagent.PluginPayload{},
			Instructions:       []capsync.Instruction{},
			Subagents:          []capsync.Subagent{},
		}
		var err error
		if pool != nil {
			err = s.instancePayloadPooled(ctx, pool, inst, managed, mcpGatewaySupported, readiness, out)
		} else {
			err = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
				cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
				if err != nil {
					return err
				}
				if cur.PolicyGeneration != inst.PolicyGeneration || cur.T3MigrationConfigSeq != inst.T3MigrationConfigSeq ||
					cur.RuntimeRunOpID != inst.RuntimeRunOpID || cur.ProjectID != inst.ProjectID || cur.OwnerID != inst.OwnerID {
					return runtimeagent.ErrStaleCapabilities
				}
				d := delivery{s: s, q: q, inst: cur, mcpGateway: mcpGatewaySupported, readiness: readiness}
				if !managed {
					revision, err := q.NextCapabilitySyncRevision(ctx)
					if err != nil {
						return err
					}
					out.Revision = revision
				}
				if err := d.populate(ctx, out); err != nil {
					return err
				}
				if !managed {
					return d.trackLegacyMCPGrants(ctx, out)
				}
				return d.assignRevision(ctx, out, inst.CapabilityDesiredRevision)
			})
		}
		if err == nil {
			return out, nil
		}
		var pgErr *pgconn.PgError
		if attempt >= 2 || ctx.Err() != nil || !errors.As(err, &pgErr) || (pgErr.Code != "40001" && pgErr.Code != "40P01") {
			return nil, fmt.Errorf("instance %s capabilities: %w", inst.ID, err)
		}
	}
}

func (d *delivery) assignRevision(ctx context.Context, out *runtimeagent.Capabilities, observedRevision int64) error {
	digest, err := d.desiredDigest(*out)
	if err != nil {
		return err
	}
	inst := d.inst
	if inst.CapabilityDesiredRevision > 0 && inst.CapabilityDesiredRevision >= inst.CapabilitySyncRevision && hmac.Equal(inst.CapabilityDesiredDigest, digest) {
		out.Revision = inst.CapabilityDesiredRevision
		return nil
	}
	if observedRevision != inst.CapabilityDesiredRevision {
		return runtimeagent.ErrStaleCapabilities
	}
	revision, err := d.q.NextCapabilitySyncRevision(ctx)
	if err != nil {
		return err
	}
	floor := max(inst.CapabilityDesiredRevision, inst.CapabilitySyncRevision)
	if revision <= floor {
		revision = floor + 1
		if revision <= 0 {
			return errors.New("capability revision exhausted")
		}
	}
	grants := d.capabilityGrants(out)
	revoke := inst.State == string(domain.StateRunning) && inst.CapabilitySyncRevision > 0 &&
		grantsWithdrawn(inst.CapabilityAppliedGrants, grants)
	n, err := d.q.SetInstanceCapabilityDesired(ctx, sqlc.SetInstanceCapabilityDesiredParams{
		TenantID: inst.TenantID, ID: inst.ID, Revision: revision, Digest: digest,
		Grants: grants, Revoke: revoke,
	})
	if err != nil {
		return err
	}
	if n != 1 {
		return runtimeagent.ErrStaleCapabilities
	}
	if err := d.s.audit.Record(ctx, d.q, audit.Entry{
		TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "setInstanceCapabilityDesired",
		ResourceType: "instance", ResourceID: inst.ID,
		Params: map[string]any{"previous_revision": inst.CapabilityDesiredRevision, "revision": revision},
	}); err != nil {
		return err
	}
	out.Revision = revision
	return nil
}

func (d *delivery) populateFromBatch(ctx context.Context, br pgx.BatchResults, repQ *sqlc.Queries, managed bool, out *runtimeagent.Capabilities) error {
	inst := d.inst

	var (
		revision      int64
		rawPolicy     []byte
		skills        []sqlc.Skill
		mcps          []sqlc.McpServer
		plugins       []sqlc.AgentPlugin
		instructions  []sqlc.Instruction
		subagentRows  []sqlc.Subagent
		assignRows    []sqlc.CapabilityAssignment
		overrides     []sqlc.InstanceCapability
		skillVersions = map[string]int32{}
		pluginVers    = map[string]int32{}
		skillMeta     = map[string]skillVersionMeta{}
		pluginMeta    = map[string]pluginVersionMeta{}
		err           error
	)

	if !managed {
		if revision, err = repQ.NextCapabilitySyncRevision(ctx); err != nil {
			_ = br.Close()
			return err
		}
		out.Revision = revision
	}
	if rawPolicy, err = repQ.GetTenantSecurityPolicy(ctx, inst.TenantID); err != nil {
		_ = br.Close()
		return fmt.Errorf("load security policy: %w", err)
	}
	if skills, err = repQ.ListSkills(ctx, inst.TenantID); err != nil {
		_ = br.Close()
		return err
	}
	if mcps, err = repQ.ListMcpServers(ctx, inst.TenantID); err != nil {
		_ = br.Close()
		return err
	}
	if plugins, err = repQ.ListAgentPlugins(ctx, inst.TenantID); err != nil {
		_ = br.Close()
		return err
	}
	if instructions, err = repQ.ListInstructions(ctx, inst.TenantID); err != nil {
		_ = br.Close()
		return err
	}
	if subagentRows, err = repQ.ListSubagents(ctx, inst.TenantID); err != nil {
		_ = br.Close()
		return err
	}
	if assignRows, err = repQ.ListCapabilityAssignments(ctx, sqlc.ListCapabilityAssignmentsParams{TenantID: inst.TenantID, ProjectID: inst.ProjectID}); err != nil {
		_ = br.Close()
		return err
	}
	if overrides, err = repQ.ListInstanceCapabilityOverrides(ctx, sqlc.ListInstanceCapabilityOverridesParams{TenantID: inst.TenantID, InstanceID: inst.ID}); err != nil {
		_ = br.Close()
		return err
	}

	sRows, err := br.Query()
	if err != nil {
		_ = br.Close()
		return err
	}
	for sRows.Next() {
		var m skillVersionMeta
		if err := sRows.Scan(&m.skillID, &m.versionID, &m.version, &m.sha256, &m.scanStatus); err != nil {
			sRows.Close()
			_ = br.Close()
			return err
		}
		skillVersions[m.skillID] = m.version
		skillMeta[m.skillID] = m
	}
	if err := sRows.Err(); err != nil {
		sRows.Close()
		_ = br.Close()
		return err
	}
	sRows.Close()

	pRows, err := br.Query()
	if err != nil {
		_ = br.Close()
		return err
	}
	for pRows.Next() {
		var m pluginVersionMeta
		if err := pRows.Scan(&m.pluginID, &m.versionID, &m.version, &m.sha256, &m.manifest); err != nil {
			pRows.Close()
			_ = br.Close()
			return err
		}
		pluginVers[m.pluginID] = m.version
		pluginMeta[m.pluginID] = m
	}
	if err := pRows.Err(); err != nil {
		pRows.Close()
		_ = br.Close()
		return err
	}
	pRows.Close()

	if err := br.Close(); err != nil {
		return err
	}

	secPol, err := domain.ParseSecurityPolicy(rawPolicy)
	if err != nil {
		return err
	}
	d.secPolicy, d.secPolicyLoaded = secPol, true
	out.ManagedOnly = secPol.CapabilitiesManagedOnly()

	capItems, rows := assembleTenantItems(skills, skillVersions, mcps, plugins, pluginVers, instructions, subagentRows)
	modes := buildDisplayModes(assignRows, inst.ProjectID)
	items, subagents, rows := assembleInstanceCapabilities(inst, capItems, rows, modes, overrides)

	skillWinners := selectWinningSkills(items)
	enabled := map[string]bool{}
	for _, it := range items {
		if it.Enabled {
			enabled[capKey(it.Type, it.ID)] = true
		}
	}
	blockHighRiskStdio := secPol.BlocksHighRiskStdioMCP()
	d.blockHighRiskSkills = secPol.BlocksHighRiskSkills()

	var secretIDs []string
	if len(enabled) > 0 {
		d.gwSecrets, err = gatewayMcpSecretSetFromRows(rows.mcps)
		if err != nil {
			return err
		}
		if d.readiness.CanDeliverDirectMCPSecrets() {
			secretIDs, err = d.collectPreloadSecretIDs(ctx, items, rows.mcps, rows.plugins, enabled, blockHighRiskStdio)
			if err != nil {
				return err
			}
			d.preloadedSecretIDs = make(map[string]struct{}, len(secretIDs))
			d.preloadedSecrets = make(map[string]sqlc.Secret, len(secretIDs))
		}
	}

	cache := d.s.getZipCache()
	var (
		missSkillIDs  []string
		missPluginIDs []string
	)
	if len(enabled) > 0 || len(skillWinners) > 0 {
		d.skillPkgs = make(map[string]sqlc.ListSkillPackagesRow, len(skillWinners))
		d.skillPkgsLoaded = true
		if len(skillWinners) > 0 {
			winnerIDs := make(map[string]bool, len(skillWinners))
			for _, w := range skillWinners {
				winnerIDs[w.ID] = true
			}
			for _, r := range rows.skills {
				if !winnerIDs[r.ID] || !r.CurrentVersionID.Valid {
					continue
				}
				verID := r.CurrentVersionID.String
				meta, hasMeta := skillMeta[r.ID]
				if hasMeta && meta.versionID == verID {
					if d.blockHighRiskSkills && meta.scanStatus == skillscan.StatusHigh {
						d.skillPkgs[verID] = sqlc.ListSkillPackagesRow{
							ID: meta.versionID, Version: meta.version, Sha256: meta.sha256, ScanStatus: meta.scanStatus,
						}
						continue
					}
					if zip, ok := cache.Get(capZipCacheKey{kind: capZipKindSkill, tenantID: inst.TenantID, versionID: meta.versionID, sha256: meta.sha256}); ok {
						d.skillPkgs[verID] = sqlc.ListSkillPackagesRow{
							ID: meta.versionID, Version: meta.version, Sha256: meta.sha256, Content: zip, ScanStatus: meta.scanStatus,
						}
						continue
					}
				}
				missSkillIDs = append(missSkillIDs, verID)
			}
		}

		d.pluginPkgs = make(map[string]sqlc.ListAgentPluginPackagesRow, len(rows.plugins))
		d.pluginPkgsLoaded = true
		for _, r := range rows.plugins {
			if !enabled[capKey(domain.CapabilityPlugin, r.ID)] || !r.CurrentVersionID.Valid {
				continue
			}
			verID := r.CurrentVersionID.String
			meta, hasMeta := pluginMeta[r.ID]
			if hasMeta && meta.versionID == verID {
				if zip, ok := cache.Get(capZipCacheKey{kind: capZipKindPlugin, tenantID: inst.TenantID, versionID: meta.versionID, sha256: meta.sha256}); ok {
					d.pluginPkgs[verID] = sqlc.ListAgentPluginPackagesRow{
						ID: meta.versionID, Version: meta.version, Sha256: meta.sha256, Manifest: meta.manifest, Content: zip,
					}
					continue
				}
			}
			missPluginIDs = append(missPluginIDs, verID)
		}
	}

	if len(secretIDs) > 0 || len(missSkillIDs) > 0 || len(missPluginIDs) > 0 {
		if len(missSkillIDs) > 1 {
			slices.Sort(missSkillIDs)
			missSkillIDs = slices.Compact(missSkillIDs)
		}
		if len(missPluginIDs) > 1 {
			slices.Sort(missPluginIDs)
			missPluginIDs = slices.Compact(missPluginIDs)
		}
		stage2 := &pgx.Batch{}
		s2CapQ := sqlc.New(&serviceBatchCaptureDBTX{batch: stage2})
		if len(secretIDs) > 0 {
			_, _ = s2CapQ.ListSecretsByIDs(ctx, sqlc.ListSecretsByIDsParams{TenantID: inst.TenantID, Ids: secretIDs})
		}
		if len(missSkillIDs) > 0 {
			_, _ = s2CapQ.ListSkillPackages(ctx, sqlc.ListSkillPackagesParams{TenantID: inst.TenantID, Ids: missSkillIDs})
		}
		if len(missPluginIDs) > 0 {
			_, _ = s2CapQ.ListAgentPluginPackages(ctx, sqlc.ListAgentPluginPackagesParams{TenantID: inst.TenantID, Ids: missPluginIDs})
		}
		s2BR := d.conn.SendBatch(ctx, stage2)
		s2RepQ := sqlc.New(&serviceBatchReplayDBTX{br: s2BR})
		if len(secretIDs) > 0 {
			secRows, serr := s2RepQ.ListSecretsByIDs(ctx, sqlc.ListSecretsByIDsParams{TenantID: inst.TenantID, Ids: secretIDs})
			if serr != nil {
				_ = s2BR.Close()
				return fmt.Errorf("load capability secrets: %w", serr)
			}
			for _, id := range secretIDs {
				d.preloadedSecretIDs[id] = struct{}{}
			}
			for _, row := range secRows {
				d.preloadedSecrets[row.ID] = row
			}
		}
		if len(missSkillIDs) > 0 {
			pkgRows, serr := s2RepQ.ListSkillPackages(ctx, sqlc.ListSkillPackagesParams{TenantID: inst.TenantID, Ids: missSkillIDs})
			if serr != nil {
				_ = s2BR.Close()
				return fmt.Errorf("load skill packages: %w", serr)
			}
			for _, p := range pkgRows {
				cache.Put(capZipCacheKey{kind: capZipKindSkill, tenantID: inst.TenantID, versionID: p.ID, sha256: p.Sha256}, p.Content)
				d.skillPkgs[p.ID] = p
			}
		}
		if len(missPluginIDs) > 0 {
			pkgRows, perr := s2RepQ.ListAgentPluginPackages(ctx, sqlc.ListAgentPluginPackagesParams{TenantID: inst.TenantID, Ids: missPluginIDs})
			if perr != nil {
				_ = s2BR.Close()
				return fmt.Errorf("load plugin packages: %w", perr)
			}
			for _, p := range pkgRows {
				cache.Put(capZipCacheKey{kind: capZipKindPlugin, tenantID: inst.TenantID, versionID: p.ID, sha256: p.Sha256}, p.Content)
				d.pluginPkgs[p.ID] = p
			}
		}
		if err := s2BR.Close(); err != nil {
			return err
		}
	}

	if err := projectSelectedMCPsWithRows(ctx, inst, items, rows.mcps, blockHighRiskStdio, d.mcpGateway, out, d); err != nil {
		return err
	}
	if len(enabled) == 0 && len(skillWinners) == 0 {
		return nil
	}
	if err := d.skills(ctx, skillWinners, rows.skills, out); err != nil {
		return err
	}
	if err := d.plugins(ctx, enabled, rows.plugins, out); err != nil {
		return err
	}
	d.instructions(enabled, rows.instructions, out)
	out.Subagents = append(out.Subagents, subagents...)
	if len(d.secretIDs) == 0 && len(d.skippedPlugins) == 0 && len(d.skippedHighRiskSkills) == 0 && len(d.skippedHighRiskMCPs) == 0 {
		return nil
	}
	params := map[string]any{
		"secret_ids": d.secretIDs, "skipped_secret_ids": d.skipped, "skipped_plugin_ids": d.skippedPlugins,
	}
	if len(d.skippedHighRiskSkills) > 0 {
		params["skipped_high_risk_skill_ids"] = d.skippedHighRiskSkills
	}
	if len(d.skippedHighRiskMCPs) > 0 {
		params["skipped_high_risk_mcp_ids"] = d.skippedHighRiskMCPs
	}
	return d.s.audit.Record(ctx, d.q, audit.Entry{
		TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "useCapabilitySecrets",
		ResourceType: "instance", ResourceID: inst.ID, Params: params,
	})
}

func (d *delivery) populate(ctx context.Context, out *runtimeagent.Capabilities) error {
	q, inst := d.q, d.inst
	secPol, err := instanceSecurityPolicy(ctx, q, inst)
	if err != nil {
		return err
	}
	d.secPolicy, d.secPolicyLoaded = secPol, true
	out.ManagedOnly = secPol.CapabilitiesManagedOnly()
	items, subagents, rows, err := instanceCapabilitiesWithRows(ctx, q, inst)
	if err != nil {
		return err
	}
	skillWinners := selectWinningSkills(items)
	enabled := map[string]bool{}
	for _, it := range items {
		if it.Enabled {
			enabled[capKey(it.Type, it.ID)] = true
		}
	}
	blockHighRiskStdio := secPol.BlocksHighRiskStdioMCP()
	if len(enabled) > 0 {
		d.gwSecrets, err = gatewayMcpSecretSetFromRows(rows.mcps)
		if err != nil {
			return err
		}
		if err := d.preloadSecrets(ctx, items, rows.mcps, rows.plugins, enabled, blockHighRiskStdio); err != nil {
			return err
		}
	}
	if err := projectSelectedMCPsWithRows(ctx, inst, items, rows.mcps, blockHighRiskStdio, d.mcpGateway, out, d); err != nil {
		return err
	}
	if len(enabled) == 0 && len(skillWinners) == 0 {
		return nil
	}
	d.blockHighRiskSkills = secPol.BlocksHighRiskSkills()
	if err := d.skills(ctx, skillWinners, rows.skills, out); err != nil {
		return err
	}
	if err := d.plugins(ctx, enabled, rows.plugins, out); err != nil {
		return err
	}
	d.instructions(enabled, rows.instructions, out)
	out.Subagents = append(out.Subagents, subagents...)
	if len(d.secretIDs) == 0 && len(d.skippedPlugins) == 0 && len(d.skippedHighRiskSkills) == 0 && len(d.skippedHighRiskMCPs) == 0 {
		return nil
	}
	params := map[string]any{
		"secret_ids": d.secretIDs, "skipped_secret_ids": d.skipped, "skipped_plugin_ids": d.skippedPlugins,
	}
	if len(d.skippedHighRiskSkills) > 0 {
		params["skipped_high_risk_skill_ids"] = d.skippedHighRiskSkills
	}
	if len(d.skippedHighRiskMCPs) > 0 {
		params["skipped_high_risk_mcp_ids"] = d.skippedHighRiskMCPs
	}
	return d.s.audit.Record(ctx, q, audit.Entry{
		TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "useCapabilitySecrets",
		ResourceType: "instance", ResourceID: inst.ID, Params: params,
	})
}

func instanceManagedOnly(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (bool, error) {
	policy, err := instanceSecurityPolicy(ctx, q, inst)
	if err != nil {
		return false, err
	}
	return policy.CapabilitiesManagedOnly(), nil
}

func instanceSecurityPolicy(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (domain.SecurityPolicy, error) {
	raw, err := q.GetTenantSecurityPolicy(ctx, inst.TenantID)
	if err != nil {
		return domain.SecurityPolicy{}, fmt.Errorf("load security policy: %w", err)
	}
	policy, err := domain.ParseSecurityPolicy(raw)
	if err != nil {
		return domain.SecurityPolicy{}, err
	}
	return policy, nil
}

type delivery struct {
	s                       *CapabilityService
	q                       *sqlc.Queries
	conn                    *pgx.Conn
	inst                    sqlc.AgentInstance
	mcpGateway              bool
	readiness               domain.SecretDeliveryReadiness
	blockHighRiskSkills     bool
	secPolicy               domain.SecurityPolicy
	secPolicyLoaded         bool
	managedModelTypes       []string
	managedModelTypesLoaded bool
	gwSecrets               map[string]bool
	preloadedSecretIDs      map[string]struct{}
	preloadedSecrets        map[string]sqlc.Secret
	skillPkgs               map[string]sqlc.ListSkillPackagesRow
	skillPkgsLoaded         bool
	pluginPkgs              map[string]sqlc.ListAgentPluginPackagesRow
	pluginPkgsLoaded        bool
	skillZipSHA256          map[string][]byte
	pluginZipSHA256         map[string][]byte
	secretIDs               []string
	pluginSecretRefs        map[string]map[string]string
	skipped                 []string
	skippedPlugins          []string
	skippedHighRiskSkills   []string
	skippedHighRiskMCPs     []string
}

func (d *delivery) desiredDigest(caps runtimeagent.Capabilities) ([]byte, error) {
	caps.Revision = 0
	caps.Skills = slices.Clone(caps.Skills)
	for i := range caps.Skills {
		if pre := d.skillZipSHA256[caps.Skills[i].ID]; len(pre) == sha256.Size {
			caps.Skills[i].Zip = pre
		} else if parsed, ok := parsePersistedSHA256(caps.Skills[i].Tag); ok {
			caps.Skills[i].Zip = parsed
		} else {
			sum := sha256.Sum256(caps.Skills[i].Zip)
			caps.Skills[i].Zip = sum[:]
		}
	}
	caps.Plugins = slices.Clone(caps.Plugins)
	hasSecrets := false
	for i := range caps.Plugins {
		if pre := d.pluginZipSHA256[caps.Plugins[i].ID]; len(pre) == sha256.Size {
			caps.Plugins[i].Zip = pre
		} else {
			sum := sha256.Sum256(caps.Plugins[i].Zip)
			caps.Plugins[i].Zip = sum[:]
		}
		hasSecrets = hasSecrets || len(caps.Plugins[i].Env) != 0
	}
	var mcpRefs []string
	for _, m := range caps.MCP {
		for _, values := range [][]runtimeagent.MCPValue{m.Env, m.Headers} {
			for _, v := range values {
				if v.Secret {
					hasSecrets = true
					mcpRefs = append(mcpRefs, v.SecretRef)
				}
			}
		}
	}
	digest := sha256.New()
	if d.s.box != nil && d.s.box.Configured() {
		key, err := d.s.box.DeriveKey("capability-desired/v1")
		if err != nil {
			return nil, err
		}
		digest = hmac.New(sha256.New, key)
		clear(key)
	} else if hasSecrets {
		return nil, secret.ErrNotConfigured
	}
	input := struct {
		TenantID, InstanceID string
		Payload              runtimeagent.Capabilities
		SkippedGatewayMCPs   []string
		MCPSecretRefs        []string
		PluginSecretRefs     map[string]map[string]string
	}{d.inst.TenantID, d.inst.ID, caps, caps.SkippedGatewayMCPs, mcpRefs, d.pluginSecretRefs}
	if err := json.NewEncoder(digest).Encode(input); err != nil {
		return nil, err
	}
	return digest.Sum(nil), nil
}

func selectWinningSkills(items []InstanceCapability) []InstanceCapability {
	winners := map[string]InstanceCapability{}
	for _, it := range items {
		if it.Type != domain.CapabilitySkill {
			continue
		}
		if it.Mode != domain.ModeDefault && it.Mode != domain.ModeOptional {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(it.Name))
		if key == "" {
			continue
		}
		cur, exists := winners[key]
		if !exists || namedCapabilityWinnerBeats(it, cur) {
			winners[key] = it
		}
	}
	if len(winners) == 0 {
		return nil
	}
	keys := make([]string, 0, len(winners))
	for k := range winners {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]InstanceCapability, 0, len(keys))
	for _, k := range keys {
		out = append(out, winners[k])
	}
	return out
}

func winningCapabilityIDs(items []InstanceCapability, typ string) map[string]string {
	winners := map[string]InstanceCapability{}
	for _, item := range items {
		if item.Type != typ || strings.TrimSpace(item.Name) == "" {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(item.Name))
		current, exists := winners[key]
		if !exists || namedCapabilityWinnerBeats(item, current) {
			winners[key] = item
		}
	}
	out := make(map[string]string, len(winners))
	for key, item := range winners {
		out[key] = item.ID
	}
	return out
}

func namedCapabilityWinnerBeats(candidate, current InstanceCapability) bool {
	candidateProject := candidate.Source == "project"
	currentProject := current.Source == "project"
	if candidateProject != currentProject {
		return candidateProject
	}
	return candidate.ID < current.ID
}

func deduplicatePolicyMCPs(items []domain.ManagedPolicyMCP) []domain.ManagedPolicyMCP {
	winners := make(map[string]domain.ManagedPolicyMCP, len(items))
	for _, item := range items {
		key := strings.ToLower(strings.TrimSpace(item.Name))
		if key == "" {
			continue
		}
		if _, exists := winners[key]; !exists {
			winners[key] = item
		}
	}
	keys := make([]string, 0, len(winners))
	for key := range winners {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]domain.ManagedPolicyMCP, 0, len(keys))
	for _, key := range keys {
		out = append(out, winners[key])
	}
	return out
}

func (d *delivery) skills(ctx context.Context, winners []InstanceCapability, rows []sqlc.Skill, out *runtimeagent.Capabilities) error {
	if len(winners) == 0 {
		return nil
	}
	winnerIDs := make(map[string]bool, len(winners))
	for _, w := range winners {
		winnerIDs[w.ID] = true
	}
	rowByID := make(map[string]sqlc.Skill, len(winners))
	for _, r := range rows {
		if winnerIDs[r.ID] && r.CurrentVersionID.Valid {
			rowByID[r.ID] = r
		}
	}
	if len(rowByID) == 0 {
		return nil
	}
	var pkgs map[string]sqlc.ListSkillPackagesRow
	if d.skillPkgsLoaded {
		pkgs = d.skillPkgs
	} else {
		ids := make([]string, 0, len(rowByID))
		for _, w := range winners {
			if r, ok := rowByID[w.ID]; ok {
				ids = append(ids, r.CurrentVersionID.String)
			}
		}
		pkgRows, err := d.q.ListSkillPackages(ctx, sqlc.ListSkillPackagesParams{TenantID: d.inst.TenantID, Ids: ids})
		if err != nil {
			return fmt.Errorf("load skill packages: %w", err)
		}
		pkgs = make(map[string]sqlc.ListSkillPackagesRow, len(pkgRows))
		for _, p := range pkgRows {
			pkgs[p.ID] = p
		}
	}
	for _, w := range winners {
		r, ok := rowByID[w.ID]
		if !ok {
			continue
		}
		pkg, ok := pkgs[r.CurrentVersionID.String]
		if !ok {
			return fmt.Errorf("load skill %s package: %w", r.ID, pgx.ErrNoRows)
		}
		if d.blockHighRiskSkills {
			blocked := pkg.ScanStatus == skillscan.StatusHigh
			if !blocked && (pkg.ScanStatus == "" || pkg.ScanStatus == skillscan.StatusPending) {
				files, zerr := capability.FromZip(pkg.Content)
				if zerr != nil || skillscan.Scan(files).Status == skillscan.StatusHigh {
					blocked = true
				}
			}
			if blocked {
				d.skippedHighRiskSkills = append(d.skippedHighRiskSkills, r.ID)
				continue
			}
		}
		if sum, ok := parsePersistedSHA256(pkg.Sha256); ok {
			if d.skillZipSHA256 == nil {
				d.skillZipSHA256 = make(map[string][]byte, len(winners))
			}
			d.skillZipSHA256[r.ID] = sum
		}
		out.Skills = append(out.Skills, capsync.Skill{ID: r.ID, Name: r.Name, Agents: r.ApplicableAgents, Tag: pkg.Sha256, Zip: pkg.Content})
		out.ManagedSkillStates = append(out.ManagedSkillStates, capsync.ManagedSkillState{
			WinningCapabilityID: w.ID,
			SkillName:           r.Name,
			EffectiveMode:       w.Mode,
			MemberSet:           w.MemberSet,
			Enabled:             w.Enabled,
		})
	}
	return nil
}

func (d *delivery) collectPreloadSecretIDs(ctx context.Context, items []InstanceCapability, mcps []sqlc.McpServer, plugins []sqlc.AgentPlugin, enabled map[string]bool, blockHighRiskStdio bool) ([]string, error) {
	var ids []string
	addID := func(secretID string) {
		if secretID == "" || d.gwSecrets[secretID] {
			return
		}
		ids = append(ids, secretID)
	}

	visibleMCPs := map[string]InstanceCapability{}
	for _, it := range items {
		if it.Type == domain.CapabilityMCP {
			visibleMCPs[it.ID] = it
		}
	}
	if len(visibleMCPs) > 0 {
		winners := winningCapabilityIDs(items, domain.CapabilityMCP)
		for _, r := range mcps {
			it, ok := visibleMCPs[r.ID]
			if !ok || !it.Enabled || winners[strings.ToLower(strings.TrimSpace(r.Name))] != r.ID {
				continue
			}
			if !domain.ValidT3MCPServerName(r.Name) {
				continue
			}
			var cfg domain.MCPConfig
			if err := json.Unmarshal(r.Config, &cfg); err != nil {
				continue
			}
			if r.Kind == "stdio" && blockHighRiskStdio && mcpStdioIsHighRisk(r, cfg) {
				continue
			}
			if d.inst.PolicyGeneration == 0 && mcpNeedsProjection(r.ApplicableAgents, cfg.DisabledTools) {
				continue
			}
			if cfg.Remote.IsGatewayProxied() && !d.mcpGateway {
				continue
			}
			switch {
			case cfg.Stdio != nil:
				for _, v := range cfg.Stdio.Env {
					ok, err := d.allowedCapabilityEnv(ctx, v.Name)
					if err != nil {
						return nil, err
					}
					if !ok {
						continue
					}
					addID(v.SecretID)
				}
			case cfg.Remote.IsGatewayProxied():
				continue
			case cfg.Remote != nil:
				for _, h := range cfg.Remote.Headers {
					addID(h.SecretID)
				}
			}
		}
	}

	for _, r := range plugins {
		if !enabled[capKey(domain.CapabilityPlugin, r.ID)] || !r.CurrentVersionID.Valid {
			continue
		}
		var refs []PluginSecretRef
		if err := json.Unmarshal(r.SecretRefs, &refs); err != nil {
			continue
		}
		for _, ref := range refs {
			ok, err := d.allowedCapabilityEnv(ctx, ref.EnvName)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			addID(ref.SecretID)
		}
	}

	slices.Sort(ids)
	ids = slices.Compact(ids)
	return ids, nil
}

func (d *delivery) preloadSecrets(ctx context.Context, items []InstanceCapability, mcps []sqlc.McpServer, plugins []sqlc.AgentPlugin, enabled map[string]bool, blockHighRiskStdio bool) error {
	if !d.readiness.CanDeliverDirectMCPSecrets() {
		return nil
	}
	ids, err := d.collectPreloadSecretIDs(ctx, items, mcps, plugins, enabled, blockHighRiskStdio)
	if err != nil {
		return err
	}
	d.preloadedSecretIDs = make(map[string]struct{}, len(ids))
	d.preloadedSecrets = make(map[string]sqlc.Secret, len(ids))
	if len(ids) == 0 {
		return nil
	}
	rows, err := d.q.ListSecretsByIDs(ctx, sqlc.ListSecretsByIDsParams{
		TenantID: d.inst.TenantID,
		Ids:      ids,
	})
	if err != nil {
		return fmt.Errorf("load capability secrets: %w", err)
	}
	for _, id := range ids {
		d.preloadedSecretIDs[id] = struct{}{}
	}
	for _, row := range rows {
		d.preloadedSecrets[row.ID] = row
	}
	return nil
}

func (d *delivery) secretValue(ctx context.Context, secretID string) (string, string, bool, error) {
	if !d.readiness.CanDeliverDirectMCPSecrets() {
		d.skipped = append(d.skipped, secretID)
		return "", "", false, nil
	}
	if d.gwSecrets[secretID] {
		d.skipped = append(d.skipped, secretID)
		return "", "", false, nil
	}
	var sec sqlc.Secret
	if d.preloadedSecretIDs != nil && secretID == "" {
		d.skipped = append(d.skipped, secretID)
		return "", "", false, nil
	}
	if _, preloaded := d.preloadedSecretIDs[secretID]; preloaded {
		var ok bool
		sec, ok = d.preloadedSecrets[secretID]
		if !ok {
			d.skipped = append(d.skipped, secretID)
			return "", "", false, nil
		}
	} else {
		var err error
		sec, err = d.q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: d.inst.TenantID, ID: secretID})
		if errors.Is(err, pgx.ErrNoRows) {
			d.skipped = append(d.skipped, secretID)
			return "", "", false, nil
		}
		if err != nil {
			return "", "", false, fmt.Errorf("load capability secret %s: %w", secretID, err)
		}
	}
	usable := domain.SecretSelectable(sec.Purpose) && sec.Type != domain.SecretTypeAPIKey &&
		(sec.Scope == domain.SecretScopeTenant && domain.ProjectAllowed(sec.AllowedProjectIds, d.inst.ProjectID) ||
			sec.Scope == domain.SecretScopeProject && sec.ProjectID == d.inst.ProjectID)
	if !usable {
		d.skipped = append(d.skipped, secretID)
		return "", "", false, nil
	}
	if d.s.box == nil {
		return "", "", false, secret.ErrNotConfigured
	}
	v, err := openSecretValue(d.s.box, sec.TenantID, sec.ID, sec.ValueEnc, sec.BoundDestination, sec.AadVersion)
	if err != nil {
		return "", "", false, fmt.Errorf("decrypt secret %s: %w", sec.ID, err)
	}
	defer clear(v)
	d.secretIDs = append(d.secretIDs, sec.ID)
	ref := fmt.Sprintf("%s@%d", sec.ID, sec.ValueVersion)
	return string(v), ref, true, nil
}

func (d *delivery) values(ctx context.Context, vals []domain.MCPValue) ([]runtimeagent.MCPValue, error) {
	out := make([]runtimeagent.MCPValue, 0, len(vals))
	for _, v := range vals {
		if v.SecretID == "" {
			out = append(out, runtimeagent.MCPValue{Name: v.Name, Value: v.Value})
			continue
		}
		secret, ref, ok, err := d.secretValue(ctx, v.SecretID)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, runtimeagent.MCPValue{Name: v.Name, Value: v.Prefix + secret, Secret: true, SecretRef: ref})
		}
	}
	return out, nil
}

func (d *delivery) allowedCapabilityEnv(ctx context.Context, name string) (bool, error) {
	if domain.ValidEnvName(name) != nil {
		return false, nil
	}
	if domain.ModelEnvType(name) == "" {
		return true, nil
	}
	if !d.managedModelTypesLoaded {
		if d.secPolicyLoaded && d.secPolicy.AllModelEnvManaged() {
			d.managedModelTypes = slices.Clone(domain.ModelProviderTypes)
		} else {
			managed, err := managedModelTypes(ctx, d.q, d.inst)
			if err != nil {
				return false, err
			}
			d.managedModelTypes = managed
		}
		d.managedModelTypesLoaded = true
	}
	return domain.ValidBindingEnvName(name, d.managedModelTypes) == nil, nil
}

func (d *delivery) envValues(ctx context.Context, vals []domain.MCPValue) ([]runtimeagent.MCPValue, error) {
	filtered := make([]domain.MCPValue, 0, len(vals))
	for _, v := range vals {
		ok, err := d.allowedCapabilityEnv(ctx, v.Name)
		if err != nil {
			return nil, err
		}
		if !ok {
			if v.SecretID != "" {
				d.skipped = append(d.skipped, v.SecretID)
			}
			continue
		}
		filtered = append(filtered, v)
	}
	return d.values(ctx, filtered)
}

func (d *delivery) materializeMCP(ctx context.Context, cfg domain.MCPConfig, m *runtimeagent.MCPPayload) error {
	var err error
	switch {
	case cfg.Stdio != nil:
		m.Env, err = d.envValues(ctx, cfg.Stdio.Env)
	case m.GatewayProxy:
		m.URL = ""
	case cfg.Remote != nil:
		m.Headers, err = d.values(ctx, cfg.Remote.Headers)
	}
	return err
}

func (d *delivery) plugins(ctx context.Context, enabled map[string]bool, rows []sqlc.AgentPlugin, out *runtimeagent.Capabilities) error {
	kept := make([]sqlc.AgentPlugin, 0, len(rows))
	for _, r := range rows {
		if enabled[capKey(domain.CapabilityPlugin, r.ID)] && r.CurrentVersionID.Valid {
			kept = append(kept, r)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	var pkgs map[string]sqlc.ListAgentPluginPackagesRow
	if d.pluginPkgsLoaded {
		pkgs = d.pluginPkgs
	} else {
		ids := make([]string, len(kept))
		for i, r := range kept {
			ids[i] = r.CurrentVersionID.String
		}
		pkgRows, err := d.q.ListAgentPluginPackages(ctx, sqlc.ListAgentPluginPackagesParams{TenantID: d.inst.TenantID, Ids: ids})
		if err != nil {
			return fmt.Errorf("load plugin packages: %w", err)
		}
		pkgs = make(map[string]sqlc.ListAgentPluginPackagesRow, len(pkgRows))
		for _, p := range pkgRows {
			pkgs[p.ID] = p
		}
	}
	for _, r := range kept {
		pkg, ok := pkgs[r.CurrentVersionID.String]
		if !ok {
			return fmt.Errorf("load plugin %s package: %w", r.ID, pgx.ErrNoRows)
		}
		var manifest capability.Manifest
		if err := json.Unmarshal(pkg.Manifest, &manifest); err != nil {
			return fmt.Errorf("decode plugin %s manifest: %w", r.ID, err)
		}
		var refs []PluginSecretRef
		if err := json.Unmarshal(r.SecretRefs, &refs); err != nil {
			return fmt.Errorf("decode plugin %s secret refs: %w", r.ID, err)
		}
		p := runtimeagent.PluginPayload{Plugin: capsync.Plugin{
			ID: r.ID, Name: r.Name, Agent: r.Agent, Tag: capsync.PluginTag(manifest.Version, pkg.Version), Zip: pkg.Content,
		}}
		var available []PluginSecretRef
		var versions map[string]string
		for _, ref := range refs {
			ok, err := d.allowedCapabilityEnv(ctx, ref.EnvName)
			if err != nil {
				return err
			}
			if !ok {
				d.skipped = append(d.skipped, ref.SecretID)
				continue
			}
			v, version, ok, err := d.secretValue(ctx, ref.SecretID)
			if err != nil {
				return err
			}
			if ok {
				available = append(available, ref)
				if p.Env == nil {
					p.Env = map[string]string{}
					versions = map[string]string{}
				}
				p.Env[ref.EnvName] = v
				versions[ref.EnvName] = version
			}
		}
		if err := checkRequiredPluginSecrets(manifest.Env, available); err != nil {
			d.skippedPlugins = append(d.skippedPlugins, r.ID)
			continue
		}
		if len(versions) != 0 {
			if d.pluginSecretRefs == nil {
				d.pluginSecretRefs = make(map[string]map[string]string)
			}
			d.pluginSecretRefs[r.ID] = versions
		}
		if sum, ok := parsePersistedSHA256(pkg.Sha256); ok {
			if d.pluginZipSHA256 == nil {
				d.pluginZipSHA256 = make(map[string][]byte, len(kept))
			}
			d.pluginZipSHA256[r.ID] = sum
		}
		out.Plugins = append(out.Plugins, p)
	}
	return nil
}

func (d *delivery) instructions(enabled map[string]bool, rows []sqlc.Instruction, out *runtimeagent.Capabilities) {
	for _, r := range rows {
		if !enabled[capKey(domain.CapabilityInstruction, r.ID)] {
			continue
		}
		out.Instructions = append(out.Instructions, capsync.Instruction{
			ID:      r.ID,
			Name:    r.Name,
			Agents:  r.ApplicableAgents,
			Content: r.Content,
		})
	}
}

func selectWinningSubagents(items []InstanceCapability, rows map[string]*sqlc.Subagent) []capsync.Subagent {
	if len(rows) == 0 {
		return nil
	}
	targets := make(map[string][]string)
	var eligible []InstanceCapability
	for _, agent := range domain.SupportedAgents {
		if !capsync.SupportsSubagents(agent) {
			continue
		}
		eligible = eligible[:0]
		for _, item := range items {
			if item.Type != domain.CapabilitySubagent || !item.Enabled {
				continue
			}
			agents := rows[item.ID].ApplicableAgents
			if len(agents) == 0 || slices.Contains(agents, agent) {
				eligible = append(eligible, item)
			}
		}
		for _, id := range winningCapabilityIDs(eligible, domain.CapabilitySubagent) {
			targets[id] = append(targets[id], agent)
		}
	}

	out := make([]capsync.Subagent, 0, len(targets))
	for i := range items {
		item := &items[i]
		if item.Type != domain.CapabilitySubagent {
			continue
		}
		agents := targets[item.ID]
		item.Enabled = len(agents) > 0
		if !item.Enabled {
			continue
		}
		r := rows[item.ID]
		out = append(out, capsync.Subagent{
			ID: r.ID, Name: item.Name, Agents: agents,
			Description: r.Description, Model: r.Model, Effort: r.Effort, Tools: r.Tools, Prompt: r.Prompt,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
