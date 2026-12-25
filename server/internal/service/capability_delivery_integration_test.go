//go:build integration

package service

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCapabilityDeliveryConcurrentManagedRevision(t *testing.T) {
	ctx := t.Context()
	db, logger := startServicePG(t)
	tenantID, otherTenant, projectID, ownerID, _, runtimeID := seedServiceFixture(t, db)
	scope := store.Scope{TenantID: tenantID}
	instID := ids.New(ids.Instance)
	var inst sqlc.AgentInstance
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID, Name: "managed-revision",
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: runtimeID, Image: "registry.example.com/runtime:test", SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		var err error
		inst, err = q.AllocateInstanceT3MigrationConfigSeq(ctx, sqlc.AllocateInstanceT3MigrationConfigSeqParams{
			TenantID: tenantID, ID: instID, EnableProjection: true, UnverifiedRuntimeID: runtimeID,
		})
		return err
	}))
	require.Positive(t, inst.PolicyGeneration)
	svc := NewCapabilityService(db, audit.NewRecorder(clock.Real{}), newTestSecretBox(t), nil, logger)
	foreign := inst
	foreign.TenantID = otherTenant
	_, err := svc.InstancePayloadWithReadiness(ctx, foreign, true, domain.SecretDeliveryReadiness{})
	require.ErrorIs(t, err, pgx.ErrNoRows)

	for i, allow := range []bool{true, false, true} {
		policy := domain.DefaultSecurityPolicy()
		policy.AllowMemberCapabilities = allow
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			return q.SetTenantSecurityPolicy(ctx, sqlc.SetTenantSecurityPolicyParams{ID: tenantID, SecurityPolicy: policy.JSON()})
		}))
		before := inst
		var batch errgroup.Group
		var results [8]*runtimeagent.Capabilities
		for j := range results {
			batch.Go(func() error {
				caps, err := svc.InstancePayloadWithReadiness(ctx, before, true, domain.SecretDeliveryReadiness{})
				results[j] = caps
				return err
			})
		}
		require.NoError(t, batch.Wait())
		var audits []sqlc.AuditLog
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instID})
			if err != nil {
				return err
			}
			audits, err = q.ListAuditLogsPage(ctx, sqlc.ListAuditLogsPageParams{
				TenantID: text(tenantID), Action: text("setInstanceCapabilityDesired"), ResourceID: text(instID), PageLimit: 10,
			})
			return err
		}))
		require.Len(t, audits, i+1)
		require.Zero(t, inst.CapabilitySyncRevision)
		require.Greater(t, inst.CapabilityDesiredRevision, before.CapabilityDesiredRevision)
		for _, caps := range results {
			require.Equal(t, !allow, caps.ManagedOnly)
			require.Equal(t, inst.CapabilityDesiredRevision, caps.Revision)
		}
	}
}
