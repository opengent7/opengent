package service

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type ModelProviderService struct {
	store                     Store
	audit                     *audit.Recorder
	box                       *secret.Box
	gatewayEnabled            bool
	credentialProxyConfigured bool
	instanceSync              CapabilitySyncer
	tester                    ModelProviderTester
	testInterval              time.Duration
	probeLimiter              ProbeLimiter
	probeLimitOnce            sync.Once
	logger                    *slog.Logger
}

func (s *ModelProviderService) SetInstanceSyncer(syncer CapabilitySyncer) { s.instanceSync = syncer }

type ModelProviderTester interface {
	TestModelProvider(ctx context.Context, tenantID, providerID string) (gateway.ConnectionTestResult, error)
}

func (s *ModelProviderService) WithTester(t ModelProviderTester) *ModelProviderService {
	s.tester = t
	return s
}

func (s *ModelProviderService) allowProbe(ctx context.Context, tenantID string) error {
	if s.probeLimiter == nil {
		s.probeLimitOnce.Do(func() {
			s.probeLimiter = memoryProbeLimiter{mem: ratelimit.NewMemory(probeRateLimitPerMinute, time.Minute, clock.Real{})}
		})
	}
	ok, retry, err := s.probeLimiter.AllowN(ctx, tenantID, 1)
	if err != nil {
		return fmt.Errorf("model provider test rate limit: %w", err)
	}
	if !ok {
		return errs.New(errs.CodeRateLimited, "too many model provider test requests; please retry shortly").
			WithDetails(map[string]any{"retry_after_seconds": int(retry.Seconds()) + 1})
	}
	return nil
}

func (s *ModelProviderService) Test(ctx context.Context, id string) (gateway.ConnectionTestResult, error) {
	var out gateway.ConnectionTestResult
	var tenantID string
	if err := s.manage(ctx, func(q *sqlc.Queries, tid, _ string) error {
		if _, err := q.GetModelProvider(ctx, sqlc.GetModelProviderParams{TenantID: tid, ID: id}); err != nil {
			return notFoundOr(err, "model provider")
		}
		tenantID = tid
		return nil
	}); err != nil {
		return out, err
	}
	if s.tester == nil {
		return out, errs.New(errs.CodeUnavailable, "model provider tests run on the Gateway, which is not configured for this deployment")
	}
	if err := s.allowProbe(ctx, tenantID); err != nil {
		return out, err
	}
	out, err := s.tester.TestModelProvider(ctx, tenantID, id)
	switch {
	case errors.Is(err, gateway.ErrModelProviderNotFound):
		return gateway.ConnectionTestResult{}, errs.NotFound("model provider")
	case err != nil:
		return gateway.ConnectionTestResult{}, errs.Wrap(errs.CodeUnavailable, "the Gateway is not reachable for model provider tests", err)
	}
	params := map[string]any{"ok": out.OK, "latency_ms": out.LatencyMS}
	if out.ErrorClass != "" {
		params["error_class"] = out.ErrorClass
	}
	if err := s.manage(ctx, func(q *sqlc.Queries, tid, _ string) error {
		if err := recordTest(ctx, q, tid, id, out, false); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "testModelProvider", ResourceType: "model_provider", ResourceID: id, Params: params})
	}); err != nil {
		return gateway.ConnectionTestResult{}, err
	}
	return out, nil
}

func NewModelProviderService(s Store, rec *audit.Recorder, box *secret.Box) *ModelProviderService {
	return &ModelProviderService{store: s, audit: rec, box: box}
}

func (s *ModelProviderService) WithModelGateway(enabled bool) *ModelProviderService {
	s.gatewayEnabled = enabled
	return s
}

func (s *ModelProviderService) WithCredentialProxy(configured bool) *ModelProviderService {
	s.credentialProxyConfigured = configured
	return s
}

func providerView(ctx context.Context, q *sqlc.Queries, p sqlc.ModelProvider) (*ModelProvider, error) {
	var models []domain.ProviderModel
	if err := json.Unmarshal(p.Models, &models); err != nil {
		return nil, fmt.Errorf("decode models of %s: %w", p.ID, err)
	}
	keyLast4 := p.ApiKeyLast4
	if p.SecretID.Valid {
		sec, err := q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: p.TenantID, ID: p.SecretID.String})
		if err != nil {
			return nil, fmt.Errorf("load secret of %s: %w", p.ID, err)
		}
		keyLast4 = sec.Last4
	}
	return newModelProvider(p, models, keyLast4), nil
}

func legacyKeyPurpose(tenantID, providerID string) string {
	return "model_provider:" + tenantID + ":" + providerID
}

func sealLegacyKey(box *secret.Box, tenantID, providerID string, value []byte) ([]byte, error) {
	enc, err := box.Seal(value, legacyKeyPurpose(tenantID, providerID))
	if errors.Is(err, secret.ErrNotConfigured) {
		return nil, errs.Wrap(errs.CodeUnavailable, "secret storage is not configured", err)
	}
	return enc, err
}

func syncLegacyProviderKeys(ctx context.Context, q *sqlc.Queries, box *secret.Box, tenantID, secretID string, value []byte) (bool, error) {
	return syncLegacyProviderKeysTx(ctx, nil, q, box, tenantID, secretID, value)
}

func syncLegacyProviderKeysTx(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, box *secret.Box, tenantID, secretID string, value []byte) (bool, error) {
	providers, err := q.ListModelProvidersUsingSecret(ctx, sqlc.ListModelProvidersUsingSecretParams{
		TenantID: tenantID, SecretID: text(secretID),
	})
	if err != nil {
		return false, err
	}
	var directScope []string
	hasDirect := false
	hasSubstitute := false
	allProjects := false
	for _, p := range providers {
		enc, err := sealLegacyKey(box, tenantID, p.ID, value)
		if err != nil {
			return false, err
		}
		if err := q.SetModelProviderLegacyKey(ctx, sqlc.SetModelProviderLegacyKeyParams{
			TenantID: tenantID, ID: p.ID, ApiKeyEnc: enc, ApiKeyLast4: secret.Last4(string(value)),
		}); err != nil {
			return false, err
		}
		if p.CredentialMode == domain.CredentialDirect {
			hasDirect = true
			if len(p.AllowedProjectIds) == 0 {
				allProjects = true
			} else if !allProjects {
				directScope = append(directScope, p.AllowedProjectIds...)
			}
		} else {
			hasSubstitute = true
		}
	}
	if hasDirect {
		if allProjects {
			directScope = nil
		}
		if err := markLegacyProviderModelRestartRequiredTx(ctx, tx, q, tenantID, directScope); err != nil {
			return false, err
		}
	}
	return hasSubstitute || hasDirect, nil
}

func sortedUniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

func providerModelsEqual(a, b []byte) bool {
	var ma, mb []domain.ProviderModel
	if err := json.Unmarshal(a, &ma); err != nil {
		return string(a) == string(b)
	}
	if err := json.Unmarshal(b, &mb); err != nil {
		return string(a) == string(b)
	}
	return slices.Equal(ma, mb)
}

func mergeModelRestartProjectScope(a, b []string) []string {
	if len(a) == 0 || len(b) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(a)+len(b))
	out = append(out, a...)
	out = append(out, b...)
	slices.Sort(out)
	return slices.Compact(out)
}

const (
	emitEventsTenantAdvisoryLockSQL = `SELECT pg_advisory_xact_lock(hashtext('opengent.events:' || $1::text))`

	emitInstanceEventsBatchSQL = `
WITH payload AS (
	SELECT u.ord, u.project_id, u.instance_id, u.owner_id, u.data
	FROM unnest($3::text[], $4::text[], $5::text[], $6::text[]) WITH ORDINALITY AS u(project_id, instance_id, owner_id, data, ord)
	ORDER BY u.ord
),
inserted AS (
	INSERT INTO instance_events (tenant_id, project_id, instance_id, owner_id, type, data)
	SELECT $1::text, p.project_id, p.instance_id, p.owner_id, $2::text, p.data::jsonb
	FROM payload p
	ORDER BY p.ord
	RETURNING seq, tenant_id, project_id, instance_id, owner_id, type, data
)
SELECT count(pg_notify('og_events', jsonb_build_object(
	'seq', i.seq,
	'tenant_id', i.tenant_id,
	'project_id', i.project_id,
	'instance_id', i.instance_id,
	'owner_id', i.owner_id,
	'type', i.type,
	'data', i.data
)::text))
FROM inserted i`
)

func emitModelRestartWarningsBatch(ctx context.Context, tx pgx.Tx, tenantID string, rows []sqlc.MarkTenantRunningInstancesModelRestartRequiredRow) error {
	n := len(rows)
	projectIDs := make([]string, n)
	instanceIDs := make([]string, n)
	ownerIDs := make([]string, n)
	datas := make([]string, n)
	for i, r := range rows {
		b, err := json.Marshal(map[string]any{
			"code":        lifecycle.WarningModelRestartRequired,
			"instance_id": r.ID,
			"message":     lifecycle.ModelRestartRequiredMessage,
		})
		if err != nil {
			return fmt.Errorf("encode instance warning: %w", err)
		}
		projectIDs[i] = r.ProjectID
		instanceIDs[i] = r.ID
		ownerIDs[i] = r.OwnerID
		datas[i] = string(b)
	}
	batch := &pgx.Batch{}
	batch.Queue(emitEventsTenantAdvisoryLockSQL, tenantID)
	batch.Queue(emitInstanceEventsBatchSQL, tenantID, lifecycle.EventInstanceWarning, projectIDs, instanceIDs, ownerIDs, datas)
	br := tx.SendBatch(ctx, batch)
	if _, err := br.Exec(); err != nil {
		_ = br.Close()
		return fmt.Errorf("lock tenant events: %w", err)
	}
	var notified int64
	if err := br.QueryRow().Scan(&notified); err != nil {
		_ = br.Close()
		return fmt.Errorf("emit instance warnings batch: %w", err)
	}
	if err := br.Close(); err != nil {
		return fmt.Errorf("emit instance warnings batch: %w", err)
	}
	return nil
}

func markRunningInstancesModelRestartRequired(ctx context.Context, q *sqlc.Queries, tenantID string, projectIDs []string, mode string) error {
	return markRunningInstancesModelRestartRequiredTx(ctx, nil, q, tenantID, projectIDs, mode)
}

func markRunningInstancesModelRestartRequiredTx(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, tenantID string, projectIDs []string, mode string) error {
	if projectIDs == nil {
		projectIDs = []string{}
	} else {
		projectIDs = slices.Clone(projectIDs)
		slices.Sort(projectIDs)
		projectIDs = slices.Compact(projectIDs)
	}
	rows, err := q.MarkTenantRunningInstancesModelRestartRequired(ctx, sqlc.MarkTenantRunningInstancesModelRestartRequiredParams{
		TenantID:   tenantID,
		ProjectIds: projectIDs,
	})
	if err != nil {
		return err
	}
	if mode != domain.ModelRestartWarn || len(rows) == 0 {
		return nil
	}
	if tx != nil && len(rows) > 1 {
		return emitModelRestartWarningsBatch(ctx, tx, tenantID, rows)
	}
	for _, r := range rows {
		if err := lifecycle.EmitInstanceWarning(ctx, q, sqlc.AgentInstance{
			ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID, OwnerID: r.OwnerID, Name: r.Name,
		}, map[string]any{
			"code":    lifecycle.WarningModelRestartRequired,
			"message": lifecycle.ModelRestartRequiredMessage,
		}); err != nil {
			return err
		}
	}
	return nil
}

func markProviderModelRestartRequiredTx(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, tenantID string, projectIDs []string, requireDirectKeys bool) error {
	rawPolicy, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if err != nil {
		return err
	}
	policy, err := domain.ParseSecurityPolicy(rawPolicy)
	if err != nil {
		return err
	}
	if domain.InstanceModelSourceFor(policy, true, true) != domain.ModelSourceProviders || (requireDirectKeys && !policy.AllowDirectModelKeys) {
		return nil
	}
	return markRunningInstancesModelRestartRequiredTx(ctx, tx, q, tenantID, projectIDs, policy.RestartChanges())
}

func markLegacyProviderModelRestartRequiredTx(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, tenantID string, projectIDs []string) error {
	return markProviderModelRestartRequiredTx(ctx, tx, q, tenantID, projectIDs, false)
}

func markDirectFallbackModelRestartRequiredTx(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, tenantID string, projectIDs []string) error {
	return markProviderModelRestartRequiredTx(ctx, tx, q, tenantID, projectIDs, true)
}

func (s *ModelProviderService) manage(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	sc, p, err := tenantAuth(ctx, authz.ModelProviderManage)
	if err != nil {
		return err
	}
	if err := s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		return fn(q, sc.TenantID, p.UserID)
	}); err != nil {
		return fmt.Errorf("model provider: %w", err)
	}
	return nil
}

func (s *ModelProviderService) manageReadBatch(ctx context.Context, steps ...func(q *sqlc.Queries, tenantID, userID string) error) error {
	sc, p, err := tenantAuth(ctx, authz.ModelProviderManage)
	if err != nil {
		return err
	}
	sc.ReadOnly = true
	if len(steps) == 0 {
		return nil
	}
	wrapped := make([]func(q *sqlc.Queries) error, len(steps))
	for i, step := range steps {
		if step == nil {
			continue
		}
		fn := step
		wrapped[i] = func(q *sqlc.Queries) error {
			return fn(q, sc.TenantID, p.UserID)
		}
	}
	if err := withScopeReadBatch(ctx, s.store, sc, wrapped...); err != nil {
		return fmt.Errorf("model provider: %w", err)
	}
	return nil
}

func providerViewWithLast4(p sqlc.ModelProvider, secretLast4 pgtype.Text) (*ModelProvider, error) {
	var models []domain.ProviderModel
	if err := json.Unmarshal(p.Models, &models); err != nil {
		return nil, fmt.Errorf("decode models of %s: %w", p.ID, err)
	}
	keyLast4 := p.ApiKeyLast4
	if p.SecretID.Valid {
		if !secretLast4.Valid {
			return nil, fmt.Errorf("load secret of %s: %w", p.ID, pgx.ErrNoRows)
		}
		keyLast4 = secretLast4.String
	}
	return newModelProvider(p, models, keyLast4), nil
}

func (s *ModelProviderService) changeTx(ctx context.Context, fn func(q *sqlc.Queries, tx pgx.Tx, tenantID, userID string) error) error {
	var changedTenantID string
	err := withTenantTx(ctx, s.store, authz.ModelProviderManage, func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, _ authz.Principal) error {
		changedTenantID = sc.TenantID
		if err := q.LockTenantModelProviders(ctx, sc.TenantID); err != nil {
			return err
		}
		if err := fn(q, tx, sc.TenantID, sc.UserID); err != nil {
			return err
		}
		if s.instanceSync != nil {
			if err := s.instanceSync.EnqueueCapabilitySync(ctx, tx, sc.TenantID, ""); err != nil {
				return err
			}
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, sc.TenantID)
	})
	if err == nil && changedTenantID != "" {
		invalidateModelGatewayCache(changedTenantID)
	}
	if err != nil {
		return fmt.Errorf("model provider: %w", err)
	}
	return nil
}

func (s *ModelProviderService) List(ctx context.Context) ([]*ModelProvider, error) {
	var rows []sqlc.ListModelProvidersWithLast4Row
	if err := s.manageReadBatch(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		got, err := q.ListModelProvidersWithLast4(ctx, tenantID)
		if err != nil {
			return err
		}
		rows = got
		return nil
	}); err != nil {
		return nil, err
	}
	out := make([]*ModelProvider, 0, len(rows))
	for _, r := range rows {
		v, err := providerViewWithLast4(sqlc.ModelProvider{
			ID: r.ID, TenantID: r.TenantID, Type: r.Type, Name: r.Name, BaseUrl: r.BaseUrl,
			SecretID: r.SecretID, AllowedProjectIds: r.AllowedProjectIds, Models: r.Models,
			ApiKeyLast4: r.ApiKeyLast4, CreatedBy: r.CreatedBy, CredentialMode: r.CredentialMode,
			LastTestOk: r.LastTestOk, LastTestErrorClass: r.LastTestErrorClass,
			LastTestLatencyMs: r.LastTestLatencyMs, LastTestAutomatic: r.LastTestAutomatic,
			LastTestedAt: r.LastTestedAt, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		}, r.SecretLast4)
		if err != nil {
			return nil, fmt.Errorf("model provider: %w", err)
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *ModelProviderService) Get(ctx context.Context, id string) (*ModelProvider, error) {
	var r sqlc.GetModelProviderWithLast4Row
	if err := s.manageReadBatch(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		got, err := q.GetModelProviderWithLast4(ctx, sqlc.GetModelProviderWithLast4Params{TenantID: tenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "model provider")
		}
		r = got
		return nil
	}); err != nil {
		return nil, err
	}
	out, err := providerViewWithLast4(sqlc.ModelProvider{
		ID: r.ID, TenantID: r.TenantID, Type: r.Type, Name: r.Name, BaseUrl: r.BaseUrl,
		SecretID: r.SecretID, AllowedProjectIds: r.AllowedProjectIds, Models: r.Models,
		ApiKeyLast4: r.ApiKeyLast4, CreatedBy: r.CreatedBy, CredentialMode: r.CredentialMode,
		LastTestOk: r.LastTestOk, LastTestErrorClass: r.LastTestErrorClass,
		LastTestLatencyMs: r.LastTestLatencyMs, LastTestAutomatic: r.LastTestAutomatic,
		LastTestedAt: r.LastTestedAt, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}, r.SecretLast4)
	if err != nil {
		return nil, fmt.Errorf("model provider: %w", err)
	}
	return out, nil
}

type ModelProviderInput struct {
	Type              string
	TypePtr           *string
	Name              *string
	BaseURL           *string
	APIKey            *string
	SecretID          *string
	AllowedProjectIDs *[]string
	Models            []domain.ProviderModel
	CredentialMode    *string
}

func checkCredentialMode(ctx context.Context, q *sqlc.Queries, tenantID, mode string) error {
	if err := domain.ValidateCredentialMode(mode); err != nil {
		return invalidArgument("credential_mode", err)
	}
	if mode != domain.CredentialDirect {
		return nil
	}
	raw, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("load security policy of %s: %w", tenantID, err)
	}
	p, err := domain.ParseSecurityPolicy(raw)
	if err != nil {
		return err
	}
	if !p.AllowDirectModelKeys {
		return errs.New(errs.CodeInvalidState, "the tenant security policy does not allow injecting model keys into instances").
			WithDetails(map[string]any{"field": "credential_mode"})
	}
	return nil
}

type normalizedProvider struct {
	name, baseURL string
	models        []byte
}

func normalizeProvider(in ModelProviderInput, creating bool) (normalizedProvider, error) {
	var out normalizedProvider
	if in.Name != nil {
		name, err := domain.NormalizeName(*in.Name)
		if err != nil {
			return out, invalidArgument("name", err)
		}
		out.name = name
	}
	if in.BaseURL != nil {
		u, err := domain.NormalizeBaseURL(*in.BaseURL)
		if err != nil {
			return out, invalidArgument("base_url", err)
		}
		out.baseURL = u
	}
	if in.APIKey != nil && in.SecretID != nil {
		return out, invalidArgument("api_key", errors.New("api_key and secret_id are mutually exclusive"))
	}
	if in.APIKey != nil {
		if err := domain.ValidateAPIKey(*in.APIKey); err != nil {
			return out, invalidArgument("api_key", err)
		}
	}
	if in.Models != nil || creating {
		models, err := domain.NormalizeProviderModels(in.Models)
		if err != nil {
			return out, invalidArgument("models", err)
		}
		if out.models, err = json.Marshal(models); err != nil {
			return out, err
		}
	}
	return out, nil
}

func providerKeyName(providerType string) string { return "model-provider-" + providerType }

func sameModelProviderEndpoint(oldType, oldBase, newType, newBase string) bool {
	return domain.SameOriginAndPrefix(
		domain.LegacyModelProviderEffectiveURL(oldType, oldBase),
		domain.LegacyModelProviderEffectiveURL(newType, newBase),
	)
}

func legacyModelProviderDestination(providerType, baseURL string) (string, bool) {
	return domain.CredentialDestinationKey(domain.LegacyModelProviderEffectiveURL(providerType, baseURL))
}

func apiKeySecret(ctx context.Context, q *sqlc.Queries, tenantID, secretID string) (sqlc.Secret, error) {
	sec, err := q.GetSecretForUpdate(ctx, sqlc.GetSecretForUpdateParams{TenantID: tenantID, ID: secretID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (sec.Type != domain.SecretTypeAPIKey || !domain.SecretSelectable(sec.Purpose))) {
		return sqlc.Secret{}, invalidArgument("secret_id", errors.New("must be a tenant api_key secret"))
	}
	return sec, err
}

func checkLegacySecretDestination(ctx context.Context, q *sqlc.Queries, tenantID, callerUserID, excludeProviderID string, sec sqlc.Secret, targetURL string) error {
	if sec.BoundDestination != "" && !domain.BoundDestinationAllowsURL(sec.BoundDestination, targetURL, false) {
		return errs.New(errs.CodeCredentialRebindRequired, "this secret is bound to a different model provider destination; provide a new api_key or an unbound secret").
			WithDetails(map[string]any{"fields": []string{"api_key", "secret_id"}, "reason": "secret_bound_to_other_destination"})
	}
	targetDest, ok := domain.CredentialDestinationKey(targetURL)
	if !ok {
		return invalidArgument("base_url", errors.New("invalid base_url"))
	}
	using, err := q.ListModelProvidersUsingSecret(ctx, sqlc.ListModelProvidersUsingSecretParams{TenantID: tenantID, SecretID: text(sec.ID)})
	if err != nil {
		return err
	}
	for _, p := range using {
		if excludeProviderID != "" && p.ID == excludeProviderID {
			continue
		}
		pDest, pOK := legacyModelProviderDestination(p.Type, p.BaseUrl)
		if !pOK || pDest != targetDest {
			return errs.New(errs.CodeCredentialRebindRequired, "this secret is already used by a model provider pointing to a different destination").
				WithDetails(map[string]any{"fields": []string{"api_key", "secret_id"}, "reason": "secret_bound_to_other_destination"})
		}
	}
	if sec.BoundDestination == "" && len(using) == 0 && (!sec.CreatedBy.Valid || sec.CreatedBy.String != callerUserID) {
		return errs.New(errs.CodeCredentialRebindRequired, "an unbound api_key secret created by another member cannot be bound to a destination; provide a new api_key").
			WithDetails(map[string]any{"fields": []string{"api_key", "secret_id"}, "reason": "unbound_secret_owner_mismatch"})
	}
	return nil
}

func (s *ModelProviderService) newProviderKey(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, tenantID, userID, providerType, value, boundDest string) (string, error) {
	baseName := providerKeyName(providerType)
	rows, err := q.ListTenantSecrets(ctx, sqlc.ListTenantSecretsParams{TenantID: tenantID, UserID: userID})
	if err != nil {
		return "", err
	}
	nameTaken := map[string]sqlc.Secret{}
	for _, r := range rows {
		if r.Scope == domain.SecretScopeTenant {
			nameTaken[r.Name] = r
		}
	}
	chosenName := baseName
	if existing, ok := nameTaken[baseName]; ok {
		if existing.Type != domain.SecretTypeAPIKey {
			return "", errs.New(errs.CodeConflict, "a tenant secret named "+baseName+" already exists").
				WithDetails(map[string]any{"field": "api_key"})
		}
		cnt, cerr := q.CountProvidersUsingSecret(ctx, sqlc.CountProvidersUsingSecretParams{TenantID: tenantID, SecretID: text(existing.ID)})
		if cerr != nil {
			return "", cerr
		}
		bound, berr := q.SecretHasBindings(ctx, sqlc.SecretHasBindingsParams{TenantID: tenantID, SecretID: existing.ID})
		if berr != nil {
			return "", berr
		}
		capCnt, ccerr := q.CountCapabilitiesUsingSecret(ctx, sqlc.CountCapabilitiesUsingSecretParams{TenantID: tenantID, SecretID: existing.ID})
		if ccerr != nil {
			return "", ccerr
		}
		destAllowed := (existing.BoundDestination != "" && domain.BoundDestinationAllowsKey(existing.BoundDestination, boundDest)) ||
			(existing.BoundDestination == "" && existing.CreatedBy.Valid && existing.CreatedBy.String == userID)
		if cnt == 0 && !bound && capCnt == 0 && len(existing.AllowedProjectIds) == 0 && destAllowed {
			return existing.ID, s.rotateKey(ctx, tx, q, tenantID, existing.ID, value, boundDest)
		}
		chosenName = baseName + "-" + ids.New(ids.ModelProvider)
		if len(chosenName) > 64 {
			chosenName = chosenName[:64]
		}
	}
	sec, err := createBoundProviderSecret(ctx, q, s.box, tenantID, chosenName, value, boundDest, userID)
	if err != nil {
		return "", err
	}
	return sec.ID, s.audit.Record(ctx, q, audit.Entry{Action: "createSecret", ResourceType: "secret", ResourceID: sec.ID, Params: secretParams(sec)})
}

func createBoundProviderSecret(ctx context.Context, q *sqlc.Queries, box *secret.Box, tenantID, name, value, boundDest, createdBy string) (sqlc.Secret, error) {
	spec := domain.SecretSpec{Scope: domain.SecretScopeTenant, Type: domain.SecretTypeAPIKey, Name: name}
	sec, err := createSecretRow(ctx, q, box, tenantID, spec, "", "", "", value, []string{}, createdBy)
	if err != nil {
		return sqlc.Secret{}, err
	}
	if boundDest != "" {
		enc, aadVer, err := sealSecretForDestination(box, tenantID, sec.ID, value, boundDest)
		if err != nil {
			return sqlc.Secret{}, err
		}
		if _, err := q.UpdateSecret(ctx, sqlc.UpdateSecretParams{
			TenantID: tenantID, ID: sec.ID, ValueEnc: enc, Last4: text(secret.Last4(value)),
			BoundDestination: text(boundDest), AadVersion: pgtype.Int2{Int16: aadVer, Valid: true},
		}); err != nil {
			return sqlc.Secret{}, err
		}
	}
	return sec, nil
}

func (s *ModelProviderService) rotateKey(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, tenantID, secretID, value, boundDest string) error {
	enc, aadVer, err := sealSecretForDestination(s.box, tenantID, secretID, value, boundDest)
	if err != nil {
		return err
	}
	arg := sqlc.UpdateSecretParams{
		TenantID: tenantID, ID: secretID, ValueEnc: enc, Last4: text(secret.Last4(value)),
		AadVersion: pgtype.Int2{Int16: aadVer, Valid: true},
	}
	if boundDest != "" {
		arg.BoundDestination = text(boundDest)
	}
	if _, err := q.UpdateSecret(ctx, arg); err != nil {
		return err
	}
	if _, err := syncLegacyProviderKeysTx(ctx, tx, q, s.box, tenantID, secretID, []byte(value)); err != nil {
		return err
	}
	return s.audit.Record(ctx, q, audit.Entry{
		Action: "updateSecret", ResourceType: "secret", ResourceID: secretID,
		Params: map[string]any{"value_rotated": true},
	})
}

func (s *ModelProviderService) Create(ctx context.Context, in ModelProviderInput) (*ModelProvider, error) {
	if err := domain.ValidateModelProviderType(in.Type); err != nil {
		return nil, invalidArgument("type", err)
	}
	if in.Name == nil || (in.APIKey == nil && in.SecretID == nil) {
		return nil, invalidArgument("api_key", errors.New("name and one of api_key or secret_id are required"))
	}
	if in.BaseURL == nil {
		empty := ""
		in.BaseURL = &empty
	}
	n, err := normalizeProvider(in, true)
	if err != nil {
		return nil, err
	}
	var out *ModelProvider
	err = s.changeTx(ctx, func(q *sqlc.Queries, tx pgx.Tx, tenantID, userID string) error {
		allowed := []string{}
		if in.AllowedProjectIDs != nil {
			if allowed, err = checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs); err != nil {
				return err
			}
		}
		existing, err := q.ListModelProviders(ctx, tenantID)
		if err != nil {
			return err
		}
		for _, e := range existing {
			if e.Type == in.Type {
				return errs.New(errs.CodeConflict, "a model provider of this type already exists").WithDetails(map[string]any{"field": "type"})
			}
		}
		mode := domain.CredentialSubstitute
		if in.CredentialMode != nil {
			mode = *in.CredentialMode
		}
		if err := checkCredentialMode(ctx, q, tenantID, mode); err != nil {
			return err
		}
		providerID := ids.New(ids.ModelProvider)
		targetURL := domain.LegacyModelProviderEffectiveURL(in.Type, n.baseURL)
		targetDest, ok := domain.CredentialDestinationKey(targetURL)
		if !ok {
			return invalidArgument("base_url", errors.New("invalid base_url"))
		}
		var secretID string
		var key []byte
		if in.SecretID != nil {
			sec, err := apiKeySecret(ctx, q, tenantID, *in.SecretID)
			if err != nil {
				return err
			}
			if err := checkLegacySecretDestination(ctx, q, tenantID, userID, "", sec, targetURL); err != nil {
				return err
			}
			secretID = *in.SecretID
			if key, err = openSecretValue(s.box, tenantID, sec.ID, sec.ValueEnc, sec.BoundDestination, sec.AadVersion); err != nil {
				return fmt.Errorf("decrypt api key secret %s: %w", sec.ID, err)
			}
			defer clear(key)
			if sec.BoundDestination == "" {
				if err := q.SetSecretDestinationBinding(ctx, sqlc.SetSecretDestinationBindingParams{
					TenantID: tenantID, ID: sec.ID, BoundDestination: targetDest,
				}); err != nil {
					return err
				}
			}
		} else if secretID, err = s.newProviderKey(ctx, tx, q, tenantID, userID, in.Type, *in.APIKey, targetDest); err != nil {
			return err
		} else {
			key = []byte(*in.APIKey)
			defer clear(key)
		}
		legacyEnc, err := sealLegacyKey(s.box, tenantID, providerID, key)
		if err != nil {
			return err
		}
		p, err := q.CreateModelProvider(ctx, sqlc.CreateModelProviderParams{
			ID: providerID, TenantID: tenantID, Type: in.Type, Name: n.name, BaseUrl: n.baseURL,
			SecretID: text(secretID), AllowedProjectIds: allowed, Models: n.models,
			ApiKeyEnc: legacyEnc, ApiKeyLast4: secret.Last4(string(key)), CreatedBy: text(userID), CredentialMode: mode,
		})
		if err != nil {
			return conflictOr(err, "a model provider of this type already exists", "type")
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createModelProvider", ResourceType: "model_provider", ResourceID: p.ID,
			Params: map[string]any{
				"type": in.Type, "name": n.name, "base_url": n.baseURL, "models": len(in.Models),
				"secret_id": secretID, "allowed_project_ids": allowed, "credential_mode": mode,
			},
		}); err != nil {
			return err
		}
		if err := markLegacyProviderModelRestartRequiredTx(ctx, tx, q, tenantID, allowed); err != nil {
			return err
		}
		out, err = providerView(ctx, q, p)
		return err
	})
	return out, err
}

func (s *ModelProviderService) Update(ctx context.Context, id string, in ModelProviderInput) (*ModelProvider, error) {
	if in.TypePtr != nil {
		if err := domain.ValidateModelProviderType(*in.TypePtr); err != nil {
			return nil, invalidArgument("type", err)
		}
	}
	n, err := normalizeProvider(in, false)
	if err != nil {
		return nil, err
	}
	var out *ModelProvider
	err = s.changeTx(ctx, func(q *sqlc.Queries, tx pgx.Tx, tenantID, userID string) error {
		cur, err := q.GetModelProvider(ctx, sqlc.GetModelProviderParams{TenantID: tenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "model provider")
		}
		arg := sqlc.UpdateModelProviderParams{TenantID: tenantID, ID: id, Models: n.models}
		changed := map[string]any{}
		nextType := cur.Type
		if in.TypePtr != nil && *in.TypePtr != cur.Type {
			others, err := q.ListModelProviders(ctx, tenantID)
			if err != nil {
				return err
			}
			for _, e := range others {
				if e.ID != cur.ID && e.Type == *in.TypePtr {
					return errs.New(errs.CodeConflict, "a model provider of this type already exists").WithDetails(map[string]any{"field": "type"})
				}
			}
			nextType = *in.TypePtr
			arg.Type, changed["type"] = text(nextType), nextType
		}
		if in.Name != nil {
			arg.Name, changed["name"] = text(n.name), n.name
		}
		nextBaseURL := cur.BaseUrl
		if in.BaseURL != nil {
			nextBaseURL = n.baseURL
		}
		targetURL := domain.LegacyModelProviderEffectiveURL(nextType, nextBaseURL)
		targetDest, ok := domain.CredentialDestinationKey(targetURL)
		if !ok {
			return invalidArgument("base_url", errors.New("invalid base_url"))
		}
		destChanged := nextType != cur.Type || !sameModelProviderEndpoint(cur.Type, cur.BaseUrl, nextType, nextBaseURL)
		if destChanged {
			if in.APIKey == nil && in.SecretID == nil {
				return errs.New(errs.CodeCredentialRebindRequired, "changing a model provider destination requires providing a new api_key or independently bound secret_id").
					WithDetails(map[string]any{"fields": []string{"api_key"}, "reason": "destination_changed"})
			}
			if in.SecretID != nil && cur.SecretID.Valid && *in.SecretID == cur.SecretID.String {
				return errs.New(errs.CodeCredentialRebindRequired, "reusing the existing secret_id for a different destination is not allowed; provide a new api_key").
					WithDetails(map[string]any{"fields": []string{"api_key", "secret_id"}, "reason": "destination_changed"})
			}
		}
		if in.BaseURL != nil {
			arg.BaseUrl, changed["base_url"] = text(n.baseURL), n.baseURL
		}
		if n.models != nil {
			changed["models"] = len(in.Models)
		}
		if in.AllowedProjectIDs != nil {
			allowed, err := checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs)
			if err != nil {
				return err
			}
			arg.AllowedProjectIds, changed["allowed_project_ids"] = allowed, allowed
		}
		if in.CredentialMode != nil {
			if err := checkCredentialMode(ctx, q, tenantID, *in.CredentialMode); err != nil {
				return err
			}
			arg.CredentialMode, changed["credential_mode"] = text(*in.CredentialMode), *in.CredentialMode
		}
		switch {
		case in.SecretID != nil:
			sec, err := apiKeySecret(ctx, q, tenantID, *in.SecretID)
			if err != nil {
				return err
			}
			if err := checkLegacySecretDestination(ctx, q, tenantID, userID, cur.ID, sec, targetURL); err != nil {
				return err
			}
			key, err := openSecretValue(s.box, tenantID, sec.ID, sec.ValueEnc, sec.BoundDestination, sec.AadVersion)
			if err != nil {
				return fmt.Errorf("decrypt api key secret %s: %w", sec.ID, err)
			}
			defer clear(key)
			if sec.BoundDestination == "" {
				if err := q.SetSecretDestinationBinding(ctx, sqlc.SetSecretDestinationBindingParams{
					TenantID: tenantID, ID: sec.ID, BoundDestination: targetDest,
				}); err != nil {
					return err
				}
			}
			arg.ApiKeyEnc, err = sealLegacyKey(s.box, tenantID, id, key)
			if err != nil {
				return err
			}
			arg.ApiKeyLast4 = text(sec.Last4)
			arg.SecretID, changed["secret_id"] = text(*in.SecretID), *in.SecretID
		case in.APIKey != nil:
			createNewSecret := !cur.SecretID.Valid
			if cur.SecretID.Valid {
				sharedCount, err := q.CountProvidersUsingSecret(ctx, sqlc.CountProvidersUsingSecretParams{TenantID: tenantID, SecretID: cur.SecretID})
				if err != nil {
					return err
				}
				createNewSecret = destChanged && sharedCount > 1
			}
			if createNewSecret {
				secretID, err := s.newProviderKey(ctx, tx, q, tenantID, userID, nextType, *in.APIKey, targetDest)
				if err != nil {
					return err
				}
				arg.ApiKeyEnc, err = sealLegacyKey(s.box, tenantID, id, []byte(*in.APIKey))
				if err != nil {
					return err
				}
				arg.ApiKeyLast4 = text(secret.Last4(*in.APIKey))
				arg.SecretID, changed["api_key_changed"] = text(secretID), true
			} else {
				if err := s.rotateKey(ctx, tx, q, tenantID, cur.SecretID.String, *in.APIKey, targetDest); err != nil {
					return err
				}
				changed["api_key_changed"] = true
			}
		}
		p, err := q.UpdateModelProvider(ctx, arg)
		if err != nil {
			return conflictOr(err, "a model provider of this type already exists", "type")
		}
		typeChanged := p.Type != cur.Type
		modelsChanged := !providerModelsEqual(cur.Models, p.Models)
		projectsChanged := !slices.Equal(sortedUniqueStrings(cur.AllowedProjectIds), sortedUniqueStrings(p.AllowedProjectIds))
		credModeChanged := p.CredentialMode != cur.CredentialMode
		baseURLChanged := p.BaseUrl != cur.BaseUrl
		keyChanged := changed["api_key_changed"] == true || p.SecretID.String != cur.SecretID.String
		if baseURLChanged || keyChanged {
			changed["direct_fallback_changed"] = true
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelProvider", ResourceType: "model_provider", ResourceID: p.ID, Params: changed,
		}); err != nil {
			return err
		}
		involvesDirect := cur.CredentialMode == domain.CredentialDirect || p.CredentialMode == domain.CredentialDirect
		runtimeConfigChanged := typeChanged || modelsChanged || projectsChanged || credModeChanged ||
			(involvesDirect && (baseURLChanged || keyChanged))
		scope := mergeModelRestartProjectScope(cur.AllowedProjectIds, p.AllowedProjectIds)
		if runtimeConfigChanged {
			if err := markLegacyProviderModelRestartRequiredTx(ctx, tx, q, tenantID, scope); err != nil {
				return err
			}
		} else if !s.credentialProxyConfigured && (baseURLChanged || keyChanged) {
			if err := markDirectFallbackModelRestartRequiredTx(ctx, tx, q, tenantID, scope); err != nil {
				return err
			}
		}
		out, err = providerView(ctx, q, p)
		return err
	})
	return out, err
}

func (s *ModelProviderService) Delete(ctx context.Context, id string) error {
	return s.changeTx(ctx, func(q *sqlc.Queries, tx pgx.Tx, tenantID, _ string) error {
		cur, err := q.GetModelProvider(ctx, sqlc.GetModelProviderParams{TenantID: tenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "model provider")
		}
		n, err := q.DeleteModelProvider(ctx, sqlc.DeleteModelProviderParams{TenantID: tenantID, ID: id})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.NotFound("model provider")
		}
		if err := s.audit.Record(ctx, q, audit.Entry{Action: "deleteModelProvider", ResourceType: "model_provider", ResourceID: id}); err != nil {
			return err
		}
		return markLegacyProviderModelRestartRequiredTx(ctx, tx, q, tenantID, cur.AllowedProjectIds)
	})
}

func (s *ModelProviderService) MigrateLegacyKeys(ctx context.Context) (int, error) {
	if !s.box.Configured() {
		return 0, nil
	}
	var n int
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err := q.ListLegacyModelProviderKeys(ctx)
		if err != nil {
			return err
		}
		for _, p := range rows {
			key, err := s.box.Open(p.ApiKeyEnc, legacyKeyPurpose(p.TenantID, p.ID))
			if err != nil {
				return fmt.Errorf("decrypt api key of %s: %w", p.ID, err)
			}
			boundDest, _ := domain.CredentialDestinationKey(domain.LegacyModelProviderEffectiveURL(p.Type, p.BaseUrl))
			keyVal := string(key)
			clear(key)
			sec, err := createBoundProviderSecret(ctx, q, s.box, p.TenantID, providerKeyName(p.Type), keyVal, boundDest, p.CreatedBy.String)
			if err != nil {
				return fmt.Errorf("migrate api key of %s: %w", p.ID, err)
			}
			if err := q.SetModelProviderSecret(ctx, sqlc.SetModelProviderSecretParams{TenantID: p.TenantID, ID: p.ID, SecretID: text(sec.ID)}); err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID: p.TenantID, ActorType: audit.ActorSystem, ActorID: "migration", Action: "migrateModelProviderKey",
				ResourceType: "model_provider", ResourceID: p.ID, Params: map[string]any{"secret_id": sec.ID},
			}); err != nil {
				return err
			}
			n++
		}
		missing, err := q.ListModelProvidersMissingLegacyKeys(ctx)
		if err != nil {
			return err
		}
		for _, p := range missing {
			key, err := openSecretValue(s.box, p.TenantID, p.SecretID.String, p.KeyEnc, p.KeyBoundDestination, p.KeyAadVersion)
			if err != nil {
				return fmt.Errorf("decrypt api key secret of %s: %w", p.ID, err)
			}
			enc, err := sealLegacyKey(s.box, p.TenantID, p.ID, key)
			if err != nil {
				return err
			}
			if err := q.SetModelProviderLegacyKey(ctx, sqlc.SetModelProviderLegacyKeyParams{
				TenantID: p.TenantID, ID: p.ID, ApiKeyEnc: enc, ApiKeyLast4: secret.Last4(string(key)),
			}); err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID: p.TenantID, ActorType: audit.ActorSystem, ActorID: "migration", Action: "repairModelProviderLegacyKey",
				ResourceType: "model_provider", ResourceID: p.ID,
			}); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("migrate model provider keys: %w", err)
	}
	return n, nil
}

func secretDeliveryReadiness(opts lifecycle.ConfigOptions) domain.SecretDeliveryReadiness {
	return domain.SecretDeliveryReadiness{
		UserIsolation:        opts.UserIsolation,
		RuntimeIdentityReady: opts.RuntimeIdentityReady,
		SecretInjectionReady: opts.SecretInjectionReady,
		T3EphemeralReady:     opts.T3EphemeralReady,
	}
}

type serviceBatchExecCaptureDBTX struct {
	batch *pgx.Batch
	count int
}

func (c *serviceBatchExecCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.batch.Queue(sql, args...)
	c.count++
	return pgconn.CommandTag{}, nil
}

func (c *serviceBatchExecCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.batch.Queue(sql, args...)
	return nil, errServiceBatchQueued
}

func (c *serviceBatchExecCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.batch.Queue(sql, args...)
	return serviceBatchCaptureRow{}
}

func buildTenantProviderStateFromRows(
	rows []sqlc.TenantProvider,
	agents []sqlc.AgentDefinition,
	taRows []sqlc.TenantAgent,
) (tenantProviderState, preloadedAgentCatalogRows, error) {
	byKey := make(map[string]sqlc.TenantProvider, len(rows))
	for _, r := range rows {
		byKey[providerKey(r.Driver, r.AcpKey)] = r
	}
	taByAgent := make(map[string]sqlc.TenantAgent, len(taRows))
	for _, ta := range taRows {
		taByAgent[ta.AgentID] = ta
	}
	var acpList []tenantACPState
	for _, a := range agents {
		if a.Kind != domain.AgentKindACP {
			continue
		}
		spec, err := ACPSpecOf(a)
		if err != nil {
			return tenantProviderState{}, preloadedAgentCatalogRows{}, err
		}
		if spec == nil {
			continue
		}
		st := tenantACPState{agent: a, spec: *spec}
		tp, hasTP := byKey[providerKey(domain.ProviderDriverACPRegistry, a.Key)]
		ta, hasTA := taByAgent[a.ID]
		st.enabled, st.configured, st.updatedAt = resolveTenantACPEnablement(tp, hasTP, ta, hasTA)
		if hasTP {
			st.protocolOverride = tp.RouteProtocolOverride
			st.defaultModel = tp.DefaultModel
		}
		acpList = append(acpList, st)
	}
	return tenantProviderState{
		hasRows:   len(rows) > 0,
		byKey:     byKey,
		acpAgents: acpList,
	}, preloadedAgentCatalogRows{agents: agents, tenantAgents: taRows}, nil
}

func (s *ModelProviderService) instanceConfigPooled(
	ctx context.Context,
	pool *pgxpool.Pool,
	inst sqlc.AgentInstance,
	opts lifecycle.ConfigOptions,
	readiness domain.SecretDeliveryReadiness,
	cfg *runtimeagent.ConfigRequest,
) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer conn.Release()

	pgxConn := conn.Conn()
	committed := false
	defer func() {
		if !committed {
			cleanupPooledTxConn(ctx, pgxConn)
		}
	}()

	isEphemeral := domain.IsEphemeral(inst.DataClass)
	hasProject := inst.ProjectID != ""

	s1 := &pgx.Batch{}
	s1.Queue("begin")
	s1.Queue(instanceAccessSetScopeSQL, inst.TenantID, "", "")
	s1CapQ := sqlc.New(&serviceBatchCaptureDBTX{batch: s1})
	_, _ = s1CapQ.GetTenantSecurityPolicy(ctx, inst.TenantID)
	_, _ = s1CapQ.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	_, _ = s1CapQ.ListTenantProviders(ctx, inst.TenantID)
	_, _ = s1CapQ.ListAgentDefinitions(ctx)
	_, _ = s1CapQ.ListTenantAgents(ctx, inst.TenantID)
	_, _ = s1CapQ.GetPlatformProviderPolicy(ctx)
	_, _ = s1CapQ.ListInstanceSecretBindings(ctx, sqlc.ListInstanceSecretBindingsParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	_, _ = s1CapQ.ListInstanceModelRoutes(ctx, inst.TenantID)
	if hasProject {
		_, _ = s1CapQ.GetProjectModelGatewayDefaults(ctx, sqlc.GetProjectModelGatewayDefaultsParams{TenantID: inst.TenantID, ID: inst.ProjectID})
	}
	if isEphemeral {
		_, _ = s1CapQ.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	}

	s1BR := pgxConn.SendBatch(ctx, s1)
	if _, err := s1BR.Exec(); err != nil {
		_ = s1BR.Close()
		return fmt.Errorf("begin tx: %w", err)
	}
	if _, err := s1BR.Exec(); err != nil {
		_ = s1BR.Close()
		return fmt.Errorf("set scope: %w", err)
	}
	s1RepQ := sqlc.New(&serviceBatchReplayDBTX{br: s1BR})
	rawPolicy, err := s1RepQ.GetTenantSecurityPolicy(ctx, inst.TenantID)
	if err != nil {
		_ = s1BR.Close()
		return err
	}
	onPool, err := s1RepQ.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		_ = s1BR.Close()
		return err
	}
	tpRows, err := s1RepQ.ListTenantProviders(ctx, inst.TenantID)
	if err != nil {
		_ = s1BR.Close()
		return err
	}
	agentDefs, err := s1RepQ.ListAgentDefinitions(ctx)
	if err != nil {
		_ = s1BR.Close()
		return err
	}
	taRows, err := s1RepQ.ListTenantAgents(ctx, inst.TenantID)
	if err != nil {
		_ = s1BR.Close()
		return err
	}
	rawPlatProviderPolicy, err := s1RepQ.GetPlatformProviderPolicy(ctx)
	if err != nil {
		_ = s1BR.Close()
		return err
	}
	secretRows, err := s1RepQ.ListInstanceSecretBindings(ctx, sqlc.ListInstanceSecretBindingsParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		_ = s1BR.Close()
		return err
	}
	routeGroups, err := s1RepQ.ListInstanceModelRoutes(ctx, inst.TenantID)
	if err != nil {
		_ = s1BR.Close()
		return err
	}
	var projDef domain.ModelGatewayDefaultModels
	if hasProject {
		rawProj, perr := s1RepQ.GetProjectModelGatewayDefaults(ctx, sqlc.GetProjectModelGatewayDefaultsParams{TenantID: inst.TenantID, ID: inst.ProjectID})
		if perr != nil && !errors.Is(perr, pgx.ErrNoRows) {
			_ = s1BR.Close()
			return perr
		}
		if perr == nil {
			if parsed, derr := domain.ParseModelGatewayDefaultModels(rawProj); derr == nil {
				projDef = parsed
			}
		}
	}
	var (
		hasEvalLease bool
		evalTrialID  string
	)
	if isEphemeral {
		lease, lerr := s1RepQ.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
			_ = s1BR.Close()
			return lerr
		}
		if lerr == nil && lease.OwnerKind == domain.EphemeralOwnerAgentEval {
			hasEvalLease = true
			evalTrialID = lease.OwnerRefID
		}
	}
	if err := s1BR.Close(); err != nil {
		return err
	}

	policy, err := domain.ParseSecurityPolicy(rawPolicy)
	if err != nil {
		return err
	}
	platProviderPolicy, err := domain.ParsePlatformProviderPolicy(rawPlatProviderPolicy)
	if err != nil {
		return err
	}
	providerState, _, err := buildTenantProviderStateFromRows(tpRows, agentDefs, taRows)
	if err != nil {
		return err
	}
	effPersonal := domain.EffectivePersonalLoginDrivers(platProviderPolicy, policy.ProviderPolicySwitches)

	source := domain.InstanceModelSourceFor(policy, s.gatewayEnabled, opts.Substitute && opts.ModelGateway)
	cfg.ModelGatewayOnly = source != domain.ModelSourceProviders
	cfg.ModelGatewayUnavailable = source == domain.ModelSourceNone
	cfg.AllowUnroutedMemberModelEnv = cfg.ModelGatewayOnly && !policy.AllModelEnvManaged()
	cfg.EntryModelEnv = opts.ProviderHotReload && cfg.ModelGatewayOnly

	needRoutes := cfg.ModelGatewayOnly && (source == domain.ModelSourceGateway || (policy.InstanceModelGateway && !policy.AllModelEnvManaged()))
	var (
		allowedGroups []parsedProjectRouteGroup
		providerIDs   []string
	)
	if needRoutes {
		allowedGroups, providerIDs, err = parseProjectRouteGroups(routeGroups, inst.ProjectID)
		if err != nil {
			return err
		}
	}
	needEvalTrial := needRoutes && hasEvalLease
	needLegacyProviders := !cfg.ModelGatewayOnly
	needSecretHelpers := readiness.CanDeliverInstanceSecrets() && len(secretRows) > 0

	var (
		routeProviders []sqlc.ListModelRouteProvidersRow
		routeEntries   []sqlc.ListModelRouteCatalogEntriesRow
		routeAccounts  []sqlc.ListModelRouteAccountsRow
		evalTrial      sqlc.EvalTrial
		hasEvalTrial   bool
		legacyRows     []sqlc.ListModelProvidersWithKeysRow
		platSettings   sqlc.PlatformSetting
		mcpRows        []sqlc.McpServer
		ownerRole      string
	)
	if len(providerIDs) > 0 || needEvalTrial || needLegacyProviders || needSecretHelpers {
		s2 := &pgx.Batch{}
		s2CapQ := sqlc.New(&serviceBatchCaptureDBTX{batch: s2})
		if len(providerIDs) > 0 {
			_, _ = s2CapQ.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: inst.TenantID, ProviderIds: providerIDs})
			_, _ = s2CapQ.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: inst.TenantID, ProviderIds: providerIDs})
			_, _ = s2CapQ.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{TenantID: inst.TenantID, ProviderIds: providerIDs})
		}
		if needEvalTrial {
			_, _ = s2CapQ.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: inst.TenantID, ID: evalTrialID})
		}
		if needLegacyProviders {
			_, _ = s2CapQ.ListModelProvidersWithKeys(ctx, inst.TenantID)
		}
		if needSecretHelpers {
			_, _ = s2CapQ.GetPlatformSettings(ctx)
			_, _ = s2CapQ.ListMcpServers(ctx, inst.TenantID)
			_, _ = s2CapQ.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: inst.OwnerID})
		}
		s2BR := pgxConn.SendBatch(ctx, s2)
		s2RepQ := sqlc.New(&serviceBatchReplayDBTX{br: s2BR})
		if len(providerIDs) > 0 {
			if routeProviders, err = s2RepQ.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: inst.TenantID, ProviderIds: providerIDs}); err != nil {
				_ = s2BR.Close()
				return err
			}
			if routeEntries, err = s2RepQ.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: inst.TenantID, ProviderIds: providerIDs}); err != nil {
				_ = s2BR.Close()
				return err
			}
			if routeAccounts, err = s2RepQ.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{TenantID: inst.TenantID, ProviderIds: providerIDs}); err != nil {
				_ = s2BR.Close()
				return err
			}
		}
		if needEvalTrial {
			evalTrial, err = s2RepQ.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: inst.TenantID, ID: evalTrialID})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				_ = s2BR.Close()
				return err
			}
			hasEvalTrial = err == nil
		}
		if needLegacyProviders {
			if legacyRows, err = s2RepQ.ListModelProvidersWithKeys(ctx, inst.TenantID); err != nil {
				_ = s2BR.Close()
				return err
			}
		}
		if needSecretHelpers {
			if platSettings, err = s2RepQ.GetPlatformSettings(ctx); err != nil {
				_ = s2BR.Close()
				return err
			}
			if mcpRows, err = s2RepQ.ListMcpServers(ctx, inst.TenantID); err != nil {
				_ = s2BR.Close()
				return err
			}
			ownerRole, err = s2RepQ.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: inst.OwnerID})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				_ = s2BR.Close()
				return err
			}
			if errors.Is(err, pgx.ErrNoRows) {
				ownerRole = ""
			}
		}
		if err := s2BR.Close(); err != nil {
			return err
		}
	}

	var (
		routes                  instanceGatewayRoutes
		allowedGatewayProtocols map[string]bool
		warnings                []map[string]any
		auditEntries            []audit.Entry
	)
	if cfg.ModelGatewayOnly {
		if needRoutes {
			assembled := assembleProjectGatewayRoutes(
				allowedGroups, inst.ProjectID, instanceGatewayProtocols,
				routeProviders, routeEntries, routeAccounts,
				policy.ModelGatewayDefaultModels, projDef,
			)
			if hasEvalTrial {
				assembled = filterInstanceGatewayRoutesForEvalArm(assembled, evalTrial.RouteGroupID, evalTrial.RequestedModel)
			}
			if source == domain.ModelSourceGateway {
				routes = assembled
				cfg.ManagedModelTypes = routes.managedTypes()
			} else {
				cfg.ManagedModelTypes = assembled.managedTypes()
			}
		}
		providerPol := buildInstanceProviderPolicy(providerState, effPersonal, routes.availableProtocols(), onPool)
		cfg.PersonalLoginDrivers = providerPol.personalLoginDrivers
		if providerPol.enforced {
			cfg.DriverPolicyEnforced = true
			cfg.DriverPolicies = providerPol.driverPolicies
			allowedGatewayProtocols = providerPol.neededProtocols
		}
		if len(providerPol.poolDisabledDrivers) > 0 {
			warnings = append(warnings, poolGVisorIncompatibleWarning(providerPol.poolDisabledDrivers))
		}
		if source == domain.ModelSourceGateway {
			cfg.ModelProviders = append(cfg.ModelProviders, routes.entriesForProtocols(allowedGatewayProtocols)...)
		}
		routes.applyEnvForProtocols(cfg.Env, allowedGatewayProtocols)
		if providerPol.enforced {
			warnings = append(warnings, routes.missingDriverWarnings(source, providerPol.warnTargets)...)
		} else {
			warnings = append(warnings, routes.missingBuiltinWarnings(source)...)
		}
	} else {
		directAllowed := policy.AllowDirectModelKeys && readiness.CanDeliverDirectProviderSecrets() && !onPool
		type deliverableRow struct {
			row      sqlc.ListModelProvidersWithKeysRow
			delivery string
			models   []adapter.Model
		}
		deliverable := make([]deliverableRow, 0, len(legacyRows))
		availableTypes := make([]string, 0, len(legacyRows))
		for _, r := range legacyRows {
			if !domain.ProjectAllowed(r.AllowedProjectIds, inst.ProjectID) ||
				!domain.ProjectAllowed(r.KeyAllowedProjectIds, inst.ProjectID) {
				continue
			}
			delivery := domain.ModelProviderDelivery(r.CredentialMode, opts.Substitute, directAllowed)
			if delivery == domain.DeliverNone {
				continue
			}
			if delivery == domain.DeliverSubstitute && !slices.Contains(cfg.ManagedModelTypes, r.Type) {
				cfg.ManagedModelTypes = append(cfg.ManagedModelTypes, r.Type)
			}
			var models []adapter.Model
			if err := json.Unmarshal(r.Models, &models); err != nil {
				return fmt.Errorf("decode models of %s: %w", r.ID, err)
			}
			deliverable = append(deliverable, deliverableRow{row: r, delivery: delivery, models: models})
			availableTypes = append(availableTypes, r.Type)
		}
		availableProtocols := protocolsFromProviderTypes(availableTypes)
		providerPol := buildInstanceProviderPolicy(providerState, effPersonal, availableProtocols, onPool)
		cfg.PersonalLoginDrivers = providerPol.personalLoginDrivers
		var neededTypes map[string]bool
		if providerPol.enforced {
			cfg.DriverPolicyEnforced = true
			cfg.DriverPolicies = providerPol.driverPolicies
			neededTypes = providerTypesFromProtocols(providerPol.neededProtocols)
			for _, t := range providerPol.warnTargets {
				if t.protocol != "" && !slices.Contains(availableProtocols, t.protocol) {
					warnings = append(warnings, noModelRouteWarning(t.agentKey, t.protocol, noModelRouteNoRouteGroup))
				}
			}
		}
		if len(providerPol.poolDisabledDrivers) > 0 {
			warnings = append(warnings, poolGVisorIncompatibleWarning(providerPol.poolDisabledDrivers))
		}
		used := make([]string, 0, len(deliverable))
		for _, d := range deliverable {
			if neededTypes != nil && !neededTypes[d.row.Type] {
				continue
			}
			r := d.row
			if d.delivery == domain.DeliverSubstitute {
				cfg.ModelProviders = append(cfg.ModelProviders, adapter.ModelProvider{ID: r.ID, Substitute: true, Type: r.Type, Models: d.models})
				continue
			}
			if !readiness.CanDeliverDirectProviderSecrets() {
				continue
			}
			var key []byte
			if r.SecretID.Valid {
				if !domain.BoundDestinationAllowsURL(r.KeyBoundDestination, domain.LegacyModelProviderEffectiveURL(r.Type, r.BaseUrl), false) {
					continue
				}
				key, err = openSecretValue(s.box, r.TenantID, r.SecretID.String, r.KeyEnc, r.KeyBoundDestination, r.KeyAadVersion)
			} else {
				key, err = s.box.Open(r.ApiKeyEnc, legacyKeyPurpose(r.TenantID, r.ID))
			}
			if err != nil {
				return fmt.Errorf("decrypt api key of %s: %w", r.ID, err)
			}
			cfg.ModelProviders = append(cfg.ModelProviders, adapter.ModelProvider{
				ID: r.ID, Type: r.Type, BaseURL: r.BaseUrl, APIKey: string(key), Models: d.models,
			})
			clear(key)
			used = append(used, r.ID)
		}
		if len(used) > 0 {
			auditEntries = append(auditEntries, audit.Entry{
				TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "useModelProviderKeys",
				ResourceType: "instance", ResourceID: inst.ID, Params: map[string]any{"model_provider_ids": used},
			})
		}
	}
	if policy.AllModelEnvManaged() {
		cfg.ManagedModelTypes = slices.Clone(domain.ModelProviderTypes)
	} else {
		slices.Sort(cfg.ManagedModelTypes)
	}

	var (
		secrets   []runtimeagent.Secret
		secretIDs []string
		skipped   []string
	)
	if !readiness.CanDeliverInstanceSecrets() {
		for _, r := range secretRows {
			skipped = append(skipped, r.ID)
		}
	} else if len(secretRows) > 0 {
		envSet, err := domain.ParseSecretEnvSettings(platSettings.SecretEnv)
		if err != nil {
			return err
		}
		gwSecrets, err := gatewayMcpSecretSetFromRows(mcpRows)
		if err != nil {
			return err
		}
		ownerIsProjectMember := ownerRole != ""
		for _, r := range secretRows {
			if !usableForWithGateway(inst, r, gwSecrets, ownerIsProjectMember) || (r.Type == domain.SecretTypeEnv && domain.ValidEnvNameAllowing(r.EnvName, envSet.BindableT3CodeEnvNames) != nil) {
				skipped = append(skipped, r.ID)
				continue
			}
			value, err := openSecretValue(s.box, r.TenantID, r.ID, r.ValueEnc, r.BoundDestination, r.AadVersion)
			if err != nil {
				return fmt.Errorf("decrypt secret %s: %w", r.ID, err)
			}
			secrets = append(secrets, runtimeagent.Secret{FileName: r.FileName, EnvName: r.EnvName, Value: string(value)})
			clear(value)
			secretIDs = append(secretIDs, r.ID)
		}
	}
	withheld := withholdModelEnv(policy, secrets)
	cfg.Secrets = secrets

	if readiness.CanDeliverT3SecretStoreKey() && s.box != nil && s.box.Configured() {
		t3Key, err := deriveInstanceT3SecretStoreKey(s.box, inst)
		if err != nil {
			return err
		}
		auditEntries = append(auditEntries, audit.Entry{
			TenantID:     inst.TenantID,
			ActorType:    audit.ActorSystem,
			ActorID:      "lifecycle",
			Action:       "useInstanceSecretStoreKey",
			ResourceType: "instance",
			ResourceID:   inst.ID,
			Params: map[string]any{
				"operation":   "derive",
				"key_version": t3SecretStoreActiveKeyVersion,
			},
		})
		cfg.T3SecretStoreKey = t3Key
	}
	if len(routes.RouteGroupIDs) > 0 {
		entries := routes.entriesForProtocols(allowedGatewayProtocols)
		if len(entries) > 0 {
			protocols := make([]string, 0, len(entries))
			for _, e := range entries {
				protocols = append(protocols, e.Gateway)
			}
			auditEntries = append(auditEntries, audit.Entry{
				TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "useModelGatewayRoutes",
				ResourceType: "instance", ResourceID: inst.ID,
				Params: map[string]any{"route_group_ids": routes.RouteGroupIDs, "protocols": protocols},
			})
		}
	}
	if len(secretIDs) > 0 || len(skipped) > 0 {
		params := map[string]any{"secret_ids": secretIDs, "skipped_secret_ids": skipped}
		if len(withheld) > 0 {
			params["withheld_env_names"] = withheld
		}
		auditEntries = append(auditEntries, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "useInstanceSecrets",
			ResourceType: "instance", ResourceID: inst.ID, Params: params,
		})
	}

	s3 := &pgx.Batch{}
	capExec := &serviceBatchExecCaptureDBTX{batch: s3}
	capExecQ := sqlc.New(capExec)
	for _, w := range warnings {
		if err := lifecycle.EmitInstanceWarning(ctx, capExecQ, inst, w); err != nil {
			return err
		}
	}
	if len(auditEntries) > 0 {
		if err := s.audit.RecordBatch(ctx, capExecQ, auditEntries); err != nil {
			return err
		}
	}
	s3.Queue("commit")

	s3BR := pgxConn.SendBatch(ctx, s3)
	for range capExec.count {
		if _, err := s3BR.Exec(); err != nil {
			_ = s3BR.Close()
			return err
		}
	}
	tag, commitErr := s3BR.Exec()
	closeErr := s3BR.Close()
	if commitErr != nil {
		return fmt.Errorf("commit tx: %w", commitErr)
	}
	if tag.String() == "ROLLBACK" {
		return fmt.Errorf("commit tx: %w", pgx.ErrTxCommitRollback)
	}
	if tag.String() != "COMMIT" {
		return fmt.Errorf("commit tx: unexpected command tag %q", tag.String())
	}
	if closeErr != nil {
		return fmt.Errorf("close batch: %w", closeErr)
	}
	committed = true
	return nil
}

func (s *ModelProviderService) InstanceConfig(ctx context.Context, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) (runtimeagent.ConfigRequest, error) {
	readiness := secretDeliveryReadiness(opts)
	cfg := runtimeagent.ConfigRequest{
		Env: map[string]string{}, ManagedPolicy: opts.ManagedPolicy,
		ImageCLIVersions: opts.ImageManifest.ImageCLIInventory(),
	}
	if pool := storePool(s.store); pool != nil {
		if err := s.instanceConfigPooled(ctx, pool, inst, opts, readiness, &cfg); err != nil {
			return runtimeagent.ConfigRequest{}, fmt.Errorf("instance %s config: %w", inst.ID, err)
		}
		return cfg, nil
	}
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		rawPolicy, err := q.GetTenantSecurityPolicy(ctx, inst.TenantID)
		if err != nil {
			return err
		}
		policy, err := domain.ParseSecurityPolicy(rawPolicy)
		if err != nil {
			return err
		}
		var routes instanceGatewayRoutes
		var used []string
		var allowedGatewayProtocols map[string]bool
		source := domain.InstanceModelSourceFor(policy, s.gatewayEnabled, opts.Substitute && opts.ModelGateway)
		onPool, err := q.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if err != nil {
			return err
		}
		cfg.ModelGatewayOnly = source != domain.ModelSourceProviders
		cfg.ModelGatewayUnavailable = source == domain.ModelSourceNone
		cfg.AllowUnroutedMemberModelEnv = cfg.ModelGatewayOnly && !policy.AllModelEnvManaged()
		cfg.EntryModelEnv = opts.ProviderHotReload && cfg.ModelGatewayOnly
		if cfg.ModelGatewayOnly {
			if source == domain.ModelSourceGateway {
				if routes, err = listInstanceGatewayRoutes(ctx, q, inst); err != nil {
					return err
				}
				cfg.ManagedModelTypes = routes.managedTypes()
			} else if policy.InstanceModelGateway && !policy.AllModelEnvManaged() {
				configuredRoutes, err := listInstanceGatewayRoutes(ctx, q, inst)
				if err != nil {
					return err
				}
				cfg.ManagedModelTypes = configuredRoutes.managedTypes()
			}
			providerPol, err := resolveInstanceProviderPolicy(ctx, q, inst.TenantID, routes.availableProtocols(), onPool)
			if err != nil {
				return err
			}
			cfg.PersonalLoginDrivers = providerPol.personalLoginDrivers
			if providerPol.enforced {
				cfg.DriverPolicyEnforced = true
				cfg.DriverPolicies = providerPol.driverPolicies
				allowedGatewayProtocols = providerPol.neededProtocols
			}
			if len(providerPol.poolDisabledDrivers) > 0 {
				if err := lifecycle.EmitInstanceWarning(ctx, q, inst, poolGVisorIncompatibleWarning(providerPol.poolDisabledDrivers)); err != nil {
					return err
				}
			}
			if source == domain.ModelSourceGateway {
				cfg.ModelProviders = append(cfg.ModelProviders, routes.entriesForProtocols(allowedGatewayProtocols)...)
			}
			routes.applyEnvForProtocols(cfg.Env, allowedGatewayProtocols)
			var warnings []map[string]any
			if providerPol.enforced {
				warnings = routes.missingDriverWarnings(source, providerPol.warnTargets)
			} else {
				warnings = routes.missingBuiltinWarnings(source)
			}
			for _, w := range warnings {
				if err := lifecycle.EmitInstanceWarning(ctx, q, inst, w); err != nil {
					return err
				}
			}
		} else {
			rows, err := q.ListModelProvidersWithKeys(ctx, inst.TenantID)
			if err != nil {
				return err
			}
			directAllowed := policy.AllowDirectModelKeys && readiness.CanDeliverDirectProviderSecrets() && !onPool
			type deliverableRow struct {
				row      sqlc.ListModelProvidersWithKeysRow
				delivery string
				models   []adapter.Model
			}
			deliverable := make([]deliverableRow, 0, len(rows))
			availableTypes := make([]string, 0, len(rows))
			for _, r := range rows {
				if !domain.ProjectAllowed(r.AllowedProjectIds, inst.ProjectID) ||
					!domain.ProjectAllowed(r.KeyAllowedProjectIds, inst.ProjectID) {
					continue
				}
				delivery := domain.ModelProviderDelivery(r.CredentialMode, opts.Substitute, directAllowed)
				if delivery == domain.DeliverNone {
					continue
				}
				if delivery == domain.DeliverSubstitute && !slices.Contains(cfg.ManagedModelTypes, r.Type) {
					cfg.ManagedModelTypes = append(cfg.ManagedModelTypes, r.Type)
				}
				var models []adapter.Model
				if err := json.Unmarshal(r.Models, &models); err != nil {
					return fmt.Errorf("decode models of %s: %w", r.ID, err)
				}
				deliverable = append(deliverable, deliverableRow{row: r, delivery: delivery, models: models})
				availableTypes = append(availableTypes, r.Type)
			}
			availableProtocols := protocolsFromProviderTypes(availableTypes)
			providerPol, err := resolveInstanceProviderPolicy(ctx, q, inst.TenantID, availableProtocols, onPool)
			if err != nil {
				return err
			}
			cfg.PersonalLoginDrivers = providerPol.personalLoginDrivers
			var neededTypes map[string]bool
			if providerPol.enforced {
				cfg.DriverPolicyEnforced = true
				cfg.DriverPolicies = providerPol.driverPolicies
				neededTypes = providerTypesFromProtocols(providerPol.neededProtocols)
				for _, t := range providerPol.warnTargets {
					if t.protocol != "" && !slices.Contains(availableProtocols, t.protocol) {
						if err := lifecycle.EmitInstanceWarning(ctx, q, inst, noModelRouteWarning(t.agentKey, t.protocol, noModelRouteNoRouteGroup)); err != nil {
							return err
						}
					}
				}
			}
			if len(providerPol.poolDisabledDrivers) > 0 {
				if err := lifecycle.EmitInstanceWarning(ctx, q, inst, poolGVisorIncompatibleWarning(providerPol.poolDisabledDrivers)); err != nil {
					return err
				}
			}
			used = make([]string, 0, len(deliverable))
			for _, d := range deliverable {
				if neededTypes != nil && !neededTypes[d.row.Type] {
					continue
				}
				r := d.row
				if d.delivery == domain.DeliverSubstitute {
					cfg.ModelProviders = append(cfg.ModelProviders, adapter.ModelProvider{ID: r.ID, Substitute: true, Type: r.Type, Models: d.models})
					continue
				}
				if !readiness.CanDeliverDirectProviderSecrets() {
					continue
				}
				var key []byte
				var err error
				if r.SecretID.Valid {
					if !domain.BoundDestinationAllowsURL(r.KeyBoundDestination, domain.LegacyModelProviderEffectiveURL(r.Type, r.BaseUrl), false) {
						continue
					}
					key, err = openSecretValue(s.box, r.TenantID, r.SecretID.String, r.KeyEnc, r.KeyBoundDestination, r.KeyAadVersion)
				} else {
					key, err = s.box.Open(r.ApiKeyEnc, legacyKeyPurpose(r.TenantID, r.ID))
				}
				if err != nil {
					return fmt.Errorf("decrypt api key of %s: %w", r.ID, err)
				}
				cfg.ModelProviders = append(cfg.ModelProviders, adapter.ModelProvider{
					ID: r.ID, Type: r.Type, BaseURL: r.BaseUrl, APIKey: string(key), Models: d.models,
				})
				used = append(used, r.ID)
			}
			if len(used) > 0 {
				if err := s.audit.Record(ctx, q, audit.Entry{
					TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "useModelProviderKeys",
					ResourceType: "instance", ResourceID: inst.ID, Params: map[string]any{"model_provider_ids": used},
				}); err != nil {
					return err
				}
			}
		}
		if policy.AllModelEnvManaged() {
			cfg.ManagedModelTypes = slices.Clone(domain.ModelProviderTypes)
		} else {
			slices.Sort(cfg.ManagedModelTypes)
		}
		secrets, secretIDs, skipped, err := instanceSecrets(ctx, q, s.box, inst, readiness)
		if err != nil {
			return err
		}
		withheld := withholdModelEnv(policy, secrets)
		cfg.Secrets = secrets
		if readiness.CanDeliverT3SecretStoreKey() && s.box != nil && s.box.Configured() {
			t3Key, err := deriveInstanceT3SecretStoreKey(s.box, inst)
			if err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID:     inst.TenantID,
				ActorType:    audit.ActorSystem,
				ActorID:      "lifecycle",
				Action:       "useInstanceSecretStoreKey",
				ResourceType: "instance",
				ResourceID:   inst.ID,
				Params: map[string]any{
					"operation":   "derive",
					"key_version": t3SecretStoreActiveKeyVersion,
				},
			}); err != nil {
				return err
			}
			cfg.T3SecretStoreKey = t3Key
		}
		if len(routes.RouteGroupIDs) > 0 {
			entries := routes.entriesForProtocols(allowedGatewayProtocols)
			if len(entries) > 0 {
				protocols := make([]string, 0, len(entries))
				for _, e := range entries {
					protocols = append(protocols, e.Gateway)
				}
				if err := s.audit.Record(ctx, q, audit.Entry{
					TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "useModelGatewayRoutes",
					ResourceType: "instance", ResourceID: inst.ID,
					Params: map[string]any{"route_group_ids": routes.RouteGroupIDs, "protocols": protocols},
				}); err != nil {
					return err
				}
			}
		}
		if len(secretIDs) == 0 && len(skipped) == 0 {
			return nil
		}
		params := map[string]any{"secret_ids": secretIDs, "skipped_secret_ids": skipped}
		if len(withheld) > 0 {
			params["withheld_env_names"] = withheld
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "useInstanceSecrets",
			ResourceType: "instance", ResourceID: inst.ID, Params: params,
		})
	})
	if err != nil {
		return runtimeagent.ConfigRequest{}, fmt.Errorf("instance %s config: %w", inst.ID, err)
	}
	return cfg, nil
}

const t3SecretStoreActiveKeyVersion = 1

type t3SecretStorePreviousKey struct {
	Version int    `json:"version"`
	Key     string `json:"key"`
}

type t3SecretStoreKeyPayload struct {
	Version      int                        `json:"version"`
	InstanceID   string                     `json:"instanceId"`
	Key          string                     `json:"key"`
	PreviousKeys []t3SecretStorePreviousKey `json:"previousKeys,omitempty"`
}

func deriveVersionedT3SecretStoreKey(masterKey []byte, instanceID string, version int) ([]byte, error) {
	info := fmt.Sprintf("opengent:t3-secret-store:v%d:%s", version, instanceID)
	return hkdf.Key(sha256.New, masterKey, nil, info, 32)
}

func buildInstanceT3SecretStoreKeyPayload(masterKey []byte, instanceID string, activeVersion int) (string, error) {
	if activeVersion < 1 {
		return "", fmt.Errorf("invalid t3 secret store key version %d", activeVersion)
	}
	activeKey, err := deriveVersionedT3SecretStoreKey(masterKey, instanceID, activeVersion)
	if err != nil {
		return "", fmt.Errorf("derive t3 secret store key: %w", err)
	}
	var previous []t3SecretStorePreviousKey
	for v := 1; v < activeVersion; v++ {
		prevKey, err := deriveVersionedT3SecretStoreKey(masterKey, instanceID, v)
		if err != nil {
			return "", fmt.Errorf("derive previous t3 secret store key v%d: %w", v, err)
		}
		previous = append(previous, t3SecretStorePreviousKey{
			Version: v,
			Key:     base64.StdEncoding.EncodeToString(prevKey),
		})
	}
	payload, err := json.Marshal(t3SecretStoreKeyPayload{
		Version:      activeVersion,
		InstanceID:   instanceID,
		Key:          base64.StdEncoding.EncodeToString(activeKey),
		PreviousKeys: previous,
	})
	if err != nil {
		return "", fmt.Errorf("encode t3 secret store key: %w", err)
	}
	return string(payload), nil
}

func deriveInstanceT3SecretStoreKey(box *secret.Box, inst sqlc.AgentInstance) (string, error) {
	if box == nil || !box.Configured() {
		return "", secret.ErrNotConfigured
	}
	rootKey, err := box.DeriveKey(fmt.Sprintf("t3-secret-store:%s:%s", inst.TenantID, inst.ID))
	if err != nil {
		return "", fmt.Errorf("derive instance t3 secret store root key: %w", err)
	}
	return buildInstanceT3SecretStoreKeyPayload(rootKey, inst.ID, t3SecretStoreActiveKeyVersion)
}
