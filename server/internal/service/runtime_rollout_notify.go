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
	"github.com/opengent7/opengent/server/internal/lifecycle"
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
	inUse := s.inUse(ctx, candidate, now)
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
		inserted, err := q.RecordBlockedRuntimeNotice(ctx, sqlc.RecordBlockedRuntimeNoticeParams{TenantID: inst.TenantID, InstanceID: inst.ID, RuntimeVersionID: rv.ID})
		if err != nil {
			return err
		}
		if inserted > 0 {
			if mail, err = s.notifyBlocked(ctx, q, inst, rv, now); err != nil {
				return err
			}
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
		// 自定义镜像（CI5，plan 3.3、第 41 项）：先为推荐版本构建；构建失败、构建服务不可用或 24 小时内未就绪时，回退到推荐
		// 版本的标准镜像并发出警告。已回退（待生效为标准镜像）的实例不再判断。
		pendingImage, err := domain.ParsePendingImage(inst.PendingImage)
		if err != nil {
			return err
		}
		if inst.CustomImageID.Valid && (pendingImage == nil || pendingImage.CustomImageID != nil) {
			since, err := q.GetBlockedRuntimeNoticeTime(ctx, sqlc.GetBlockedRuntimeNoticeTimeParams{TenantID: inst.TenantID, InstanceID: inst.ID, RuntimeVersionID: rv.ID})
			if err != nil {
				return err
			}
			action, reason, err := s.imageDecision(ctx, q, inst, target.ID, true, since.Time, now)
			if err != nil {
				return err
			}
			switch action {
			case domain.ImageActionWait:
				return nil
			case domain.ImageActionFallback:
				if inst, err = s.fallbackToStandardImage(ctx, q, inst, target, reason, now); err != nil {
					return err
				}
			}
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
		_, err = s.restartIdle(ctx, q, tx, inst, inUse, now)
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

// fallbackToStandardImage 让使用自定义镜像的实例在下次启动时改用推荐版本的标准镜像（Runtime 被拉黑且镜像无法及时重建，
// 第 41 项）：记录待生效的标准镜像，发出实例警告 custom_image_unavailable，通知所有者并写审计。
func (s *RuntimeRolloutService) fallbackToStandardImage(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, target sqlc.RuntimeVersion,
	reason string, now time.Time,
) (sqlc.AgentInstance, error) {
	imageID := inst.CustomImageID.String
	cur, err := q.SetPendingImage(ctx, sqlc.SetPendingImageParams{TenantID: inst.TenantID, ID: inst.ID, PendingImage: domain.MarshalPendingImage("")})
	if err != nil {
		return inst, err
	}
	if err := lifecycle.EmitInstanceWarning(ctx, q, cur, map[string]any{
		"code": lifecycle.WarningCustomImageUnavailable, "custom_image_id": imageID, "runtime_version_id": target.ID, "reason": reason,
	}); err != nil {
		return cur, err
	}
	// 事件只推送给在线的客户端；同时保存在实例上（第 83 项），离线的客户端与不能读审计的角色也能看到原因。
	if cur, err = q.SetInstanceImageWarning(ctx, sqlc.SetInstanceImageWarningParams{
		TenantID: inst.TenantID, ID: inst.ID, ImageWarning: domain.MarshalImageWarning(domain.InstanceImageWarning{
			Code: domain.WarningCustomImageUnavailable, CustomImageID: imageID, RuntimeVersionID: target.ID, Reason: reason, OccurredAt: now,
		}),
	}); err != nil {
		return cur, err
	}
	if err := s.audit.Record(ctx, q, audit.Entry{
		TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "fallbackCustomImage", ResourceType: "instance", ResourceID: inst.ID,
		Params: map[string]any{"custom_image_id": imageID, "runtime_version_id": target.ID, "reason": reason},
	}); err != nil {
		return cur, err
	}
	s.logger.WarnContext(ctx, "custom image unavailable on the recommended runtime; falling back to the standard image",
		"instance_id", inst.ID, "custom_image_id", imageID, "runtime_version_id", target.ID, "reason", reason)
	if s.notifier == nil {
		return cur, nil
	}
	owner, err := q.GetUser(ctx, inst.OwnerID)
	if err != nil {
		return cur, err
	}
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: imageID})
	if err != nil {
		return cur, err
	}
	title, body, err := s.notifier.Render("custom_image_unavailable", i18n.Resolve(owner.Locale.String),
		map[string]any{"Instance": inst.Name, "Image": img.Name, "Version": target.Version})
	if err != nil {
		return cur, err
	}
	ref, err := json.Marshal(map[string]string{"instance_id": inst.ID, "custom_image_id": imageID, "runtime_version_id": target.ID, "reason": reason})
	if err != nil {
		return cur, err
	}
	return cur, q.CreateNotification(ctx, sqlc.CreateNotificationParams{
		ID: ids.New(ids.Notification), UserID: owner.ID, TenantID: text(inst.TenantID), Type: "custom_image.unavailable",
		Title: title, Body: body, Data: ref, CreatedAt: ts(now),
	})
}

// notifyFailedAutoBuilds 通知租户管理员：Runtime 发布或拉黑触发的自动重建失败或被拒绝（每个构建只通知一次，plan 3.3）。
func (s *RuntimeRolloutService) notifyFailedAutoBuilds(ctx context.Context, now time.Time) error {
	var rows []sqlc.ListUnnotifiedFailedAutoBuildsRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListUnnotifiedFailedAutoBuilds(ctx)
		return err
	}); err != nil {
		return fmt.Errorf("list failed automatic image builds: %w", err)
	}
	for _, b := range rows {
		err := s.store.WithScope(ctx, store.Scope{TenantID: b.TenantID}, func(q *sqlc.Queries) error {
			n, err := q.MarkImageBuildFailureNotified(ctx, sqlc.MarkImageBuildFailureNotifiedParams{TenantID: b.TenantID, ID: b.ID})
			if err != nil || n == 0 || s.notifier == nil {
				return err
			}
			admins, err := q.ListTenantAdminContacts(ctx, b.TenantID)
			if err != nil {
				return err
			}
			ref, err := json.Marshal(map[string]any{"build_id": b.ID, "custom_image_id": b.CustomImageID, "runtime_version_id": b.RuntimeVersionID, "error_code": b.ErrorCode})
			if err != nil {
				return err
			}
			for _, a := range admins {
				title, body, err := s.notifier.Render("custom_image_build_failed", i18n.Resolve(a.Locale.String),
					map[string]any{"Image": b.ImageName, "Revision": b.Revision, "Version": b.RuntimeVersion})
				if err != nil {
					return err
				}
				if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
					ID: ids.New(ids.Notification), UserID: a.ID, TenantID: text(b.TenantID), Type: "custom_image.build_failed",
					Title: title, Body: body, Data: ref, CreatedAt: ts(now),
				}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("notify failed image build %s: %w", b.ID, err)
		}
	}
	return nil
}
