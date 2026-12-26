package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type AccountKeyReplacement struct {
	AccountID string
	APIKey    string
}

type GatewayProviderInput struct {
	PluginKey, UpstreamProvider string
	Conversion                  *string
	Name                        *string
	UpstreamBaseURL             *string
	UpstreamConfig              *domain.UpstreamCloudConfig
	BaseAPI                     *string
	ChatBaseURL                 *string
	ResponsesBaseURL            *string
	AnthropicBaseURL            *string
	GeminiBaseURL               *string
	ModelsURL                   *string
	AuthHeader                  *string
	FetchModels                 *bool
	Accounts                    []GatewayAccountInput
	Models                      []CatalogEntryInput
	BackendVersion              *string
	InferenceBaseURL            *string
	InferenceAPIKey             *string
	ManagementBaseURL           *string
	ManagementAPIKey            *string
	ExternalScopeRef            *string
	Status                      *string
	AllowedProjectIDs           *[]string
	ModelSync                   *string
	AutoDisableMissing          *bool
	DisableOnEmptyList          *bool
	NotifyEmail                 *bool
	EffortRounding              *string
	PriceRate                   *float64
	CountFree                   *bool
	UseFirst                    *bool
	NoStandIn                   *bool
	ManagementScope             *string
	DedicatedAttestation        *string
	ReconcileQuotaPerUnit       *bool
	ReconcileScope              *string
	RotationDeleteOriginalKey   *bool
	SingleUpstreamAccount       *bool
	AccountKeys                 []AccountKeyReplacement
	DiscardCredentials          bool
}

func (in GatewayProviderInput) managementOptions(cur domain.ConnectionManagementOptions) domain.ConnectionManagementOptions {
	if in.ReconcileQuotaPerUnit != nil {
		cur.ReconcileQuotaPerUnit = *in.ReconcileQuotaPerUnit
	}
	if in.ReconcileScope != nil {
		cur.ReconcileScope = *in.ReconcileScope
	}
	if in.RotationDeleteOriginalKey != nil {
		cur.RotationDeleteOriginalKey = *in.RotationDeleteOriginalKey
	}
	return cur
}

func providerManagementOptions(p sqlc.ModelGatewayProvider) domain.ConnectionManagementOptions {
	return domain.ConnectionManagementOptions{
		ReconcileQuotaPerUnit: p.ReconcileQuotaPerUnit, ReconcileScope: p.ReconcileScope, RotationDeleteOriginalKey: p.RotationDeleteOriginalKey,
	}
}

func setManagementOptions(ctx context.Context, q *sqlc.Queries, tenantID, id string, cur, next domain.ConnectionManagementOptions, changed map[string]any) (sqlc.ModelGatewayProvider, error) {
	if next.ReconcileQuotaPerUnit != cur.ReconcileQuotaPerUnit {
		changed["reconcile_quota_per_unit"] = next.ReconcileQuotaPerUnit
	}
	if next.ReconcileScope != cur.ReconcileScope {
		changed["reconcile_scope"] = next.ReconcileScope
	}
	if next.RotationDeleteOriginalKey != cur.RotationDeleteOriginalKey {
		changed["rotation_delete_original_key"] = next.RotationDeleteOriginalKey
	}
	return q.SetModelGatewayProviderManagementOptions(ctx, sqlc.SetModelGatewayProviderManagementOptionsParams{
		TenantID: tenantID, ID: id, ReconcileQuotaPerUnit: next.ReconcileQuotaPerUnit, ReconcileScope: next.ReconcileScope,
		RotationDeleteOriginalKey: next.RotationDeleteOriginalKey,
	})
}

func checkSingleUpstreamAccount(v *bool, kind, pluginKey string) error {
	if v == nil || !*v || (kind == domain.GatewayKindExternal && domain.SingleUpstreamAccountPlugin(pluginKey)) {
		return nil
	}
	return invalidArgument("single_upstream_account", errors.New("only New API and Sub2API connections can attest a single upstream account"))
}

func validKeys(in GatewayProviderInput) error {
	for field, k := range map[string]*string{"inference_api_key": in.InferenceAPIKey, "management_api_key": in.ManagementAPIKey} {
		if k != nil {
			if err := domain.ValidateAPIKey(*k); err != nil {
				return invalidArgument(field, err)
			}
		}
	}
	if in.Status != nil {
		if err := domain.ValidateGatewayStatus(*in.Status); err != nil {
			return gatewayFieldErr(err)
		}
	}
	if in.ModelSync != nil {
		if err := domain.ValidateModelSync(*in.ModelSync); err != nil {
			return gatewayFieldErr(err)
		}
	}
	if in.EffortRounding != nil && !domain.ValidConnectionEffortRounding(*in.EffortRounding) {
		return invalidArgument("effort_rounding", errors.New("effort_rounding must be inherit, up or down"))
	}
	if in.ReconcileScope != nil && *in.ReconcileScope != domain.ReconcileScopeBackendUser && *in.ReconcileScope != domain.ReconcileScopeCurrentToken {
		return invalidArgument("reconcile_scope", errors.New("reconcile_scope must be backend_user or current_token"))
	}
	if len(in.AccountKeys) > domain.MaxModelGatewayAccountsPerProvider {
		return invalidArgument("account_keys", fmt.Errorf("at most %d account key replacements per request", domain.MaxModelGatewayAccountsPerProvider))
	}
	seenAccounts := make(map[string]bool, len(in.AccountKeys))
	for _, rep := range in.AccountKeys {
		aid := strings.TrimSpace(rep.AccountID)
		if aid == "" {
			return invalidArgument("account_keys", errors.New("account_id is required"))
		}
		if seenAccounts[aid] {
			return invalidArgument("account_keys", fmt.Errorf("duplicate account_id %s", aid))
		}
		seenAccounts[aid] = true
		if strings.TrimSpace(rep.APIKey) == "" {
			return invalidArgument("account_keys", fmt.Errorf("api_key is required for account %s", aid))
		}
	}
	return nil
}

func assign(dst *string, src *string) {
	if src != nil {
		*dst = *src
	}
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func applyProviderInput(spec *domain.GatewayProviderSpec, in GatewayProviderInput) {
	assign(&spec.Name, in.Name)
	assign(&spec.Conversion, in.Conversion)
	assign(&spec.UpstreamBaseURL, in.UpstreamBaseURL)
	if in.UpstreamConfig != nil {
		spec.UpstreamConfig = *in.UpstreamConfig
	}
	assign(&spec.BaseAPI, in.BaseAPI)
	assign(&spec.ChatBaseURL, in.ChatBaseURL)
	assign(&spec.ResponsesBaseURL, in.ResponsesBaseURL)
	assign(&spec.AnthropicBaseURL, in.AnthropicBaseURL)
	assign(&spec.GeminiBaseURL, in.GeminiBaseURL)
	assign(&spec.ModelsURL, in.ModelsURL)
	assign(&spec.AuthHeader, in.AuthHeader)
	assign(&spec.BackendVersion, in.BackendVersion)
	assign(&spec.InferenceBaseURL, in.InferenceBaseURL)
	assign(&spec.ManagementBaseURL, in.ManagementBaseURL)
	assign(&spec.ExternalScopeRef, in.ExternalScopeRef)
}

func (s *ModelGatewayService) validateManagementScope(mscope, kind, pluginKey string, hasManagement bool, scopeRef string) error {
	return gatewayFieldErr(domain.ValidateManagementScope(domain.ManagementScopeInput{
		Scope: mscope, External: kind == domain.GatewayKindExternal, OfferedTiers: s.offeredTiers(pluginKey),
		HasManagement: hasManagement, ScopeRef: scopeRef,
		ScopeRefRequired: domain.DedicatedScopeRefRequired(pluginKey),
	}))
}

type providerExtraUpdates struct {
	syncChanged           bool
	syncOpts              domain.ModelSyncOptions
	effortRounding        *string
	priceRate             *float64
	countFree             *bool
	useFirst              *bool
	noStandIn             *bool
	optsChanged           bool
	curOpts, nextOpts     domain.ConnectionManagementOptions
	singleUpstreamAccount *bool
	setScope              bool
	mscope, probeResult   string
	setAttest             bool
	clearAttest           bool
}

func (s *ModelGatewayService) applyProviderExtras(
	ctx context.Context, q *sqlc.Queries, tenantID, userID string, p sqlc.ModelGatewayProvider, u providerExtraUpdates, changed map[string]any,
) (sqlc.ModelGatewayProvider, error) {
	var err error
	if u.syncChanged {
		if p, err = setModelSyncOptions(ctx, q, tenantID, p.ID, u.syncOpts); err != nil {
			return p, err
		}
	}
	if u.effortRounding != nil && *u.effortRounding != p.EffortRounding {
		if p, err = q.SetModelGatewayProviderEffortRounding(ctx, sqlc.SetModelGatewayProviderEffortRoundingParams{
			TenantID: tenantID, ID: p.ID, EffortRounding: *u.effortRounding,
		}); err != nil {
			return p, err
		}
		if changed != nil {
			changed["effort_rounding"] = *u.effortRounding
		}
	}
	if u.priceRate != nil || u.countFree != nil {
		curRate := numericToPriceRate(p.PriceRate)
		prevFree := p.CountFree
		nextRate := curRate
		if u.priceRate != nil {
			nextRate = math.Round(*u.priceRate*10000) / 10000
		}
		nextFree := prevFree
		if u.countFree != nil {
			nextFree = *u.countFree
		}
		rateChanged := math.Round(nextRate*10000) != math.Round(curRate*10000)
		freeChanged := nextFree != prevFree
		if rateChanged || freeChanged {
			rateNum, err := priceRateToNumeric(nextRate)
			if err != nil {
				return p, err
			}
			if p, err = q.SetModelGatewayProviderPricing(ctx, sqlc.SetModelGatewayProviderPricingParams{
				TenantID: tenantID, ID: p.ID, PriceRate: rateNum, CountFree: nextFree,
			}); err != nil {
				return p, err
			}
			if changed != nil {
				if rateChanged {
					changed["price_rate"] = nextRate
				}
				if freeChanged {
					changed["count_free"] = nextFree
				}
			}
		}
	}
	if u.useFirst != nil || u.noStandIn != nil {
		nextUseFirst := p.UseFirst
		if u.useFirst != nil {
			nextUseFirst = *u.useFirst
		}
		nextNoStandIn := p.NoStandIn
		if u.noStandIn != nil {
			nextNoStandIn = *u.noStandIn
		}
		if nextUseFirst != p.UseFirst || nextNoStandIn != p.NoStandIn {
			if p, err = q.SetModelGatewayProviderRoutingFlags(ctx, sqlc.SetModelGatewayProviderRoutingFlagsParams{
				TenantID: tenantID, ID: p.ID, UseFirst: nextUseFirst, NoStandIn: nextNoStandIn,
			}); err != nil {
				return p, err
			}
			if changed != nil {
				changed["use_first"] = nextUseFirst
				changed["no_stand_in"] = nextNoStandIn
			}
		}
	}
	if u.optsChanged {
		optsChanged := changed
		if optsChanged == nil {
			optsChanged = map[string]any{}
		}
		if p, err = setManagementOptions(ctx, q, tenantID, p.ID, u.curOpts, u.nextOpts, optsChanged); err != nil {
			return p, err
		}
	}
	if u.singleUpstreamAccount != nil && *u.singleUpstreamAccount != p.SingleUpstreamAccount {
		if p, err = q.SetModelGatewayProviderSingleUpstreamAccount(ctx, sqlc.SetModelGatewayProviderSingleUpstreamAccountParams{
			TenantID: tenantID, ID: p.ID, SingleUpstreamAccount: *u.singleUpstreamAccount,
		}); err != nil {
			return p, err
		}
		if changed != nil {
			changed["single_upstream_account"] = *u.singleUpstreamAccount
		}
	}
	if u.setScope {
		prevScope := p.ManagementScope
		if p, err = q.SetModelGatewayProviderManagementScope(ctx, sqlc.SetModelGatewayProviderManagementScopeParams{
			TenantID: tenantID, ID: p.ID, ManagementScope: u.mscope, ManagementResult: u.probeResult,
		}); err != nil {
			return p, err
		}
		if changed != nil && u.mscope != prevScope {
			changed["management_scope"] = u.mscope
		}
	}
	if u.setAttest || u.clearAttest {
		by, at := pgtype.Text{}, pgtype.Timestamptz{}
		if u.setAttest {
			by, at = text(userID), ts(s.now().UTC())
		}
		if p, err = q.SetModelGatewayProviderDedicatedAttestation(ctx, sqlc.SetModelGatewayProviderDedicatedAttestationParams{
			TenantID: tenantID, ID: p.ID, DedicatedAttestedBy: by, DedicatedAttestedAt: at,
		}); err != nil {
			return p, err
		}
		if changed != nil {
			changed["dedicated_attested"] = u.setAttest
		}
	}
	return p, nil
}

func (s *ModelGatewayService) ListProviders(ctx context.Context, pageSize int, pageToken string) (*Page[*GatewayProvider], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	limit := pageLimit(size)
	var (
		out  Page[*GatewayProvider]
		rows []sqlc.ListModelGatewayProvidersRow
	)
	if err := s.manageReadBatch(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		got, err := q.ListModelGatewayProviders(ctx, sqlc.ListModelGatewayProvidersParams{
			TenantID: tenantID, AfterCreatedAt: at, AfterID: after, PageLimit: limit,
		})
		if err != nil {
			return err
		}
		rows = got
		return nil
	}); err != nil {
		return &out, err
	}
	rows, nextToken := paginate(rows, size, func(r sqlc.ListModelGatewayProvidersRow) (time.Time, string) { return r.CreatedAt.Time, r.ID })
	secretIDs := collectGatewayProviderSecretIDs(rows)
	var sRows []sqlc.ListModelGatewaySecretLast4ByIDsRow
	if len(secretIDs) > 0 {
		if err := s.manageReadBatch(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := q.ListModelGatewaySecretLast4ByIDs(ctx, sqlc.ListModelGatewaySecretLast4ByIDsParams{
				TenantID: tenantID,
				Ids:      secretIDs,
			})
			if err != nil {
				return fmt.Errorf("load model gateway secret last4 batch: %w", err)
			}
			sRows = got
			return nil
		}); err != nil {
			return &out, err
		}
	}
	items, err := buildGatewayProviderViews(rows, sRows)
	if err != nil {
		return &out, fmt.Errorf("model gateway: %w", err)
	}
	out = Page[*GatewayProvider]{Items: items, NextPageToken: nextToken}
	return &out, nil
}

func (s *ModelGatewayService) GetProvider(ctx context.Context, id string) (*GatewayProvider, error) {
	var p sqlc.ModelGatewayProvider
	if err := s.manageReadBatch(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		got, err := loadGatewayProvider(ctx, q, tenantID, id, false)
		if err != nil {
			return err
		}
		p = got
		return nil
	}); err != nil {
		return nil, err
	}
	var (
		inference  string
		management string
		steps      []func(q *sqlc.Queries, tenantID, userID string) error
	)
	if p.InferenceSecretID.Valid && p.InferenceSecretID.String != "" {
		secretID := p.InferenceSecretID.String
		steps = append(steps, func(q *sqlc.Queries, tenantID, _ string) error {
			l4, err := q.GetModelGatewaySecretLast4(ctx, sqlc.GetModelGatewaySecretLast4Params{
				TenantID: tenantID,
				ID:       secretID,
			})
			if err != nil {
				return fmt.Errorf("load secret %s: %w", secretID, err)
			}
			inference = l4
			return nil
		})
	}
	if p.ManagementSecretID.Valid && p.ManagementSecretID.String != "" {
		secretID := p.ManagementSecretID.String
		steps = append(steps, func(q *sqlc.Queries, tenantID, _ string) error {
			l4, err := q.GetModelGatewaySecretLast4(ctx, sqlc.GetModelGatewaySecretLast4Params{
				TenantID: tenantID,
				ID:       secretID,
			})
			if err != nil {
				return fmt.Errorf("load secret %s: %w", secretID, err)
			}
			management = l4
			return nil
		})
	}
	if len(steps) > 0 {
		if err := s.manageReadBatch(ctx, steps...); err != nil {
			return nil, err
		}
	}
	return newGatewayProvider(p, inference, management), nil
}

func resolveMagpieProviderPlugin(ctx context.Context, q *sqlc.Queries, tenantID string, spec *domain.GatewayProviderSpec) error {
	pp, err := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{TenantID: tenantID, ID: spec.UpstreamConfig.PluginID})
	if err != nil {
		return notFoundOr(err, "model gateway provider plugin")
	}
	if _, err := requireMagpieProviderPluginsD129(ctx, q, tenantID, pp.Spec, pp.PackageDigest); err != nil {
		return err
	}
	if spec.UpstreamConfig.PluginSpec == "" {
		spec.UpstreamConfig.PluginSpec = pp.Spec
	}
	if spec.UpstreamConfig.PluginProviderID == "" {
		spec.UpstreamConfig.PluginProviderID = pp.ProviderID
	}
	if spec.UpstreamConfig.PluginNPM == "" {
		spec.UpstreamConfig.PluginNPM = pp.DefaultNpm
	}
	return nil
}

func (s *ModelGatewayService) CreateProvider(ctx context.Context, in GatewayProviderInput) (*GatewayProvider, error) {
	if err := validKeys(in); err != nil {
		return nil, err
	}
	spec := domain.GatewayProviderSpec{
		PluginKey: in.PluginKey, UpstreamProvider: in.UpstreamProvider,
		HasInferenceKey: in.InferenceAPIKey != nil, HasManagementKey: in.ManagementAPIKey != nil,
	}
	applyProviderInput(&spec, in)
	spec, kind, err := spec.Normalize()
	if err != nil {
		return nil, gatewayFieldErr(err)
	}
	type initAccount struct {
		label, authKind, apiKey, last4, status string
		limits                                 domain.AccountLimits
	}
	type initModel struct {
		spec        domain.CatalogEntrySpec
		enabled     bool
		price       *domain.ModelPrice
		priceRaw    []byte
		priceSource string
	}
	var initAccounts []initAccount
	var initModels []initModel
	if len(in.Accounts) > 0 {
		if kind != domain.GatewayKindNative {
			return nil, invalidArgument("accounts", errors.New("inline accounts are only supported for opengent native providers"))
		}
		if domain.IsSubscriptionUpstreamProvider(spec.UpstreamProvider) {
			return nil, invalidArgument("accounts", errors.New("subscription providers must sign in accounts via device-code or OAuth sign-in"))
		}
		if len(in.Accounts) > 20 {
			return nil, invalidArgument("accounts", errors.New("at most 20 accounts can be created at once"))
		}
		seenLabels := map[string]bool{}
		for i, a := range in.Accounts {
			field := fmt.Sprintf("accounts[%d]", i)
			authKind := firstNonEmpty(a.AuthKind, domain.AccountAuthAPIKey)
			if err := domain.ValidateNewAccount(kind, authKind); err != nil {
				return nil, invalidArgument(field+".auth_kind", err)
			}
			if a.AccountLabel == nil || a.APIKey == nil {
				return nil, invalidArgument(field, errors.New("account_label and api_key are required"))
			}
			label, err := domain.NormalizeAccountLabel(*a.AccountLabel)
			if err != nil {
				return nil, invalidArgument(field+".account_label", err)
			}
			if seenLabels[strings.ToLower(label)] {
				return nil, invalidArgument(field+".account_label", errors.New("duplicates an earlier account label"))
			}
			seenLabels[strings.ToLower(label)] = true
			credVal, last4, err := domain.ValidateGatewayCredential(spec.UpstreamProvider, authKind, *a.APIKey)
			if err != nil {
				return nil, invalidArgument(field+".api_key", err)
			}
			st := domain.AccountStatusActive
			if a.Status != nil {
				if err := domain.ValidateAccountStatus(*a.Status); err != nil {
					return nil, invalidArgument(field+".status", err)
				}
				st = *a.Status
			}
			var lim domain.AccountLimits
			if a.Limits != nil {
				if err := a.Limits.Validate(); err != nil {
					return nil, invalidArgument(field+".limits", err)
				}
				lim = *a.Limits
			}
			initAccounts = append(initAccounts, initAccount{label: label, authKind: authKind, apiKey: credVal, last4: last4, status: st, limits: lim})
		}
	}
	if len(in.Models) > 0 {
		if kind != domain.GatewayKindNative {
			return nil, invalidArgument("models", errors.New("inline models are only supported for opengent native providers"))
		}
		if len(in.Models) > 500 {
			return nil, invalidArgument("models", errors.New("at most 500 models can be created at once"))
		}
		defaultProto := spec.BaseAPI
		if defaultProto == "" {
			if spec.UpstreamProvider == domain.UpstreamAnthropic {
				defaultProto = domain.GatewayProtocolAnthropic
			} else {
				defaultProto = domain.GatewayProtocolChat
			}
		}
		seenModels := map[string]bool{}
		for i, m := range in.Models {
			field := fmt.Sprintf("models[%d]", i)
			ms := domain.CatalogEntrySpec{BackendModel: m.BackendModel, BackendRouteRef: m.BackendRouteRef}
			assign(&ms.ModelSlug, m.ModelSlug)
			if strings.TrimSpace(ms.ModelSlug) == "" {
				ms.ModelSlug = m.BackendModel
			}
			assign(&ms.DisplayName, m.DisplayName)
			if m.Protocols != nil && len(*m.Protocols) > 0 {
				ms.Protocols = *m.Protocols
			} else {
				ms.Protocols = []string{defaultProto}
			}
			if m.ContextTokens != nil {
				ms.ContextTokens = *m.ContextTokens
			}
			ms, err := ms.Normalize(kind)
			if err != nil {
				return nil, invalidArgument(field, err)
			}
			if seenModels[ms.BackendModel] {
				return nil, invalidArgument(field+".backend_model", errors.New("duplicate backend_model in initial models"))
			}
			seenModels[ms.BackendModel] = true
			en := m.Enabled == nil || *m.Enabled
			pr, prRaw, err := catalogPrice(m.Price)
			if err != nil {
				return nil, invalidArgument(field+".price", err)
			}
			hint := providerMetaHint(spec.UpstreamProvider, spec.UpstreamBaseURL, spec.ChatBaseURL, spec.ResponsesBaseURL, spec.AnthropicBaseURL, spec.GeminiBaseURL)
			ms, pr, prRaw, prSrc := enrichCatalogFromModelsDev(ms, hint, pr, prRaw, false)
			initModels = append(initModels, initModel{spec: ms, enabled: en, price: pr, priceRaw: prRaw, priceSource: prSrc})
		}
	}
	fetchModels := in.FetchModels == nil || *in.FetchModels
	defOpts := domain.DefaultConnectionManagementOptions()
	opts := in.managementOptions(defOpts)
	if err := domain.ValidateConnectionManagementOptions(kind, spec.PluginKey, opts); err != nil {
		return nil, gatewayFieldErr(err)
	}
	mscope := domain.GatewayManagementScopeNone
	assign(&mscope, in.ManagementScope)
	if err := s.validateManagementScope(mscope, kind, spec.PluginKey, in.ManagementAPIKey != nil, spec.ExternalScopeRef); err != nil {
		return nil, err
	}
	dedicated := mscope == domain.GatewayManagementScopeDedicated
	if dedicated {
		if err := s.dedicatedPrecheck(deref(in.DedicatedAttestation), spec.Name, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
			return nil, err
		}
	}
	if err := checkSingleUpstreamAccount(in.SingleUpstreamAccount, kind, spec.PluginKey); err != nil {
		return nil, err
	}
	status := domain.GatewayStatusActive
	assign(&status, in.Status)
	modelSync := domain.ModelSyncOff
	assign(&modelSync, in.ModelSync)
	autoDisable := in.AutoDisableMissing != nil && *in.AutoDisableMissing
	syncOpts, field, err := domain.ResolveModelSyncOptions(autoDisable, domain.ModelSyncOptions{}, in.DisableOnEmptyList, in.NotifyEmail, s.notifier.MailEnabled())
	if err != nil {
		return nil, invalidArgument(field, err)
	}
	var out *GatewayProvider
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		if err := checkGatewayPlugin(ctx, q, tenantID, spec.PluginKey, s.failedPlugins); err != nil {
			return err
		}
		if domain.IsSubscriptionUpstreamProvider(spec.UpstreamProvider) {
			if err := requireNativeSubscriptionProvidersD129(ctx, q, tenantID); err != nil {
				return err
			}
		}
		if domain.IsMagpiePluginProvider(spec.UpstreamProvider) {
			if err := resolveMagpieProviderPlugin(ctx, q, tenantID, &spec); err != nil {
				return err
			}
		}
		if dedicated {
			if err := s.dedicatedAllowed(ctx, q, tenantID, spec.PluginKey, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
				return err
			}
		}
		allowed := []string{}
		if in.AllowedProjectIDs != nil {
			if allowed, err = checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs); err != nil {
				return err
			}
		}
		id := ids.New(ids.ModelGatewayProvider)
		var inferenceSecret, managementSecret pgtype.Text
		if in.InferenceAPIKey != nil {
			infBoundDest, err := externalInferenceBoundDest(spec.PluginKey, spec.InferenceBaseURL, spec.ManagementBaseURL)
			if err != nil {
				return err
			}
			sid, err := s.newGatewaySecret(ctx, q, tenantID, userID, id, domain.SecretPurposeBackendInference, *in.InferenceAPIKey, infBoundDest)
			if err != nil {
				return err
			}
			inferenceSecret = text(sid)
		}
		if in.ManagementAPIKey != nil {
			mgmtBoundDest, err := externalURLBoundDest("management_base_url", spec.ManagementBaseURL)
			if err != nil {
				return err
			}
			sid, err := s.newGatewaySecret(ctx, q, tenantID, userID, id, domain.SecretPurposeBackendManagement, *in.ManagementAPIKey, mgmtBoundDest)
			if err != nil {
				return err
			}
			managementSecret = text(sid)
		}
		p, err := q.CreateModelGatewayProvider(ctx, sqlc.CreateModelGatewayProviderParams{
			ID: id, TenantID: tenantID, PluginKey: spec.PluginKey, ProviderKind: kind, Name: spec.Name,
			UpstreamProvider: spec.UpstreamProvider, UpstreamBaseUrl: spec.UpstreamBaseURL, UpstreamConfig: spec.UpstreamConfig.JSON(),
			BaseApi: spec.BaseAPI, ChatBaseUrl: spec.ChatBaseURL, ResponsesBaseUrl: spec.ResponsesBaseURL,
			AnthropicBaseUrl: spec.AnthropicBaseURL, GeminiBaseUrl: spec.GeminiBaseURL, ModelsUrl: spec.ModelsURL, AuthHeader: spec.AuthHeader,
			FetchModels: fetchModels, BackendVersion: spec.BackendVersion,
			InferenceBaseUrl: spec.InferenceBaseURL, InferenceSecretID: inferenceSecret, ManagementBaseUrl: spec.ManagementBaseURL,
			ManagementSecretID: managementSecret, ExternalScopeRef: spec.ExternalScopeRef, Status: status,
			AllowedProjectIds: allowed, CreatedBy: text(userID), Conversion: spec.Conversion,
			ModelSync: modelSync, AutoDisableMissing: autoDisable,
		})
		if err != nil {
			return conflictOr(err, "a model gateway provider with this name already exists", "name")
		}
		var acctBoundDest string
		if len(initAccounts) > 0 {
			acctBoundDest, err = nativeProviderBoundDest(p)
			if err != nil {
				return err
			}
		}
		for _, a := range initAccounts {
			if _, err := s.insertAccountTx(ctx, q, tenantID, userID, id, a.label, a.authKind, a.apiKey, a.last4, a.status, acctBoundDest, a.limits); err != nil {
				return err
			}
		}
		for _, m := range initModels {
			if _, err := s.insertCatalogEntryTx(ctx, q, tenantID, userID, id, m.spec, m.enabled, m.price, m.priceRaw, m.priceSource, false); err != nil {
				return err
			}
		}
		if p, err = s.applyProviderExtras(ctx, q, tenantID, userID, p, providerExtraUpdates{
			syncChanged: syncOpts != (domain.ModelSyncOptions{}), syncOpts: syncOpts,
			effortRounding: in.EffortRounding,
			priceRate:      in.PriceRate, countFree: in.CountFree,
			useFirst: in.UseFirst, noStandIn: in.NoStandIn,
			optsChanged: opts != defOpts, curOpts: defOpts, nextOpts: opts,
			singleUpstreamAccount: in.SingleUpstreamAccount,
			setScope:              mscope != domain.GatewayManagementScopeNone, mscope: mscope, probeResult: domain.GatewayManagementProbePending,
			setAttest: dedicated,
		}, nil); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id,
			Params: map[string]any{
				"plugin_key": spec.PluginKey, "provider_kind": kind, "conversion": spec.Conversion, "name": spec.Name, "upstream_provider": spec.UpstreamProvider,
				"upstream_host": auditURLHost(spec.UpstreamBaseURL), "base_api": spec.BaseAPI, "chat_host": auditURLHost(spec.ChatBaseURL),
				"responses_host": auditURLHost(spec.ResponsesBaseURL), "anthropic_host": auditURLHost(spec.AnthropicBaseURL), "gemini_host": auditURLHost(spec.GeminiBaseURL), "models_host": auditURLHost(spec.ModelsURL),
				"auth_header": spec.AuthHeader, "fetch_models": fetchModels, "accounts_created": len(initAccounts), "models_created": len(initModels),
				"inference_host":  auditURLHost(spec.InferenceBaseURL),
				"management_host": auditURLHost(spec.ManagementBaseURL), "external_scope_ref": spec.ExternalScopeRef, "status": status,
				"allowed_project_ids": allowed, "inference_key_set": inferenceSecret.Valid, "management_key_set": managementSecret.Valid,
				"model_sync": modelSync, "auto_disable_missing": autoDisable,
				"disable_on_empty_list": syncOpts.DisableOnEmptyList, "notify_email": syncOpts.NotifyEmail,
				"effort_rounding": p.EffortRounding, "management_scope": mscope, "dedicated_attested": dedicated,
				"reconcile_quota_per_unit": opts.ReconcileQuotaPerUnit, "reconcile_scope": opts.ReconcileScope,
				"rotation_delete_original_key": opts.RotationDeleteOriginalKey,
				"single_upstream_account":      p.SingleUpstreamAccount,
			},
		}); err != nil {
			return err
		}
		out, err = gatewayProviderView(ctx, q, p)
		return err
	})
	if err != nil {
		return out, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	if mscope == domain.GatewayManagementScopeNone {
		return out, nil
	}
	return s.probeAfterSave(ctx, out)
}

func (s *ModelGatewayService) UpdateProvider(ctx context.Context, id string, in GatewayProviderInput) (*GatewayProvider, error) {
	if err := validKeys(in); err != nil {
		return nil, err
	}
	var out *GatewayProvider
	var reprobe bool
	err := s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		cur, err := loadGatewayProvider(ctx, q, tenantID, id, true)
		if err != nil {
			return err
		}
		var terminated int64
		if err := checkGatewayPlugin(ctx, q, tenantID, cur.PluginKey, s.failedPlugins); err != nil {
			return err
		}
		nextPluginKey := cur.PluginKey
		if pk := strings.TrimSpace(in.PluginKey); pk != "" && pk != cur.PluginKey {
			nextKind, kerr := domain.GatewayPluginKind(pk)
			if kerr != nil {
				return gatewayFieldErr(kerr)
			}
			if nextKind != cur.ProviderKind {
				return invalidArgument("plugin_key", errors.New("cannot switch between native and external connector kinds"))
			}
			if err := checkGatewayPlugin(ctx, q, tenantID, pk, s.failedPlugins); err != nil {
				return err
			}
			nextPluginKey = pk
		}
		pluginKeyChanged := nextPluginKey != cur.PluginKey
		if in.InferenceAPIKey != nil || pluginKeyChanged ||
			(in.InferenceBaseURL != nil && strings.TrimSpace(*in.InferenceBaseURL) != cur.InferenceBaseUrl) ||
			(in.ManagementBaseURL != nil && strings.TrimSpace(*in.ManagementBaseURL) != cur.ManagementBaseUrl) {
			if _, err := q.GetActiveModelGatewayOperation(ctx, sqlc.GetActiveModelGatewayOperationParams{TenantID: tenantID, ProviderID: id}); err == nil {
				return errs.New(errs.CodeOperationPending, "a key rotation of this connection is in progress")
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		nextSingleUpstream := in.SingleUpstreamAccount
		if pluginKeyChanged && nextSingleUpstream == nil && cur.SingleUpstreamAccount && !domain.SingleUpstreamAccountPlugin(nextPluginKey) {
			f := false
			nextSingleUpstream = &f
		}
		if err := checkSingleUpstreamAccount(nextSingleUpstream, cur.ProviderKind, nextPluginKey); err != nil {
			return err
		}
		removeManagement := in.ManagementBaseURL != nil && *in.ManagementBaseURL == "" && in.ManagementAPIKey == nil
		curCloudCfg, _ := domain.ParseUpstreamCloudConfig(cur.UpstreamConfig)
		nextUpstreamProvider := cur.UpstreamProvider
		if up := strings.TrimSpace(in.UpstreamProvider); up != "" && up != cur.UpstreamProvider {
			if cur.ProviderKind != domain.GatewayKindNative {
				return invalidArgument("upstream_provider", errors.New("only opengent native providers support upstream_provider"))
			}
			nextUpstreamProvider = up
		}
		nextCloudCfg := curCloudCfg
		if nextUpstreamProvider != cur.UpstreamProvider && in.UpstreamConfig == nil {
			nextCloudCfg = domain.UpstreamCloudConfig{}
		}
		spec := domain.GatewayProviderSpec{
			PluginKey: nextPluginKey, Name: cur.Name, Conversion: cur.Conversion, UpstreamProvider: nextUpstreamProvider, UpstreamBaseURL: cur.UpstreamBaseUrl,
			UpstreamConfig: nextCloudCfg,
			BaseAPI:        cur.BaseApi, ChatBaseURL: cur.ChatBaseUrl, ResponsesBaseURL: cur.ResponsesBaseUrl,
			AnthropicBaseURL: cur.AnthropicBaseUrl, GeminiBaseURL: cur.GeminiBaseUrl, ModelsURL: cur.ModelsUrl, AuthHeader: cur.AuthHeader,
			BackendVersion: cur.BackendVersion, ExternalScopeRef: cur.ExternalScopeRef, InferenceBaseURL: cur.InferenceBaseUrl,
			ManagementBaseURL: cur.ManagementBaseUrl, HasInferenceKey: cur.InferenceSecretID.Valid || in.InferenceAPIKey != nil,
			HasManagementKey: (cur.ManagementSecretID.Valid && !removeManagement) || in.ManagementAPIKey != nil,
		}
		applyProviderInput(&spec, in)
		perProtocolUpdated := in.ChatBaseURL != nil || in.ResponsesBaseURL != nil || in.AnthropicBaseURL != nil || in.GeminiBaseURL != nil
		hadPerProtocol := cur.ChatBaseUrl != "" || cur.ResponsesBaseUrl != "" || cur.AnthropicBaseUrl != "" || cur.GeminiBaseUrl != ""
		if perProtocolUpdated && hadPerProtocol && in.UpstreamBaseURL == nil {
			if !spec.HasProtocolBaseURLs() {
				spec.UpstreamBaseURL = ""
			} else {
				curSpec := domain.GatewayProviderSpec{
					BaseAPI: cur.BaseApi, ChatBaseURL: cur.ChatBaseUrl, ResponsesBaseURL: cur.ResponsesBaseUrl, AnthropicBaseURL: cur.AnthropicBaseUrl, GeminiBaseURL: cur.GeminiBaseUrl,
				}
				if cur.UpstreamBaseUrl == curSpec.PrimaryLegacyURL() {
					spec.UpstreamBaseURL = ""
				}
			}
		}
		spec, _, err = spec.Normalize()
		if err != nil {
			return gatewayFieldErr(err)
		}
		nextStatus := cur.Status
		assign(&nextStatus, in.Status)
		if domain.IsSubscriptionUpstreamProvider(spec.UpstreamProvider) && (cur.UpstreamProvider != spec.UpstreamProvider || nextStatus != domain.GatewayStatusDisabled) {
			if err := requireNativeSubscriptionProvidersD129(ctx, q, tenantID); err != nil {
				return err
			}
		}
		pluginChanged := cur.UpstreamProvider != spec.UpstreamProvider || spec.UpstreamConfig.PluginID != curCloudCfg.PluginID
		if domain.IsMagpiePluginProvider(spec.UpstreamProvider) && (pluginChanged || nextStatus != domain.GatewayStatusDisabled) {
			if err := resolveMagpieProviderPlugin(ctx, q, tenantID, &spec); err != nil {
				return err
			}
		}
		fetchModels := cur.FetchModels
		if in.FetchModels != nil {
			fetchModels = *in.FetchModels
		}
		curOptions := providerManagementOptions(cur)
		baseOptions := curOptions
		if pluginKeyChanged {
			if domain.ValidateConnectionManagementOptions(cur.ProviderKind, spec.PluginKey, baseOptions) != nil {
				baseOptions = domain.DefaultConnectionManagementOptions()
			}
		}
		options := in.managementOptions(baseOptions)
		if pluginKeyChanged || options != curOptions {
			if err := domain.ValidateConnectionManagementOptions(cur.ProviderKind, spec.PluginKey, options); err != nil {
				return gatewayFieldErr(err)
			}
		}
		mscope := cur.ManagementScope
		assign(&mscope, in.ManagementScope)
		if pluginKeyChanged && in.ManagementScope == nil && mscope != domain.GatewayManagementScopeNone {
			if s.validateManagementScope(mscope, cur.ProviderKind, spec.PluginKey, spec.HasManagementKey, spec.ExternalScopeRef) != nil {
				mscope = domain.GatewayManagementScopeNone
			}
		}
		if mscope != cur.ManagementScope || mscope != domain.GatewayManagementScopeNone {
			if err := s.validateManagementScope(mscope, cur.ProviderKind, spec.PluginKey, spec.HasManagementKey, spec.ExternalScopeRef); err != nil {
				return err
			}
		}
		dedicated := mscope == domain.GatewayManagementScopeDedicated
		attest := dedicated && (cur.ManagementScope != mscope || pluginKeyChanged || spec.InferenceBaseURL != cur.InferenceBaseUrl ||
			spec.ManagementBaseURL != cur.ManagementBaseUrl || in.DedicatedAttestation != nil)
		clearAttest := !dedicated && cur.DedicatedAttestedAt.Valid
		if attest {
			if err := s.dedicatedPrecheck(deref(in.DedicatedAttestation), spec.Name, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
				return err
			}
			if err := s.dedicatedAllowed(ctx, q, tenantID, spec.PluginKey, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
				return err
			}
		}
		reprobe = mscope != domain.GatewayManagementScopeNone && (mscope != cur.ManagementScope || pluginKeyChanged || in.ManagementAPIKey != nil ||
			spec.ManagementBaseURL != cur.ManagementBaseUrl || spec.ExternalScopeRef != cur.ExternalScopeRef || attest)
		clearProbe := mscope == domain.GatewayManagementScopeNone && (cur.ManagementScope != mscope || cur.ManagementResult != "")
		backendChanged := providerBackendChanged(cur, spec)
		if cur.ProviderKind != domain.GatewayKindNative && (len(in.AccountKeys) > 0 || in.DiscardCredentials) {
			return invalidArgument("account_keys", errors.New("account_keys and discard_credentials are only supported for opengent native providers"))
		}
		type pendingAccountRotation struct {
			accountID string
			secretID  string
			credVal   string
			last4     string
		}
		var (
			accountRotations  []pendingAccountRotation
			discardAccountIDs []string
			orphanSecrets     []string
			nativeBoundDest   string
		)
		if cur.ProviderKind == domain.GatewayKindNative {
			oldDests, oldOK := nativeProviderDestinations(cur)
			newDests, newOK := nativeSpecDestinations(spec)
			destChanged := !oldOK || !newOK || !domain.AuthorizeCredentialDestinations(oldDests, newDests)
			if len(in.AccountKeys) > 0 {
				if !newOK || len(newDests) == 0 {
					return invalidArgument("upstream_base_url", errors.New("provider destination URL is invalid for credential binding"))
				}
				nativeBoundDest = domain.SerializeBoundDestinations(newDests)
			}
			if destChanged || len(in.AccountKeys) > 0 {
				lockedAccounts, err := q.ListModelGatewayAccountsForUpdate(ctx, sqlc.ListModelGatewayAccountsForUpdateParams{
					TenantID: tenantID, ProviderID: id,
				})
				if err != nil {
					return err
				}
				acctByID := make(map[string]sqlc.ListModelGatewayAccountsForUpdateRow, len(lockedAccounts))
				for _, a := range lockedAccounts {
					acctByID[a.ID] = a
				}
				replByID := make(map[string]string, len(in.AccountKeys))
				for _, rep := range in.AccountKeys {
					aid := strings.TrimSpace(rep.AccountID)
					acct, exists := acctByID[aid]
					if !exists {
						return invalidArgument("account_keys", fmt.Errorf("account %s does not belong to this provider", aid))
					}
					if acct.AuthKind == domain.AccountAuthOAuthSubscription || acct.AuthKind == domain.AccountAuthDeviceCode {
						return invalidArgument("account_keys", fmt.Errorf("subscription account %s cannot be replaced with an api_key; use discard_credentials", aid))
					}
					credVal, last4, verr := domain.ValidateGatewayCredential(spec.UpstreamProvider, acct.AuthKind, rep.APIKey)
					if verr != nil {
						return gatewayFieldErr(verr)
					}
					replByID[aid] = credVal
					accountRotations = append(accountRotations, pendingAccountRotation{
						accountID: aid, secretID: acct.SecretID.String, credVal: credVal, last4: last4,
					})
				}
				if destChanged {
					var uncovered []string
					for _, a := range lockedAccounts {
						if !a.SecretID.Valid {
							continue
						}
						if _, ok := replByID[a.ID]; !ok {
							uncovered = append(uncovered, a.ID)
						}
					}
					if len(uncovered) > 0 {
						if !in.DiscardCredentials {
							return errs.New(errs.CodeCredentialRebindRequired,
								"changing provider destination requires replacing all saved account credentials or setting discard_credentials=true").
								WithDetails(map[string]any{
									"fields":      []string{"account_keys", "discard_credentials"},
									"account_ids": uncovered,
									"reason":      "destination_changed",
								})
						}
						for _, aid := range uncovered {
							discardAccountIDs = append(discardAccountIDs, aid)
							if secID := acctByID[aid].SecretID.String; secID != "" {
								orphanSecrets = append(orphanSecrets, secID)
							}
						}
					}
				}
			}
		} else {
			oldInfDest, oldInfOK := domain.CredentialDestinationKey(cur.InferenceBaseUrl)
			newInfDest, newInfOK := domain.CredentialDestinationKey(spec.InferenceBaseURL)
			infDestChanged := !oldInfOK || !newInfOK || oldInfDest != newInfDest || pluginKeyChanged

			oldMgmtDest, oldMgmtOK := domain.CredentialDestinationKey(cur.ManagementBaseUrl)
			newMgmtDest, newMgmtOK := domain.CredentialDestinationKey(spec.ManagementBaseURL)
			mgmtDestChanged := spec.ManagementBaseURL != "" && (!oldMgmtOK || !newMgmtOK || oldMgmtDest != newMgmtDest || pluginKeyChanged)

			newAPIUsesInfOnMgmt := domain.PluginUsesInferenceOnManagement(cur.PluginKey) || domain.PluginUsesInferenceOnManagement(spec.PluginKey)
			var missingFields []string
			if cur.InferenceSecretID.Valid && in.InferenceAPIKey == nil && (infDestChanged || (newAPIUsesInfOnMgmt && mgmtDestChanged)) {
				missingFields = append(missingFields, "inference_api_key")
			}
			if cur.ManagementSecretID.Valid && !removeManagement && in.ManagementAPIKey == nil && mgmtDestChanged {
				missingFields = append(missingFields, "management_api_key")
			}
			if len(missingFields) > 0 {
				return errs.New(errs.CodeCredentialRebindRequired,
					"changing connector destination or plugin requires providing fresh credentials").
					WithDetails(map[string]any{
						"fields": missingFields,
						"reason": "destination_changed",
					})
			}
		}
		if pluginKeyChanged || backendChanged {
			ended, err := q.DeleteModelContinuationBindingsForProvider(ctx, sqlc.DeleteModelContinuationBindingsForProviderParams{
				TenantID: tenantID, ProviderID: id,
			})
			if err != nil {
				return err
			}
			terminated = ended
		}
		allowed := cur.AllowedProjectIds
		if in.AllowedProjectIDs != nil {
			if allowed, err = checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs); err != nil {
				return err
			}
		}
		status := cur.Status
		assign(&status, in.Status)
		modelSync := cur.ModelSync
		assign(&modelSync, in.ModelSync)
		autoDisable := cur.AutoDisableMissing
		if in.AutoDisableMissing != nil {
			autoDisable = *in.AutoDisableMissing
		}
		changed := map[string]any{}
		if autoDisable != cur.AutoDisableMissing {
			changed["auto_disable_missing"] = autoDisable
		}
		curOpts := domain.ModelSyncOptions{DisableOnEmptyList: cur.DisableOnEmptyList, NotifyEmail: cur.NotifyEmail}
		syncOpts, field, err := domain.ResolveModelSyncOptions(autoDisable, curOpts, in.DisableOnEmptyList, in.NotifyEmail, s.notifier.MailEnabled())
		if err != nil {
			return invalidArgument(field, err)
		}
		if syncOpts.DisableOnEmptyList != curOpts.DisableOnEmptyList {
			changed["disable_on_empty_list"] = syncOpts.DisableOnEmptyList
		}
		if syncOpts.NotifyEmail != curOpts.NotifyEmail {
			changed["notify_email"] = syncOpts.NotifyEmail
		}
		for k, v := range map[string][2]string{
			"plugin_key": {cur.PluginKey, spec.PluginKey}, "upstream_provider": {cur.UpstreamProvider, spec.UpstreamProvider},
			"name": {cur.Name, spec.Name}, "conversion": {cur.Conversion, spec.Conversion},
			"upstream_host":      {auditURLHost(cur.UpstreamBaseUrl), auditURLHost(spec.UpstreamBaseURL)},
			"base_api":           {cur.BaseApi, spec.BaseAPI},
			"chat_host":          {auditURLHost(cur.ChatBaseUrl), auditURLHost(spec.ChatBaseURL)},
			"responses_host":     {auditURLHost(cur.ResponsesBaseUrl), auditURLHost(spec.ResponsesBaseURL)},
			"anthropic_host":     {auditURLHost(cur.AnthropicBaseUrl), auditURLHost(spec.AnthropicBaseURL)},
			"gemini_host":        {auditURLHost(cur.GeminiBaseUrl), auditURLHost(spec.GeminiBaseURL)},
			"models_host":        {auditURLHost(cur.ModelsUrl), auditURLHost(spec.ModelsURL)},
			"auth_header":        {cur.AuthHeader, spec.AuthHeader},
			"backend_version":    {cur.BackendVersion, spec.BackendVersion},
			"inference_host":     {auditURLHost(cur.InferenceBaseUrl), auditURLHost(spec.InferenceBaseURL)},
			"management_host":    {auditURLHost(cur.ManagementBaseUrl), auditURLHost(spec.ManagementBaseURL)},
			"external_scope_ref": {cur.ExternalScopeRef, spec.ExternalScopeRef},
			"status":             {cur.Status, status}, "model_sync": {cur.ModelSync, modelSync},
		} {
			if v[0] != v[1] {
				changed[k] = v[1]
			}
		}
		if cur.UpstreamBaseUrl != spec.UpstreamBaseURL || cur.ChatBaseUrl != spec.ChatBaseURL ||
			cur.ResponsesBaseUrl != spec.ResponsesBaseURL || cur.AnthropicBaseUrl != spec.AnthropicBaseURL ||
			cur.GeminiBaseUrl != spec.GeminiBaseURL ||
			cur.ModelsUrl != spec.ModelsURL || cur.InferenceBaseUrl != spec.InferenceBaseURL ||
			cur.ManagementBaseUrl != spec.ManagementBaseURL {
			changed["endpoints_changed"] = true
		}
		if fetchModels != cur.FetchModels {
			changed["fetch_models"] = fetchModels
		}
		if !slices.Equal(allowed, cur.AllowedProjectIds) {
			changed["allowed_project_ids"] = allowed
		}
		if terminated > 0 {
			changed["continuations_terminated"] = terminated
		}
		inferenceSecret, managementSecret := cur.InferenceSecretID, cur.ManagementSecretID
		if in.InferenceAPIKey != nil {
			infBoundDest, err := externalInferenceBoundDest(spec.PluginKey, spec.InferenceBaseURL, spec.ManagementBaseURL)
			if err != nil {
				return err
			}
			if err := s.rotateGatewaySecret(ctx, q, tenantID, inferenceSecret.String, domain.SecretPurposeBackendInference, *in.InferenceAPIKey, infBoundDest); err != nil {
				return err
			}
			changed["inference_key_rotated"] = true
		}
		switch {
		case in.ManagementAPIKey != nil && managementSecret.Valid:
			mgmtBoundDest, err := externalURLBoundDest("management_base_url", spec.ManagementBaseURL)
			if err != nil {
				return err
			}
			if err := s.rotateGatewaySecret(ctx, q, tenantID, managementSecret.String, domain.SecretPurposeBackendManagement, *in.ManagementAPIKey, mgmtBoundDest); err != nil {
				return err
			}
			changed["management_key_rotated"] = true
		case in.ManagementAPIKey != nil:
			mgmtBoundDest, err := externalURLBoundDest("management_base_url", spec.ManagementBaseURL)
			if err != nil {
				return err
			}
			sid, err := s.newGatewaySecret(ctx, q, tenantID, userID, id, domain.SecretPurposeBackendManagement, *in.ManagementAPIKey, mgmtBoundDest)
			if err != nil {
				return err
			}
			managementSecret, changed["management_key_set"] = text(sid), true
		case removeManagement && managementSecret.Valid:
			orphanSecrets = append(orphanSecrets, managementSecret.String)
			managementSecret, changed["management_key_removed"] = pgtype.Text{}, true
		}
		for _, rot := range accountRotations {
			if rot.secretID != "" {
				if err := s.rotateGatewaySecretWithLast4(ctx, q, tenantID, rot.secretID, domain.SecretPurposeUpstreamCredential, rot.credVal, rot.last4, nativeBoundDest); err != nil {
					return err
				}
			} else {
				sid, err := s.newGatewaySecretWithLast4(ctx, q, tenantID, userID, rot.accountID, domain.SecretPurposeUpstreamCredential, rot.credVal, rot.last4, nativeBoundDest)
				if err != nil {
					return err
				}
				if _, err := q.UpdateModelGatewayAccount(ctx, sqlc.UpdateModelGatewayAccountParams{
					TenantID: tenantID, ProviderID: id, ID: rot.accountID, SecretID: text(sid),
				}); err != nil {
					return err
				}
			}
		}
		if len(accountRotations) > 0 {
			changed["account_keys_rotated"] = len(accountRotations)
		}
		for _, aid := range discardAccountIDs {
			if _, err := q.ClearModelGatewayAccountCredential(ctx, sqlc.ClearModelGatewayAccountCredentialParams{
				TenantID: tenantID, ProviderID: id, ID: aid,
			}); err != nil {
				return err
			}
		}
		if len(discardAccountIDs) > 0 {
			changed["credentials_discarded"] = len(discardAccountIDs)
		}
		p, err := q.UpdateModelGatewayProvider(ctx, sqlc.UpdateModelGatewayProviderParams{
			TenantID: tenantID, ID: id, PluginKey: spec.PluginKey, Name: spec.Name, Conversion: spec.Conversion,
			UpstreamProvider: spec.UpstreamProvider, UpstreamBaseUrl: spec.UpstreamBaseURL,
			UpstreamConfig: spec.UpstreamConfig.JSON(),
			BaseApi:        spec.BaseAPI, ChatBaseUrl: spec.ChatBaseURL, ResponsesBaseUrl: spec.ResponsesBaseURL,
			AnthropicBaseUrl: spec.AnthropicBaseURL, GeminiBaseUrl: spec.GeminiBaseURL, ModelsUrl: spec.ModelsURL, AuthHeader: spec.AuthHeader,
			FetchModels: fetchModels, BackendVersion: spec.BackendVersion,
			InferenceBaseUrl: spec.InferenceBaseURL, InferenceSecretID: inferenceSecret, ManagementBaseUrl: spec.ManagementBaseURL,
			ManagementSecretID: managementSecret, ExternalScopeRef: spec.ExternalScopeRef, Status: status, AllowedProjectIds: allowed,
			ModelSync: modelSync, AutoDisableMissing: autoDisable,
		})
		if err != nil {
			return conflictOr(err, "a model gateway provider with this name already exists", "name")
		}
		if err := s.deleteGatewaySecrets(ctx, q, tenantID, orphanSecrets...); err != nil {
			return err
		}
		probeResult := ""
		if reprobe {
			probeResult = domain.GatewayManagementProbePending
		}
		if p, err = s.applyProviderExtras(ctx, q, tenantID, userID, p, providerExtraUpdates{
			syncChanged: syncOpts != curOpts, syncOpts: syncOpts,
			effortRounding: in.EffortRounding,
			priceRate:      in.PriceRate, countFree: in.CountFree,
			useFirst: in.UseFirst, noStandIn: in.NoStandIn,
			optsChanged: options != curOptions, curOpts: curOptions, nextOpts: options,
			singleUpstreamAccount: nextSingleUpstream,
			setScope:              reprobe || clearProbe, mscope: mscope, probeResult: probeResult,
			setAttest: attest, clearAttest: clearAttest,
		}, changed); err != nil {
			return err
		}
		cascaded, err := cascadeProviderUpdateTx(ctx, q, s.clock, s.audit, tenantID, userID, cur, p)
		if err != nil {
			return err
		}
		if len(cascaded) > 0 {
			changed["cascaded_route_groups"] = detachedRouteGroupsAuditParam(cascaded)
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id, Params: changed,
		}); err != nil {
			return err
		}
		out, err = gatewayProviderView(ctx, q, p)
		return err
	})
	if err != nil {
		return out, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	if !reprobe {
		return out, nil
	}
	return s.probeAfterSave(ctx, out)
}

func nativeProviderDestinations(p sqlc.ModelGatewayProvider) ([]string, bool) {
	cloudCfg, _ := domain.ParseUpstreamCloudConfig(p.UpstreamConfig)
	return domain.NativeProviderDestinationKeys(savedProviderURLSet(p), cloudCfg)
}

func nativeSpecDestinations(spec domain.GatewayProviderSpec) ([]string, bool) {
	return domain.NativeProviderDestinationKeys(domain.SavedProviderURLSet{
		UpstreamProvider: spec.UpstreamProvider,
		UpstreamBaseURL:  spec.UpstreamBaseURL,
		ChatBaseURL:      spec.ChatBaseURL,
		ResponsesBaseURL: spec.ResponsesBaseURL,
		AnthropicBaseURL: spec.AnthropicBaseURL,
		GeminiBaseURL:    spec.GeminiBaseURL,
		ModelsURL:        spec.ModelsURL,
	}, spec.UpstreamConfig)
}

func nativeProviderBoundDest(p sqlc.ModelGatewayProvider) (string, error) {
	keys, ok := nativeProviderDestinations(p)
	if !ok || len(keys) == 0 {
		return "", invalidArgument("upstream_base_url", errors.New("provider destination URL is invalid for credential binding"))
	}
	return domain.SerializeBoundDestinations(keys), nil
}

func externalURLBoundDest(field, raw string) (string, error) {
	k, ok := domain.CredentialDestinationKey(raw)
	if !ok {
		return "", invalidArgument(field, errors.New("destination URL is invalid for credential binding"))
	}
	return k, nil
}

func externalInferenceBoundDest(pluginKey, infURL, mgmtURL string) (string, error) {
	infDest, err := externalURLBoundDest("inference_base_url", infURL)
	if err != nil {
		return "", err
	}
	keys := []string{infDest}
	if domain.PluginUsesInferenceOnManagement(pluginKey) && strings.TrimSpace(mgmtURL) != "" {
		mgmtDest, err := externalURLBoundDest("management_base_url", mgmtURL)
		if err != nil {
			return "", err
		}
		keys = append(keys, mgmtDest)
	}
	return domain.SerializeBoundDestinations(keys), nil
}

func sameNativeWireEndpoint(oldEff, newEff domain.ResolvedProviderURL, proto string) bool {
	if oldEff.Raw == "" && newEff.Raw == "" {
		return true
	}
	if oldEff.Raw == "" || newEff.Raw == "" {
		return false
	}
	oldScheme, oldHost, oldPath, oldOK := domain.EffectiveWireEndpointURL(oldEff.Raw, proto, oldEff.PathStyle)
	newScheme, newHost, newPath, newOK := domain.EffectiveWireEndpointURL(newEff.Raw, proto, newEff.PathStyle)
	return oldOK && newOK && oldScheme == newScheme && oldHost == newHost && oldPath == newPath
}

func providerBackendChanged(cur sqlc.ModelGatewayProvider, spec domain.GatewayProviderSpec) bool {
	if spec.InferenceBaseURL != cur.InferenceBaseUrl || spec.ExternalScopeRef != cur.ExternalScopeRef {
		return true
	}
	curSet := savedProviderURLSet(cur)
	newSet := domain.SavedProviderURLSet{
		UpstreamProvider: spec.UpstreamProvider,
		UpstreamBaseURL:  spec.UpstreamBaseURL,
		ChatBaseURL:      spec.ChatBaseURL,
		ResponsesBaseURL: spec.ResponsesBaseURL,
		AnthropicBaseURL: spec.AnthropicBaseURL,
		GeminiBaseURL:    spec.GeminiBaseURL,
		ModelsURL:        spec.ModelsURL,
	}
	primary, hasSinglePrimary := curSet.PrimaryConfiguredURL()
	allowSameOriginAddition := func(oldVal, newVal string) bool {
		if oldVal != "" || newVal == "" {
			return false
		}
		return hasSinglePrimary && domain.SameOriginAndPrefix(newVal, primary)
	}
	isLegacyToPerProtocolMigration := cur.UpstreamBaseUrl != "" &&
		cur.ChatBaseUrl == "" && cur.ResponsesBaseUrl == "" && cur.AnthropicBaseUrl == "" && cur.GeminiBaseUrl == "" &&
		spec.HasProtocolBaseURLs()

	curCloud, _ := domain.ParseUpstreamCloudConfig(cur.UpstreamConfig)
	for _, proto := range []string{domain.GatewayProtocolChat, domain.GatewayProtocolResponses, domain.GatewayProtocolAnthropic, domain.GatewayProtocolGemini} {
		oldEff, _ := domain.ResolveNativeProviderURLWithGemini(cur.UpstreamProvider, curCloud, cur.UpstreamBaseUrl, cur.ChatBaseUrl, cur.ResponsesBaseUrl, cur.AnthropicBaseUrl, cur.GeminiBaseUrl, proto)
		newEff, _ := domain.ResolveNativeProviderURLWithGemini(spec.UpstreamProvider, spec.UpstreamConfig, spec.UpstreamBaseURL, spec.ChatBaseURL, spec.ResponsesBaseURL, spec.AnthropicBaseURL, spec.GeminiBaseURL, proto)
		if sameNativeWireEndpoint(oldEff, newEff, proto) {
			continue
		}
		if allowSameOriginAddition(oldEff.Raw, newEff.Raw) {
			continue
		}
		if isLegacyToPerProtocolMigration && newEff.Raw == "" {
			continue
		}
		return true
	}
	if spec.ModelsURL != cur.ModelsUrl || isLegacyToPerProtocolMigration {
		oldScheme, oldHost, oldPath, oldOK := domain.EffectiveProviderCatalogURL(curSet, cur.BaseApi)
		newScheme, newHost, newPath, newOK := domain.EffectiveProviderCatalogURL(newSet, spec.BaseAPI)
		if !oldOK || !newOK || oldScheme != newScheme || oldHost != newHost || oldPath != newPath {
			return true
		}
	}
	if spec.UpstreamBaseURL != cur.UpstreamBaseUrl && !isLegacyToPerProtocolMigration && !allowSameOriginAddition(cur.UpstreamBaseUrl, spec.UpstreamBaseURL) {
		return true
	}
	return false
}
