package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

const NodeTokenPrefix = "ogn_"

type InstallInfo struct {
	Development          bool
	PublicURL            string
	EnrollAddr           string
	HubAddr              string
	ServerName           string
	CAFingerprint        string
	RegistrationTTL      time.Duration
	OperatorChart        string
	OperatorChartVersion string
	CredentialAddr       string
	Relay                PlatformAddrs
}

type TargetService struct {
	store          Store
	audit          *audit.Recorder
	clock          clock.Clock
	install        InstallInfo
	queue          *lifecycle.Queue
	box            *secret.Box
	k8sCheck       K8sChecker
	sandboxDrivers map[string]SandboxDriver
	notifier       *notify.Notifier
	logger         *slog.Logger
	customImages   bool
	sshDial        SSHDialer
	lookupHost     func(ctx context.Context, host string) ([]netip.Addr, error)
	egress         EgressTranslator
	sessionWindow  time.Duration
}

func NewTargetService(s Store, rec *audit.Recorder, c clock.Clock, install InstallInfo, queue *lifecycle.Queue) *TargetService {
	if install.RegistrationTTL <= 0 {
		install.RegistrationTTL = 24 * time.Hour
	}
	return &TargetService{store: s, audit: rec, clock: c, install: install, queue: queue}
}

func (s *TargetService) view(ctx context.Context, q *sqlc.Queries, t sqlc.ExecutionTarget) (*TargetView, error) {
	v, err := newTargetView(t)
	if err != nil {
		return nil, err
	}
	v.Pool = t.TenantID == ids.PoolTenant
	nodes, err := q.ListTargetNodes(ctx, sqlc.ListTargetNodesParams{TenantID: t.TenantID, TargetID: t.ID})
	if err != nil {
		return nil, err
	}
	s.fillNodes(v, nodes)
	if sc, ok := tenant.FromContext(ctx); v.Pool && (!ok || sc.TenantID != ids.PoolTenant) {
		// 资源池对使用方租户隐藏节点主机名、地址、容量与标签，仅暴露池标记、名称与状态。
		v.Nodes = []NodeInfo{}
		v.Labels = map[string]string{}
		return v, nil
	}
	if t.AccessMode == AccessModeAPI {
		c, err := q.GetTargetK8sCredential(ctx, sqlc.GetTargetK8sCredentialParams{TenantID: t.TenantID, TargetID: t.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		v.Status = domain.APITargetStatus(v.Status, err == nil && c.Healthy)
	}
	if t.Type == "sandbox" {
		if err := s.fillSandbox(ctx, q, v); err != nil {
			return nil, err
		}
	}
	if t.Visibility == "projects" {
		if v.ProjectIDs, err = q.ListTargetAssignments(ctx, sqlc.ListTargetAssignmentsParams{TenantID: t.TenantID, TargetID: t.ID}); err != nil {
			return nil, err
		}
	}
	return v, nil
}

func (s *TargetService) fillNodes(v *TargetView, nodes []sqlc.TargetNode) {
	now := s.clock.Now()
	views := make([]domain.NodeView, 0, len(nodes))
	v.Nodes = make([]NodeInfo, 0, len(nodes))
	for _, n := range nodes {
		st := domain.NodeStatus(timePtr(n.LastHeartbeatAt), now)
		v.Nodes = append(v.Nodes, newNodeInfo(n, st))
		views = append(views, domain.NodeView{Status: st, Cordoned: n.Cordoned})
	}
	v.Status = domain.TargetStatus(views)
}

func (s *TargetService) List(ctx context.Context, projectID string) ([]*TargetView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return nil, err
	}
	var out []*TargetView
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		var targets []sqlc.ExecutionTarget
		switch {
		case projectID != "":
			if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
				return err
			}
			targets, err = q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
				TenantID: sc.TenantID, ProjectIds: []string{projectID},
			})
		case authz.CanTenant(p, authz.TargetListAll) == nil:
			if targets, err = q.ListTargets(ctx, sc.TenantID); err != nil {
				return err
			}
			var pool []sqlc.ExecutionTarget
			pool, err = q.ListGrantedPoolTargets(ctx, sc.TenantID)
			targets = append(targets, pool...)
		default:
			var hidden bool
			if hidden, err = targetsHiddenFrom(ctx, q, sc.TenantID, p.UserID); err != nil || hidden {
				return err
			}
			targets, err = q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
				TenantID: sc.TenantID, UserID: text(p.UserID),
			})
		}
		if err != nil {
			return err
		}
		own, err := ownProjectFilter(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		out = make([]*TargetView, 0, len(targets))
		for _, t := range targets {
			v, err := s.view(ctx, q, t)
			if err != nil {
				return err
			}
			own(v)
			out = append(out, v)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list targets in %s: %w", sc.TenantID, err)
	}
	return out, nil
}

func targetsHiddenFrom(ctx context.Context, q *sqlc.Queries, tenantID, userID string) (bool, error) {
	pol, err := loadSecurityPolicy(ctx, q, tenantID)
	if err != nil || !pol.TargetsRequireProjectMembership {
		return false, err
	}
	member, err := q.UserInAnyProject(ctx, sqlc.UserInAnyProjectParams{TenantID: tenantID, UserID: userID})
	return !member, err
}

// 非机器管理员仅可看到机器白名单中自己所属的项目，避免借机器详情泄露其他项目 ID。
func ownProjectFilter(ctx context.Context, q *sqlc.Queries, tenantID string, p authz.Principal) (func(*TargetView), error) {
	if authz.CanTenant(p, authz.TargetListAll) == nil {
		return func(*TargetView) {}, nil
	}
	roles, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: tenantID, UserID: p.UserID})
	if err != nil {
		return nil, err
	}
	mine := make(map[string]bool, len(roles))
	for _, r := range roles {
		mine[r.ProjectID] = true
	}
	return func(v *TargetView) {
		v.ProjectIDs = slices.DeleteFunc(v.ProjectIDs, func(id string) bool { return !mine[id] })
	}, nil
}

func projectVisible(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, p authz.Principal) error {
	if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: projectID}); errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound("project")
	} else if err != nil {
		return err
	}
	role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: tenantID, ProjectID: projectID, UserID: p.UserID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return authz.CanProject(p, role, authz.ProjectRead)
}

func (s *TargetService) Get(ctx context.Context, targetID string) (*TargetView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return nil, err
	}
	var out *TargetView
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		var t sqlc.ExecutionTarget
		if authz.CanTenant(p, authz.TargetListAll) == nil {
			t, err = q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.TenantID, ID: targetID})
			if errors.Is(err, pgx.ErrNoRows) {
				var pool []sqlc.ExecutionTarget
				if pool, err = q.ListGrantedPoolTargets(ctx, sc.TenantID); err == nil {
					err = pgx.ErrNoRows
					for _, pt := range pool {
						if pt.ID == targetID {
							t, err = pt, nil
						}
					}
				}
			}
		} else {
			var targets []sqlc.ExecutionTarget
			var hidden bool
			if hidden, err = targetsHiddenFrom(ctx, q, sc.TenantID, p.UserID); err == nil && !hidden {
				targets, err = q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
					TenantID: sc.TenantID, TargetID: text(targetID), UserID: text(p.UserID),
				})
			}
			if err == nil && len(targets) == 0 {
				err = pgx.ErrNoRows
			} else if err == nil {
				t = targets[0]
			}
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		}
		if err != nil {
			return err
		}
		if out, err = s.view(ctx, q, t); err != nil {
			return err
		}
		own, err := ownProjectFilter(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		own(out)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("get target %s: %w", targetID, err)
	}
	return out, nil
}

type CreateTargetInput struct {
	Name            string
	Type            string
	MinSandboxLevel string
	Labels          map[string]string
	AccessMode      string
	Sandbox         *domain.SandboxTarget
}

func (s *TargetService) Create(ctx context.Context, in CreateTargetInput) (*TargetView, error) {
	if err := domain.ValidateTargetType(in.Type); err != nil {
		return nil, invalidArgument("type", err)
	}
	if in.MinSandboxLevel == "" {
		in.MinSandboxLevel = "standard"
	}
	if err := domain.ValidateSandboxLevel(in.MinSandboxLevel); err != nil {
		return nil, invalidArgument("min_sandbox_level", err)
	}
	if in.Type == "ssh" && in.MinSandboxLevel != "standard" {
		return nil, invalidArgument("min_sandbox_level", errors.New("ssh targets only provide the standard sandbox level"))
	}
	if in.AccessMode == "" {
		in.AccessMode = AccessModeAgent
	}
	if in.AccessMode != AccessModeAgent && (in.AccessMode != AccessModeAPI || in.Type != "kubernetes") {
		return nil, invalidArgument("access_mode", errors.New("access_mode must be agent, or api for kubernetes targets"))
	}
	if sc, ok := tenant.FromContext(ctx); ok && sc.TenantID == ids.PoolTenant {
		if err := domain.ValidatePoolTarget(in.Type, in.AccessMode); err != nil {
			return nil, invalidArgument("type", err)
		}
		in.MinSandboxLevel = domain.PoolSandboxLevel(in.MinSandboxLevel)
	}
	switch {
	case in.Type == "sandbox":
		if err := s.validateSandboxInput(in.Sandbox); err != nil {
			return nil, err
		}
	case in.Sandbox != nil:
		return nil, invalidArgument("sandbox", errors.New("sandbox configuration is only for sandbox targets"))
	}
	name, err := domain.NormalizeName(in.Name)
	if err != nil {
		return nil, invalidArgument("name", err)
	}
	labels, err := labelsJSON(in.Labels)
	if err != nil {
		return nil, err
	}
	var out *TargetView
	err = s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := q.CreateTarget(ctx, sqlc.CreateTargetParams{
			ID: ids.New(ids.Target), TenantID: sc.tenantID, Name: name, Type: in.Type,
			MinSandboxLevel: in.MinSandboxLevel, Labels: labels, CreatedBy: text(sc.userID), AccessMode: in.AccessMode,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a target with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		params := map[string]any{"name": name, "type": in.Type, "access_mode": in.AccessMode}
		if in.Sandbox != nil {
			if err := s.createSandboxConfig(ctx, q, sc, t.ID, *in.Sandbox); err != nil {
				return err
			}
			params["driver"], params["hosting"], params["endpoint"] = in.Sandbox.Driver, in.Sandbox.Hosting, in.Sandbox.Endpoint
			params["region"], params["data_processor"] = in.Sandbox.Region, in.Sandbox.DataProcessor
			params["platform_entry"] = cmp.Or(in.Sandbox.PlatformEntry, domain.PlatformEntryDirect)
			params["platform_entry_migration"] = cmp.Or(in.Sandbox.PlatformEntryMigration, domain.PlatformEntryKeepUntilRebuild)
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createTarget", ResourceType: "target", ResourceID: t.ID, Params: params,
		}); err != nil {
			return err
		}
		out, err = s.view(ctx, q, t)
		return err
	})
	return out, err
}

type TargetUpdate struct {
	Name                    *string
	MinSandboxLevel         *string
	Labels                  map[string]string
	PlatformEntry           *string
	PlatformEntryMigration  *string
	EgressMode              *string
	AcknowledgeEgressLosses bool
	SandboxSettings         *domain.SandboxTargetSettingsPatch
	Sandbox                 *SandboxTargetUpdate
	Role                    *string
	BuildEnabled            *bool
}

func (s *TargetService) Update(ctx context.Context, targetID string, in TargetUpdate) (*TargetView, error) {
	arg := sqlc.UpdateTargetParams{ID: targetID}
	changed := map[string]any{}
	if in.Name != nil {
		name, err := domain.NormalizeName(*in.Name)
		if err != nil {
			return nil, invalidArgument("name", err)
		}
		arg.Name, changed["name"] = text(name), name
	}
	if in.MinSandboxLevel != nil {
		if err := domain.ValidateSandboxLevel(*in.MinSandboxLevel); err != nil {
			return nil, invalidArgument("min_sandbox_level", err)
		}
		if sc, ok := tenant.FromContext(ctx); ok && sc.TenantID == ids.PoolTenant && domain.PoolSandboxLevel(*in.MinSandboxLevel) != *in.MinSandboxLevel {
			return nil, invalidArgument("min_sandbox_level", errors.New("platform pool targets require gvisor or kata"))
		}
		arg.MinSandboxLevel, changed["min_sandbox_level"] = text(*in.MinSandboxLevel), *in.MinSandboxLevel
	}
	if in.Labels != nil {
		labels, err := labelsJSON(in.Labels)
		if err != nil {
			return nil, err
		}
		arg.Labels, changed["labels"] = labels, in.Labels
	}
	if in.PlatformEntry != nil {
		if *in.PlatformEntry == "" || domain.ValidatePlatformEntry(*in.PlatformEntry) != nil {
			return nil, invalidArgument("platform_entry", domain.ErrInvalidPlatformEntry)
		}
		changed["platform_entry"] = *in.PlatformEntry
	}
	if in.PlatformEntryMigration != nil {
		if *in.PlatformEntryMigration == "" || domain.ValidatePlatformEntryMigration(*in.PlatformEntryMigration) != nil {
			return nil, invalidArgument("platform_entry_migration", domain.ErrInvalidPlatformEntryMigration)
		}
		changed["platform_entry_migration"] = *in.PlatformEntryMigration
	}
	if in.EgressMode != nil {
		if err := domain.ValidateSandboxEgressMode(*in.EgressMode); err != nil {
			return nil, invalidArgument("egress_mode", err)
		}
		if *in.EgressMode == domain.SandboxEgressModePlatform && !in.AcknowledgeEgressLosses {
			return nil, invalidArgument("acknowledge_egress_losses",
				errors.New("switching to egress_mode=platform requires acknowledging the translation losses and that blocked connections are no longer recorded"))
		}
		changed["egress_mode"] = *in.EgressMode
		if *in.EgressMode == domain.SandboxEgressModePlatform {
			changed["acknowledge_egress_losses"] = true
		}
	}
	var out *TargetView
	var prepareTemplate bool
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		arg.TenantID = sc.tenantID
		t, err := q.UpdateTarget(ctx, arg)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		}
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a target with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		if in.Sandbox != nil {
			prep, err := s.updateSandboxConfig(ctx, q, sc, t, *in.Sandbox, changed)
			if err != nil {
				return err
			}
			prepareTemplate = prep
		}
		if in.PlatformEntry != nil {
			if err := s.setSandboxPlatformEntry(ctx, q, t, *in.PlatformEntry); err != nil {
				return err
			}
		}
		if in.PlatformEntryMigration != nil {
			if err := setSandboxPlatformEntryMigration(ctx, q, t, *in.PlatformEntryMigration); err != nil {
				return err
			}
		}
		if in.EgressMode != nil {
			if err := s.setSandboxEgressMode(ctx, q, t, *in.EgressMode, changed); err != nil {
				return err
			}
		}
		if in.SandboxSettings != nil && !in.SandboxSettings.Empty() {
			if err := s.setSandboxSettings(ctx, q, t, *in.SandboxSettings, changed); err != nil {
				return err
			}
		}
		if in.Role != nil || in.BuildEnabled != nil {
			if t, err = s.setBuildRole(ctx, q, t, in.Role, in.BuildEnabled, changed); err != nil {
				return err
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{Action: "updateTarget", ResourceType: "target", ResourceID: t.ID, Params: changed}); err != nil {
			return err
		}
		out, err = s.view(ctx, q, t)
		return err
	})
	if err == nil && prepareTemplate {
		s.prepareSandboxTemplate(ctx, targetID)
	}
	if err == nil && in.EgressMode != nil && s.queue != nil {
		if qerr := s.queue.EnqueueEgressSyncNow(ctx); qerr != nil {
			s.log().WarnContext(ctx, "enqueue egress sync after an egress mode change", "target_id", targetID, "error", qerr)
		}
	}
	return out, err
}

func (s *TargetService) setBuildRole(ctx context.Context, q *sqlc.Queries, t sqlc.ExecutionTarget, role *string, buildEnabled *bool,
	changed map[string]any,
) (sqlc.ExecutionTarget, error) {
	_, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return t, err
	}
	if !p.SuperAdmin {
		return t, errs.New(errs.CodePermissionDenied, "only a super administrator can change the build machine settings")
	}
	if t.Type != "docker" && t.Type != "kubernetes" {
		return t, invalidArgument("role", errors.New("only docker and kubernetes targets can run image builds"))
	}
	arg := sqlc.SetTargetBuildRoleParams{TenantID: t.TenantID, ID: t.ID}
	if role != nil {
		switch *role {
		case "instances":
		case "builder":
			if t.TenantID != ids.PoolTenant {
				return t, invalidArgument("role", errors.New("build machines must be registered in the platform pool"))
			}
			n, err := q.CountLiveInstancesOnTarget(ctx, text(t.ID))
			if err != nil {
				return t, err
			}
			if n > 0 {
				return t, errs.New(errs.CodeInvalidState, "the target still has instances").WithDetails(map[string]any{"instances": n})
			}
		default:
			return t, invalidArgument("role", errors.New("must be instances or builder"))
		}
		arg.Role, changed["role"] = text(*role), *role
	}
	if buildEnabled != nil {
		arg.BuildEnabled, changed["build_enabled"] = pgtype.Bool{Bool: *buildEnabled, Valid: true}, *buildEnabled
	}
	return q.SetTargetBuildRole(ctx, arg)
}

func (s *TargetService) SetVisibility(ctx context.Context, targetID, mode string, projectIDs []string) (*TargetView, error) {
	projectIDs = dedupe(projectIDs)
	if err := domain.ValidateVisibility(mode, projectIDs); err != nil {
		return nil, invalidArgument("mode", err)
	}
	var out *TargetView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.tenantID, ID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		}
		if err != nil {
			return err
		}
		if mode == "projects" {
			n, err := q.CountProjectsByIDs(ctx, sqlc.CountProjectsByIDsParams{TenantID: sc.tenantID, Ids: projectIDs})
			if err != nil {
				return err
			}
			if n != int64(len(projectIDs)) {
				return errs.NotFound("project")
			}
		}
		if err := q.SetTargetVisibility(ctx, sqlc.SetTargetVisibilityParams{TenantID: sc.tenantID, ID: t.ID, Visibility: mode}); err != nil {
			return err
		}
		if err := q.DeleteTargetAssignments(ctx, sqlc.DeleteTargetAssignmentsParams{TenantID: sc.tenantID, TargetID: t.ID}); err != nil {
			return err
		}
		if mode == "projects" {
			for _, pid := range projectIDs {
				if err := q.AddTargetAssignment(ctx, sqlc.AddTargetAssignmentParams{TargetID: t.ID, ProjectID: pid, TenantID: sc.tenantID}); err != nil {
					return err
				}
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "setTargetVisibility", ResourceType: "target", ResourceID: t.ID,
			Params: map[string]any{"mode": mode, "project_ids": projectIDs},
		}); err != nil {
			return err
		}
		t.Visibility = mode
		out, err = s.view(ctx, q, t)
		return err
	})
	return out, err
}

func (s *TargetService) Delete(ctx context.Context, targetID string) error {
	return s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		if _, err := q.LockTarget(ctx, sqlc.LockTargetParams{TenantID: sc.tenantID, ID: targetID}); errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		} else if err != nil {
			return err
		}
		n, err := q.CountTargetNodes(ctx, sqlc.CountTargetNodesParams{TenantID: sc.tenantID, TargetID: targetID})
		if err != nil {
			return err
		}
		if n > 0 {
			return errs.Wrap(errs.CodeInvalidState, domain.ErrTargetHasNodes.Error(), domain.ErrTargetHasNodes)
		}
		rows, err := q.DeleteTarget(ctx, sqlc.DeleteTargetParams{TenantID: sc.tenantID, ID: targetID})
		if err != nil {
			return err
		}
		if rows == 0 {
			return errs.NotFound("target")
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "deleteTarget", ResourceType: "target", ResourceID: targetID})
	})
}

type RegistrationToken struct {
	Token          string
	ExpiresAt      time.Time
	InstallCommand string
}

func (s *TargetService) CreateRegistrationToken(ctx context.Context, targetID string) (*RegistrationToken, error) {
	if s.install.CAFingerprint == "" {
		return nil, errs.New(errs.CodeUnavailable, "node enrollment is not configured on this platform")
	}
	var out *RegistrationToken
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.tenantID, ID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		}
		if err != nil {
			return err
		}
		if t.Type == "sandbox" {
			return errs.New(errs.CodeInvalidState, "sandbox platforms have no nodes to register").WithDetails(map[string]any{"type": t.Type})
		}
		if t.AccessMode == AccessModeAPI {
			return errs.New(errs.CodeInvalidState, "the target is connected through the Kubernetes API and does not register nodes").
				WithDetails(map[string]any{"access_mode": t.AccessMode})
		}
		out, err = s.issueRegistrationToken(ctx, q, sc, t)
		return err
	})
	return out, err
}

func (s *TargetService) issueRegistrationToken(ctx context.Context, q *sqlc.Queries, sc tenantScope, t sqlc.ExecutionTarget) (*RegistrationToken, error) {
	token, hash, err := auth.NewOpaqueToken(NodeTokenPrefix)
	if err != nil {
		return nil, err
	}
	exp := s.clock.Now().Add(s.install.RegistrationTTL)
	rec, err := q.CreateRegistrationToken(ctx, sqlc.CreateRegistrationTokenParams{
		ID: ids.New(ids.RegistrationToken), TenantID: sc.tenantID, TargetID: t.ID, TokenHash: hash,
		ExpiresAt: ts(exp), CreatedBy: text(sc.userID),
	})
	if err != nil {
		return nil, err
	}
	out := &RegistrationToken{Token: token, ExpiresAt: exp, InstallCommand: s.installCommand(t.Type, token)}
	return out, s.audit.Record(ctx, q, audit.Entry{
		Action: "createRegistrationToken", ResourceType: "target", ResourceID: t.ID,
		Params: map[string]any{"token_id": rec.ID, "expires_at": exp},
	})
}

func (s *TargetService) installCommand(targetType, token string) string {
	i := s.install
	// Quote even deployment configuration: this command is pasted into a shell.
	quote := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\"'\"'") + "'" }
	protocols, dev := "=https", ""
	u, _ := url.Parse(i.PublicURL)
	if i.Development && u != nil && u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1") {
		protocols, dev = "=https,http", " --development"
	}
	if targetType == "kubernetes" {
		// 令牌经 --set-file 从临时文件读取，避免暴露于进程参数。
		// 先 curl 落盘再安装：helm 直接装 URL 会扫描本机全部仓库，任一缺索引即失败。
		fetch, chart := "", `"$og_tmp/opengent-operator.tgz"`
		if i.OperatorChart == "" {
			fetch = fmt.Sprintf(`curl -fsSL --proto %s --proto-redir '=https' %s -o "$og_tmp/opengent-operator.tgz"; `,
				quote(protocols), quote(strings.TrimRight(i.PublicURL, "/")+"/install/opengent-operator.tgz"))
		} else {
			chart = quote(i.OperatorChart)
			if i.OperatorChartVersion != "" {
				chart += " --version " + quote(i.OperatorChartVersion)
			}
		}
		return fmt.Sprintf(`(set +x; set -euo pipefail; umask 077; og_tmp=$(mktemp -d); trap 'rm -rf "$og_tmp"' EXIT; printf '%%s' %s > "$og_tmp/token"; %shelm upgrade --install opengent-operator %s --namespace opengent-system --create-namespace --set-string platform.enrollAddr=%s --set-string platform.hubAddr=%s --set-string platform.serverName=%s --set-string platform.caFingerprint=%s --set-file registration.token="$og_tmp/token")`,
			quote(token), fetch, chart, quote(i.EnrollAddr), quote(i.HubAddr), quote(i.ServerName), quote(i.CAFingerprint))
	}
	// printf is a shell builtin; the one-time token never becomes a subprocess argument.
	return fmt.Sprintf(`(set +x; set -euo pipefail; umask 077; og_token_file=$(mktemp); trap 'rm -f "$og_token_file"' EXIT; printf '%%s' %s > "$og_token_file"; curl -fsSL --proto %s --proto-redir '=https' %s | sudo bash -s -- --url %s --mode %s --enroll %s --hub %s --server-name %s --ca-fingerprint %s --token-file "$og_token_file"%s)`,
		quote(token), quote(protocols), quote(strings.TrimRight(i.PublicURL, "/")+"/install/node.sh"), quote(i.PublicURL), quote(targetType), quote(i.EnrollAddr), quote(i.HubAddr), quote(i.ServerName), quote(i.CAFingerprint), dev)
}

func (s *TargetService) ListNodes(ctx context.Context, targetID string) ([]NodeInfo, error) {
	v, err := s.Get(ctx, targetID)
	if err != nil {
		return nil, err
	}
	return v.Nodes, nil
}

func (s *TargetService) SetNodeScheduling(ctx context.Context, targetID, nodeID, op string) (*NodeInfo, error) {
	var cordoned, draining bool
	switch op {
	case "cordon":
		cordoned = true
	case "uncordon":
	case "drain":
		cordoned, draining = true, true
	default:
		return nil, invalidArgument("op", errors.New("unknown node operation"))
	}
	var out *NodeInfo
	err := s.manageTx(ctx, func(q *sqlc.Queries, tx pgx.Tx, sc tenantScope) error {
		n, err := q.SetNodeScheduling(ctx, sqlc.SetNodeSchedulingParams{
			TenantID: sc.tenantID, TargetID: targetID, ID: nodeID, Cordoned: cordoned, Draining: draining,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("node")
		}
		if err != nil {
			return err
		}
		drained := 0
		if op == "drain" {
			instances, err := q.ListInstancesToDrain(ctx, sqlc.ListInstancesToDrainParams{TenantID: sc.tenantID, NodeID: text(nodeID)})
			if err != nil {
				return err
			}
			for _, inst := range instances {
				if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{
					TenantID: inst.TenantID, ID: inst.ID, DesiredState: string(domain.StateHibernated),
				}); err != nil {
					return err
				}
				if inst.State != string(domain.StateRunning) {
					continue
				}
				if _, _, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpHibernate, domain.StateHibernating, lifecycle.Actor{System: true}, ""); err != nil {
					if errors.Is(err, domain.ErrOperationInProgress) {
						continue
					}
					return err
				}
				drained++
			}
		}
		node := newNodeInfo(n, domain.NodeStatus(timePtr(n.LastHeartbeatAt), s.clock.Now()))
		out = &node
		return s.audit.Record(ctx, q, audit.Entry{
			Action: op + "Node", ResourceType: "node", ResourceID: nodeID, Params: map[string]any{"target_id": targetID, "instances_started": drained},
		})
	})
	return out, err
}

func (s *TargetService) DeleteNode(ctx context.Context, targetID, nodeID string) error {
	return s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		if _, err := q.GetTargetNode(ctx, sqlc.GetTargetNodeParams{TenantID: sc.tenantID, TargetID: targetID, ID: nodeID}); errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("node")
		} else if err != nil {
			return err
		}
		n, err := q.DeleteTargetNode(ctx, sqlc.DeleteTargetNodeParams{TenantID: sc.tenantID, TargetID: targetID, ID: nodeID})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.New(errs.CodeInvalidState, "delete or purge instances on this node first").WithDetails(map[string]any{"instances": true})
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "deleteTargetNode", ResourceType: "node", ResourceID: nodeID, Params: map[string]any{"target_id": targetID}})
	})
}

type tenantScope struct {
	tenantID string
	userID   string
}

func (s *TargetService) manage(ctx context.Context, fn func(q *sqlc.Queries, sc tenantScope) error) error {
	return s.manageTx(ctx, func(q *sqlc.Queries, _ pgx.Tx, sc tenantScope) error { return fn(q, sc) })
}

func (s *TargetService) manageTx(ctx context.Context, fn func(q *sqlc.Queries, tx pgx.Tx, sc tenantScope) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, authz.TargetManage); err != nil {
		return err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	if sc.TenantID == ids.PoolTenant {
		// 资源池节点承载多租户实例，排空/移除须切平台作用域（仅超管可进资源池租户）。
		scope.Platform = true
	}
	if err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		return fn(q, tx, tenantScope{tenantID: sc.TenantID, userID: p.UserID})
	}); err != nil {
		return fmt.Errorf("target: %w", err)
	}
	return nil
}

func labelsJSON(labels map[string]string) ([]byte, error) {
	if labels == nil {
		labels = map[string]string{}
	}
	if len(labels) > 50 {
		return nil, invalidArgument("labels", errors.New("at most 50 labels"))
	}
	for k, v := range labels {
		if k == "" || len(k) > 63 || len(v) > 255 || strings.ContainsAny(k, " \t\n") {
			return nil, invalidArgument("labels", fmt.Errorf("invalid label %q", k))
		}
	}
	return json.Marshal(labels)
}
