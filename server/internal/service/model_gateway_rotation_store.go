package service

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var _ gateway.ModelKeyRotationStore = (*CredentialService)(nil)

func managedRefView(r sqlc.ModelGatewayManagedRef) gateway.ManagedRef {
	return gateway.ManagedRef{
		ID: r.ID, Seq: r.Seq, Origin: r.Origin, Name: r.Name, ExternalID: r.ExternalID, KeyHash: r.KeyHash, Status: r.Status,
	}
}

func (s *CredentialService) KeyRotationState(ctx context.Context, tenantID, providerID string) (gateway.KeyRotationState, error) {
	var out gateway.KeyRotationState
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		v, err := q.GetModelGatewayInferenceSecretVersion(ctx, sqlc.GetModelGatewayInferenceSecretVersionParams{TenantID: tenantID, ID: providerID})
		if errors.Is(err, pgx.ErrNoRows) {
			return gateway.ErrRotationConflict
		}
		if err != nil {
			return err
		}
		out.SecretID, out.SecretVersion = v.InferenceSecretID, v.SecretUpdatedAt.Time
		refs, err := q.ListModelGatewayManagedRefs(ctx, sqlc.ListModelGatewayManagedRefsParams{TenantID: tenantID, ProviderID: providerID})
		if err != nil {
			return err
		}
		for _, r := range refs {
			out.Refs = append(out.Refs, managedRefView(r))
		}
		return nil
	})
	if err != nil && !errors.Is(err, gateway.ErrRotationConflict) {
		return out, fmt.Errorf("load key rotation state of %s: %w", providerID, err)
	}
	return out, err
}

func (s *CredentialService) CreateManagedRef(ctx context.Context, tenantID, providerID, operationID string, ref gateway.ManagedRef) (gateway.ManagedRef, error) {
	var out gateway.ManagedRef
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		seq, err := q.NextModelGatewayManagedRefSeq(ctx, sqlc.NextModelGatewayManagedRefSeqParams{TenantID: tenantID, ProviderID: providerID})
		if err != nil {
			return err
		}
		name := ref.Name
		if ref.Origin == domain.ManagedRefIssued {
			name = domain.ManagedTokenName(providerID, seq)
		}
		row, err := q.CreateModelGatewayManagedRef(ctx, sqlc.CreateModelGatewayManagedRefParams{
			ID: ids.New(ids.ModelGatewayManagedRef), TenantID: tenantID, ProviderID: providerID, Seq: seq, Origin: ref.Origin,
			Name: name, ExternalID: ref.ExternalID, KeyHash: ref.KeyHash, Status: ref.Status, OperationID: operationID,
		})
		if err != nil {
			return err
		}
		out = managedRefView(row)
		return nil
	})
	if err != nil {
		return out, fmt.Errorf("register managed key of %s: %w", providerID, err)
	}
	return out, nil
}

func (s *CredentialService) UpdateManagedRef(ctx context.Context, tenantID string, ref gateway.ManagedRef) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if _, err := q.UpdateModelGatewayManagedRef(ctx, sqlc.UpdateModelGatewayManagedRefParams{
			TenantID: tenantID, ID: ref.ID, ExternalID: ref.ExternalID, KeyHash: ref.KeyHash, Status: ref.Status,
		}); err != nil {
			return fmt.Errorf("update managed key %s: %w", ref.ID, err)
		}
		return nil
	})
}

// 同事务加锁校验当前密钥与版本未变（否则返回 ErrRotationConflict），再切换 newRef=active、oldRef=revoking。
func (s *CredentialService) StoreRotatedKey(ctx context.Context, tenantID string, state gateway.KeyRotationState, newRef, oldRef gateway.ManagedRef, oldKey, key string) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		cur, err := q.LockModelGatewayInferenceSecret(ctx, sqlc.LockModelGatewayInferenceSecretParams{TenantID: tenantID, ID: state.SecretID})
		if errors.Is(err, pgx.ErrNoRows) {
			return gateway.ErrRotationConflict
		}
		if err != nil {
			return fmt.Errorf("lock the inference secret: %w", err)
		}
		if !cur.UpdatedAt.Time.Equal(state.SecretVersion) {
			return gateway.ErrRotationConflict
		}
		stored, err := openSecretValue(s.box, tenantID, state.SecretID, cur.ValueEnc, cur.BoundDestination, cur.AadVersion)
		if err != nil {
			return fmt.Errorf("decrypt the inference secret: %w", err)
		}
		same := subtle.ConstantTimeCompare(stored, []byte(oldKey)) == 1
		clear(stored)
		if !same {
			return gateway.ErrRotationConflict
		}
		enc, aadVer, err := sealSecretForDestination(s.box, tenantID, state.SecretID, key, cur.BoundDestination)
		if err != nil {
			return fmt.Errorf("seal the rotated key: %w", err)
		}
		n, err := q.RotateModelGatewaySecretIfUnchanged(ctx, sqlc.RotateModelGatewaySecretIfUnchangedParams{
			TenantID: tenantID, ID: state.SecretID, ValueEnc: enc, Last4: secret.Last4(key),
			BoundDestination: cur.BoundDestination, AadVersion: aadVer, UpdatedAt: ts(state.SecretVersion),
		})
		if err != nil {
			return fmt.Errorf("store the rotated key: %w", err)
		}
		if n == 0 {
			return gateway.ErrRotationConflict
		}
		// the previous key gives way before the new one becomes the connection's only active key
		for _, r := range []struct {
			ref    gateway.ManagedRef
			status string
		}{{oldRef, domain.ManagedRefRevoking}, {newRef, domain.ManagedRefActive}} {
			if _, err := q.UpdateModelGatewayManagedRef(ctx, sqlc.UpdateModelGatewayManagedRefParams{
				TenantID: tenantID, ID: r.ref.ID, ExternalID: r.ref.ExternalID, KeyHash: r.ref.KeyHash, Status: r.status,
			}); err != nil {
				return fmt.Errorf("update managed key %s: %w", r.ref.ID, err)
			}
		}
		return nil
	})
}
