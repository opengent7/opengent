package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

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
		return err
	})
	return user, err
}

func (s *SSOService) requestEmailVerification(
	ctx context.Context,
	tenant sqlc.Tenant,
	issuer, subject, email, name string,
	groups []string,
	returnTo string,
) error {
	if subject == "" || len(subject) > 512 {
		return ssoErr("invalid_id_token", nil)
	}
	if !s.notifier.MailEnabled() {
		// 首次绑定只能通过邮箱证明完成；不写入无法送达的验证记录，并提示运维配置邮件。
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
		user, err := q.GetUserByEmail(ctx, email)
		if err == nil && (user.IsSuperAdmin || user.Status != "active") {
			return ssoErr("account_disabled", nil)
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return q.CreateOIDCVerification(ctx, sqlc.CreateOIDCVerificationParams{
			TokenHash: hash, TenantID: tenant.ID, Issuer: issuer, Subject: subject, Email: email, Name: name,
			Groups: payload, ReturnTo: domain.SafeReturnTo(returnTo), ExpiresAt: ts(s.clock.Now().Add(loginStateTTL)),
		})
	})
	if err != nil {
		return err
	}
	if err = s.notifier.SendSSOVerification(ctx, email, tenant.DefaultLocale, tenant.Name, token); err != nil {
		s.logger.ErrorContext(ctx, "send sso verification e-mail", "tenant_id", tenant.ID, "error", err)
		return ssoErr("verification_unavailable", err)
	}
	return nil
}

// OIDCVerificationInfo is the non-consuming context shown before a user confirms mailbox ownership.
type OIDCVerificationInfo struct {
	TenantName string
}

// OIDCVerificationResult contains the new session and the server-validated continuation path.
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

// OIDCVerificationInfo returns display-only context without consuming or exposing the verification record.
func (s *SSOService) OIDCVerificationInfo(ctx context.Context, token string) (*OIDCVerificationInfo, error) {
	if !validOIDCVerificationToken(token) {
		return nil, invalidOIDCVerification()
	}
	if ok, _ := s.limiter.Allow("sso:verify-info:" + clientinfo.From(ctx).IP); !ok {
		return nil, errs.New(errs.CodeRateLimited, "too many verification attempts")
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
		if tenant.Status != domain.TenantActive || !prov.Enabled || prov.Issuer != pending.Issuer ||
			!pending.ExpiresAt.Time.After(s.clock.Now()) {
			return invalidOIDCVerification()
		}
		out = &OIDCVerificationInfo{TenantName: tenant.Name}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// VerifyEmail binds an OIDC subject only after an independent mailbox proof.
func (s *SSOService) VerifyEmail(ctx context.Context, token string) (_ *OIDCVerificationResult, retErr error) {
	var auditTenantID string
	defer func() {
		if retErr == nil || auditTenantID == "" {
			return
		}
		s.recordSSOFailure(ctx, audit.Entry{
			TenantID: auditTenantID, ActorType: audit.ActorUser, ActorID: "anonymous",
			Action: "verifyOIDCEmail", ResourceType: "tenant", ResourceID: auditTenantID,
			Params: map[string]any{"code": errs.From(retErr).Code},
		})
	}()
	if !validOIDCVerificationToken(token) {
		return nil, invalidOIDCVerification()
	}
	if ok, _ := s.limiter.Allow("sso:verify:" + clientinfo.From(ctx).IP); !ok {
		return nil, errs.New(errs.CodeRateLimited, "too many verification attempts")
	}
	var user sqlc.User
	var tenant sqlc.Tenant
	var role string
	var tokens *Tokens
	var returnTo string
	var verificationErr error
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		pending, err := q.GetOIDCVerification(ctx, auth.HashToken(token))
		if errors.Is(err, pgx.ErrNoRows) {
			return invalidOIDCVerification()
		}
		if err != nil {
			return err
		}
		auditTenantID = pending.TenantID
		if err = q.LockOIDCSubject(ctx, sqlc.LockOIDCSubjectParams{
			TenantID: pending.TenantID, Issuer: pending.Issuer, Subject: pending.Subject,
		}); err != nil {
			return err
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
		tenant, err = q.GetTenant(ctx, v.TenantID)
		if err != nil {
			return err
		}
		prov, err := q.GetTenantSSOProvider(ctx, v.TenantID)
		if err != nil {
			return err
		}
		if tenant.Status != domain.TenantActive || !prov.Enabled || prov.Issuer != v.Issuer || !v.ExpiresAt.Time.After(s.clock.Now()) {
			return invalidOIDCVerification()
		}
		var groups []string
		var mappings []domain.RoleMapping
		if err = json.Unmarshal(v.Groups, &groups); err != nil {
			return err
		}
		if err = json.Unmarshal(prov.RoleMappings, &mappings); err != nil {
			return err
		}
		role, err = domain.MapRole(groups, mappings, prov.DefaultRole.String)
		if err != nil {
			return invalidOIDCVerification()
		}
		if err = q.LockOIDCEmail(ctx, v.Email); err != nil {
			return err
		}
		identity, err := q.GetOIDCIdentity(ctx, sqlc.GetOIDCIdentityParams{TenantID: v.TenantID, Issuer: v.Issuer, Subject: v.Subject})
		if err == nil {
			user, err = q.GetUser(ctx, identity.UserID)
			if err != nil {
				return err
			}
			if domain.NormalizeEmail(user.Email) != v.Email {
				verificationErr = invalidOIDCVerification()
				return q.DeleteOIDCVerificationsForSubject(ctx, sqlc.DeleteOIDCVerificationsForSubjectParams{
					TenantID: v.TenantID, Issuer: v.Issuer, Subject: v.Subject,
				})
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		} else {
			user, err = s.bindOIDCEmailWithQueries(ctx, q, v.TenantID, v.Issuer, v.Subject, v.Email, v.Name, true)
			if err != nil {
				return err
			}
		}
		if err = s.syncMembershipWithQueries(ctx, q, tenant, user, role); err != nil {
			var ssoFailure *SSOError
			if errors.As(err, &ssoFailure) &&
				(ssoFailure.Reason == "account_disabled" || ssoFailure.Reason == "membership_disabled") {
				verificationErr = invalidOIDCVerification()
				return q.DeleteOIDCVerificationsForSubject(ctx, sqlc.DeleteOIDCVerificationsForSubjectParams{
					TenantID: v.TenantID, Issuer: v.Issuer, Subject: v.Subject,
				})
			}
			return err
		}
		if err = q.DeleteOIDCVerificationsForSubject(ctx, sqlc.DeleteOIDCVerificationsForSubjectParams{
			TenantID: v.TenantID, Issuer: v.Issuer, Subject: v.Subject,
		}); err != nil {
			return err
		}
		if err = s.audit.Record(ctx, q, audit.Entry{
			TenantID: v.TenantID, ActorType: audit.ActorUser, ActorID: user.ID,
			Action: "verifyOIDCEmail", ResourceType: "user", ResourceID: user.ID,
		}); err != nil {
			return err
		}
		returnTo = domain.SafeReturnTo(v.ReturnTo)
		tokens, err = s.auth.startSessionWithQueries(ctx, q, user, "sso", actionSSO, tenant.ID, map[string]any{
			"tenant_id": tenant.ID, "role": role,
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

// bindOIDCEmailWithQueries is shared by mailbox verification and domain auto-join.
// Callers hold the subject and email locks; allowExisting requires mailbox proof.
func (s *SSOService) bindOIDCEmailWithQueries(ctx context.Context, q *sqlc.Queries,
	tenantID, issuer, subject, email, displayName string, allowExisting bool,
) (sqlc.User, error) {
	user, err := q.GetUserByEmail(ctx, email)
	if err == nil && !allowExisting {
		return user, errExistingOIDCEmail
	}
	if errors.Is(err, pgx.ErrNoRows) {
		name, nerr := domain.NormalizeName(displayName)
		if nerr != nil {
			name = email[:strings.IndexByte(email, '@')]
		}
		user, err = q.CreateUser(ctx, sqlc.CreateUserParams{ID: ids.New(ids.User), Email: email, Name: name})
	}
	if err != nil {
		return user, err
	}
	if user.IsSuperAdmin || user.Status != "active" {
		return user, invalidOIDCVerification()
	}
	err = q.CreateOIDCIdentity(ctx, sqlc.CreateOIDCIdentityParams{
		TenantID: tenantID, Issuer: issuer, Subject: subject, UserID: user.ID,
	})
	return user, err
}

func (s *SSOService) autoJoinDomain(ctx context.Context, tenant sqlc.Tenant,
	issuer, subject, email, name, role string,
) (*Tokens, error) {
	if subject == "" || len(subject) > 512 {
		return nil, ssoErr("invalid_id_token", nil)
	}
	var tokens *Tokens
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenant.ID}, func(q *sqlc.Queries) error {
		if err := q.LockOIDCSubject(ctx, sqlc.LockOIDCSubjectParams{TenantID: tenant.ID, Issuer: issuer, Subject: subject}); err != nil {
			return err
		}
		if err := q.LockOIDCEmail(ctx, email); err != nil {
			return err
		}
		// Recheck under the locks shared with mailbox verification. Never bind an
		// existing platform account solely on a tenant-controlled IdP's claim.
		_, err := q.GetOIDCIdentity(ctx, sqlc.GetOIDCIdentityParams{TenantID: tenant.ID, Issuer: issuer, Subject: subject})
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		d, err := q.GetAutoJoinTenantDomain(ctx, sqlc.GetAutoJoinTenantDomainParams{TenantID: tenant.ID, Domain: domain.EmailDomain(email)})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		user, err := s.bindOIDCEmailWithQueries(ctx, q, tenant.ID, issuer, subject, email, name, false)
		if errors.Is(err, errExistingOIDCEmail) {
			return nil
		}
		if err != nil {
			return err
		}
		if err = s.syncMembershipWithQueries(ctx, q, tenant, user, role); err != nil {
			return err
		}
		if err = s.audit.Record(ctx, q, audit.Entry{
			TenantID: tenant.ID, ActorType: audit.ActorUser, ActorID: user.ID,
			Action: "autoJoinTenantDomain", ResourceType: "tenant_domain", ResourceID: d.ID,
		}); err != nil {
			return err
		}
		tokens, err = s.auth.startSessionWithQueries(ctx, q, user, "sso", actionSSO, tenant.ID,
			map[string]any{"tenant_id": tenant.ID, "role": role})
		return err
	})
	return tokens, err
}
