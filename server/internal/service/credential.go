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
// 当前的证书、实例占用计算资源（运行或启动中），供应商与其密钥都允许实例所在项目使用。每次请求都查库校验，供应商变更、
// 解绑与实例停止立即生效；Key 在本次请求中解密，不缓存。
type CredentialService struct {
	store Store
	box   *secret.Box
}

// NewCredentialService 创建 CredentialService。
func NewCredentialService(st Store, box *secret.Box) *CredentialService {
	return &CredentialService{store: st, box: box}
}

var _ gateway.CredentialResolver = (*CredentialService)(nil)

// ResolveCredential 实现 gateway.CredentialResolver。
func (s *CredentialService) ResolveCredential(ctx context.Context, instanceID, certSerial, providerID string) (gateway.Upstream, error) {
	var inst sqlc.GetInstanceCredentialIdentityRow
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstanceCredentialIdentity(ctx, instanceID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.Upstream{}, gateway.ErrCredentialDenied
	}
	if err != nil {
		return gateway.Upstream{}, fmt.Errorf("load instance %s: %w", instanceID, err)
	}
	if inst.TunnelCertSerial == "" || inst.TunnelCertSerial != certSerial ||
		!slices.Contains(domain.RunningStates(), inst.State) {
		return gateway.Upstream{}, gateway.ErrCredentialDenied
	}
	var p sqlc.GetModelProviderWithKeyRow
	err = s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		var err error
		p, err = q.GetModelProviderWithKey(ctx, sqlc.GetModelProviderWithKeyParams{TenantID: inst.TenantID, ID: providerID})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.Upstream{}, gateway.ErrCredentialDenied
	}
	if err != nil {
		return gateway.Upstream{}, fmt.Errorf("load model provider %s: %w", providerID, err)
	}
	if !domain.ProjectAllowed(p.AllowedProjectIds, inst.ProjectID) || !domain.ProjectAllowed(p.KeyAllowedProjectIds, inst.ProjectID) {
		return gateway.Upstream{}, gateway.ErrCredentialDenied
	}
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
	bearer := p.Type != domain.ModelProviderAnthropic || p.BaseUrl != ""
	return gateway.Upstream{TenantID: inst.TenantID, BaseURL: base, Bearer: bearer, Key: string(key)}, nil
}
