package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const blockedPrefilterBatchSQL = `
WITH req AS (
	SELECT
		u.ord,
		u.tenant_id,
		u.instance_id,
		u.runtime_version_id,
		u.last_rollout_id
	FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]) WITH ORDINALITY
		AS u(tenant_id, instance_id, runtime_version_id, last_rollout_id, ord)
)
SELECT
	req.ord,
	EXISTS (
		SELECT 1 FROM runtime_blocked_notices n
		WHERE n.tenant_id = req.tenant_id
		  AND n.instance_id = req.instance_id
		  AND n.runtime_version_id = req.runtime_version_id
	) AS has_notice,
	EXISTS (
		SELECT 1 FROM operations o
		WHERE o.tenant_id = req.tenant_id
		  AND o.instance_id = req.instance_id
		  AND o.status IN ('pending', 'running')
	) AS has_active_op,
	EXISTS (
		SELECT 1 FROM instance_recoveries ir
		WHERE ir.tenant_id = req.tenant_id
		  AND ir.instance_id = req.instance_id
	) AS has_recovery,
	(
		req.last_rollout_id <> ''
		AND EXISTS (
			SELECT 1 FROM runtime_rollouts rr
			WHERE rr.id = req.last_rollout_id
			  AND rr.rollback_status = 'rolling_back'
		)
	) AS has_active_rollback
FROM req
ORDER BY req.ord`

type blockedPrefilterMeta struct {
	hasNotice         bool
	hasActiveOp       bool
	hasRecovery       bool
	hasActiveRollback bool
}

func (s *RuntimeRolloutService) loadBlockedPrefilterPage(
	ctx context.Context,
	pool *pgxpool.Pool,
	rows []sqlc.AgentInstance,
	loadDefault bool,
) ([]blockedPrefilterMeta, sqlc.RuntimeVersion, bool, error) {
	n := len(rows)
	tenantIDs := make([]string, n)
	instanceIDs := make([]string, n)
	runtimeIDs := make([]string, n)
	rolloutIDs := make([]string, n)
	for i, inst := range rows {
		tenantIDs[i] = inst.TenantID
		instanceIDs[i] = inst.ID
		runtimeIDs[i] = inst.RuntimeVersionID
		rolloutIDs[i] = inst.LastRuntimeRolloutID
	}
	metas := make([]blockedPrefilterMeta, n)
	var (
		defaultRV    sqlc.RuntimeVersion
		hasDefaultRV bool
	)
	err := runPlatformBatchSQL(ctx, pool, true, func(b *pgx.Batch) {
		if loadDefault {
			capQ := sqlc.New(&serviceBatchCaptureDBTX{batch: b})
			_, _ = capQ.GetDefaultRuntimeVersion(ctx)
		}
		b.Queue(blockedPrefilterBatchSQL, tenantIDs, instanceIDs, runtimeIDs, rolloutIDs)
	}, func(br pgx.BatchResults) error {
		if loadDefault {
			repQ := sqlc.New(&serviceBatchReplayDBTX{br: br})
			rv, derr := repQ.GetDefaultRuntimeVersion(ctx)
			if derr != nil && !errors.Is(derr, pgx.ErrNoRows) {
				return derr
			}
			if derr == nil {
				defaultRV = rv
				hasDefaultRV = true
			}
		}
		pRows, perr := br.Query()
		if perr != nil {
			return perr
		}
		defer pRows.Close()
		for pRows.Next() {
			var (
				ord int64
				m   blockedPrefilterMeta
			)
			if serr := pRows.Scan(&ord, &m.hasNotice, &m.hasActiveOp, &m.hasRecovery, &m.hasActiveRollback); serr != nil {
				return serr
			}
			if ord >= 1 && int(ord) <= len(metas) {
				metas[ord-1] = m
			}
		}
		return pRows.Err()
	})
	return metas, defaultRV, hasDefaultRV, err
}

func (s *RuntimeRolloutService) sweepBlocked(ctx context.Context, now time.Time) error {
	pool := storePool(s.store)
	var (
		defaultLoaded bool
		defaultRV     sqlc.RuntimeVersion
		hasDefaultRV  bool
		defaultKnown  []int
		defaultMigOK  bool
	)
	after := ""
	for {
		var rows []sqlc.AgentInstance
		params := sqlc.ListBlockedRuntimeInstancesParams{AfterID: after, MaxRows: runtimeRolloutBatch}
		err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			r, err := q.ListBlockedRuntimeInstances(ctx, params)
			if err != nil {
				return err
			}
			rows = r
			return nil
		})
		if err != nil {
			return fmt.Errorf("list blocked runtime instances: %w", err)
		}
		if pool != nil && len(rows) > 0 {
			metas, rv, hasRV, perr := s.loadBlockedPrefilterPage(ctx, pool, rows, !defaultLoaded)
			if perr != nil {
				return fmt.Errorf("prefilter blocked runtime instances: %w", perr)
			}
			if !defaultLoaded {
				defaultLoaded = true
				defaultRV = rv
				hasDefaultRV = hasRV
				if hasDefaultRV {
					if parsed, merr := domain.ParseRuntimeT3V2Migrations(defaultRV.T3V2Migrations); merr == nil {
						defaultKnown = parsed
						defaultMigOK = true
					}
				}
			}
			for i, inst := range rows {
				if err := ctx.Err(); err != nil {
					return err
				}
				m := metas[i]
				blockedFromUpgrade := m.hasActiveOp || m.hasRecovery || m.hasActiveRollback ||
					!hasDefaultRV || defaultRV.Status != domain.RuntimePublished || defaultRV.ID == inst.RuntimeVersionID
				if !blockedFromUpgrade && defaultMigOK && effectiveInstanceRuntimeVersionID(inst) != defaultRV.ID &&
					(inst.T3MigrationUnverifiedRuntimeID == "" || inst.T3MigrationUnverifiedRuntimeID == defaultRV.ID) {
					if recorded, rerr := domain.ParseT3RecordedMigrations(inst.T3RecordedMigrations); rerr == nil {
						compat := domain.EvaluateT3MigrationCompatibility(recorded, defaultKnown, inst.T3MigrationUnverifiedRuntimeID, nil, false, defaultRV.ID)
						if !compat.Compatible {
							blockedFromUpgrade = true
						}
					}
				}
				if m.hasNotice {
					if blockedFromUpgrade {
						continue
					}
					if inst.LastRuntimeRolloutID == "" &&
						inst.PendingRuntimeVersionID.Valid && inst.PendingRuntimeVersionID.String == defaultRV.ID &&
						!inst.CustomImageID.Valid &&
						(!lifecycle.IdleCandidate(inst, now) || s.activity == nil) {
						continue
					}
				}
				skipPrepareIdle := blockedFromUpgrade || !lifecycle.IdleCandidate(inst, now) || s.activity == nil
				if err := s.upgradeBlockedWithHint(ctx, inst, now, skipPrepareIdle); err != nil {
					return fmt.Errorf("upgrade blocked runtime instance %s: %w", inst.ID, err)
				}
			}
		} else {
			for _, inst := range rows {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := s.upgradeBlocked(ctx, inst, now); err != nil {
					return fmt.Errorf("upgrade blocked runtime instance %s: %w", inst.ID, err)
				}
			}
		}
		if len(rows) < runtimeRolloutBatch {
			return nil
		}
		after = rows[len(rows)-1].ID
	}
}

func (s *RuntimeRolloutService) upgradeBlocked(ctx context.Context, candidate sqlc.AgentInstance, now time.Time) error {
	return s.upgradeBlockedWithHint(ctx, candidate, now, false)
}

func (s *RuntimeRolloutService) upgradeBlockedWithHint(ctx context.Context, candidate sqlc.AgentInstance, now time.Time, skipPrepareIdle bool) error {
	var mail *pendingMail
	permit := idleRestartPermit{inUse: true}
	if !skipPrepareIdle {
		var perr error
		permit, perr = s.prepareIdleRestart(ctx, candidate, now)
		if perr != nil {
			return perr
		}
	}
	var attemptedOpID string
	txErr := s.store.WithScopeTx(ctx, store.Scope{TenantID: candidate.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		attemptedOpID = ""
		mail = nil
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
		if inst.LastRuntimeRolloutID != "" {
			r, err := q.GetRuntimeRollout(ctx, inst.LastRuntimeRolloutID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil && r.RollbackStatus == domain.RuntimeRolloutRollbackRollingBack {
				return nil
			}
		}
		if _, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID}); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: inst.TenantID, InstanceID: inst.ID}); !errors.Is(err, pgx.ErrNoRows) {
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
		compat, err := checkInstanceRuntimeMigrationCompatibility(ctx, q, inst, target)
		if err != nil || !compat.Compatible {
			return err
		}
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
		if inst.LastRuntimeRolloutID != "" || !inst.PendingRuntimeVersionID.Valid || inst.PendingRuntimeVersionID.String != target.ID {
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
		inUse := permit.inUse || !lifecycle.SameRuntimeRun(candidate, inst, permit.runOpID)
		op, err := s.restartIdle(ctx, q, tx, inst, inUse, now)
		if err != nil || op == nil {
			return err
		}
		if err := claimIdleRestartHolder(ctx, q, inst.TenantID, permit.holder, op.ID); err != nil {
			return err
		}
		attemptedOpID = op.ID
		return nil
	})
	if errors.Is(txErr, errIdleDrainHolderLost) {
		return nil
	}
	if rerr := s.releaseUnusedIdleRestart(ctx, candidate, permit, attemptedOpID, txErr); rerr != nil && txErr == nil {
		return rerr
	}
	if txErr == nil && mail != nil && s.notifier.MailEnabled() {
		if err := s.notifier.SendTemplate(ctx, mail.to, mail.locale, mail.key, mail.data); err != nil {
			s.logger.WarnContext(ctx, "blocked runtime notice mail failed", "instance_id", candidate.ID, "error", err)
		}
	}
	return txErr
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
	admins, err := q.ListSuperAdmins(ctx)
	if err != nil {
		return err
	}
	ref, err := json.Marshal(map[string]string{"rollout_id": r.ID})
	if err != nil {
		return err
	}
	for _, admin := range admins {
		title, body, err := s.notifier.Render("runtime_rollout_paused", i18n.Resolve(admin.Locale.String), map[string]any{
			"Rollout": r.ID, "Threshold": r.FailureThresholdPercent,
			"Blocked":         r.PauseReason == "target_runtime_blocked",
			"MetadataChanged": r.PauseReason == "runtime_metadata_or_default_changed",
		})
		if err != nil {
			return err
		}
		if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{ID: ids.New(ids.Notification), UserID: admin.ID, Type: "runtime_rollout.paused", Title: title, Body: body, Data: ref, CreatedAt: ts(now)}); err != nil {
			return err
		}
	}
	return nil
}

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

func (s *RuntimeRolloutService) notifyFailedAutoBuilds(ctx context.Context, now time.Time) error {
	var rows []sqlc.ListUnnotifiedFailedAutoBuildsRow
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		r, err := q.ListUnnotifiedFailedAutoBuilds(ctx)
		if err != nil {
			return err
		}
		rows = r
		return nil
	}); err != nil {
		return fmt.Errorf("list failed automatic image builds: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	tenantOrder := make([]string, 0, len(rows))
	byTenant := make(map[string][]sqlc.ListUnnotifiedFailedAutoBuildsRow, len(rows))
	for _, b := range rows {
		if _, exists := byTenant[b.TenantID]; !exists {
			tenantOrder = append(tenantOrder, b.TenantID)
		}
		byTenant[b.TenantID] = append(byTenant[b.TenantID], b)
	}
	notifiedAt := ts(now)
	for _, tenantID := range tenantOrder {
		builds := byTenant[tenantID]
		buildIDs := make([]string, len(builds))
		for i, b := range builds {
			buildIDs[i] = b.ID
		}
		err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			claimedIDs, err := q.MarkImageBuildFailuresNotifiedBatch(ctx, sqlc.MarkImageBuildFailuresNotifiedBatchParams{
				NotifiedAt: notifiedAt,
				TenantID:   tenantID,
				Ids:        buildIDs,
			})
			if err != nil {
				return fmt.Errorf("notify failed image builds in tenant %s: %w", tenantID, err)
			}
			if len(claimedIDs) == 0 || s.notifier == nil {
				return nil
			}
			admins, err := q.ListTenantAdminContacts(ctx, tenantID)
			if err != nil {
				return fmt.Errorf("notify failed image builds in tenant %s: %w", tenantID, err)
			}
			if len(admins) == 0 {
				return nil
			}
			claimed := make(map[string]struct{}, len(claimedIDs))
			for _, id := range claimedIDs {
				claimed[id] = struct{}{}
			}
			adminLocales := make([]string, len(admins))
			for i, a := range admins {
				adminLocales[i] = i18n.Resolve(a.Locale.String)
			}
			type renderedText struct {
				title string
				body  string
			}
			notifRows := make([]notificationBatchRow, 0, len(claimedIDs)*len(admins))
			for _, b := range builds {
				if _, ok := claimed[b.ID]; !ok {
					continue
				}
				delete(claimed, b.ID)
				ref, err := json.Marshal(map[string]any{
					"build_id":           b.ID,
					"custom_image_id":    b.CustomImageID,
					"runtime_version_id": b.RuntimeVersionID,
					"error_code":         b.ErrorCode,
				})
				if err != nil {
					return fmt.Errorf("notify failed image build %s: %w", b.ID, err)
				}
				tplData := map[string]any{"Image": b.ImageName, "Revision": b.Revision, "Version": b.RuntimeVersion}
				rendered := make(map[string]renderedText, 2)
				for i, a := range admins {
					locale := adminLocales[i]
					rt, ok := rendered[locale]
					if !ok {
						title, body, err := s.notifier.Render("custom_image_build_failed", locale, tplData)
						if err != nil {
							return fmt.Errorf("notify failed image build %s: %w", b.ID, err)
						}
						rt = renderedText{title: title, body: body}
						rendered[locale] = rt
					}
					notifRows = append(notifRows, notificationBatchRow{
						id:     ids.New(ids.Notification),
						userID: a.ID,
						title:  rt.title,
						body:   rt.body,
						data:   ref,
					})
				}
			}
			if err := createNotificationsBatch(ctx, q, text(tenantID), "custom_image.build_failed", notifiedAt, notifRows); err != nil {
				return fmt.Errorf("notify failed image builds in tenant %s: %w", tenantID, err)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}
