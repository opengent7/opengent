package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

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
	store          Store
	audit          *audit.Recorder
	box            *secret.Box
	gatewayEnabled bool
	instanceSync   CapabilitySyncer
	tester         ModelProviderTester
	testInterval   time.Duration
	probeLimiter   ProbeLimiter
	probeLimitOnce sync.Once
	logger         *slog.Logger
}

func (s *ModelProviderService) SetInstanceSyncer(syncer CapabilitySyncer) { s.instanceSync = syncer }

// 控制面仅传供应商 ID，真实 Key 仅在 Gateway 侧使用，不跨进程传递。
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

// 旧版供应商自存 API Key 时的加密用途（仅用于迁移历史数据，不可修改）。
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

func syncLegacyProviderKeys(ctx context.Context, q *sqlc.Queries, box *secret.Box, tenantID, secretID string, value []byte) error {
	providers, err := q.ListModelProvidersUsingSecret(ctx, sqlc.ListModelProvidersUsingSecretParams{
		TenantID: tenantID, SecretID: text(secretID),
	})
	if err != nil {
		return err
	}
	for _, p := range providers {
		enc, err := sealLegacyKey(box, tenantID, p.ID, value)
		if err != nil {
			return err
		}
		if err := q.SetModelProviderLegacyKey(ctx, sqlc.SetModelProviderLegacyKeyParams{
			TenantID: tenantID, ID: p.ID, ApiKeyEnc: enc, ApiKeyLast4: secret.Last4(string(value)),
		}); err != nil {
			return err
		}
	}
	return nil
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

func (s *ModelProviderService) change(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	if err := withGatewayChange(ctx, s.store, s.instanceSync, authz.ModelProviderManage, fn); err != nil {
		return fmt.Errorf("model provider: %w", err)
	}
	return nil
}

func (s *ModelProviderService) List(ctx context.Context) ([]*ModelProvider, error) {
	var out []*ModelProvider
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		rows, err := q.ListModelProviders(ctx, tenantID)
		if err != nil {
			return err
		}
		out = make([]*ModelProvider, 0, len(rows))
		for _, r := range rows {
			v, err := providerView(ctx, q, r)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

func (s *ModelProviderService) Get(ctx context.Context, id string) (*ModelProvider, error) {
	var out *ModelProvider
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		p, err := q.GetModelProvider(ctx, sqlc.GetModelProviderParams{TenantID: tenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "model provider")
		}
		out, err = providerView(ctx, q, p)
		return err
	})
	return out, err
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

func apiKeySecret(ctx context.Context, q *sqlc.Queries, tenantID, secretID string) (sqlc.Secret, error) {
	sec, err := q.GetSecretForUpdate(ctx, sqlc.GetSecretForUpdateParams{TenantID: tenantID, ID: secretID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (sec.Type != domain.SecretTypeAPIKey || !domain.SecretSelectable(sec.Purpose))) {
		return sqlc.Secret{}, invalidArgument("secret_id", errors.New("must be a tenant api_key secret"))
	}
	return sec, err
}

// 先查后写而非依赖唯一约束报错：PG 事务内约束冲突会中止整笔事务。
func (s *ModelProviderService) newProviderKey(ctx context.Context, q *sqlc.Queries, tenantID, userID, providerType, value string) (string, error) {
	spec := domain.SecretSpec{Scope: domain.SecretScopeTenant, Type: domain.SecretTypeAPIKey, Name: providerKeyName(providerType)}
	rows, err := q.ListTenantSecrets(ctx, sqlc.ListTenantSecretsParams{TenantID: tenantID, UserID: userID})
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		if r.Scope == domain.SecretScopeTenant && r.Name == spec.Name {
			if r.Type != domain.SecretTypeAPIKey {
				return "", errs.New(errs.CodeConflict, "a tenant secret named "+spec.Name+" already exists").
					WithDetails(map[string]any{"field": "api_key"})
			}
			return r.ID, s.rotateKey(ctx, q, tenantID, r.ID, value)
		}
	}
	sec, err := createSecretRow(ctx, q, s.box, tenantID, spec, "", "", "", value, []string{}, userID)
	if err != nil {
		return "", err
	}
	return sec.ID, s.audit.Record(ctx, q, audit.Entry{Action: "createSecret", ResourceType: "secret", ResourceID: sec.ID, Params: secretParams(sec)})
}

func (s *ModelProviderService) rotateKey(ctx context.Context, q *sqlc.Queries, tenantID, secretID, value string) error {
	enc, err := sealSecret(s.box, tenantID, secretID, value)
	if err != nil {
		return err
	}
	if _, err := q.UpdateSecret(ctx, sqlc.UpdateSecretParams{
		TenantID: tenantID, ID: secretID, ValueEnc: enc, Last4: text(secret.Last4(value)),
	}); err != nil {
		return err
	}
	if err := syncLegacyProviderKeys(ctx, q, s.box, tenantID, secretID, []byte(value)); err != nil {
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
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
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
		var secretID string
		var key []byte
		if in.SecretID != nil {
			sec, err := apiKeySecret(ctx, q, tenantID, *in.SecretID)
			if err != nil {
				return err
			}
			secretID = *in.SecretID
			if key, err = s.box.Open(sec.ValueEnc, secretPurpose(tenantID, sec.ID)); err != nil {
				return fmt.Errorf("decrypt api key secret %s: %w", sec.ID, err)
			}
			defer clear(key)
		} else if secretID, err = s.newProviderKey(ctx, q, tenantID, userID, in.Type, *in.APIKey); err != nil {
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
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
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
			key, err := s.box.Open(sec.ValueEnc, secretPurpose(tenantID, sec.ID))
			if err != nil {
				return fmt.Errorf("decrypt api key secret %s: %w", sec.ID, err)
			}
			defer clear(key)
			arg.ApiKeyEnc, err = sealLegacyKey(s.box, tenantID, id, key)
			if err != nil {
				return err
			}
			arg.ApiKeyLast4 = text(sec.Last4)
			arg.SecretID, changed["secret_id"] = text(*in.SecretID), *in.SecretID
		case in.APIKey != nil && cur.SecretID.Valid:
			if err := s.rotateKey(ctx, q, tenantID, cur.SecretID.String, *in.APIKey); err != nil {
				return err
			}
			changed["api_key_changed"] = true
		case in.APIKey != nil:
			secretID, err := s.newProviderKey(ctx, q, tenantID, userID, nextType, *in.APIKey)
			if err != nil {
				return err
			}
			arg.ApiKeyEnc, err = sealLegacyKey(s.box, tenantID, id, []byte(*in.APIKey))
			if err != nil {
				return err
			}
			arg.ApiKeyLast4 = text(secret.Last4(*in.APIKey))
			arg.SecretID, changed["api_key_changed"] = text(secretID), true
		}
		p, err := q.UpdateModelProvider(ctx, arg)
		if err != nil {
			return conflictOr(err, "a model provider of this type already exists", "type")
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelProvider", ResourceType: "model_provider", ResourceID: p.ID, Params: changed,
		}); err != nil {
			return err
		}
		out, err = providerView(ctx, q, p)
		return err
	})
	return out, err
}

// 删除供应商时保留其引用的密钥，由管理员按需在密钥列表中撤销。
func (s *ModelProviderService) Delete(ctx context.Context, id string) error {
	return s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		n, err := q.DeleteModelProvider(ctx, sqlc.DeleteModelProviderParams{TenantID: tenantID, ID: id})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.NotFound("model provider")
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "deleteModelProvider", ResourceType: "model_provider", ResourceID: id})
	})
}

// 幂等迁移旧版自存 Key 为租户级密钥：需应用主密钥重加密，无法在 SQL 迁移完成。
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
			spec := domain.SecretSpec{Scope: domain.SecretScopeTenant, Type: domain.SecretTypeAPIKey, Name: providerKeyName(p.Type)}
			sec, err := createSecretRow(ctx, q, s.box, p.TenantID, spec, "", "", "", string(key), []string{}, p.CreatedBy.String)
			clear(key)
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
			key, err := s.box.Open(p.KeyEnc, secretPurpose(p.TenantID, p.SecretID.String))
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

// 仅返回值含明文并写拉取审计；开启 instance_model_gateway 时不读取/解密模型供应商。
func (s *ModelProviderService) InstanceConfig(ctx context.Context, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) (runtimeagent.ConfigRequest, error) {
	cfg := runtimeagent.ConfigRequest{Env: map[string]string{}, ManagedPolicy: opts.ManagedPolicy}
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
		cfg.EntryModelEnv = opts.ProviderHotReload && cfg.ModelGatewayOnly
		if cfg.ModelGatewayOnly {
			if source == domain.ModelSourceGateway {
				if routes, err = listInstanceGatewayRoutes(ctx, q, inst); err != nil {
					return err
				}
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
			// 平台共享资源池禁止真实 Key 进入实例，覆盖租户策略中的直接注入设置。
			directAllowed := policy.AllowDirectModelKeys && opts.UserIsolation && !onPool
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
					// 不能代换（旧版 Runtime 或平台未配置代换端点）且不允许直接注入：不下发，真实 Key 不进入实例。
					continue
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
				keyEnc, purpose := r.KeyEnc, secretPurpose(r.TenantID, r.SecretID.String)
				if !r.SecretID.Valid {
					keyEnc, purpose = r.ApiKeyEnc, legacyKeyPurpose(r.TenantID, r.ID)
				}
				key, err := s.box.Open(keyEnc, purpose)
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
		secrets, secretIDs, skipped, err := instanceSecrets(ctx, q, s.box, inst)
		if err != nil {
			return err
		}
		withheld := withholdModelEnv(policy, secrets)
		cfg.Secrets = secrets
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
