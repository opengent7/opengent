package service

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/url"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type CredentialService struct {
	store           Store
	box             *secret.Box
	audit           *audit.Recorder
	failedPlugins   []string
	oauthHTTPClient *http.Client
	oauthRefreshSF  singleflight.Group
	credLocks       [64]sync.Mutex
}

func (s *CredentialService) lockAccountCred(key string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	mu := &s.credLocks[h.Sum32()%uint32(len(s.credLocks))]
	mu.Lock()
	return mu.Unlock
}

func (s *CredentialService) SetPluginIntegrityFailures(keys []string) {
	s.failedPlugins = slices.Clone(keys)
}

func (s *CredentialService) SetAuditRecorder(rec *audit.Recorder) {
	s.audit = rec
}

func NewCredentialService(st Store, box *secret.Box) *CredentialService {
	return &CredentialService{store: st, box: box}
}

var (
	_ gateway.CredentialResolver            = (*CredentialService)(nil)
	_ gateway.BatchCredentialCallerResolver = (*CredentialService)(nil)
)

func (s *CredentialService) ResolveCredential(ctx context.Context, instanceID, certSerial, providerID string) (gateway.Upstream, error) {
	meta, inst, err := s.resolveCaller(ctx, instanceID, certSerial)
	if err != nil {
		return meta, err
	}
	var p sqlc.GetModelProviderWithKeyRow
	err = s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		var err error
		p, err = q.GetModelProviderWithKey(ctx, sqlc.GetModelProviderWithKeyParams{TenantID: inst.TenantID, ID: providerID})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return meta, gateway.ErrCredentialDenied
	}
	if err != nil {
		return meta, fmt.Errorf("load model provider %s: %w", providerID, err)
	}
	meta.ProviderID = p.ID
	if !domain.ProjectAllowed(p.AllowedProjectIds, inst.ProjectID) || !domain.ProjectAllowed(p.KeyAllowedProjectIds, inst.ProjectID) {
		return meta, gateway.ErrCredentialDenied
	}
	up, err := s.providerUpstream(p)
	if err != nil {
		return meta, err
	}
	meta.BaseURL, meta.Bearer, meta.Key = up.BaseURL, up.Bearer, up.Key
	return meta, nil
}

func (s *CredentialService) providerUpstream(p sqlc.GetModelProviderWithKeyRow) (gateway.Upstream, error) {
	raw := domain.LegacyModelProviderEffectiveURL(p.Type, p.BaseUrl)
	base, err := url.Parse(raw)
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" {
		return gateway.Upstream{}, fmt.Errorf("model provider %s has an invalid base URL", p.ID)
	}
	var key []byte
	if p.SecretID.Valid {
		if !domain.BoundDestinationAllowsURL(p.KeyBoundDestination, raw, false) {
			return gateway.Upstream{}, gateway.ErrCredentialDenied
		}
		key, err = openSecretValue(s.box, p.TenantID, p.SecretID.String, p.KeyEnc, p.KeyBoundDestination, p.KeyAadVersion)
	} else {
		key, err = s.box.Open(p.ApiKeyEnc, legacyKeyPurpose(p.TenantID, p.ID))
	}
	if err != nil {
		return gateway.Upstream{}, fmt.Errorf("decrypt api key of %s: %w", p.ID, err)
	}
	defer clear(key)
	return gateway.Upstream{
		TenantID: p.TenantID, ProviderID: p.ID, BaseURL: base,
		Bearer: p.Type != domain.ModelProviderAnthropic || p.BaseUrl != "", Key: string(key),
	}, nil
}

var _ gateway.ModelProviderProbeResolver = (*CredentialService)(nil)

func (s *CredentialService) ModelProviderProbe(ctx context.Context, tenantID, providerID string) (gateway.Upstream, string, error) {
	var p sqlc.GetModelProviderWithKeyRow
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		p, err = q.GetModelProviderWithKey(ctx, sqlc.GetModelProviderWithKeyParams{TenantID: tenantID, ID: providerID})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.Upstream{}, "", gateway.ErrModelProviderNotFound
	}
	if err != nil {
		return gateway.Upstream{}, "", fmt.Errorf("load model provider %s: %w", providerID, err)
	}
	up, err := s.providerUpstream(p)
	return up, p.Type, err
}

func (s *CredentialService) ResolveCaller(ctx context.Context, instanceID, certSerial string) (gateway.Upstream, error) {
	meta, _, err := s.resolveCaller(ctx, instanceID, certSerial)
	return meta, err
}

func (s *CredentialService) ResolveCallers(ctx context.Context, callers []gateway.CredentialCaller) (map[gateway.CredentialCaller]bool, error) {
	if len(callers) == 0 {
		return nil, nil
	}
	uniqueIDs := make([]string, 0, len(callers))
	seen := make(map[string]int, len(callers))
	for _, c := range callers {
		if _, ok := seen[c.InstanceID]; !ok {
			seen[c.InstanceID] = len(uniqueIDs)
			uniqueIDs = append(uniqueIDs, c.InstanceID)
		}
	}
	rows := make([]sqlc.GetInstanceCredentialIdentityRow, len(uniqueIDs))
	missing := make([]bool, len(uniqueIDs))
	const maxBatch = 256
	for start := 0; start < len(uniqueIDs); start += maxBatch {
		end := min(start+maxBatch, len(uniqueIDs))
		chunk := uniqueIDs[start:end]
		err := s.store.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			steps := make([]func(q *sqlc.Queries) error, len(chunk))
			for j, instID := range chunk {
				idx := start + j
				id := instID
				steps[j] = func(q *sqlc.Queries) error {
					row, err := q.GetInstanceCredentialIdentity(ctx, id)
					if errors.Is(err, pgx.ErrNoRows) {
						missing[idx] = true
						return nil
					}
					if err != nil {
						return err
					}
					rows[idx] = row
					return nil
				}
			}
			return store.Batch(ctx, tx, q, steps...)
		})
		if err != nil {
			return nil, fmt.Errorf("batch load instance credentials: %w", err)
		}
	}
	valid := make(map[gateway.CredentialCaller]bool, len(callers))
	for _, c := range callers {
		idx := seen[c.InstanceID]
		if missing[idx] {
			valid[c] = false
			continue
		}
		valid[c] = credentialCallerValid(rows[idx], c.CertSerial)
	}
	return valid, nil
}

func (s *CredentialService) resolveCaller(ctx context.Context, instanceID, certSerial string) (gateway.Upstream, sqlc.GetInstanceCredentialIdentityRow, error) {
	var inst sqlc.GetInstanceCredentialIdentityRow
	err := s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstanceCredentialIdentity(ctx, instanceID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.Upstream{}, inst, gateway.ErrCredentialDenied
	}
	if err != nil {
		return gateway.Upstream{}, inst, fmt.Errorf("load instance %s: %w", instanceID, err)
	}
	meta := gateway.Upstream{TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: inst.OwnerID, TargetScope: domain.LLMTargetTenant}
	if inst.OnPool {
		meta.TargetScope = domain.LLMTargetPlatform
	}
	if !credentialCallerValid(inst, certSerial) {
		return meta, inst, gateway.ErrCredentialDenied
	}
	return meta, inst, nil
}

func credentialCallerValid(inst sqlc.GetInstanceCredentialIdentityRow, certSerial string) bool {
	return !inst.CapabilityRevocationPending && inst.TunnelCertSerial != "" && inst.TunnelCertSerial == certSerial &&
		inst.State != string(domain.StateStopping) && slices.Contains(domain.RunningStates(), inst.State) && callerAccessActive(inst)
}

func callerAccessActive(inst sqlc.GetInstanceCredentialIdentityRow) bool {
	return inst.TenantStatus == "active" && inst.ProjectStatus == "active" && inst.UserStatus == "active" &&
		inst.MembershipStatus == "active" && inst.OwnerInProject
}
