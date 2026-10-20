package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/opengent7/opengent/server/internal/auth/idp"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 国内身份提供方（M5 T5）：飞书、钉钉、企业微信。它们没有 ID Token，按各自的 OAuth 接口取得用户身份后，
// 进入与 OIDC 相同的账号绑定流程（首次绑定邮箱验证、域名自动加入、角色同步）。

const ssoProtocolOIDC = "oidc"

var wecomAgentID = regexp.MustCompile(`^[0-9]{1,16}$`)

// ssoIdentity 是登录回调得到的用户身份，与协议无关。
type ssoIdentity struct {
	subject, email, name string
	groups               []string
}

// normalizeSSOProtocol 校验协议相关的字段。国内协议的 issuer 由协议与应用 ID 生成，作为身份绑定的签发方；
// 它们没有组声明，因此必须设置默认角色。
func normalizeSSOProtocol(in *SSOConfigInput, development bool) error {
	if in.Protocol == "" {
		in.Protocol = ssoProtocolOIDC
	}
	in.OrgID, in.AgentID = strings.TrimSpace(in.OrgID), strings.TrimSpace(in.AgentID)
	if len(in.OrgID) > 128 {
		return invalidArgument("org_id", errors.New("org_id is too long"))
	}
	switch in.Protocol {
	case ssoProtocolOIDC:
		in.Issuer = strings.TrimRight(strings.TrimSpace(in.Issuer), "/")
		if err := validateOIDCURL(in.Issuer, development); err != nil {
			return invalidArgument("issuer", err)
		}
		in.OrgID, in.AgentID = "", ""
		return nil
	case idp.Feishu, idp.DingTalk:
		in.AgentID = ""
	case idp.WeCom:
		if !wecomAgentID.MatchString(in.AgentID) {
			return invalidArgument("agent_id", errors.New("agent_id must be the numeric AgentId of the WeCom app"))
		}
		// 企业微信的 client_id 就是企业 ID，只有本企业成员能登录。
		in.OrgID = in.ClientID
	default:
		return invalidArgument("protocol", fmt.Errorf("unsupported protocol %q", in.Protocol))
	}
	if in.DefaultRole == "" {
		return invalidArgument("default_role", errors.New("default_role is required: this identity provider has no group claim"))
	}
	in.Issuer = in.Protocol + ":" + in.ClientID
	if in.GroupsClaim == "" {
		in.GroupsClaim = "groups"
	}
	return nil
}

// SetIDPEndpoints 设置国内身份提供方的地址（Lark 国际版、私有部署或测试）。
func (s *SSOService) SetIDPEndpoints(ep idp.Endpoints) { s.idpEndpoints = ep }

func (s *SSOService) domesticProvider(prov sqlc.TenantSsoProvider, slug string) (idp.Provider, error) {
	clientSecret, err := s.box.Open(prov.ClientSecretEnc, "tenant_sso:"+prov.TenantID)
	if err != nil {
		return nil, fmt.Errorf("decrypt client secret for %s: %w", prov.TenantID, err)
	}
	return idp.New(prov.Protocol, idp.Config{
		ClientID: prov.ClientID, ClientSecret: string(clientSecret), AgentID: prov.AgentID, RedirectURL: s.callbackURL(slug),
	}, s.client, s.idpEndpoints)
}

// domesticAuthURL 选择国内身份提供方的登录入口：登录页在其客户端内打开（按 User-Agent 判断）且平台支持客户端内
// 网页授权时用网页授权，否则用扫码登录。inApp 随登录状态保存，回调据此区分失败提示。
func domesticAuthURL(p idp.Provider, userAgent, state, challenge string) (target string, inApp bool) {
	if ia, ok := p.(idp.InAppAuthenticator); ok && ia.InAppClient(userAgent) {
		return ia.InAppAuthURL(state), true
	}
	return p.AuthURL(state, challenge), false
}

// noEmailReason 是取不到邮箱时的失败原因。支持客户端内网页授权的平台（企业微信）在扫码登录取不到邮箱时，
// 提示成员改在客户端内打开登录页完成授权（wecom_open_in_app）；客户端内授权仍取不到时为 email_missing（联系管理员）。
func noEmailReason(p idp.Provider, inApp bool) string {
	if _, ok := p.(idp.InAppAuthenticator); ok && !inApp {
		return "wecom_open_in_app"
	}
	return "email_missing"
}

// oidcIdentity 用 PKCE verifier 兑换授权码，校验 ID Token 与 nonce。
func (s *SSOService) oidcIdentity(ctx context.Context, slug string, prov sqlc.TenantSsoProvider, st sqlc.OidcLoginState, code string) (ssoIdentity, error) {
	provider, cfg, err := s.oauthConfig(ctx, slug, prov)
	if err != nil {
		return ssoIdentity{}, err
	}
	tok, err := cfg.Exchange(oidc.ClientContext(ctx, s.client), code, oauth2.VerifierOption(st.CodeVerifier))
	if err != nil {
		return ssoIdentity{}, ssoErr("exchange_failed", err)
	}
	raw, _ := tok.Extra("id_token").(string)
	idToken, err := provider.Verifier(&oidc.Config{ClientID: prov.ClientID, Now: s.clock.Now}).Verify(ctx, raw)
	if err != nil {
		return ssoIdentity{}, ssoErr("invalid_id_token", err)
	}
	if idToken.Nonce != st.Nonce {
		return ssoIdentity{}, ssoErr("invalid_id_token", errors.New("nonce mismatch"))
	}
	var claims map[string]any
	if err := idToken.Claims(&claims); err != nil {
		return ssoIdentity{}, ssoErr("invalid_id_token", err)
	}
	email, _ := claims["email"].(string)
	who := ssoIdentity{subject: idToken.Subject, email: domain.NormalizeEmail(email), groups: domain.GroupsFromClaim(claims[prov.GroupsClaim])}
	who.name, _ = claims["name"].(string)
	// IdP 声明必须有效；已有账号首次绑定仍须独立邮箱证明，不能只信任 email_verified。
	if verified, _ := claims["email_verified"].(bool); !verified || !validEmail(who.email) {
		return who, ssoErr("email_not_verified", nil)
	}
	return who, nil
}

// domesticIdentity 通过国内身份提供方的接口取得用户身份。这些平台的邮箱来自企业通讯录，视同 IdP 声明；
// 与 OIDC 一样，首次绑定仍须邮箱持有人确认（D-039）。
func (s *SSOService) domesticIdentity(ctx context.Context, slug string, prov sqlc.TenantSsoProvider, st sqlc.OidcLoginState, code string) (ssoIdentity, error) {
	p, err := s.domesticProvider(prov, slug)
	if err != nil {
		return ssoIdentity{}, err
	}
	id, err := p.Exchange(ctx, code, st.CodeVerifier)
	who := ssoIdentity{subject: id.Subject, email: domain.NormalizeEmail(id.Email), name: id.Name}
	if errors.Is(err, idp.ErrNoEmail) {
		return who, ssoErr(noEmailReason(p, st.InApp), err)
	}
	if err != nil {
		return who, ssoErr("exchange_failed", err)
	}
	if prov.OrgID != "" && id.OrgID != prov.OrgID {
		return who, ssoErr("org_mismatch", fmt.Errorf("user belongs to organization %q", id.OrgID))
	}
	if !validEmail(who.email) {
		return who, ssoErr("email_missing", errors.New("invalid email address"))
	}
	return who, nil
}
