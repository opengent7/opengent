package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func skillEntry(r sqlc.Skill) domain.CapabilityEntry {
	return domain.CapabilityEntry{Type: domain.CapabilitySkill, Scope: r.Scope, ProjectID: r.ProjectID, Status: r.Status, Published: r.CurrentVersionID.Valid}
}

func skillViews(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, rows []sqlc.Skill) ([]SkillView, error) {
	modes, err := loadModes(ctx, q, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	versions, err := versionMap(q.SkillVersionNumbers(ctx, tenantID))
	if err != nil {
		return nil, err
	}
	out := make([]SkillView, 0, len(rows))
	for _, r := range rows {
		out = append(out, newSkillView(r, ownMode(skillEntry(r), projectID, modes[capKey(domain.CapabilitySkill, r.ID)]), versions[r.ID]))
	}
	return out, nil
}

// ListSkills 返回调用者可见的 Skill；指定项目时只返回该项目中的条目，下发方式为该项目生效的方式。
func (s *CapabilityService) ListSkills(ctx context.Context, projectID string) ([]SkillView, error) {
	var out []SkillView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if projectID != "" {
			if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
				return err
			}
		}
		rows, err := q.ListSkills(ctx, a.tenantID)
		if err != nil {
			return err
		}
		projectModes, err := loadMemberProjectModes(ctx, q, a, projectID)
		if err != nil {
			return err
		}
		var keep []sqlc.Skill
		for _, r := range rows {
			if a.capabilityVisible(skillEntry(r), r.ID, projectID, projectModes) && (projectID == "" || r.Scope == "tenant" || r.ProjectID == projectID) {
				keep = append(keep, r)
			}
		}
		out, err = skillViews(ctx, q, a.tenantID, projectID, keep)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list skills: %w", err)
	}
	return out, nil
}

// SkillInput 是新建或修改 Skill 的参数。
type SkillInput struct {
	Scope, ProjectID, Name, Mode string
	Description                  *string
	Agents                       *[]string
	Status                       *string
}

// CreateSkill 新建 Skill（还没有版本，不会下发）。
func (s *CapabilityService) CreateSkill(ctx context.Context, in SkillInput) (SkillView, error) {
	mode, err := validMode(in.Mode)
	if err != nil {
		return SkillView{}, err
	}
	agents, err := normalizeAgents(in.Agents)
	if err != nil {
		return SkillView{}, err
	}
	var out SkillView
	err = s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if err := newEntryChecks(ctx, q, a, in.Scope, in.ProjectID, in.Name, deref(in.Description)); err != nil {
			return err
		}
		r, err := q.CreateSkill(ctx, sqlc.CreateSkillParams{
			ID: ids.New(ids.Skill), TenantID: a.tenantID, Scope: in.Scope, ProjectID: in.ProjectID, Name: in.Name,
			Description: deref(in.Description), ApplicableAgents: agents, CreatedBy: text(a.p.UserID),
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a skill with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		if err := setOwnMode(ctx, q, a.tenantID, domain.CapabilitySkill, r.ID, r.ProjectID, mode); err != nil {
			return err
		}
		views, err := skillViews(ctx, q, a.tenantID, "", []sqlc.Skill{r})
		if err != nil {
			return err
		}
		out = views[0]
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createSkill", ResourceType: "skill", ResourceID: r.ID,
			Params: map[string]any{"scope": r.Scope, "project_id": r.ProjectID, "name": r.Name, "mode": out.Mode},
		})
	})
	if err != nil {
		return SkillView{}, fmt.Errorf("create skill: %w", err)
	}
	return out, nil
}

func normalizeAgents(in *[]string) ([]string, error) {
	if in == nil {
		return []string{}, nil
	}
	out, err := domain.NormalizeAgents(*in)
	if err != nil {
		return nil, invalidArgument("applicable_agents", err)
	}
	return out, nil
}

// loadSkill 读取调用者可见的 Skill（manage 时加行锁并要求能维护）。
func loadSkill(ctx context.Context, q *sqlc.Queries, a capAccess, id string, manage bool) (sqlc.Skill, error) {
	var r sqlc.Skill
	var err error
	if manage {
		r, err = q.GetSkillForUpdate(ctx, sqlc.GetSkillForUpdateParams{TenantID: a.tenantID, ID: id})
	} else {
		r, err = q.GetSkill(ctx, sqlc.GetSkillParams{TenantID: a.tenantID, ID: id})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return r, errs.NotFound("skill")
	}
	if err != nil {
		return r, err
	}
	if !a.visible(r.Scope, r.ProjectID, r.Status) {
		return r, errs.NotFound("skill")
	}
	var denied error
	if manage {
		if denied = a.canManage(r.Scope, r.ProjectID); denied == nil {
			return r, nil
		}
	}
	// 不能维护时按读取的可见范围判断：看不到条目的调用者得到 404 而不是 403，与 GET 一致，不泄露条目是否存在。
	projectModes, err := loadMemberProjectModes(ctx, q, a, "")
	if err != nil {
		return r, err
	}
	if !a.capabilityVisible(skillEntry(r), r.ID, "", projectModes) {
		return r, errs.NotFound("skill")
	}
	return r, denied
}

// GetSkill 返回 Skill。
func (s *CapabilityService) GetSkill(ctx context.Context, id string) (SkillView, error) {
	var out SkillView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		r, err := loadSkill(ctx, q, a, id, false)
		if err != nil {
			return err
		}
		views, err := skillViews(ctx, q, a.tenantID, "", []sqlc.Skill{r})
		if err == nil {
			out = views[0]
		}
		return err
	})
	if err != nil {
		return SkillView{}, fmt.Errorf("get skill: %w", err)
	}
	return out, nil
}

// UpdateSkill 修改 Skill 的描述、适用 Agent 与状态。
func (s *CapabilityService) UpdateSkill(ctx context.Context, id string, in SkillInput) (SkillView, error) {
	if in.Description != nil && utf8.RuneCountInString(*in.Description) > 500 {
		return SkillView{}, invalidArgument("description", errors.New("must be at most 500 characters"))
	}
	var out SkillView
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadSkill(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if err := statusChange(a, cur.Status, in.Status); err != nil {
			return err
		}
		arg := sqlc.UpdateSkillParams{TenantID: a.tenantID, ID: id}
		changed := map[string]any{}
		if in.Description != nil {
			arg.Description, changed["description"] = text(*in.Description), true
		}
		if in.Agents != nil {
			agents, err := normalizeAgents(in.Agents)
			if err != nil {
				return err
			}
			arg.ApplicableAgents, changed["applicable_agents"] = agents, agents
		}
		if in.Status != nil {
			arg.Status, changed["status"] = text(*in.Status), *in.Status
		}
		r, err := q.UpdateSkill(ctx, arg)
		if err != nil {
			return err
		}
		views, err := skillViews(ctx, q, a.tenantID, "", []sqlc.Skill{r})
		if err != nil {
			return err
		}
		out = views[0]
		return s.audit.Record(ctx, q, audit.Entry{Action: "updateSkill", ResourceType: "skill", ResourceID: id, Params: changed})
	})
	if err != nil {
		return SkillView{}, fmt.Errorf("update skill: %w", err)
	}
	return out, nil
}

// DeleteSkill 删除 Skill 及其版本、下发方式与实例开关。
func (s *CapabilityService) DeleteSkill(ctx context.Context, id string) error {
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadSkill(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if err := q.DeleteCapabilityReferences(ctx, sqlc.DeleteCapabilityReferencesParams{TenantID: a.tenantID, CapabilityType: domain.CapabilitySkill, CapabilityID: id}); err != nil {
			return err
		}
		if _, err := q.DeleteSkill(ctx, sqlc.DeleteSkillParams{TenantID: a.tenantID, ID: id}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteSkill", ResourceType: "skill", ResourceID: id,
			Params: map[string]any{"scope": cur.Scope, "project_id": cur.ProjectID, "name": cur.Name},
		})
	})
	if err != nil {
		return fmt.Errorf("delete skill: %w", err)
	}
	return nil
}

// ListSkillVersions 返回 Skill 的版本（不含包内容）。
func (s *CapabilityService) ListSkillVersions(ctx context.Context, id string) ([]SkillVersionView, error) {
	var rows []sqlc.ListSkillVersionsRow
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if _, err := loadSkill(ctx, q, a, id, false); err != nil {
			return err
		}
		var err error
		rows, err = q.ListSkillVersions(ctx, sqlc.ListSkillVersionsParams{TenantID: a.tenantID, SkillID: id})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list skill versions: %w", err)
	}
	out := make([]SkillVersionView, 0, len(rows))
	for _, r := range rows {
		v, err := newSkillVersionView(r)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// CreateSkillVersion 登记新版本：读取上传的 zip 或拉取 Git（在事务之外），要求根目录有 SKILL.md，
// 生成确定性的包与 SHA-256，成为当前版本。
func (s *CapabilityService) CreateSkillVersion(ctx context.Context, id string, in PackageInput) (SkillVersionView, error) {
	var token string
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadSkill(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if in.Git != nil {
			token, err = s.gitToken(ctx, q, a, cur.Scope, cur.ProjectID, in.Git.SecretID)
		}
		return err
	}); err != nil {
		return SkillVersionView{}, fmt.Errorf("create skill version: %w", err)
	}
	files, src, commit, err := s.loadPackage(ctx, in, token, "", "SKILL.md")
	if err != nil {
		return SkillVersionView{}, err
	}
	if !files.Has("SKILL.md") {
		return SkillVersionView{}, invalidArgument("package", errors.New("SKILL.md must be at the root of the package"))
	}
	content, sum, err := files.Zip()
	if err != nil {
		return SkillVersionView{}, packageErr(err)
	}
	srcJSON, _ := json.Marshal(src)
	var out sqlc.CreateSkillVersionRow
	err = s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		if _, err := loadSkill(ctx, q, a, id, true); err != nil {
			return err
		}
		next, err := q.NextSkillVersion(ctx, sqlc.NextSkillVersionParams{TenantID: a.tenantID, SkillID: id})
		if err != nil {
			return err
		}
		out, err = q.CreateSkillVersion(ctx, sqlc.CreateSkillVersionParams{
			ID: ids.New(ids.SkillVersion), TenantID: a.tenantID, SkillID: id, Version: next, Sha256: sum,
			SizeBytes: int64(len(content)), Source: srcJSON, GitCommit: commit, Content: content, CreatedBy: text(a.p.UserID),
		})
		if err != nil {
			return err
		}
		if _, err := q.UpdateSkill(ctx, sqlc.UpdateSkillParams{TenantID: a.tenantID, ID: id, CurrentVersionID: text(out.ID)}); err != nil {
			return err
		}
		params := map[string]any{"version": next, "sha256": sum, "source": src, "git_commit": commit}
		if in.Git != nil && in.Git.SecretID != "" {
			params["secret_id"] = in.Git.SecretID
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "createSkillVersion", ResourceType: "skill", ResourceID: id, Params: params})
	})
	if err != nil {
		return SkillVersionView{}, fmt.Errorf("create skill version: %w", err)
	}
	return newSkillVersionView(sqlc.ListSkillVersionsRow(out))
}
