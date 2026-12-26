package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type GatewayAccountInput struct {
	AuthKind     string
	AccountLabel *string
	APIKey       *string
	Status       *string
	Limits       *domain.AccountLimits
}

func int4Ptr(v pgtype.Int4) *int32 {
	if !v.Valid {
		return nil
	}
	return &v.Int32
}

func int4Of(v *int32) pgtype.Int4 {
	if v == nil {
		return pgtype.Int4{}
	}
	return pgtype.Int4{Int32: *v, Valid: true}
}

func accountLimitsParam(l domain.AccountLimits) map[string]any {
	return map[string]any{"max_concurrency": l.MaxConcurrency, "max_rpm": l.MaxRPM}
}

func loadGatewayAccount(ctx context.Context, q *sqlc.Queries, tenantID, providerID, id string) (*GatewayAccount, error) {
	r, err := q.GetModelGatewayAccount(ctx, sqlc.GetModelGatewayAccountParams{TenantID: tenantID, ProviderID: providerID, ID: id})
	if err != nil {
		return nil, notFoundOrWrap(err, "model gateway account", "load model gateway account "+id)
	}
	return newGatewayAccount(r.ModelGatewayAccount, r.CredentialLast4), nil
}

func (s *ModelGatewayService) insertAccountTx(
	ctx context.Context, q *sqlc.Queries, tenantID, userID, providerID, label, authKind, apiKey, last4, status, boundDest string, limits domain.AccountLimits,
) (sqlc.ModelGatewayAccount, error) {
	id := ids.New(ids.ModelGatewayAccount)
	if last4 == "" {
		last4 = secret.Last4(apiKey)
	}
	sid, err := s.newGatewaySecretWithLast4(ctx, q, tenantID, userID, id, domain.SecretPurposeUpstreamCredential, apiKey, last4, boundDest)
	if err != nil {
		return sqlc.ModelGatewayAccount{}, err
	}
	a, err := q.CreateModelGatewayAccount(ctx, sqlc.CreateModelGatewayAccountParams{
		ID: id, TenantID: tenantID, ProviderID: providerID, SecretID: text(sid), AccountLabel: label, AuthKind: authKind,
		Status: status, CreatedBy: text(userID), MaxConcurrency: int4Of(limits.MaxConcurrency), MaxRpm: int4Of(limits.MaxRPM),
	})
	if err != nil {
		return sqlc.ModelGatewayAccount{}, conflictOr(err, "an account with this label already exists", "account_label")
	}
	err = s.audit.Record(ctx, q, audit.Entry{
		Action: "createModelGatewayAccount", ResourceType: "model_gateway_account", ResourceID: id,
		Params: map[string]any{
			"provider_id": providerID, "account_label": label, "auth_kind": authKind, "status": status, "limits": accountLimitsParam(limits),
		},
	})
	return a, err
}

func (s *ModelGatewayService) ListAccounts(ctx context.Context, providerID string, pageSize int, pageToken string) (*Page[*GatewayAccount], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	limit := pageLimit(size)
	var (
		out  Page[*GatewayAccount]
		rows []sqlc.ListModelGatewayAccountsRow
	)
	err = s.manageReadBatch(ctx,
		func(q *sqlc.Queries, tenantID, _ string) error {
			_, err := loadGatewayProvider(ctx, q, tenantID, providerID, false)
			return err
		},
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := q.ListModelGatewayAccounts(ctx, sqlc.ListModelGatewayAccountsParams{
				TenantID: tenantID, ProviderID: providerID, AfterCreatedAt: at, AfterID: after, PageLimit: limit,
			})
			if err != nil {
				return err
			}
			rows = got
			return nil
		},
	)
	if err != nil {
		return &out, err
	}
	out = buildPage(rows, size,
		func(r sqlc.ListModelGatewayAccountsRow) (time.Time, string) {
			return r.ModelGatewayAccount.CreatedAt.Time, r.ModelGatewayAccount.ID
		},
		func(r sqlc.ListModelGatewayAccountsRow) *GatewayAccount {
			return newGatewayAccount(r.ModelGatewayAccount, r.CredentialLast4)
		},
	)
	return &out, nil
}

func (s *ModelGatewayService) GetAccount(ctx context.Context, providerID, id string) (*GatewayAccount, error) {
	var out *GatewayAccount
	err := s.manageReadBatch(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		got, err := loadGatewayAccount(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		out = got
		return nil
	})
	return out, err
}

func (s *ModelGatewayService) CreateAccount(ctx context.Context, providerID string, in GatewayAccountInput) (*GatewayAccount, error) {
	if in.AccountLabel == nil || in.APIKey == nil {
		return nil, invalidArgument("api_key", errors.New("account_label and api_key are required"))
	}
	label, err := domain.NormalizeAccountLabel(*in.AccountLabel)
	if err != nil {
		return nil, gatewayFieldErr(err)
	}
	status := domain.AccountStatusActive
	if in.Status != nil {
		if err := domain.ValidateAccountStatus(*in.Status); err != nil {
			return nil, gatewayFieldErr(err)
		}
		status = *in.Status
	}
	var limits domain.AccountLimits
	if in.Limits != nil {
		if err := in.Limits.Validate(); err != nil {
			return nil, gatewayFieldErr(err)
		}
		limits = *in.Limits
	}
	var out *GatewayAccount
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, providerID, true)
		if err != nil {
			return err
		}
		if err := domain.ValidateNewAccount(p.ProviderKind, in.AuthKind); err != nil {
			return gatewayFieldErr(err)
		}
		if domain.IsSubscriptionUpstreamProvider(p.UpstreamProvider) {
			return invalidArgument("auth_kind", errors.New("subscription providers add accounts via device-code or OAuth sign-in"))
		}
		accountCount, err := q.CountModelGatewayAccounts(ctx, sqlc.CountModelGatewayAccountsParams{
			TenantID: tenantID, ProviderID: providerID,
		})
		if err != nil {
			return err
		}
		if int(accountCount) >= domain.MaxModelGatewayAccountsPerProvider {
			return invalidArgument("accounts", fmt.Errorf("at most %d accounts per provider", domain.MaxModelGatewayAccountsPerProvider))
		}
		credVal, last4, err := domain.ValidateGatewayCredential(p.UpstreamProvider, in.AuthKind, *in.APIKey)
		if err != nil {
			return gatewayFieldErr(err)
		}
		boundDest, err := nativeProviderBoundDest(p)
		if err != nil {
			return err
		}
		a, err := s.insertAccountTx(ctx, q, tenantID, userID, providerID, label, in.AuthKind, credVal, last4, status, boundDest, limits)
		if err != nil {
			return err
		}
		out = newGatewayAccount(a, last4)
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return out, nil
}

func (s *ModelGatewayService) UpdateAccount(ctx context.Context, providerID, id string, in GatewayAccountInput) (*GatewayAccount, error) {
	arg := sqlc.UpdateModelGatewayAccountParams{TenantID: "", ProviderID: providerID, ID: id}
	changed := map[string]any{}
	if in.AccountLabel != nil {
		label, err := domain.NormalizeAccountLabel(*in.AccountLabel)
		if err != nil {
			return nil, gatewayFieldErr(err)
		}
		arg.AccountLabel, changed["account_label"] = text(label), label
	}
	if in.Status != nil {
		if err := domain.ValidateAccountStatus(*in.Status); err != nil {
			return nil, gatewayFieldErr(err)
		}
		arg.Status, changed["status"] = text(*in.Status), *in.Status
	}
	if in.Limits != nil {
		if err := in.Limits.Validate(); err != nil {
			return nil, gatewayFieldErr(err)
		}
		arg.SetLimits, arg.MaxConcurrency, arg.MaxRpm = true, int4Of(in.Limits.MaxConcurrency), int4Of(in.Limits.MaxRPM)
		changed["limits"] = accountLimitsParam(*in.Limits)
	}
	var out *GatewayAccount
	err := s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, providerID, false)
		if err != nil {
			return err
		}
		cur, err := loadGatewayAccount(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		if in.APIKey != nil {
			if cur.AuthKind == domain.AccountAuthOAuthSubscription || cur.AuthKind == domain.AccountAuthDeviceCode {
				return invalidArgument("api_key", errors.New("OAuth or device-code subscription accounts cannot be rotated with an API key"))
			}
			credVal, last4, err := domain.ValidateGatewayCredential(p.UpstreamProvider, cur.AuthKind, *in.APIKey)
			if err != nil {
				return gatewayFieldErr(err)
			}
			boundDest, err := nativeProviderBoundDest(p)
			if err != nil {
				return err
			}
			if cur.row.SecretID.Valid {
				if err := s.rotateGatewaySecretWithLast4(ctx, q, tenantID, cur.row.SecretID.String, domain.SecretPurposeUpstreamCredential, credVal, last4, boundDest); err != nil {
					return err
				}
			} else {
				sid, err := s.newGatewaySecretWithLast4(ctx, q, tenantID, userID, id, domain.SecretPurposeUpstreamCredential, credVal, last4, boundDest)
				if err != nil {
					return err
				}
				arg.SecretID = text(sid)
			}
			changed["value_rotated"] = true
		} else if cur.AuthKind == domain.AccountAuthAPIKey && !cur.row.SecretID.Valid && cur.row.ExternalAccountRef == "" &&
			in.Status != nil && *in.Status != domain.AccountStatusDisabled {
			return invalidArgument("api_key", errors.New("api_key is required to enable an account whose credentials were discarded"))
		}
		arg.TenantID = tenantID
		if _, err := q.UpdateModelGatewayAccount(ctx, arg); err != nil {
			return conflictOr(err, "an account with this label already exists", "account_label")
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelGatewayAccount", ResourceType: "model_gateway_account", ResourceID: id, Params: changed,
		}); err != nil {
			return err
		}
		out, err = loadGatewayAccount(ctx, q, tenantID, providerID, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return out, nil
}

func (s *ModelGatewayService) DeleteAccount(ctx context.Context, providerID, id string) error {
	var (
		revokeTenantID string
		revokeUpstream string
		revokeTokenVer int64
		revokeSecretID string
	)
	_ = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, providerID, false)
		if err != nil || !domain.IsSubscriptionUpstreamProvider(p.UpstreamProvider) {
			return nil
		}
		cur, err := loadGatewayAccount(ctx, q, tenantID, providerID, id)
		if err != nil {
			return nil
		}
		revokeTenantID = tenantID
		revokeUpstream = p.UpstreamProvider
		revokeTokenVer = cur.row.TokenVersion
		revokeSecretID = cur.row.SecretID.String
		return nil
	})
	if revokeTenantID != "" {
		s.bestEffortRevokeAccountToken(ctx, revokeTenantID, revokeUpstream, id, revokeTokenVer, revokeSecretID)
	}
	if err := s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		cur, err := loadGatewayAccount(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		if _, err := q.DeleteModelGatewayAccount(ctx, sqlc.DeleteModelGatewayAccountParams{TenantID: tenantID, ProviderID: providerID, ID: id}); err != nil {
			return err
		}
		if err := s.deleteGatewaySecrets(ctx, q, tenantID, cur.row.SecretID.String); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteModelGatewayAccount", ResourceType: "model_gateway_account", ResourceID: id,
			Params: map[string]any{"provider_id": providerID, "account_label": cur.AccountLabel},
		})
	}); err != nil {
		return err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return nil
}
