package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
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

// EphemeralInstanceInput is the internal constructor input used strictly by
// RuntimeVerification and AgentEval (never exposed on the public Create Instance API).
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

// CreateEphemeralInTx creates a data_class='ephemeral' instance and its immutable lease
// atomically within the caller's database transaction (D-144).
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

// ReleaseEphemeralInTx force-deletes an ephemeral instance owned by an internal workflow
// (RuntimeVerification / AgentEval) inside the caller's transaction. It refuses anything whose
// immutable lease does not match (ownerKind, ownerRefID), so it can never touch durable,
// member-private instances. It returns released=false without error when the instance is already
// deleting/purged, gone, or busy with another operation (the EphemeralLeaseSweeper reclaims it
// after max_lifetime).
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

// EphemeralCleanupProvider abstracts provider compute/volume deletion and positive
// absence verification required by D-144 before marking an ephemeral lease purged.
type EphemeralCleanupProvider interface {
	Delete(ctx context.Context, r provider.DeleteRequest) error
	VerifyEphemeralAbsent(ctx context.Context, inst provider.Instance, providerHandle string) (bool, error)
}

// EphemeralLeaseSweeper enforces hard max_lifetime and crash-safe two-phase cleanup
// of ephemeral instances (D-144).
type EphemeralLeaseSweeper struct {
	store       Store
	audit       *audit.Recorder
	providerFor func(ctx context.Context, inst sqlc.AgentInstance) EphemeralCleanupProvider
	logger      *slog.Logger
	maxAttempts int32
	// testHookBeforePurgeCommit is an internal fault-injection hook invoked after Provider
	// Delete + Absence verification and immediately before committing state='purged'.
	testHookBeforePurgeCommit func(lease sqlc.EphemeralInstanceLease) error
}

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
	var firstErr error
	for _, lease := range due {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := s.ReclaimLease(ctx, lease.TenantID, lease.InstanceID, lease.ProviderHandle); err != nil {
			safeMsg := sanitizeEphemeralError(err, 500)
			s.logger.WarnContext(ctx, "reclaim ephemeral lease failed",
				"lease_id", lease.ID, "tenant_id", lease.TenantID, "instance_id", lease.InstanceID, "error", safeMsg)
			if firstErr == nil {
				firstErr = errors.New(safeMsg)
			}
		}
	}
	return firstErr
}

// ReclaimLease executes the D-144 crash-safe ephemeral purge protocol:
//  1. Commit state='deleting' + provider_handle + delete_requested_at BEFORE any Provider Delete call.
//  2. Call Provider Delete.
//  3. Require positive proof of absence (VerifyEphemeralAbsent == true); Delete returning nil alone
//     is never treated as proof of purge.
//  4. Commit state='purged' with purge_verified_at=now() only after absence is confirmed, or transition
//     to cleanup_required (retaining quota) once attempts reach maxAttempts.
func (s *EphemeralLeaseSweeper) ReclaimLease(
	ctx context.Context,
	tenantID, instanceID, providerHandle string,
) (sqlc.EphemeralInstanceLease, error) {
	scope := store.Scope{TenantID: tenantID}
	var (
		lease sqlc.EphemeralInstanceLease
		inst  sqlc.AgentInstance
	)
	// Phase 1: Write deleting intent FIRST before contacting Provider.
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		var qerr error
		inst, qerr = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: tenantID, ID: instanceID})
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
			return nil
		}
		lease, qerr = q.MarkEphemeralLeaseDeleting(ctx, sqlc.MarkEphemeralLeaseDeletingParams{
			TenantID:       tenantID,
			InstanceID:     instanceID,
			ProviderHandle: providerHandle,
			LastError:      cur.LastError,
		})
		return qerr
	})
	if err != nil {
		return sqlc.EphemeralInstanceLease{}, fmt.Errorf("write ephemeral deleting intent for %s: %w", instanceID, err)
	}
	if lease.State == domain.EphemeralLeasePurged || lease.State == domain.EphemeralLeaseCleanupRequired {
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

	// Phase 2: Invoke Provider Delete (idempotent across retries).
	attemptID := fmt.Sprintf("op_epl_%s.%d", lease.ID, lease.DeleteAttempts)
	delErr := p.Delete(ctx, provider.DeleteRequest{
		AttemptID: attemptID,
		Instance:  ref,
	})
	if delErr != nil {
		return s.handleFailure(ctx, scope, lease, delErr)
	}

	// Phase 3: Positive proof of absence — Delete returning nil is NOT enough by itself.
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

	// Phase 4: Commit purged state with purge_verified_at=now() (enforced by DB CHECK constraint).
	err = s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		var qerr error
		lease, qerr = q.MarkEphemeralLeasePurged(ctx, sqlc.MarkEphemeralLeasePurgedParams{
			TenantID: tenantID, InstanceID: instanceID,
		})
		if qerr != nil {
			return qerr
		}
		if _, qerr = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID:      tenantID,
			ID:            instanceID,
			State:         string(domain.StatePurged),
			StatusReason:  "",
			StatusMessage: "",
		}); qerr != nil {
			return qerr
		}
		if qerr = s.reconcileAbandonedEvalTrialInTx(ctx, q, lease, "lease_expired_reclaimed"); qerr != nil {
			return qerr
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID:     tenantID,
			ActorType:    audit.ActorSystem,
			ActorID:      "ephemeral-sweeper",
			Action:       "purgeEphemeralInstance",
			ResourceType: "instance",
			ResourceID:   instanceID,
			Params: map[string]any{
				"lease_id":        lease.ID,
				"owner_kind":      lease.OwnerKind,
				"owner_ref_id":    lease.OwnerRefID,
				"provider_handle": lease.ProviderHandle,
				"attempts":        lease.DeleteAttempts,
			},
		})
	})
	if err != nil {
		return sqlc.EphemeralInstanceLease{}, fmt.Errorf("commit purged ephemeral lease %s: %w", lease.ID, err)
	}
	return lease, nil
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
	// Bounded retry limit reached: mark cleanup_required and retain instance + quota (never fake-release).
	var updated sqlc.EphemeralInstanceLease
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		var qerr error
		updated, qerr = q.MarkEphemeralLeaseCleanupRequired(ctx, sqlc.MarkEphemeralLeaseCleanupRequiredParams{
			TenantID:   lease.TenantID,
			InstanceID: lease.InstanceID,
			LastError:  msg,
		})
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

// EphemeralLeaseCacheStats exposes observability counters for DBEphemeralLeaseResolver.
type EphemeralLeaseCacheStats struct {
	DurableHits          uint64
	DurableMisses        uint64
	EphemeralLiveLookups uint64
	Evictions            uint64
	CachedDurableEntries int
}

// DBEphemeralLeaseResolver implements gateway.EphemeralLeaseResolver backed by PostgreSQL RLS-enforced
// ephemeral_instance_leases + eval_trials + plugin_eval_approvals (D-144 M2/M3/M4).
//
// Caching invariant:
//   - ONLY immutable durable negative results (pgx.ErrNoRows, i.e., data_class='durable', enforced immutable
//     by the prevent_agent_instance_data_class_update DB trigger) are cached in a bounded TTL map, eliminating
//     per-request DB queries for steady-state durable /m/ traffic (0 allocs on hit).
//   - Ephemeral bindings (runtime_verification & agent_eval) are NEVER cached so #31 approval revocation,
//     D-142/D-144 capture toggles/epochs, and replay session fixture pinning take effect immediately with
//     zero stale window.
//   - Transient DB errors are NEVER cached (Gateway fails closed).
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

// WithDurableCache configures the immutable-durable negative cache TTL and entry cap.
// Setting ttl <= 0 or maxEntries <= 0 disables caching (every request queries PostgreSQL).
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

// WithClock overrides the clock used for TTL calculations (intended for deterministic tests).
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

// CacheStats returns a snapshot of cache counters and live entry count.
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
	// Never cache ephemeral leases: #31 revocation, D-142/D-144 capture toggles, and RV fixture pins
	// must be observed immediately on every /m/ request.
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
	var out *gateway.EphemeralLeaseBinding
	err := r.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		lease, err := q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{
			TenantID:   tenantID,
			InstanceID: instanceID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		b := &gateway.EphemeralLeaseBinding{
			OwnerKind:  lease.OwnerKind,
			OwnerRefID: lease.OwnerRefID,
		}
		if lease.OwnerKind == domain.EphemeralOwnerRuntimeVerification {
			sess, err := q.GetLatestReplaySessionByRun(ctx, sqlc.GetLatestReplaySessionByRunParams{
				TenantID:          tenantID,
				VerificationRunID: lease.OwnerRefID,
			})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				b.FixtureDigest = sess.FixtureDigest
			}
		}
		if lease.OwnerKind == domain.EphemeralOwnerAgentEval {
			row, err := q.ResolveEvalTrialGatewayBinding(ctx, sqlc.ResolveEvalTrialGatewayBindingParams{
				TenantID: tenantID,
				ID:       lease.OwnerRefID,
			})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				b.TrialID = row.TrialID
				b.RunID = row.RunID
				b.SuiteID = row.SuiteID
				b.RouteGroupID = row.RouteGroupID
				b.RequestedModel = row.RequestedModel
				b.EvalApprovalID = row.EvalApprovalID.String
				b.EvalApprovalPlugin = row.ApprovalPluginID
				b.EvalApprovalDigest = row.EvalApprovalDigest
				b.EvalApprovalActive = row.ApprovalActive.Valid && row.ApprovalActive.Bool
				b.CaptureEnabled = row.CaptureEnabled
				b.EvalCaptureEpoch = row.CaptureEpoch
			}
		}
		out = b
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("resolve ephemeral lease %s: %w", instanceID, err)
	}
	return out, nil
}
