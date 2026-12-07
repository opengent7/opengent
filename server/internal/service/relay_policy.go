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

func relaySettings(ctx context.Context, q *sqlc.Queries) (domain.RelaySettings, error) {
	raw, err := q.GetRelaySettings(ctx)
	if err != nil {
		return domain.RelaySettings{}, fmt.Errorf("load relay settings: %w", err)
	}
	return domain.ParseRelaySettings(raw), nil
}

func tenantAllowsRelay(ctx context.Context, q *sqlc.Queries, tenantID string) (bool, error) {
	ok, err := q.TenantAllowsRelay(ctx, tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return ok, err
}

func callerIsSuperAdmin(ctx context.Context) bool {
	_, p, err := scopeAndPrincipal(ctx)
	return err == nil && p.SuperAdmin
}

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

func (s *TargetService) RelaySelectable(ctx context.Context) (bool, error) {
	var out bool
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		var err error
		_, out, err = s.entryChoices(ctx, q, sc.tenantID)
		return err
	})
	return out, err
}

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

type RelaySettingsView struct {
	domain.RelaySettings
	RelayAvailable bool
}

func (s *PlatformService) GetRelaySettings(ctx context.Context) (RelaySettingsView, error) {
	var out RelaySettingsView
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		v, err := relaySettings(ctx, q)
		out = RelaySettingsView{RelaySettings: v, RelayAvailable: s.deploy.RelayAvailable}
		return err
	})
	return out, err
}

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

type RelayCertRenewalPage struct {
	Items         []RelayCertRenewalView
	NextPageToken string
}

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

type RelayRenewalGate struct {
	store   Store
	clock   clock.Clock
	replica string
	logger  *slog.Logger
}

func NewRelayRenewalGate(st Store, clk clock.Clock, replica string, logger *slog.Logger) *RelayRenewalGate {
	return &RelayRenewalGate{store: st, clock: clk, replica: replica, logger: logger}
}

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
