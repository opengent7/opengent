package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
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

func (s *CapabilityService) ListSkills(ctx context.Context, projectID string) ([]SkillView, error) {
	return listCapabilities(ctx, s, projectID, "list skills",
		func(q *sqlc.Queries, tid string) ([]sqlc.Skill, error) { return q.ListSkills(ctx, tid) },
		func(a capAccess, r sqlc.Skill, pm capProjectModes) bool {
			return a.capabilityVisible(skillEntry(r), r.ID, projectID, pm) && (projectID == "" || r.Scope == "tenant" || r.ProjectID == projectID)
		},
		func(q *sqlc.Queries, tid string, rows []sqlc.Skill) ([]SkillView, error) {
			return skillViews(ctx, q, tid, projectID, rows)
		},
	)
}

type SkillInput struct {
	Scope, ProjectID, Name, Mode string
	Description                  *string
	Agents                       *[]string
	Status                       *string
}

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
		if err != nil {
			return conflictOr(err, "a skill with this name already exists", "name")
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

func loadSkill(ctx context.Context, q *sqlc.Queries, a capAccess, id string, manage bool) (sqlc.Skill, error) {
	return loadScopedCapability(ctx, q, a, "skill", manage, func() (sqlc.Skill, error) {
		if manage {
			return q.GetSkillForUpdate(ctx, sqlc.GetSkillForUpdateParams{TenantID: a.tenantID, ID: id})
		}
		return q.GetSkill(ctx, sqlc.GetSkillParams{TenantID: a.tenantID, ID: id})
	}, func(r sqlc.Skill) (domain.CapabilityEntry, string) { return skillEntry(r), r.ID })
}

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

func (s *CapabilityService) DeleteSkill(ctx context.Context, id string) error {
	return deleteCapability(ctx, s, id, domain.CapabilitySkill, "deleteSkill", "skill", "delete skill",
		func(q *sqlc.Queries, a capAccess) (sqlc.Skill, error) { return loadSkill(ctx, q, a, id, true) },
		func(q *sqlc.Queries, tid string) error {
			_, err := q.DeleteSkill(ctx, sqlc.DeleteSkillParams{TenantID: tid, ID: id})
			return err
		},
		func(cur sqlc.Skill) map[string]any {
			return map[string]any{"scope": cur.Scope, "project_id": cur.ProjectID, "name": cur.Name}
		},
	)
}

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
	return mapRowsErr(rows, newSkillVersionView)
}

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
