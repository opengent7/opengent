package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/relay"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 公网中继的平台开关（D-080；产品负责人 2026-10-24，确认事项 34/53、49）。

// relaySettings 宽松读取平台的中继设置（platform_settings 不启用 RLS，任何作用域都能读取）。
func relaySettings(ctx context.Context, q *sqlc.Queries) (domain.RelaySettings, error) {
	raw, err := q.GetRelaySettings(ctx)
	if err != nil {
		return domain.RelaySettings{}, fmt.Errorf("load relay settings: %w", err)
	}
	return domain.ParseRelaySettings(raw), nil
}

// tenantAllowsRelay 返回租户的套餐是否允许选择中继（没有套餐时不允许）。
func tenantAllowsRelay(ctx context.Context, q *sqlc.Queries, tenantID string) (bool, error) {
	ok, err := q.TenantAllowsRelay(ctx, tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return ok, err
}

// callerIsSuperAdmin 返回请求的主体是否为超级管理员（没有主体时视为否）。
func callerIsSuperAdmin(ctx context.Context) bool {
	_, p, err := scopeAndPrincipal(ctx)
	return err == nil && p.SuperAdmin
}

// checkPlatformEntryChoice 按中继设置判断调用者能否把沙箱目标的入口从 from 改为 to（新建时 from 为空），拒绝时为
// PERMISSION_DENIED（details.reason 为 platform_entry_super_admin_only / relay_not_in_plan）。
func checkPlatformEntryChoice(ctx context.Context, q *sqlc.Queries, tenantID, from, to string) error {
	settings, err := relaySettings(ctx, q)
	if err != nil {
		return err
	}
	planAllows := false
	if settings.PlatformEntryChooser == domain.PlatformEntryChooserByPlan && to == domain.PlatformEntryRelay {
		if planAllows, err = tenantAllowsRelay(ctx, q, tenantID); err != nil {
			return err
		}
	}
	err = settings.CheckPlatformEntryChoice(callerIsSuperAdmin(ctx), planAllows, from, to)
	switch {
	case errors.Is(err, domain.ErrPlatformEntrySuperAdminOnly):
		return errs.New(errs.CodePermissionDenied, err.Error()).
			WithDetails(map[string]any{"field": "platform_entry", "reason": "platform_entry_super_admin_only"})
	case errors.Is(err, domain.ErrRelayNotInPlan):
		return errs.New(errs.CodePermissionDenied, err.Error()).
			WithDetails(map[string]any{"field": "platform_entry", "reason": "relay_not_in_plan"})
	}
	return err
}

// entryChoices 返回调用者能否修改沙箱目标的入口、能否选择中继（部署配置了中继且设置允许）。
func (s *TargetService) entryChoices(ctx context.Context, q *sqlc.Queries, tenantID string) (editable, relaySelectable bool, err error) {
	settings, err := relaySettings(ctx, q)
	if err != nil {
		return false, false, err
	}
	super := callerIsSuperAdmin(ctx)
	planAllows := false
	if settings.PlatformEntryChooser == domain.PlatformEntryChooserByPlan && !super {
		if planAllows, err = tenantAllowsRelay(ctx, q, tenantID); err != nil {
			return false, false, err
		}
	}
	return settings.PlatformEntryEditable(super),
		s.install.RelayAvailable() && settings.RelaySelectable(super, planAllows), nil
}

// RelaySelectable 报告当前调用者能否为沙箱目标选择中继入口（租户管理员；接入向导使用）。
func (s *TargetService) RelaySelectable(ctx context.Context) (bool, error) {
	var out bool
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		var err error
		_, out, err = s.entryChoices(ctx, q, sc.tenantID)
		return err
	})
	return out, err
}

// setSandboxPlatformEntryMigration 在修改目标的事务中设置修改入口后已有实例的处理（确认事项 54）。
func setSandboxPlatformEntryMigration(ctx context.Context, q *sqlc.Queries, t sqlc.ExecutionTarget, v string) error {
	if t.Type != "sandbox" {
		return errs.New(errs.CodeInvalidArgument, "platform_entry_migration is only for sandbox platform targets").
			WithDetails(map[string]any{"field": "platform_entry_migration", "type": t.Type})
	}
	_, err := q.SetTargetSandboxPlatformEntryMigration(ctx, sqlc.SetTargetSandboxPlatformEntryMigrationParams{
		TenantID: t.TenantID, TargetID: t.ID, PlatformEntryMigration: v,
	})
	return err
}

// RelaySettingsView 是平台的中继设置与部署是否配置了中继地址。
type RelaySettingsView struct {
	domain.RelaySettings
	RelayAvailable bool
}

// GetRelaySettings 返回平台的中继设置（超级管理员）。
func (s *PlatformService) GetRelaySettings(ctx context.Context) (RelaySettingsView, error) {
	var out RelaySettingsView
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		v, err := relaySettings(ctx, q)
		out = RelaySettingsView{RelaySettings: v, RelayAvailable: s.deploy.RelayAvailable}
		return err
	})
	return out, err
}

// UpdateRelaySettings 整体替换平台的中继设置（超级管理员），写审计。只约束之后的修改，已选择中继的目标与已有实例不变。
func (s *PlatformService) UpdateRelaySettings(ctx context.Context, in domain.RelaySettings) (RelaySettingsView, error) {
	if err := in.Validate(); err != nil {
		return RelaySettingsView{}, invalidArgument("relay_settings", err)
	}
	var out RelaySettingsView
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		before, err := relaySettings(ctx, q)
		if err != nil {
			return err
		}
		body, err := json.Marshal(in)
		if err != nil {
			return err
		}
		raw, err := q.SetRelaySettings(ctx, body)
		if err != nil {
			return err
		}
		out = RelaySettingsView{RelaySettings: domain.ParseRelaySettings(raw), RelayAvailable: s.deploy.RelayAvailable}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "updateRelaySettings", ResourceType: "platform_settings", ResourceID: "relay",
			Params: map[string]any{
				"platform_entry_chooser": in.PlatformEntryChooser, "cert_renewal": in.CertRenewal,
				"previous_platform_entry_chooser": before.PlatformEntryChooser, "previous_cert_renewal": before.CertRenewal,
			},
		})
	})
	return out, err
}

// RelayCertRenewalPage 是一页中继证书续期申请。
type RelayCertRenewalPage struct {
	Items         []RelayCertRenewalView
	NextPageToken string
}

// ListRelayCertRenewals 列出中继证书续期申请（超级管理员，新的在前）。
func (s *PlatformService) ListRelayCertRenewals(ctx context.Context, openOnly bool, pageSize int, pageToken string) (*RelayCertRenewalPage, error) {
	beforeAt, beforeID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	page := &RelayCertRenewalPage{Items: []RelayCertRenewalView{}}
	err = s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		rows, err := q.ListRelayCertRenewals(ctx, sqlc.ListRelayCertRenewalsParams{
			OpenOnly: openOnly, BeforeCreatedAt: beforeAt, BeforeID: beforeID,
			PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		if len(rows) > size {
			rows = rows[:size]
			page.NextPageToken = nextToken(rows[size-1].CreatedAt, rows[size-1].ID)
		}
		for _, r := range rows {
			page.Items = append(page.Items, newRelayCertRenewalView(r))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list relay certificate renewals: %w", err)
	}
	return page, nil
}

// DecideRelayCertRenewal 批准或驳回待确认的续期申请（超级管理员），写审计。批准后中继下一次请求续期时由 Gateway 签发。
func (s *PlatformService) DecideRelayCertRenewal(ctx context.Context, id string, approve bool) (RelayCertRenewalView, error) {
	status, action := "rejected", "rejectRelayCertRenewal"
	if approve {
		status, action = "approved", "approveRelayCertRenewal"
	}
	var out sqlc.RelayCertRenewal
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, userID string) error {
		cur, err := q.GetRelayCertRenewal(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("relay certificate renewal")
		}
		if err != nil {
			return err
		}
		out, err = q.DecideRelayCertRenewal(ctx, sqlc.DecideRelayCertRenewalParams{
			ID: id, Status: status, DecidedBy: text(userID), DecidedAt: ts(time.Now().UTC()),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.New(errs.CodeInvalidState, "only pending renewal requests can be approved or rejected").
				WithDetails(map[string]any{"status": cur.Status})
		}
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: action, ResourceType: "relay", ResourceID: out.RelayName,
			Params: map[string]any{"renewal_id": out.ID, "spki_sha256": out.SpkiSha256},
		})
	})
	if err != nil {
		return RelayCertRenewalView{}, fmt.Errorf("decide relay certificate renewal %s: %w", id, err)
	}
	return newRelayCertRenewalView(out), nil
}

// RelayRenewalGate 是 Gateway 中继连接器的续期授权（确认事项 49）：cert_renewal=auto 时直接放行；manual 时登记或更新该中继
// 的续期申请，已批准时放行，否则返回 relay.ErrRenewalAwaitingApproval。
type RelayRenewalGate struct {
	store   Store
	clock   clock.Clock
	replica string
	logger  *slog.Logger
}

// NewRelayRenewalGate 创建续期授权。replica 是 Gateway 副本名（记录在申请上）。
func NewRelayRenewalGate(st Store, clk clock.Clock, replica string, logger *slog.Logger) *RelayRenewalGate {
	return &RelayRenewalGate{store: st, clock: clk, replica: replica, logger: logger}
}

// Authorize 实现 relay.ConnectorConfig.AuthorizeRenewal。
func (g *RelayRenewalGate) Authorize(ctx context.Context, r relay.RenewalRequest) error {
	approved := false
	err := g.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		settings, err := relaySettings(ctx, q)
		if err != nil {
			return err
		}
		if settings.CertRenewal != domain.RelayCertRenewalManual {
			approved = true
			return nil
		}
		var notAfter pgtype.Timestamptz
		if !r.CurrentNotAfter.IsZero() {
			notAfter = ts(r.CurrentNotAfter.UTC())
		}
		row, err := q.UpsertRelayCertRenewal(ctx, sqlc.UpsertRelayCertRenewalParams{
			ID: ids.New(ids.RelayCertRenewal), RelayName: r.Name, SpkiSha256: r.SPKISHA256, CurrentNotAfter: notAfter,
			RequestedAt: ts(g.clock.Now().UTC()), RequestedBy: "gateway:" + g.replica,
		})
		if err != nil {
			return err
		}
		approved = row.Status == "approved"
		if row.RequestCount == 1 {
			// 新登记的申请写一条平台范围审计（之后每小时的重复请求只更新计数）。
			return audit.NewRecorder(g.clock).Record(ctx, q, audit.Entry{
				ActorType: audit.ActorSystem, ActorID: "gateway:" + g.replica, Action: "requestRelayCertificateRenewal",
				ResourceType: "relay", ResourceID: r.Name,
				Params: map[string]any{"renewal_id": row.ID, "spki_sha256": r.SPKISHA256},
			})
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("authorize relay certificate renewal: %w", err)
	}
	if !approved {
		return relay.ErrRenewalAwaitingApproval
	}
	return nil
}
