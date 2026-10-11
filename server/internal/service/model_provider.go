package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ModelProviderService 管理租户的模型供应商（需求文档 §6.5、§10.2.9；M1a 任务 B6），并在实例启动时生成
// 下发给 Runtime Agent 的供应商配置。API Key 信封加密（D-018），只写不读，接口只返回末 4 位。
type ModelProviderService struct {
	store Store
	audit *audit.Recorder
	box   *secret.Box
}

// NewModelProviderService 创建 ModelProviderService。
func NewModelProviderService(s Store, rec *audit.Recorder, box *secret.Box) *ModelProviderService {
	return &ModelProviderService{store: s, audit: rec, box: box}
}

// ModelProvider 是供应商（不含密钥）。
type ModelProvider struct {
	sqlc.ModelProvider
	Models []domain.ProviderModel
}

func providerView(p sqlc.ModelProvider) (*ModelProvider, error) {
	var models []domain.ProviderModel
	if err := json.Unmarshal(p.Models, &models); err != nil {
		return nil, fmt.Errorf("decode models of %s: %w", p.ID, err)
	}
	p.ApiKeyEnc = nil
	return &ModelProvider{ModelProvider: p, Models: models}, nil
}

func keyPurpose(tenantID, providerID string) string {
	return "model_provider:" + tenantID + ":" + providerID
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
			v, err := providerView(r)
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
		out, err = providerView(p)
		return err
	})
	return out, err
}

// ModelProviderInput 是新建或修改供应商的参数；修改时 nil 表示不修改。
type ModelProviderInput struct {
	Type    string
	Name    *string
	BaseURL *string
	APIKey  *string
	Models  []domain.ProviderModel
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

// Create 新建供应商（租户管理员）。每种类型最多一个。
func (s *ModelProviderService) Create(ctx context.Context, in ModelProviderInput) (*ModelProvider, error) {
	if err := domain.ValidateModelProviderType(in.Type); err != nil {
		return nil, invalidArgument("type", err)
	}
	if in.Name == nil || in.APIKey == nil {
		return nil, invalidArgument("name", errors.New("name and api_key are required"))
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
		id := ids.New(ids.ModelProvider)
		enc, err := s.box.Seal([]byte(*in.APIKey), keyPurpose(tenantID, id))
		if errors.Is(err, secret.ErrNotConfigured) {
			return errs.Wrap(errs.CodeUnavailable, "secret storage is not configured", err)
		}
		if err != nil {
			return err
		}
		p, err := q.CreateModelProvider(ctx, sqlc.CreateModelProviderParams{
			ID: id, TenantID: tenantID, Type: in.Type, Name: n.name, BaseUrl: n.baseURL,
			ApiKeyEnc: enc, ApiKeyLast4: secret.Last4(*in.APIKey), Models: n.models, CreatedBy: text(userID),
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a model provider of this type already exists").WithDetails(map[string]any{"field": "type"})
		}
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createModelProvider", ResourceType: "model_provider", ResourceID: p.ID,
			Params: map[string]any{"type": in.Type, "name": n.name, "base_url": n.baseURL, "models": len(in.Models)},
		}); err != nil {
			return err
		}
		out, err = providerView(p)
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
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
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
		if in.APIKey != nil {
			enc, err := s.box.Seal([]byte(*in.APIKey), keyPurpose(tenantID, id))
			if errors.Is(err, secret.ErrNotConfigured) {
				return errs.Wrap(errs.CodeUnavailable, "secret storage is not configured", err)
			}
			if err != nil {
				return err
			}
			arg.ApiKeyEnc, arg.ApiKeyLast4, changed["api_key_changed"] = enc, text(secret.Last4(*in.APIKey)), true
		}
		p, err := q.UpdateModelProvider(ctx, arg)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("model provider")
		}
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelProvider", ResourceType: "model_provider", ResourceID: p.ID, Params: changed,
		}); err != nil {
			return err
		}
		out, err = providerView(p)
		return err
	})
	return out, err
}

// Delete 删除供应商（租户管理员）。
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

// InstanceConfig 生成实例启动时下发给 Runtime Agent 的配置（lifecycle.ConfigSource）：解密租户的模型供应商。
// 每次下发都写审计（需求文档 §6.7"密钥使用（实例拉取）"），明文只出现在返回值中。
func (s *ModelProviderService) InstanceConfig(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.ConfigRequest, error) {
	cfg := runtimeagent.ConfigRequest{Env: map[string]string{}}
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		rows, err := q.ListModelProviders(ctx, inst.TenantID)
		if err != nil {
			return err
		}
		used := make([]string, 0, len(rows))
		for _, r := range rows {
			key, err := s.box.Open(r.ApiKeyEnc, keyPurpose(r.TenantID, r.ID))
			if err != nil {
				return fmt.Errorf("decrypt api key of %s: %w", r.ID, err)
			}
			var models []adapter.Model
			if err := json.Unmarshal(r.Models, &models); err != nil {
				return fmt.Errorf("decode models of %s: %w", r.ID, err)
			}
			cfg.ModelProviders = append(cfg.ModelProviders, adapter.ModelProvider{
				Type: r.Type, BaseURL: r.BaseUrl, APIKey: string(key), Models: models,
			})
			used = append(used, r.ID)
		}
		if len(used) == 0 {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "useModelProviderKeys",
			ResourceType: "instance", ResourceID: inst.ID, Params: map[string]any{"model_provider_ids": used},
		})
	})
	if err != nil {
		return runtimeagent.ConfigRequest{}, fmt.Errorf("instance %s config: %w", inst.ID, err)
	}
	return cfg, nil
}
