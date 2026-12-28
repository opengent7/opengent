package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const ClientVersionHeader = "X-OpenGent-Client-Version"

type clientVersionCtxKey struct{}

func WithClientVersion(ctx context.Context, version string) context.Context {
	version = strings.TrimSpace(version)
	if version == "" {
		return ctx
	}
	return context.WithValue(ctx, clientVersionCtxKey{}, version)
}

func ClientVersionFromContext(ctx context.Context) string {
	v, _ := ctx.Value(clientVersionCtxKey{}).(string)
	return strings.TrimSpace(v)
}

func clientVersionEvidenceFromContext(ctx context.Context) domain.ClientVersionEvidence {
	if a := gateway.RequestAccess(ctx); a.Version.State != "" {
		return a.Version
	}
	return domain.ParseClientVersionEvidence(ClientVersionFromContext(ctx))
}

func prepareClientVersionEvidence(ctx context.Context) (original, current domain.ClientVersionEvidence, needRuntime bool, err error) {
	request := gateway.RequestAccess(ctx)
	if request.Ambiguous || strings.Contains(ClientVersionFromContext(ctx), ",") {
		return original, current, false, invalidArgument("client_version", errors.New("expected one client version"))
	}
	current = clientVersionEvidenceFromContext(ctx)
	original = current
	if request.Binding != nil {
		original = request.Binding.Version
	}
	if original.Validate() != nil || current.Validate() != nil {
		return original, current, false, errs.New(errs.CodeUnauthenticated, "invalid gateway version binding")
	}
	return original, current, current.State != "absent" || original.State != "absent", nil
}

func validateClientVersionEvidence(ctx context.Context) (original, current domain.ClientVersionEvidence, needRuntime bool, err error) {
	return prepareClientVersionEvidence(ctx)
}

func checkClientVersionAgainstRuntime(original, current domain.ClientVersionEvidence, rv sqlc.RuntimeVersion) error {
	return verifyClientVersionMinimum(rv.MinClientVersion, original, current)
}

func verifyClientVersionMinimum(minClientVersion string, original, current domain.ClientVersionEvidence) error {
	if domain.ParseClientVersionEvidence(minClientVersion).State != "valid" {
		return nil
	}
	for _, evidence := range []domain.ClientVersionEvidence{original, current} {
		ok, err := evidence.MeetsMinimum(minClientVersion)
		if err != nil {
			return invalidArgument("client_version", errors.New("invalid client version"))
		}
		if !ok {
			version := strings.Join(evidence.Parts[:3], ".")
			if evidence.Parts[3] != "" {
				version += "-" + evidence.Parts[3]
			}
			return errs.New(errs.CodeClientUpgradeRequired, "client version is below the minimum required by this instance's runtime").
				WithDetails(map[string]any{"client_version": version, "min_client_version": strings.TrimSpace(minClientVersion)})
		}
		if original == current {
			break
		}
	}
	return nil
}

func checkClientVersionForInstance(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) error {
	if err := checkInstanceRemotePolicy(ctx, q, inst.TenantID, inst.PolicyRemotePending); err != nil {
		return err
	}
	original, current, needRuntime, err := validateClientVersionEvidence(ctx)
	if err != nil || !needRuntime {
		return err
	}
	rtID := effectiveInstanceRuntimeVersionID(inst)
	rv, err := q.GetRuntimeVersionByID(ctx, rtID)
	if err != nil {
		return fmt.Errorf("load runtime %s for client version check: %w", rtID, err)
	}
	return checkClientVersionAgainstRuntime(original, current, rv)
}

func checkPreloadedRemotePolicy(
	remotePending bool,
	platRaw []byte, platLoaded, platNoRows bool,
	tenRaw []byte, tenLoaded, tenNoRows bool,
	batchErr error,
) error {
	if remotePending {
		return t3PolicyBlocked("policy_generation_pending", nil)
	}
	if platNoRows {
		return pgx.ErrNoRows
	}
	if !platLoaded {
		return batchErr
	}
	plat, err := domain.ParsePlatformT3Policy(platRaw)
	if err != nil {
		return err
	}
	if tenNoRows {
		return notFoundOr(pgx.ErrNoRows, "tenant")
	}
	if !tenLoaded {
		return batchErr
	}
	ten, err := domain.ParseTenantT3Policy(tenRaw)
	if err != nil {
		return err
	}
	effective := domain.ResolveEffectiveT3Policy(plat, ten)
	if !effective.Runnable {
		return t3PolicyBlocked("policy_not_runnable", effective.Conflicts)
	}
	if !slices.Contains(effective.Clients, domain.T3PolicyClientRemote) {
		return t3PolicyBlocked("remote_client_disabled", effective.Conflicts)
	}
	return nil
}

func checkPreloadedLoginSession(ctx context.Context, user sqlc.User, loaded, noRows bool, batchErr error) error {
	id, ok := auth.FromContext(ctx)
	if !ok || id.SessionID == "" || id.TokenID != "" {
		return errInvalidSession
	}
	if noRows {
		return validateSessionUser(user, pgx.ErrNoRows, id.SessionID)
	}
	if !loaded {
		return validateSessionUser(user, batchErr, id.SessionID)
	}
	return validateSessionUser(user, nil, id.SessionID)
}

func instanceRunGeneration(inst sqlc.AgentInstance) gateway.RunGeneration {
	return gateway.RunGeneration{
		OperationID: inst.RuntimeRunOpID.String, RuntimeID: effectiveInstanceRuntimeVersionID(inst),
		MutationSeq: inst.RuntimeVersionMutationSeq, PolicyGeneration: inst.PolicyGeneration,
	}
}

func sameInstanceRun(before, after sqlc.AgentInstance) bool {
	return before.ID == after.ID && before.TenantID == after.TenantID && before.OwnerID == after.OwnerID &&
		before.ProjectID == after.ProjectID && before.NodeID == after.NodeID && before.TargetID == after.TargetID &&
		instanceRunGeneration(before) == instanceRunGeneration(after)
}

func checkLoginSession(ctx context.Context, q *sqlc.Queries, now time.Time) error {
	id, ok := auth.FromContext(ctx)
	if !ok || id.SessionID == "" || id.TokenID != "" {
		return errInvalidSession
	}
	user, err := q.GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{FamilyID: id.SessionID, UserID: id.UserID, Now: ts(now)})
	return validateSessionUser(user, err, id.SessionID)
}

const GatewayTicketTTL = 60 * time.Second

const GatewayTicketPrefix = "ogt_"

const freshWakeRenewSkipWindow = 60 * time.Second

func skipFreshSandboxRenew(inst sqlc.AgentInstance, now time.Time) bool {
	return inst.State == string(domain.StateRunning) &&
		inst.StateChangedAt.Valid &&
		now.Sub(inst.StateChangedAt.Time) >= 0 &&
		now.Sub(inst.StateChangedAt.Time) < freshWakeRenewSkipWindow
}

type ConnectResult struct {
	EnvironmentURL string
	PairingURL     string
	Credential     string
	ExpiresAt      string
}

type GatewayTicket struct {
	Ticket    string
	ExpiresAt time.Time
}

type gatewayTicketBinding struct {
	TenantID   string
	InstanceID string
	UserID     string
	SessionID  string
	Purpose    string
	Port       int32
	AccessKind instanceAccessKind
	GrantID    string
	Scopes     []string
	Version    domain.ClientVersionEvidence
	Run        gateway.RunGeneration
}

func accessGrantID(grant *sqlc.BreakGlassGrant) string {
	if grant == nil {
		return ""
	}
	return grant.ID
}

func accessScopesForDecision(dec instanceAccessDecision) []string {
	if dec.Kind == instanceAccessOwner {
		return slices.Clone(oginit.MemberScopes)
	}
	if dec.Grant == nil {
		return nil
	}
	return domain.BreakGlassScopes(dec.Grant.IncludeFilesystem)
}

func buildGatewayTicketParams(ticketID, tokenHash string, expiresAt time.Time, binding gatewayTicketBinding) (sqlc.CreateGatewayTicketParams, error) {
	if binding.Version.Validate() != nil || len(binding.Scopes) == 0 || binding.SessionID == "" || binding.Run.RuntimeID == "" {
		return sqlc.CreateGatewayTicketParams{}, errors.New("incomplete gateway ticket binding")
	}
	accessKind := pgtype.Text{String: string(binding.AccessKind), Valid: true}
	grantID := pgtype.Text{String: binding.GrantID, Valid: binding.GrantID != ""}
	versionState := pgtype.Text{String: binding.Version.State, Valid: true}
	return sqlc.CreateGatewayTicketParams{
		ID: ticketID, TenantID: binding.TenantID, InstanceID: binding.InstanceID, UserID: binding.UserID,
		SessionID: binding.SessionID, TokenHash: tokenHash, Purpose: binding.Purpose, Port: binding.Port,
		ExpiresAt: ts(expiresAt), AccessKind: accessKind, GrantID: grantID, AccessScopes: binding.Scopes,
		ClientVersionState: versionState, ClientVersionParts: binding.Version.MarshalParts(),
		RunOpID:          pgtype.Text{String: binding.Run.OperationID, Valid: true},
		RuntimeID:        pgtype.Text{String: binding.Run.RuntimeID, Valid: true},
		MutationSeq:      pgtype.Int8{Int64: binding.Run.MutationSeq, Valid: true},
		PolicyGeneration: pgtype.Int8{Int64: binding.Run.PolicyGeneration, Valid: true},
	}, nil
}

func persistGatewayTicket(ctx context.Context, q *sqlc.Queries, tokenHash string, expiresAt time.Time, binding gatewayTicketBinding) (string, error) {
	if binding.Purpose == GatewayTicketPurposePreview {
		current, err := q.GetInstanceForShare(ctx, sqlc.GetInstanceForShareParams{TenantID: binding.TenantID, ID: binding.InstanceID})
		if err != nil {
			return "", notFoundOr(err, "instance")
		}
		if current.OwnerID != binding.UserID || binding.AccessKind != instanceAccessOwner || current.State != string(domain.StateRunning) {
			return "", errs.NotFound("instance")
		}
		binding.Run = instanceRunGeneration(current)
	}
	ticketID := ids.New(ids.GatewayTicket)
	params, err := buildGatewayTicketParams(ticketID, tokenHash, expiresAt, binding)
	if err != nil {
		return "", err
	}
	if err := q.CreateGatewayTicket(ctx, params); err != nil {
		return "", err
	}
	return ticketID, nil
}

func checkOwnedAccessRowStatus(row sqlc.GetInstanceAccessRowRow) error {
	switch {
	case row.TenantStatus != "active":
		return errs.New(errs.CodeTenantSuspended, "tenant is suspended")
	case row.ProjectStatus != "active":
		return errs.New(errs.CodePermissionDenied, "project is archived")
	case row.MembershipStatus != "active" || !row.OwnerInProject:
		return errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
	}
	return nil
}

func ownedInstance(ctx context.Context, q *sqlc.Queries, tenantID, instanceID string, p authz.Principal) (sqlc.AgentInstance, error) {
	inst, err := q.GetInstanceForShare(ctx, sqlc.GetInstanceForShareParams{TenantID: tenantID, ID: instanceID})
	if err != nil {
		return inst, notFoundOr(err, "instance")
	}
	if _, err := instanceAccess(ctx, q, inst, p); err != nil {
		return inst, err
	}
	if inst.OwnerID != p.UserID {
		return inst, errs.New(errs.CodePermissionDenied, "only the owner can enter the instance")
	}
	row, err := q.GetInstanceAccessRow(ctx, sqlc.GetInstanceAccessRowParams{TenantID: tenantID, ID: instanceID})
	if err != nil {
		return inst, notFoundOr(err, "instance")
	}
	if err := checkOwnedAccessRowStatus(row); err != nil {
		return inst, err
	}
	return inst, nil
}

type connectReadSnapshot struct {
	inst       sqlc.AgentInstance
	instLoaded bool
	instNoRows bool

	row       sqlc.GetInstanceAccessRowRow
	rowLoaded bool
	rowNoRows bool

	grant       sqlc.BreakGlassGrant
	grantLoaded bool
	grantNoRows bool

	sessUser   sqlc.User
	sessLoaded bool
	sessNoRows bool

	platRaw    []byte
	platLoaded bool
	platNoRows bool

	tenRaw    []byte
	tenLoaded bool
	tenNoRows bool

	rv            sqlc.RuntimeVersion
	rvLoaded      bool
	rvNoRows      bool
	rvRequestedID string
}

type connectBatchReadSpec struct {
	tenantID        string
	instanceID      string
	now             time.Time
	skipInstance    bool
	skipAccessRow   bool
	speculativeRTID string
}

func buildConnectReadSteps(ctx context.Context, spec connectBatchReadSpec, snap *connectReadSnapshot) []func(q *sqlc.Queries) error {
	steps := make([]func(q *sqlc.Queries) error, 0, 6)
	if !spec.skipInstance {
		steps = append(steps, func(q *sqlc.Queries) error {
			var err error
			snap.inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: spec.tenantID, ID: spec.instanceID})
			if errors.Is(err, pgx.ErrNoRows) {
				snap.instNoRows = true
				return nil
			}
			if err != nil {
				return err
			}
			snap.instLoaded = true
			return nil
		})
	}
	if !spec.skipAccessRow {
		steps = append(steps, func(q *sqlc.Queries) error {
			var err error
			snap.row, err = q.GetInstanceAccessRow(ctx, sqlc.GetInstanceAccessRowParams{TenantID: spec.tenantID, ID: spec.instanceID})
			if errors.Is(err, pgx.ErrNoRows) {
				snap.rowNoRows = true
				return nil
			}
			if err != nil {
				return err
			}
			snap.rowLoaded = true
			return nil
		})
	}
	if id, ok := auth.FromContext(ctx); ok && id.SessionID != "" && id.TokenID == "" {
		steps = append(steps, func(q *sqlc.Queries) error {
			var err error
			snap.sessUser, err = q.GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{
				FamilyID: id.SessionID, UserID: id.UserID, Now: ts(spec.now),
			})
			if errors.Is(err, pgx.ErrNoRows) {
				snap.sessNoRows = true
				return nil
			}
			if err != nil {
				return err
			}
			snap.sessLoaded = true
			return nil
		})
	}
	steps = append(steps,
		func(q *sqlc.Queries) error {
			var err error
			snap.platRaw, err = q.GetPlatformT3Policy(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				snap.platNoRows = true
				return nil
			}
			if err != nil {
				return err
			}
			snap.platLoaded = true
			return nil
		},
		func(q *sqlc.Queries) error {
			var err error
			snap.tenRaw, err = q.GetTenantT3Policy(ctx, spec.tenantID)
			if errors.Is(err, pgx.ErrNoRows) {
				snap.tenNoRows = true
				return nil
			}
			if err != nil {
				return err
			}
			snap.tenLoaded = true
			return nil
		},
	)
	if spec.speculativeRTID != "" {
		snap.rvRequestedID = spec.speculativeRTID
		steps = append(steps, func(q *sqlc.Queries) error {
			var err error
			snap.rv, err = q.GetRuntimeVersionByID(ctx, spec.speculativeRTID)
			if errors.Is(err, pgx.ErrNoRows) {
				snap.rvNoRows = true
				return nil
			}
			if err != nil {
				return err
			}
			snap.rvLoaded = true
			return nil
		})
	}
	return steps
}

func evaluatePreloadedSessionAndClientVersion(
	ctx context.Context,
	q *sqlc.Queries,
	inst sqlc.AgentInstance,
	snap *connectReadSnapshot,
	batchErr error,
) error {
	if err := checkPreloadedLoginSession(ctx, snap.sessUser, snap.sessLoaded, snap.sessNoRows, batchErr); err != nil {
		return err
	}
	if err := checkPreloadedRemotePolicy(
		inst.PolicyRemotePending,
		snap.platRaw, snap.platLoaded, snap.platNoRows,
		snap.tenRaw, snap.tenLoaded, snap.tenNoRows,
		batchErr,
	); err != nil {
		return err
	}
	origVer, curVer, needRuntime, err := validateClientVersionEvidence(ctx)
	if err != nil {
		return err
	}
	if needRuntime {
		rtID := effectiveInstanceRuntimeVersionID(inst)
		var rv sqlc.RuntimeVersion
		if snap.rvRequestedID != "" && snap.rvRequestedID == rtID {
			switch {
			case snap.rvNoRows:
				return fmt.Errorf("load runtime %s for client version check: %w", rtID, pgx.ErrNoRows)
			case !snap.rvLoaded:
				return fmt.Errorf("load runtime %s for client version check: %w", rtID, batchErr)
			default:
				rv = snap.rv
			}
		} else {
			if batchErr != nil {
				return batchErr
			}
			var rerr error
			rv, rerr = q.GetRuntimeVersionByID(ctx, rtID)
			if rerr != nil {
				return fmt.Errorf("load runtime %s for client version check: %w", rtID, rerr)
			}
		}
		if err := checkClientVersionAgainstRuntime(origVer, curVer, rv); err != nil {
			return err
		}
	}
	return batchErr
}

func evaluateOwnedConnectSnapshot(
	ctx context.Context,
	p authz.Principal,
	snap *connectReadSnapshot,
	batchErr error,
	loadProjectRole func(inst sqlc.AgentInstance) (string, error),
) (original, current domain.ClientVersionEvidence, needRuntime bool, err error) {
	if snap.instNoRows {
		return original, current, false, errs.NotFound("instance")
	}
	if !snap.instLoaded {
		return original, current, false, batchErr
	}
	switch {
	case !p.SuperAdmin && p.TenantRole == "":
		return original, current, false, errs.NotFound("instance")
	case !p.SuperAdmin && p.TenantRole != authz.TenantAdmin:
		if snap.inst.OwnerID == p.UserID {
			if snap.rowNoRows {
				return original, current, false, errs.NotFound("instance")
			}
			if !snap.rowLoaded {
				return original, current, false, batchErr
			}
			if !snap.row.OwnerInProject {
				return original, current, false, errs.NotFound("instance")
			}
		} else {
			role, rerr := loadProjectRole(snap.inst)
			if rerr != nil && !errors.Is(rerr, pgx.ErrNoRows) {
				return original, current, false, rerr
			}
			if _, cerr := authz.CanInstance(p, role, false); cerr != nil {
				return original, current, false, cerr
			}
			return original, current, false, errs.New(errs.CodePermissionDenied, "only the owner can enter the instance")
		}
	default:
		if snap.inst.OwnerID != p.UserID {
			return original, current, false, errs.New(errs.CodePermissionDenied, "only the owner can enter the instance")
		}
	}
	if snap.rowNoRows {
		return original, current, false, errs.NotFound("instance")
	}
	if !snap.rowLoaded {
		return original, current, false, batchErr
	}
	if err := checkOwnedAccessRowStatus(snap.row); err != nil {
		return original, current, false, err
	}
	if err := checkPreloadedLoginSession(ctx, snap.sessUser, snap.sessLoaded, snap.sessNoRows, batchErr); err != nil {
		return original, current, false, err
	}
	if err := checkPreloadedRemotePolicy(
		snap.inst.PolicyRemotePending,
		snap.platRaw, snap.platLoaded, snap.platNoRows,
		snap.tenRaw, snap.tenLoaded, snap.tenNoRows,
		batchErr,
	); err != nil {
		return original, current, false, err
	}
	original, current, needRuntime, err = validateClientVersionEvidence(ctx)
	if err != nil {
		return original, current, false, err
	}
	return original, current, needRuntime, nil
}

func (s *InstanceService) Connect(ctx context.Context, instanceID string, wake bool) (*ConnectResult, error) {
	if err := requireHumanSession(ctx); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}
	var snap connectReadSnapshot
	readNow := s.clock.Now()
	batchErr := withScopeReadBatch(ctx, s.store, readScope, buildConnectReadSteps(ctx, connectBatchReadSpec{
		tenantID:   sc.TenantID,
		instanceID: instanceID,
		now:        readNow,
	}, &snap)...)
	originalVersion, currentVersion, needRuntime, err := evaluateOwnedConnectSnapshot(ctx, p, &snap, batchErr, func(inst sqlc.AgentInstance) (string, error) {
		var (
			role       string
			roleNoRows bool
		)
		rerr := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			var err error
			role, err = q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
				TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: p.UserID,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				roleNoRows = true
				return nil
			}
			return err
		})
		if roleNoRows {
			return "", pgx.ErrNoRows
		}
		return role, rerr
	})
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", instanceID, err)
	}
	if batchErr != nil {
		return nil, fmt.Errorf("connect %s: %w", instanceID, batchErr)
	}
	inst := snap.inst
	var (
		preloadedRV       sqlc.RuntimeVersion
		preloadedRVLoaded bool
	)
	needWakeFailure := inst.State == string(domain.StateFailed)
	if needRuntime || needWakeFailure {
		var (
			rv         sqlc.RuntimeVersion
			rvLoaded   bool
			rvNoRows   bool
			latestOp   sqlc.Operation
			opLoaded   bool
			opNoRows   bool
			rtID       = effectiveInstanceRuntimeVersionID(inst)
			followStep []func(q *sqlc.Queries) error
		)
		if needRuntime {
			followStep = append(followStep, func(q *sqlc.Queries) error {
				var err error
				rv, err = q.GetRuntimeVersionByID(ctx, rtID)
				if errors.Is(err, pgx.ErrNoRows) {
					rvNoRows = true
					return nil
				}
				if err != nil {
					return err
				}
				rvLoaded = true
				return nil
			})
		}
		if needWakeFailure {
			followStep = append(followStep, func(q *sqlc.Queries) error {
				var err error
				latestOp, err = q.GetLatestOperation(ctx, sqlc.GetLatestOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID})
				if errors.Is(err, pgx.ErrNoRows) {
					opNoRows = true
					return nil
				}
				if err != nil {
					return err
				}
				opLoaded = true
				return nil
			})
		}
		followErr := withScopeReadBatch(ctx, s.store, readScope, followStep...)
		if needRuntime {
			switch {
			case rvNoRows:
				return nil, fmt.Errorf("connect %s: %w", instanceID, fmt.Errorf("load runtime %s for client version check: %w", rtID, pgx.ErrNoRows))
			case !rvLoaded:
				return nil, fmt.Errorf("connect %s: %w", instanceID, fmt.Errorf("load runtime %s for client version check: %w", rtID, followErr))
			}
			if err := checkClientVersionAgainstRuntime(originalVersion, currentVersion, rv); err != nil {
				return nil, fmt.Errorf("connect %s: %w", instanceID, err)
			}
			preloadedRV, preloadedRVLoaded = rv, true
		}
		if !needWakeFailure && followErr != nil {
			return nil, fmt.Errorf("connect %s: %w", instanceID, followErr)
		}
		if inst.State == string(domain.StateHibernated) {
			if !wake {
				return nil, fmt.Errorf("connect %s: %w", instanceID, errs.New(errs.CodeInstanceUnavailable, "the instance is hibernated").
					WithDetails(map[string]any{"instance_id": inst.ID, "state": inst.State}))
			}
			return nil, s.WakeForAccess(ctx, sc.TenantID, instanceID, p.UserID)
		}
		if needWakeFailure {
			var opErr error
			if opNoRows {
				opErr = pgx.ErrNoRows
			} else if !opLoaded {
				opErr = followErr
			}
			if err := wakeFailureFromOperation(inst, latestOp, opErr); err != nil {
				return nil, fmt.Errorf("connect %s: %w", instanceID, err)
			}
		}
		if followErr != nil {
			return nil, fmt.Errorf("connect %s: %w", instanceID, followErr)
		}
	} else if inst.State == string(domain.StateHibernated) {
		if !wake {
			return nil, fmt.Errorf("connect %s: %w", instanceID, errs.New(errs.CodeInstanceUnavailable, "the instance is hibernated").
				WithDetails(map[string]any{"instance_id": inst.ID, "state": inst.State}))
		}
		return nil, s.WakeForAccess(ctx, sc.TenantID, instanceID, p.UserID)
	}
	if err := connectStateErr(inst); err != nil {
		return nil, fmt.Errorf("connect %s: %w", instanceID, err)
	}
	if inst.State == string(domain.StateRunning) && s.conn.SandboxRenew != nil && inst.TargetID.Valid && !inst.NodeID.Valid &&
		!skipFreshSandboxRenew(inst, s.clock.Now()) {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		perr := s.conn.SandboxRenew(pctx, provider.Instance{
			ID:        inst.ID,
			TenantID:  inst.TenantID,
			ProjectID: inst.ProjectID,
			TargetID:  inst.TargetID.String,
			DataClass: inst.DataClass,
		})
		cancel()
		if errors.Is(perr, sandbox.ErrSandboxPaused) {
			if changed, curState, herr := markSandboxHibernated(ctx, s.store, sc.TenantID, instanceID); herr == nil && (changed || curState == string(domain.StateHibernated)) {
				if !wake {
					return nil, errs.New(errs.CodeInstanceUnavailable, "the instance is hibernated").
						WithDetails(map[string]any{"instance_id": inst.ID, "state": string(domain.StateHibernated)})
				}
				return nil, s.WakeForAccess(ctx, sc.TenantID, instanceID, p.UserID)
			}
		}
	}
	if inst.State == string(domain.StateRunning) && s.conn.TunnelProbe != nil && inst.TargetID.Valid && !inst.NodeID.Valid {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		perr := s.conn.TunnelProbe(pctx, inst)
		cancel()
		if perr != nil {
			return nil, errs.Wrap(errs.CodeUnavailable, "the instance tunnel is not reachable", perr).
				WithDetails(map[string]any{"instance_id": inst.ID, "state": inst.State})
		}
	}
	if s.conn.Pairing == nil {
		return nil, errs.New(errs.CodeUnavailable, "instance access is not configured")
	}
	pairingCtx := ctx
	if preloadedRVLoaded {
		pairingCtx = withPreloadedRuntimeFeatures(ctx, preloadedRV.ID, preloadedRV.Features)
	}
	pairing, err := s.conn.Pairing.IssuePairing(pairingCtx, inst)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInstanceUnavailable, "the instance could not issue a pairing credential", err).
			WithDetails(map[string]any{"instance_id": inst.ID, "state": inst.State})
	}
	env := s.environmentURL(inst.ID)
	pair, _ := url.Parse(env)
	pair.Path = "/pair"
	pair.Fragment = url.Values{"token": {pairing.Credential}}.Encode()
	if err := s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		// Acquire the FOR SHARE row lock first so session expiration is evaluated against the post-lock clock.
		current, err := q.GetInstanceForShare(ctx, sqlc.GetInstanceForShareParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		switch {
		case !p.SuperAdmin && p.TenantRole == "":
			return errs.NotFound("instance")
		case !p.SuperAdmin && p.TenantRole != authz.TenantAdmin:
			if current.OwnerID != p.UserID {
				role, rerr := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
					TenantID: current.TenantID, ProjectID: current.ProjectID, UserID: p.UserID,
				})
				if rerr != nil && !errors.Is(rerr, pgx.ErrNoRows) {
					return rerr
				}
				if _, cerr := authz.CanInstance(p, role, false); cerr != nil {
					return cerr
				}
				return errs.New(errs.CodePermissionDenied, "only the owner can enter the instance")
			}
		default:
			if current.OwnerID != p.UserID {
				return errs.New(errs.CodePermissionDenied, "only the owner can enter the instance")
			}
		}

		recheckNow := s.clock.Now()
		curRTID := effectiveInstanceRuntimeVersionID(current)
		speculativeRTID := ""
		if tx != nil && needRuntime && curRTID != "" {
			speculativeRTID = curRTID
		}
		recheckSnap := connectReadSnapshot{inst: current, instLoaded: true}
		recheckBatchErr := store.Batch(ctx, tx, q, buildConnectReadSteps(ctx, connectBatchReadSpec{
			tenantID:        sc.TenantID,
			instanceID:      instanceID,
			now:             recheckNow,
			skipInstance:    true,
			speculativeRTID: speculativeRTID,
		}, &recheckSnap)...)
		origVer, curVer, needRT, err := evaluateOwnedConnectSnapshot(ctx, p, &recheckSnap, recheckBatchErr, nil)
		if err != nil {
			return err
		}
		if needRT {
			rtID := effectiveInstanceRuntimeVersionID(current)
			var rv sqlc.RuntimeVersion
			if recheckSnap.rvRequestedID != "" && recheckSnap.rvRequestedID == rtID {
				switch {
				case recheckSnap.rvNoRows:
					return fmt.Errorf("load runtime %s for client version check: %w", rtID, pgx.ErrNoRows)
				case !recheckSnap.rvLoaded:
					return fmt.Errorf("load runtime %s for client version check: %w", rtID, recheckBatchErr)
				default:
					rv = recheckSnap.rv
				}
			} else {
				if recheckBatchErr != nil {
					return recheckBatchErr
				}
				var rerr error
				rv, rerr = q.GetRuntimeVersionByID(ctx, rtID)
				if rerr != nil {
					return fmt.Errorf("load runtime %s for client version check: %w", rtID, rerr)
				}
			}
			if err := checkClientVersionAgainstRuntime(origVer, curVer, rv); err != nil {
				return err
			}
		}
		if recheckBatchErr != nil {
			return recheckBatchErr
		}
		if !sameInstanceRun(inst, current) || current.State != string(domain.StateRunning) {
			return errs.New(errs.CodeInstanceUnavailable, "instance changed during pairing")
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "connectInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"pairing_id": pairing.ID, "scopes": len(pairing.Scopes)},
		})
	}); err != nil {
		if aborter, ok := s.conn.Pairing.(interface {
			AbortBreakGlassPairing(context.Context, sqlc.AgentInstance, string) error
		}); ok && pairing.ID != "" {
			abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = aborter.AbortBreakGlassPairing(abortCtx, inst, pairing.ID)
		}
		return nil, fmt.Errorf("recheck connect %s: %w", instanceID, err)
	}
	return &ConnectResult{EnvironmentURL: env, PairingURL: pair.String(), Credential: pairing.Credential, ExpiresAt: pairing.ExpiresAt}, nil
}

func connectStateErr(inst sqlc.AgentInstance) error {
	err := domain.CheckAction(domain.InstanceState(inst.State), domain.ActionConnect, false)
	details := map[string]any{"instance_id": inst.ID, "state": inst.State}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, domain.ErrInstanceWaking):
		return errs.New(errs.CodeInstanceWaking, "the instance is starting").WithDetails(details)
	case errors.Is(err, domain.ErrInstanceStopped):
		return errs.New(errs.CodeInstanceStopped, "the instance is stopped").WithDetails(details)
	}
	return errs.New(errs.CodeInvalidState, "the instance cannot be connected in its current state").WithDetails(details)
}

func (s *InstanceService) environmentURL(instanceID string) string {
	host := instanceID + "." + s.conn.EnvDomain
	if s.conn.EnvPort != 0 {
		host += ":" + strconv.Itoa(s.conn.EnvPort)
	}
	return s.conn.EnvScheme + "://" + host
}

func (s *InstanceService) IssueGatewayTicket(ctx context.Context, instanceID string) (*GatewayTicket, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	id, ok := auth.FromContext(ctx)
	if !ok || id.SessionID == "" {
		return nil, errs.New(errs.CodeUnauthenticated, "a login session is required")
	}
	token, hash, err := auth.NewOpaqueToken(GatewayTicketPrefix)
	if err != nil {
		return nil, err
	}
	now := s.clock.Now()
	out := &GatewayTicket{Ticket: token, ExpiresAt: now.Add(GatewayTicketTTL)}
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		// Acquire the FOR SHARE row lock first so session and grant expiration use the post-lock clock
		// and owners never touch break_glass_grants.
		inst, err := q.GetInstanceForShare(ctx, sqlc.GetInstanceForShareParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		var (
			row sqlc.GetInstanceAccessRowRow
			dec instanceAccessDecision
		)
		if tx != nil {
			readNow := s.clock.Now()
			rtID := effectiveInstanceRuntimeVersionID(inst)
			speculativeRTID := ""
			if _, _, wantRT, verErr := validateClientVersionEvidence(ctx); verErr == nil && wantRT && rtID != "" {
				speculativeRTID = rtID
			}
			if inst.OwnerID == p.UserID {
				snap := connectReadSnapshot{inst: inst, instLoaded: true}
				readBatchErr := store.Batch(ctx, tx, q, buildConnectReadSteps(ctx, connectBatchReadSpec{
					tenantID:        sc.TenantID,
					instanceID:      instanceID,
					now:             readNow,
					skipInstance:    true,
					speculativeRTID: speculativeRTID,
				}, &snap)...)
				if snap.rowNoRows {
					return errs.NotFound("instance")
				}
				if !snap.rowLoaded {
					return readBatchErr
				}
				row = snap.row
				accessRow := instanceAccessRow{
					ID: row.ID, TenantID: row.TenantID, ProjectID: row.ProjectID, OwnerID: row.OwnerID,
					TenantStatus: row.TenantStatus, ProjectStatus: row.ProjectStatus,
					MembershipStatus: row.MembershipStatus, OwnerInProject: row.OwnerInProject,
				}
				if accessRow.OwnerID == p.UserID {
					dec = evaluateOwnerAccess(accessRow)
					if err := decisionError(dec); err != nil {
						return err
					}
				} else {
					if readBatchErr != nil {
						return readBatchErr
					}
					dec, err = evaluateInstanceAccess(ctx, q, accessRow, p.UserID, readNow, true)
					if err != nil {
						return err
					}
					if err := decisionError(dec); err != nil {
						return err
					}
				}
				if err := evaluatePreloadedSessionAndClientVersion(ctx, q, inst, &snap, readBatchErr); err != nil {
					return err
				}
			} else {
				// Non-owner access evaluation may execute GetMembership/GetProjectMemberRole on tx; keep
				// policy/runtime queries in a separate post-access batch so later SQL errors cannot abort
				// tx before access decision completes or mask higher-precedence auth/session errors.
				var (
					accessSnap connectReadSnapshot
				)
				accessBatchErr := store.Batch(ctx, tx, q,
					func(bq *sqlc.Queries) error {
						var err error
						accessSnap.row, err = bq.GetInstanceAccessRow(ctx, sqlc.GetInstanceAccessRowParams{TenantID: sc.TenantID, ID: instanceID})
						if errors.Is(err, pgx.ErrNoRows) {
							accessSnap.rowNoRows = true
							return nil
						}
						if err != nil {
							return err
						}
						accessSnap.rowLoaded = true
						return nil
					},
					func(bq *sqlc.Queries) error {
						var err error
						accessSnap.grant, err = bq.GetActiveBreakGlassGrant(ctx, sqlc.GetActiveBreakGlassGrantParams{
							TenantID: sc.TenantID, InstanceID: instanceID, RequesterID: p.UserID, Now: ts(readNow),
						})
						if errors.Is(err, pgx.ErrNoRows) {
							accessSnap.grantNoRows = true
							return nil
						}
						if err != nil {
							return err
						}
						accessSnap.grantLoaded = true
						return nil
					},
				)
				if accessSnap.rowNoRows {
					return errs.NotFound("instance")
				}
				if !accessSnap.rowLoaded {
					return accessBatchErr
				}
				row = accessSnap.row
				accessRow := instanceAccessRow{
					ID: row.ID, TenantID: row.TenantID, ProjectID: row.ProjectID, OwnerID: row.OwnerID,
					TenantStatus: row.TenantStatus, ProjectStatus: row.ProjectStatus,
					MembershipStatus: row.MembershipStatus, OwnerInProject: row.OwnerInProject,
				}
				if accessRow.OwnerID == p.UserID {
					dec = evaluateOwnerAccess(accessRow)
					if err := decisionError(dec); err != nil {
						return err
					}
					if accessBatchErr != nil {
						return accessBatchErr
					}
				} else {
					var grantErr error
					switch {
					case accessSnap.grantNoRows:
						grantErr = pgx.ErrNoRows
					case !accessSnap.grantLoaded:
						grantErr = accessBatchErr
					}
					dec, err = evaluateInstanceAccessWithGrant(ctx, q, accessRow, p.UserID, readNow, true, accessSnap.grant, grantErr)
					if err != nil {
						return err
					}
					if err := decisionError(dec); err != nil {
						return err
					}
					if accessBatchErr != nil {
						return accessBatchErr
					}
				}

				policySnap := connectReadSnapshot{inst: inst, instLoaded: true, row: row, rowLoaded: true}
				policyBatchErr := store.Batch(ctx, tx, q, buildConnectReadSteps(ctx, connectBatchReadSpec{
					tenantID:        sc.TenantID,
					instanceID:      instanceID,
					now:             s.clock.Now(),
					skipInstance:    true,
					skipAccessRow:   true,
					speculativeRTID: speculativeRTID,
				}, &policySnap)...)
				if err := evaluatePreloadedSessionAndClientVersion(ctx, q, inst, &policySnap, policyBatchErr); err != nil {
					return err
				}
			}
		} else {
			row, dec, err = loadAccessDecision(ctx, q, sc.TenantID, instanceID, p.UserID, s.clock.Now(), true)
			if err != nil {
				return err
			}
			if err := decisionError(dec); err != nil {
				return err
			}
			if err := checkLoginSession(ctx, q, s.clock.Now()); err != nil {
				return err
			}
			if err := checkClientVersionForInstance(ctx, q, inst); err != nil {
				return err
			}
		}

		writeNow := s.clock.Now()
		out.ExpiresAt = writeNow.Add(GatewayTicketTTL)
		version := clientVersionEvidenceFromContext(ctx)
		ticketID := ids.New(ids.GatewayTicket)
		ticketParams, err := buildGatewayTicketParams(ticketID, hash, out.ExpiresAt, gatewayTicketBinding{
			TenantID: sc.TenantID, InstanceID: row.ID, UserID: p.UserID, SessionID: id.SessionID,
			Purpose: GatewayTicketPurposeInstance, AccessKind: dec.Kind, GrantID: accessGrantID(dec.Grant),
			Scopes: accessScopesForDecision(dec), Version: version, Run: instanceRunGeneration(inst),
		})
		if err != nil {
			return err
		}
		deleteBefore := ts(writeNow.Add(-time.Hour))
		return store.Batch(ctx, tx, q,
			func(bq *sqlc.Queries) error {
				return bq.DeleteExpiredGatewayTickets(ctx, sqlc.DeleteExpiredGatewayTicketsParams{
					TenantID: sc.TenantID, Before: deleteBefore,
				})
			},
			func(bq *sqlc.Queries) error {
				return bq.CreateGatewayTicket(ctx, ticketParams)
			},
			func(bq *sqlc.Queries) error {
				return s.audit.Record(ctx, bq, audit.Entry{
					Action: "createGatewayTicket", ResourceType: "instance", ResourceID: row.ID,
					Params: map[string]any{"ticket_id": ticketID, "access": string(dec.Kind)},
				})
			},
		)
	})
	if err != nil {
		return nil, fmt.Errorf("gateway ticket for %s: %w", instanceID, err)
	}
	return out, nil
}
