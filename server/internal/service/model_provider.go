package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ModelProviderService 管理租户的模型供应商（需求文档 §6.5、§10.2.9；M1a 任务 B6），并在实例启动时生成
// 下发给 Runtime Agent 的配置（本项目可用的供应商与实例绑定的密钥）。API Key 保存为租户级 api_key 密钥
// （G4，信封加密，只写不读），供应商引用它；接口只返回末 4 位。
type ModelProviderService struct {
	store Store
	audit *audit.Recorder
	box   *secret.Box
	// gatewayEnabled 是部署的模型网关开关（config.ServerModelGateway，M6 L）：关闭时实例配置不下发模型网关条目。
	gatewayEnabled bool
	// tester 经 Gateway 测试供应商的连通性（`:test`）；为 nil 时 UNAVAILABLE。
	tester ModelProviderTester
	// testInterval 是开启 model_provider_auto_test 的租户自动测试的间隔（第 233 项），见 model_provider_tests.go。
	testInterval time.Duration
	logger       *slog.Logger
}

// ModelProviderTester 经 Gateway 测试模型供应商（*gateway.ConnectionTestClient 满足）：测试由 Gateway 发起，
// 控制面只传供应商标识并接收分类结果，测试接口不传递真实 Key。
type ModelProviderTester interface {
	// TestModelProvider 返回连通性分类结果；供应商不存在或 Gateway 调用失败时返回错误。
	TestModelProvider(ctx context.Context, tenantID, providerID string) (gateway.ConnectionTestResult, error)
}

// WithTester 设置连通性测试的执行方（配置了 tunnel.credential_addr 与平台 CA 时由 app 注入）。
func (s *ModelProviderService) WithTester(t ModelProviderTester) *ModelProviderService {
	s.tester = t
	return s
}

// Test 测试供应商的连通性（租户管理员，`:test`，需求文档 §10.2.9）：确认供应商属于当前租户（否则 404）后经 Gateway 以真实 Key
// 请求一次模型列表；测试失败（凭据被拒、不可达等）不是错误，结果在 ConnectionTestResult 中。写审计 testModelProvider（参数只有
// 结果分类与耗时）。租户开启 model_provider_auto_test 时同时保存结果（第 233 项）。没有配置 Gateway 或 Gateway 不可达时返回 UNAVAILABLE。
func (s *ModelProviderService) Test(ctx context.Context, id string) (gateway.ConnectionTestResult, error) {
	var out gateway.ConnectionTestResult
	var tenantID string
	if err := s.manage(ctx, func(q *sqlc.Queries, tid, _ string) error {
		if _, err := q.GetModelProvider(ctx, sqlc.GetModelProviderParams{TenantID: tid, ID: id}); errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("model provider")
		} else if err != nil {
			return err
		}
		tenantID = tid
		return nil
	}); err != nil {
		return out, err
	}
	if s.tester == nil {
		return out, errs.New(errs.CodeUnavailable, "model provider tests run on the Gateway, which is not configured for this deployment")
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

// NewModelProviderService 创建 ModelProviderService。
func NewModelProviderService(s Store, rec *audit.Recorder, box *secret.Box) *ModelProviderService {
	return &ModelProviderService{store: s, audit: rec, box: box}
}

// WithModelGateway 设置部署是否开启了模型网关插件（与 Gateway 的 model_gateway.enabled 一致，M6 L）。
func (s *ModelProviderService) WithModelGateway(enabled bool) *ModelProviderService {
	s.gatewayEnabled = enabled
	return s
}

// ModelProvider 是供应商（不含密钥）。
type ModelProvider struct {
	sqlc.ModelProvider
	Models []domain.ProviderModel
	// KeyLast4 是引用的密钥的末 4 位。
	KeyLast4 string
}

func providerView(ctx context.Context, q *sqlc.Queries, p sqlc.ModelProvider) (*ModelProvider, error) {
	var models []domain.ProviderModel
	if err := json.Unmarshal(p.Models, &models); err != nil {
		return nil, fmt.Errorf("decode models of %s: %w", p.ID, err)
	}
	v := &ModelProvider{ModelProvider: p, Models: models, KeyLast4: p.ApiKeyLast4}
	v.ApiKeyEnc = nil
	if p.SecretID.Valid {
		sec, err := q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: p.TenantID, ID: p.SecretID.String})
		if err != nil {
			return nil, fmt.Errorf("load secret of %s: %w", p.ID, err)
		}
		v.KeyLast4 = sec.Last4
	}
	return v, nil
}

// legacyKeyPurpose 是 G4 之前供应商自己保存 API Key 时的加密用途（只用于迁移旧数据）。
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

// manage 校验 ModelProviderManage 后在租户作用域的事务中执行 fn。
func (s *ModelProviderService) manage(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, authz.ModelProviderManage); err != nil {
		return err
	}
	if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		return fn(q, sc.TenantID, p.UserID)
	}); err != nil {
		return fmt.Errorf("model provider: %w", err)
	}
	return nil
}

// List 返回租户的模型供应商。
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

// Get 返回供应商。
func (s *ModelProviderService) Get(ctx context.Context, id string) (*ModelProvider, error) {
	var out *ModelProvider
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		p, err := q.GetModelProvider(ctx, sqlc.GetModelProviderParams{TenantID: tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("model provider")
		}
		if err != nil {
			return err
		}
		out, err = providerView(ctx, q, p)
		return err
	})
	return out, err
}

// ModelProviderInput 是新建或修改供应商的参数；修改时 nil 表示不修改。APIKey 与 SecretID 二选一。
type ModelProviderInput struct {
	Type              string
	Name              *string
	BaseURL           *string
	APIKey            *string
	SecretID          *string
	AllowedProjectIDs *[]string
	Models            []domain.ProviderModel
	// CredentialMode 为 substitute（默认）或 direct（D-057）。
	CredentialMode *string
}

// checkCredentialMode 校验凭据使用方式；direct 要求租户安全策略允许直接注入。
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

// providerKeyName 是供应商自动创建的 api_key 密钥的名称。
func providerKeyName(providerType string) string { return "model-provider-" + providerType }

// apiKeySecret 加载并校验 secretID 是租户级 api_key 密钥。
func apiKeySecret(ctx context.Context, q *sqlc.Queries, tenantID, secretID string) (sqlc.Secret, error) {
	sec, err := q.GetSecretForUpdate(ctx, sqlc.GetSecretForUpdateParams{TenantID: tenantID, ID: secretID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (sec.Type != domain.SecretTypeAPIKey || !domain.SecretSelectable(sec.Purpose))) {
		return sqlc.Secret{}, invalidArgument("secret_id", errors.New("must be a tenant api_key secret"))
	}
	return sec, err
}

// newProviderKey 为供应商新建 api_key 密钥；同名密钥已存在时（例如删除供应商后重建）轮换它。
// 先查后写：事务中的唯一约束冲突会让整个事务失效，不能用插入失败来判断。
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

// rotateKey 轮换供应商引用的密钥。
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

// Create 新建供应商（租户管理员）。每种类型最多一个。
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
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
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
		} else if secretID, err = s.newProviderKey(ctx, q, tenantID, userID, in.Type, *in.APIKey); err != nil {
			return err
		} else {
			key = []byte(*in.APIKey)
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
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a model provider of this type already exists").WithDetails(map[string]any{"field": "type"})
		}
		if err != nil {
			return err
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

// Update 修改供应商（租户管理员）。运行中的实例在下次启动时使用新配置（需求文档 §6.5：P0 要求重启生效）。
func (s *ModelProviderService) Update(ctx context.Context, id string, in ModelProviderInput) (*ModelProvider, error) {
	n, err := normalizeProvider(in, false)
	if err != nil {
		return nil, err
	}
	var out *ModelProvider
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		cur, err := q.GetModelProvider(ctx, sqlc.GetModelProviderParams{TenantID: tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("model provider")
		}
		if err != nil {
			return err
		}
		arg := sqlc.UpdateModelProviderParams{TenantID: tenantID, ID: id, Models: n.models}
		changed := map[string]any{}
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
			secretID, err := s.newProviderKey(ctx, q, tenantID, userID, cur.Type, *in.APIKey)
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
			return err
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

// Delete 删除供应商（租户管理员）。引用的密钥保留（可在密钥列表中撤销）。
func (s *ModelProviderService) Delete(ctx context.Context, id string) error {
	return s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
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

// MigrateLegacyKeys 把 G4 之前供应商自己保存的 API Key 迁移为租户级 api_key 密钥（控制面启动时执行，幂等）。
// 需要应用的主密钥重新加密，因此不能在 SQL 迁移中完成。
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

// InstanceConfig 生成实例启动时下发给 Runtime Agent 的配置（lifecycle.ConfigSource）：解密实例所在项目可用的模型供应商
// 与实例绑定且仍可用的密钥。每次下发都写审计（需求文档 §6.7"密钥使用（实例拉取）"），明文只出现在返回值中。
//
// 每个供应商按 modelProviderDelivery 决定代换（不带 Key 下发，也不解密；实例经 Gateway 的代换端点使用）、直接注入或
// 不下发（D-057）。
//
// 模型网关（M6 L）：租户策略 instance_model_gateway 开启后，实例只接收项目可用的已发布路由组网关条目；没有路由组的协议
// 不下发任何模型，也不读取或解密模型供应商。部署开关或 Runtime 能力不满足时同样不下发模型，并写 instance.warning。策略
// 关闭时保持模型供应商的原有行为。有网关条目时 Env 带 EnvModelGateway=1（T3 报告模型网关能力）。
func (s *ModelProviderService) InstanceConfig(ctx context.Context, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) (runtimeagent.ConfigRequest, error) {
	cfg := runtimeagent.ConfigRequest{Env: map[string]string{}}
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
		source := domain.InstanceModelSourceFor(policy, s.gatewayEnabled, opts.Substitute && opts.ModelGateway)
		cfg.ModelGatewayOnly = source != domain.ModelSourceProviders
		cfg.ModelGatewayUnavailable = source == domain.ModelSourceNone
		if cfg.ModelGatewayOnly {
			if source == domain.ModelSourceGateway {
				if routes, err = listInstanceGatewayRoutes(ctx, q, inst); err != nil {
					return err
				}
				cfg.ModelProviders = append(cfg.ModelProviders, routes.entries()...)
			}
			routes.applyEnv(cfg.Env)
			for _, w := range routes.missingBuiltinWarnings(source) {
				if err := lifecycle.EmitInstanceWarning(ctx, q, inst, w); err != nil {
					return err
				}
			}
		} else {
			rows, err := q.ListModelProvidersWithKeys(ctx, inst.TenantID)
			if err != nil {
				return err
			}
			onPool, err := q.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
			if err != nil {
				return err
			}
			// 平台资源池的机器由多个租户共享：真实 Key 不进入实例，租户策略中的"直接注入"不生效（M6 R）。
			directAllowed := policy.AllowDirectModelKeys && opts.UserIsolation && !onPool
			used = make([]string, 0, len(rows))
			for _, r := range rows {
				if !domain.ProjectAllowed(r.AllowedProjectIds, inst.ProjectID) ||
					!domain.ProjectAllowed(r.KeyAllowedProjectIds, inst.ProjectID) {
					continue
				}
				var models []adapter.Model
				if err := json.Unmarshal(r.Models, &models); err != nil {
					return fmt.Errorf("decode models of %s: %w", r.ID, err)
				}
				switch domain.ModelProviderDelivery(r.CredentialMode, opts.Substitute, directAllowed) {
				case domain.DeliverSubstitute:
					cfg.ModelProviders = append(cfg.ModelProviders, adapter.ModelProvider{ID: r.ID, Substitute: true, Type: r.Type, Models: models})
					continue
				case domain.DeliverNone:
					// 不能代换（旧版 Runtime 或平台未配置代换端点）且不允许直接注入：不下发，真实 Key 不进入实例。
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
					ID: r.ID, Type: r.Type, BaseURL: r.BaseUrl, APIKey: string(key), Models: models,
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
			protocols := make([]string, 0, len(instanceGatewayProtocols))
			for _, e := range routes.entries() {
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
