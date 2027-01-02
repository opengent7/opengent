package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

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

const DefaultTenantDeletionGrace = 30 * 24 * time.Hour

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

func (s *TenantDeletionService) RequestDeletion(ctx context.Context, confirmSlug, reason string) (*TenantView, error) {
	if err := requireHumanSession(ctx); err != nil {
		return nil, err
	}
	sc, p, err := tenantAuth(ctx, authz.TenantUpdate)
	if err != nil {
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
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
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
		if err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, t.ID)
	})
	if err != nil {
		return nil, fmt.Errorf("delete tenant %s: %w", sc.TenantID, err)
	}
	invalidateModelGatewayCache(sc.TenantID)
	s.send(ctx, mails)
	return v, nil
}

func (s *TenantDeletionService) Restore(ctx context.Context) (*TenantView, error) {
	sc, _, err := tenantAuth(ctx, authz.TenantCancelDeletion)
	if err != nil {
		return nil, err
	}
	now := s.clock.Now()
	var (
		v     *TenantView
		mails []pendingNotice
	)
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		current, err := q.GetTenant(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		if err := validateTenantDeletionRestore(current, now); err != nil {
			return err
		}
		t, err := q.RestoreDeletingTenant(ctx, sqlc.RestoreDeletingTenantParams{ID: sc.TenantID, Now: ts(now)})
		if err != nil {
			return notFoundOrCode(err, errs.CodeInvalidState, "tenant deletion grace period has ended")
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
		if err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, sc.TenantID)
	})
	if err != nil {
		return nil, fmt.Errorf("restore tenant %s: %w", sc.TenantID, err)
	}
	invalidateModelGatewayCache(sc.TenantID)
	s.send(ctx, mails)
	return v, nil
}

func validateTenantDeletionRestore(t sqlc.Tenant, now time.Time) error {
	if !domain.TenantDeletionCancellable(t.Status, t.DeleteAfter.Time, now) {
		return errs.New(errs.CodeInvalidState, "tenant deletion grace period has ended").WithDetails(map[string]any{"status": t.Status})
	}
	return nil
}

func (s *TenantDeletionService) SweepDeletions(ctx context.Context, now time.Time) error {
	nowTS := ts(now)
	var tenants []sqlc.Tenant
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		listed, err := q.ListTenantsToPurge(ctx, nowTS)
		if err != nil {
			return err
		}
		tenants = listed
		return nil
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
	var insts []sqlc.AgentInstance
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var err error
		insts, err = q.ListUnpurgedTenantInstances(ctx, t.ID)
		return err
	}); err != nil {
		return err
	}
	if len(insts) > 0 {
		return s.purgeInstances(ctx, t, insts)
	}
	var snapshots []string
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var err error
		snapshots, err = q.ListTenantSnapshotIDs(ctx, t.ID)
		return err
	}); err != nil {
		return err
	}
	if len(snapshots) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.snapshots.RemoveSystemBatch(ctx, t.ID, snapshots, "tenant deleted"); err != nil {
			return err
		}
	}
	if s.objects != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		os, err := objectstore.TenantScope(t.ID)
		if err != nil {
			return err
		}
		objs, err := s.objects.List(ctx, os, "")
		if err != nil {
			return fmt.Errorf("list tenant objects: %w", err)
		}
		keys := make([]string, len(objs))
		for i, o := range objs {
			keys[i] = o.Key
		}
		if err := deleteObjectsBatch(ctx, s.objects, os, keys); err != nil {
			return fmt.Errorf("delete tenant object: %w", err)
		}
	}
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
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
			return notifyModelGatewayConfigChangedTx(ctx, tx, t.ID)
		}
		return nil
	})
	if err == nil {
		invalidateModelGatewayCache(t.ID)
	}
	return err
}

const tenantPurgeInstanceConcurrency = 8

func (s *TenantDeletionService) purgeInstances(ctx context.Context, t sqlc.Tenant, insts []sqlc.AgentInstance) error {
	purgeOne := func(inst sqlc.AgentInstance) {
		if ctx.Err() != nil {
			return
		}
		err := s.store.WithScopeTx(ctx, store.Scope{TenantID: t.ID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: t.ID, ID: inst.ID})
			if err != nil {
				return err
			}
			if cur.State == string(domain.StateDeleting) ||
				domain.CheckAction(domain.InstanceState(cur.State), domain.ActionForceDelete, true) != nil {
				return nil
			}
			_, _, err = s.instances.delete(ctx, q, tx, cur, true, lifecycle.Actor{System: true}, "")
			if errors.Is(err, domain.ErrOperationInProgress) {
				return nil
			}
			return err
		})
		if err != nil && s.logger != nil {
			s.logger.WarnContext(ctx, "purge instance of deleted tenant", "tenant_id", t.ID, "instance_id", inst.ID, "error", err)
		}
	}
	if len(insts) == 1 {
		purgeOne(insts[0])
		return nil
	}
	var eg errgroup.Group
	eg.SetLimit(tenantPurgeInstanceConcurrency)
	for _, inst := range insts {
		if ctx.Err() != nil {
			break
		}
		target := inst
		eg.Go(func() error {
			purgeOne(target)
			return nil
		})
	}
	_ = eg.Wait()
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
	if len(admins) == 0 {
		return []pendingNotice{}, nil
	}
	data := map[string]any{"Tenant": t.Name}
	if t.DeleteAfter.Valid {
		data["DeleteAfter"] = t.DeleteAfter.Time.UTC().Format("2006-01-02 15:04 UTC")
	}
	type renderedText struct {
		title string
		body  string
	}
	rendered := make(map[string]renderedText, 2)
	emptyJSON := []byte(`{}`)
	rows := make([]notificationBatchRow, 0, len(admins))
	out := make([]pendingNotice, 0, len(admins))
	for _, a := range admins {
		locale := i18n.Resolve(a.Locale.String)
		rt, ok := rendered[locale]
		if !ok {
			title, body, err := s.notifier.Render(key, locale, data)
			if err != nil {
				return nil, err
			}
			rt = renderedText{title: title, body: body}
			rendered[locale] = rt
		}
		rows = append(rows, notificationBatchRow{
			id:     ids.New(ids.Notification),
			userID: a.ID,
			title:  rt.title,
			body:   rt.body,
			data:   emptyJSON,
		})
		out = append(out, pendingNotice{to: a.Email, locale: locale, key: key, data: data})
	}
	if err := createNotificationsBatch(ctx, q, text(t.ID), "tenant."+key, ts(now), rows); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *TenantDeletionService) send(ctx context.Context, mails []pendingNotice) {
	if len(mails) == 0 || !s.notifier.MailEnabled() {
		return
	}
	msgs := make([]notify.TemplateMessage, len(mails))
	for i, m := range mails {
		msgs[i] = notify.TemplateMessage{
			To:     m.to,
			Locale: m.locale,
			Key:    m.key,
			Data:   m.data,
		}
	}
	if err := s.notifier.SendTemplateMany(ctx, msgs); err != nil && s.logger != nil {
		s.logger.DebugContext(ctx, "tenant deletion mail not sent", "error", err)
	}
}
