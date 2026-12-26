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

const (
	envTrustedIssuer    = "T3CODE_OPENGENT_TRUSTED_ISSUER"
	envTrustedAudience  = "T3CODE_OPENGENT_TRUSTED_AUDIENCE"
	envTrustedPublicKey = "T3CODE_OPENGENT_TRUSTED_PUBLIC_KEY"
)

type RuntimePairing interface {
	PairingIssuer
	BreakGlassRuntime
}

type TrustedIssuer struct {
	store  Store
	signer *auth.AssertionSigner
	inner  RuntimePairing
}

func NewTrustedIssuer(s Store, signer *auth.AssertionSigner, inner RuntimePairing) *TrustedIssuer {
	return &TrustedIssuer{store: s, signer: signer, inner: inner}
}

type preloadedRuntimeFeaturesKey struct{}

type preloadedRuntimeFeatures struct {
	runtimeID string
	features  []string
}

func withPreloadedRuntimeFeatures(ctx context.Context, runtimeID string, features []string) context.Context {
	if runtimeID == "" {
		return ctx
	}
	return context.WithValue(ctx, preloadedRuntimeFeaturesKey{}, preloadedRuntimeFeatures{
		runtimeID: runtimeID,
		features:  slices.Clone(features),
	})
}

func (t *TrustedIssuer) supports(ctx context.Context, inst sqlc.AgentInstance) (bool, error) {
	rtID := effectiveInstanceRuntimeVersionID(inst)
	if t.signer == nil || rtID == "" {
		return false, nil
	}
	if pre, ok := ctx.Value(preloadedRuntimeFeaturesKey{}).(preloadedRuntimeFeatures); ok && pre.runtimeID == rtID {
		return slices.Contains(pre.features, domain.RuntimeFeatureTrustedIssuer), nil
	}
	features, err := t.store.Queries().GetRuntimeVersionFeatures(ctx, rtID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load runtime features of %s: %w", inst.ID, err)
	}
	return slices.Contains(features, domain.RuntimeFeatureTrustedIssuer), nil
}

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

func (t *TrustedIssuer) IssuePairing(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Pairing, error) {
	if ok, err := t.supports(ctx, inst); err != nil || !ok {
		if err != nil {
			return runtimeagent.Pairing{}, err
		}
		return t.inner.IssuePairing(ctx, inst)
	}
	return t.assert(inst, "opengent:"+inst.OwnerID, oginit.MemberScopes, "")
}

func (t *TrustedIssuer) IssueBreakGlassPairing(ctx context.Context, inst sqlc.AgentInstance, scopes []string, label string) (runtimeagent.Pairing, error) {
	if ok, err := t.supports(ctx, inst); err != nil || !ok {
		if err != nil {
			return runtimeagent.Pairing{}, err
		}
		return t.inner.IssueBreakGlassPairing(ctx, inst, scopes, label)
	}
	return t.assert(inst, "opengent-break-glass:"+label, scopes, label)
}

func (t *TrustedIssuer) RevokeBreakGlassSessions(ctx context.Context, inst sqlc.AgentInstance, label string) error {
	return t.inner.RevokeBreakGlassSessions(ctx, inst, label)
}

func (t *TrustedIssuer) AbortBreakGlassPairing(ctx context.Context, inst sqlc.AgentInstance, pairingID string) error {
	if t.inner == nil {
		return nil
	}
	return t.inner.AbortBreakGlassPairing(ctx, inst, pairingID)
}
