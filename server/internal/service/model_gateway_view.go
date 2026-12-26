package service

import (
	"encoding/json"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type GatewayProvider struct {
	ID                        string
	PluginKey                 string
	PluginVersion             string
	ProviderKind              string
	Name                      string
	Conversion                string
	UpstreamProvider          string
	UpstreamBaseURL           string
	UpstreamConfig            domain.UpstreamCloudConfig
	BaseAPI                   string
	ChatBaseURL               string
	ResponsesBaseURL          string
	AnthropicBaseURL          string
	GeminiBaseURL             string
	ModelsURL                 string
	AuthHeader                string
	FetchModels               bool
	BackendVersion            string
	InferenceBaseURL          string
	ManagementBaseURL         string
	ExternalScopeRef          string
	Status                    string
	AllowedProjectIDs         []string
	ModelSync                 string
	AutoDisableMissing        bool
	DisableOnEmptyList        bool
	NotifyEmail               bool
	LastSyncedAt              *time.Time
	LastSyncResult            string
	EffortRounding            string
	PriceRate                 float64
	CountFree                 bool
	UseFirst                  bool
	NoStandIn                 bool
	ManagementScope           string
	ManagementIdentity        string
	ManagementResult          string
	ManagementCheckedAt       *time.Time
	DedicatedAttestedBy       string
	DedicatedAttestedAt       *time.Time
	ReconcileQuotaPerUnit     bool
	ReconcileScope            string
	RotationDeleteOriginalKey bool
	SingleUpstreamAccount     bool
	CreatedAt                 time.Time
	UpdatedAt                 time.Time

	InferenceKeyLast4, ManagementKeyLast4 string
}

func gatewayProviderFromListRow(r sqlc.ListModelGatewayProvidersRow) sqlc.ModelGatewayProvider {
	return sqlc.ModelGatewayProvider{
		ID: r.ID, PluginKey: r.PluginKey, PluginVersion: r.PluginVersion, ProviderKind: r.ProviderKind, Name: r.Name,
		Conversion: r.Conversion, UpstreamProvider: r.UpstreamProvider, UpstreamBaseUrl: r.UpstreamBaseUrl, UpstreamConfig: r.UpstreamConfig,
		BaseApi: r.BaseApi, ChatBaseUrl: r.ChatBaseUrl, ResponsesBaseUrl: r.ResponsesBaseUrl,
		AnthropicBaseUrl: r.AnthropicBaseUrl, GeminiBaseUrl: r.GeminiBaseUrl, ModelsUrl: r.ModelsUrl,
		AuthHeader: r.AuthHeader, FetchModels: r.FetchModels, BackendVersion: r.BackendVersion,
		InferenceBaseUrl: r.InferenceBaseUrl, InferenceSecretID: r.InferenceSecretID,
		ManagementBaseUrl: r.ManagementBaseUrl, ManagementSecretID: r.ManagementSecretID,
		ExternalScopeRef: r.ExternalScopeRef, Status: r.Status, AllowedProjectIds: r.AllowedProjectIds,
		ModelSync: r.ModelSync, AutoDisableMissing: r.AutoDisableMissing, DisableOnEmptyList: r.DisableOnEmptyList,
		NotifyEmail: r.NotifyEmail, LastSyncedAt: r.LastSyncedAt, LastSyncResult: r.LastSyncResult,
		EffortRounding: r.EffortRounding, PriceRate: r.PriceRate, CountFree: r.CountFree,
		UseFirst: r.UseFirst, NoStandIn: r.NoStandIn,
		ManagementScope: r.ManagementScope, ManagementIdentity: r.ManagementIdentity,
		ManagementResult: r.ManagementResult, ManagementCheckedAt: r.ManagementCheckedAt,
		DedicatedAttestedBy: r.DedicatedAttestedBy, DedicatedAttestedAt: r.DedicatedAttestedAt,
		ReconcileQuotaPerUnit: r.ReconcileQuotaPerUnit, ReconcileScope: r.ReconcileScope,
		RotationDeleteOriginalKey: r.RotationDeleteOriginalKey, SingleUpstreamAccount: r.SingleUpstreamAccount,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

func newGatewayProvider(p sqlc.ModelGatewayProvider, inferenceLast4, managementLast4 string) *GatewayProvider {
	cloudCfg, _ := domain.ParseUpstreamCloudConfig(p.UpstreamConfig)
	return &GatewayProvider{
		ID: p.ID, PluginKey: p.PluginKey, PluginVersion: p.PluginVersion, ProviderKind: p.ProviderKind, Name: p.Name,
		Conversion: p.Conversion, UpstreamProvider: p.UpstreamProvider, UpstreamBaseURL: p.UpstreamBaseUrl, UpstreamConfig: cloudCfg,
		BaseAPI: p.BaseApi, ChatBaseURL: p.ChatBaseUrl, ResponsesBaseURL: p.ResponsesBaseUrl,
		AnthropicBaseURL: p.AnthropicBaseUrl, GeminiBaseURL: p.GeminiBaseUrl, ModelsURL: p.ModelsUrl, AuthHeader: p.AuthHeader, FetchModels: p.FetchModels,
		BackendVersion: p.BackendVersion, InferenceBaseURL: p.InferenceBaseUrl, ManagementBaseURL: p.ManagementBaseUrl,
		ExternalScopeRef: p.ExternalScopeRef, Status: p.Status, AllowedProjectIDs: p.AllowedProjectIds,
		ModelSync: p.ModelSync, AutoDisableMissing: p.AutoDisableMissing, DisableOnEmptyList: p.DisableOnEmptyList,
		NotifyEmail: p.NotifyEmail, LastSyncedAt: utcTimePtr(p.LastSyncedAt), LastSyncResult: p.LastSyncResult,
		EffortRounding: p.EffortRounding, PriceRate: numericToPriceRate(p.PriceRate), CountFree: p.CountFree,
		UseFirst: p.UseFirst, NoStandIn: p.NoStandIn,
		ManagementScope: p.ManagementScope, ManagementIdentity: p.ManagementIdentity,
		ManagementResult: p.ManagementResult, ManagementCheckedAt: utcTimePtr(p.ManagementCheckedAt),
		DedicatedAttestedBy: p.DedicatedAttestedBy.String, DedicatedAttestedAt: utcTimePtr(p.DedicatedAttestedAt),
		ReconcileQuotaPerUnit: p.ReconcileQuotaPerUnit, ReconcileScope: p.ReconcileScope,
		RotationDeleteOriginalKey: p.RotationDeleteOriginalKey, SingleUpstreamAccount: p.SingleUpstreamAccount,
		CreatedAt: p.CreatedAt.Time.UTC(), UpdatedAt: p.UpdatedAt.Time.UTC(),
		InferenceKeyLast4: inferenceLast4, ManagementKeyLast4: managementLast4,
	}
}

type GatewayAccount struct {
	ID                 string
	ProviderID         string
	AccountLabel       string
	AuthKind           string
	Status             string
	ExternalAccountRef string
	CredentialLast4    string
	PlanType           string
	TokenExpiresAt     *time.Time
	LastErrorCode      string
	QuotaSnapshot      *domain.SubscriptionQuotaSnapshot
	TosAcceptedBy      string
	TosAcceptedAt      *time.Time
	Limits             domain.AccountLimits
	ObservedAt         *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time

	row sqlc.ModelGatewayAccount
}

func newGatewayAccount(a sqlc.ModelGatewayAccount, credentialLast4 string) *GatewayAccount {
	return &GatewayAccount{
		ID: a.ID, ProviderID: a.ProviderID, AccountLabel: a.AccountLabel, AuthKind: a.AuthKind, Status: a.Status,
		ExternalAccountRef: a.ExternalAccountRef, CredentialLast4: credentialLast4,
		PlanType: a.PlanType, TokenExpiresAt: utcTimePtr(a.TokenExpiresAt), LastErrorCode: a.LastErrorCode,
		QuotaSnapshot: domain.ParseSubscriptionQuotaSnapshot(a.QuotaSnapshot),
		TosAcceptedBy: a.TosAcceptedBy.String, TosAcceptedAt: utcTimePtr(a.TosAcceptedAt),
		Limits:     domain.AccountLimits{MaxConcurrency: int4Ptr(a.MaxConcurrency), MaxRPM: int4Ptr(a.MaxRpm)},
		ObservedAt: utcTimePtr(a.ObservedAt), CreatedAt: a.CreatedAt.Time.UTC(), UpdatedAt: a.UpdatedAt.Time.UTC(),
		row: a,
	}
}

type GatewaySubscriptionSignin struct {
	ID               string
	ProviderID       string
	UpstreamProvider string
	FlowKind         string
	EnterpriseHost   string
	AccountLabel     string
	Status           string
	UserCode         string
	VerificationURI  string
	AuthorizeURL     string
	PollIntervalSec  int32
	AccountID        string
	ErrorCode        string
	ExpiresAt        time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

func newGatewaySubscriptionSignin(r sqlc.ModelGatewaySubscriptionSignin) *GatewaySubscriptionSignin {
	out := &GatewaySubscriptionSignin{
		ID: r.ID, ProviderID: r.ProviderID, UpstreamProvider: r.UpstreamProvider,
		FlowKind: r.FlowKind, EnterpriseHost: r.EnterpriseHost, AccountLabel: r.AccountLabel,
		Status: r.Status, VerificationURI: r.VerificationUri, PollIntervalSec: r.PollIntervalSec,
		AccountID: r.AccountID.String, ErrorCode: r.ErrorCode,
		ExpiresAt: r.ExpiresAt.Time.UTC(), CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
	}
	if r.Status == domain.SigninStatusWaiting {
		out.UserCode = r.UserCode
		out.AuthorizeURL = r.AuthorizeUrl
	}
	return out
}

type CatalogEntryView struct {
	ID              string
	ProviderID      string
	BackendModel    string
	BackendRouteRef string
	ModelSlug       string
	DisplayName     string
	Protocols       []string
	ContextTokens   *int64
	Price           *domain.ModelPrice
	PriceSource     string
	Source          string
	Enabled         bool
	DisabledReason  string
	DisabledAt      *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func newCatalogEntryView(e sqlc.ModelCatalogEntry) CatalogEntryView {
	v := CatalogEntryView{
		ID: e.ID, ProviderID: e.ProviderID, BackendModel: e.BackendModel, BackendRouteRef: e.BackendRouteRef,
		ModelSlug: e.ModelSlug, DisplayName: e.DisplayName, Protocols: e.Protocols, PriceSource: e.PriceSource, Source: e.Source, Enabled: e.Enabled,
		CreatedAt: e.CreatedAt.Time.UTC(), UpdatedAt: e.UpdatedAt.Time.UTC(),
	}
	if e.DisabledReason != "" && !e.Enabled {
		v.DisabledReason, v.DisabledAt = e.DisabledReason, utcTimePtr(e.DisabledAt)
	}
	if e.ContextTokens.Valid {
		n := int64(e.ContextTokens.Int32)
		v.ContextTokens = &n
	}
	if len(e.PriceSnapshot) > 0 {
		var p domain.ModelPrice
		if err := json.Unmarshal(e.PriceSnapshot, &p); err == nil {
			v.Price = &p
		}
	}
	return v
}

type GatewayOperationView struct {
	ID         string
	ProviderID string
	Type       string
	Status     string
	ErrorCode  string
	Warnings   []string
	CreatedAt  time.Time
	StartedAt  *time.Time
	FinishedAt *time.Time
}

func newGatewayOperationView(op sqlc.ModelGatewayOperation) GatewayOperationView {
	return GatewayOperationView{
		ID: op.ID, ProviderID: op.ProviderID, Type: op.Type, Status: op.Status, ErrorCode: op.ErrorCode, Warnings: op.Warnings,
		CreatedAt: op.CreatedAt.Time.UTC(), StartedAt: utcTimePtr(op.StartedAt), FinishedAt: utcTimePtr(op.FinishedAt),
	}
}

type ModelProviderLastTest struct {
	OK         bool
	ErrorClass string
	LatencyMS  int64
	Automatic  bool
	CheckedAt  time.Time
}

type ModelProvider struct {
	ID                string
	Type              string
	Name              string
	BaseURL           string
	Models            []domain.ProviderModel
	SecretID          string
	AllowedProjectIDs []string
	CredentialMode    string
	KeyLast4          string
	LastTest          *ModelProviderLastTest
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

func newModelProvider(p sqlc.ModelProvider, models []domain.ProviderModel, keyLast4 string) *ModelProvider {
	v := &ModelProvider{
		ID: p.ID, Type: p.Type, Name: p.Name, BaseURL: p.BaseUrl, Models: models, SecretID: p.SecretID.String,
		AllowedProjectIDs: p.AllowedProjectIds, CredentialMode: p.CredentialMode, KeyLast4: keyLast4,
		CreatedAt: p.CreatedAt.Time.UTC(), UpdatedAt: p.UpdatedAt.Time.UTC(),
	}
	if p.LastTestedAt.Valid {
		v.LastTest = &ModelProviderLastTest{
			OK: p.LastTestOk.Bool, ErrorClass: p.LastTestErrorClass, LatencyMS: p.LastTestLatencyMs,
			Automatic: p.LastTestAutomatic, CheckedAt: p.LastTestedAt.Time.UTC(),
		}
	}
	return v
}

type RouteGroup struct {
	ID                    string
	Name                  string
	ModelSlug             string
	Description           string
	Strategy              string
	AffinityMode          string
	SinkMode              string
	FirstTokenTimeoutSec  int32
	PatienceSec           int32
	ManualMemberRef       string
	Status                string
	ManagedMode           string
	AutoModelKey          string
	PIIMaskingOverride    string
	DraftVersion          int64
	PublishedDraftVersion *int64
	HasUnpublishedChanges bool
	PublishedRevisionID   string
	PublishedAt           *time.Time
	AllowedProjectIDs     []string
	Members               []domain.RouteMember
	ContentRouting        *domain.ContentRoutingPolicy
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

func newRouteGroup(g sqlc.ModelRouteGroup, members []domain.RouteMember) *RouteGroup {
	cr, _ := domain.ParseContentRouting(g.ContentRouting)
	affinity := g.AffinityMode
	if affinity == "" {
		affinity = domain.RouteAffinitySession
	}
	sink := g.SinkMode
	if sink == "" {
		sink = domain.RouteSinkSink
	}
	managedMode := g.ManagedMode
	if managedMode == "" {
		managedMode = domain.RouteGroupManagedManual
	}
	v := &RouteGroup{
		ID: g.ID, Name: g.Name, ModelSlug: g.ModelSlug, Description: g.Description, Strategy: g.Strategy,
		AffinityMode: affinity, SinkMode: sink, FirstTokenTimeoutSec: g.FirstTokenTimeoutSec,
		PatienceSec: g.PatienceSec, ManualMemberRef: g.ManualMemberRef,
		Status: g.Status, ManagedMode: managedMode, AutoModelKey: g.AutoModelKey, PIIMaskingOverride: domain.NormalizeRoutePIIOverride(g.PiiMaskingOverride), DraftVersion: g.DraftVersion, AllowedProjectIDs: g.AllowedProjectIds, Members: members, ContentRouting: cr,
		CreatedAt: g.CreatedAt.Time.UTC(), UpdatedAt: g.UpdatedAt.Time.UTC(),
	}
	if g.PublishedDraftVersion.Valid {
		pv := g.PublishedDraftVersion.Int64
		v.PublishedDraftVersion = &pv
	}
	v.HasUnpublishedChanges = g.Status != domain.RouteGroupPublished || !g.PublishedDraftVersion.Valid || g.PublishedDraftVersion.Int64 != g.DraftVersion
	if g.PublishedRevisionID.Valid {
		v.PublishedRevisionID = g.PublishedRevisionID.String
		at := g.PublishedAt.Time.UTC()
		v.PublishedAt = &at
	}
	return v
}

type RouteRevision struct {
	ID                   string
	RouteGroupID         string
	RevisionNo           int32
	Strategy             string
	AffinityMode         string
	SinkMode             string
	FirstTokenTimeoutSec int32
	PatienceSec          int32
	ManualMemberRef      string
	Members              []domain.RouteMember
	ContentRouting       *domain.ContentRoutingPolicy
	PublishedBy          string
	PublishedAt          time.Time
	ActiveContinuations  *int64
}

func newRouteRevision(r sqlc.ModelRouteRevision, snap domain.RouteStrategySnapshot, members []domain.RouteMember) *RouteRevision {
	return &RouteRevision{
		ID: r.ID, RouteGroupID: r.RouteGroupID, RevisionNo: r.RevisionNo,
		Strategy: snap.EffectiveStrategy(), AffinityMode: snap.EffectiveAffinity(), SinkMode: snap.EffectiveSink(),
		FirstTokenTimeoutSec: snap.FirstTokenTimeoutSec, PatienceSec: snap.PatienceSec, ManualMemberRef: snap.ManualMemberRef,
		Members: members, ContentRouting: snap.ContentRouting,
		PublishedBy: r.PublishedBy.String, PublishedAt: r.PublishedAt.Time.UTC(),
	}
}

type ModelVirtualKeyView struct {
	ID                string
	UserID            string
	UserEmail         string
	UserName          string
	ProjectID         string
	ProjectName       string
	InstanceID        string
	Name              string
	RouteGroupIDs     []string
	ModelPatterns     []string
	Last4             string
	Status            string
	RevokedReason     string
	BudgetUSDDaily    *float64
	BudgetUSDMonthly  *float64
	BudgetTokensDaily *int64
	MaxConcurrency    *int32
	UsageUSDDaily     *float64
	UsageUSDMonthly   *float64
	UsageTokensDaily  *int64
	ExpiresAt         time.Time
	RevokedAt         *time.Time
	RotatedAt         *time.Time
	LastUsedAt        *time.Time
	CreatedAt         time.Time
}

func keyView(r sqlc.ListModelVirtualKeysRow, now time.Time) ModelVirtualKeyView {
	return ModelVirtualKeyView{
		ID: r.ID, UserID: r.UserID, UserEmail: r.UserEmail, UserName: r.UserName, ProjectID: r.ProjectID,
		ProjectName: r.ProjectName, InstanceID: r.InstanceID.String, Name: r.Name, RouteGroupIDs: r.RouteGroupIds,
		ModelPatterns: r.ModelPatterns, Last4: r.Last4, Status: domain.VirtualKeyStatusAt(r.ExpiresAt.Time, r.RevokedAt.Valid, now),
		RevokedReason:     r.RevokedReason.String,
		BudgetUSDDaily:    numericOptFloat64(r.BudgetUsdDaily),
		BudgetUSDMonthly:  numericOptFloat64(r.BudgetUsdMonthly),
		BudgetTokensDaily: int8OptPtr(r.BudgetTokensDaily),
		MaxConcurrency:    int4OptPtr(r.MaxConcurrency),
		ExpiresAt:         r.ExpiresAt.Time.UTC(), RevokedAt: utcTimePtr(r.RevokedAt),
		RotatedAt: utcTimePtr(r.RotatedAt), LastUsedAt: utcTimePtr(r.LastUsedAt), CreatedAt: r.CreatedAt.Time.UTC(),
	}
}
