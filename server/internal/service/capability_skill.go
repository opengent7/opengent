package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/capability/skillscan"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func skillEntry(r sqlc.Skill) domain.CapabilityEntry {
	return domain.CapabilityEntry{Type: domain.CapabilitySkill, Scope: r.Scope, ProjectID: r.ProjectID, Status: r.Status, Published: r.CurrentVersionID.Valid}
}

func buildSkillViews(projectID string, rows []sqlc.Skill, modes capModes, verRows []sqlc.SkillVersionNumbersRow) []SkillView {
	type verMeta struct {
		version  int32
		status   string
		findings int
	}
	versions := make(map[string]verMeta, len(verRows))
	for _, vr := range verRows {
		count := 0
		if rep := parseSkillScanReport(vr.ScanReport); rep != nil {
			count = len(rep.Findings)
		}
		versions[vr.ID] = verMeta{version: vr.Version, status: vr.ScanStatus, findings: count}
	}
	out := make([]SkillView, 0, len(rows))
	for _, r := range rows {
		vm := versions[r.ID]
		out = append(out, newSkillView(r, ownMode(skillEntry(r), projectID, modes[capKey(domain.CapabilitySkill, r.ID)]), vm.version, vm.status, vm.findings))
	}
	return out
}

func skillViews(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, rows []sqlc.Skill) ([]SkillView, error) {
	modes, err := loadModes(ctx, q, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	verRows, err := q.SkillVersionNumbers(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return buildSkillViews(projectID, rows, modes, verRows), nil
}

func (s *CapabilityService) ListSkills(ctx context.Context, projectID string) ([]SkillView, error) {
	return listCapabilitiesBatched[sqlc.Skill, []sqlc.SkillVersionNumbersRow, SkillView](
		ctx, s, projectID, "list skills",
		func(q *sqlc.Queries, tid string) ([]sqlc.Skill, error) { return q.ListSkills(ctx, tid) },
		func(q *sqlc.Queries, tid string) ([]sqlc.SkillVersionNumbersRow, error) {
			return q.SkillVersionNumbers(ctx, tid)
		},
		func(a capAccess, r sqlc.Skill, pm capProjectModes) bool {
			return a.capabilityVisible(skillEntry(r), r.ID, projectID, pm) && (projectID == "" || r.Scope == "tenant" || r.ProjectID == projectID)
		},
		func(_ capAccess, rows []sqlc.Skill, modes capModes, verRows []sqlc.SkillVersionNumbersRow) ([]SkillView, error) {
			return buildSkillViews(projectID, rows, modes, verRows), nil
		},
	)
}

type SkillInput struct {
	Scope, ProjectID, Name, Mode string
	Description                  *string
	Content                      *string
	Agents                       *[]string
	Status                       *string
}

func (s *CapabilityService) CreateSkill(ctx context.Context, in SkillInput) (SkillView, error) {
	if in.Content != nil {
		md, err := capability.BuildSkillMarkdown(in.Name, deref(in.Description), *in.Content)
		if err != nil {
			return SkillView{}, packageErr(err)
		}
		files := capability.Files{"SKILL.md": {Data: md}}
		skill, _, err := s.createSkillWithPackage(ctx, in, files, packageSource{Type: "upload"}, "", "createSkill", nil)
		if err != nil {
			return SkillView{}, fmt.Errorf("create skill: %w", err)
		}
		return skill, nil
	}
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

func enforceSkillScanHighPolicy(ctx context.Context, q *sqlc.Queries, tenantID string, rep skillscan.Report) error {
	if rep.Status != skillscan.StatusHigh {
		return nil
	}
	pol, err := loadSecurityPolicy(ctx, q, tenantID)
	if err != nil {
		return err
	}
	if !pol.BlocksHighRiskSkills() {
		return nil
	}
	return errs.New(errs.CodeSkillScanBlocked, "skill security scan detected high-risk findings and tenant policy blocks publishing high-risk skills").
		WithDetails(map[string]any{
			"field":          "package",
			"scan_status":    rep.Status,
			"score":          rep.Score,
			"findings_count": len(rep.Findings),
		})
}

func (s *CapabilityService) createSkillWithPackage(
	ctx context.Context,
	in SkillInput,
	files capability.Files,
	src packageSource,
	commit string,
	auditAction string,
	extraAudit map[string]any,
) (SkillView, SkillVersionView, error) {
	mode, err := validMode(in.Mode)
	if err != nil {
		return SkillView{}, SkillVersionView{}, err
	}
	agents, err := normalizeAgents(in.Agents)
	if err != nil {
		return SkillView{}, SkillVersionView{}, err
	}
	files = files.StripWrapper("SKILL.md")
	scanRep, scanJSON, content, sum, srcJSON, err := prepareSkillPackage(files, src)
	if err != nil {
		return SkillView{}, SkillVersionView{}, err
	}
	if auditAction == "" {
		auditAction = "createSkill"
	}

	var skillOut SkillView
	var verRow sqlc.CreateSkillVersionRow
	err = s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		if err := newEntryChecks(ctx, q, a, in.Scope, in.ProjectID, in.Name, deref(in.Description)); err != nil {
			return err
		}
		if err := enforceSkillScanHighPolicy(ctx, q, a.tenantID, scanRep); err != nil {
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
		verRow, err = q.CreateSkillVersion(ctx, sqlc.CreateSkillVersionParams{
			ID: ids.New(ids.SkillVersion), TenantID: a.tenantID, SkillID: r.ID, Version: 1, Sha256: sum,
			SizeBytes: int64(len(content)), Source: srcJSON, GitCommit: commit, Content: content,
			ScanStatus: scanRep.Status, ScanReport: scanJSON, CreatedBy: text(a.p.UserID),
		})
		if err != nil {
			return err
		}
		r, err = q.UpdateSkill(ctx, sqlc.UpdateSkillParams{TenantID: a.tenantID, ID: r.ID, CurrentVersionID: text(verRow.ID)})
		if err != nil {
			return err
		}
		views, err := skillViews(ctx, q, a.tenantID, "", []sqlc.Skill{r})
		if err != nil {
			return err
		}
		skillOut = views[0]
		params := map[string]any{
			"scope": r.Scope, "project_id": r.ProjectID, "name": r.Name, "mode": skillOut.Mode,
			"version": int32(1), "version_id": verRow.ID, "sha256": sum, "source": src, "git_commit": commit,
			"scan_status": scanRep.Status, "scan_findings_count": len(scanRep.Findings),
		}
		for k, v := range extraAudit {
			params[k] = v
		}
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: auditAction, ResourceType: "skill", ResourceID: r.ID, Params: params,
		})
	})
	if err != nil {
		return SkillView{}, SkillVersionView{}, err
	}
	verOut, err := newSkillVersionView(sqlc.ListSkillVersionsRow(verRow))
	if err != nil {
		return SkillView{}, SkillVersionView{}, err
	}
	return skillOut, verOut, nil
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
	return getCapabilityBatched[sqlc.Skill, []sqlc.SkillVersionNumbersRow, SkillView](
		ctx, s, "skill", "get skill",
		func(q *sqlc.Queries, tid string) (sqlc.Skill, error) {
			return q.GetSkill(ctx, sqlc.GetSkillParams{TenantID: tid, ID: id})
		},
		func(r sqlc.Skill) (domain.CapabilityEntry, string) { return skillEntry(r), r.ID },
		func(a capAccess, r sqlc.Skill) bool {
			e := skillEntry(r)
			return a.visible(e.Scope, e.ProjectID, e.Status)
		},
		func(q *sqlc.Queries, tid string) ([]sqlc.SkillVersionNumbersRow, error) {
			return q.SkillVersionNumbers(ctx, tid)
		},
		func(_ capAccess, r sqlc.Skill, modes capModes, verRows []sqlc.SkillVersionNumbersRow) (SkillView, error) {
			return buildSkillViews("", []sqlc.Skill{r}, modes, verRows)[0], nil
		},
	)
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

func loadCapabilityStagedRead[Row any](
	ctx context.Context,
	s *CapabilityService,
	resource string,
	fetch func(q *sqlc.Queries, tenantID string) (Row, error),
	meta func(Row) (entry domain.CapabilityEntry, id string),
) (capAccess, store.Scope, Row, error) {
	var zero Row
	a, readScope, err := capabilityReadAccess(ctx)
	if err != nil {
		return capAccess{}, store.Scope{}, zero, err
	}

	var row Row
	if a.tenantAdmin {
		if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			r, err := fetch(q, a.tenantID)
			if err != nil {
				return notFoundOr(err, resource)
			}
			row = r
			return nil
		}); err != nil {
			return capAccess{}, store.Scope{}, zero, err
		}
		return a, readScope, row, nil
	}

	stage1Scope := readScope
	stage1Scope.RepeatableRead = true
	if err := withScopeReadBatch(ctx, s.store, stage1Scope,
		func(q *sqlc.Queries) error {
			roleRows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{
				TenantID: a.tenantID, UserID: a.p.UserID,
			})
			if err != nil {
				return err
			}
			for _, r := range roleRows {
				a.roles[r.ProjectID] = r.Role
			}
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := fetch(q, a.tenantID)
			if err != nil {
				return notFoundOr(err, resource)
			}
			row = r
			return nil
		},
	); err != nil {
		return capAccess{}, store.Scope{}, zero, err
	}

	entry, id := meta(row)
	if !a.visible(entry.Scope, entry.ProjectID, entry.Status) {
		return capAccess{}, store.Scope{}, zero, errs.NotFound(resource)
	}
	if entry.Scope != "project" {
		memberProjects := sortedRoleProjectIDs(a.roles)
		if len(memberProjects) == 0 {
			return capAccess{}, store.Scope{}, zero, errs.NotFound(resource)
		}
		var assignRows []sqlc.CapabilityAssignment
		if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			r, err := q.ListCapabilityAssignmentsForProjects(ctx, sqlc.ListCapabilityAssignmentsForProjectsParams{
				TenantID: a.tenantID, ProjectIds: memberProjects,
			})
			if err != nil {
				return err
			}
			assignRows = r
			return nil
		}); err != nil {
			return capAccess{}, store.Scope{}, zero, err
		}
		if !a.capabilityVisible(entry, id, "", buildProjectModes(assignRows, memberProjects)) {
			return capAccess{}, store.Scope{}, zero, errs.NotFound(resource)
		}
	}
	return a, readScope, row, nil
}

func (s *CapabilityService) ListSkillVersions(ctx context.Context, id string) ([]SkillVersionView, error) {
	a, readScope, _, err := loadCapabilityStagedRead(
		ctx, s, "skill",
		func(q *sqlc.Queries, tid string) (sqlc.Skill, error) {
			return q.GetSkill(ctx, sqlc.GetSkillParams{TenantID: tid, ID: id})
		},
		func(r sqlc.Skill) (domain.CapabilityEntry, string) { return skillEntry(r), r.ID },
	)
	if err != nil {
		return nil, fmt.Errorf("list skill versions: %w", err)
	}

	var rows []sqlc.ListSkillVersionsRow
	if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		r, err := q.ListSkillVersions(ctx, sqlc.ListSkillVersionsParams{TenantID: a.tenantID, SkillID: id})
		if err != nil {
			return err
		}
		rows = r
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list skill versions: %w", err)
	}
	return mapRowsErr(rows, newSkillVersionView)
}

func sameNormalizedGitURL(a, b string) bool {
	na, oka := normalizeGitURLForCompare(a)
	nb, okb := normalizeGitURLForCompare(b)
	return oka && okb && na == nb
}

func normalizeGitURLForCompare(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	p := strings.TrimSuffix(strings.TrimRight(u.Path, "/"), ".git")
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host + p, true
}

func prepareSkillPackage(files capability.Files, src packageSource) (skillscan.Report, []byte, []byte, string, []byte, error) {
	if !files.Has("SKILL.md") {
		return skillscan.Report{}, nil, nil, "", nil, invalidArgument("package", errors.New("SKILL.md must be at the root of the package"))
	}
	if src.NameOverride != "" {
		rewritten, rerr := capability.RewriteSkillFrontmatterName(files["SKILL.md"].Data, src.NameOverride)
		if rerr != nil {
			return skillscan.Report{}, nil, nil, "", nil, packageErr(rerr)
		}
		f := files["SKILL.md"]
		f.Data = rewritten
		files["SKILL.md"] = f
	}
	scanRep := skillscan.Scan(files)
	scanJSON, _ := json.Marshal(scanRep)
	content, sum, err := files.Zip()
	if err != nil {
		return skillscan.Report{}, nil, nil, "", nil, packageErr(err)
	}
	srcJSON, _ := json.Marshal(src)
	return scanRep, scanJSON, content, sum, srcJSON, nil
}

func (s *CapabilityService) CreateSkillVersion(ctx context.Context, id string, in PackageInput) (SkillVersionView, error) {
	var (
		tenantID        string
		token           string
		carriedOverride string
	)
	if in.Git != nil && in.Git.NameOverride != "" && !domain.ValidCapabilityName(in.Git.NameOverride) {
		return SkillVersionView{}, invalidArgument("name_override", errors.New("must be 1-64 lower-case letters, digits or '-'"))
	}
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		tenantID = a.tenantID
		cur, err := loadSkill(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if in.Git != nil {
			token, err = s.gitToken(ctx, q, a, cur.Scope, cur.ProjectID, in.Git.SecretID)
			if err != nil {
				return err
			}
			if in.Git.NameOverride == "" && cur.CurrentVersionID.Valid {
				if vers, verr := q.ListSkillVersions(ctx, sqlc.ListSkillVersionsParams{TenantID: a.tenantID, SkillID: id}); verr == nil && len(vers) > 0 {
					if prev, perr := parsePackageSource(vers[0].Source); perr == nil && prev.NameOverride != "" && sameNormalizedGitURL(prev.URL, in.Git.URL) {
						carriedOverride = prev.NameOverride
					}
				}
			}
		} else if len(in.Zip) > 0 && cur.CurrentVersionID.Valid {
			if vers, verr := q.ListSkillVersions(ctx, sqlc.ListSkillVersionsParams{TenantID: a.tenantID, SkillID: id}); verr == nil && len(vers) > 0 {
				if prev, perr := parsePackageSource(vers[0].Source); perr == nil && prev.Type == "upload" && prev.NameOverride != "" {
					carriedOverride = prev.NameOverride
				}
			}
		}
		return nil
	}); err != nil {
		return SkillVersionView{}, fmt.Errorf("create skill version: %w", err)
	}
	if in.Git != nil {
		if err := s.allowSkillProbe(ctx, tenantID); err != nil {
			return SkillVersionView{}, err
		}
		if in.Git.NameOverride == "" && carriedOverride != "" {
			g := *in.Git
			g.NameOverride = carriedOverride
			in.Git = &g
		}
	}
	files, src, commit, err := s.loadPackage(ctx, in, token, "", "SKILL.md")
	if err != nil {
		return SkillVersionView{}, err
	}
	if src.Type == "upload" && src.NameOverride == "" && carriedOverride != "" {
		src.NameOverride = carriedOverride
	}
	scanRep, scanJSON, content, sum, srcJSON, err := prepareSkillPackage(files, src)
	if err != nil {
		return SkillVersionView{}, err
	}
	var out sqlc.CreateSkillVersionRow
	err = s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		if _, err := loadSkill(ctx, q, a, id, true); err != nil {
			return err
		}
		if err := enforceSkillScanHighPolicy(ctx, q, a.tenantID, scanRep); err != nil {
			return err
		}
		next, err := q.NextSkillVersion(ctx, sqlc.NextSkillVersionParams{TenantID: a.tenantID, SkillID: id})
		if err != nil {
			return err
		}
		out, err = q.CreateSkillVersion(ctx, sqlc.CreateSkillVersionParams{
			ID: ids.New(ids.SkillVersion), TenantID: a.tenantID, SkillID: id, Version: next, Sha256: sum,
			SizeBytes: int64(len(content)), Source: srcJSON, GitCommit: commit, Content: content,
			ScanStatus: scanRep.Status, ScanReport: scanJSON, CreatedBy: text(a.p.UserID),
		})
		if err != nil {
			return err
		}
		if _, err := q.UpdateSkill(ctx, sqlc.UpdateSkillParams{TenantID: a.tenantID, ID: id, CurrentVersionID: text(out.ID)}); err != nil {
			return err
		}
		params := map[string]any{
			"version": next, "sha256": sum, "source": src, "git_commit": commit,
			"scan_status": scanRep.Status, "scan_findings_count": len(scanRep.Findings),
		}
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

type ProbeSkillInput struct {
	Scope     string
	ProjectID string
	Input     string
	SecretID  string
	Zip       []byte
}

type ProbeSkillSourceMeta struct {
	Type   string
	URL    string
	Ref    string
	Commit string
	Path   string
	Sha256 string
}

type ProbeSkillCandidateView struct {
	Path             string
	Name             string
	SuggestedName    string
	Description      string
	FrontmatterError string
	InstalledID      string
	Conflict         bool
	ScanStatus       string
	ScanReport       *skillscan.Report
}

type ProbeSkillResult struct {
	Source     ProbeSkillSourceMeta
	Candidates []ProbeSkillCandidateView
	Truncated  bool
}

func validateScopeInput(scope, projectID string) (string, string, error) {
	scope = strings.TrimSpace(scope)
	projectID = strings.TrimSpace(projectID)
	switch {
	case scope != "tenant" && scope != "project":
		return "", "", invalidArgument("scope", errors.New("must be tenant or project"))
	case scope == "project" && projectID == "":
		return "", "", invalidArgument("project_id", errors.New("is required for project scope"))
	case scope == "tenant" && projectID != "":
		return "", "", invalidArgument("project_id", errors.New("is only allowed for project scope"))
	}
	return scope, projectID, nil
}

func (s *CapabilityService) ProbeSkillSource(ctx context.Context, in ProbeSkillInput) (ProbeSkillResult, error) {
	scope, projectID, err := validateScopeInput(in.Scope, in.ProjectID)
	if err != nil {
		return ProbeSkillResult{}, err
	}
	if (in.Zip != nil) == (strings.TrimSpace(in.Input) != "") {
		return ProbeSkillResult{}, invalidArgument("body", errors.New("provide either a zip upload or a git source input"))
	}

	var tenantID, token string
	existingByName := map[string]string{}
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if scope == "project" {
			if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
				return err
			}
		}
		if err := a.canManage(scope, projectID); err != nil {
			return err
		}
		tenantID = a.tenantID
		if in.Zip == nil && strings.TrimSpace(in.SecretID) != "" {
			var gerr error
			token, gerr = s.gitToken(ctx, q, a, scope, projectID, strings.TrimSpace(in.SecretID))
			if gerr != nil {
				return gerr
			}
		}
		rows, lerr := q.ListSkills(ctx, a.tenantID)
		if lerr != nil {
			return lerr
		}
		for _, r := range rows {
			if scope == "tenant" && r.Scope == "tenant" {
				existingByName[r.Name] = r.ID
			} else if scope == "project" && r.Scope == "project" && r.ProjectID == projectID {
				existingByName[r.Name] = r.ID
			}
		}
		return nil
	}); err != nil {
		return ProbeSkillResult{}, fmt.Errorf("probe skill source: %w", err)
	}

	if err := s.allowSkillProbe(ctx, tenantID); err != nil {
		return ProbeSkillResult{}, err
	}

	var meta ProbeSkillSourceMeta
	var candidates []capability.SkillCandidate
	var truncated bool
	var zipFiles capability.Files

	if in.Zip != nil {
		sum := sha256.Sum256(in.Zip)
		files, ferr := capability.FromZip(in.Zip)
		if ferr != nil {
			return ProbeSkillResult{}, packageErr(ferr)
		}
		zipFiles = files
		candidates, truncated, err = capability.DiscoverSkillsInFiles(files, "")
		if err != nil {
			return ProbeSkillResult{}, packageErr(err)
		}
		meta = ProbeSkillSourceMeta{Type: "zip", Sha256: hex.EncodeToString(sum[:])}
	} else {
		if s.git == nil {
			return ProbeSkillResult{}, errs.New(errs.CodeUnavailable, "git package fetching is not configured")
		}
		parsed, perr := capability.ParseSkillInput(in.Input)
		if perr != nil {
			return ProbeSkillResult{}, packageErr(perr)
		}
		var commit string
		candidates, commit, truncated, err = s.git.Probe(ctx, capability.GitSource{
			URL: parsed.URL, Ref: parsed.Ref, Path: parsed.Path, SkillID: parsed.SkillID, Token: token,
		})
		if err != nil {
			return ProbeSkillResult{}, packageErr(err)
		}
		meta = ProbeSkillSourceMeta{
			Type:   "git",
			URL:    parsed.URL,
			Ref:    parsed.Ref,
			Commit: commit,
			Path:   parsed.Path,
		}
	}

	views := make([]ProbeSkillCandidateView, 0, len(candidates))
	for _, c := range candidates {
		instID := existingByName[c.SuggestedName]
		view := ProbeSkillCandidateView{
			Path:             c.Path,
			Name:             c.Name,
			SuggestedName:    c.SuggestedName,
			Description:      c.Description,
			FrontmatterError: c.FrontmatterError,
			InstalledID:      instID,
			Conflict:         instID != "",
		}
		if zipFiles != nil {
			sub := zipFiles
			if c.Path != "" {
				if extracted, serr := zipFiles.Sub(c.Path); serr == nil {
					sub = extracted
				}
			}
			rep := skillscan.Scan(sub)
			view.ScanStatus = rep.Status
			view.ScanReport = &rep
		}
		views = append(views, view)
	}
	if s.audit != nil {
		params := map[string]any{
			"scope":       scope,
			"project_id":  projectID,
			"source_type": meta.Type,
			"candidates":  len(views),
			"truncated":   truncated,
		}
		if meta.Type == "zip" {
			params["sha256"] = meta.Sha256
		} else {
			params["url"] = meta.URL
			params["ref"] = meta.Ref
			params["commit"] = meta.Commit
			if sid := strings.TrimSpace(in.SecretID); sid != "" {
				params["secret_id"] = sid
			}
		}
		if aerr := s.withAccess(ctx, func(q *sqlc.Queries, _ capAccess) error {
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "probeSkillSource",
				ResourceType: "skill",
				Params:       params,
			})
		}); aerr != nil {
			return ProbeSkillResult{}, fmt.Errorf("audit probe skill source: %w", aerr)
		}
	}
	return ProbeSkillResult{
		Source:     meta,
		Candidates: views,
		Truncated:  truncated,
	}, nil
}

type ImportSkillItemInput struct {
	Path        string
	Name        string
	Description string
}

type ImportSkillsGitSourceInput struct {
	URL      string
	Ref      string
	Commit   string
	SecretID string
}

type BatchImportSkillsInput struct {
	Scope          string
	ProjectID      string
	Mode           string
	Agents         *[]string
	Git            *ImportSkillsGitSourceInput
	Zip            []byte
	ExpectedSha256 string
	Items          []ImportSkillItemInput
}

type ImportSkillItemResult struct {
	Path      string
	Name      string
	Status    string
	SkillID   string
	VersionID string
	Error     string
}

const maxBatchImportSkills = 100

func (s *CapabilityService) BatchImportSkills(ctx context.Context, in BatchImportSkillsInput) ([]ImportSkillItemResult, error) {
	scope, projectID, err := validateScopeInput(in.Scope, in.ProjectID)
	if err != nil {
		return nil, err
	}
	mode, err := validMode(in.Mode)
	if err != nil {
		return nil, err
	}
	if _, err := normalizeAgents(in.Agents); err != nil {
		return nil, err
	}
	if (in.Git != nil) == (in.Zip != nil) {
		return nil, invalidArgument("body", errors.New("provide either a git source or a zip file"))
	}
	if len(in.Items) > maxBatchImportSkills {
		return nil, invalidArgument("items", fmt.Errorf("at most %d skills can be imported at once", maxBatchImportSkills))
	}

	var (
		tenantID string
		token    string
	)
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		tenantID = a.tenantID
		if scope == "project" {
			if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
				return err
			}
		}
		if err := a.canManage(scope, projectID); err != nil {
			return err
		}
		if in.Git != nil && strings.TrimSpace(in.Git.SecretID) != "" {
			var gerr error
			token, gerr = s.gitToken(ctx, q, a, scope, projectID, strings.TrimSpace(in.Git.SecretID))
			return gerr
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("batch import skills: %w", err)
	}

	items := in.Items
	var fetchedByPath map[string]capability.FetchedPath
	var resolvedCommit string

	if in.Zip != nil {
		if want := strings.ToLower(strings.TrimSpace(in.ExpectedSha256)); want != "" {
			sum := sha256.Sum256(in.Zip)
			if hex.EncodeToString(sum[:]) != want {
				return nil, invalidArgument("expected_sha256", errors.New("uploaded zip digest does not match probed archive"))
			}
		}
		zipFiles, zerr := capability.FromZip(in.Zip)
		if zerr != nil {
			return nil, packageErr(zerr)
		}
		if len(items) == 0 {
			cands, _, derr := capability.DiscoverSkillsInFiles(zipFiles, "")
			if derr != nil {
				return nil, packageErr(derr)
			}
			if len(cands) != 1 {
				return nil, invalidArgument("items", errors.New("specify which skills to import when the zip does not contain a single skill"))
			}
			items = []ImportSkillItemInput{{
				Path:        cands[0].Path,
				Name:        cands[0].SuggestedName,
				Description: cands[0].Description,
			}}
		}
		fetchedByPath = make(map[string]capability.FetchedPath, len(items))
		for _, it := range items {
			p := strings.Trim(strings.TrimPrefix(it.Path, "./"), "/")
			if _, ok := fetchedByPath[p]; ok {
				continue
			}
			sub, serr := zipFiles.Sub(p)
			if serr != nil {
				fetchedByPath[p] = capability.FetchedPath{Err: serr}
				continue
			}
			fetchedByPath[p] = capability.FetchedPath{Files: sub}
		}
	} else {
		if s.git == nil {
			return nil, errs.New(errs.CodeUnavailable, "git package fetching is not configured")
		}
		if len(items) == 0 {
			return nil, invalidArgument("items", errors.New("at least one skill item is required"))
		}
		if strings.TrimSpace(in.Git.URL) == "" {
			return nil, invalidArgument("source.url", errors.New("is required"))
		}
		if strings.TrimSpace(in.Git.Commit) == "" {
			return nil, invalidArgument("source.commit", errors.New("is required (use the commit returned by probe)"))
		}
		if err := s.allowSkillProbe(ctx, tenantID); err != nil {
			return nil, err
		}
		paths := make([]string, 0, len(items))
		for _, it := range items {
			paths = append(paths, strings.Trim(strings.TrimPrefix(it.Path, "./"), "/"))
		}
		var ferr error
		fetchedByPath, resolvedCommit, ferr = s.git.FetchMulti(ctx, capability.GitSource{
			URL:    strings.TrimSpace(in.Git.URL),
			Ref:    strings.TrimSpace(in.Git.Ref),
			Commit: strings.TrimSpace(in.Git.Commit),
			Token:  token,
		}, paths)
		if ferr != nil {
			return nil, packageErr(ferr)
		}
	}

	results := make([]ImportSkillItemResult, 0, len(items))
	seenNames := map[string]bool{}
	createdCount := 0
	for _, it := range items {
		normPath := strings.Trim(strings.TrimPrefix(it.Path, "./"), "/")
		name := strings.TrimSpace(it.Name)
		res := ImportSkillItemResult{Path: normPath, Name: name}
		if !domain.ValidCapabilityName(name) {
			res.Status = "failed"
			res.Error = "name must be 1-64 lower-case letters, digits or '-'"
			results = append(results, res)
			continue
		}
		if seenNames[name] {
			res.Status = "failed"
			res.Error = "duplicate skill name in import batch"
			results = append(results, res)
			continue
		}
		seenNames[name] = true

		fetched := fetchedByPath[normPath]
		if fetched.Err != nil {
			res.Status = "failed"
			res.Error = packageErr(fetched.Err).Error()
			results = append(results, res)
			continue
		}
		pkgFiles := fetched.Files
		if len(pkgFiles) == 0 {
			res.Status = "failed"
			res.Error = "directory is empty or missing in the archive"
			results = append(results, res)
			continue
		}
		cloned := make(capability.Files, len(pkgFiles))
		for k, v := range pkgFiles {
			cloned[k] = v
		}
		cloned = cloned.StripWrapper("SKILL.md")
		if !cloned.Has("SKILL.md") {
			res.Status = "failed"
			res.Error = "SKILL.md must be at the root of the skill directory"
			results = append(results, res)
			continue
		}

		fm := capability.ParseSkillFrontmatter(cloned["SKILL.md"].Data)
		desc := strings.TrimSpace(it.Description)
		if desc == "" {
			desc = fm.Description
		}
		if utf8.RuneCountInString(desc) > 500 {
			r := []rune(desc)
			desc = strings.TrimSpace(string(r[:499])) + "…"
		}

		var src packageSource
		var extraAudit map[string]any
		if in.Git != nil {
			src = packageSource{
				Type:   "git",
				URL:    strings.TrimSpace(in.Git.URL),
				Ref:    strings.TrimSpace(in.Git.Ref),
				Commit: resolvedCommit,
				Path:   normPath,
			}
			if strings.TrimSpace(in.Git.SecretID) != "" {
				extraAudit = map[string]any{"secret_id": strings.TrimSpace(in.Git.SecretID)}
			}
		} else {
			src = packageSource{Type: "upload", Path: normPath}
		}
		if fm.Error != "" || fm.Name != name {
			src.NameOverride = name
		}

		skillView, verView, cerr := s.createSkillWithPackage(ctx, SkillInput{
			Scope:       scope,
			ProjectID:   projectID,
			Name:        name,
			Mode:        mode,
			Description: &desc,
			Agents:      in.Agents,
		}, cloned, src, resolvedCommit, "importSkill", extraAudit)
		if cerr != nil {
			var appErr *errs.Error
			if errors.As(cerr, &appErr) && appErr.Code == errs.CodeConflict {
				res.Status = "exists"
				res.Error = appErr.Message
			} else if errors.As(cerr, &appErr) {
				res.Status = "failed"
				res.Error = appErr.Message
			} else {
				res.Status = "failed"
				res.Error = "failed to import skill"
			}
			results = append(results, res)
			continue
		}
		res.Status = "created"
		res.SkillID = skillView.ID
		res.VersionID = verView.ID
		createdCount++
		results = append(results, res)
	}
	if createdCount == 0 {
		if err := s.withAccess(ctx, func(q *sqlc.Queries, _ capAccess) error {
			resID := projectID
			if resID == "" {
				resID = tenantID
			}
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "batchImportSkills",
				ResourceType: "skill",
				ResourceID:   resID,
				Params: map[string]any{
					"scope":   scope,
					"created": 0,
					"total":   len(results),
				},
			})
		}); err != nil {
			return nil, fmt.Errorf("audit batch import skills: %w", err)
		}
	}
	return results, nil
}
