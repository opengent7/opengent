package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func (s *ModelGatewayService) dedicatedPrecheck(attestation, name, inferenceURL, managementURL string) error {
	if !domain.ValidDedicatedAttestation(attestation, name) {
		return invalidArgument("dedicated_attestation", errors.New("type the connection's name to confirm that the backend serves this tenant only"))
	}
	if s.bundledHost(domain.BackendHostKey(inferenceURL), domain.BackendHostKey(managementURL)) {
		return errs.New(errs.CodeModelGatewayDedicatedNotAllowed, "the connection points at the backend bundled with the platform").
			WithDetails(map[string]any{"reason": domain.GatewayManagementProbeBundledBackend})
	}
	return nil
}

func (s *ModelGatewayService) dedicatedAllowed(ctx context.Context, q *sqlc.Queries, tenantID, pluginKey, inferenceURL, managementURL string) error {
	row, err := q.GetTenantModelGatewayPluginState(ctx, sqlc.GetTenantModelGatewayPluginStateParams{TenantID: tenantID, PluginKey: pluginKey})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if !row.AllowDedicatedManagement {
		return errs.New(errs.CodeModelGatewayDedicatedNotAllowed, "the platform does not allow dedicated management for this plugin").
			WithDetails(map[string]any{"reason": "platform_disallowed", "plugin_key": pluginKey})
	}
	var keys []string
	for _, k := range []string{domain.BackendHostKey(inferenceURL), domain.BackendHostKey(managementURL)} {
		if k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	shared, err := s.backendShared(ctx, tenantID, keys)
	if err != nil {
		return err
	}
	if shared {
		return errs.New(errs.CodeModelGatewayBackendShared, "a connection of another tenant points at the same backend")
	}
	return nil
}

type ProviderDeletion struct {
	ManagedKeys gateway.KeyCleanupOutcome
}

// 删托管 Key 须先于删连接（依赖凭据），此前先加锁复核无轮换并停用连接以防继续承接流量。
// 删除连接时会自动从引用该连接的路由组解绑成员：有可用剩余成员的已发布路由组将自动重新发布，否则自动停用。
func (s *ModelGatewayService) DeleteProvider(ctx context.Context, id string, deleteManagedKeys bool) (*ProviderDeletion, error) {
	var out *ProviderDeletion
	if deleteManagedKeys {
		res, err := s.cleanupManagedKeys(ctx, id)
		if err != nil {
			return nil, err
		}
		out = &ProviderDeletion{ManagedKeys: res}
	}
	// Best-effort upstream OAuth revocation before deleting a native subscription provider.
	type subRevokeItem struct {
		tenantID, upstream, accountID, secretID string
		tokenVer                                int64
	}
	var toRevoke []subRevokeItem
	_ = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, id, false)
		if err != nil || !domain.IsSubscriptionUpstreamProvider(p.UpstreamProvider) {
			return nil
		}
		rows, err := q.ListModelGatewayAccounts(ctx, sqlc.ListModelGatewayAccountsParams{
			TenantID: tenantID, ProviderID: id, PageLimit: 200,
		})
		if err != nil {
			return nil
		}
		for _, r := range rows {
			toRevoke = append(toRevoke, subRevokeItem{
				tenantID: tenantID, upstream: p.UpstreamProvider,
				accountID: r.ModelGatewayAccount.ID, secretID: r.ModelGatewayAccount.SecretID.String,
				tokenVer: r.ModelGatewayAccount.TokenVersion,
			})
		}
		return nil
	})
	for _, item := range toRevoke {
		s.bestEffortRevokeAccountToken(ctx, item.tenantID, item.upstream, item.accountID, item.tokenVer, item.secretID)
	}
	err := s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		cur, err := loadGatewayProvider(ctx, q, tenantID, id, true)
		if err != nil {
			return err
		}
		return s.deleteProviderTx(ctx, q, tenantID, userID, cur, deleteManagedKeys, out)
	})
	if err != nil {
		return nil, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return out, nil
}

func (s *ModelGatewayService) deleteProviderTx(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID, userID string,
	cur sqlc.ModelGatewayProvider,
	deleteManagedKeys bool,
	managedOut *ProviderDeletion,
) error {
	id := cur.ID
	detached, err := detachFromRouteGroupsTx(
		ctx, q, s.clock, s.audit, tenantID, userID, "provider_deleted",
		func(m domain.RouteMember) bool { return m.ProviderID == id },
		func(dm *domain.DecisionModelConfig) bool { return dm != nil && dm.ProviderID == id },
	)
	if err != nil {
		return err
	}
	policiesCleaned, err := cleanupPoliciesForDeletedProviderTx(ctx, q, s.audit, tenantID, id)
	if err != nil {
		return err
	}
	if _, err := q.DeleteModelContinuationBindingsForProvider(ctx, sqlc.DeleteModelContinuationBindingsForProviderParams{
		TenantID: tenantID, ProviderID: id,
	}); err != nil {
		return err
	}
	secrets, err := q.ListModelGatewayAccountSecretIDs(ctx, sqlc.ListModelGatewayAccountSecretIDsParams{TenantID: tenantID, ProviderID: id})
	if err != nil {
		return err
	}
	secrets = append(secrets, cur.InferenceSecretID.String, cur.ManagementSecretID.String)
	if _, err := q.DeleteModelGatewayProvider(ctx, sqlc.DeleteModelGatewayProviderParams{TenantID: tenantID, ID: id}); err != nil {
		return err
	}
	if err := s.deleteGatewaySecrets(ctx, q, tenantID, secrets...); err != nil {
		return err
	}
	params := map[string]any{"plugin_key": cur.PluginKey, "name": cur.Name, "delete_managed_keys": deleteManagedKeys}
	if len(detached) > 0 {
		params["detached_route_groups"] = detachedRouteGroupsAuditParam(detached)
	}
	if policiesCleaned > 0 {
		params["policies_cleaned"] = policiesCleaned
	}
	if managedOut != nil {
		params["managed_keys_deleted"], params["managed_keys_failed"] = managedOut.ManagedKeys.Deleted, managedOut.ManagedKeys.Failed
	}
	return s.audit.Record(ctx, q, audit.Entry{
		Action: "deleteModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id, Params: params,
	})
}

// 在删连接前经 Gateway 尽力清理托管 Key；清理结果单独记审计，即使后续删连接失败也能留痕。
func (s *ModelGatewayService) cleanupManagedKeys(ctx context.Context, id string) (gateway.KeyCleanupOutcome, error) {
	sc, pr, err := scopeAndPrincipal(ctx)
	if err != nil {
		return gateway.KeyCleanupOutcome{}, err
	}
	if err := authz.CanTenant(pr, authz.ModelGatewayManage); err != nil {
		return gateway.KeyCleanupOutcome{}, fmt.Errorf("model gateway: %w", err)
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: pr.UserID}
	var capability domain.ConnectionCapability
	var dedicated bool
	var keys []string
	deletable := func(q *sqlc.Queries) error {
		if _, err := q.GetActiveModelGatewayOperation(ctx, sqlc.GetActiveModelGatewayOperationParams{TenantID: sc.TenantID, ProviderID: id}); err == nil {
			return errs.New(errs.CodeOperationPending, "a key rotation of this connection is in progress")
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		p, err := loadGatewayProvider(ctx, q, sc.TenantID, id, false)
		if err != nil {
			return err
		}
		if err := deletable(q); err != nil {
			return err
		}
		// Evaluate capability as active so connections disabled prior to deletion can still clean up managed keys.
		p.Status = domain.GatewayStatusActive
		capability, dedicated, keys, err = s.tokensIssue(ctx, q, sc.TenantID, p)
		return err
	}); err != nil {
		return gateway.KeyCleanupOutcome{}, fmt.Errorf("model gateway: %w", err)
	}
	if capability.Status != domain.GatewayCapabilitySupported {
		return gateway.KeyCleanupOutcome{}, capabilityUnavailable(capability.Reason)
	}
	if dedicated {
		shared, err := s.backendShared(ctx, sc.TenantID, keys)
		if err != nil {
			return gateway.KeyCleanupOutcome{}, err
		}
		if shared {
			return gateway.KeyCleanupOutcome{}, capabilityUnavailable(domain.GatewayManagementProbeSharedBackend)
		}
	}
	if s.manager == nil {
		return gateway.KeyCleanupOutcome{}, errGatewayTestUnavailable
	}
	disabled := false
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if _, err := loadGatewayProvider(ctx, q, sc.TenantID, id, true); err != nil {
			return err
		}
		if err := deletable(q); err != nil {
			return err
		}
		n, err := q.DisableModelGatewayProviderForDeletion(ctx, sqlc.DisableModelGatewayProviderForDeletionParams{TenantID: sc.TenantID, ID: id})
		disabled = n > 0
		return err
	}); err != nil {
		return gateway.KeyCleanupOutcome{}, fmt.Errorf("model gateway: %w", err)
	}
	res, err := s.manager.ManageModelConnection(ctx, gateway.ManagementRequest{
		ConnectionTestRequest: gateway.ConnectionTestRequest{TenantID: sc.TenantID, ProviderID: id},
		Op:                    domain.GatewayManageTokensCleanup, Dedicated: dedicated,
	})
	callErr := gatewayCallError(err)
	out := gateway.KeyCleanupOutcome{Code: res.ErrorClass}
	if res.Cleanup != nil {
		out = *res.Cleanup
	}
	params := map[string]any{"deleted": out.Deleted, "failed": out.Failed, "disabled_for_deletion": disabled}
	if out.Code != "" {
		params["error_code"] = out.Code
	}
	entry := audit.Entry{Action: "cleanupModelGatewayProviderManagedKeys", ResourceType: "model_gateway_provider", ResourceID: id, Params: params}
	if callErr != nil {
		params = map[string]any{"disabled_for_deletion": disabled, "error_code": "gateway_unavailable"}
		entry.Params, entry.Result = params, audit.ResultFailure
	}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error { return s.audit.Record(ctx, q, entry) }); err != nil {
		return gateway.KeyCleanupOutcome{}, fmt.Errorf("model gateway: %w", err)
	}
	if callErr != nil {
		return gateway.KeyCleanupOutcome{}, callErr
	}
	return out, nil
}
