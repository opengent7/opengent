package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/magpieplugin"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func safeHTTPSWebsite(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 1000 {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return u.String()
}

func scrubPluginErrMsg(raw, fallback string) string {
	clean := native.ScrubErrorDetail([]byte(strings.TrimSpace(raw)))
	if clean == "" {
		return fallback
	}
	return clean
}

type MagpiePluginRuntimeClient interface {
	InstallProviderPlugin(ctx context.Context, req gateway.ProviderPluginInstallRequest) (gateway.ProviderPluginInspectResponse, error)
	InspectProviderPlugin(ctx context.Context, req gateway.ProviderPluginInspectRequest) (gateway.ProviderPluginInspectResponse, error)
	StartProviderPluginOAuth(ctx context.Context, req gateway.ProviderPluginOAuthStartRequest) (magpieplugin.OAuthStartResult, error)
	FinishProviderPluginOAuth(ctx context.Context, req gateway.ProviderPluginOAuthFinishRequest) (magpieplugin.AuthCallbackResult, error)
	ProviderPluginAPIKey(ctx context.Context, req gateway.ProviderPluginAPIKeyRequest) (magpieplugin.AuthCallbackResult, error)
}

type ModelGatewayProviderPluginService struct {
	store   Store
	audit   *audit.Recorder
	box     *secret.Box
	mg      *ModelGatewayService
	runtime MagpiePluginRuntimeClient
	catalog *magpieplugin.CatalogClient
}

func NewModelGatewayProviderPluginService(
	s Store,
	rec *audit.Recorder,
	box *secret.Box,
	mg *ModelGatewayService,
	runtime MagpiePluginRuntimeClient,
	catalogURL string,
) *ModelGatewayProviderPluginService {
	return &ModelGatewayProviderPluginService{
		store:   s,
		audit:   rec,
		box:     box,
		mg:      mg,
		runtime: runtime,
		catalog: magpieplugin.NewCatalogClient(catalogURL, nil),
	}
}

func requireMagpieProviderPluginsD129(ctx context.Context, q *sqlc.Queries, tenantID, spec, integrity string) (domain.ProviderPluginAdmission, error) {
	return requireMagpieProviderPluginsAdmissionD129(ctx, q, tenantID, spec, integrity, true)
}

func requireMagpieProviderPluginsSpecD129(ctx context.Context, q *sqlc.Queries, tenantID, spec string) (domain.ProviderPluginAdmission, error) {
	return requireMagpieProviderPluginsAdmissionD129(ctx, q, tenantID, spec, "", false)
}

func requireMagpieProviderPluginsAdmissionD129(ctx context.Context, q *sqlc.Queries, tenantID, spec, integrity string, requireIntegrity bool) (domain.ProviderPluginAdmission, error) {
	plat, err := modelGatewaySettings(ctx, q)
	if err != nil {
		return domain.ProviderPluginAdmission{}, err
	}
	pol, err := loadSecurityPolicy(ctx, q, tenantID)
	if err != nil {
		return domain.ProviderPluginAdmission{}, err
	}
	if spec == "" {
		if !plat.AllowProviderPlugins {
			return domain.ProviderPluginAdmission{}, errs.New(errs.CodeProviderPluginNotAllowed, "magpie provider plugins are disabled at platform level (enable allow_provider_plugins under D-129 platform model gateway settings)").
				WithDetails(map[string]any{"reason": "platform_disabled"})
		}
		if !pol.ModelGatewayProviderPlugins {
			return domain.ProviderPluginAdmission{}, errs.New(errs.CodeProviderPluginNotAllowed, "magpie provider plugins are disabled for this tenant (enable model_gateway_provider_plugins in Model Gateway settings)").
				WithDetails(map[string]any{"reason": "tenant_disabled"})
		}
		return domain.ProviderPluginAdmission{Allowed: true}, nil
	}
	var res domain.ProviderPluginAdmission
	if requireIntegrity {
		res = domain.EvaluateProviderPluginAdmission(spec, integrity, plat, pol.ModelGatewayD129Switches)
	} else {
		res = domain.EvaluateProviderPluginSpecAdmission(spec, plat, pol.ModelGatewayD129Switches)
	}
	if res.Allowed {
		return res, nil
	}
	switch res.Reason {
	case "platform_disabled":
		return res, errs.New(errs.CodeProviderPluginNotAllowed, "magpie provider plugins are disabled at platform level (enable allow_provider_plugins under D-129 platform model gateway settings)").
			WithDetails(map[string]any{"reason": "platform_disabled"})
	case "tenant_disabled":
		return res, errs.New(errs.CodeProviderPluginNotAllowed, "magpie provider plugins are disabled for this tenant (enable model_gateway_provider_plugins in Model Gateway settings)").
			WithDetails(map[string]any{"reason": "tenant_disabled"})
	case "integrity_mismatch":
		return res, errs.New(errs.CodeProviderPluginNotAllowed, "resolved provider plugin digest does not match any tenant-approved integrity digest").
			WithDetails(map[string]any{"field": "integrity", "reason": "integrity_mismatch"})
	default:
		return res, errs.New(errs.CodeProviderPluginNotAllowed, "this provider plugin spec is not allowed by platform allowlist or tenant subscription plugin approval").
			WithDetails(map[string]any{"field": "spec", "reason": "allowlist"})
	}
}

type subscriptionPluginRevocationCounts struct {
	DisabledPlugins      int64
	DisabledProviders    int64
	PurgedOAuthAccounts  int64
	PurgedOAuthSecrets   int64
	RevokedEvalApprovals int64
	BlockedEvalTrials    int64
}

func (c subscriptionPluginRevocationCounts) any() bool {
	return c.DisabledPlugins > 0 || c.DisabledProviders > 0 || c.PurgedOAuthAccounts > 0 || c.PurgedOAuthSecrets > 0 ||
		c.RevokedEvalApprovals > 0 || c.BlockedEvalTrials > 0
}

func revokeActiveEvalApprovalsForPluginTx(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID, pluginID, revokedBy, reason string,
) (revokedApprovals, blockedTrials int64, err error) {
	if strings.TrimSpace(reason) == "" {
		reason = domain.EvalBlockReasonApprovalRevoked
	}
	revokedRows, err := q.RevokeActivePluginEvalApprovalsForPlugin(ctx, sqlc.RevokeActivePluginEvalApprovalsForPluginParams{
		TenantID:     tenantID,
		PluginID:     pluginID,
		RevokedBy:    revokedBy,
		RevokeReason: reason,
	})
	if err != nil {
		return 0, 0, err
	}
	if len(revokedRows) == 0 {
		return 0, 0, nil
	}
	approvalIDs := make([]string, 0, len(revokedRows))
	for _, r := range revokedRows {
		approvalIDs = append(approvalIDs, r.ID)
	}
	blocked, err := q.BlockActiveEvalTrialsForApprovals(ctx, sqlc.BlockActiveEvalTrialsForApprovalsParams{
		TenantID:    tenantID,
		ApprovalIds: approvalIDs,
		BlockReason: reason,
	})
	if err != nil {
		return int64(len(revokedRows)), 0, err
	}
	return int64(len(revokedRows)), blocked, nil
}

func revokeSinglePluginTx(ctx context.Context, q *sqlc.Queries, tenantID, pluginID string, out *subscriptionPluginRevocationCounts) error {
	disabledPlugins, err := q.DisableTenantProviderPlugin(ctx, sqlc.DisableTenantProviderPluginParams{TenantID: tenantID, ID: pluginID})
	if err != nil {
		return err
	}
	out.DisabledPlugins += disabledPlugins
	disabledProviders, err := q.DisableModelGatewayProviderByPlugin(ctx, sqlc.DisableModelGatewayProviderByPluginParams{TenantID: tenantID, PluginID: pluginID})
	if err != nil {
		return err
	}
	out.DisabledProviders += disabledProviders
	revokedApprovals, blockedTrials, err := revokeActiveEvalApprovalsForPluginTx(ctx, q, tenantID, pluginID, "system:policy_revocation", domain.EvalBlockReasonApprovalRevoked)
	if err != nil {
		return err
	}
	out.RevokedEvalApprovals += revokedApprovals
	out.BlockedEvalTrials += blockedTrials
	deletedAccounts, err := q.DeleteOAuthAccountsForMagpiePluginReturningSecrets(ctx, sqlc.DeleteOAuthAccountsForMagpiePluginReturningSecretsParams{
		TenantID: tenantID,
		PluginID: pluginID,
	})
	if err != nil {
		return err
	}
	out.PurgedOAuthAccounts += int64(len(deletedAccounts))
	for _, acc := range deletedAccounts {
		if acc.SecretID == "" {
			continue
		}
		purged, err := q.DeleteModelGatewaySecret(ctx, sqlc.DeleteModelGatewaySecretParams{TenantID: tenantID, ID: acc.SecretID})
		if err != nil {
			return err
		}
		out.PurgedOAuthSecrets += purged
	}
	return nil
}

func revokeDisallowedSubscriptionPluginsForTenantTx(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID string,
	plat domain.ModelGatewaySettings,
	tenantSwitches domain.ModelGatewayD129Switches,
) (subscriptionPluginRevocationCounts, error) {
	var counts subscriptionPluginRevocationCounts
	rows, err := q.ListTenantProviderPlugins(ctx, tenantID)
	if err != nil {
		return counts, err
	}
	for _, row := range rows {
		if !domain.IsUnapprovedSubscriptionPluginSpec(row.Spec) {
			continue
		}
		if domain.EvaluateProviderPluginAdmission(row.Spec, row.PackageDigest, plat, tenantSwitches).Allowed {
			continue
		}
		if err := revokeSinglePluginTx(ctx, q, tenantID, row.ID, &counts); err != nil {
			return counts, err
		}
	}
	return counts, nil
}

func revokeDisallowedSubscriptionPluginsPlatformTx(
	ctx context.Context,
	q *sqlc.Queries,
	plat domain.ModelGatewaySettings,
) (subscriptionPluginRevocationCounts, error) {
	var counts subscriptionPluginRevocationCounts
	rows, err := q.ListAllInstalledProviderPlugins(ctx)
	if err != nil {
		return counts, err
	}
	polCache := make(map[string]domain.ModelGatewayD129Switches)
	for _, row := range rows {
		if !domain.IsUnapprovedSubscriptionPluginSpec(row.Spec) {
			continue
		}
		sw, ok := polCache[row.TenantID]
		if !ok {
			pol, perr := loadSecurityPolicy(ctx, q, row.TenantID)
			if perr != nil {
				return counts, perr
			}
			sw = pol.ModelGatewayD129Switches
			polCache[row.TenantID] = sw
		}
		if domain.EvaluateProviderPluginAdmission(row.Spec, row.PackageDigest, plat, sw).Allowed {
			continue
		}
		if err := revokeSinglePluginTx(ctx, q, row.TenantID, row.ID, &counts); err != nil {
			return counts, err
		}
	}
	return counts, nil
}

func mapProviderPluginRow(r sqlc.ModelGatewayProviderPlugin) domain.MagpieProviderPlugin {
	out := domain.MagpieProviderPlugin{
		ID:                  r.ID,
		TenantID:            r.TenantID,
		Spec:                r.Spec,
		PackageName:         r.PackageName,
		ResolvedVersion:     r.ResolvedVersion,
		PackageDigest:       r.PackageDigest,
		ProviderID:          r.ProviderID,
		DisplayName:         r.DisplayName,
		Website:             r.Website,
		DefaultNPM:          r.DefaultNpm,
		DefaultAPIURL:       r.DefaultApiUrl,
		Status:              r.Status,
		LastError:           r.LastError,
		AuthMethods:         []domain.PluginAuthMethod{},
		PluginOptionsSchema: []domain.PluginOptionSchema{},
		PluginOptions:       map[string]bool{},
		DiscoveredModels:    []domain.PluginDiscoveredModel{},
		InstalledAt:         r.InstalledAt.Time.UTC(),
		SyncedAt:            timePtr(r.SyncedAt),
		UpdatedAt:           r.UpdatedAt.Time.UTC(),
	}
	if len(r.AuthMethods) > 0 {
		_ = json.Unmarshal(r.AuthMethods, &out.AuthMethods)
	}
	if len(r.PluginOptionsSchema) > 0 {
		_ = json.Unmarshal(r.PluginOptionsSchema, &out.PluginOptionsSchema)
	}
	if len(r.PluginOptions) > 0 {
		_ = json.Unmarshal(r.PluginOptions, &out.PluginOptions)
	}
	if len(r.DiscoveredModels) > 0 {
		_ = json.Unmarshal(r.DiscoveredModels, &out.DiscoveredModels)
	}
	if len(r.Capabilities) > 0 {
		_ = json.Unmarshal(r.Capabilities, &out.Capabilities)
	}
	return out
}

type ProviderPluginCatalogResponse struct {
	Items         []domain.MagpiePluginCatalogEntry
	RemoteLoaded  bool
	D129Platform  bool
	D129Tenant    bool
	D129Effective bool
}

func (s *ModelGatewayProviderPluginService) ListCatalog(ctx context.Context, query string) (ProviderPluginCatalogResponse, error) {
	var (
		plat domain.ModelGatewaySettings
		pol  domain.SecurityPolicy
		rows []sqlc.ModelGatewayProviderPlugin
	)
	err := withGatewayReadBatch(ctx, s.store, authz.ModelGatewayManage,
		func(q *sqlc.Queries, _, _ string) error {
			got, err := modelGatewaySettings(ctx, q)
			if err != nil {
				return err
			}
			plat = got
			return nil
		},
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := loadSecurityPolicy(ctx, q, tenantID)
			if err != nil {
				return err
			}
			pol = got
			return nil
		},
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := q.ListTenantProviderPlugins(ctx, tenantID)
			if err != nil {
				return err
			}
			rows = got
			return nil
		},
	)
	if err != nil {
		return ProviderPluginCatalogResponse{}, fmt.Errorf("provider plugin catalog: %w", err)
	}
	installedBySpec := make(map[string]string, len(rows))
	for _, r := range rows {
		installedBySpec[r.Spec] = r.ID
	}
	resp := ProviderPluginCatalogResponse{
		D129Platform:  plat.AllowProviderPlugins,
		D129Tenant:    pol.ModelGatewayProviderPlugins,
		D129Effective: plat.AllowProviderPlugins && pol.ModelGatewayProviderPlugins,
	}
	items, remote := s.catalog.List(ctx, query)
	filtered := make([]domain.MagpiePluginCatalogEntry, 0, len(items))
	for _, it := range items {
		evalPlat := plat
		evalPlat.AllowProviderPlugins = true
		evalTen := pol.ModelGatewayD129Switches
		evalTen.ModelGatewayProviderPlugins = true
		it.Allowed = domain.EvaluateProviderPluginSpecAdmission(it.Spec, evalPlat, evalTen).Allowed
		if id, ok := installedBySpec[it.Spec]; ok {
			it.Installed = true
			it.PluginID = id
		}
		if domain.IsUnapprovedSubscriptionPluginSpec(it.Spec) && !it.Allowed && !it.Installed {
			continue
		}
		filtered = append(filtered, it)
	}
	resp.Items = filtered
	resp.RemoteLoaded = remote
	return resp, nil
}

func (s *ModelGatewayProviderPluginService) ListInstalled(ctx context.Context) ([]domain.MagpieProviderPlugin, bool, bool, error) {
	var (
		plat      domain.ModelGatewaySettings
		pol       domain.SecurityPolicy
		rows      []sqlc.ModelGatewayProviderPlugin
		approvals []sqlc.PluginEvalApproval
	)
	err := withGatewayReadBatch(ctx, s.store, authz.ModelGatewayManage,
		func(q *sqlc.Queries, _, _ string) error {
			got, err := modelGatewaySettings(ctx, q)
			if err != nil {
				return err
			}
			plat = got
			return nil
		},
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := loadSecurityPolicy(ctx, q, tenantID)
			if err != nil {
				return err
			}
			pol = got
			return nil
		},
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := q.ListTenantProviderPlugins(ctx, tenantID)
			if err != nil {
				return err
			}
			rows = got
			return nil
		},
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := q.ListActivePluginEvalApprovalsForTenant(ctx, tenantID)
			if err != nil {
				return err
			}
			approvals = got
			return nil
		},
	)
	if err != nil {
		return nil, false, false, fmt.Errorf("list provider plugins: %w", err)
	}
	activeByKey := make(map[string]domain.PluginEvalApproval, len(approvals))
	for _, a := range approvals {
		key := a.PluginID + "\x00" + a.IntegrityDigest
		if _, exists := activeByKey[key]; !exists {
			activeByKey[key] = mapPluginEvalApprovalRow(a)
		}
	}
	items := make([]domain.MagpieProviderPlugin, 0, len(rows))
	for _, r := range rows {
		item := mapProviderPluginRow(r)
		if item.PackageDigest != "" {
			if appr, ok := activeByKey[item.ID+"\x00"+item.PackageDigest]; ok {
				cp := appr
				item.ActiveEvalApproval = &cp
			}
		}
		items = append(items, item)
	}
	return items, plat.AllowProviderPlugins, pol.ModelGatewayProviderPlugins, nil
}

func (s *ModelGatewayProviderPluginService) GetInstalled(ctx context.Context, id string) (domain.MagpieProviderPlugin, error) {
	var row sqlc.ModelGatewayProviderPlugin
	err := withGatewayReadBatch(ctx, s.store, authz.ModelGatewayManage,
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{TenantID: tenantID, ID: id})
			if err != nil {
				return notFoundOr(err, "model gateway provider plugin")
			}
			row = got
			return nil
		},
	)
	if err != nil {
		return domain.MagpieProviderPlugin{}, fmt.Errorf("get provider plugin %s: %w", id, err)
	}
	out := mapProviderPluginRow(row)
	if row.PackageDigest == "" {
		return out, nil
	}
	var (
		appr    sqlc.PluginEvalApproval
		hasAppr bool
	)
	err = withGatewayReadBatch(ctx, s.store, authz.ModelGatewayManage,
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := q.GetActivePluginEvalApproval(ctx, sqlc.GetActivePluginEvalApprovalParams{
				TenantID:        tenantID,
				PluginID:        row.ID,
				IntegrityDigest: row.PackageDigest,
			})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				return err
			}
			appr = got
			hasAppr = true
			return nil
		},
	)
	if err != nil {
		return domain.MagpieProviderPlugin{}, fmt.Errorf("get provider plugin %s: %w", id, err)
	}
	if hasAppr {
		mapped := mapPluginEvalApprovalRow(appr)
		out.ActiveEvalApproval = &mapped
	}
	return out, nil
}

type InstallProviderPluginInput struct {
	Spec    string
	Options map[string]bool
}

func (s *ModelGatewayProviderPluginService) Install(ctx context.Context, in InstallProviderPluginInput) (domain.MagpieProviderPlugin, error) {
	spec, err := domain.ValidateMagpiePluginSpec(in.Spec)
	if err != nil {
		return domain.MagpieProviderPlugin{}, invalidArgument("spec", err)
	}
	opts, err := domain.ValidateMagpiePluginOptions(in.Options)
	if err != nil {
		return domain.MagpieProviderPlugin{}, invalidArgument("plugin_options", err)
	}
	var tenantID string
	var expectedDigest string
	var expectedDigests []string
	var viaTenantApproval bool
	err = withGatewayAction(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tid, _ string) error {
		tenantID = tid
		preAdm, err := requireMagpieProviderPluginsSpecD129(ctx, q, tid, spec)
		if err != nil {
			return err
		}
		if preAdm.ViaTenantApproval {
			viaTenantApproval = true
			if preAdm.MatchedApproval != nil {
				expectedDigest = strings.TrimSpace(preAdm.MatchedApproval.Integrity)
			}
			expectedDigests = preAdm.MatchedIntegrities
		}
		if _, err := q.GetTenantProviderPluginBySpec(ctx, sqlc.GetTenantProviderPluginBySpecParams{TenantID: tid, Spec: spec}); err == nil {
			return errs.New(errs.CodeConflict, "this magpie provider plugin is already installed")
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	if err != nil {
		return domain.MagpieProviderPlugin{}, fmt.Errorf("install provider plugin: %w", err)
	}
	if s.runtime == nil {
		return domain.MagpieProviderPlugin{}, errs.New(errs.CodeUnavailable, "model gateway plugin runtime is not connected")
	}

	gwRes, err := s.runtime.InstallProviderPlugin(ctx, gateway.ProviderPluginInstallRequest{
		TenantID:        tenantID,
		Spec:            spec,
		ExpectedDigest:  expectedDigest,
		ExpectedDigests: expectedDigests,
		Options:         opts,
	})
	if err != nil {
		return domain.MagpieProviderPlugin{}, gatewayCallError(err)
	}
	if !gwRes.OK || gwRes.Result == nil {
		return domain.MagpieProviderPlugin{}, errs.New(errs.CodeInvalidState, scrubPluginErrMsg(gwRes.Error, "plugin installation failed")).
			WithDetails(map[string]any{"reason": "plugin_install_failed"})
	}
	desc := gwRes.Result
	persistedDigest := desc.Package.PackageDigest
	if viaTenantApproval {
		if matched, ok := desc.Package.MatchAnyDigest(expectedDigest, expectedDigests); ok {
			persistedDigest = matched
		}
	}
	now := time.Now().UTC()
	var out domain.MagpieProviderPlugin
	err = withTenantTx(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, _ authz.Principal) error {
		tid := sc.TenantID
		adm, err := requireMagpieProviderPluginsD129(ctx, q, tid, spec, persistedDigest)
		if err != nil {
			return err
		}
		id := ids.New(ids.ProviderPlugin)
		displayName := strings.TrimSpace(desc.DisplayName)
		if displayName == "" {
			displayName = desc.ProviderID
		}
		if displayName == "" {
			displayName = desc.Package.PackageName
		}
		row, err := q.CreateTenantProviderPlugin(ctx, sqlc.CreateTenantProviderPluginParams{
			ID:                  id,
			TenantID:            tid,
			Spec:                spec,
			PackageName:         desc.Package.PackageName,
			ResolvedVersion:     desc.Package.ResolvedVersion,
			PackageDigest:       persistedDigest,
			ProviderID:          desc.ProviderID,
			DisplayName:         displayName,
			Website:             safeHTTPSWebsite(desc.Website),
			DefaultNpm:          desc.DefaultNPM,
			DefaultApiUrl:       desc.DefaultAPIURL,
			Status:              domain.ProviderPluginStatusReady,
			LastError:           "",
			AuthMethods:         domain.MustJSONOr(desc.AuthMethods, "[]"),
			PluginOptionsSchema: domain.MustJSONOr(desc.PluginOptionsSchema, "[]"),
			PluginOptions:       domain.MustJSONOr(opts, "{}"),
			DiscoveredModels:    domain.MustJSONOr(desc.DiscoveredModels, "[]"),
			Capabilities:        domain.MustJSONOr(desc.Capabilities, "{}"),
			SyncedAt:            ts(now),
		})
		if err != nil {
			return conflictOr(err, "this magpie provider plugin is already installed", "spec")
		}
		out = mapProviderPluginRow(row)
		auditParams := map[string]any{
			"spec": spec, "provider_id": desc.ProviderID, "version": desc.Package.ResolvedVersion,
			"digest": persistedDigest, "models": len(desc.DiscoveredModels),
			"via_tenant_approval": adm.ViaTenantApproval,
		}
		if adm.LegacyBareSpecWarning {
			auditParams["legacy_bare_spec_warning"] = true
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "installModelGatewayProviderPlugin", ResourceType: "model_gateway_provider_plugin", ResourceID: id,
			Params: auditParams,
		}); err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, tid)
	})
	if err != nil {
		return domain.MagpieProviderPlugin{}, fmt.Errorf("persist provider plugin: %w", err)
	}
	invalidateModelGatewayCache(out.TenantID)
	return out, nil
}

func (s *ModelGatewayProviderPluginService) Sync(ctx context.Context, id string) (domain.MagpieProviderPlugin, error) {
	var cur domain.MagpieProviderPlugin
	var tenantID string
	err := withGatewayAction(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tid, _ string) error {
		tenantID = tid
		row, err := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{TenantID: tid, ID: id})
		if err != nil {
			return notFoundOr(err, "model gateway provider plugin")
		}
		if _, err := requireMagpieProviderPluginsD129(ctx, q, tid, row.Spec, row.PackageDigest); err != nil {
			return err
		}
		cur = mapProviderPluginRow(row)
		return nil
	})
	if err != nil {
		return domain.MagpieProviderPlugin{}, fmt.Errorf("sync provider plugin %s: %w", id, err)
	}
	if s.runtime == nil {
		return domain.MagpieProviderPlugin{}, errs.New(errs.CodeUnavailable, "model gateway plugin runtime is not connected")
	}
	gwRes, err := s.runtime.InspectProviderPlugin(ctx, gateway.ProviderPluginInspectRequest{
		TenantID:       tenantID,
		Spec:           cur.Spec,
		PinnedVersion:  cur.ResolvedVersion,
		ExpectedDigest: cur.PackageDigest,
		Options:        cur.PluginOptions,
	})
	if err != nil {
		return domain.MagpieProviderPlugin{}, gatewayCallError(err)
	}
	now := time.Now().UTC()
	var out domain.MagpieProviderPlugin
	err = withTenantTx(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, _ authz.Principal) error {
		tid := sc.TenantID
		status := cur.Status
		if status != domain.ProviderPluginStatusDisabled {
			status = domain.ProviderPluginStatusReady
		}
		lastErr := ""
		pkgName, version, digest := cur.PackageName, cur.ResolvedVersion, cur.PackageDigest
		provID, dispName, website, defNPM, defAPI := cur.ProviderID, cur.DisplayName, cur.Website, cur.DefaultNPM, cur.DefaultAPIURL
		authMethods := domain.MustJSONOr(cur.AuthMethods, "[]")
		optsSchema := domain.MustJSONOr(cur.PluginOptionsSchema, "[]")
		models := domain.MustJSONOr(cur.DiscoveredModels, "[]")
		caps := domain.MustJSONOr(cur.Capabilities, "{}")
		if !gwRes.OK || gwRes.Result == nil {
			status = domain.ProviderPluginStatusError
			lastErr = scrubPluginErrMsg(gwRes.Error, "plugin sync failed")
		} else {
			d := gwRes.Result
			pkgName, version = d.Package.PackageName, d.Package.ResolvedVersion
			if cur.PackageDigest != "" && d.Package.MatchesDigest(cur.PackageDigest) {
				digest = cur.PackageDigest
			} else {
				digest = d.Package.PackageDigest
			}
			provID, website, defNPM, defAPI = d.ProviderID, safeHTTPSWebsite(d.Website), d.DefaultNPM, d.DefaultAPIURL
			if strings.TrimSpace(d.DisplayName) != "" {
				dispName = strings.TrimSpace(d.DisplayName)
			}
			authMethods = domain.MustJSONOr(d.AuthMethods, "[]")
			optsSchema = domain.MustJSONOr(d.PluginOptionsSchema, "[]")
			models = domain.MustJSONOr(d.DiscoveredModels, "[]")
			caps = domain.MustJSONOr(d.Capabilities, "{}")
		}
		row, err := q.UpdateTenantProviderPluginSync(ctx, sqlc.UpdateTenantProviderPluginSyncParams{
			TenantID: tid, ID: id, PackageName: pkgName, ResolvedVersion: version, PackageDigest: digest,
			ProviderID: provID, DisplayName: dispName, Website: website, DefaultNpm: defNPM, DefaultApiUrl: defAPI,
			Status: status, LastError: lastErr, AuthMethods: authMethods, PluginOptionsSchema: optsSchema,
			DiscoveredModels: models, Capabilities: caps, SyncedAt: ts(now),
		})
		if err != nil {
			return err
		}
		var revokedApprovals, blockedTrials int64
		if digest != cur.PackageDigest {
			revokedApprovals, blockedTrials, err = revokeActiveEvalApprovalsForPluginTx(ctx, q, tid, id, "system:digest_changed", domain.EvalBlockReasonDigestChanged)
			if err != nil {
				return err
			}
		}
		out = mapProviderPluginRow(row)
		auditParams := map[string]any{"spec": cur.Spec, "status": status, "models": len(out.DiscoveredModels)}
		if revokedApprovals > 0 || blockedTrials > 0 {
			auditParams["revoked_eval_approvals"] = revokedApprovals
			auditParams["blocked_eval_trials"] = blockedTrials
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "syncModelGatewayProviderPlugin", ResourceType: "model_gateway_provider_plugin", ResourceID: id,
			Params: auditParams,
		}); err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, tid)
	})
	if err != nil {
		return domain.MagpieProviderPlugin{}, fmt.Errorf("sync provider plugin %s: %w", id, err)
	}
	invalidateModelGatewayCache(out.TenantID)
	return out, nil
}

type UpdateProviderPluginInput struct {
	Enabled       *bool
	PluginOptions *map[string]bool
}

func (s *ModelGatewayProviderPluginService) Update(ctx context.Context, id string, in UpdateProviderPluginInput) (domain.MagpieProviderPlugin, error) {
	var out domain.MagpieProviderPlugin
	var optionsChanged bool
	err := withTenantTx(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, _ authz.Principal) error {
		tid := sc.TenantID
		row, err := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{TenantID: tid, ID: id})
		if err != nil {
			return notFoundOr(err, "model gateway provider plugin")
		}
		cur := mapProviderPluginRow(row)
		nextStatus := cur.Status
		if in.Enabled != nil {
			if *in.Enabled {
				if _, err := requireMagpieProviderPluginsD129(ctx, q, tid, cur.Spec, cur.PackageDigest); err != nil {
					return err
				}
				nextStatus = domain.ProviderPluginStatusReady
			} else {
				nextStatus = domain.ProviderPluginStatusDisabled
			}
		}
		nextOpts := cur.PluginOptions
		if in.PluginOptions != nil {
			validated, err := domain.ValidateMagpiePluginOptions(*in.PluginOptions)
			if err != nil {
				return invalidArgument("plugin_options", err)
			}
			nextOpts = validated
			optionsChanged = true
		}
		updated, err := q.UpdateTenantProviderPluginConfig(ctx, sqlc.UpdateTenantProviderPluginConfigParams{
			TenantID:      tid,
			ID:            id,
			Status:        nextStatus,
			PluginOptions: domain.MustJSONOr(nextOpts, "{}"),
		})
		if err != nil {
			return err
		}
		out = mapProviderPluginRow(updated)
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelGatewayProviderPlugin", ResourceType: "model_gateway_provider_plugin", ResourceID: id,
			Params: map[string]any{"spec": cur.Spec, "status": nextStatus, "options_changed": optionsChanged},
		}); err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, tid)
	})
	if err != nil {
		return domain.MagpieProviderPlugin{}, fmt.Errorf("update provider plugin %s: %w", id, err)
	}
	invalidateModelGatewayCache(out.TenantID)
	if optionsChanged && s.runtime != nil && out.Status != domain.ProviderPluginStatusDisabled {
		if synced, serr := s.Sync(ctx, id); serr == nil {
			return synced, nil
		}
	}
	return out, nil
}

type magpiePluginEvictor interface {
	EvictProviderPlugin(ctx context.Context, req gateway.ProviderPluginEvictRequest) error
}

func (s *ModelGatewayProviderPluginService) Delete(ctx context.Context, id string) error {
	var (
		removedProviders int
		evictTenantID    string
		evictSpec        string
	)
	run := func(fn func(q *sqlc.Queries, tid, uid string) error) error {
		if s.mg != nil {
			return s.mg.change(ctx, fn)
		}
		return withTenantTx(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, _ authz.Principal) error {
			if err := fn(q, sc.TenantID, sc.UserID); err != nil {
				return err
			}
			return notifyModelGatewayConfigChangedTx(ctx, tx, sc.TenantID)
		})
	}
	if err := run(func(q *sqlc.Queries, tid, uid string) error {
		if err := q.LockTenantModelRouteAutoGroups(ctx, tid); err != nil {
			return err
		}
		row, err := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{TenantID: tid, ID: id})
		if err != nil {
			return notFoundOr(err, "model gateway provider plugin")
		}
		evictTenantID, evictSpec = tid, row.Spec
		provs, err := q.ListProvidersUsingMagpiePlugin(ctx, sqlc.ListProvidersUsingMagpiePluginParams{
			TenantID: tid, PluginID: id,
		})
		if err != nil {
			return err
		}
		for _, prov := range provs {
			if s.mg != nil {
				if err := s.mg.deleteProviderTx(ctx, q, tid, uid, prov, false, nil); err != nil {
					return err
				}
			} else {
				if _, err := q.DeleteModelGatewayProvider(ctx, sqlc.DeleteModelGatewayProviderParams{TenantID: tid, ID: prov.ID}); err != nil {
					return err
				}
			}
			removedProviders++
		}
		revokedApprovals, blockedTrials, err := revokeActiveEvalApprovalsForPluginTx(ctx, q, tid, id, uid, domain.EvalBlockReasonApprovalRevoked)
		if err != nil {
			return err
		}
		if _, err := q.DeleteTenantProviderPlugin(ctx, sqlc.DeleteTenantProviderPluginParams{TenantID: tid, ID: id}); err != nil {
			return err
		}
		params := map[string]any{"spec": row.Spec, "provider_id": row.ProviderID}
		if removedProviders > 0 {
			params["removed_providers"] = removedProviders
		}
		if revokedApprovals > 0 || blockedTrials > 0 {
			params["revoked_eval_approvals"] = revokedApprovals
			params["blocked_eval_trials"] = blockedTrials
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteModelGatewayProviderPlugin", ResourceType: "model_gateway_provider_plugin", ResourceID: id,
			Params: params,
		})
	}); err != nil {
		return err
	}
	if evictTenantID != "" && s.mg == nil {
		invalidateModelGatewayCache(evictTenantID)
	}
	if evictTenantID != "" && evictSpec != "" {
		if evictor, ok := s.runtime.(magpiePluginEvictor); ok && evictor != nil {
			evictCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = evictor.EvictProviderPlugin(evictCtx, gateway.ProviderPluginEvictRequest{
				TenantID: evictTenantID,
				Spec:     evictSpec,
			})
			cancel()
		}
	}
	if removedProviders > 0 && s.mg != nil {
		s.mg.reconcileAutoGroupsBestEffort(ctx)
	}
	return nil
}

type StartProviderPluginOAuthInput struct {
	MethodIndex int
	Inputs      map[string]string
}

const (
	pluginOAuthRouteHKDFLabel     = "opengent-plugin-oauth-route-v1"
	pluginOAuthSessionTokenPrefix = "ogps2."
	pluginOAuthSessionTokenTTL    = 15 * time.Minute
)

type pluginOAuthRouteClaims struct {
	TenantID          string `json:"t"`
	PluginID          string `json:"p"`
	GatewayInstanceID string `json:"g"`
	SessionID         string `json:"s"`
	ExpiresAt         int64  `json:"e"`
}

func wrapPluginOAuthSession(box *secret.Box, tenantID, pluginID, gatewayInstanceID, rawSessionID string, now time.Time) (string, error) {
	if box == nil || !box.Configured() {
		return "", errors.New("oauth session signing key unavailable")
	}
	if strings.TrimSpace(gatewayInstanceID) == "" || strings.TrimSpace(rawSessionID) == "" {
		return "", errors.New("oauth session binding metadata missing")
	}
	key, err := box.DeriveKey(pluginOAuthRouteHKDFLabel)
	if err != nil {
		return "", err
	}
	defer clear(key)
	raw, err := json.Marshal(pluginOAuthRouteClaims{
		TenantID:          tenantID,
		PluginID:          pluginID,
		GatewayInstanceID: gatewayInstanceID,
		SessionID:         rawSessionID,
		ExpiresAt:         now.UTC().Add(pluginOAuthSessionTokenTTL).Unix(),
	})
	if err != nil {
		return "", err
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payloadB64))
	sigB64 := base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
	return pluginOAuthSessionTokenPrefix + payloadB64 + "." + sigB64, nil
}

func unwrapPluginOAuthSession(box *secret.Box, tenantID, pluginID, token string, now time.Time) (rawSessionID, expectedGatewayInstanceID string, err error) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, pluginOAuthSessionTokenPrefix) {
		return "", "", errors.New("unsigned oauth session token")
	}
	if box == nil || !box.Configured() {
		return "", "", errors.New("oauth session verification key unavailable")
	}
	rest := strings.TrimPrefix(token, pluginOAuthSessionTokenPrefix)
	payloadB64, sigB64, ok := strings.Cut(rest, ".")
	if !ok || payloadB64 == "" || sigB64 == "" || strings.Contains(sigB64, ".") {
		return "", "", errors.New("malformed oauth session token")
	}
	key, err := box.DeriveKey(pluginOAuthRouteHKDFLabel)
	if err != nil {
		return "", "", err
	}
	defer clear(key)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payloadB64))
	wantSigB64 := base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
	if !hmac.Equal([]byte(sigB64), []byte(wantSigB64)) {
		return "", "", errors.New("invalid oauth session signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(payloadB64)
	if err != nil {
		return "", "", errors.New("malformed oauth session payload")
	}
	var claims pluginOAuthRouteClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		return "", "", errors.New("invalid oauth session payload")
	}
	if claims.TenantID != tenantID || claims.PluginID != pluginID || claims.SessionID == "" {
		return "", "", errors.New("oauth session scope mismatch")
	}
	if claims.ExpiresAt < now.UTC().Unix() {
		return "", "", errors.New("oauth session expired")
	}
	return claims.SessionID, claims.GatewayInstanceID, nil
}

func (s *ModelGatewayProviderPluginService) StartOAuth(ctx context.Context, id string, in StartProviderPluginOAuthInput) (magpieplugin.OAuthStartResult, error) {
	var cur domain.MagpieProviderPlugin
	var tenantID string
	err := withGatewayAction(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tid, _ string) error {
		tenantID = tid
		row, err := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{TenantID: tid, ID: id})
		if err != nil {
			return notFoundOr(err, "model gateway provider plugin")
		}
		if _, err := requireMagpieProviderPluginsD129(ctx, q, tid, row.Spec, row.PackageDigest); err != nil {
			return err
		}
		cur = mapProviderPluginRow(row)
		if cur.Status == domain.ProviderPluginStatusDisabled {
			return errs.New(errs.CodeInvalidState, "provider plugin is disabled").
				WithDetails(map[string]any{"reason": "plugin_disabled"})
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "startModelGatewayProviderPluginOAuth", ResourceType: "model_gateway_provider_plugin", ResourceID: id,
			Params: map[string]any{"spec": cur.Spec, "method_index": in.MethodIndex},
		})
	})
	if err != nil {
		return magpieplugin.OAuthStartResult{}, fmt.Errorf("start provider plugin oauth: %w", err)
	}
	if s.runtime == nil {
		return magpieplugin.OAuthStartResult{}, errs.New(errs.CodeUnavailable, "model gateway plugin runtime is not connected")
	}
	res, err := s.runtime.StartProviderPluginOAuth(ctx, gateway.ProviderPluginOAuthStartRequest{
		TenantID:       tenantID,
		Spec:           cur.Spec,
		PinnedVersion:  cur.ResolvedVersion,
		ExpectedDigest: cur.PackageDigest,
		MethodIndex:    in.MethodIndex,
		Inputs:         in.Inputs,
		Options:        cur.PluginOptions,
	})
	if err != nil {
		return magpieplugin.OAuthStartResult{}, gatewayCallError(err)
	}
	if !res.OK {
		return magpieplugin.OAuthStartResult{}, errs.New(errs.CodeInvalidState, scrubPluginErrMsg(res.Error, "oauth authorization failed")).
			WithDetails(map[string]any{"reason": "plugin_oauth_failed"})
	}
	res.URL = safeHTTPSWebsite(res.URL)
	if res.SessionID != "" {
		wrapped, werr := wrapPluginOAuthSession(s.box, tenantID, id, res.GatewayInstanceID, res.SessionID, time.Now().UTC())
		if werr != nil {
			return magpieplugin.OAuthStartResult{}, errs.New(errs.CodeUnavailable, "oauth session signing is unavailable; retry later").
				WithDetails(map[string]any{"reason": "plugin_oauth_failed"})
		}
		res.SessionID = wrapped
	}
	res.GatewayInstanceID = ""
	return res, nil
}

type FinishProviderPluginOAuthInput struct {
	ProviderID   string
	SessionID    string
	Code         string
	AccountLabel string
}

func (s *ModelGatewayProviderPluginService) loadBoundMagpiePluginProvider(ctx context.Context, pluginID, providerID string) (string, domain.MagpieProviderPlugin, error) {
	var cur domain.MagpieProviderPlugin
	var tenantID string
	err := withGatewayAction(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tid, _ string) error {
		tenantID = tid
		row, err := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{TenantID: tid, ID: pluginID})
		if err != nil {
			return notFoundOr(err, "model gateway provider plugin")
		}
		if _, err := requireMagpieProviderPluginsD129(ctx, q, tid, row.Spec, row.PackageDigest); err != nil {
			return err
		}
		cur = mapProviderPluginRow(row)
		prov, err := loadGatewayProvider(ctx, q, tid, providerID, false)
		if err != nil {
			return err
		}
		provCfg, _ := domain.ParseUpstreamCloudConfig(prov.UpstreamConfig)
		if !domain.IsMagpiePluginProvider(prov.UpstreamProvider) || provCfg.PluginID != pluginID {
			return invalidArgument("provider_id", errors.New("provider must be a magpie_plugin provider bound to this plugin"))
		}
		return nil
	})
	return tenantID, cur, err
}

func (s *ModelGatewayProviderPluginService) FinishOAuth(ctx context.Context, id string, in FinishProviderPluginOAuthInput) (*GatewayAccount, error) {
	if strings.TrimSpace(in.ProviderID) == "" {
		return nil, invalidArgument("provider_id", errors.New("provider_id is required"))
	}
	if strings.TrimSpace(in.SessionID) == "" {
		return nil, invalidArgument("session_id", errors.New("session_id is required"))
	}
	tenantID, cur, err := s.loadBoundMagpiePluginProvider(ctx, id, in.ProviderID)
	if err != nil {
		return nil, fmt.Errorf("finish provider plugin oauth: %w", err)
	}
	if s.runtime == nil {
		return nil, errs.New(errs.CodeUnavailable, "model gateway plugin runtime is not connected")
	}
	rawSessionID, expectedGwID, err := unwrapPluginOAuthSession(s.box, tenantID, id, in.SessionID, time.Now().UTC())
	if err != nil {
		return nil, errs.New(errs.CodeInvalidState, "invalid or expired oauth session; restart oauth authorization").
			WithDetails(map[string]any{"reason": "plugin_oauth_failed"})
	}
	cb, err := s.runtime.FinishProviderPluginOAuth(ctx, gateway.ProviderPluginOAuthFinishRequest{
		TenantID:                  tenantID,
		Spec:                      cur.Spec,
		SessionID:                 rawSessionID,
		ExpectedGatewayInstanceID: expectedGwID,
		Code:                      in.Code,
	})
	if errors.Is(err, gateway.ErrGatewayInstanceConflict) {
		return nil, errs.New(errs.CodeInvalidState, "the gateway replica holding this oauth session is no longer reachable; restart oauth authorization").
			WithDetails(map[string]any{"reason": "plugin_oauth_failed"})
	}
	if err != nil {
		return nil, gatewayCallError(err)
	}
	if !cb.OK || len(cb.Auth) == 0 {
		return nil, errs.New(errs.CodeInvalidState, scrubPluginErrMsg(cb.Error, "oauth callback failed")).
			WithDetails(map[string]any{"reason": "plugin_oauth_failed"})
	}
	label := strings.TrimSpace(in.AccountLabel)
	if label == "" {
		label = strings.TrimSpace(cb.AccountID)
	}
	if label == "" {
		label = fmt.Sprintf("%s-oauth-%d", cur.ProviderID, time.Now().Unix()%10000)
	}
	return s.persistPluginAccount(ctx, id, in.ProviderID, label, domain.AccountAuthOAuthSubscription, cb.Auth, "finishModelGatewayProviderPluginOAuth")
}

type AddProviderPluginAPIKeyInput struct {
	ProviderID   string
	MethodIndex  int
	Inputs       map[string]string
	APIKey       string
	AccountLabel string
}

func (s *ModelGatewayProviderPluginService) AddAPIKeyAccount(ctx context.Context, id string, in AddProviderPluginAPIKeyInput) (*GatewayAccount, error) {
	if strings.TrimSpace(in.ProviderID) == "" {
		return nil, invalidArgument("provider_id", errors.New("provider_id is required"))
	}
	tenantID, cur, err := s.loadBoundMagpiePluginProvider(ctx, id, in.ProviderID)
	if err != nil {
		return nil, fmt.Errorf("add provider plugin api key: %w", err)
	}
	var authRaw json.RawMessage
	var accID string
	if s.runtime != nil {
		res, err := s.runtime.ProviderPluginAPIKey(ctx, gateway.ProviderPluginAPIKeyRequest{
			TenantID:       tenantID,
			Spec:           cur.Spec,
			PinnedVersion:  cur.ResolvedVersion,
			ExpectedDigest: cur.PackageDigest,
			MethodIndex:    in.MethodIndex,
			Inputs:         in.Inputs,
			Key:            in.APIKey,
			Options:        cur.PluginOptions,
		})
		if err != nil {
			return nil, gatewayCallError(err)
		}
		if !res.OK || len(res.Auth) == 0 {
			return nil, errs.New(errs.CodeInvalidState, scrubPluginErrMsg(res.Error, "api key validation failed")).
				WithDetails(map[string]any{"reason": "plugin_apikey_failed"})
		}
		authRaw, accID = res.Auth, res.AccountID
	} else {
		key := strings.TrimSpace(in.APIKey)
		if key == "" {
			return nil, invalidArgument("api_key", errors.New("api_key is required"))
		}
		authRaw, _ = json.Marshal(map[string]any{"type": "api", "key": key})
	}
	label := strings.TrimSpace(in.AccountLabel)
	if label == "" {
		label = strings.TrimSpace(accID)
	}
	if label == "" {
		label = fmt.Sprintf("%s-key-%d", cur.ProviderID, time.Now().Unix()%10000)
	}
	return s.persistPluginAccount(ctx, id, in.ProviderID, label, domain.AccountAuthAPIKey, authRaw, "addModelGatewayProviderPluginAPIKey")
}

func (s *ModelGatewayProviderPluginService) persistPluginAccount(
	ctx context.Context,
	pluginID, providerID, label, authKind string,
	authJSON json.RawMessage,
	auditAction string,
) (*GatewayAccount, error) {
	label, err := domain.NormalizeName(label)
	if err != nil {
		return nil, invalidArgument("account_label", errors.New("account_label must be 1-100 characters"))
	}
	defer clear(authJSON)
	last4 := extractAuthLast4(authJSON)
	var (
		out             *GatewayAccount
		changedTenantID string
	)
	err = withTenantTx(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, _ authz.Principal) error {
		tid, uid := sc.TenantID, sc.UserID
		changedTenantID = tid
		a, err := s.mg.insertAccountTx(ctx, q, tid, uid, providerID, label, authKind, string(authJSON), last4, domain.AccountStatusActive, "magpie-plugin:"+pluginID, domain.AccountLimits{})
		if err != nil {
			return err
		}
		out = newGatewayAccount(a, last4)
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: auditAction, ResourceType: "model_gateway_provider_plugin", ResourceID: pluginID,
			Params: map[string]any{
				"provider_id": providerID, "account_id": a.ID, "account_label": label, "auth_kind": authKind,
			},
		}); err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, tid)
	})
	if err != nil {
		return nil, err
	}
	if changedTenantID != "" {
		invalidateModelGatewayCache(changedTenantID)
	}
	return out, nil
}

func extractAuthLast4(raw json.RawMessage) string {
	var parsed map[string]any
	if json.Unmarshal(raw, &parsed) == nil {
		for _, k := range []string{"key", "access", "refresh"} {
			if v, ok := parsed[k].(string); ok && strings.TrimSpace(v) != "" {
				return secret.Last4(strings.TrimSpace(v))
			}
		}
	}
	return ""
}

type CreateProviderFromPluginInput struct {
	Name              string
	AllowedProjectIDs *[]string
}

func (s *ModelGatewayProviderPluginService) CreateProviderFromPlugin(ctx context.Context, pluginID string, in CreateProviderFromPluginInput) (*GatewayProvider, error) {
	plugin, err := s.GetInstalled(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	if plugin.Status == domain.ProviderPluginStatusDisabled {
		return nil, errs.New(errs.CodeInvalidState, "provider plugin is disabled").
			WithDetails(map[string]any{"reason": "plugin_disabled"})
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = plugin.DisplayName
	}
	if name == "" {
		name = plugin.ProviderID
	}
	if name == "" {
		name = plugin.Spec
	}
	baseAPI := domain.InferProtocolFromPluginNPM(plugin.DefaultNPM)
	upProv := domain.UpstreamMagpiePlugin
	pluginKey := domain.GatewayPluginOpenGent
	fetchModels := true
	cloudCfg := domain.UpstreamCloudConfig{
		PluginID:         plugin.ID,
		PluginSpec:       plugin.Spec,
		PluginProviderID: plugin.ProviderID,
		PluginNPM:        plugin.DefaultNPM,
	}
	var initModels []CatalogEntryInput
	for _, dm := range plugin.DiscoveredModels {
		mid := strings.TrimSpace(dm.ID)
		if mid == "" {
			continue
		}
		protos := dm.Protocols
		if len(protos) == 0 {
			protos = []string{domain.InferProtocolFromPluginNPM(dm.NPM)}
		}
		pCopy := append([]string(nil), protos...)
		slug := mid
		var disp *string
		if d := strings.TrimSpace(dm.Name); d != "" {
			disp = &d
		}
		var ctxTok *int64
		if dm.Context > 0 && dm.Context <= 100_000_000 {
			c := dm.Context
			ctxTok = &c
		}
		initModels = append(initModels, CatalogEntryInput{
			BackendModel:  mid,
			ModelSlug:     &slug,
			DisplayName:   disp,
			Protocols:     &pCopy,
			ContextTokens: ctxTok,
		})
	}
	createIn := GatewayProviderInput{
		PluginKey:         pluginKey,
		Name:              &name,
		UpstreamProvider:  upProv,
		UpstreamConfig:    &cloudCfg,
		BaseAPI:           &baseAPI,
		FetchModels:       &fetchModels,
		AllowedProjectIDs: in.AllowedProjectIDs,
		Models:            initModels,
	}
	if strings.TrimSpace(plugin.DefaultAPIURL) != "" {
		if norm, nerr := domain.NormalizeGatewayURL(plugin.DefaultAPIURL); nerr == nil && norm != "" {
			createIn.UpstreamBaseURL = &norm
		}
	}
	return s.mg.CreateProvider(ctx, createIn)
}

func mapPluginEvalApprovalRow(r sqlc.PluginEvalApproval) domain.PluginEvalApproval {
	return domain.PluginEvalApproval{
		ID:              r.ID,
		TenantID:        r.TenantID,
		PluginID:        r.PluginID,
		Spec:            r.Spec,
		Version:         r.Version,
		IntegrityDigest: r.IntegrityDigest,
		TosAckActor:     r.TosAckActor,
		ApprovedBy:      r.ApprovedBy,
		ApprovedAt:      r.ApprovedAt.Time.UTC(),
		RevokedAt:       timePtr(r.RevokedAt),
		RevokedBy:       r.RevokedBy,
		RevokeReason:    r.RevokeReason,
	}
}

func (s *ModelGatewayProviderPluginService) ApproveEval(ctx context.Context, id string, tosAck bool) (domain.PluginEvalApproval, error) {
	if !tosAck {
		return domain.PluginEvalApproval{}, invalidArgument("tos_ack", errors.New("tos_ack must be explicitly true to approve a plugin for AgentEval"))
	}
	var out domain.PluginEvalApproval
	err := withGatewayAction(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tid, uid string) error {
		row, err := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{TenantID: tid, ID: id})
		if err != nil {
			return notFoundOr(err, "model gateway provider plugin")
		}
		if _, err := requireMagpieProviderPluginsD129(ctx, q, tid, row.Spec, row.PackageDigest); err != nil {
			return err
		}
		if row.Status == domain.ProviderPluginStatusDisabled || row.Status == domain.ProviderPluginStatusError {
			return errs.New(errs.CodeInvalidState, "provider plugin must be ready before eval approval").
				WithDetails(map[string]any{"status": row.Status})
		}
		digest := strings.TrimSpace(row.PackageDigest)
		if digest == "" {
			return errs.New(errs.CodeInvalidState, "provider plugin has no pinned package digest; sync the plugin before eval approval")
		}
		existing, err := q.GetActivePluginEvalApproval(ctx, sqlc.GetActivePluginEvalApprovalParams{
			TenantID:        tid,
			PluginID:        id,
			IntegrityDigest: digest,
		})
		if err == nil {
			out = mapPluginEvalApprovalRow(existing)
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "approveModelGatewayProviderPluginEval",
				ResourceType: "model_gateway_provider_plugin",
				ResourceID:   id,
				Params: map[string]any{
					"approval_id":      out.ID,
					"spec":             out.Spec,
					"version":          out.Version,
					"integrity_digest": out.IntegrityDigest,
					"noop":             true,
				},
			})
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		created, err := q.CreatePluginEvalApproval(ctx, sqlc.CreatePluginEvalApprovalParams{
			ID:              ids.New(ids.PluginEvalApproval),
			TenantID:        tid,
			PluginID:        id,
			Spec:            row.Spec,
			Version:         row.ResolvedVersion,
			IntegrityDigest: digest,
			TosAckActor:     uid,
			ApprovedBy:      uid,
		})
		if err != nil {
			return err
		}
		out = mapPluginEvalApprovalRow(created)
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "approveModelGatewayProviderPluginEval",
			ResourceType: "model_gateway_provider_plugin",
			ResourceID:   id,
			Params: map[string]any{
				"approval_id":      out.ID,
				"spec":             out.Spec,
				"version":          out.Version,
				"integrity_digest": out.IntegrityDigest,
				"tos_ack":          true,
			},
		})
	})
	if err != nil {
		return domain.PluginEvalApproval{}, fmt.Errorf("approve provider plugin eval %s: %w", id, err)
	}
	return out, nil
}

type RevokeEvalResult struct {
	RevokedApprovals int64
	BlockedTrials    int64
}

func (s *ModelGatewayProviderPluginService) RevokeEval(ctx context.Context, id, reason string) (RevokeEvalResult, error) {
	var res RevokeEvalResult
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = domain.EvalBlockReasonApprovalRevoked
	}
	err := withGatewayAction(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tid, uid string) error {
		row, err := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{TenantID: tid, ID: id})
		if err != nil {
			return notFoundOr(err, "model gateway provider plugin")
		}
		revoked, blocked, err := revokeActiveEvalApprovalsForPluginTx(ctx, q, tid, id, uid, reason)
		if err != nil {
			return err
		}
		res = RevokeEvalResult{RevokedApprovals: revoked, BlockedTrials: blocked}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "revokeModelGatewayProviderPluginEval",
			ResourceType: "model_gateway_provider_plugin",
			ResourceID:   id,
			Params: map[string]any{
				"spec":              row.Spec,
				"reason":            reason,
				"revoked_approvals": revoked,
				"blocked_trials":    blocked,
			},
		})
	})
	if err != nil {
		return RevokeEvalResult{}, fmt.Errorf("revoke provider plugin eval %s: %w", id, err)
	}
	return res, nil
}
