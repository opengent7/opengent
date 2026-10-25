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

// 托管轮换推理 Key 在 Gateway 进程中的存储（gateway.ModelKeyRotationStore，PR E.7）：托管对象（model_gateway_managed_refs）与连接的
// 推理密钥。都在租户作用域内；新 Key 只以 Secret Box 的密文写入 secrets，只有 last4 是明文。

var _ gateway.ModelKeyRotationStore = (*CredentialService)(nil)

func managedRefView(r sqlc.ModelGatewayManagedRef) gateway.ManagedRef {
	return gateway.ManagedRef{
		ID: r.ID, Seq: r.Seq, Origin: r.Origin, Name: r.Name, ExternalID: r.ExternalID, KeyHash: r.KeyHash, Status: r.Status,
	}
}

// KeyRotationState 实现 gateway.ModelKeyRotationStore。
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

// CreateManagedRef 实现 gateway.ModelKeyRotationStore：序号取该连接的下一个；新建（issued）的对象名称为 domain.ManagedTokenName。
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

// UpdateManagedRef 实现 gateway.ModelKeyRotationStore。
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

// StoreRotatedKey 实现 gateway.ModelKeyRotationStore：在一个事务中锁住连接的推理密钥，确认它仍是 oldKey 且版本仍是 state（否则
// ErrRotationConflict），把新 Key 以 Secret Box 加密写入，把 newRef 标为 active、oldRef 标为 revoking。
func (s *CredentialService) StoreRotatedKey(ctx context.Context, tenantID string, state gateway.KeyRotationState, newRef, oldRef gateway.ManagedRef, oldKey, key string) error {
	enc, err := sealSecret(s.box, tenantID, state.SecretID, key)
	if err != nil {
		return fmt.Errorf("seal the rotated key: %w", err)
	}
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
		// the key the rotation started from (read apart from the version) must be the one stored
		stored, err := s.box.Open(cur.ValueEnc, secretPurpose(tenantID, state.SecretID))
		if err != nil {
			return fmt.Errorf("decrypt the inference secret: %w", err)
		}
		same := subtle.ConstantTimeCompare(stored, []byte(oldKey)) == 1
		clear(stored)
		if !same {
			return gateway.ErrRotationConflict
		}
		n, err := q.RotateModelGatewaySecretIfUnchanged(ctx, sqlc.RotateModelGatewaySecretIfUnchangedParams{
			TenantID: tenantID, ID: state.SecretID, ValueEnc: enc, Last4: secret.Last4(key), UpdatedAt: ts(state.SecretVersion),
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
