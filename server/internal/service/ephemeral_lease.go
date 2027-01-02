package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	defaultEphemeralSweepBatch  = 100
	defaultEphemeralMaxAttempts = 5
	DefaultEphemeralMaxLifetime = 2 * time.Hour
	MaxAllowedEphemeralLifetime = 24 * time.Hour

	defaultDurableLeaseCacheTTL = 5 * time.Minute
	defaultDurableLeaseCacheMax = 10000
)

type EphemeralInstanceInput struct {
	TenantID         string
	ProjectID        string
	OwnerID          string
	Name             string
	InstanceClass    string
	TargetID         string
	RuntimeVersionID string
	OwnerKind        string
	OwnerRefID       string
	MaxLifetime      time.Duration
	SkipQuota        bool
	CustomImage      *instanceCustomImage
	AgentVersions    map[string]string
	ForkSnapshotID   string
}

func (s *InstanceService) CreateEphemeralInTx(
	ctx context.Context,
	q *sqlc.Queries,
	tx pgx.Tx,
	p authz.Principal,
	in EphemeralInstanceInput,
	actor lifecycle.Actor,
) (*InstanceOp, error) {
	if !domain.ValidEphemeralOwnerKind(in.OwnerKind) {
		return nil, errs.New(errs.CodeInvalidArgument, "unsupported ephemeral owner_kind")
	}
	if in.OwnerRefID == "" {
		return nil, errs.New(errs.CodeInvalidArgument, "owner_ref_id is required for ephemeral instances")
	}
	ttl := in.MaxLifetime
	if ttl <= 0 {
		ttl = DefaultEphemeralMaxLifetime
	}
	if ttl > MaxAllowedEphemeralLifetime {
		ttl = MaxAllowedEphemeralLifetime
	}
	name, err := domain.NormalizeName(in.Name)
	if err != nil {
		return nil, invalidArgument("name", err)
	}
	var out *InstanceOp
	err = s.createInTx(
		ctx,
		q,
		tx,
		store.Scope{TenantID: in.TenantID, UserID: p.UserID},
		p,
		CreateInstanceInput{
			Name:          name,
			ProjectID:     in.ProjectID,
			InstanceClass: in.InstanceClass,
			TargetID:      in.TargetID,
			OwnerID:       in.OwnerID,
			AgentVersions: in.AgentVersions,
			customImage:   in.CustomImage,
			skipQuota:     in.SkipQuota,
			ephemeralLease: &ephemeralLeaseSpec{
				ownerKind:   in.OwnerKind,
				ownerRefID:  in.OwnerRefID,
				maxLifetime: ttl,
			},
			forkSnapshotID: in.ForkSnapshotID,
		},
		in.OwnerID,
		in.RuntimeVersionID,
		actor,
		name,
		"",
		&out,
	)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *InstanceService) ReleaseEphemeralInTx(
	ctx context.Context,
	q *sqlc.Queries,
	tx pgx.Tx,
	tenantID, instanceID, ownerKind, ownerRefID string,
) (bool, error) {
	lease, err := q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{TenantID: tenantID, InstanceID: instanceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, errs.New(errs.CodePermissionDenied, "instance is not an internally leased ephemeral instance")
	}
	if err != nil {
		return false, err
	}
	if lease.OwnerKind != ownerKind || lease.OwnerRefID != ownerRefID {
		return false, errs.New(errs.CodePermissionDenied, "ephemeral lease owner mismatch")
	}
	inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !domain.IsEphemeral(inst.DataClass) {
		return false, errs.New(errs.CodePermissionDenied, "refusing to release a durable instance")
	}
	if inst.State == string(domain.StateDeleting) || inst.State == string(domain.StatePurged) ||
		domain.CheckAction(domain.InstanceState(inst.State), domain.ActionForceDelete, true) != nil {
		return false, nil
	}
	if _, _, err := s.delete(ctx, q, tx, inst, true, lifecycle.Actor{System: true}, ""); err != nil {
		if errors.Is(err, domain.ErrOperationInProgress) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

type EphemeralReleaseItem struct {
	InstanceID string
	OwnerKind  string
	OwnerRefID string
}

type ephemeralLockRow struct {
	id        string
	projectID string
	state     string
	dataClass string
}

func (s *InstanceService) ReleaseEphemeralsInTx(
	ctx context.Context,
	q *sqlc.Queries,
	tx pgx.Tx,
	tenantID string,
	items []EphemeralReleaseItem,
) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	if tx == nil {
		return s.releaseEphemeralsSequential(ctx, q, tx, tenantID, items)
	}

	uniqueIDs := make([]string, 0, len(items))
	seenID := make(map[string]struct{}, len(items))
	for _, it := range items {
		if _, dup := seenID[it.InstanceID]; dup {
			continue
		}
		seenID[it.InstanceID] = struct{}{}
		uniqueIDs = append(uniqueIDs, it.InstanceID)
	}
	slices.Sort(uniqueIDs)

	leases, err := q.ListEphemeralLeasesByInstances(ctx, sqlc.ListEphemeralLeasesByInstancesParams{
		TenantID:    tenantID,
		InstanceIds: uniqueIDs,
	})
	if err != nil {
		return 0, err
	}
	leaseByInst := make(map[string]sqlc.ListEphemeralLeasesByInstancesRow, len(leases))
	for _, l := range leases {
		leaseByInst[l.InstanceID] = l
	}
	for _, it := range items {
		lease, ok := leaseByInst[it.InstanceID]
		if !ok {
			return 0, errs.New(errs.CodePermissionDenied, "instance is not an internally leased ephemeral instance")
		}
		if lease.OwnerKind != it.OwnerKind || lease.OwnerRefID != it.OwnerRefID {
			return 0, errs.New(errs.CodePermissionDenied, "ephemeral lease owner mismatch")
		}
	}

	rows, err := tx.Query(ctx, `
SELECT id, project_id, state, data_class
FROM agent_instances
WHERE tenant_id = $1 AND id = ANY($2::text[]) AND state <> 'purged'
ORDER BY id
FOR UPDATE`,
		tenantID, uniqueIDs,
	)
	if err != nil {
		return 0, err
	}
	locked := make([]ephemeralLockRow, 0, len(uniqueIDs))
	for rows.Next() {
		var r ephemeralLockRow
		if scanErr := rows.Scan(&r.id, &r.projectID, &r.state, &r.dataClass); scanErr != nil {
			rows.Close()
			return 0, scanErr
		}
		locked = append(locked, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	if len(locked) == 0 {
		return 0, nil
	}

	var (
		fallbackIDs []string
		candidates  []ephemeralLockRow
	)
	for _, r := range locked {
		if !domain.IsEphemeral(r.dataClass) {
			return 0, errs.New(errs.CodePermissionDenied, "refusing to release a durable instance")
		}
		st := domain.InstanceState(r.state)
		if st == domain.StateDeleting || st == domain.StatePurged ||
			domain.CheckAction(st, domain.ActionForceDelete, true) != nil {
			continue
		}
		if st == domain.StateArchived {
			fallbackIDs = append(fallbackIDs, r.id)
			continue
		}
		candidates = append(candidates, r)
	}

	var immediate []ephemeralLockRow
	if len(candidates) > 0 {
		candIDs := make([]string, len(candidates))
		for i, c := range candidates {
			candIDs[i] = c.id
		}
		recIDs, recErr := q.ListInstanceRecoveriesByIDs(ctx, sqlc.ListInstanceRecoveriesByIDsParams{
			TenantID:    tenantID,
			InstanceIds: candIDs,
		})
		if recErr != nil {
			return 0, recErr
		}
		hasRecovery := make(map[string]struct{}, len(recIDs))
		for _, id := range recIDs {
			hasRecovery[id] = struct{}{}
		}
		immediate = make([]ephemeralLockRow, 0, len(candidates))
		for _, c := range candidates {
			if _, ok := hasRecovery[c.id]; ok {
				fallbackIDs = append(fallbackIDs, c.id)
				continue
			}
			if !domain.CanTransition(domain.InstanceState(c.state), domain.StateDeleting) {
				fallbackIDs = append(fallbackIDs, c.id)
				continue
			}
			immediate = append(immediate, c)
		}
	}

	released := 0
	mutated := false
	fallbackNotified := false
	if len(fallbackIDs) > 0 {
		slices.Sort(fallbackIDs)
		for _, id := range fallbackIDs {
			inst, lerr := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: id})
			if errors.Is(lerr, pgx.ErrNoRows) {
				continue
			}
			if lerr != nil {
				return 0, lerr
			}
			if _, _, derr := s.delete(ctx, q, tx, inst, true, lifecycle.Actor{System: true}, ""); derr != nil {
				if errors.Is(derr, domain.ErrOperationInProgress) {
					mutated = true
					continue
				}
				return 0, derr
			}
			released++
			mutated = true
			fallbackNotified = true
		}
	}

	if len(immediate) > 0 {
		batchReleased, batchMutated, berr := s.deleteImmediateEphemeralsBatch(ctx, tx, tenantID, immediate)
		if berr != nil {
			return 0, berr
		}
		released += batchReleased
		if batchMutated {
			mutated = true
		}
	}
	if mutated && !fallbackNotified {
		if _, err := tx.Exec(ctx, "SELECT pg_notify($1, $2)", ModelGatewayCacheChannel, tenantID); err != nil {
			return 0, fmt.Errorf("notify model gateway cache: %w", err)
		}
	}
	return released, nil
}

func (s *InstanceService) releaseEphemeralsSequential(
	ctx context.Context,
	q *sqlc.Queries,
	tx pgx.Tx,
	tenantID string,
	items []EphemeralReleaseItem,
) (int, error) {
	seen := make(map[EphemeralReleaseItem]struct{}, len(items))
	released := 0
	for _, it := range items {
		if _, dup := seen[it]; dup {
			continue
		}
		seen[it] = struct{}{}
		ok, err := s.ReleaseEphemeralInTx(ctx, q, tx, tenantID, it.InstanceID, it.OwnerKind, it.OwnerRefID)
		if err != nil {
			return 0, err
		}
		if ok {
			released++
		}
	}
	return released, nil
}

type EphemeralCleanupProvider interface {
	Delete(ctx context.Context, r provider.DeleteRequest) error
	VerifyEphemeralAbsent(ctx context.Context, inst provider.Instance, providerHandle string) (bool, error)
}

type EphemeralLeaseSweeper struct {
	store                     Store
	audit                     *audit.Recorder
	queue                     *lifecycle.Queue
	providerFor               func(ctx context.Context, inst sqlc.AgentInstance) EphemeralCleanupProvider
	logger                    *slog.Logger
	maxAttempts               int32
	testHookBeforePurgeCommit func(lease sqlc.EphemeralInstanceLease) error
}

func (s *EphemeralLeaseSweeper) SetQueue(q *lifecycle.Queue) { s.queue = q }

func NewEphemeralLeaseSweeper(
	st Store,
	rec *audit.Recorder,
	providerFor func(ctx context.Context, inst sqlc.AgentInstance) EphemeralCleanupProvider,
	logger *slog.Logger,
) *EphemeralLeaseSweeper {
	if logger == nil {
		logger = slog.Default()
	}
	return &EphemeralLeaseSweeper{
		store:       st,
		audit:       rec,
		providerFor: providerFor,
		logger:      logger,
		maxAttempts: defaultEphemeralMaxAttempts,
	}
}

func (s *EphemeralLeaseSweeper) Sweep(ctx context.Context, now time.Time) error {
	var due []sqlc.EphemeralInstanceLease
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		due, err = q.ListEphemeralLeasesDueForCleanup(ctx, sqlc.ListEphemeralLeasesDueForCleanupParams{
			Now:     ts(now.UTC()),
			MaxRows: defaultEphemeralSweepBatch,
		})
		return err
	}); err != nil {
		return fmt.Errorf("list ephemeral leases due for cleanup: %w", err)
	}
	var (
		g        errgroup.Group
		errMu    sync.Mutex
		firstErr error
	)
	g.SetLimit(externalSweepConcurrency)
	for _, lease := range due {
		if ctx.Err() != nil {
			break
		}
		item := lease
		g.Go(func() error {
			if _, err := s.ReclaimLease(ctx, item.TenantID, item.InstanceID, item.ProviderHandle); err != nil {
				safeMsg := sanitizeEphemeralError(err, 500)
				s.logger.WarnContext(ctx, "reclaim ephemeral lease failed",
					"lease_id", item.ID, "tenant_id", item.TenantID, "instance_id", item.InstanceID, "error", safeMsg)
				errMu.Lock()
				if firstErr == nil {
					firstErr = errors.New(safeMsg)
				}
				errMu.Unlock()
			}
			return nil
		})
	}
	_ = g.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	return firstErr
}

func (s *EphemeralLeaseSweeper) ReclaimLease(
	ctx context.Context,
	tenantID, instanceID, providerHandle string,
) (sqlc.EphemeralInstanceLease, error) {
	scope := store.Scope{TenantID: tenantID}
	var (
		lease           sqlc.EphemeralInstanceLease
		inst            sqlc.AgentInstance
		attemptID       string
		done            bool
		invalidateCache bool
	)
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		var qerr error
		inst, qerr = q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
		if errors.Is(qerr, pgx.ErrNoRows) {
			inst, qerr = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: tenantID, ID: instanceID})
		}
		if qerr != nil {
			return qerr
		}
		cur, qerr := q.LockEphemeralLeaseByInstance(ctx, sqlc.LockEphemeralLeaseByInstanceParams{
			TenantID: tenantID, InstanceID: instanceID,
		})
		if qerr != nil {
			return qerr
		}
		if cur.State == domain.EphemeralLeasePurged || cur.State == domain.EphemeralLeaseCleanupRequired {
			lease = cur
			done = true
			return nil
		}
		if inst.NodeID.Valid {
			_, actErr := q.GetActivePurgeOperation(ctx, sqlc.GetActivePurgeOperationParams{
				TenantID: tenantID, InstanceID: instanceID,
			})
			if actErr == nil {
				lease = cur
				if cur.State == domain.EphemeralLeaseActive {
					lease, qerr = q.MarkEphemeralLeaseDeleting(ctx, sqlc.MarkEphemeralLeaseDeletingParams{
						TenantID:       tenantID,
						InstanceID:     instanceID,
						ProviderHandle: providerHandle,
						LastError:      cur.LastError,
					})
					if qerr != nil {
						return qerr
					}
				}
				done = true
				return nil
			}
			if !errors.Is(actErr, pgx.ErrNoRows) {
				return actErr
			}
			if cur.CurrentDeleteAttemptID != "" && cur.VerifiedDeleteAttemptID == cur.CurrentDeleteAttemptID {
				purgedLease, committed, perr := lifecycle.CommitVerifiedEphemeralPurgeInTx(ctx, q, lifecycle.EphemeralPurgeCommitParams{
					TenantID:       tenantID,
					InstanceID:     instanceID,
					TargetID:       inst.TargetID.String,
					ProviderHandle: cur.ProviderHandle,
					DataGeneration: inst.DataGeneration,
					AttemptID:      cur.CurrentDeleteAttemptID,
				})
				if perr != nil {
					return perr
				}
				lease = purgedLease
				done = true
				invalidateCache = true
				if committed {
					return s.FinalizePurgedLeaseInTx(ctx, q, lease)
				}
				return nil
			}
			if s.queue == nil {
				return errors.New("lifecycle queue is required to purge node-placed ephemeral instance")
			}
			if _, _, berr := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpPurge, domain.StateDeleting, lifecycle.Actor{System: true}, ""); berr != nil {
				if !errors.Is(berr, domain.ErrOperationInProgress) {
					return berr
				}
			} else {
				invalidateCache = true
			}
			lease = cur
			if cur.State == domain.EphemeralLeaseActive {
				lease, qerr = q.MarkEphemeralLeaseDeleting(ctx, sqlc.MarkEphemeralLeaseDeletingParams{
					TenantID:       tenantID,
					InstanceID:     instanceID,
					ProviderHandle: providerHandle,
					LastError:      cur.LastError,
				})
				if qerr != nil {
					return qerr
				}
			}
			done = true
			return nil
		}

		attemptID = fmt.Sprintf("%s.%d", ids.New(ids.Operation), cur.DeleteAttempts+1)
		lease, qerr = q.BindEphemeralLeaseDeleteAttempt(ctx, sqlc.BindEphemeralLeaseDeleteAttemptParams{
			TenantID:       tenantID,
			InstanceID:     instanceID,
			TargetID:       inst.TargetID.String,
			ProviderHandle: providerHandle,
			DataGeneration: inst.DataGeneration,
			AttemptID:      attemptID,
		})
		return qerr
	})
	if err != nil {
		return sqlc.EphemeralInstanceLease{}, fmt.Errorf("write ephemeral deleting intent for %s: %w", instanceID, err)
	}
	if invalidateCache {
		invalidateModelGatewayCache(tenantID)
	}
	if done || lease.State == domain.EphemeralLeasePurged || lease.State == domain.EphemeralLeaseCleanupRequired {
		return lease, nil
	}

	p := s.providerFor(ctx, inst)
	if p == nil {
		return s.handleFailure(ctx, scope, lease, errors.New("no ephemeral cleanup provider available"))
	}
	ref := provider.Instance{
		ID:        inst.ID,
		TenantID:  inst.TenantID,
		ProjectID: inst.ProjectID,
		NodeID:    inst.NodeID.String,
		TargetID:  inst.TargetID.String,
		DataClass: inst.DataClass,
	}

	delErr := p.Delete(ctx, provider.DeleteRequest{
		AttemptID: attemptID,
		Instance:  ref,
	})
	if delErr != nil {
		return s.handleFailure(ctx, scope, lease, delErr)
	}

	absent, verifyErr := p.VerifyEphemeralAbsent(ctx, ref, lease.ProviderHandle)
	if verifyErr != nil {
		return s.handleFailure(ctx, scope, lease, fmt.Errorf("verify ephemeral absence: %w", verifyErr))
	}
	if !absent {
		return s.handleFailure(ctx, scope, lease, errs.New(errs.CodeDataCleanupRequired, "ephemeral compute or volume is still present after delete"))
	}

	if s.testHookBeforePurgeCommit != nil {
		if err := s.testHookBeforePurgeCommit(lease); err != nil {
			return lease, err
		}
	}

	err = s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, qerr := q.RecordEphemeralLeaseVerifiedAttempt(ctx, sqlc.RecordEphemeralLeaseVerifiedAttemptParams{
			TenantID:       tenantID,
			InstanceID:     instanceID,
			AttemptID:      attemptID,
			DataGeneration: inst.DataGeneration,
		}); qerr != nil {
			return qerr
		}
		purgedLease, committed, qerr := lifecycle.CommitVerifiedEphemeralPurgeInTx(ctx, q, lifecycle.EphemeralPurgeCommitParams{
			TenantID:       tenantID,
			InstanceID:     instanceID,
			TargetID:       inst.TargetID.String,
			ProviderHandle: lease.ProviderHandle,
			DataGeneration: inst.DataGeneration,
			AttemptID:      attemptID,
		})
		if qerr != nil {
			return qerr
		}
		lease = purgedLease
		if !committed {
			return nil
		}
		return s.FinalizePurgedLeaseInTx(ctx, q, lease)
	})
	if err != nil {
		return sqlc.EphemeralInstanceLease{}, fmt.Errorf("commit purged ephemeral lease %s: %w", lease.ID, err)
	}
	invalidateModelGatewayCache(tenantID)
	return lease, nil
}

func (s *EphemeralLeaseSweeper) FinalizePurgedLeaseInTx(ctx context.Context, q *sqlc.Queries, lease sqlc.EphemeralInstanceLease) error {
	if err := s.reconcileAbandonedEvalTrialInTx(ctx, q, lease, "lease_expired_reclaimed"); err != nil {
		return err
	}
	return s.auditEphemeralPurge(ctx, q, lease)
}

func (s *EphemeralLeaseSweeper) auditEphemeralPurge(ctx context.Context, q *sqlc.Queries, lease sqlc.EphemeralInstanceLease) error {
	if s.audit == nil {
		return nil
	}
	return s.audit.Record(ctx, q, audit.Entry{
		TenantID:     lease.TenantID,
		ActorType:    audit.ActorSystem,
		ActorID:      "ephemeral-sweeper",
		Action:       "purgeEphemeralInstance",
		ResourceType: "instance",
		ResourceID:   lease.InstanceID,
		Params: map[string]any{
			"lease_id":        lease.ID,
			"owner_kind":      lease.OwnerKind,
			"owner_ref_id":    lease.OwnerRefID,
			"provider_handle": lease.ProviderHandle,
			"attempts":        lease.DeleteAttempts,
		},
	})
}

func sanitizeEphemeralErrorDetail(cause error, maxBytes int) (string, bool) {
	redacted, count := domain.RedactSecrets(cause.Error())
	redacted = strings.ToValidUTF8(redacted, "")
	if maxBytes <= 0 || len(redacted) <= maxBytes {
		return redacted, count > 0
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(redacted[cut]) {
		cut--
	}
	return redacted[:cut], count > 0
}

func sanitizeEphemeralError(cause error, maxBytes int) string {
	msg, _ := sanitizeEphemeralErrorDetail(cause, maxBytes)
	return msg
}

func (s *EphemeralLeaseSweeper) handleFailure(
	ctx context.Context,
	scope store.Scope,
	lease sqlc.EphemeralInstanceLease,
	cause error,
) (sqlc.EphemeralInstanceLease, error) {
	msg, hadSecrets := sanitizeEphemeralErrorDetail(cause, 500)
	safeCause := cause
	if hadSecrets {
		safeCause = errors.New(msg)
	}
	if lease.DeleteAttempts < s.maxAttempts {
		return lease, safeCause
	}
	var updated sqlc.EphemeralInstanceLease
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		var qerr error
		updated, qerr = q.MarkEphemeralLeaseCleanupRequiredForAttempt(ctx, sqlc.MarkEphemeralLeaseCleanupRequiredForAttemptParams{
			TenantID:          lease.TenantID,
			InstanceID:        lease.InstanceID,
			LastError:         msg,
			ExpectedAttemptID: lease.CurrentDeleteAttemptID,
			DataGeneration:    lease.DataGeneration,
		})
		if errors.Is(qerr, pgx.ErrNoRows) {
			updated = lease
			return nil
		}
		if qerr != nil {
			return qerr
		}
		if qerr = s.reconcileAbandonedEvalTrialInTx(ctx, q, updated, "lease_cleanup_required"); qerr != nil {
			return qerr
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID:     lease.TenantID,
			ActorType:    audit.ActorSystem,
			ActorID:      "ephemeral-sweeper",
			Action:       "ephemeralCleanupRequired",
			ResourceType: "instance",
			ResourceID:   lease.InstanceID,
			Params: map[string]any{
				"lease_id":        lease.ID,
				"code":            string(errs.CodeDataCleanupRequired),
				"provider_handle": lease.ProviderHandle,
				"attempts":        lease.DeleteAttempts,
				"error":           msg,
			},
		})
	})
	if err != nil {
		return lease, fmt.Errorf("mark cleanup_required after %w: %w", safeCause, err)
	}
	return updated, errs.Wrap(errs.CodeDataCleanupRequired, "ephemeral cleanup could not be verified; quota retained", safeCause)
}

func (s *EphemeralLeaseSweeper) reconcileAbandonedEvalTrialInTx(
	ctx context.Context,
	q *sqlc.Queries,
	lease sqlc.EphemeralInstanceLease,
	reason string,
) error {
	if lease.OwnerKind != domain.EphemeralOwnerAgentEval || lease.OwnerRefID == "" {
		return nil
	}
	graderJSON, _ := json.Marshal(struct {
		Passed        bool   `json:"passed"`
		FailureReason string `json:"failure_reason"`
	}{Passed: false, FailureReason: reason})
	n, err := q.ReconcileAbandonedEvalTrial(ctx, sqlc.ReconcileAbandonedEvalTrialParams{
		TenantID:      lease.TenantID,
		ID:            lease.OwnerRefID,
		BlockReason:   reason,
		GraderResults: graderJSON,
	})
	if err != nil {
		return err
	}
	if n == 0 || s.audit == nil {
		return nil
	}
	return s.audit.Record(ctx, q, audit.Entry{
		TenantID:     lease.TenantID,
		ActorType:    audit.ActorSystem,
		ActorID:      "ephemeral-sweeper",
		Action:       "reconcileAbandonedEvalTrial",
		ResourceType: "eval_trial",
		ResourceID:   lease.OwnerRefID,
		Params: map[string]any{
			"lease_id":    lease.ID,
			"instance_id": lease.InstanceID,
			"reason":      reason,
		},
	})
}

type durableLeaseKey struct {
	tenantID   string
	instanceID string
}

type EphemeralLeaseCacheStats struct {
	DurableHits          uint64
	DurableMisses        uint64
	EphemeralLiveLookups uint64
	Evictions            uint64
	CachedDurableEntries int
}

type DBEphemeralLeaseResolver struct {
	store      Store
	lookupFn   func(ctx context.Context, tenantID, instanceID string) (*gateway.EphemeralLeaseBinding, error)
	nowFn      func() time.Time
	durableTTL time.Duration
	durableMax int

	mu      sync.RWMutex
	durable map[durableLeaseKey]time.Time

	hits          atomic.Uint64
	misses        atomic.Uint64
	ephemeralLive atomic.Uint64
	evictions     atomic.Uint64
}

func NewDBEphemeralLeaseResolver(st Store) *DBEphemeralLeaseResolver {
	r := &DBEphemeralLeaseResolver{
		store:      st,
		nowFn:      time.Now,
		durableTTL: defaultDurableLeaseCacheTTL,
		durableMax: defaultDurableLeaseCacheMax,
		durable:    make(map[durableLeaseKey]time.Time),
	}
	if st != nil {
		r.lookupFn = r.lookupDB
	}
	return r
}

func (r *DBEphemeralLeaseResolver) WithDurableCache(ttl time.Duration, maxEntries int) *DBEphemeralLeaseResolver {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.durableTTL = ttl
	r.durableMax = maxEntries
	if ttl <= 0 || maxEntries <= 0 {
		r.durable = nil
	} else if r.durable == nil {
		r.durable = make(map[durableLeaseKey]time.Time)
	}
	return r
}

func (r *DBEphemeralLeaseResolver) WithClock(now func() time.Time) *DBEphemeralLeaseResolver {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now == nil {
		r.nowFn = time.Now
	} else {
		r.nowFn = now
	}
	return r
}

func (r *DBEphemeralLeaseResolver) CacheStats() EphemeralLeaseCacheStats {
	r.mu.RLock()
	entries := len(r.durable)
	r.mu.RUnlock()
	return EphemeralLeaseCacheStats{
		DurableHits:          r.hits.Load(),
		DurableMisses:        r.misses.Load(),
		EphemeralLiveLookups: r.ephemeralLive.Load(),
		Evictions:            r.evictions.Load(),
		CachedDurableEntries: entries,
	}
}

func (r *DBEphemeralLeaseResolver) ResolveEphemeralLease(ctx context.Context, tenantID, instanceID string) (*gateway.EphemeralLeaseBinding, error) {
	if r == nil || r.lookupFn == nil || tenantID == "" || instanceID == "" {
		return nil, nil
	}
	key := durableLeaseKey{tenantID: tenantID, instanceID: instanceID}
	now := r.clockNow()
	if r.hitDurableCache(key, now) {
		r.hits.Add(1)
		return nil, nil
	}

	b, err := r.lookupFn(ctx, tenantID, instanceID)
	if err != nil {
		return nil, err
	}
	if b == nil {
		r.misses.Add(1)
		r.putDurableCache(key, r.clockNow())
		return nil, nil
	}
	r.ephemeralLive.Add(1)
	r.deleteDurableCache(key)
	return b, nil
}

func (r *DBEphemeralLeaseResolver) clockNow() time.Time {
	r.mu.RLock()
	fn := r.nowFn
	r.mu.RUnlock()
	if fn == nil {
		return time.Now()
	}
	return fn()
}

func (r *DBEphemeralLeaseResolver) hitDurableCache(key durableLeaseKey, now time.Time) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.durableTTL <= 0 || r.durableMax <= 0 || len(r.durable) == 0 {
		return false
	}
	exp, ok := r.durable[key]
	return ok && now.Before(exp)
}

func (r *DBEphemeralLeaseResolver) putDurableCache(key durableLeaseKey, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.durableTTL <= 0 || r.durableMax <= 0 {
		return
	}
	if r.durable == nil {
		r.durable = make(map[durableLeaseKey]time.Time)
	}
	if _, exists := r.durable[key]; !exists && len(r.durable) >= r.durableMax {
		for k, exp := range r.durable {
			if !now.Before(exp) {
				delete(r.durable, k)
				r.evictions.Add(1)
			}
		}
		if len(r.durable) >= r.durableMax {
			drop := max(1, r.durableMax/10)
			for k := range r.durable {
				delete(r.durable, k)
				r.evictions.Add(1)
				drop--
				if drop == 0 {
					break
				}
			}
		}
	}
	r.durable[key] = now.Add(r.durableTTL)
}

func (r *DBEphemeralLeaseResolver) deleteDurableCache(key durableLeaseKey) {
	r.mu.Lock()
	delete(r.durable, key)
	r.mu.Unlock()
}

func (r *DBEphemeralLeaseResolver) lookupDB(ctx context.Context, tenantID, instanceID string) (*gateway.EphemeralLeaseBinding, error) {
	if r.store == nil {
		return nil, nil
	}
	var (
		row   sqlc.ResolveEphemeralLeaseBindingRow
		found bool
	)
	err := withScopeReadBatch(ctx, r.store, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		row = sqlc.ResolveEphemeralLeaseBindingRow{}
		found = false
		var qerr error
		row, qerr = q.ResolveEphemeralLeaseBinding(ctx, sqlc.ResolveEphemeralLeaseBindingParams{
			TenantID:   tenantID,
			InstanceID: instanceID,
		})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return nil
		}
		if qerr != nil {
			return qerr
		}
		found = true
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("resolve ephemeral lease %s: %w", instanceID, err)
	}
	if !found {
		return nil, nil
	}
	return ephemeralLeaseBindingFromRow(row), nil
}

func ephemeralLeaseBindingFromRow(row sqlc.ResolveEphemeralLeaseBindingRow) *gateway.EphemeralLeaseBinding {
	b := &gateway.EphemeralLeaseBinding{
		OwnerKind:  row.OwnerKind,
		OwnerRefID: row.OwnerRefID,
	}
	if row.OwnerKind == domain.EphemeralOwnerRuntimeVerification && row.RsFound {
		b.FixtureDigest = row.FixtureDigest
	}
	if row.OwnerKind == domain.EphemeralOwnerAgentEval && row.EvFound {
		b.TrialID = row.TrialID
		b.RunID = row.RunID
		b.SuiteID = row.SuiteID
		b.RouteGroupID = row.RouteGroupID
		b.RequestedModel = row.RequestedModel
		b.EvalApprovalID = row.EvalApprovalID
		b.EvalApprovalPlugin = row.ApprovalPluginID
		b.EvalApprovalDigest = row.EvalApprovalDigest
		b.EvalApprovalActive = row.ApprovalActive
		b.CaptureEnabled = row.CaptureEnabled
		b.EvalCaptureEpoch = row.CaptureEpoch
	}
	return b
}
