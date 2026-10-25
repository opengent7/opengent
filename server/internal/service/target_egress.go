package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// EgressTranslator 翻译沙箱目标的原生出站策略（*EgressService 满足；M7-6）。
type EgressTranslator interface {
	TranslateForTarget(ctx context.Context, q *sqlc.Queries, tenantID, projectID, driver, entry string) (PlatformEgressTranslation, error)
}

// SetEgressTranslator 设置原生出站策略的翻译（应用组装时注入；为空时不能选择 egress_mode=platform）。
func (s *TargetService) SetEgressTranslator(t EgressTranslator) { s.egress = t }

// egressModes 返回驱动支持的出站方式（驱动未注册时只有 tunnel）。
func (s *TargetService) egressModes(driver string) []string {
	if _, ok := sandbox.AsEgressApplier(s.sandboxDrivers[driver]); ok && s.egress != nil {
		return []string{provider.EgressTunnel, provider.EgressPlatform}
	}
	return []string{provider.EgressTunnel}
}

// setSandboxEgressMode 在修改目标的事务中更换沙箱目标的出站方式（租户管理员，M7-6）。platform 只对支持原生策略的驱动
// 开放，且租户级规则与预设的翻译必须能下发（不超过平台上限、红线可以保证）；项目级规则在实例启动与同步时翻译，不能下发
// 时该项目的实例回退到只放行平台地址。改回 tunnel 时运行中实例的原生策略由同步任务收回。
func (s *TargetService) setSandboxEgressMode(ctx context.Context, q *sqlc.Queries, t sqlc.ExecutionTarget, mode string, changed map[string]any) error {
	if t.Type != "sandbox" {
		return errs.New(errs.CodeInvalidArgument, "egress_mode is only for sandbox platform targets").
			WithDetails(map[string]any{"field": "egress_mode", "type": t.Type})
	}
	cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: t.TenantID, TargetID: t.ID})
	if err != nil {
		return err
	}
	if mode == domain.SandboxEgressModePlatform {
		tr, err := s.translate(ctx, q, t.TenantID, "", cfg)
		if err != nil {
			return err
		}
		if !tr.Supported {
			return errs.New(errs.CodeInvalidState, "the sandbox driver cannot apply platform egress policies").
				WithDetails(map[string]any{"reason": "egress_platform_unsupported", "driver": cfg.Driver})
		}
		if tr.Err != nil {
			return errs.New(errs.CodeInvalidState, "the tenant's egress rules cannot be translated for this platform").
				WithDetails(map[string]any{"reason": translationErrorReason(tr.Err)})
		}
		changed["egress_losses"] = lossCodes(tr.Losses)
	}
	_, err = q.SetTargetSandboxEgressMode(ctx, sqlc.SetTargetSandboxEgressModeParams{TenantID: t.TenantID, TargetID: t.ID, EgressMode: mode})
	return err
}

func (s *TargetService) translate(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, cfg sqlc.TargetSandboxConfig) (PlatformEgressTranslation, error) {
	if s.egress == nil {
		return PlatformEgressTranslation{}, nil
	}
	return s.egress.TranslateForTarget(ctx, q, tenantID, projectID, cfg.Driver, cfg.PlatformEntry)
}

func lossCodes(ls []domain.EgressLoss) []string {
	out := make([]string, 0, len(ls))
	for _, l := range ls {
		out = append(out, l.Code)
	}
	return out
}

// 翻译失败的原因（接口返回值）。
const (
	// EgressTranslationTooLarge 表示翻译后的原生策略超出供应商规则上限。
	EgressTranslationTooLarge = "egress_policy_too_large"
	// EgressTranslationRedLine 表示供应商能力不足以保证平台出站安全红线。
	EgressTranslationRedLine = "egress_red_line_unenforceable"
)

func translationErrorReason(err error) string {
	if errors.Is(err, domain.ErrEgressRedLineUnenforceable) {
		return EgressTranslationRedLine
	}
	return EgressTranslationTooLarge
}

// EgressTranslationView 是目标的原生出站策略预览（M7-6）：目标为 tunnel 时也可以预览，供选择出站方式前确认损失。
type EgressTranslationView struct {
	EgressMode string
	Supported  bool
	Policy     provider.NativeEgress
	Losses     []domain.EgressLoss
	// Error 为空表示可以下发；否则为 egress_policy_too_large / egress_red_line_unenforceable。
	Error    string
	MaxRules int
}

// EgressTranslation 返回沙箱目标的原生出站策略预览（租户管理员）：租户级规则与预设，projectID 非空时加上该项目的规则。
// 目标不存在或不可见为 404，不是沙箱目标为 INVALID_STATE。
func (s *TargetService) EgressTranslation(ctx context.Context, targetID, projectID string) (*EgressTranslationView, error) {
	var out *EgressTranslationView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		cfg, err := sandboxTarget(ctx, q, sc.tenantID, targetID, false)
		if err != nil {
			return err
		}
		if projectID != "" {
			if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.tenantID, ID: projectID}); err != nil {
				return errs.NotFound("project")
			}
		}
		tr, err := s.translate(ctx, q, sc.tenantID, projectID, cfg)
		if err != nil {
			return fmt.Errorf("translate egress rules for %s: %w", targetID, err)
		}
		out = &EgressTranslationView{EgressMode: cfg.EgressMode, Supported: tr.Supported, Policy: tr.Policy, Losses: tr.Losses, MaxRules: tr.Spec.MaxRules}
		if tr.Err != nil {
			out.Error = translationErrorReason(tr.Err)
		}
		return nil
	})
	return out, err
}
