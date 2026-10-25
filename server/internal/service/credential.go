package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 供应商未填写地址时使用的官方地址（与 Runtime Agent 适配器的默认值一致）。
var officialBaseURLs = map[string]string{
	domain.ModelProviderAnthropic: "https://api.anthropic.com",
	domain.ModelProviderOpenAI:    "https://api.openai.com/v1",
}

// CredentialService 为 Gateway 的模型凭据代换端点找到真实 Key（需求文档 §6.5；D-057，M2 V2）：实例证书必须是该实例
// 当前的证书、实例占用计算资源（运行或启动中）、所有者仍能访问实例（callerAccessActive），供应商与其密钥都允许实例所在项目使用。每次请求都查库校验，供应商变更、
// 解绑与实例停止立即生效；Key 在本次请求中解密，不缓存。
type CredentialService struct {
	store Store
	box   *secret.Box
	// failedPlugins 是本进程启动时摘要不一致而停用的插件（D-084 第 92 项，SetPluginIntegrityFailures）：路由按插件不可用跳过。
	failedPlugins []string
}

// SetPluginIntegrityFailures 设置本进程摘要校验失败的插件（plugin_key）；组装时调用一次。
func (s *CredentialService) SetPluginIntegrityFailures(keys []string) {
	s.failedPlugins = slices.Clone(keys)
}

// NewCredentialService 创建 CredentialService。
func NewCredentialService(st Store, box *secret.Box) *CredentialService {
	return &CredentialService{store: st, box: box}
}

var _ gateway.CredentialResolver = (*CredentialService)(nil)

// ResolveCredential 实现 gateway.CredentialResolver。实例身份确定后，返回值即使在拒绝或出错时也带上请求归属（租户、
// 项目、实例所有者、target_scope），供 Gateway 写模型请求账本；只有找到供应商时才带 ProviderID；Key 只在成功时填写。
func (s *CredentialService) ResolveCredential(ctx context.Context, instanceID, certSerial, providerID string) (gateway.Upstream, error) {
	meta, inst, err := s.resolveCaller(ctx, instanceID, certSerial)
	if err != nil {
		return meta, err
	}
	var p sqlc.GetModelProviderWithKeyRow
	err = s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		var err error
		p, err = q.GetModelProviderWithKey(ctx, sqlc.GetModelProviderWithKeyParams{TenantID: inst.TenantID, ID: providerID})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return meta, gateway.ErrCredentialDenied
	}
	if err != nil {
		return meta, fmt.Errorf("load model provider %s: %w", providerID, err)
	}
	meta.ProviderID = p.ID
	if !domain.ProjectAllowed(p.AllowedProjectIds, inst.ProjectID) || !domain.ProjectAllowed(p.KeyAllowedProjectIds, inst.ProjectID) {
		return meta, gateway.ErrCredentialDenied
	}
	up, err := s.providerUpstream(p)
	if err != nil {
		return meta, err
	}
	meta.BaseURL, meta.Bearer, meta.Key = up.BaseURL, up.Bearer, up.Key
	return meta, nil
}

// providerUpstream 解密供应商的真实 Key 并计算地址与认证方式（代换路径与供应商测试共用）。
func (s *CredentialService) providerUpstream(p sqlc.GetModelProviderWithKeyRow) (gateway.Upstream, error) {
	keyEnc, purpose := p.KeyEnc, secretPurpose(p.TenantID, p.SecretID.String)
	if !p.SecretID.Valid {
		keyEnc, purpose = p.ApiKeyEnc, legacyKeyPurpose(p.TenantID, p.ID)
	}
	key, err := s.box.Open(keyEnc, purpose)
	if err != nil {
		return gateway.Upstream{}, fmt.Errorf("decrypt api key of %s: %w", p.ID, err)
	}
	raw := p.BaseUrl
	if raw == "" {
		raw = officialBaseURLs[p.Type]
	}
	base, err := url.Parse(raw)
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" {
		return gateway.Upstream{}, fmt.Errorf("model provider %s has an invalid base URL", p.ID)
	}
	// 与直接注入时 Agent 的行为一致（claudecode 适配器）：Anthropic 官方地址用 x-api-key，兼容接口与 OpenAI 用 Bearer。
	return gateway.Upstream{
		TenantID: p.TenantID, ProviderID: p.ID, BaseURL: base,
		Bearer: p.Type != domain.ModelProviderAnthropic || p.BaseUrl != "", Key: string(key),
	}, nil
}

var _ gateway.ModelProviderProbeResolver = (*CredentialService)(nil)

// ModelProviderProbe 实现 gateway.ModelProviderProbeResolver：在租户作用域内读取供应商并解密 Key，供 Gateway 执行控制面发起的
// 连通性测试（`:test`）。控制面已校验调用者是该租户的管理员；不存在（含其他租户的供应商）时返回 ErrModelProviderNotFound。
func (s *CredentialService) ModelProviderProbe(ctx context.Context, tenantID, providerID string) (gateway.Upstream, string, error) {
	var p sqlc.GetModelProviderWithKeyRow
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		p, err = q.GetModelProviderWithKey(ctx, sqlc.GetModelProviderWithKeyParams{TenantID: tenantID, ID: providerID})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.Upstream{}, "", gateway.ErrModelProviderNotFound
	}
	if err != nil {
		return gateway.Upstream{}, "", fmt.Errorf("load model provider %s: %w", providerID, err)
	}
	up, err := s.providerUpstream(p)
	return up, p.Type, err
}

// ResolveCaller 实现 gateway.CredentialResolver：只做 ResolveCredential 的第一段（实例当前证书、实例占用计算资源、所有者访问），
// 供模型网关路径（`/m/`）鉴权与写账本；不查供应商、不解密 Key。
func (s *CredentialService) ResolveCaller(ctx context.Context, instanceID, certSerial string) (gateway.Upstream, error) {
	meta, _, err := s.resolveCaller(ctx, instanceID, certSerial)
	return meta, err
}

// resolveCaller 校验实例证书与实例状态并返回请求归属。实例不存在时归属为空。
func (s *CredentialService) resolveCaller(ctx context.Context, instanceID, certSerial string) (gateway.Upstream, sqlc.GetInstanceCredentialIdentityRow, error) {
	var inst sqlc.GetInstanceCredentialIdentityRow
	var onPool bool
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		if inst, err = q.GetInstanceCredentialIdentity(ctx, instanceID); err != nil || !inst.TargetID.Valid {
			return err
		}
		// 资源池实例（M6 R）的用量按 platform 记，与 usage_records.target_scope 一致。
		onPool, err = q.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.Upstream{}, inst, gateway.ErrCredentialDenied
	}
	if err != nil {
		return gateway.Upstream{}, inst, fmt.Errorf("load instance %s: %w", instanceID, err)
	}
	meta := gateway.Upstream{TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: inst.OwnerID, TargetScope: domain.LLMTargetTenant}
	if onPool {
		meta.TargetScope = domain.LLMTargetPlatform
	}
	if inst.TunnelCertSerial == "" || inst.TunnelCertSerial != certSerial ||
		inst.State == string(domain.StateStopping) || !slices.Contains(domain.RunningStates(), inst.State) || !callerAccessActive(inst) {
		return meta, inst, gateway.ErrCredentialDenied
	}
	return meta, inst, nil
}

// callerAccessActive 报告实例所有者是否仍能使用平台模型：与 Gateway 访问实例的条件一致（InstanceAccessService.route）——租户
// 未暂停、项目未归档、账号与租户成员关系未停用、仍是项目成员。实例进入 stopping 排空状态后，模型请求与 stopped 一样立即拒绝；
// 成员停用与移出项目也在请求停止的同一事务提交后生效，不等实例停止完成。
func callerAccessActive(inst sqlc.GetInstanceCredentialIdentityRow) bool {
	return inst.TenantStatus == "active" && inst.ProjectStatus == "active" && inst.UserStatus == "active" &&
		inst.MembershipStatus == "active" && inst.OwnerInProject
}
