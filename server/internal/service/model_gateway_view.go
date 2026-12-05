package service

import (
	"encoding/json"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 本文件是模型网关（供应商配置与外部连接、账户、模型目录、异步操作、模型供应商、路由组、虚拟 Key）返回给 HTTP 层的视图
// （AGENTS.md §3.2：handler 不依赖 store 的行类型）。时间为 UTC；可空的 ID 与文本以空字符串表示没有。视图不含凭据：
// 只有 API 已返回的末 4 位，没有加密的 Key、密钥 ID 与主机密钥。

// GatewayProvider 是供应商配置或外部连接（不含凭据，只有末 4 位）。
type GatewayProvider struct {
	ID                        string
	PluginKey                 string
	PluginVersion             string
	ProviderKind              string
	Name                      string
	Conversion                string
	UpstreamProvider          string
	UpstreamBaseURL           string
	BaseAPI                   string
	ChatBaseURL               string
	ResponsesBaseURL          string
	AnthropicBaseURL          string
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

func newGatewayProvider(p sqlc.ModelGatewayProvider, inferenceLast4, managementLast4 string) *GatewayProvider {
	return &GatewayProvider{
		ID: p.ID, PluginKey: p.PluginKey, PluginVersion: p.PluginVersion, ProviderKind: p.ProviderKind, Name: p.Name,
		Conversion: p.Conversion, UpstreamProvider: p.UpstreamProvider, UpstreamBaseURL: p.UpstreamBaseUrl,
		BaseAPI: p.BaseApi, ChatBaseURL: p.ChatBaseUrl, ResponsesBaseURL: p.ResponsesBaseUrl,
		AnthropicBaseURL: p.AnthropicBaseUrl, ModelsURL: p.ModelsUrl, AuthHeader: p.AuthHeader, FetchModels: p.FetchModels,
		BackendVersion: p.BackendVersion, InferenceBaseURL: p.InferenceBaseUrl, ManagementBaseURL: p.ManagementBaseUrl,
		ExternalScopeRef: p.ExternalScopeRef, Status: p.Status, AllowedProjectIDs: p.AllowedProjectIds,
		ModelSync: p.ModelSync, AutoDisableMissing: p.AutoDisableMissing, DisableOnEmptyList: p.DisableOnEmptyList,
		NotifyEmail: p.NotifyEmail, LastSyncedAt: utcTimePtr(p.LastSyncedAt), LastSyncResult: p.LastSyncResult,
		EffortRounding: p.EffortRounding, ManagementScope: p.ManagementScope, ManagementIdentity: p.ManagementIdentity,
		ManagementResult: p.ManagementResult, ManagementCheckedAt: utcTimePtr(p.ManagementCheckedAt),
		DedicatedAttestedBy: p.DedicatedAttestedBy.String, DedicatedAttestedAt: utcTimePtr(p.DedicatedAttestedAt),
		ReconcileQuotaPerUnit: p.ReconcileQuotaPerUnit, ReconcileScope: p.ReconcileScope,
		RotationDeleteOriginalKey: p.RotationDeleteOriginalKey, SingleUpstreamAccount: p.SingleUpstreamAccount,
		CreatedAt: p.CreatedAt.Time.UTC(), UpdatedAt: p.UpdatedAt.Time.UTC(),
		InferenceKeyLast4: inferenceLast4, ManagementKeyLast4: managementLast4,
	}
}

// GatewayAccount 是账户（不含凭据，只有末 4 位）。
type GatewayAccount struct {
	ID                 string
	ProviderID         string
	AccountLabel       string
	AuthKind           string
	Status             string
	ExternalAccountRef string
	CredentialLast4    string
	// Limits 是账户的调度限制；其中为 nil 的字段使用配置的默认值。
	Limits     domain.AccountLimits
	ObservedAt *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time

	// row 是原始行，供 service 内部继续使用（例如凭据的密钥 ID），不暴露给 handler。
	row sqlc.ModelGatewayAccount
}

func newGatewayAccount(a sqlc.ModelGatewayAccount, credentialLast4 string) *GatewayAccount {
	return &GatewayAccount{
		ID: a.ID, ProviderID: a.ProviderID, AccountLabel: a.AccountLabel, AuthKind: a.AuthKind, Status: a.Status,
		ExternalAccountRef: a.ExternalAccountRef, CredentialLast4: credentialLast4,
		Limits:     domain.AccountLimits{MaxConcurrency: int4Ptr(a.MaxConcurrency), MaxRPM: int4Ptr(a.MaxRpm)},
		ObservedAt: utcTimePtr(a.ObservedAt), CreatedAt: a.CreatedAt.Time.UTC(), UpdatedAt: a.UpdatedAt.Time.UTC(),
		row: a,
	}
}

// CatalogEntryView 是模型目录条目。ContextTokens 为 nil 表示未知；Price 为 nil 表示没有价格（或保存的价格无法解析）；
// DisabledReason 与 DisabledAt 只在条目被停用且有原因时给出。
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
		ModelSlug: e.ModelSlug, DisplayName: e.DisplayName, Protocols: e.Protocols, Source: e.Source, Enabled: e.Enabled,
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

// GatewayOperationView 是模型网关的异步操作。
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

// ModelProviderLastTest 是保存的最近一次连通性测试结果。
type ModelProviderLastTest struct {
	OK         bool
	ErrorClass string
	LatencyMS  int64
	Automatic  bool
	CheckedAt  time.Time
}

// ModelProvider 是模型供应商（不含加密的 API Key）。
type ModelProvider struct {
	ID                string
	Type              string
	Name              string
	BaseURL           string
	Models            []domain.ProviderModel
	SecretID          string
	AllowedProjectIDs []string
	CredentialMode    string
	// KeyLast4 是引用的密钥的末 4 位。
	KeyLast4 string
	// LastTest 为 nil 表示没有保存的测试结果。
	LastTest  *ModelProviderLastTest
	CreatedAt time.Time
	UpdatedAt time.Time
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

// RouteGroup 是路由组与其草稿成员。PublishedRevisionID 为空表示没有发布版本（此时 PublishedAt 为 nil）。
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
	v := &RouteGroup{
		ID: g.ID, Name: g.Name, ModelSlug: g.ModelSlug, Description: g.Description, Strategy: g.Strategy,
		AffinityMode: affinity, SinkMode: sink, FirstTokenTimeoutSec: g.FirstTokenTimeoutSec,
		PatienceSec: g.PatienceSec, ManualMemberRef: g.ManualMemberRef,
		Status: g.Status, DraftVersion: g.DraftVersion, AllowedProjectIDs: g.AllowedProjectIds, Members: members, ContentRouting: cr,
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

// RouteRevision 是路由组的一个发布版本。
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
	// ActiveContinuations 是仍有效、绑定到这个版本的 continuation 数（第 189 项）；为 nil 时不返回（发布接口）。
	ActiveContinuations *int64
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

// ModelVirtualKeyView 是虚拟 Key（不含令牌与其哈希）；Status 按当前时间计算。InstanceID 与 RevokedReason 为空表示没有。
type ModelVirtualKeyView struct {
	ID            string
	UserID        string
	UserEmail     string
	UserName      string
	ProjectID     string
	ProjectName   string
	InstanceID    string
	Name          string
	RouteGroupIDs []string
	ModelPatterns []string
	Last4         string
	Status        string
	RevokedReason string
	ExpiresAt     time.Time
	RevokedAt     *time.Time
	RotatedAt     *time.Time
	LastUsedAt    *time.Time
	CreatedAt     time.Time
}

func keyView(r sqlc.ListModelVirtualKeysRow, now time.Time) ModelVirtualKeyView {
	return ModelVirtualKeyView{
		ID: r.ID, UserID: r.UserID, UserEmail: r.UserEmail, UserName: r.UserName, ProjectID: r.ProjectID,
		ProjectName: r.ProjectName, InstanceID: r.InstanceID.String, Name: r.Name, RouteGroupIDs: r.RouteGroupIds,
		ModelPatterns: r.ModelPatterns, Last4: r.Last4, Status: domain.VirtualKeyStatusAt(r.ExpiresAt.Time, r.RevokedAt.Valid, now),
		RevokedReason: r.RevokedReason.String, ExpiresAt: r.ExpiresAt.Time.UTC(), RevokedAt: utcTimePtr(r.RevokedAt),
		RotatedAt: utcTimePtr(r.RotatedAt), LastUsedAt: utcTimePtr(r.LastUsedAt), CreatedAt: r.CreatedAt.Time.UTC(),
	}
}
