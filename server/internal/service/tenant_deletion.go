package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// DefaultTenantDeletionGrace 是租户删除宽限期（需求文档 §6.8.2，默认 30 天）。
const DefaultTenantDeletionGrace = 30 * 24 * time.Hour

// TenantDeletionService 实现租户删除（需求文档 §6.8.2，P1；M5 T1）：进入宽限期（停止全部实例、成员不能进入，租户管理员与超级管理员
// 可以撤销），到期后由清除任务删除实例、快照与对象存储中的数据，最后删除租户记录（其余租户数据随之级联删除）；审计日志保留。
type TenantDeletionService struct {
	store     Store
	audit     *audit.Recorder
	clock     clock.Clock
	queue     *lifecycle.Queue
	instances *InstanceService
	snapshots *SnapshotService
	objects   SnapshotObjects
	notifier  *notify.Notifier
	grace     time.Duration
	logger    *slog.Logger
}

// NewTenantDeletionService 创建 TenantDeletionService。objects 为 nil 时没有对象存储需要清理；grace 为 0 时取默认值。
func NewTenantDeletionService(s Store, rec *audit.Recorder, c clock.Clock, q *lifecycle.Queue, instances *InstanceService,
	snapshots *SnapshotService, objects SnapshotObjects, n *notify.Notifier, grace time.Duration, logger *slog.Logger,
) *TenantDeletionService {
	if grace <= 0 {
		grace = DefaultTenantDeletionGrace
	}
	return &TenantDeletionService{
		store: s, audit: rec, clock: c, queue: q, instances: instances, snapshots: snapshots, objects: objects,
		notifier: n, grace: grace, logger: logger,
	}
}

// RequestDeletion 让当前租户进入删除宽限期：租户管理员或超级管理员，必须输入租户的 slug 确认。全部实例转为停止，
// 普通成员不能进入该租户；租户管理员仍可登录并撤销删除。
func (s *TenantDeletionService) RequestDeletion(ctx context.Context, confirmSlug, reason string) (*TenantView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantUpdate); err != nil {
		return nil, err
	}
	reason = strings.TrimSpace(reason)
	if len([]rune(reason)) > 500 {
		return nil, invalidArgument("reason", errors.New("reason must be at most 500 characters"))
	}
	now := s.clock.Now()
	var (
		v     *TenantView
		mails []pendingNotice
	)
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		t, err := q.GetTenant(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		if confirmSlug != t.Slug {
			return invalidArgument("confirm_slug", errors.New("confirm_slug must equal the tenant slug"))
		}
		if t.Status == domain.TenantDeleting {
			return errs.New(errs.CodeInvalidState, "tenant is already being deleted").WithDetails(map[string]any{"status": t.Status})
		}
		if t, err = q.MarkTenantDeleting(ctx, sqlc.MarkTenantDeletingParams{ID: t.ID, DeleteAfter: ts(now.Add(s.grace))}); err != nil {
			return err
		}
		stopped, err := s.queue.RequestStop(ctx, q, tx, lifecycle.StopFilter{TenantID: t.ID}, lifecycle.Actor{UserID: p.UserID})
		if err != nil {
			return err
		}
		if mails, err = s.notifyAdmins(ctx, q, t, "tenant_deletion_scheduled", now); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteTenant", ResourceType: "tenant", ResourceID: t.ID,
			Params: map[string]any{"reason": reason, "delete_after": t.DeleteAfter.Time, "instances_stopping": stopped},
		}); err != nil {
			return err
		}
		v, err = loadView(ctx, q, t.ID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("delete tenant %s: %w", sc.TenantID, err)
	}
	s.send(ctx, mails)
	return v, nil
}

// Restore 取消删除，租户回到删除前的状态（租户管理员或超级管理员；实例保持停止，由成员手动启动）。
func (s *TenantDeletionService) Restore(ctx context.Context) (*TenantView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantCancelDeletion); err != nil {
		return nil, err
	}
	now := s.clock.Now()
	var (
		v     *TenantView
		mails []pendingNotice
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		current, err := q.GetTenant(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		if err := validateTenantDeletionRestore(current, now); err != nil {
			return err
		}
		t, err := q.RestoreDeletingTenant(ctx, sqlc.RestoreDeletingTenantParams{ID: sc.TenantID, Now: ts(now)})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.New(errs.CodeInvalidState, "tenant deletion grace period has ended")
		}
		if err != nil {
			return err
		}
		if mails, err = s.notifyAdmins(ctx, q, t, "tenant_deletion_cancelled", now); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "restoreTenant", ResourceType: "tenant", ResourceID: t.ID, Params: map[string]any{"status": t.Status},
		}); err != nil {
			return err
		}
		v, err = loadView(ctx, q, t.ID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("restore tenant %s: %w", sc.TenantID, err)
	}
	s.send(ctx, mails)
	return v, nil
}

func validateTenantDeletionRestore(t sqlc.Tenant, now time.Time) error {
	if !domain.TenantDeletionCancellable(t.Status, t.DeleteAfter.Time, now) {
		return errs.New(errs.CodeInvalidState, "tenant deletion grace period has ended").WithDetails(map[string]any{"status": t.Status})
	}
	return nil
}

// SweepDeletions 清除宽限期已到的租户（周期任务，平台作用域）。每个租户分步进行，任何一步没有完成时下次继续：
// 1. 强制删除全部实例（实例上有进行中的操作时等待）；2. 删除快照与租户前缀下的全部对象；3. 删除租户记录。
func (s *TenantDeletionService) SweepDeletions(ctx context.Context, now time.Time) error {
	var tenants []sqlc.Tenant
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		tenants, err = q.ListTenantsToPurge(ctx, ts(now))
		return err
	}); err != nil {
		return fmt.Errorf("list tenants to purge: %w", err)
	}
	for _, t := range tenants {
		if err := s.purge(ctx, t); err != nil {
			s.logger.WarnContext(ctx, "tenant purge step failed", "tenant_id", t.ID, "error", err)
		}
	}
	return nil
}

func (s *TenantDeletionService) purge(ctx context.Context, t sqlc.Tenant) error {
	scope := store.Scope{TenantID: t.ID}
	var remaining int
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		insts, err := q.ListUnpurgedTenantInstances(ctx, t.ID)
		remaining = len(insts)
		return err
	}); err != nil {
		return err
	}
	if remaining > 0 {
		return s.purgeInstances(ctx, t)
	}
	var snapshots []string
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var err error
		snapshots, err = q.ListTenantSnapshotIDs(ctx, t.ID)
		return err
	}); err != nil {
		return err
	}
	for _, id := range snapshots {
		if err := s.snapshots.RemoveSystem(ctx, t.ID, id, "tenant deleted"); err != nil {
			return err
		}
	}
	if s.objects != nil {
		os, err := objectstore.TenantScope(t.ID)
		if err != nil {
			return err
		}
		objs, err := s.objects.List(ctx, os, "")
		if err != nil {
			return fmt.Errorf("list tenant objects: %w", err)
		}
		for _, o := range objs {
			if err := s.objects.Delete(ctx, os, o.Key); err != nil {
				return fmt.Errorf("delete tenant object: %w", err)
			}
		}
	}
	// 审计在删除前写入（删除后 audit_logs.tenant_id 置空），参数保留租户的标识以便追溯。
	return s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: t.ID, ActorType: audit.ActorSystem, ActorID: "system",
			Action: "purgeTenant", ResourceType: "tenant", ResourceID: t.ID,
			Params: map[string]any{"tenant_id": t.ID, "slug": t.Slug, "name": t.Name, "snapshots": len(snapshots)},
		}); err != nil {
			return err
		}
		n, err := q.DeleteTenant(ctx, t.ID)
		if err != nil {
			return err
		}
		if n == 1 {
			s.logger.InfoContext(ctx, "tenant purged", "tenant_id", t.ID, "slug", t.Slug)
		}
		return nil
	})
}

// purgeInstances 为每个尚未清除的实例发起强制删除；实例上有进行中的操作或处于过渡状态时跳过，下次再试。
func (s *TenantDeletionService) purgeInstances(ctx context.Context, t sqlc.Tenant) error {
	var insts []sqlc.AgentInstance
	if err := s.store.WithScope(ctx, store.Scope{TenantID: t.ID}, func(q *sqlc.Queries) error {
		var err error
		insts, err = q.ListUnpurgedTenantInstances(ctx, t.ID)
		return err
	}); err != nil {
		return err
	}
	for _, inst := range insts {
		err := s.store.WithScopeTx(ctx, store.Scope{TenantID: t.ID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: t.ID, ID: inst.ID})
			if err != nil {
				return err
			}
			if cur.State == string(domain.StateDeleting) ||
				domain.CheckAction(domain.InstanceState(cur.State), domain.ActionForceDelete, true) != nil {
				return nil // 过渡状态或清除中：等待
			}
			_, _, err = s.instances.delete(ctx, q, tx, cur, true, lifecycle.Actor{System: true}, "")
			if errors.Is(err, domain.ErrOperationInProgress) {
				return nil
			}
			return err
		})
		if err != nil {
			s.logger.WarnContext(ctx, "purge instance of deleted tenant", "tenant_id", t.ID, "instance_id", inst.ID, "error", err)
		}
	}
	return nil
}

func (s *TenantDeletionService) notifyAdmins(ctx context.Context, q *sqlc.Queries, t sqlc.Tenant, key string, now time.Time) ([]pendingNotice, error) {
	if s.notifier == nil {
		return nil, nil
	}
	admins, err := q.ListTenantAdminContacts(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	data := map[string]any{"Tenant": t.Name}
	if t.DeleteAfter.Valid {
		data["DeleteAfter"] = t.DeleteAfter.Time.UTC().Format("2006-01-02 15:04 UTC")
	}
	out := make([]pendingNotice, 0, len(admins))
	for _, a := range admins {
		locale := i18n.Resolve(a.Locale.String)
		title, body, err := s.notifier.Render(key, locale, data)
		if err != nil {
			return nil, err
		}
		if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
			ID: ids.New(ids.Notification), UserID: a.ID, TenantID: text(t.ID), Type: "tenant." + key,
			Title: title, Body: body, Data: []byte(`{}`), CreatedAt: ts(now),
		}); err != nil {
			return nil, err
		}
		out = append(out, pendingNotice{to: a.Email, locale: locale, key: key, data: data})
	}
	return out, nil
}

func (s *TenantDeletionService) send(ctx context.Context, mails []pendingNotice) {
	if !s.notifier.MailEnabled() {
		return
	}
	for _, m := range mails {
		if err := s.notifier.SendTemplate(ctx, m.to, m.locale, m.key, m.data); err != nil {
			s.logger.DebugContext(ctx, "tenant deletion mail not sent", "error", err)
		}
	}
}
