package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type ModelGatewayService struct {
	store               Store
	audit               *audit.Recorder
	box                 *secret.Box
	tester              ModelConnectionTester
	prober              ModelProbeClient
	subscriptions       SubscriptionTransport
	probeLimitOnce      sync.Once
	probeLimiter        ProbeLimiter
	manager             ModelManagementReader
	catalog             map[string]catalog.Entry
	notifier            *notify.Notifier
	clock               clock.Clock
	syncInterval        time.Duration
	backendCostInterval time.Duration
	logger              *slog.Logger
	failedPlugins       []string
	instanceSync        CapabilitySyncer
	autoGroups          AutoGroupReconciler
	bundledKeys         []string
	opQueue             ModelGatewayOperationQueue
	alerts              AlertEmitter
}

func (s *ModelGatewayService) SetAlertEmitter(a AlertEmitter) {
	s.alerts = a
}

func (s *ModelGatewayService) SetAutoGroupReconciler(r AutoGroupReconciler) {
	s.autoGroups = r
}

func (s *ModelGatewayService) reconcileAutoGroupsBestEffort(ctx context.Context) {
	if s.autoGroups == nil {
		return
	}
	reconcileCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if _, err := s.autoGroups.ReconcileAutoGroupsIfEnabled(reconcileCtx); err != nil {
		s.log().WarnContext(reconcileCtx, "auto-group reconciliation failed", "error", err)
	}
}

func (s *ModelGatewayService) reconcileAutoGroupsForTenantBestEffort(ctx context.Context, tenantID string) {
	if s.autoGroups == nil || tenantID == "" {
		return
	}
	reconcileCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if _, err := s.autoGroups.ReconcileAutoGroupsForTenant(reconcileCtx, tenantID); err != nil {
		s.log().WarnContext(reconcileCtx, "auto-group reconciliation failed", "tenant_id", tenantID, "error", err)
	}
}

func (s *ModelGatewayService) WithPluginIntegrityFailures(keys []string) *ModelGatewayService {
	s.failedPlugins = slices.Clone(keys)
	return s
}

func NewModelGatewayService(s Store, rec *audit.Recorder, box *secret.Box) *ModelGatewayService {
	return &ModelGatewayService{store: s, audit: rec, box: box}
}

func gatewayFieldErr(err error) error {
	var fe *domain.GatewayFieldError
	if errors.As(err, &fe) {
		return invalidArgument(fe.Field, err)
	}
	return err
}

func withGatewayAction(ctx context.Context, st Store, action authz.TenantAction, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	return withTenantAction(ctx, st, action, func(q *sqlc.Queries, sc store.Scope, _ authz.Principal) error {
		return fn(q, sc.TenantID, sc.UserID)
	})
}

func withGatewayReadBatch(ctx context.Context, st Store, action authz.TenantAction, steps ...func(q *sqlc.Queries, tenantID, userID string) error) error {
	sc, _, err := tenantAuth(ctx, action)
	if err != nil {
		return err
	}
	sc.ReadOnly = true
	if len(steps) == 0 {
		return nil
	}
	if len(steps) > 1 {
		sc.RepeatableRead = true
	}
	wrapped := make([]func(q *sqlc.Queries) error, len(steps))
	for i, step := range steps {
		if step == nil {
			continue
		}
		fn := step
		wrapped[i] = func(q *sqlc.Queries) error {
			return fn(q, sc.TenantID, sc.UserID)
		}
	}
	return withScopeReadBatch(ctx, st, sc, wrapped...)
}

func withGatewayChange(ctx context.Context, st Store, syncer CapabilitySyncer, action authz.TenantAction, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	var changedTenantID string
	err := withTenantTx(ctx, st, action, func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, _ authz.Principal) error {
		changedTenantID = sc.TenantID
		if err := fn(q, sc.TenantID, sc.UserID); err != nil {
			return err
		}
		if syncer != nil {
			if err := syncer.EnqueueCapabilitySync(ctx, tx, sc.TenantID, ""); err != nil {
				return err
			}
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, sc.TenantID)
	})
	if err == nil && changedTenantID != "" {
		invalidateModelGatewayCache(changedTenantID)
	}
	return err
}

func (s *ModelGatewayService) manage(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	if err := withGatewayAction(ctx, s.store, authz.ModelGatewayManage, fn); err != nil {
		return fmt.Errorf("model gateway: %w", err)
	}
	return nil
}

func (s *ModelGatewayService) manageReadBatch(ctx context.Context, steps ...func(q *sqlc.Queries, tenantID, userID string) error) error {
	if err := withGatewayReadBatch(ctx, s.store, authz.ModelGatewayManage, steps...); err != nil {
		return fmt.Errorf("model gateway: %w", err)
	}
	return nil
}

func (s *ModelGatewayService) change(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	if err := withGatewayChange(ctx, s.store, s.instanceSync, authz.ModelGatewayManage, func(q *sqlc.Queries, tenantID, userID string) error {
		if err := q.LockTenantModelRouteAutoGroups(ctx, tenantID); err != nil {
			return err
		}
		return fn(q, tenantID, userID)
	}); err != nil {
		if isLockNotAvailable(err) {
			return fmt.Errorf("model gateway: %w", errs.Wrap(errs.CodeUnavailable, "model gateway configuration is busy; retry shortly", err))
		}
		return fmt.Errorf("model gateway: %w", err)
	}
	return nil
}

func (s *ModelGatewayService) SetInstanceSyncer(syncer CapabilitySyncer) { s.instanceSync = syncer }

func gatewaySecretName(ownerID, purpose string) string { return ownerID + "." + purpose }

func (s *ModelGatewayService) newGatewaySecret(ctx context.Context, q *sqlc.Queries, tenantID, userID, ownerID, purpose, value, boundDest string) (string, error) {
	return s.newGatewaySecretWithLast4(ctx, q, tenantID, userID, ownerID, purpose, value, secret.Last4(value), boundDest)
}

func (s *ModelGatewayService) newGatewaySecretWithLast4(ctx context.Context, q *sqlc.Queries, tenantID, userID, ownerID, purpose, value, last4, boundDest string) (string, error) {
	id := ids.New(ids.Secret)
	enc, aadVer, err := sealSecretForDestination(s.box, tenantID, id, value, boundDest)
	if err != nil {
		return "", fmt.Errorf("seal model gateway secret %s: %w", id, err)
	}
	if _, err := q.CreateModelGatewaySecret(ctx, sqlc.CreateModelGatewaySecretParams{
		ID: id, TenantID: tenantID, Name: gatewaySecretName(ownerID, purpose), Description: "managed by the model gateway",
		ValueEnc: enc, Last4: last4, CreatedBy: pgtype.Text{String: userID, Valid: userID != ""}, Purpose: purpose,
		BoundDestination: boundDest, AadVersion: aadVer,
	}); err != nil {
		return "", fmt.Errorf("create model gateway secret %s: %w", id, err)
	}
	return id, s.audit.Record(ctx, q, audit.Entry{
		TenantID: tenantID, Action: "createSecret", ResourceType: "secret", ResourceID: id,
		Params: map[string]any{"scope": domain.SecretScopeTenant, "type": domain.SecretTypeAPIKey, "purpose": purpose, "owner_id": ownerID},
	})
}

func (s *ModelGatewayService) rotateGatewaySecret(ctx context.Context, q *sqlc.Queries, tenantID, secretID, purpose, value, boundDest string) error {
	return s.rotateGatewaySecretWithLast4(ctx, q, tenantID, secretID, purpose, value, secret.Last4(value), boundDest)
}

func (s *ModelGatewayService) rotateGatewaySecretWithLast4(ctx context.Context, q *sqlc.Queries, tenantID, secretID, purpose, value, last4, boundDest string) error {
	enc, aadVer, err := sealSecretForDestination(s.box, tenantID, secretID, value, boundDest)
	if err != nil {
		return err
	}
	if _, err := q.RotateModelGatewaySecret(ctx, sqlc.RotateModelGatewaySecretParams{
		TenantID: tenantID, ID: secretID, Purpose: purpose, ValueEnc: enc, Last4: last4,
		BoundDestination: boundDest, AadVersion: aadVer,
	}); err != nil {
		return fmt.Errorf("rotate secret %s: %w", secretID, err)
	}
	return s.audit.Record(ctx, q, audit.Entry{
		TenantID: tenantID, Action: "updateSecret", ResourceType: "secret", ResourceID: secretID,
		Params: map[string]any{"purpose": purpose, "value_rotated": true},
	})
}

func (s *ModelGatewayService) deleteGatewaySecrets(ctx context.Context, q *sqlc.Queries, tenantID string, secretIDs ...string) error {
	for _, id := range secretIDs {
		if id == "" {
			continue
		}
		if _, err := q.DeleteModelGatewaySecret(ctx, sqlc.DeleteModelGatewaySecretParams{TenantID: tenantID, ID: id}); err != nil {
			return fmt.Errorf("delete secret %s: %w", id, err)
		}
		if err := s.audit.Record(ctx, q, audit.Entry{TenantID: tenantID, Action: "deleteSecret", ResourceType: "secret", ResourceID: id}); err != nil {
			return err
		}
	}
	return nil
}

func secretLast4(ctx context.Context, q *sqlc.Queries, tenantID string, id pgtype.Text) (string, error) {
	if !id.Valid {
		return "", nil
	}
	l4, err := q.GetModelGatewaySecretLast4(ctx, sqlc.GetModelGatewaySecretLast4Params{TenantID: tenantID, ID: id.String})
	if err != nil {
		return "", fmt.Errorf("load secret %s: %w", id.String, err)
	}
	return l4, nil
}

func gatewayProviderView(ctx context.Context, q *sqlc.Queries, p sqlc.ModelGatewayProvider) (*GatewayProvider, error) {
	inference, err := secretLast4(ctx, q, p.TenantID, p.InferenceSecretID)
	if err != nil {
		return nil, err
	}
	management, err := secretLast4(ctx, q, p.TenantID, p.ManagementSecretID)
	if err != nil {
		return nil, err
	}
	return newGatewayProvider(p, inference, management), nil
}

func collectGatewayProviderSecretIDs(rows []sqlc.ListModelGatewayProvidersRow) []string {
	if len(rows) == 0 {
		return nil
	}
	secretIDs := make([]string, 0, len(rows)*2)
	seen := make(map[string]struct{}, len(rows)*2)
	addSecret := func(id pgtype.Text) {
		if !id.Valid {
			return
		}
		if _, ok := seen[id.String]; !ok {
			seen[id.String] = struct{}{}
			secretIDs = append(secretIDs, id.String)
		}
	}
	for _, p := range rows {
		addSecret(p.InferenceSecretID)
		addSecret(p.ManagementSecretID)
	}
	return secretIDs
}

func buildGatewayProviderViews(rows []sqlc.ListModelGatewayProvidersRow, sRows []sqlc.ListModelGatewaySecretLast4ByIDsRow) ([]*GatewayProvider, error) {
	out := make([]*GatewayProvider, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	last4ByID := make(map[string]string, len(sRows))
	for _, s := range sRows {
		last4ByID[s.ID] = s.Last4
	}
	resolveLast4 := func(id pgtype.Text) (string, error) {
		if !id.Valid {
			return "", nil
		}
		l4, ok := last4ByID[id.String]
		if !ok {
			return "", fmt.Errorf("load secret %s: %w", id.String, pgx.ErrNoRows)
		}
		return l4, nil
	}
	for i, p := range rows {
		inference, err := resolveLast4(p.InferenceSecretID)
		if err != nil {
			return nil, err
		}
		management, err := resolveLast4(p.ManagementSecretID)
		if err != nil {
			return nil, err
		}
		out[i] = newGatewayProvider(gatewayProviderFromListRow(p), inference, management)
	}
	return out, nil
}

func loadGatewayProvider(ctx context.Context, q *sqlc.Queries, tenantID, id string, forUpdate bool) (sqlc.ModelGatewayProvider, error) {
	var p sqlc.ModelGatewayProvider
	var err error
	if forUpdate {
		p, err = q.GetModelGatewayProviderForUpdate(ctx, sqlc.GetModelGatewayProviderForUpdateParams{TenantID: tenantID, ID: id})
	} else {
		p, err = q.GetModelGatewayProvider(ctx, sqlc.GetModelGatewayProviderParams{TenantID: tenantID, ID: id})
	}
	return p, notFoundOrWrap(err, "model gateway provider", "load model gateway provider "+id)
}
