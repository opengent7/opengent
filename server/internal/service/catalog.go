package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// CatalogService 管理 Agent 目录与 Runtime 版本（需求文档 §9；M1a 任务 B7）。
// 读取对所有已登录用户开放；写操作只允许超级管理员。目录是平台级资源，没有租户作用域。
type CatalogService struct {
	store Store
	audit *audit.Recorder
	clock clock.Clock
	// onRuntimePublished 在 Runtime 版本发布（提交后）调用：为自动重建的自定义镜像排队构建（CI5）。
	onRuntimePublished func(ctx context.Context, rv sqlc.RuntimeVersion)
	// artifactObjects 与 enqueueArtifacts 是 Agent 制品的对象存储与"立即拉取"（SetArtifactStorage；未配置对象存储时为 nil）。
	artifactObjects  ArtifactObjects
	enqueueArtifacts func(context.Context) error
}

// SetRuntimePublishedHook 在应用组装时设置 Runtime 版本发布后的回调（失败只影响自动重建，由调用方记录）。
func (s *CatalogService) SetRuntimePublishedHook(fn func(ctx context.Context, rv sqlc.RuntimeVersion)) {
	s.onRuntimePublished = fn
}

// NewCatalogService 创建 CatalogService。
func NewCatalogService(s Store, rec *audit.Recorder, c clock.Clock) *CatalogService {
	return &CatalogService{store: s, audit: rec, clock: c}
}

// ErrNoDefaultRuntime 表示尚未设置默认 Runtime 版本。
var ErrNoDefaultRuntime = errs.New(errs.CodeInvalidState, "no default runtime version is configured")

// ListAgents 返回 Agent 目录。
func (s *CatalogService) ListAgents(ctx context.Context) ([]sqlc.AgentDefinition, error) {
	out, err := s.store.Queries().ListAgentDefinitions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list agents: %w", err)
	}
	return out, nil
}

// GetAgent 按 key 或 ID 返回 Agent 定义。
func (s *CatalogService) GetAgent(ctx context.Context, ref string) (sqlc.AgentDefinition, error) {
	a, err := s.store.Queries().GetAgentDefinition(ctx, ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, errs.NotFound("agent")
	}
	if err != nil {
		return a, fmt.Errorf("get agent %q: %w", ref, err)
	}
	return a, nil
}

// AgentUpdate 是 Agent 定义的可修改字段；nil 表示不修改。
type AgentUpdate struct {
	DisplayName      *string
	EnabledByDefault *bool
}

// UpdateAgent 修改 Agent 定义（超级管理员）。
func (s *CatalogService) UpdateAgent(ctx context.Context, ref string, in AgentUpdate) (sqlc.AgentDefinition, error) {
	var out sqlc.AgentDefinition
	arg := sqlc.UpdateAgentDefinitionParams{}
	changed := map[string]any{}
	if in.DisplayName != nil {
		name, err := domain.NormalizeName(*in.DisplayName)
		if err != nil {
			return out, invalidArgument("display_name", err)
		}
		arg.DisplayName, changed["display_name"] = text(name), name
	}
	if in.EnabledByDefault != nil {
		arg.EnabledByDefault, changed["enabled_by_default"] = pgtype.Bool{Bool: *in.EnabledByDefault, Valid: true}, *in.EnabledByDefault
	}
	err := s.manage(ctx, func(q *sqlc.Queries) error {
		a, err := agentByRef(ctx, q, ref)
		if err != nil {
			return err
		}
		if a.Kind == domain.AgentKindACP && in.EnabledByDefault != nil && *in.EnabledByDefault {
			return invalidArgument("enabled_by_default", domain.ErrACPEnabledByDefault)
		}
		arg.ID = a.ID
		if out, err = q.UpdateAgentDefinition(ctx, arg); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "updateAgent", ResourceType: "agent", ResourceID: a.ID, Params: changed})
	})
	return out, err
}

// AgentVersionView 是 Agent 版本及其所属 Agent 的 key 与制品（PRD §9.3）。
type AgentVersionView struct {
	sqlc.AgentVersion
	AgentKey  string
	Artifacts []sqlc.AgentArtifact
}

// ListAgentVersions 返回 Agent 的版本。
func (s *CatalogService) ListAgentVersions(ctx context.Context, ref string) ([]AgentVersionView, error) {
	a, err := s.GetAgent(ctx, ref)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.Queries().ListAgentVersions(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("list versions of %s: %w", a.Key, err)
	}
	artifacts, err := s.store.Queries().ListAgentArtifactsByAgent(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("list artifacts of %s: %w", a.Key, err)
	}
	byVersion := map[string][]sqlc.AgentArtifact{}
	for _, it := range artifacts {
		byVersion[it.AgentVersionID] = append(byVersion[it.AgentVersionID], it)
	}
	out := make([]AgentVersionView, 0, len(rows))
	for _, r := range rows {
		out = append(out, AgentVersionView{AgentVersion: r, AgentKey: a.Key, Artifacts: byVersion[r.ID]})
	}
	return out, nil
}

// CreateAgentVersionInput 是登记 Agent 版本的参数。
type CreateAgentVersionInput struct {
	Version           string
	CompatibleRuntime string
	// Packages 是 ACP 版本固定的制品（内置 Agent 必须为空）。
	Packages domain.AgentPackages
}

// CreateAgentVersion 登记 Agent 版本（超级管理员），初始状态 discovered。ACP 版本必须固定制品（M6 A1）。
func (s *CatalogService) CreateAgentVersion(ctx context.Context, ref string, in CreateAgentVersionInput) (*AgentVersionView, error) {
	version := in.Version
	if err := domain.ValidateVersion(version); err != nil {
		return nil, invalidArgument("version", err)
	}
	if len(in.CompatibleRuntime) > 128 {
		return nil, invalidArgument("compatible_runtime", errors.New("compatible_runtime is too long"))
	}
	var out *AgentVersionView
	err := s.manage(ctx, func(q *sqlc.Queries) error {
		a, err := agentByRef(ctx, q, ref)
		if err != nil {
			return err
		}
		spec, err := ACPSpecOf(a)
		if err != nil {
			return err
		}
		pkgs, err := domain.NormalizeAgentPackages(a.Kind, spec, version, in.Packages)
		if err != nil {
			return invalidArgument("packages", err)
		}
		raw := []byte("[]")
		if !pkgs.Empty() {
			if raw, err = json.Marshal(pkgs); err != nil {
				return err
			}
		}
		v, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
			ID: ids.New(ids.AgentVersion), AgentID: a.ID, Version: version,
			CompatibleRuntime: strings.TrimSpace(in.CompatibleRuntime), Packages: raw,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "version already exists")
		}
		if err != nil {
			return err
		}
		out = &AgentVersionView{AgentVersion: v, AgentKey: a.Key}
		params := map[string]any{"agent": a.Key, "version": version}
		if pkgs.NPM != "" {
			params["npm"] = pkgs.NPM
		}
		if len(pkgs.Binary) > 0 {
			platforms := make([]string, 0, len(pkgs.Binary))
			for p := range pkgs.Binary {
				platforms = append(platforms, p)
			}
			slices.Sort(platforms)
			params["binary_platforms"] = platforms
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createAgentVersion", ResourceType: "agent_version", ResourceID: v.ID, Params: params,
		})
	})
	return out, err
}

// ACPSpecOf 解析 ACP 条目的 acp 列；内置 Agent 返回 nil。
func ACPSpecOf(a sqlc.AgentDefinition) (*domain.ACPSpec, error) {
	if a.Kind != domain.AgentKindACP || len(a.Acp) == 0 {
		return nil, nil
	}
	var spec domain.ACPSpec
	if err := json.Unmarshal(a.Acp, &spec); err != nil {
		return nil, fmt.Errorf("decode acp spec of %s: %w", a.Key, err)
	}
	return &spec, nil
}

// PackagesOf 解析版本的制品；内置 Agent 的旧记录为 "[]"，返回空值。
func PackagesOf(v sqlc.AgentVersion) (domain.AgentPackages, error) {
	var out domain.AgentPackages
	if len(v.Packages) == 0 || v.Packages[0] != '{' {
		return out, nil
	}
	if err := json.Unmarshal(v.Packages, &out); err != nil {
		return out, fmt.Errorf("decode packages of %s: %w", v.ID, err)
	}
	return out, nil
}

// AgentVersionOp 是版本操作的参数：Channel 用于 publish，Reason 用于 block。
type AgentVersionOp struct {
	Op      string
	Channel string
	Reason  string
}

// ChangeAgentVersion 执行 verify / publish / deprecate / block（超级管理员）。
func (s *CatalogService) ChangeAgentVersion(ctx context.Context, ref, version string, in AgentVersionOp) (*AgentVersionView, error) {
	if in.Op == "publish" {
		if err := domain.ValidateChannel(in.Channel); err != nil {
			return nil, invalidArgument("channel", err)
		}
	}
	reason := strings.TrimSpace(in.Reason)
	if in.Op == "block" && reason == "" {
		return nil, invalidArgument("reason", domain.ErrBlockReasonRequired)
	}
	var out *AgentVersionView
	autoFetched := false
	err := s.manage(ctx, func(q *sqlc.Queries) error {
		a, err := agentByRef(ctx, q, ref)
		if err != nil {
			return err
		}
		v, err := q.GetAgentVersion(ctx, sqlc.GetAgentVersionParams{AgentID: a.ID, Version: version})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("agent version")
		}
		if err != nil {
			return err
		}
		next, err := domain.NextAgentVersionStatus(v.Status, in.Op)
		if err != nil {
			return errs.Wrap(errs.CodeInvalidState, "version is "+v.Status, err).WithDetails(map[string]any{"status": v.Status})
		}
		arg := sqlc.UpdateAgentVersionStatusParams{ID: v.ID, Status: next, Channel: v.Channel, BlockedReason: v.BlockedReason}
		switch in.Op {
		case "publish":
			arg.Channel, arg.ReleasedAt = text(in.Channel), ts(s.clock.Now())
		case "block":
			arg.BlockedReason = reason
		}
		updated, err := q.UpdateAgentVersionStatus(ctx, arg)
		if err != nil {
			return err
		}
		params := map[string]any{"agent": a.Key, "version": version, "from": v.Status, "to": next, "channel": in.Channel, "reason": reason}
		if in.Op == "publish" {
			// 平台开关 auto_fetch_on_publish（待确认第 252 项）：还没有就绪制品的平台自动拉取。
			if autoFetched, err = s.autoFetchOnPublish(ctx, q, a, updated); err != nil {
				return err
			}
			params["auto_fetch_artifacts"] = autoFetched
		}
		artifacts, err := q.ListAgentArtifacts(ctx, v.ID)
		if err != nil {
			return err
		}
		out = &AgentVersionView{AgentVersion: updated, AgentKey: a.Key, Artifacts: artifacts}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: in.Op + "AgentVersion", ResourceType: "agent_version", ResourceID: v.ID, Params: params,
		})
	})
	if err == nil && autoFetched && s.enqueueArtifacts != nil {
		if err := s.enqueueArtifacts(ctx); err != nil {
			slog.WarnContext(ctx, "enqueue agent artifact fetch", "error", err)
		}
	}
	return out, err
}

// RuntimeVersionView adds the latest automatic verification to catalog metadata.
type RuntimeVersionView struct {
	sqlc.RuntimeVersion
	LatestVerification *sqlc.RuntimeVerification
}

func (s *CatalogService) runtimeView(ctx context.Context, rv sqlc.RuntimeVersion, err error) (RuntimeVersionView, error) {
	out := RuntimeVersionView{RuntimeVersion: rv}
	if err != nil {
		return out, err
	}
	v, err := s.store.Queries().GetLatestRuntimeVerification(ctx, rv.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("get latest verification of runtime %s: %w", rv.ID, err)
	}
	out.LatestVerification = &v
	return out, nil
}

// ListRuntimes returns Runtime versions with their latest verification summary.
func (s *CatalogService) ListRuntimes(ctx context.Context) ([]RuntimeVersionView, error) {
	rows, err := s.store.Queries().ListRuntimeVersions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list runtimes: %w", err)
	}
	out := make([]RuntimeVersionView, 0, len(rows))
	for _, row := range rows {
		v, err := s.runtimeView(ctx, row, nil)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// DefaultRuntime 返回新实例使用的默认 Runtime 版本（实例创建时调用，M1a 任务 B5）。
func (s *CatalogService) DefaultRuntime(ctx context.Context) (sqlc.RuntimeVersion, error) {
	rv, err := s.store.Queries().GetDefaultRuntimeVersion(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return rv, ErrNoDefaultRuntime
	}
	if err != nil {
		return rv, fmt.Errorf("get default runtime: %w", err)
	}
	return rv, nil
}

// CreateRuntimeInput 是登记 Runtime 版本的参数。
type CreateRuntimeInput struct {
	Version             string
	Image               string
	T3Version           string
	RuntimeAgentVersion string
	MinClientVersion    string
	AgentConstraints    map[string]string
	// Features 是镜像声明的可选能力（domain.RuntimeFeatures）。
	Features []string
}

// CreateRuntime 登记 Runtime 版本（超级管理员），初始状态 testing。
func (s *CatalogService) CreateRuntime(ctx context.Context, in CreateRuntimeInput) (RuntimeVersionView, error) {
	var out sqlc.RuntimeVersion
	features, err := domain.NormalizeRuntimeFeatures(in.Features)
	if err != nil {
		return RuntimeVersionView{}, invalidArgument("features", err)
	}
	if err := domain.ValidateVersion(in.Version); err != nil {
		return RuntimeVersionView{}, invalidArgument("version", err)
	}
	if err := domain.ValidateImageRef(in.Image); err != nil {
		return RuntimeVersionView{}, invalidArgument("image", err)
	}
	if err := domain.ValidateVersion(in.T3Version); err != nil {
		return RuntimeVersionView{}, invalidArgument("t3_version", err)
	}
	for field, v := range map[string]string{"runtime_agent_version": in.RuntimeAgentVersion, "min_client_version": in.MinClientVersion} {
		if v != "" {
			if err := domain.ValidateVersion(v); err != nil {
				return RuntimeVersionView{}, invalidArgument(field, err)
			}
		}
	}
	if in.AgentConstraints == nil {
		in.AgentConstraints = map[string]string{}
	}
	constraints, err := json.Marshal(in.AgentConstraints)
	if err != nil {
		return RuntimeVersionView{}, err
	}
	err = s.manage(ctx, func(q *sqlc.Queries) error {
		for key := range in.AgentConstraints {
			_, err := q.GetAgentDefinition(ctx, key)
			if errors.Is(err, pgx.ErrNoRows) {
				return invalidArgument("agent_constraints", fmt.Errorf("unknown agent %q", key))
			}
			if err != nil {
				return fmt.Errorf("get constrained agent %q: %w", key, err)
			}
		}
		out, err = q.CreateRuntimeVersion(ctx, sqlc.CreateRuntimeVersionParams{
			ID: ids.New(ids.RuntimeVersion), Version: in.Version, ImageRef: in.Image, T3Version: in.T3Version,
			RuntimeAgentVersion: in.RuntimeAgentVersion, MinClientVersion: in.MinClientVersion, AgentConstraints: constraints,
			Features: features,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "runtime version already exists")
		}
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createRuntime", ResourceType: "runtime_version", ResourceID: out.ID,
			Params: map[string]any{"version": in.Version, "image": in.Image},
		})
	})
	return s.runtimeView(ctx, out, err)
}

// ChangeRuntime 执行 publish / set-default / deprecate / block（超级管理员）。
func (s *CatalogService) ChangeRuntime(ctx context.Context, ref, op, reason string, force ...bool) (RuntimeVersionView, error) {
	var out sqlc.RuntimeVersion
	reason = strings.TrimSpace(reason)
	if op == "block" && reason == "" {
		return RuntimeVersionView{}, invalidArgument("reason", domain.ErrBlockReasonRequired)
	}
	action := map[string]string{"publish": "publishRuntime", "set-default": "setDefaultRuntime", "deprecate": "deprecateRuntime", "block": "blockRuntime"}[op]
	err := s.manage(ctx, func(q *sqlc.Queries) error {
		rv, err := q.GetRuntimeVersion(ctx, ref)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("runtime version")
		}
		if err != nil {
			return err
		}
		invalid := func(err error) error {
			return errs.Wrap(errs.CodeInvalidState, err.Error(), err).WithDetails(map[string]any{"status": rv.Status})
		}
		if op == "set-default" {
			if out, err = setDefaultRuntime(ctx, q, rv, RuntimeVerificationOverride{Force: len(force) > 0 && force[0], Reason: reason}); err != nil {
				return err
			}
		} else {
			next, err := domain.NextRuntimeStatus(rv.Status, op, rv.IsDefault)
			if err != nil {
				return invalid(err)
			}
			blocked := rv.BlockedReason
			if op == "block" {
				blocked = reason
			}
			if out, err = q.UpdateRuntimeVersionStatus(ctx, sqlc.UpdateRuntimeVersionStatusParams{
				ID: rv.ID, Status: next, BlockedReason: blocked,
			}); err != nil {
				return err
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "runtime_version", ResourceID: rv.ID,
			Params: map[string]any{"version": rv.Version, "from": rv.Status, "to": out.Status, "reason": reason, "force": len(force) > 0 && force[0]},
		})
	})
	if err == nil && op == "publish" && s.onRuntimePublished != nil {
		s.onRuntimePublished(ctx, out)
	}
	return s.runtimeView(ctx, out, err)
}

// manage 校验超级管理员身份后在事务中执行目录写操作。
func (s *CatalogService) manage(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, authz.PlatformManageCatalog); err != nil {
		return err
	}
	if err := s.store.WithTx(ctx, fn); err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	return nil
}

func agentByRef(ctx context.Context, q *sqlc.Queries, ref string) (sqlc.AgentDefinition, error) {
	a, err := q.GetAgentDefinition(ctx, ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, errs.NotFound("agent")
	}
	if err != nil {
		return a, fmt.Errorf("get agent %q: %w", ref, err)
	}
	return a, nil
}

// setDefaultRuntime is shared by direct catalog changes and rollout creation in their business transaction.
func setDefaultRuntime(ctx context.Context, q *sqlc.Queries, rv sqlc.RuntimeVersion, override RuntimeVerificationOverride) (sqlc.RuntimeVersion, error) {
	if rv.Status != domain.RuntimePublished {
		return rv, errs.Wrap(errs.CodeInvalidState, domain.ErrInvalidVersionOperation.Error(), domain.ErrInvalidVersionOperation).WithDetails(map[string]any{"status": rv.Status})
	}
	if err := requireRuntimeVerification(ctx, q, rv.ID, override); err != nil {
		return rv, err
	}
	if err := q.ClearDefaultRuntimeVersion(ctx); err != nil {
		return rv, fmt.Errorf("clear default runtime: %w", err)
	}
	out, err := q.SetDefaultRuntimeVersion(ctx, rv.ID)
	if err != nil {
		return out, fmt.Errorf("set default runtime %s: %w", rv.ID, err)
	}
	return out, nil
}

// RuntimeVerificationOverride explicitly bypasses the verification gate for a reviewed reason.
type RuntimeVerificationOverride struct {
	Force  bool
	Reason string
}

func requireRuntimeVerification(ctx context.Context, q *sqlc.Queries, runtimeID string, in RuntimeVerificationOverride) error {
	if in.Force {
		if strings.TrimSpace(in.Reason) == "" || utf8.RuneCountInString(in.Reason) > 500 {
			return invalidArgument("reason", errors.New("force requires a non-empty reason of at most 500 characters"))
		}
		return nil
	}
	latest, err := q.GetLatestRuntimeVerification(ctx, runtimeID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && latest.Status != "passed") {
		return errs.New(errs.CodeInvalidState, "the runtime version's latest verification must pass before release")
	}
	if err != nil {
		return fmt.Errorf("get latest verification of runtime %s: %w", runtimeID, err)
	}
	return nil
}
