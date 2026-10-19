package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 受信签发方的环境变量（需求文档 §7.3，R9），由 T3 Runtime 在平台模式下读取。
const (
	envTrustedIssuer    = "T3CODE_OPENGENT_TRUSTED_ISSUER"
	envTrustedAudience  = "T3CODE_OPENGENT_TRUSTED_AUDIENCE"
	envTrustedPublicKey = "T3CODE_OPENGENT_TRUSTED_PUBLIC_KEY"
)

// RuntimePairing 是实例内 og-init 签发配对凭据的方式（*lifecycle.Controller 满足）。
type RuntimePairing interface {
	PairingIssuer
	BreakGlassRuntime
}

// TrustedIssuer 在实例的 Runtime 声明 trusted_issuer 时，由控制面签发连接断言代替配对凭据：客户端照常把它当作配对凭据兑换，
// 控制面不必经隧道请求 og-init。其他实例沿用 og-init 签发。
type TrustedIssuer struct {
	store  Store
	signer *auth.AssertionSigner
	inner  RuntimePairing
}

// NewTrustedIssuer 创建 TrustedIssuer。signer 为 nil 时始终沿用 inner。
func NewTrustedIssuer(s Store, signer *auth.AssertionSigner, inner RuntimePairing) *TrustedIssuer {
	return &TrustedIssuer{store: s, signer: signer, inner: inner}
}

// supports 判断实例当前的 Runtime 版本是否接受连接断言。
func (t *TrustedIssuer) supports(ctx context.Context, inst sqlc.AgentInstance) (bool, error) {
	if t.signer == nil || inst.RuntimeVersionID == "" {
		return false, nil
	}
	features, err := t.store.Queries().GetRuntimeVersionFeatures(ctx, inst.RuntimeVersionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load runtime features of %s: %w", inst.ID, err)
	}
	return slices.Contains(features, domain.RuntimeFeatureTrustedIssuer), nil
}

// Env 返回实例启动时注入 T3 Runtime 的受信签发方配置；Runtime 不支持时返回 nil。
func (t *TrustedIssuer) Env(ctx context.Context, inst sqlc.AgentInstance) (map[string]string, error) {
	ok, err := t.supports(ctx, inst)
	if err != nil || !ok {
		return nil, err
	}
	return map[string]string{
		envTrustedIssuer: t.signer.Issuer(), envTrustedAudience: inst.ID, envTrustedPublicKey: t.signer.PublicKeyPEM(),
	}, nil
}

func (t *TrustedIssuer) assert(inst sqlc.AgentInstance, subject string, scopes []string, label string) (runtimeagent.Pairing, error) {
	a, err := t.signer.SignConnect(inst.ID, subject, scopes, label)
	if err != nil {
		return runtimeagent.Pairing{}, fmt.Errorf("sign connect assertion for %s: %w", inst.ID, err)
	}
	return runtimeagent.Pairing{ID: a.ID, Credential: a.Token, Scopes: scopes, ExpiresAt: a.ExpiresAt.UTC().Format(time.RFC3339)}, nil
}

// IssuePairing 为实例所有者签发成员权限的连接凭据（:connect）。
func (t *TrustedIssuer) IssuePairing(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Pairing, error) {
	if ok, err := t.supports(ctx, inst); err != nil || !ok {
		if err != nil {
			return runtimeagent.Pairing{}, err
		}
		return t.inner.IssuePairing(ctx, inst)
	}
	return t.assert(inst, "opengent:"+inst.OwnerID, oginit.MemberScopes, "")
}

// IssueBreakGlassPairing 签发受控访问的只读连接凭据；标签写入会话，到期后照常按标签吊销。
func (t *TrustedIssuer) IssueBreakGlassPairing(ctx context.Context, inst sqlc.AgentInstance, scopes []string, label string) (runtimeagent.Pairing, error) {
	if ok, err := t.supports(ctx, inst); err != nil || !ok {
		if err != nil {
			return runtimeagent.Pairing{}, err
		}
		return t.inner.IssueBreakGlassPairing(ctx, inst, scopes, label)
	}
	return t.assert(inst, "opengent-break-glass:"+label, scopes, label)
}

// RevokeBreakGlassSessions 经 og-init 吊销带该标签的会话（与凭据来源无关）。
func (t *TrustedIssuer) RevokeBreakGlassSessions(ctx context.Context, inst sqlc.AgentInstance, label string) error {
	return t.inner.RevokeBreakGlassSessions(ctx, inst, label)
}
