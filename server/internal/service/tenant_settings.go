package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SetBranding 整体替换当前租户的品牌（租户管理员，需求文档 §6.8.5）。Logo 必须是本租户上传的素材。
func (s *TenantService) SetBranding(ctx context.Context, b domain.Branding) (*TenantView, error) {
	b, err := b.Normalize()
	if err != nil {
		return nil, invalidArgument("branding", err)
	}
	return s.updateSettings(ctx, "setTenantBranding", brandingParams(b), func(q *sqlc.Queries, tenantID string) error {
		for _, id := range b.AssetIDs() {
			_, err := q.GetTenantBrandAssetMeta(ctx, sqlc.GetTenantBrandAssetMetaParams{TenantID: text(tenantID), ID: id})
			if errors.Is(err, pgx.ErrNoRows) {
				return invalidArgument("logo_asset_id", fmt.Errorf("unknown brand asset %s", id))
			}
			if err != nil {
				return err
			}
		}
		return q.SetTenantBranding(ctx, sqlc.SetTenantBrandingParams{ID: tenantID, Branding: b.JSON()})
	})
}

// SetSecurityPolicy 替换当前租户的安全策略（租户管理员）。提高最低沙箱等级时，本租户不能存在低于该等级的实例规格。
func (s *TenantService) SetSecurityPolicy(ctx context.Context, p domain.SecurityPolicy) (*TenantView, error) {
	if err := p.Validate(); err != nil {
		return nil, invalidArgument("min_sandbox_level", err)
	}
	params := map[string]any{
		"min_sandbox_level": p.MinSandboxLevel, "allow_member_capabilities": p.AllowMemberCapabilities,
		"allow_direct_model_keys": p.AllowDirectModelKeys,
	}
	return s.updateSettings(ctx, "setTenantSecurityPolicy", params, func(q *sqlc.Queries, tenantID string) error {
		if !p.AllowDirectModelKeys {
			direct, err := q.ListDirectModelProviderIDs(ctx, tenantID)
			if err != nil {
				return err
			}
			if len(direct) > 0 {
				return errs.New(errs.CodeInvalidState, "model providers that inject keys into instances exist").
					WithDetails(map[string]any{"model_provider_ids": direct})
			}
		}
		if err := seedInstanceClasses(ctx, q, tenantID); err != nil {
			return err
		}
		classes, err := q.ListInstanceClasses(ctx, tenantID)
		if err != nil {
			return err
		}
		var weaker []string
		for _, c := range classes {
			if domain.SandboxRank(c.SandboxLevel) < domain.SandboxRank(p.MinSandboxLevel) {
				weaker = append(weaker, c.Key)
			}
		}
		if len(weaker) > 0 {
			return errs.New(errs.CodeInvalidState, "instance classes below the minimum sandbox level exist").
				WithDetails(map[string]any{"instance_classes": weaker})
		}
		return q.SetTenantSecurityPolicy(ctx, sqlc.SetTenantSecurityPolicyParams{ID: tenantID, SecurityPolicy: p.JSON()})
	})
}

// updateSettings 在租户管理员的作用域内执行 fn、写审计并返回修改后的租户。
func (s *TenantService) updateSettings(ctx context.Context, action string, params map[string]any, fn func(q *sqlc.Queries, tenantID string) error) (*TenantView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantUpdate); err != nil {
		return nil, err
	}
	var v *TenantView
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if err := fn(q, sc.TenantID); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "tenant", ResourceID: sc.TenantID, Params: params,
		}); err != nil {
			return err
		}
		v, err = loadView(ctx, q, sc.TenantID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", action, sc.TenantID, err)
	}
	return v, nil
}

func brandingParams(b domain.Branding) map[string]any {
	return map[string]any{
		"display_name": b.DisplayName, "primary_color": b.PrimaryColor,
		"logo_light_asset_id": b.LogoLightAssetID, "logo_dark_asset_id": b.LogoDarkAssetID,
	}
}

// BrandAsset 是品牌素材的元数据。
type BrandAsset struct {
	ID          string
	ContentType string
	SizeBytes   int64
	SHA256      string
	CreatedAt   pgtype.Timestamptz
}

// CreateBrandAsset 为当前租户上传品牌图片（租户管理员）。
func (s *TenantService) CreateBrandAsset(ctx context.Context, contentType string, data []byte) (*BrandAsset, error) {
	if err := domain.ValidateBrandImage(contentType, data); err != nil {
		return nil, invalidArgument("data", err)
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantUpdate); err != nil {
		return nil, err
	}
	var out *BrandAsset
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		out, err = insertBrandAsset(ctx, q, s.audit, text(sc.TenantID), p.UserID, contentType, data, "createTenantBrandAsset")
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("create brand asset in %s: %w", sc.TenantID, err)
	}
	return out, nil
}

func insertBrandAsset(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, tenantID pgtype.Text, userID, contentType string, data []byte, action string) (*BrandAsset, error) {
	sum := sha256.Sum256(data)
	row, err := q.CreateBrandAsset(ctx, sqlc.CreateBrandAssetParams{
		ID: ids.New(ids.BrandAsset), TenantID: tenantID, ContentType: contentType, Data: data,
		SizeBytes: int64(len(data)), Sha256: hex.EncodeToString(sum[:]), CreatedBy: userID,
	})
	if err != nil {
		return nil, err
	}
	if err := rec.Record(ctx, q, audit.Entry{
		TenantID: tenantID.String, Action: action, ResourceType: "brand_asset", ResourceID: row.ID,
		Params: map[string]any{"content_type": contentType, "size_bytes": row.SizeBytes, "sha256": row.Sha256},
	}); err != nil {
		return nil, err
	}
	return &BrandAsset{ID: row.ID, ContentType: row.ContentType, SizeBytes: row.SizeBytes, SHA256: row.Sha256, CreatedAt: row.CreatedAt}, nil
}

// BrandAssetService 公开读取品牌素材。
type BrandAssetService struct {
	store Store
}

// NewBrandAssetService 创建 BrandAssetService。
func NewBrandAssetService(s Store) *BrandAssetService { return &BrandAssetService{store: s} }

// Get 返回素材内容。素材公开（RLS 对读取不限制），不需要认证。
func (s *BrandAssetService) Get(ctx context.Context, id string) (sqlc.BrandAsset, error) {
	a, err := s.store.Queries().GetBrandAsset(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, errs.NotFound("brand_asset")
	}
	if err != nil {
		return a, fmt.Errorf("get brand asset %s: %w", id, err)
	}
	return a, nil
}
