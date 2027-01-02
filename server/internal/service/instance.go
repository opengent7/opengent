package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const idempotencyWindow = 24 * time.Hour

type InstanceService struct {
	store                Store
	audit                *audit.Recorder
	clock                clock.Clock
	queue                *lifecycle.Queue
	conn                 ConnectOptions
	snapshots            bool
	sessionPolicy        domain.SessionRestartPolicy
	sandboxWakeKind      func(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (string, error)
	sandboxWakeKindBatch SandboxWakeKindBatch
	sandboxCaps          SandboxCapabilities
	sandboxCapsBatch     SandboxCapabilitiesBatch
	buildEnabled         bool
	enqueueBuild         func(context.Context) error
	agentPackages        *AgentPackageDelivery
}

type SandboxCapabilities func(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (caps provider.Capabilities, ok bool, err error)

type SandboxCapabilitiesBatch func(ctx context.Context, q *sqlc.Queries, tenantID string, targetIDs []string) (map[string]provider.Capabilities, error)

type SandboxWakeKindBatch func(ctx context.Context, q *sqlc.Queries, tenantID string, targetIDs []string) (map[string]string, error)

func (s *InstanceService) SetSandboxWakeKind(fn func(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (string, error)) {
	s.sandboxWakeKind = fn
}

func (s *InstanceService) SetSandboxWakeKindBatch(fn SandboxWakeKindBatch) {
	s.sandboxWakeKindBatch = fn
}

func (s *InstanceService) SetSandboxCapabilities(fn SandboxCapabilities) {
	s.sandboxCaps = fn
}

func (s *InstanceService) SetSandboxCapabilitiesBatch(fn SandboxCapabilitiesBatch) {
	s.sandboxCapsBatch = fn
}

func (s *InstanceService) targetRunsCustomImages(ctx context.Context, q *sqlc.Queries, tenantID, targetID, targetType string) (bool, error) {
	if targetType != "sandbox" {
		return domain.TargetSupportsCustomImage(targetType), nil
	}
	if s.sandboxCaps == nil {
		return false, nil
	}
	caps, _, err := s.sandboxCaps(ctx, q, tenantID, targetID)
	return caps.CustomImage, err
}

func errCustomImageUnsupported(field string) error {
	return errs.New(errs.CodeInvalidArgument, "the target cannot run custom images").
		WithDetails(map[string]any{"field": field, "reason": "custom_image_unsupported"})
}

func (s *InstanceService) SetSessionRestartPolicy(p domain.SessionRestartPolicy) { s.sessionPolicy = p }

type PairingIssuer interface {
	IssuePairing(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Pairing, error)
}

type ConnectOptions struct {
	Pairing       PairingIssuer
	EnvDomain     string
	EnvScheme     string
	EnvPort       int
	PreviewDomain string
	IDE           IDEStarter
	Sessions      SessionRevoker
	Logs          RuntimeLogReader
	SandboxRenew  func(ctx context.Context, inst provider.Instance) error
	TunnelProbe   func(ctx context.Context, inst sqlc.AgentInstance) error
	RuntimeStatus func(context.Context, sqlc.AgentInstance) (runtimeagent.StatusResponse, error)
}

func NewInstanceService(s Store, rec *audit.Recorder, c clock.Clock, q *lifecycle.Queue, conn ConnectOptions) *InstanceService {
	if conn.EnvScheme == "" {
		conn.EnvScheme = "https"
	}
	return &InstanceService{store: s, audit: rec, clock: c, queue: q, conn: conn, sessionPolicy: domain.DefaultSessionRestartPolicy()}
}

type InstanceOp struct {
	Instance  InstanceView
	Operation OperationView
}

type InstancePage struct {
	Items         []InstanceView
	NextPageToken string
}

type InstanceFilter struct {
	Scope         string
	ProjectID     string
	States        []string
	OwnerID       string
	TargetID      string
	CustomImageID string
	Query         string
}

type InstanceStats struct {
	Total   int
	ByState map[string]int
}

func (s *InstanceService) Stats(ctx context.Context) (*InstanceStats, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.InstanceListAll); err != nil {
		return nil, err
	}
	var rows []sqlc.CountInstancesByStateRow
	err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		got, err := q.CountInstancesByState(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		rows = got
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("count instances in %s: %w", sc.TenantID, err)
	}
	out := &InstanceStats{ByState: make(map[string]int, len(rows))}
	for _, r := range rows {
		out.ByState[r.State] = int(r.Count)
		out.Total += int(r.Count)
	}
	return out, nil
}

type InstanceListSnapshot struct {
	Page  *InstancePage
	Gate  EnvironmentGate
	Times map[string]InstanceTimes
}

type InstanceGetSnapshot struct {
	Instance InstanceView
	Gate     EnvironmentGate
	Times    map[string]InstanceTimes
}

func (s *InstanceService) prepareListArgs(ctx context.Context, f InstanceFilter, pageSize int, pageToken string) (store.Scope, authz.Principal, int, sqlc.ListInstanceViewsPageParams, error) {
	scope, projectID := f.Scope, f.ProjectID
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return store.Scope{}, authz.Principal{}, 0, sqlc.ListInstanceViewsPageParams{}, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return store.Scope{}, authz.Principal{}, 0, sqlc.ListInstanceViewsPageParams{}, err
	}
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return store.Scope{}, authz.Principal{}, 0, sqlc.ListInstanceViewsPageParams{}, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	afterAt, afterID, err := cursorArgs(cur)
	if err != nil {
		return store.Scope{}, authz.Principal{}, 0, sqlc.ListInstanceViewsPageParams{}, err
	}
	size := pagination.PageSize(pageSize)
	arg := sqlc.ListInstanceViewsPageParams{
		TenantID: sc.TenantID, AfterCreatedAt: afterAt, AfterID: afterID,
		PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
	}
	switch scope {
	case "", "mine":
		arg.OwnerID = text(p.UserID)
	case "tenant":
		if authz.CanTenant(p, authz.InstanceListAll) != nil {
			arg.AdminUserID = text(p.UserID)
		}
	default:
		return store.Scope{}, authz.Principal{}, 0, sqlc.ListInstanceViewsPageParams{}, invalidArgument("scope", errors.New("scope must be mine or tenant"))
	}
	if projectID != "" {
		arg.ProjectID = text(projectID)
	}
	if scope == "tenant" && f.OwnerID != "" {
		arg.OwnerID = text(f.OwnerID)
	}
	for _, st := range f.States {
		if !slices.Contains(domain.AllInstanceStates, domain.InstanceState(st)) {
			return store.Scope{}, authz.Principal{}, 0, sqlc.ListInstanceViewsPageParams{}, invalidArgument("state", fmt.Errorf("unknown state %q", st))
		}
	}
	if len(f.States) > 0 {
		arg.States = f.States
	}
	arg.TargetID = optText(f.TargetID)
	arg.CustomImageID = optText(f.CustomImageID)
	arg.Q = optText(likeEscape(f.Query))
	return store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, p, size, arg, nil
}

func (s *InstanceService) listRowsInTx(ctx context.Context, q *sqlc.Queries, tenantID string, p authz.Principal, f InstanceFilter, arg sqlc.ListInstanceViewsPageParams) ([]sqlc.ListInstanceViewsPageRow, error) {
	if f.ProjectID != "" {
		if err := projectVisible(ctx, q, tenantID, f.ProjectID, p); err != nil {
			return nil, err
		}
	}
	if f.CustomImageID != "" {
		img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: tenantID, ID: f.CustomImageID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, errs.NotFound("custom image")
			}
			return nil, err
		}
		imgAccess, err := newImageAccess(ctx, q, tenantID, p)
		if err != nil {
			return nil, err
		}
		if !imgAccess.visible(img) {
			return nil, errs.NotFound("custom image")
		}
	}
	return q.ListInstanceViewsPage(ctx, arg)
}

func buildInstancePage(rows []sqlc.ListInstanceViewsPageRow, size int) (*InstancePage, []sqlc.GetInstanceViewRow) {
	page := &InstancePage{}
	if len(rows) > size {
		rows = rows[:size]
		last := rows[size-1]
		page.NextPageToken = pagination.Encode(pagination.Cursor{
			CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.ID,
		})
	}
	viewRows := make([]sqlc.GetInstanceViewRow, len(rows))
	items := make([]InstanceView, len(rows))
	for i, r := range rows {
		vr := sqlc.GetInstanceViewRow(r)
		viewRows[i] = vr
		items[i] = newInstanceViewFromRow(vr)
	}
	page.Items = items
	return page, viewRows
}

func (s *InstanceService) List(ctx context.Context, f InstanceFilter, pageSize int, pageToken string) (*InstancePage, error) {
	sc, p, size, arg, err := s.prepareListArgs(ctx, f, pageSize, pageToken)
	if err != nil {
		return nil, err
	}
	sc.ReadOnly = true
	var rows []sqlc.ListInstanceViewsPageRow
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		var err error
		rows, err = s.listRowsInTx(ctx, q, sc.TenantID, p, f, arg)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list instances in %s: %w", sc.TenantID, err)
	}
	page, _ := buildInstancePage(rows, size)
	return page, nil
}

func (s *InstanceService) ListSnapshot(ctx context.Context, f InstanceFilter, pageSize int, pageToken string) (*InstanceListSnapshot, error) {
	sc, p, size, arg, err := s.prepareListArgs(ctx, f, pageSize, pageToken)
	if err != nil {
		return nil, err
	}
	sc.ReadOnly = true
	sc.RepeatableRead = true
	var (
		page  *InstancePage
		gate  EnvironmentGate
		times map[string]InstanceTimes
	)
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		rows, err := s.listRowsInTx(ctx, q, sc.TenantID, p, f, arg)
		if err != nil {
			return fmt.Errorf("list instances in %s: %w", sc.TenantID, err)
		}
		var viewRows []sqlc.GetInstanceViewRow
		page, viewRows = buildInstancePage(rows, size)
		if len(viewRows) == 0 {
			times = map[string]InstanceTimes{}
			return nil
		}
		if gate, err = s.environmentGateInTx(ctx, q); err != nil {
			return err
		}
		var need bool
		times, need = s.sessionLifecycleTimes(viewRows)
		if !need {
			return nil
		}
		if err := s.lifecycleTimesInTx(ctx, q, sc.TenantID, viewRows, times); err != nil {
			return fmt.Errorf("lifecycle times: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &InstanceListSnapshot{Page: page, Gate: gate, Times: times}, nil
}

func instanceAccessNeedsProjectRole(p authz.Principal) bool {
	return !p.SuperAdmin && p.TenantRole != authz.TenantAdmin && p.TenantRole != ""
}

func instanceAccessValues(ctx context.Context, q *sqlc.Queries, tenantID, projectID, ownerID string, p authz.Principal) (bool, error) {
	if !instanceAccessNeedsProjectRole(p) {
		return authz.CanInstance(p, "", ownerID == p.UserID)
	}
	role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
		TenantID: tenantID, ProjectID: projectID, UserID: p.UserID,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	return authz.CanInstance(p, role, ownerID == p.UserID)
}

func instanceAccess(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, p authz.Principal) (bool, error) {
	return instanceAccessValues(ctx, q, inst.TenantID, inst.ProjectID, inst.OwnerID, p)
}

func maskNotFoundAs(err error, resource string) error {
	var denied *errs.Error
	if errors.As(err, &denied) && denied.Code == errs.CodeNotFound {
		return errs.NotFound(resource)
	}
	return err
}

func (s *InstanceService) checkInstanceAccessRead(ctx context.Context, readScope store.Scope, inst sqlc.AgentInstance, p authz.Principal) (bool, error) {
	if !instanceAccessNeedsProjectRole(p) {
		return authz.CanInstance(p, "", inst.OwnerID == p.UserID)
	}
	var admin bool
	err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		got, qerr := instanceAccess(ctx, q, inst, p)
		if qerr != nil {
			return qerr
		}
		admin = got
		return nil
	})
	if err != nil {
		return false, err
	}
	return admin, nil
}

func (s *InstanceService) Get(ctx context.Context, instanceID string) (InstanceView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return InstanceView{}, err
	}
	var out sqlc.GetInstanceViewRow
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstanceView(ctx, sqlc.GetInstanceViewParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
		}
		if _, err := instanceAccessValues(ctx, q, inst.TenantID, inst.ProjectID, inst.OwnerID, p); err != nil {
			return err
		}
		out = inst
		return nil
	})
	if err != nil {
		return InstanceView{}, fmt.Errorf("get instance %s: %w", instanceID, err)
	}
	return newInstanceViewFromRow(out), nil
}

func (s *InstanceService) GetSnapshot(ctx context.Context, instanceID string) (*InstanceGetSnapshot, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var (
		out   sqlc.GetInstanceViewRow
		gate  EnvironmentGate
		times map[string]InstanceTimes
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstanceView(ctx, sqlc.GetInstanceViewParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("get instance %s: %w", instanceID, errs.NotFound("instance"))
		}
		if err != nil {
			return fmt.Errorf("get instance %s: %w", instanceID, err)
		}
		if _, err := instanceAccessValues(ctx, q, inst.TenantID, inst.ProjectID, inst.OwnerID, p); err != nil {
			return fmt.Errorf("get instance %s: %w", instanceID, err)
		}
		out = inst
		if gate, err = s.environmentGateInTx(ctx, q); err != nil {
			return err
		}
		insts := []sqlc.GetInstanceViewRow{inst}
		var need bool
		times, need = s.sessionLifecycleTimes(insts)
		if !need {
			return nil
		}
		if err := s.lifecycleTimesInTx(ctx, q, sc.TenantID, insts, times); err != nil {
			return fmt.Errorf("lifecycle times: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &InstanceGetSnapshot{Instance: newInstanceViewFromRow(out), Gate: gate, Times: times}, nil
}

func (s *InstanceService) CancelOperation(ctx context.Context, operationID string) (OperationView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return OperationView{}, err
	}
	var out sqlc.Operation
	var cancelErr error
	for attempt := 0; attempt < 3; attempt++ {
		out = sqlc.Operation{}
		cancelErr = nil
		err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			initial, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: sc.TenantID, ID: operationID})
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("operation")
			}
			if err != nil {
				return err
			}
			inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: sc.TenantID, ID: initial.InstanceID})
			if errors.Is(err, pgx.ErrNoRows) {
				if inst, err = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: sc.TenantID, ID: initial.InstanceID}); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
			if _, err := instanceAccess(ctx, q, inst, p); err != nil {
				var denied *errs.Error
				if errors.As(err, &denied) && denied.Code == errs.CodeNotFound {
					return errs.NotFound("operation")
				}
				return err
			}
			op, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: sc.TenantID, ID: operationID})
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("operation")
			}
			if err != nil {
				return err
			}
			repeated := op.CancelRequestedAt.Valid
			switch {
			case repeated:
				out = op
			case !lifecycle.Cancellable(op):
				cancelErr = errs.New(errs.CodeInvalidState, "the operation is not waiting for capacity").WithDetails(map[string]any{
					"status": op.Status, "type": op.Type,
				})
				return s.audit.Record(ctx, q, audit.Entry{
					Action: "cancelOperation", ResourceType: "operation", ResourceID: op.ID, Result: audit.ResultFailure,
					Params: map[string]any{"code": errs.CodeInvalidState, "instance_id": inst.ID, "type": op.Type, "status": op.Status},
				})
			default:
				if out, err = q.RequestOperationCancel(ctx, sqlc.RequestOperationCancelParams{TenantID: sc.TenantID, ID: op.ID}); err != nil {
					return err
				}
			}
			return s.audit.Record(ctx, q, audit.Entry{
				Action: "cancelOperation", ResourceType: "operation", ResourceID: op.ID,
				Params: map[string]any{"instance_id": inst.ID, "type": op.Type, "waiting_reason": op.WaitingReason, "repeated": repeated},
			})
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "40P01" && attempt < 2 {
			select {
			case <-ctx.Done():
				return OperationView{}, fmt.Errorf("cancel operation %s: %w", operationID, ctx.Err())
			case <-time.After(time.Duration(attempt+1) * 15 * time.Millisecond):
			}
			continue
		}
		break
	}
	if err != nil {
		return OperationView{}, fmt.Errorf("cancel operation %s: %w", operationID, err)
	}
	if cancelErr != nil {
		return OperationView{}, cancelErr
	}
	return newOperationView(out), nil
}

func (s *InstanceService) GetOperation(ctx context.Context, operationID string) (OperationView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return OperationView{}, err
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	var out sqlc.Operation
	err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		op, qerr := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: sc.TenantID, ID: operationID})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return errs.NotFound("operation")
		}
		if qerr != nil {
			return qerr
		}
		out = op
		return nil
	})
	if err != nil {
		return OperationView{}, fmt.Errorf("get operation %s: %w", operationID, err)
	}
	var inst sqlc.AgentInstance
	err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		foundInst, qerr := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: sc.TenantID, ID: out.InstanceID})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return errs.NotFound("operation")
		}
		if qerr != nil {
			return qerr
		}
		inst = foundInst
		return nil
	})
	if err != nil {
		return OperationView{}, fmt.Errorf("get operation %s: %w", operationID, err)
	}
	if _, err := s.checkInstanceAccessRead(ctx, readScope, inst, p); err != nil {
		return OperationView{}, fmt.Errorf("get operation %s: %w", operationID, maskNotFoundAs(err, "operation"))
	}
	view := newOperationView(out)
	view.InstanceName = inst.Name
	view.InstancePurged = inst.State == string(domain.StatePurged)
	return view, nil
}

type CreateInstanceInput struct {
	Name                string
	ProjectID           string
	InstanceClass       string
	TargetID            string
	IdempotencyKey      string
	SecretIDs           []string
	OwnerID             string
	CustomImageID       string
	UseStandardImage    bool
	AgentVersions       map[string]string
	AllowTargetFallback bool
	customImage         *instanceCustomImage
	skipQuota           bool
	ephemeralLease      *ephemeralLeaseSpec
	forkSnapshotID      string
}

type ephemeralLeaseSpec struct {
	ownerKind   string
	ownerRefID  string
	maxLifetime time.Duration
}

type instanceCustomImage struct {
	ImageRef, CustomImageID, BuildID string
}

func (s *InstanceService) Create(ctx context.Context, in CreateInstanceInput) (*InstanceOp, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	name, err := domain.NormalizeName(in.Name)
	if err != nil {
		return nil, invalidArgument("name", err)
	}
	if err := validIdempotencyKey(in.IdempotencyKey); err != nil {
		return nil, err
	}
	if in.UseStandardImage && in.CustomImageID != "" {
		return nil, invalidArgument("use_standard_image", errors.New("cannot be combined with custom_image_id"))
	}
	ownerID := p.UserID
	switch {
	case ids.IsServiceAccount(p.UserID):
		if in.OwnerID == "" {
			return nil, invalidArgument("owner_id", errors.New("owner_id is required when a service account creates an instance"))
		}
		ownerID = in.OwnerID
	case in.OwnerID != "" && in.OwnerID != p.UserID:
		return nil, errs.New(errs.CodePermissionDenied, "instances can only be created for yourself").
			WithDetails(map[string]any{"field": "owner_id"})
	}
	fingerprint := createInstanceFingerprint(name, in, ownerID)
	var out *InstanceOp
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		return s.createInTx(ctx, q, tx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, p, in, ownerID, "", lifecycle.Actor{UserID: p.UserID}, name, fingerprint, &out)
	})
	if err != nil {
		return nil, fmt.Errorf("create instance: %w", instanceErr(err))
	}
	return out, nil
}

func createInstanceFingerprint(name string, in CreateInstanceInput, ownerID string) string {
	return idempotencyFingerprint(struct {
		Name, ProjectID, InstanceClass, TargetID, OwnerID string
		SecretIDs                                         []string
		CustomImageID                                     string            `json:",omitempty"`
		UseStandardImage                                  bool              `json:",omitempty"`
		AgentVersions                                     map[string]string `json:",omitempty"`
		AllowTargetFallback                               bool              `json:",omitempty"`
	}{name, in.ProjectID, in.InstanceClass, in.TargetID, ownerID, in.SecretIDs, in.CustomImageID, in.UseStandardImage, in.AgentVersions, in.AllowTargetFallback})
}

func checkInstanceOwner(ctx context.Context, q *sqlc.Queries, project sqlc.Project, ownerID string) error {
	notMember := invalidArgument("owner_id", errors.New("owner_id must be an active member who can create instances in this project"))
	if ids.IsServiceAccount(ownerID) {
		return notMember
	}
	m, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: project.TenantID, UserID: ownerID})
	if errors.Is(err, pgx.ErrNoRows) {
		return notMember
	}
	if err != nil {
		return err
	}
	u, err := q.GetUser(ctx, ownerID)
	if err != nil {
		return err
	}
	if m.Status != "active" || u.Status != "active" {
		return notMember
	}
	role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: project.TenantID, ProjectID: project.ID, UserID: ownerID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if authz.CanProject(authz.Principal{UserID: ownerID, TenantRole: m.Role}, role, authz.ProjectCreateInstance) != nil {
		return notMember
	}
	return nil
}

type ActionOptions struct {
	Force          bool
	IdempotencyKey string
}

func NormalizeAction(action domain.InstanceAction, opts ActionOptions) domain.InstanceAction {
	if action == domain.ActionDelete && opts.Force {
		return domain.ActionForceDelete
	}
	return action
}

var auditActions = map[domain.InstanceAction]string{
	domain.ActionStart: "startInstance", domain.ActionStop: "stopInstance", domain.ActionDelete: "deleteInstance",
	domain.ActionForceDelete: "deleteInstance", domain.ActionUndelete: "undeleteInstance", domain.ActionRetry: "retryInstance",
	domain.ActionHibernate: "hibernateInstance", domain.ActionWake: "wakeInstance", domain.ActionRestart: "restartInstance",
}

func (s *InstanceService) Act(ctx context.Context, instanceID string, action domain.InstanceAction, opts ActionOptions) (*InstanceOp, error) {
	action = NormalizeAction(action, opts)
	if _, ok := auditActions[action]; !ok {
		return nil, fmt.Errorf("unsupported instance action %q", action)
	}
	if err := validIdempotencyKey(opts.IdempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	actor := lifecycle.Actor{UserID: p.UserID}
	fingerprint := idempotencyFingerprint(struct {
		InstanceID string
		Action     domain.InstanceAction
	}{instanceID, action})
	var out *InstanceOp
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if out, err = s.replay(ctx, q, sc.TenantID, p.UserID, opts.IdempotencyKey, fingerprint); out != nil || err != nil {
			if err != nil {
				return err
			}
			return s.auditReplay(ctx, q, auditActions[action], out)
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
		}
		admin, err := instanceAccess(ctx, q, inst, p)
		if err != nil {
			return err
		}
		if err := domain.CheckAction(domain.InstanceState(inst.State), action, admin); err != nil {
			return stateErr(err, inst.State)
		}
		var op sqlc.Operation
		switch action {
		case domain.ActionStart, domain.ActionRetry, domain.ActionWake:
			opType, to := lifecycle.OpStart, domain.StateStarting
			switch action {
			case domain.ActionRetry:
				opType, to = lifecycle.OpRetry, domain.StatePending
			case domain.ActionWake:
				opType, to = lifecycle.OpWake, domain.StateWaking
			}
			if op, inst, err = s.beginRunning(ctx, q, tx, inst, opType, to, actor, opts.IdempotencyKey); err != nil {
				return err
			}
		case domain.ActionHibernate:
			if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{
				TenantID: inst.TenantID, ID: inst.ID, DesiredState: string(domain.StateHibernated),
			}); err != nil {
				return err
			}
			if op, inst, err = lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpHibernate, domain.StateHibernating, actor, opts.IdempotencyKey); err != nil {
				return err
			}
		case domain.ActionRestart:
			rebuilt := false
			if op, inst, rebuilt, err = s.restartAsRebuild(ctx, q, tx, inst, actor, opts.IdempotencyKey); err != nil {
				return err
			}
			if !rebuilt {
				if op, inst, err = lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRestart, domain.StateRestarting, actor, opts.IdempotencyKey); err != nil {
					return err
				}
			}
		case domain.ActionStop:
			if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{TenantID: inst.TenantID, ID: inst.ID, DesiredState: "stopped"}); err != nil {
				return err
			}
			if op, inst, err = lifecycle.BeginStop(ctx, q, tx, s.queue, inst, actor, opts.IdempotencyKey); err != nil {
				return err
			}
		case domain.ActionDelete, domain.ActionForceDelete:
			if op, inst, err = s.delete(ctx, q, tx, inst, action == domain.ActionForceDelete, actor, opts.IdempotencyKey); err != nil {
				return err
			}
		case domain.ActionUndelete:
			if activeOp, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID}); err == nil {
				return errs.New(errs.CodeOperationPending, "cannot undelete instance while another operation is in progress").
					WithDetails(map[string]any{"state": inst.State, "operation_id": activeOp.ID, "operation_type": activeOp.Type})
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if !inst.DeleteAfter.Valid || !inst.DeleteAfter.Time.After(s.clock.Now()) {
				if _, rerr := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: inst.TenantID, InstanceID: inst.ID}); rerr != nil {
					if !errors.Is(rerr, pgx.ErrNoRows) {
						return rerr
					}
					return errs.New(errs.CodeConflict, "instance deletion grace period has expired or force deletion is in progress").
						WithDetails(map[string]any{"state": inst.State})
				}
			}
			if err := q.SetInstanceDeleteAfter(ctx, sqlc.SetInstanceDeleteAfterParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
				return err
			}
			if op, inst, err = lifecycle.Complete(ctx, q, inst, lifecycle.OpUndelete, domain.StateStopped, actor, opts.IdempotencyKey); err != nil {
				return err
			}
			inst.DeleteAfter = pgtype.Timestamptz{}
		}
		if err := s.bindIdempotency(ctx, q, op, fingerprint); err != nil {
			return err
		}
		out = &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: auditActions[action], ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"operation_id": op.ID, "force": action == domain.ActionForceDelete, "purge": op.Type == lifecycle.OpPurge},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("%s instance %s: %w", action, instanceID, instanceErr(err))
	}
	return out, nil
}

func (s *InstanceService) beginRunning(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, inst sqlc.AgentInstance, opType string,
	to domain.InstanceState, actor lifecycle.Actor, idempotencyKey string,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	var project sqlc.Project
	steps := make([]func(bq *sqlc.Queries) error, 0, 3)
	steps = append(steps, func(bq *sqlc.Queries) error {
		p, err := bq.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
		if err != nil {
			return err
		}
		if err := projectActive(p); err != nil {
			return err
		}
		project = p
		return nil
	})
	if inst.NodeID.Valid {
		steps = append(steps, func(bq *sqlc.Queries) error {
			return nodeNotDraining(ctx, bq, inst)
		})
	}
	if inst.TargetID.Valid {
		steps = append(steps, func(bq *sqlc.Queries) error {
			return poolTargetGranted(ctx, bq, inst)
		})
	}
	if err := store.Batch(ctx, tx, q, steps...); err != nil {
		return sqlc.Operation{}, inst, err
	}
	class := domain.InstanceClass{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes}
	if err := s.checkQuota(ctx, tx, q, project, inst.OwnerID, class, false); err != nil {
		return sqlc.Operation{}, inst, err
	}
	if opType == lifecycle.OpStart || opType == lifecycle.OpWake {
		if op, cur, ok, err := s.beginAutoRebuild(ctx, q, tx, inst, project, actor, idempotencyKey, true); err != nil || ok {
			return op, cur, err
		}
	}
	if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{TenantID: inst.TenantID, ID: inst.ID, DesiredState: "running"}); err != nil {
		return sqlc.Operation{}, inst, err
	}
	return lifecycle.Begin(ctx, q, tx, s.queue, inst, opType, to, actor, idempotencyKey)
}

func (s *InstanceService) KeepAwake(ctx context.Context, instanceID string, d time.Duration, idempotencyKey string) (*InstanceOp, error) {
	if d < 0 || d > domain.MaxKeepAwake {
		return nil, invalidArgument("hours", fmt.Errorf("hours must be between 0 and %d", int(domain.MaxKeepAwake.Hours())))
	}
	if err := validIdempotencyKey(idempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	actor := lifecycle.Actor{UserID: p.UserID}
	fingerprint := idempotencyFingerprint(struct {
		InstanceID string
		Duration   time.Duration
	}{instanceID, d})
	var out *InstanceOp
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if out, err = s.replay(ctx, q, sc.TenantID, p.UserID, idempotencyKey, fingerprint); out != nil || err != nil {
			if err != nil {
				return err
			}
			return s.auditReplay(ctx, q, "keepInstanceAwake", out)
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
		}
		admin, err := instanceAccess(ctx, q, inst, p)
		if err != nil {
			return err
		}
		if err := domain.CheckAction(domain.InstanceState(inst.State), domain.ActionKeepAwake, admin); err != nil {
			return stateErr(err, inst.State)
		}
		policy, err := instanceLifecycle(ctx, q, inst)
		if err != nil {
			return err
		}
		if d > time.Duration(policy.KeepAwakeMaxHours)*time.Hour {
			return errs.New(errs.CodeInvalidArgument, fmt.Sprintf("hours must not exceed %d (lifecycle policy)", policy.KeepAwakeMaxHours)).
				WithDetails(map[string]any{"field": "hours", "max": policy.KeepAwakeMaxHours})
		}
		var until pgtype.Timestamptz
		if d > 0 {
			until = ts(s.clock.Now().Add(d))
		}
		var op sqlc.Operation
		if d > 0 && inst.State == string(domain.StateHibernated) {
			if op, inst, err = s.beginRunning(ctx, q, tx, inst, lifecycle.OpWake, domain.StateWaking, actor, idempotencyKey); err != nil {
				return err
			}
		} else if op, err = lifecycle.Note(ctx, q, inst, lifecycle.OpKeepAwake, actor, idempotencyKey); err != nil {
			return err
		}
		if inst, err = q.SetInstanceKeepAwake(ctx, sqlc.SetInstanceKeepAwakeParams{TenantID: inst.TenantID, ID: inst.ID, KeepAwakeUntil: until}); err != nil {
			return err
		}
		if err := s.bindIdempotency(ctx, q, op, fingerprint); err != nil {
			return err
		}
		out = &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}
		params := map[string]any{"operation_id": op.ID, "hours": int(d.Hours())}
		return s.audit.Record(ctx, q, audit.Entry{Action: "keepInstanceAwake", ResourceType: "instance", ResourceID: inst.ID, Params: params})
	})
	if err != nil {
		return nil, fmt.Errorf("keep instance %s awake: %w", instanceID, instanceErr(err))
	}
	return out, nil
}

func (s *InstanceService) SetPinned(ctx context.Context, instanceID string, pinned bool) (InstanceView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return InstanceView{}, err
	}
	action, auditAction := domain.ActionPin, "pinInstance"
	if !pinned {
		action, auditAction = domain.ActionUnpin, "unpinInstance"
	}
	var out sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
		}
		admin, err := instanceAccess(ctx, q, inst, p)
		if err != nil {
			return err
		}
		if err := domain.CheckAction(domain.InstanceState(inst.State), action, admin); err != nil {
			return stateErr(err, inst.State)
		}
		if !admin {
			policy, err := instanceLifecycle(ctx, q, inst)
			if err != nil {
				return err
			}
			if !policy.MemberPinAllowed {
				return errs.New(errs.CodePermissionDenied, "the lifecycle policy does not allow members to pin instances").
					WithDetails(map[string]any{"action": string(action)})
			}
		}
		if out, err = q.SetInstancePinned(ctx, sqlc.SetInstancePinnedParams{TenantID: inst.TenantID, ID: inst.ID, Pinned: pinned}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: auditAction, ResourceType: "instance", ResourceID: inst.ID})
	})
	if err != nil {
		return InstanceView{}, fmt.Errorf("%s instance %s: %w", action, instanceID, instanceErr(err))
	}
	return newInstanceView(out), nil
}

func (s *InstanceService) Rename(ctx context.Context, instanceID, name string) (InstanceView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return InstanceView{}, err
	}
	name, err = domain.NormalizeName(name)
	if err != nil {
		return InstanceView{}, invalidArgument("name", err)
	}
	var out sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		switch domain.InstanceState(inst.State) {
		case domain.StateDeleting, domain.StateReclaiming, domain.StateArchived, domain.StatePurged:
			return stateErr(domain.ErrInvalidState, inst.State)
		}
		if inst.Name == name {
			out = inst
			return s.audit.Record(ctx, q, audit.Entry{
				Action: "updateInstance", ResourceType: "instance", ResourceID: inst.ID,
				Params: map[string]any{"name": name, "noop": true},
			})
		}
		out, err = q.RenameInstance(ctx, sqlc.RenameInstanceParams{TenantID: inst.TenantID, ID: inst.ID, Name: name})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an instance with this name already exists").
				WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"name": name},
		})
	})
	if err != nil {
		return InstanceView{}, fmt.Errorf("rename instance %s: %w", instanceID, instanceErr(err))
	}
	return newInstanceView(out), nil
}

const recoveryProtectionGraceHours = 24

func (s *InstanceService) delete(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, inst sqlc.AgentInstance, force bool,
	actor lifecycle.Actor, key string,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	if inst.State == string(domain.StateArchived) {
		return lifecycle.Complete(ctx, q, inst, lifecycle.OpPurge, domain.StatePurged, actor, key)
	}
	now := s.clock.Now().UTC()
	var graceHours int64
	if !force && inst.State != string(domain.StateDeletePending) {
		policy, err := instanceLifecycle(ctx, q, inst)
		if err != nil {
			return sqlc.Operation{}, inst, err
		}
		graceHours = policy.DeletionGraceHours
	}
	immediate := force || inst.State == string(domain.StateDeletePending) || graceHours <= 0
	if immediate {
		if _, rerr := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: inst.TenantID, InstanceID: inst.ID}); rerr == nil {
			if inst.State == string(domain.StateDeletePending) {
				return sqlc.Operation{}, inst, fmt.Errorf("complete the unfinished recovery with rebuild before purge: %w", domain.ErrInvalidState)
			}
			immediate = false
			graceHours = max(graceHours, recoveryProtectionGraceHours)
		} else if !errors.Is(rerr, pgx.ErrNoRows) {
			return sqlc.Operation{}, inst, rerr
		}
	}
	if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{
		TenantID: inst.TenantID, ID: inst.ID, DesiredState: "stopped",
	}); err != nil {
		return sqlc.Operation{}, inst, err
	}
	inst.DesiredState = "stopped"
	if err := q.MarkInstanceSessionRevokePending(ctx, sqlc.MarkInstanceSessionRevokePendingParams{
		TenantID: inst.TenantID, ID: inst.ID,
	}); err != nil {
		return sqlc.Operation{}, inst, err
	}
	inst.SessionRevokeVersion++
	if immediate {
		if err := q.SetInstanceDeleteAfter(ctx, sqlc.SetInstanceDeleteAfterParams{
			TenantID: inst.TenantID, ID: inst.ID, DeleteAfter: ts(now),
		}); err != nil {
			return sqlc.Operation{}, inst, err
		}
		inst.DeleteAfter = ts(now)
		return lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpPurge, domain.StateDeleting, actor, key)
	}
	deleteAfter := now.Add(time.Duration(graceHours) * time.Hour)
	if err := q.SetInstanceDeleteAfter(ctx, sqlc.SetInstanceDeleteAfterParams{
		TenantID: inst.TenantID, ID: inst.ID, DeleteAfter: ts(deleteAfter),
	}); err != nil {
		return sqlc.Operation{}, inst, err
	}
	var (
		op  sqlc.Operation
		err error
	)
	if inst.State == string(domain.StateStopped) {
		op, inst, err = lifecycle.Complete(ctx, q, inst, lifecycle.OpDelete, domain.StateDeletePending, actor, key)
	} else {
		op, inst, err = lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpDelete, domain.StateDeletePending, actor, key)
	}
	if err != nil {
		return op, inst, err
	}
	inst.DeleteAfter = ts(deleteAfter)
	return op, inst, s.queue.SchedulePurge(ctx, tx, inst.TenantID, inst.ID, deleteAfter)
}

func (s *InstanceService) deleteImmediateEphemeralsBatch(
	ctx context.Context,
	tx pgx.Tx,
	tenantID string,
	targets []ephemeralLockRow,
) (int, bool, error) {
	if len(targets) == 0 {
		return 0, false, nil
	}
	var now time.Time
	if s.clock != nil {
		now = s.clock.Now().UTC()
	} else {
		now = time.Now().UTC()
	}
	n := len(targets)
	opIDs := make([]string, n)
	projectIDs := make([]string, n)
	instanceIDs := make([]string, n)
	for i, target := range targets {
		opIDs[i] = ids.New(ids.Operation)
		projectIDs[i] = target.projectID
		instanceIDs[i] = target.id
	}

	rows, err := tx.Query(ctx, `
INSERT INTO operations (
	id, tenant_id, project_id, instance_id, type, status, phase,
	actor_type, requested_by, idempotency_key, started_at, finished_at,
	target_id, worker_version, created_at, phase_started_at, updated_at
)
SELECT u.id, $1, u.project_id, u.instance_id, $2, $3, '',
       'system', NULL, NULL, NULL, NULL,
       NULL, 2, statement_timestamp(), statement_timestamp(), statement_timestamp()
FROM unnest($4::text[], $5::text[], $6::text[])
     AS u(id, project_id, instance_id)
ON CONFLICT (instance_id) WHERE status IN ('pending', 'running') DO NOTHING
RETURNING id, instance_id`,
		tenantID, lifecycle.OpPurge, lifecycle.OpStatusPending,
		opIDs, projectIDs, instanceIDs,
	)
	if err != nil {
		return 0, false, err
	}
	insertedInst := make(map[string]struct{}, n)
	insertedOpIDs := make([]string, 0, n)
	for rows.Next() {
		var opID, instID string
		if scanErr := rows.Scan(&opID, &instID); scanErr != nil {
			rows.Close()
			return 0, false, scanErr
		}
		insertedInst[instID] = struct{}{}
		insertedOpIDs = append(insertedOpIDs, opID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, false, err
	}
	rows.Close()

	transitioned := make([]bool, n)
	for i, instID := range instanceIDs {
		_, transitioned[i] = insertedInst[instID]
	}
	tag, err := tx.Exec(ctx, `
UPDATE agent_instances AS a
SET desired_state = 'stopped',
    session_revoke_version = a.session_revoke_version + 1,
    delete_after = $2,
    state = CASE WHEN u.transitioned THEN 'deleting' ELSE a.state END,
    status_reason = CASE WHEN u.transitioned THEN '' ELSE a.status_reason END,
    status_message = CASE WHEN u.transitioned THEN '' ELSE a.status_message END,
    state_changed_at = CASE WHEN u.transitioned THEN now() ELSE a.state_changed_at END,
    updated_at = now()
FROM unnest($3::text[], $4::boolean[]) AS u(id, transitioned)
WHERE a.tenant_id = $1 AND a.id = u.id AND a.state <> 'purged'`,
		tenantID, ts(now), instanceIDs, transitioned,
	)
	if err != nil {
		return 0, false, err
	}
	mutated := tag.RowsAffected() > 0

	if len(insertedOpIDs) > 0 {
		if err := s.queue.EnqueueOperationsTx(ctx, tx, tenantID, insertedOpIDs); err != nil {
			return 0, false, err
		}
	}
	return len(insertedOpIDs), mutated, nil
}

func (s *InstanceService) replay(ctx context.Context, q *sqlc.Queries, tenantID, userID, key, fingerprint string) (*InstanceOp, error) {
	if key == "" {
		return nil, nil
	}
	if err := q.LockInstanceIdempotencyKey(ctx, sqlc.LockInstanceIdempotencyKeyParams{
		TenantID: tenantID, UserID: userID, IdempotencyKey: key,
	}); err != nil {
		return nil, err
	}
	op, err := q.GetOperationByIdempotencyKey(ctx, sqlc.GetOperationByIdempotencyKeyParams{
		TenantID: tenantID, RequestedBy: text(userID), IdempotencyKey: text(key),
		Since: ts(s.clock.Now().Add(-idempotencyWindow)),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if op.IdempotencyFingerprint != fingerprint {
		return nil, errs.New(errs.CodeConflict, "Idempotency-Key was already used for a different request").
			WithDetails(map[string]any{"field": "Idempotency-Key"})
	}
	inst, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: tenantID, ID: op.InstanceID})
	if err != nil {
		return nil, err
	}
	return &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}, nil
}

func (s *InstanceService) bindIdempotency(ctx context.Context, q *sqlc.Queries, op sqlc.Operation, fingerprint string) error {
	if !op.IdempotencyKey.Valid {
		return nil
	}
	return q.SetOperationIdempotencyFingerprint(ctx, sqlc.SetOperationIdempotencyFingerprintParams{
		Fingerprint: fingerprint, TenantID: op.TenantID, ID: op.ID,
	})
}

func idempotencyFingerprint(v any) string {
	raw, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (s *InstanceService) auditReplay(ctx context.Context, q *sqlc.Queries, action string, out *InstanceOp) error {
	return s.audit.Record(ctx, q, audit.Entry{
		Action: action, ResourceType: "instance", ResourceID: out.Instance.ID,
		Params: map[string]any{"operation_id": out.Operation.ID, "idempotent_replay": true},
	})
}

func (s *InstanceService) checkQuota(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, project sqlc.Project, ownerID string,
	class domain.InstanceClass, creating bool,
) error {
	if err := q.LockTenantInstances(ctx, project.TenantID); err != nil {
		return err
	}
	var (
		tenantView    *TenantView
		tenantLoaded  bool
		projectLimits domain.Limits
		memberLimits  domain.Limits
		instRow       sqlc.InstanceUsageRow
		snapRow       sqlc.SnapshotUsageRow
	)
	if err := store.Batch(ctx, tx, q,
		func(bq *sqlc.Queries) error {
			row, err := bq.GetTenantWithPlan(ctx, project.TenantID)
			if err != nil {
				return fmt.Errorf("load tenant %s: %w", project.TenantID, err)
			}
			view, err := newTenantView(row.Tenant, row.Plan)
			if err != nil {
				return err
			}
			tenantView = view
			tenantLoaded = true
			return nil
		},
		func(bq *sqlc.Queries) error {
			p, err := bq.GetProject(ctx, sqlc.GetProjectParams{TenantID: project.TenantID, ID: project.ID})
			if err != nil {
				return notFoundOr(err, "project")
			}
			limits, err := domain.ParseLimits(p.QuotaOverrides)
			if err != nil {
				return fmt.Errorf("project %s quota: %w", p.ID, err)
			}
			projectLimits = limits
			return nil
		},
		func(bq *sqlc.Queries) error {
			var defaults domain.Limits
			if tenantLoaded {
				var err error
				defaults, err = domain.ParseLimits(tenantView.row.MemberQuotaDefaults)
				if err != nil {
					return fmt.Errorf("tenant %s member defaults: %w", tenantView.ID, err)
				}
			}
			raw, err := bq.GetMembershipQuota(ctx, sqlc.GetMembershipQuotaParams{TenantID: project.TenantID, UserID: ownerID})
			if err != nil {
				if !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				raw = nil
			}
			own, err := domain.ParseLimits(raw)
			if err != nil {
				return fmt.Errorf("member %s quota: %w", ownerID, err)
			}
			if tenantLoaded {
				memberLimits = domain.EffectiveMemberLimits(tenantView.Quotas, defaults, own)
			}
			return nil
		},
		func(bq *sqlc.Queries) error {
			row, err := bq.InstanceUsage(ctx, sqlc.InstanceUsageParams{
				TenantID: project.TenantID, ProjectID: project.ID, OwnerID: ownerID,
				CountedStates: QuotaCountedStates(), RunningStates: domain.RunningStates(),
			})
			if err != nil {
				return err
			}
			instRow = row
			return nil
		},
		func(bq *sqlc.Queries) error {
			row, err := bq.SnapshotUsage(ctx, sqlc.SnapshotUsageParams{
				TenantID: project.TenantID, ProjectID: project.ID, OwnerID: ownerID,
			})
			if err != nil {
				return err
			}
			snapRow = row
			return nil
		},
	); err != nil {
		return err
	}
	u := domain.InstanceUsage{
		Tenant: domain.ScopeUsage{
			Instances: instRow.TenantInstances, Running: instRow.TenantRunning, CPUMillis: instRow.TenantCpuMillis,
			MemoryBytes: instRow.TenantMemoryBytes, DiskBytes: instRow.TenantDiskBytes + snapRow.TenantBytes,
		},
		Project: domain.ScopeUsage{
			Instances: instRow.ProjectInstances, Running: instRow.ProjectRunning, CPUMillis: instRow.ProjectCpuMillis,
			MemoryBytes: instRow.ProjectMemoryBytes, DiskBytes: instRow.ProjectDiskBytes + snapRow.ProjectBytes,
		},
		Member: domain.ScopeUsage{
			Instances: instRow.MemberInstances, Running: instRow.MemberRunning, CPUMillis: instRow.MemberCpuMillis,
			MemoryBytes: instRow.MemberMemoryBytes, DiskBytes: instRow.MemberDiskBytes + snapRow.MemberBytes,
		},
	}
	err := domain.CheckInstanceQuota(tenantView.Quotas.TenantLimits(), projectLimits, memberLimits, u, class, creating)
	var qe *domain.QuotaExceededError
	if errors.As(err, &qe) {
		return errs.New(errs.CodeQuotaExceeded, qe.Error()).
			WithDetails(map[string]any{"scope": qe.Scope, "quota": qe.Quota, "limit": qe.Limit})
	}
	return err
}

func projectActive(p sqlc.Project) error {
	if p.Status != domain.ProjectActive {
		return errs.New(errs.CodeInvalidState, "the project is archived").WithDetails(map[string]any{"project_status": p.Status})
	}
	return nil
}

func nodeNotDraining(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) error {
	if !inst.NodeID.Valid {
		return nil
	}
	draining, err := q.IsNodeDraining(ctx, sqlc.IsNodeDrainingParams{TenantID: inst.TenantID, ID: inst.NodeID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check node %s: %w", inst.NodeID.String, err)
	}
	if draining {
		return errs.New(errs.CodeInvalidState, "the node holding this instance is draining").
			WithDetails(map[string]any{"state": inst.State, "node_id": inst.NodeID.String, "node_status": "draining"})
	}
	return nil
}

func poolTargetGranted(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) error {
	if !inst.TargetID.Valid {
		return nil
	}
	revoked, err := q.InstancePoolGrantRevoked(ctx, sqlc.InstancePoolGrantRevokedParams{
		TenantID: inst.TenantID, InstanceID: inst.ID,
	})
	if err != nil {
		return fmt.Errorf("check pool grant of %s: %w", inst.ID, err)
	}
	if revoked {
		return errs.New(errs.CodeInvalidState, "the platform pool target holding this instance is no longer granted to this tenant; rebuild the instance to move it").
			WithDetails(map[string]any{"state": inst.State, "target_id": inst.TargetID.String, "reason": lifecycle.ReasonPoolGrantRevoked})
	}
	return nil
}

func validIdempotencyKey(key string) error {
	if len(key) > 128 {
		return invalidArgument("Idempotency-Key", errors.New("at most 128 characters"))
	}
	return nil
}

func stateErr(err error, state string) error {
	details := map[string]any{"state": state}
	switch {
	case errors.Is(err, domain.ErrOperationInProgress):
		return errs.New(errs.CodeOperationPending, "another operation is in progress").WithDetails(details)
	case errors.Is(err, domain.ErrAdminOnly):
		return errs.New(errs.CodePermissionDenied, "only administrators may do this in the current state").WithDetails(details)
	}
	return errs.New(errs.CodeInvalidState, "the operation is not allowed in the current state").WithDetails(details)
}

func instanceErr(err error) error {
	switch {
	case errors.Is(err, domain.ErrOperationInProgress):
		return errs.Wrap(errs.CodeOperationPending, "another operation is in progress", err)
	case errors.Is(err, domain.ErrInvalidState):
		return errs.Wrap(errs.CodeInvalidState, "the operation is not allowed in the current state", err)
	}
	return err
}

type InstanceTimes struct {
	Hibernate           *time.Time
	Reclaim             *time.Time
	SessionDeadline     *time.Time
	PlannedRestart      *time.Time
	ForcedRestart       *time.Time
	SandboxWake         string
	SandboxUpgradeApply string
	SandboxUpgrade      *SandboxUpgradeView
	WakeEstimateSeconds *int
}

const wakeEstimateMinSamples = 3

func wakeEstimate(samplesUs []int64) *int {
	valid := make([]int64, 0, len(samplesUs))
	for _, v := range samplesUs {
		if v >= 0 {
			valid = append(valid, v)
		}
	}
	if len(valid) < wakeEstimateMinSamples {
		return nil
	}
	slices.Sort(valid)
	n := len(valid)
	const us = 1_000_000
	var sec int
	if n%2 == 1 {
		sec = int((valid[n/2] + us - 1) / us)
	} else {
		sec = int((valid[n/2-1] + valid[n/2] + 2*us - 1) / (2 * us))
	}
	sec = max(0, sec)
	return &sec
}

type wakeGroupKey struct{ targetID, kind string }

func lifecycleRelevant(inst sqlc.GetInstanceViewRow) bool {
	switch domain.InstanceState(inst.State) {
	case domain.StateRunning:
		return true
	case domain.StateHibernated, domain.StateStopped:
		return !inst.Pinned
	}
	return false
}

func (s *InstanceService) instancePlacedForCaps(inst sqlc.GetInstanceViewRow) bool {
	return s.sandboxCaps != nil && inst.TargetID.Valid && domain.InstanceState(inst.State) != domain.StatePurged
}

func wakeEstimable(inst sqlc.GetInstanceViewRow) bool {
	st := domain.InstanceState(inst.State)
	return inst.TargetID.Valid && (st == domain.StateHibernated || st == domain.StateWaking)
}

func (s *InstanceService) sessionLifecycleTimes(insts []sqlc.GetInstanceViewRow) (map[string]InstanceTimes, bool) {
	out := map[string]InstanceTimes{}
	need := false
	for _, inst := range insts {
		if d, p, f := sessionTimesValues(inst.ID, inst.State, inst.StateChangedAt, inst.SessionDeadline, inst.SessionCheckedAt, s.sessionPolicy); d != nil {
			out[inst.ID] = InstanceTimes{SessionDeadline: d, PlannedRestart: p, ForcedRestart: f}
		}
		need = need || lifecycleRelevant(inst) || s.instancePlacedForCaps(inst) || wakeEstimable(inst)
	}
	return out, need
}

func (s *InstanceService) LifecycleTimes(ctx context.Context, views []InstanceView) (map[string]InstanceTimes, error) {
	insts := make([]sqlc.GetInstanceViewRow, 0, len(views))
	for _, v := range views {
		insts = append(insts, v.row)
	}
	out, need := s.sessionLifecycleTimes(insts)
	if !need {
		return out, nil
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		return s.lifecycleTimesInTx(ctx, q, sc.TenantID, insts, out)
	})
	if err != nil {
		return nil, fmt.Errorf("lifecycle times: %w", err)
	}
	return out, nil
}

func (s *InstanceService) lifecycleTimesInTx(ctx context.Context, q *sqlc.Queries, tenantID string, insts []sqlc.GetInstanceViewRow, out map[string]InstanceTimes) error {
	wakes := map[string]string{}
	wakeKinds := map[string]string{}
	if s.sandboxCapsBatch != nil && len(insts) > 1 {
		placedTargets := make([]string, 0, len(insts))
		seenTarget := map[string]struct{}{}
		for _, inst := range insts {
			if !s.instancePlacedForCaps(inst) {
				continue
			}
			tid := inst.TargetID.String
			if _, ok := seenTarget[tid]; ok {
				continue
			}
			seenTarget[tid] = struct{}{}
			placedTargets = append(placedTargets, tid)
		}
		if len(placedTargets) > 1 {
			capsByTarget, err := s.sandboxCapsBatch(ctx, q, tenantID, placedTargets)
			if err != nil {
				return err
			}
			for _, tid := range placedTargets {
				if caps, ok := capsByTarget[tid]; ok {
					wakes[tid] = domain.SandboxWake(caps)
					wakeKinds[tid] = domain.WakeKind(caps)
				} else {
					wakes[tid] = ""
					wakeKinds[tid] = ""
				}
			}
		}
	}

	relevantCount := 0
	for _, inst := range insts {
		if lifecycleRelevant(inst) {
			relevantCount++
		}
	}
	var resolver *tenantLifecycleResolver
	if relevantCount > 1 {
		var err error
		if resolver, err = loadTenantLifecycleResolver(ctx, q, tenantID); err != nil {
			return err
		}
	}

	upgradeApply := ""
	for _, inst := range insts {
		if s.instancePlacedForCaps(inst) {
			wake, ok := wakes[inst.TargetID.String]
			if !ok {
				caps, sandboxTarget, err := s.sandboxCaps(ctx, q, inst.TenantID, inst.TargetID.String)
				if err != nil {
					return err
				}
				var wakeKind string
				if sandboxTarget {
					wake = domain.SandboxWake(caps)
					wakeKind = domain.WakeKind(caps)
				}
				wakes[inst.TargetID.String] = wake
				wakeKinds[inst.TargetID.String] = wakeKind
			}
			if wake != "" {
				if upgradeApply == "" {
					apply, err := tenantSandboxUpgradeApply(ctx, q, inst.TenantID)
					if err != nil {
						return err
					}
					upgradeApply = apply
				}
				t := out[inst.ID]
				t.SandboxWake, t.SandboxUpgradeApply = wake, upgradeApply
				if sandboxImageOfRow(inst).UpgradePending() {
					t.SandboxUpgrade = &SandboxUpgradeView{Apply: upgradeApply, SandboxRuntimeVersionID: inst.SandboxRuntimeVersionID.String}
				}
				out[inst.ID] = t
			}
		}
		if !lifecycleRelevant(inst) {
			continue
		}
		var (
			policy domain.Lifecycle
			err    error
		)
		if resolver != nil {
			policy, err = resolver.forInstanceValues(inst.TenantID, inst.ProjectID, inst.TargetID.String, inst.InstanceClass, inst.ID)
			if err != nil {
				return err
			}
		} else {
			policy, err = instanceLifecycleValues(ctx, q, inst.TenantID, inst.ProjectID, inst.TargetID.String, inst.InstanceClass, inst.ID)
			if err != nil {
				return err
			}
		}
		t := out[inst.ID]
		t.Hibernate = hibernateAtValues(inst.State, inst.StateChangedAt, inst.LastActiveAt, inst.KeepAwakeUntil, policy)
		t.Reclaim = reclaimAtValues(inst.State, inst.Pinned, inst.LastActiveAt, inst.CreatedAt, policy)
		out[inst.ID] = t
	}
	return s.wakeEstimates(ctx, q, tenantID, insts, wakes, wakeKinds, wakeEstimable, out)
}

func (s *InstanceService) wakeEstimates(ctx context.Context, q *sqlc.Queries, tenantID string, insts []sqlc.GetInstanceViewRow,
	wakes, wakeKinds map[string]string, estimable func(sqlc.GetInstanceViewRow) bool, out map[string]InstanceTimes,
) error {
	targets := []string{}
	seen := map[string]bool{}
	sandboxTargets := []string{}
	seenSandbox := map[string]bool{}
	for _, inst := range insts {
		if !estimable(inst) {
			continue
		}
		tid := inst.TargetID.String
		if !seen[tid] {
			seen[tid] = true
			targets = append(targets, tid)
		}
		if (wakes[tid] != "" || !inst.NodeID.Valid) && !seenSandbox[tid] {
			seenSandbox[tid] = true
			if _, ok := wakeKinds[tid]; !ok {
				sandboxTargets = append(sandboxTargets, tid)
			}
		}
	}
	if len(targets) == 0 {
		return nil
	}
	rows, err := q.ListWakeSamples(ctx, sqlc.ListWakeSamplesParams{TenantID: tenantID, TargetIds: targets})
	if err != nil {
		return err
	}
	verified := wakeKinds
	if verified == nil {
		verified = make(map[string]string, len(sandboxTargets))
	} else if len(sandboxTargets) > 0 {
		verified = maps.Clone(wakeKinds)
	}
	if len(sandboxTargets) > 1 && s.sandboxWakeKindBatch != nil {
		batched, err := s.sandboxWakeKindBatch(ctx, q, tenantID, sandboxTargets)
		if err != nil {
			return err
		}
		for _, tid := range sandboxTargets {
			verified[tid] = batched[tid]
		}
	}
	samples := map[wakeGroupKey][]int64{}
	for _, r := range rows {
		k := wakeGroupKey{r.TargetID, r.WakeKind}
		samples[k] = append(samples[k], r.DurationUs)
	}
	for _, inst := range insts {
		if !estimable(inst) {
			continue
		}
		kind := domain.SandboxWakeCold
		if wakes[inst.TargetID.String] != "" || !inst.NodeID.Valid {
			k, ok := verified[inst.TargetID.String]
			if !ok {
				if s.sandboxWakeKind != nil {
					var err error
					if k, err = s.sandboxWakeKind(ctx, q, tenantID, inst.TargetID.String); err != nil {
						return err
					}
				}
				verified[inst.TargetID.String] = k
			}
			if k == "" {
				continue
			}
			kind = k
		}
		if est := wakeEstimate(samples[wakeGroupKey{inst.TargetID.String, kind}]); est != nil {
			t := out[inst.ID]
			t.WakeEstimateSeconds = est
			out[inst.ID] = t
		}
	}
	return nil
}

func systemCreateActorID(in CreateInstanceInput) string {
	if in.ephemeralLease != nil && in.ephemeralLease.ownerKind == domain.EphemeralOwnerAgentEval {
		return "agent-eval"
	}
	return "runtime-verification"
}

func (s *InstanceService) createInTx(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, sc store.Scope, p authz.Principal,
	in CreateInstanceInput, ownerID, runtimeID string, actor lifecycle.Actor, name string, fingerprint string, out **InstanceOp,
) error {
	var err error
	if *out, err = s.replay(ctx, q, sc.TenantID, p.UserID, in.IdempotencyKey, fingerprint); *out != nil || err != nil {
		if err != nil {
			return err
		}
		return s.auditReplay(ctx, q, "createInstance", *out)
	}
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.TenantID, ID: in.ProjectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound("project")
	}
	if err != nil {
		return err
	}
	role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: sc.TenantID, ProjectID: project.ID, UserID: p.UserID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err := authz.CanProject(p, role, authz.ProjectCreateInstance); err != nil {
		return err
	}
	if ids.IsServiceAccount(p.UserID) || actor.System {
		if err := checkInstanceOwner(ctx, q, project, ownerID); err != nil {
			return err
		}
	}
	if err := projectActive(project); err != nil {
		return err
	}
	cls, err := resolveInstanceClass(ctx, q, sc.TenantID, project.ID, in.InstanceClass)
	if err != nil {
		return err
	}
	class := classResources(cls)
	var targetID pgtype.Text
	targetType := ""
	if in.TargetID != "" {
		targets, err := q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
			TenantID: sc.TenantID, ProjectIds: []string{project.ID}, TargetID: text(in.TargetID),
		})
		if err != nil {
			return err
		}
		if len(targets) == 0 {
			return errs.NotFound("target")
		}
		if !domain.TargetTypeAllowed(cls.AllowedTargetTypes, targets[0].Type) {
			return invalidArgument("target_id", domain.ErrTargetTypeNotAllowed)
		}
		targetID, targetType = text(in.TargetID), targets[0].Type
	}
	var rv sqlc.RuntimeVersion
	if runtimeID == "" {
		rv, err = q.GetDefaultRuntimeVersion(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoDefaultRuntime
		}
	} else {
		rv, err = q.GetRuntimeVersion(ctx, runtimeID)
		if err == nil && rv.Status == domain.RuntimeBlocked {
			return errs.New(errs.CodeInvalidState, "runtime version is blocked")
		}
	}
	if err != nil {
		return err
	}
	var resolved createImageResult
	if in.customImage == nil && runtimeID == "" {
		var checkTarget func() error
		if targetType != "" {
			checkTarget = func() error {
				ok, err := s.targetRunsCustomImages(ctx, q, sc.TenantID, in.TargetID, targetType)
				if err != nil {
					return err
				}
				if !ok {
					return errCustomImageUnsupported("target_id")
				}
				return nil
			}
		}
		if resolved, err = resolveCreateImage(ctx, q, p, role, project, in.CustomImageID, in.UseStandardImage, in.TargetID, targetType, rv, checkTarget); err != nil {
			return err
		}
	}
	if !in.skipQuota || !actor.System {
		if err := s.checkQuota(ctx, tx, q, project, ownerID, class, true); err != nil {
			return err
		}
	}
	minLevel, err := tenantMinSandboxLevel(ctx, q, sc.TenantID)
	if err != nil {
		return err
	}
	create := sqlc.CreateInstanceParams{
		ID: ids.New(ids.Instance), TenantID: sc.TenantID, ProjectID: project.ID, OwnerID: ownerID, Name: name,
		TargetID: targetID, InstanceClass: class.Key, CpuMillis: class.CPUMillis, MemoryBytes: class.MemoryBytes,
		DiskBytes: class.DiskBytes, RuntimeVersionID: rv.ID, Image: rv.ImageRef, SandboxLevel: domain.StrongerSandbox(cls.SandboxLevel, minLevel),
	}
	if ci := in.customImage; ci != nil {
		create.Image, create.CustomImageID, create.CustomImageBuildID = ci.ImageRef, text(ci.CustomImageID), text(ci.BuildID)
	} else if build := resolved.build; build.BuildID != "" {
		if err := lockCreateImage(ctx, q, p, project.ID, resolved); err != nil {
			return err
		}
		create.Image, create.CustomImageID, create.CustomImageBuildID = build.ImageRef, text(resolved.image.ID), text(build.BuildID)
		create.RuntimeVersionID = build.RuntimeVersionID
	}
	var inst sqlc.AgentInstance
	if in.ephemeralLease != nil {
		if !domain.ValidEphemeralOwnerKind(in.ephemeralLease.ownerKind) || in.ephemeralLease.ownerRefID == "" || in.ephemeralLease.maxLifetime <= 0 {
			return errs.New(errs.CodeInvalidArgument, "invalid ephemeral instance lease specification")
		}
		inst, err = q.CreateEphemeralInstance(ctx, sqlc.CreateEphemeralInstanceParams(create))
	} else {
		inst, err = q.CreateInstance(ctx, create)
	}
	if isUniqueViolation(err) {
		return errs.New(errs.CodeConflict, "an instance with this name already exists").WithDetails(map[string]any{"field": "name"})
	}
	if err != nil {
		return err
	}
	if in.ephemeralLease != nil {
		expiresAt := s.clock.Now().UTC().Add(in.ephemeralLease.maxLifetime)
		if _, err := q.CreateEphemeralLease(ctx, sqlc.CreateEphemeralLeaseParams{
			ID:         ids.New(ids.EphemeralLease),
			TenantID:   inst.TenantID,
			InstanceID: inst.ID,
			OwnerKind:  in.ephemeralLease.ownerKind,
			OwnerRefID: in.ephemeralLease.ownerRefID,
			ExpiresAt:  ts(expiresAt),
		}); err != nil {
			return err
		}
	}
	if len(in.SecretIDs) > 0 {
		if err := bindInstanceSecrets(ctx, q, inst, in.SecretIDs, !ids.IsServiceAccount(p.UserID)); err != nil {
			return err
		}
	}
	agentVersions, err := checkAgentVersions(ctx, q, inst, in.AgentVersions, in.ephemeralLease == nil)
	if err != nil {
		return err
	}
	if len(agentVersions) > 0 {
		if inst, err = q.SetInstanceAgentVersions(ctx, sqlc.SetInstanceAgentVersionsParams{
			TenantID: inst.TenantID, ID: inst.ID, AgentVersions: memberAgentVersionsJSON(agentVersions),
		}); err != nil {
			return err
		}
	}
	var op sqlc.Operation
	if in.ephemeralLease != nil && in.forkSnapshotID != "" {
		if err := s.requireSnapshots(); err != nil {
			return err
		}
		op, inst, err = lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRestore, domain.StateProvisioning,
			actor, in.IdempotencyKey)
		if err != nil {
			return err
		}
		if op, err = q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{
			TenantID:          op.TenantID,
			ID:                op.ID,
			RestoreSnapshotID: text(in.forkSnapshotID),
			ResumeState:       string(domain.StatePending),
			RebuildTargetID:   targetID,
		}); err != nil {
			return err
		}
		actorType, actorID := audit.ActorUser, ownerID
		if actor.System {
			actorType, actorID = audit.ActorSystem, systemCreateActorID(in)
		}
		if _, err := IssueRestoreGrantInTx(ctx, q, s.clock, s.audit, CrossInstanceRestoreGrantInput{
			TenantID:         sc.TenantID,
			OwnerID:          ownerID,
			SourceSnapshotID: in.forkSnapshotID,
			DestInstanceID:   inst.ID,
			OperationID:      op.ID,
			ReadOnly:         true,
			ActorType:        actorType,
			ActorID:          actorID,
		}); err != nil {
			return err
		}
	} else {
		if in.AllowTargetFallback {
			ps, perr := q.LockPlatformSettingsForShare(ctx)
			if perr != nil {
				return perr
			}
			if domain.MultiCloudRollout(ps.MultiCloudV1Rollout) != domain.MultiCloudRolloutEnabled {
				return errs.New(errs.CodeConflict, "MULTI_CLOUD_V1_NOT_ENABLED")
			}
			if targetID.Valid && targetID.String != "" {
				tgt, terr := q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
					TenantID: sc.TenantID, TargetID: targetID.String,
				})
				if terr == nil && tgt.Type != "sandbox" {
					return errs.New(errs.CodeInvalidArgument, "allow_target_fallback is only supported for sandbox targets")
				}
			}
		}
		op, inst, err = lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpCreate, domain.StatePending,
			actor, in.IdempotencyKey)
		if err != nil {
			return err
		}
		if in.AllowTargetFallback {
			if _, ferr := tx.Exec(ctx, `
				UPDATE operations
				SET create_fallback_cancellable = true,
				    requires_v1_placement_ledger = true,
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2`, op.TenantID, op.ID); ferr != nil {
				return ferr
			}
		}
	}
	if err := s.bindIdempotency(ctx, q, op, fingerprint); err != nil {
		return err
	}
	*out = &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}
	entry := audit.Entry{
		TenantID: sc.TenantID, Action: "createInstance", ResourceType: "instance", ResourceID: inst.ID,
		Params: map[string]any{
			"name": name, "project_id": project.ID, "instance_class": class.Key, "target_id": in.TargetID,
			"runtime_version_id": inst.RuntimeVersionID, "operation_id": op.ID, "secret_ids": in.SecretIDs, "owner_id": ownerID,
		},
	}
	if inst.CustomImageID.Valid {
		entry.Params["custom_image_id"], entry.Params["custom_image_build_id"] = inst.CustomImageID.String, inst.CustomImageBuildID.String
	}
	if len(agentVersions) > 0 {
		entry.Params["agent_versions"] = agentVersions
	}
	if resolved.selection.Source != "" {
		entry.Params["image_source"] = resolved.selection.Source
		if len(resolved.selection.Skipped) > 0 {
			entry.Params["skipped_default_images"] = skippedParams(resolved.selection.Skipped)
		}
	}
	if actor.System {
		entry.ActorType, entry.ActorID = audit.ActorSystem, systemCreateActorID(in)
	}
	return s.audit.Record(ctx, q, entry)
}
