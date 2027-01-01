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

const ssoProtocolOIDC = "oidc"

var wecomAgentID = regexp.MustCompile(`^[0-9]{1,16}$`)

type ssoIdentity struct {
	subject, email, name string
	groups               []string
}

func normalizeSSOProtocol(in *SSOConfigInput, development bool) error {
	return normalizeSSOProtocolInput(in, true, development)
}

func normalizeSSOProtocolInput(in *SSOConfigInput, requireDefaultRole, development bool) error {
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
		in.OrgID = in.ClientID
	default:
		return invalidArgument("protocol", fmt.Errorf("unsupported protocol %q", in.Protocol))
	}
	if requireDefaultRole && in.DefaultRole == "" {
		return invalidArgument("default_role", errors.New("default_role is required: this identity provider has no group claim"))
	}
	in.Issuer = in.Protocol + ":" + in.ClientID
	return nil
}

func (s *SSOService) SetIDPEndpoints(ep idp.Endpoints) { s.idpEndpoints = ep }

func (s *SSOService) domesticProviderWithSecret(protocol, clientID, clientSecret, agentID, slug string) (idp.Provider, error) {
	return idp.New(protocol, idp.Config{
		ClientID: clientID, ClientSecret: clientSecret, AgentID: agentID, RedirectURL: s.callbackURL(slug),
	}, s.client, s.idpEndpoints)
}

func (s *SSOService) domesticProvider(prov sqlc.TenantSsoProvider, slug string) (idp.Provider, error) {
	clientSecret, err := s.box.Open(prov.ClientSecretEnc, "tenant_sso:"+prov.TenantID)
	if err != nil {
		return nil, fmt.Errorf("decrypt client secret for %s: %w", prov.TenantID, err)
	}
	return s.domesticProviderWithSecret(prov.Protocol, prov.ClientID, string(clientSecret), prov.AgentID, slug)
}

func domesticAuthURL(p idp.Provider, userAgent, state, challenge string) (target string, inApp bool) {
	if ia, ok := p.(idp.InAppAuthenticator); ok && ia.InAppClient(userAgent) {
		return ia.InAppAuthURL(state), true
	}
	return p.AuthURL(state, challenge), false
}

func noEmailReason(p idp.Provider, inApp bool) string {
	if _, ok := p.(idp.InAppAuthenticator); ok && !inApp {
		return "wecom_open_in_app"
	}
	return "email_missing"
}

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
	if verified, _ := claims["email_verified"].(bool); !verified || !validEmail(who.email) {
		return who, ssoErr("email_not_verified", nil)
	}
	return who, nil
}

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
