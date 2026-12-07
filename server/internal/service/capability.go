package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// GitFetcher 拉取 Git 来源的包（*capability.Fetcher 满足）。
type GitFetcher interface {
	Fetch(ctx context.Context, src capability.GitSource, agent string) (capability.Files, string, error)
}

// CapabilityService 管理 Skill、MCP Server 与 Agent 插件（需求文档 §9.8；M1b S1，D-033）：租户公用 / 项目自用条目
// （插件只有租户公用）、版本包、下发方式与成员的实例开关，并生成实例同步所需的配置。
type CapabilityService struct {
	store     Store
	audit     *audit.Recorder
	box       *secret.Box
	git       GitFetcher
	sync      CapabilitySyncer
	egress    EgressAllower
	mcpTester MCPServerTester
	logger    *slog.Logger
}

// NewCapabilityService 创建 CapabilityService。
func NewCapabilityService(s Store, rec *audit.Recorder, box *secret.Box, git GitFetcher, logger *slog.Logger) *CapabilityService {
	return &CapabilityService{store: s, audit: rec, box: box, git: git, logger: logger}
}

// capAccess 是调用者对条目的可见与维护范围。
type capAccess struct {
	tenantID    string
	tx          pgx.Tx
	p           authz.Principal
	actorRole   string
	tenantAdmin bool
	roles       map[string]string
}

func (s *CapabilityService) withAccess(ctx context.Context, fn func(q *sqlc.Queries, a capAccess) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return err
	}
	return s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		a := capAccess{tenantID: sc.TenantID, tx: tx, p: p, actorRole: sc.ActorRole(), tenantAdmin: authz.CanTenant(p, authz.CapabilityManage) == nil, roles: map[string]string{}}
		rows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: sc.TenantID, UserID: p.UserID})
		if err != nil {
			return err
		}
		for _, r := range rows {
			a.roles[r.ProjectID] = r.Role
		}
		return fn(q, a)
	})
}

// visible 判定条目元数据对调用者是否可见：租户管理员看到全部；其他人看到租户公用条目与所在项目的项目自用条目，
// 被拉黑的条目只对能维护它的人可见。
func (a capAccess) visible(scope, projectID, status string) bool {
	if a.tenantAdmin {
		return true
	}
	if scope == "project" && a.roles[projectID] == "" {
		return false
	}
	if status == domain.CapabilityBlocked {
		return scope == "project" && a.roles[projectID] == authz.ProjectAdmin
	}
	return true
}

// canManage 判定调用者能否维护某个层级的条目：租户公用由租户管理员，项目自用由租户管理员或该项目的项目管理员。
func (a capAccess) canManage(scope, projectID string) error {
	if scope == "tenant" {
		return authz.CanTenant(a.p, authz.CapabilityManage)
	}
	return authz.CanProject(a.p, a.roles[projectID], authz.ProjectManageCapabilities)
}

// capModes 是条目在租户层与某个项目层的下发方式。
type capModes map[string]domain.CapabilityModes

// capProjectModes 是调用者各项目中的条目下发方式。租户层只保存一份，避免项目数与租户条目数相乘的复制。
type capProjectModes struct {
	tenant   capModes
	projects map[string]capModes
}

func (m capProjectModes) get(projectID, key string) domain.CapabilityModes {
	out := m.tenant[key]
	project := m.projects[projectID][key]
	out.Project = project.Project
	return out
}

func capKey(typ, id string) string { return typ + ":" + id }

// loadModes 读取租户层与 projectID 项目层的下发方式。
func loadModes(ctx context.Context, q *sqlc.Queries, tenantID, projectID string) (capModes, error) {
	rows, err := q.ListCapabilityAssignments(ctx, sqlc.ListCapabilityAssignmentsParams{TenantID: tenantID, ProjectID: projectID})
	if err != nil {
		return nil, err
	}
	out := capModes{}
	for _, r := range rows {
		m := out[capKey(r.CapabilityType, r.CapabilityID)]
		switch r.ProjectID {
		case "":
			m.Tenant = r.Mode
		case projectID:
			m.Project = r.Mode
		}
		out[capKey(r.CapabilityType, r.CapabilityID)] = m
	}
	return out, nil
}

// loadMemberProjectModes 读取普通调用者有权访问项目中的下发方式。租户管理员不需要这些数据，因为其管理
// 视图始终能看到全部条目。
func loadMemberProjectModes(ctx context.Context, q *sqlc.Queries, a capAccess, projectID string) (capProjectModes, error) {
	out := capProjectModes{tenant: capModes{}, projects: map[string]capModes{}}
	if a.tenantAdmin {
		return out, nil
	}
	projectIDs := make([]string, 0, len(a.roles))
	if projectID != "" {
		projectIDs = append(projectIDs, projectID)
	} else {
		for id := range a.roles {
			projectIDs = append(projectIDs, id)
		}
		slices.Sort(projectIDs)
	}
	if len(projectIDs) == 0 {
		return out, nil
	}
	rows, err := q.ListCapabilityAssignmentsForProjects(ctx, sqlc.ListCapabilityAssignmentsForProjectsParams{
		TenantID: a.tenantID, ProjectIds: projectIDs,
	})
	if err != nil {
		return capProjectModes{}, err
	}
	for _, id := range projectIDs {
		out.projects[id] = capModes{}
	}
	for _, r := range rows {
		key := capKey(r.CapabilityType, r.CapabilityID)
		if r.ProjectID == "" {
			m := out.tenant[key]
			m.Tenant = r.Mode
			out.tenant[key] = m
			continue
		}
		m := out.projects[r.ProjectID][key]
		m.Project = r.Mode
		out.projects[r.ProjectID][key] = m
	}
	return out, nil
}

// capabilityVisible 将条目本身的可见规则与项目下发方式合并。没有项目筛选时，只要条目在调用者任一项目中
// 可用即可见；项目管理员仍可在其管理范围看到已停用条目。租户管理员始终使用完整管理视图。
func (a capAccess) capabilityVisible(e domain.CapabilityEntry, id, projectID string, byProject capProjectModes) bool {
	if !a.visible(e.Scope, e.ProjectID, e.Status) {
		return false
	}
	if a.tenantAdmin || e.Scope == "project" {
		return true
	}
	visibleIn := func(pid string) bool {
		return domain.MemberVisibleInProject(e, pid, byProject.get(pid, capKey(e.Type, id)), a.roles[pid] == authz.ProjectAdmin)
	}
	if projectID != "" {
		return visibleIn(projectID)
	}
	for pid := range byProject.projects {
		if visibleIn(pid) {
			return true
		}
	}
	return false
}

// ownMode 返回条目在列表中显示的下发方式：指定项目时为该项目生效的方式；否则为条目所在层级的方式。
func ownMode(e domain.CapabilityEntry, projectID string, m domain.CapabilityModes) string {
	if projectID != "" {
		return domain.EffectiveMode(e, projectID, m)
	}
	if e.Scope == "project" {
		return domain.EffectiveMode(e, e.ProjectID, m)
	}
	return domain.EffectiveMode(e, "", domain.CapabilityModes{Tenant: m.Tenant})
}

// newEntryChecks 校验新条目的公共字段并检查维护权限。
func newEntryChecks(ctx context.Context, q *sqlc.Queries, a capAccess, scope, projectID, name, desc string) error {
	switch {
	case scope != "tenant" && scope != "project":
		return invalidArgument("scope", errors.New("must be tenant or project"))
	case scope == "project" && projectID == "":
		return invalidArgument("project_id", errors.New("is required for project capabilities"))
	case scope == "tenant" && projectID != "":
		return invalidArgument("project_id", errors.New("is only for project capabilities"))
	case !domain.ValidCapabilityName(name):
		return invalidArgument("name", errors.New("must be 1-64 lower-case letters, digits or '-'"))
	case utf8.RuneCountInString(desc) > 500:
		return invalidArgument("description", errors.New("must be at most 500 characters"))
	}
	if scope == "project" {
		if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
			return err
		}
	}
	return a.canManage(scope, projectID)
}

func validMode(m string) (string, error) {
	switch m {
	case "":
		return "", nil
	case domain.ModeDefault, domain.ModeOptional:
		return m, nil
	}
	return "", invalidArgument("mode", errors.New("must be default or optional"))
}

// setOwnMode 保存新条目在所在层级的下发方式（缺省值不保存）。
func setOwnMode(ctx context.Context, q *sqlc.Queries, tenantID, typ, id, projectID, mode string) error {
	if mode == "" || mode == domain.DefaultMode(typ) {
		return nil
	}
	return q.UpsertCapabilityAssignment(ctx, sqlc.UpsertCapabilityAssignmentParams{
		TenantID: tenantID, ProjectID: projectID, CapabilityType: typ, CapabilityID: id, Mode: mode,
	})
}

// statusChange 校验状态修改：拉黑与解除拉黑只有租户管理员可以操作（需求文档 §9.8"拉黑"）。
func statusChange(a capAccess, current string, next *string) error {
	if next == nil {
		return nil
	}
	switch *next {
	case domain.CapabilityActive, domain.CapabilityDisabled, domain.CapabilityBlocked:
	default:
		return invalidArgument("status", errors.New("must be active, disabled or blocked"))
	}
	if (*next == domain.CapabilityBlocked || current == domain.CapabilityBlocked) && *next != current && !a.tenantAdmin {
		return errs.New(errs.CodePermissionDenied, "only tenant admins can block or unblock a capability").
			WithDetails(map[string]any{"action": "capability.block"})
	}
	return nil
}

// referencedSecret 校验条目引用的密钥：必须是 env / file 类型；租户公用条目只能引用对全部项目开放的租户级密钥，
// 项目自用条目还可以引用本项目可用的租户级密钥与本项目的项目级密钥。
func referencedSecret(ctx context.Context, q *sqlc.Queries, tenantID, scope, projectID, secretID string) (sqlc.Secret, error) {
	sec, err := q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: tenantID, ID: secretID})
	bad := invalidArgument("secret_id", fmt.Errorf("secret %s cannot be used here", secretID))
	if errors.Is(err, pgx.ErrNoRows) {
		return sec, bad
	}
	if err != nil {
		return sec, err
	}
	if sec.Type == domain.SecretTypeAPIKey {
		return sec, bad
	}
	switch {
	case sec.Scope == domain.SecretScopeTenant && scope == "tenant" && len(sec.AllowedProjectIds) == 0:
	case sec.Scope == domain.SecretScopeTenant && scope == "project" && domain.ProjectAllowed(sec.AllowedProjectIds, projectID):
	case sec.Scope == domain.SecretScopeProject && scope == "project" && sec.ProjectID == projectID:
	default:
		return sec, bad
	}
	return sec, nil
}

// gitToken 解密拉取私有仓库用的令牌：调用者必须能看到该密钥，且它对条目所在层级可用（不接受他人的成员级密钥）。
func (s *CapabilityService) gitToken(ctx context.Context, q *sqlc.Queries, a capAccess, scope, projectID, secretID string) (string, error) {
	if secretID == "" {
		return "", nil
	}
	sec, err := q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: a.tenantID, ID: secretID})
	usable := err == nil && sec.Type != domain.SecretTypeAPIKey && (sec.Scope == domain.SecretScopeTenant && (scope == "tenant" || domain.ProjectAllowed(sec.AllowedProjectIds, projectID)) ||
		sec.Scope == domain.SecretScopeProject && scope == "project" && sec.ProjectID == projectID ||
		sec.Scope == domain.SecretScopeUser && sec.OwnerID == a.p.UserID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !usable) {
		return "", invalidArgument("secret_id", errors.New("the secret cannot be used for this repository"))
	}
	if err != nil {
		return "", err
	}
	v, err := s.box.Open(sec.ValueEnc, secretPurpose(sec.TenantID, sec.ID))
	if err != nil {
		return "", fmt.Errorf("decrypt secret %s: %w", sec.ID, err)
	}
	return string(v), nil
}

// PackageInput 是新版本的内容：Zip 或 Git 二选一。
type PackageInput struct {
	Zip []byte
	Git *GitPackageInput
}

// GitPackageInput 是 Git 来源。
type GitPackageInput struct {
	URL, Ref, Commit, Path, Plugin, SecretID string
}

// packageSource 是保存在版本中的来源（不含令牌）。
type packageSource struct {
	Type   string `json:"type"`
	URL    string `json:"url,omitempty"`
	Ref    string `json:"ref,omitempty"`
	Commit string `json:"commit,omitempty"`
	Path   string `json:"path,omitempty"`
	Plugin string `json:"plugin,omitempty"`
}

// loadPackage 读取上传的 zip 或从 Git 拉取（在数据库事务之外进行），去掉包装目录（以 marker 判断）。
func (s *CapabilityService) loadPackage(ctx context.Context, in PackageInput, token, agent, marker string) (capability.Files, packageSource, string, error) {
	switch {
	case in.Git != nil && in.Zip != nil:
		return nil, packageSource{}, "", invalidArgument("body", errors.New("provide either a zip or a git source"))
	case in.Git != nil:
		g := in.Git
		if g.Plugin != "" && agent == "" {
			return nil, packageSource{}, "", invalidArgument("plugin", errors.New("is only for agent plugins"))
		}
		files, commit, err := s.git.Fetch(ctx, capability.GitSource{
			URL: g.URL, Ref: g.Ref, Commit: g.Commit, Path: g.Path, Plugin: g.Plugin, Token: token,
		}, agent)
		if err != nil {
			return nil, packageSource{}, "", packageErr(err)
		}
		return files.StripWrapper(marker), packageSource{Type: "git", URL: g.URL, Ref: g.Ref, Commit: g.Commit, Path: g.Path, Plugin: g.Plugin}, commit, nil
	case in.Zip != nil:
		files, err := capability.FromZip(in.Zip)
		if err != nil {
			return nil, packageSource{}, "", packageErr(err)
		}
		return files.StripWrapper(marker), packageSource{Type: "upload"}, "", nil
	}
	return nil, packageSource{}, "", invalidArgument("body", errors.New("a zip or a git source is required"))
}

func packageErr(err error) error {
	switch {
	case errors.Is(err, capability.ErrInvalidPackage):
		return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err)
	case errors.Is(err, capability.ErrFetch):
		return errs.Wrap(errs.CodeUnavailable, "could not fetch the git repository", err).WithDetails(map[string]any{"reason": err.Error()})
	}
	return err
}

// AssignmentView 是一个条目的下发方式。
type AssignmentView struct {
	Type, ID, Name, Scope string
	TenantMode            string
	ProjectMode           string
	Mode                  string
}

// capItem 是条目的公共信息。
type capItem struct {
	entry    domain.CapabilityEntry
	id, name string
	version  int32
}

// tenantItems 读取租户内全部条目（三类）。
func tenantItems(ctx context.Context, q *sqlc.Queries, tenantID string) ([]capItem, error) {
	var out []capItem
	skills, err := q.ListSkills(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	skillVersions, err := versionMap(q.SkillVersionNumbers(ctx, tenantID))
	if err != nil {
		return nil, err
	}
	for _, r := range skills {
		out = append(out, capItem{id: r.ID, name: r.Name, version: skillVersions[r.ID], entry: domain.CapabilityEntry{
			Type: domain.CapabilitySkill, Scope: r.Scope, ProjectID: r.ProjectID, Status: r.Status, Published: r.CurrentVersionID.Valid,
		}})
	}
	mcps, err := q.ListMcpServers(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, r := range mcps {
		out = append(out, capItem{id: r.ID, name: r.Name, version: r.ConfigVersion, entry: domain.CapabilityEntry{
			Type: domain.CapabilityMCP, Scope: r.Scope, ProjectID: r.ProjectID, Status: r.Status, Published: true,
		}})
	}
	plugins, err := q.ListAgentPlugins(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	pluginVersions, err := pluginVersionMap(q.PluginVersionNumbers(ctx, tenantID))
	if err != nil {
		return nil, err
	}
	for _, r := range plugins {
		out = append(out, capItem{id: r.ID, name: r.Name, version: pluginVersions[r.ID], entry: domain.CapabilityEntry{
			Type: domain.CapabilityPlugin, Scope: "tenant", Status: r.Status, Published: r.CurrentVersionID.Valid,
		}})
	}
	return out, nil
}

func versionMap(rows []sqlc.SkillVersionNumbersRow, err error) (map[string]int32, error) {
	out := map[string]int32{}
	for _, r := range rows {
		out[r.ID] = r.Version
	}
	return out, err
}

func pluginVersionMap(rows []sqlc.PluginVersionNumbersRow, err error) (map[string]int32, error) {
	out := map[string]int32{}
	for _, r := range rows {
		out[r.ID] = r.Version
	}
	return out, err
}

func findItem(items []capItem, typ, id string) (capItem, bool) {
	i := slices.IndexFunc(items, func(c capItem) bool { return c.entry.Type == typ && c.id == id })
	if i < 0 {
		return capItem{}, false
	}
	return items[i], true
}

// ListAssignments 返回下发方式：不指定项目时为租户公用条目的租户层（租户管理员）；指定项目时为该项目可见的全部条目
// （租户管理员或项目管理员）。
func (s *CapabilityService) ListAssignments(ctx context.Context, projectID string) ([]AssignmentView, error) {
	var out []AssignmentView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if err := s.assignmentAccess(ctx, q, a, projectID); err != nil {
			return err
		}
		items, err := tenantItems(ctx, q, a.tenantID)
		if err != nil {
			return err
		}
		modes, err := loadModes(ctx, q, a.tenantID, projectID)
		if err != nil {
			return err
		}
		for _, it := range items {
			if (projectID == "" && it.entry.Scope != "tenant") || (projectID != "" && it.entry.Scope == "project" && it.entry.ProjectID != projectID) {
				continue
			}
			out = append(out, assignmentView(it, projectID, modes[capKey(it.entry.Type, it.id)]))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list capability assignments: %w", err)
	}
	return out, nil
}

func assignmentView(it capItem, projectID string, m domain.CapabilityModes) AssignmentView {
	v := AssignmentView{Type: it.entry.Type, ID: it.id, Name: it.name, Scope: it.entry.Scope, ProjectMode: m.Project}
	if it.entry.Scope == "tenant" {
		v.TenantMode = m.Tenant
		if v.TenantMode == "" {
			v.TenantMode = domain.DefaultMode(it.entry.Type)
		}
	}
	if projectID == "" {
		v.ProjectMode = ""
	}
	v.Mode = ownMode(it.entry, projectID, m)
	return v
}

func (s *CapabilityService) assignmentAccess(ctx context.Context, q *sqlc.Queries, a capAccess, projectID string) error {
	if projectID == "" {
		return authz.CanTenant(a.p, authz.CapabilityManage)
	}
	if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
		return err
	}
	return authz.CanProject(a.p, a.roles[projectID], authz.ProjectManageCapabilities)
}

// AssignmentInput 是设置下发方式的参数。
type AssignmentInput struct {
	ProjectID, Type, ID, Mode string
}

// SetAssignment 设置下发方式（租户层或项目层），inherit 取消项目层覆盖。
func (s *CapabilityService) SetAssignment(ctx context.Context, in AssignmentInput) (AssignmentView, error) {
	var out AssignmentView
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		if err := s.assignmentAccess(ctx, q, a, in.ProjectID); err != nil {
			return err
		}
		items, err := tenantItems(ctx, q, a.tenantID)
		if err != nil {
			return err
		}
		it, ok := findItem(items, in.Type, in.ID)
		if !ok || (it.entry.Scope == "project" && it.entry.ProjectID != in.ProjectID) {
			return errs.NotFound("capability")
		}
		if err := domain.ValidAssignment(it.entry, in.ProjectID != "", in.Mode); err != nil {
			return invalidArgument("mode", err)
		}
		if in.Mode == domain.ModeInherit {
			err = q.DeleteCapabilityAssignment(ctx, sqlc.DeleteCapabilityAssignmentParams{
				TenantID: a.tenantID, ProjectID: in.ProjectID, CapabilityType: in.Type, CapabilityID: in.ID,
			})
		} else {
			err = q.UpsertCapabilityAssignment(ctx, sqlc.UpsertCapabilityAssignmentParams{
				TenantID: a.tenantID, ProjectID: in.ProjectID, CapabilityType: in.Type, CapabilityID: in.ID, Mode: in.Mode,
			})
		}
		if err != nil {
			return err
		}
		modes, err := loadModes(ctx, q, a.tenantID, in.ProjectID)
		if err != nil {
			return err
		}
		out = assignmentView(it, in.ProjectID, modes[capKey(in.Type, in.ID)])
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setCapabilityAssignment", ResourceType: "capability_assignment", ResourceID: in.ID,
			Params: map[string]any{"capability_type": in.Type, "capability_id": in.ID, "project_id": in.ProjectID, "mode": in.Mode},
		})
	})
	if err != nil {
		return AssignmentView{}, fmt.Errorf("set capability assignment: %w", err)
	}
	return out, nil
}

// InstanceCapability 是实例上的一个条目。
type InstanceCapability struct {
	Type, ID, Name, Source, Mode string
	Enabled, MemberSet           bool
	Version                      int32
}

// instanceCapabilities 计算实例可见的条目及是否启用（成员设置优先，否则跟随下发方式；需求文档 §9.8）。
func instanceCapabilities(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) ([]InstanceCapability, error) {
	items, err := tenantItems(ctx, q, inst.TenantID)
	if err != nil {
		return nil, err
	}
	modes, err := loadModes(ctx, q, inst.TenantID, inst.ProjectID)
	if err != nil {
		return nil, err
	}
	overrides, err := q.ListInstanceCapabilityOverrides(ctx, sqlc.ListInstanceCapabilityOverridesParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return nil, err
	}
	member := map[string]bool{}
	for _, o := range overrides {
		member[capKey(o.CapabilityType, o.CapabilityID)] = o.Enabled
	}
	out := []InstanceCapability{}
	for _, it := range items {
		key := capKey(it.entry.Type, it.id)
		m := modes[key]
		if !domain.InstanceVisible(it.entry, inst.ProjectID, m) {
			continue
		}
		var setting *bool
		if v, ok := member[key]; ok {
			setting = &v
		}
		out = append(out, InstanceCapability{
			Type: it.entry.Type, ID: it.id, Name: it.name, Source: it.entry.Scope,
			Mode: domain.EffectiveMode(it.entry, inst.ProjectID, m), Enabled: domain.InstanceEnabled(it.entry, inst.ProjectID, m, setting),
			MemberSet: setting != nil, Version: it.version,
		})
	}
	return out, nil
}

// InstanceCapabilityList 是实例上的条目，以及实例是否只保留平台托管条目（与同步计划的 managed_only 同一规则）。
type InstanceCapabilityList struct {
	Items       []InstanceCapability
	ManagedOnly bool
}

// instanceCapabilityList 计算实例的条目列表与仅托管标记。
func instanceCapabilityList(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (InstanceCapabilityList, error) {
	items, err := instanceCapabilities(ctx, q, inst)
	if err != nil {
		return InstanceCapabilityList{}, err
	}
	managedOnly, err := instanceManagedOnly(ctx, q, inst)
	if err != nil {
		return InstanceCapabilityList{}, err
	}
	return InstanceCapabilityList{Items: items, ManagedOnly: managedOnly}, nil
}

// ListInstance 返回实例可见的条目（实例所有者）。
func (s *CapabilityService) ListInstance(ctx context.Context, instanceID string) (InstanceCapabilityList, error) {
	var out InstanceCapabilityList
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		inst, err := ownerOfInstance(ctx, q, a.tenantID, instanceID, a.p)
		if err != nil {
			return err
		}
		out, err = instanceCapabilityList(ctx, q, inst)
		return err
	})
	if err != nil {
		return InstanceCapabilityList{}, fmt.Errorf("list instance capabilities: %w", err)
	}
	return out, nil
}

// InstanceToggle 是成员对一个条目的设置；Enabled 为 nil 表示恢复为下发方式的默认值。
type InstanceToggle struct {
	Type, ID string
	Enabled  *bool
}

// SetInstance 设置实例上的条目开关（实例所有者；只能设置可见的条目）。
func (s *CapabilityService) SetInstance(ctx context.Context, instanceID string, toggles []InstanceToggle) (InstanceCapabilityList, error) {
	var out InstanceCapabilityList
	err := s.withChange(ctx, instanceID, func(q *sqlc.Queries, a capAccess) error {
		inst, err := ownerOfInstance(ctx, q, a.tenantID, instanceID, a.p)
		if err != nil {
			return err
		}
		current, err := instanceCapabilities(ctx, q, inst)
		if err != nil {
			return err
		}
		params := make([]map[string]any, 0, len(toggles))
		for _, t := range toggles {
			if !slices.ContainsFunc(current, func(c InstanceCapability) bool { return c.Type == t.Type && c.ID == t.ID }) {
				return invalidArgument("items", fmt.Errorf("%s %s is not available to this instance", t.Type, t.ID))
			}
			if t.Enabled == nil {
				err = q.DeleteInstanceCapability(ctx, sqlc.DeleteInstanceCapabilityParams{
					TenantID: a.tenantID, InstanceID: inst.ID, CapabilityType: t.Type, CapabilityID: t.ID,
				})
			} else {
				err = q.UpsertInstanceCapability(ctx, sqlc.UpsertInstanceCapabilityParams{
					TenantID: a.tenantID, InstanceID: inst.ID, CapabilityType: t.Type, CapabilityID: t.ID, Enabled: *t.Enabled,
				})
			}
			if err != nil {
				return err
			}
			params = append(params, map[string]any{"type": t.Type, "id": t.ID, "enabled": t.Enabled})
		}
		if out, err = instanceCapabilityList(ctx, q, inst); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setInstanceCapabilities", ResourceType: "instance", ResourceID: inst.ID, Params: map[string]any{"items": params},
		})
	})
	if err != nil {
		return InstanceCapabilityList{}, fmt.Errorf("set instance capabilities: %w", err)
	}
	return out, nil
}
