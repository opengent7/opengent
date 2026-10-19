package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func (s *RuntimeRolloutService) sweepBlocked(ctx context.Context, now time.Time) error {
	after := ""
	for {
		var rows []sqlc.AgentInstance
		err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			rows, err = q.ListBlockedRuntimeInstances(ctx, sqlc.ListBlockedRuntimeInstancesParams{AfterID: after, MaxRows: runtimeRolloutBatch})
			return err
		})
		if err != nil {
			return fmt.Errorf("list blocked runtime instances: %w", err)
		}
		for _, inst := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.upgradeBlocked(ctx, inst, now); err != nil {
				return fmt.Errorf("upgrade blocked runtime instance %s: %w", inst.ID, err)
			}
		}
		if len(rows) < runtimeRolloutBatch {
			return nil
		}
		after = rows[len(rows)-1].ID
	}
}

func (s *RuntimeRolloutService) upgradeBlocked(ctx context.Context, candidate sqlc.AgentInstance, now time.Time) error {
	var mail *pendingMail
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: candidate.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: candidate.TenantID, ID: candidate.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		rv, err := q.GetRuntimeVersion(ctx, inst.RuntimeVersionID)
		if err != nil {
			return err
		}
		if rv.Status != domain.RuntimeBlocked || !runtimeRolloutEligible(inst, "") {
			return nil
		}
		if mail, err = s.notifyBlocked(ctx, q, inst, rv, now); err != nil {
			return err
		}
		target, err := q.GetDefaultRuntimeVersion(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if target.Status != domain.RuntimePublished || target.ID == inst.RuntimeVersionID {
			return nil
		}
		if !inst.PendingRuntimeVersionID.Valid || inst.PendingRuntimeVersionID.String != target.ID {
			if _, err := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{TenantID: inst.TenantID, ID: inst.ID, RuntimeVersionID: text(target.ID)}); err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "upgradeBlockedRuntime", ResourceType: "instance", ResourceID: inst.ID,
				Params: map[string]any{"from": rv.ID, "to": target.ID},
			}); err != nil {
				return err
			}
		}
		_, err = s.restartIdle(ctx, q, tx, inst, now)
		return err
	})
	if err == nil && mail != nil && s.notifier.MailEnabled() {
		if err := s.notifier.SendTemplate(ctx, mail.to, mail.locale, mail.key, mail.data); err != nil {
			s.logger.WarnContext(ctx, "blocked runtime notice mail failed", "instance_id", candidate.ID, "error", err)
		}
	}
	return err
}

func (s *RuntimeRolloutService) notifyBlocked(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, rv sqlc.RuntimeVersion, now time.Time) (*pendingMail, error) {
	if s.notifier == nil {
		return nil, nil
	}
	inserted, err := q.RecordBlockedRuntimeNotice(ctx, sqlc.RecordBlockedRuntimeNoticeParams{TenantID: inst.TenantID, InstanceID: inst.ID, RuntimeVersionID: rv.ID})
	if err != nil || inserted == 0 {
		return nil, err
	}
	owner, err := q.GetUser(ctx, inst.OwnerID)
	if err != nil {
		return nil, err
	}
	locale := i18n.Resolve(owner.Locale.String)
	data := map[string]any{"Instance": inst.Name, "Version": rv.Version, "URL": s.notifier.Link("/")}
	title, body, err := s.notifier.Render("runtime_blocked", locale, data)
	if err != nil {
		return nil, err
	}
	ref, err := json.Marshal(map[string]string{"instance_id": inst.ID, "runtime_version_id": rv.ID})
	if err != nil {
		return nil, err
	}
	if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{ID: ids.New(ids.Notification), UserID: owner.ID, TenantID: text(inst.TenantID), Type: "runtime.blocked", Title: title, Body: body, Data: ref, CreatedAt: ts(now)}); err != nil {
		return nil, err
	}
	return &pendingMail{to: owner.Email, locale: locale, key: "runtime_blocked", data: data}, nil
}

func (s *RuntimeRolloutService) notifyRolloutPaused(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, now time.Time) error {
	if s.notifier == nil {
		return nil
	}
	admins, err := q.ListRuntimeRolloutSuperAdmins(ctx)
	if err != nil {
		return err
	}
	ref, err := json.Marshal(map[string]string{"rollout_id": r.ID})
	if err != nil {
		return err
	}
	for _, admin := range admins {
		title, body, err := s.notifier.Render("runtime_rollout_paused", i18n.Resolve(admin.Locale.String), map[string]any{"Rollout": r.ID, "Blocked": r.PauseReason == "target_runtime_blocked", "Threshold": r.FailureThresholdPercent})
		if err != nil {
			return err
		}
		// Notifications already support a null tenant for platform recipients.
		if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{ID: ids.New(ids.Notification), UserID: admin.ID, Type: "runtime_rollout.paused", Title: title, Body: body, Data: ref, CreatedAt: ts(now)}); err != nil {
			return err
		}
	}
	return nil
}
