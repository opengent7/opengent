package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func (s *SSOService) identityUser(ctx context.Context, tenantID, issuer, subject string) (sqlc.User, error) {
	var user sqlc.User
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		identity, err := q.GetOIDCIdentity(ctx, sqlc.GetOIDCIdentityParams{TenantID: tenantID, Issuer: issuer, Subject: subject})
		if err != nil {
			return err
		}
		user, err = q.GetUser(ctx, identity.UserID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ssoErr("account_disabled", nil)
		}
		return err
	})
	return user, err
}

func (s *SSOService) requestEmailVerification(
	ctx context.Context,
	tenant sqlc.Tenant,
	provider sqlc.TenantSsoProvider,
	subject, email, name string,
	groups []string,
	returnTo string,
	flowVersion int16,
	browserBindingHash, initiatorNonce string,
) error {
	if subject == "" || len(subject) > 512 {
		return ssoErr("invalid_id_token", nil)
	}
	if flowVersion != 2 {
		flowVersion = 1
	}
	if !s.notifier.MailEnabled() {
		s.logger.ErrorContext(ctx, "first-time sso login needs e-mail verification but mail is not configured; set mail.smtp_addr",
			"tenant_id", tenant.ID)
		return ssoErr("verification_unavailable", notify.ErrMailDisabled)
	}
	if ok, _ := s.limiter.Allow("sso:email:" + email); !ok {
		return ssoErr("rate_limited", nil)
	}
	token, hash, err := auth.NewOpaqueToken("ogv_")
	if err != nil {
		return err
	}
	payload, err := json.Marshal(groups)
	if err != nil {
		return err
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: tenant.ID}, func(q *sqlc.Queries) error {
		if _, err := lockSSOProvider(ctx, q, tenant.ID, provider.Issuer, provider.IdentityRevision); err != nil {
			return err
		}
		user, err := q.GetUserByEmail(ctx, email)
		if err == nil && (user.IsSuperAdmin || user.Status != "active") {
			return ssoErr("account_disabled", nil)
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return q.CreateOIDCVerification(ctx, sqlc.CreateOIDCVerificationParams{
			IdentityRevision: provider.IdentityRevision, TokenHash: hash, TenantID: tenant.ID, Issuer: provider.Issuer, Subject: subject, Email: email, Name: name,
			Groups: payload, ReturnTo: domain.SafeReturnTo(returnTo), ExpiresAt: ts(s.clock.Now().Add(loginStateTTL)),
			FlowVersion:        flowVersion,
			BrowserBindingHash: pgtype.Text{String: browserBindingHash, Valid: browserBindingHash != ""},
			InitiatorNonce:     pgtype.Text{String: initiatorNonce, Valid: initiatorNonce != ""},
		})
	})
	if err != nil {
		return err
	}
	if err = s.notifier.SendSSOVerification(ctx, email, tenant.DefaultLocale, tenant.Name, token); err != nil {
		s.logger.ErrorContext(ctx, "send sso verification e-mail", "tenant_id", tenant.ID)
		return ssoErr("verification_unavailable", err)
	}
	return nil
}

type OIDCVerificationInfo struct {
	TenantName     string
	InitiatorNonce string
}

type OIDCVerificationResult struct {
	Tokens   *Tokens
	ReturnTo string
}

func invalidOIDCVerification() error {
	return errs.New(errs.CodeUnauthenticated, "invalid or expired email verification")
}

func validOIDCVerificationToken(token string) bool {
	return strings.HasPrefix(token, "ogv_") && len(token) <= 256
}

func (s *SSOService) OIDCVerificationInfo(ctx context.Context, token string) (*OIDCVerificationInfo, error) {
	if s.limiter != nil {
		if ok, retry := s.limiter.Allow("sso:verify-info:" + clientinfo.From(ctx).IP); !ok {
			return nil, rateLimited(retry)
		}
	}
	if !validOIDCVerificationToken(token) {
		return nil, invalidOIDCVerification()
	}
	var out *OIDCVerificationInfo
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		pending, err := q.GetOIDCVerification(ctx, auth.HashToken(token))
		if errors.Is(err, pgx.ErrNoRows) {
			return invalidOIDCVerification()
		}
		if err != nil {
			return err
		}
		tenant, err := q.GetTenant(ctx, pending.TenantID)
		if err != nil {
			return err
		}
		prov, err := q.GetTenantSSOProvider(ctx, pending.TenantID)
		if err != nil {
			return err
		}
		if tenant.Status != domain.TenantActive || !prov.Enabled || prov.Issuer != pending.Issuer || prov.IdentityRevision != pending.IdentityRevision ||
			!pending.ExpiresAt.Time.After(s.clock.Now()) {
			return invalidOIDCVerification()
		}
		out = &OIDCVerificationInfo{TenantName: tenant.Name}
		if pending.FlowVersion == 2 && pending.InitiatorNonce.Valid {
			out.InitiatorNonce = pending.InitiatorNonce.String
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *SSOService) VerifyEmail(ctx context.Context, token, bindingCookie string) (_ *OIDCVerificationResult, retErr error) {
	if s.limiter != nil {
		if ok, retry := s.limiter.Allow("sso:verify:" + clientinfo.From(ctx).IP); !ok {
			return nil, rateLimited(retry)
		}
	}
	var auditTenantID string
	defer func() { s.recordSSOFailure(ctx, auditTenantID, "verifyOIDCEmail", "verify", retErr) }()
	if !validOIDCVerificationToken(token) {
		return nil, invalidOIDCVerification()
	}
	var tokens *Tokens
	var returnTo string
	var verificationErr error
	var pending sqlc.OidcEmailVerification
	err := s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		pending, err = q.GetOIDCVerification(ctx, auth.HashToken(token))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, invalidOIDCVerification()
	}
	if err != nil {
		return nil, err
	}
	auditTenantID = pending.TenantID
	if pending.FlowVersion == 2 && !bindingMatches(bindingCookie, pending.BrowserBindingHash) {
		return nil, invalidOIDCVerification()
	}
	err = s.withSSOMembershipRetry(ctx, store.Scope{TenantID: pending.TenantID}, func(q *sqlc.Queries, useSlowPath bool) error {
		tokens, returnTo, verificationErr = nil, "", nil
		prov, err := lockSSOProvider(ctx, q, pending.TenantID, pending.Issuer, pending.IdentityRevision)
		var failure *SSOError
		if errors.As(err, &failure) {
			return invalidOIDCVerification()
		}
		if err != nil {
			return err
		}
		if err = q.LockOIDCSubject(ctx, sqlc.LockOIDCSubjectParams{
			TenantID: pending.TenantID, Issuer: pending.Issuer, Subject: pending.Subject,
		}); err != nil {
			return err
		}
		locked, err := q.LockOIDCVerification(ctx, pending.TokenHash)
		if errors.Is(err, pgx.ErrNoRows) {
			return invalidOIDCVerification()
		}
		if err != nil {
			return err
		}
		if locked.FlowVersion == 2 && !bindingMatches(bindingCookie, locked.BrowserBindingHash) {
			return invalidOIDCVerification()
		}
		if locked.IdentityRevision != prov.IdentityRevision || locked.TenantID != pending.TenantID || locked.Issuer != pending.Issuer || locked.Subject != pending.Subject || !locked.ExpiresAt.Time.After(s.clock.Now()) {
			return invalidOIDCVerification()
		}
		if err := q.PruneOIDCVerifications(ctx, ts(s.clock.Now())); err != nil {
			return err
		}
		v, err := q.ConsumeOIDCVerification(ctx, sqlc.ConsumeOIDCVerificationParams{TenantID: pending.TenantID, TokenHash: pending.TokenHash})
		if errors.Is(err, pgx.ErrNoRows) {
			return invalidOIDCVerification()
		}
		if err != nil {
			return err
		}
		var groups []string
		if err := json.Unmarshal(v.Groups, &groups); err != nil {
			return err
		}
		role, err := ssoRole(prov, groups)
		if errors.As(err, &failure) {
			return invalidOIDCVerification()
		}
		if err != nil {
			return err
		}
		if err := q.LockOIDCEmail(ctx, v.Email); err != nil {
			return err
		}
		identity, err := q.GetOIDCIdentity(ctx, sqlc.GetOIDCIdentityParams{TenantID: v.TenantID, Issuer: v.Issuer, Subject: v.Subject})
		unbound := errors.Is(err, pgx.ErrNoRows)
		var user sqlc.User
		switch {
		case unbound:
			user, err = ssoEmailUser(ctx, q, v.Email, v.Name, true)
		case err == nil:
			user, err = lockBoundSSOUser(ctx, q, v.TenantID, v.Issuer, v.Subject, identity.UserID)
		}
		if err != nil && !errors.As(err, &failure) {
			return err
		}
		if err == nil && domain.NormalizeEmail(user.Email) == v.Email {
			role, err = s.syncMembershipWithQueries(ctx, q, v.TenantID, user, role, unbound, useSlowPath)
			if err != nil && !errors.As(err, &failure) {
				return err
			}
		}
		if deleteErr := q.DeleteOIDCVerificationsForSubject(ctx, sqlc.DeleteOIDCVerificationsForSubjectParams{
			TenantID: v.TenantID, Issuer: v.Issuer, Subject: v.Subject,
		}); deleteErr != nil {
			return deleteErr
		}
		if err != nil || domain.NormalizeEmail(user.Email) != v.Email {
			verificationErr = invalidOIDCVerification()
			return nil
		}
		if !v.ExpiresAt.Time.After(s.clock.Now()) {
			return invalidOIDCVerification()
		}
		if unbound {
			if err := q.CreateOIDCIdentity(ctx, sqlc.CreateOIDCIdentityParams{TenantID: v.TenantID, Issuer: v.Issuer, Subject: v.Subject, UserID: user.ID}); err != nil {
				return err
			}
		}
		if err = s.audit.Record(ctx, q, audit.Entry{
			TenantID: v.TenantID, ActorType: audit.ActorUser, ActorID: user.ID,
			Action: "verifyOIDCEmail", ResourceType: "user", ResourceID: user.ID,
		}); err != nil {
			return err
		}
		returnTo = domain.SafeReturnTo(v.ReturnTo)
		tokens, err = s.auth.startSessionWithQueries(ctx, q, user, "sso", actionSSO, v.TenantID, map[string]any{
			"tenant_id": v.TenantID, "role": role,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	if verificationErr != nil {
		return nil, verificationErr
	}
	return &OIDCVerificationResult{Tokens: tokens, ReturnTo: returnTo}, nil
}

var errExistingOIDCEmail = errors.New("existing email requires independent verification")

func lockBoundSSOUser(ctx context.Context, q *sqlc.Queries, tenantID, issuer, subject, userID string) (sqlc.User, error) {
	identity, err := q.GetSSOIdentityForShare(ctx, sqlc.GetSSOIdentityForShareParams{TenantID: tenantID, Issuer: issuer, Subject: subject})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && identity.UserID != userID) {
		return sqlc.User{}, ssoErr("invalid_state", nil)
	}
	if err != nil {
		return sqlc.User{}, err
	}
	return lockSSOUser(ctx, q, userID)
}

func lockSSOUser(ctx context.Context, q *sqlc.Queries, id string) (sqlc.User, error) {
	user, err := q.GetSSOUserForUpdate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlc.User{}, ssoErr("account_disabled", nil)
	}
	return user, err
}

func ssoEmailUser(ctx context.Context, q *sqlc.Queries, email, displayName string, allowExisting bool) (sqlc.User, error) {
	user, err := q.GetUserByEmail(ctx, email)
	if err == nil {
		if !allowExisting {
			return user, errExistingOIDCEmail
		}
		return lockSSOUser(ctx, q, user.ID)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return user, err
	}
	name, err := domain.NormalizeName(displayName)
	if err != nil {
		name, _, _ = strings.Cut(email, "@")
	}
	return q.CreateUser(ctx, sqlc.CreateUserParams{ID: ids.New(ids.User), Email: email, Name: name})
}

func (s *SSOService) loginWithQueries(ctx context.Context, q *sqlc.Queries, tenantID, issuer string, who ssoIdentity, boundID, role string, expiresAt time.Time, useSlowPath bool) (*Tokens, error) {
	if err := q.LockOIDCSubject(ctx, sqlc.LockOIDCSubjectParams{TenantID: tenantID, Issuer: issuer, Subject: who.subject}); err != nil {
		return nil, err
	}
	var user sqlc.User
	var err error
	var domainID string
	if boundID != "" {
		user, err = lockBoundSSOUser(ctx, q, tenantID, issuer, who.subject, boundID)
	} else {
		_, err = q.GetSSOIdentityForShare(ctx, sqlc.GetSSOIdentityForShareParams{TenantID: tenantID, Issuer: issuer, Subject: who.subject})
		if err == nil {
			return nil, ssoErr("invalid_state", nil)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if err := q.LockOIDCEmail(ctx, who.email); err != nil {
			return nil, err
		}
		d, domainErr := q.GetAutoJoinTenantDomain(ctx, sqlc.GetAutoJoinTenantDomainParams{TenantID: tenantID, Domain: emailDomain(who.email)})
		if errors.Is(domainErr, pgx.ErrNoRows) {
			return nil, nil
		}
		if domainErr != nil {
			return nil, domainErr
		}
		domainID = d.ID
		user, err = ssoEmailUser(ctx, q, who.email, who.name, false)
		if errors.Is(err, errExistingOIDCEmail) {
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	role, err = s.syncMembershipWithQueries(ctx, q, tenantID, user, role, boundID == "", useSlowPath || boundID == "")
	if err != nil {
		return nil, err
	}
	if !expiresAt.After(s.clock.Now()) {
		return nil, invalidSSOCompletion()
	}
	if boundID == "" {
		if err := q.CreateOIDCIdentity(ctx, sqlc.CreateOIDCIdentityParams{TenantID: tenantID, Issuer: issuer, Subject: who.subject, UserID: user.ID}); err != nil {
			return nil, err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorUser, ActorID: user.ID,
			Action: "autoJoinTenantDomain", ResourceType: "tenant_domain", ResourceID: domainID,
		}); err != nil {
			return nil, err
		}
	}
	return s.auth.startSessionWithQueries(ctx, q, user, "sso", actionSSO, tenantID, map[string]any{"tenant_id": tenantID, "role": role})
}
