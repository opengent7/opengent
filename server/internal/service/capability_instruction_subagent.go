package service

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type InstructionView struct {
	ID               string
	Scope            string
	ProjectID        string
	Name             string
	Description      string
	Content          string
	ApplicableAgents []string
	Status           string
	Mode             string
	Version          int32
	CreatedBy        string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type InstructionInput struct {
	Scope, ProjectID, Name, Mode string
	Description                  *string
	Content                      *string
	Agents                       *[]string
	Status                       *string
}

func instructionEntry(r sqlc.Instruction) domain.CapabilityEntry {
	return domain.CapabilityEntry{
		Type: domain.CapabilityInstruction, Scope: r.Scope, ProjectID: r.ProjectID, Status: r.Status, Published: true,
	}
}

func buildInstructionViews(projectID string, rows []sqlc.Instruction, modes capModes) []InstructionView {
	out := make([]InstructionView, 0, len(rows))
	for _, r := range rows {
		out = append(out, InstructionView{
			ID:               r.ID,
			Scope:            r.Scope,
			ProjectID:        r.ProjectID,
			Name:             r.Name,
			Description:      r.Description,
			Content:          r.Content,
			ApplicableAgents: r.ApplicableAgents,
			Status:           r.Status,
			Mode:             ownMode(instructionEntry(r), projectID, modes[capKey(domain.CapabilityInstruction, r.ID)]),
			Version:          r.Version,
			CreatedBy:        r.CreatedBy,
			CreatedAt:        r.CreatedAt.Time.UTC(),
			UpdatedAt:        r.UpdatedAt.Time.UTC(),
		})
	}
	return out
}

func instructionViews(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, rows []sqlc.Instruction) ([]InstructionView, error) {
	modes, err := loadModes(ctx, q, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	return buildInstructionViews(projectID, rows, modes), nil
}

func loadInstruction(ctx context.Context, q *sqlc.Queries, a capAccess, id string, manage bool) (sqlc.Instruction, error) {
	return loadScopedCapability(ctx, q, a, "instruction", manage, func() (sqlc.Instruction, error) {
		return q.GetInstruction(ctx, sqlc.GetInstructionParams{TenantID: a.tenantID, ID: id})
	}, func(r sqlc.Instruction) (domain.CapabilityEntry, string) { return instructionEntry(r), r.ID })
}

func (s *CapabilityService) ListInstructions(ctx context.Context, projectID string) ([]InstructionView, error) {
	return listCapabilitiesBatched[sqlc.Instruction, struct{}, InstructionView](
		ctx, s, projectID, "list instructions",
		func(q *sqlc.Queries, tid string) ([]sqlc.Instruction, error) { return q.ListInstructions(ctx, tid) },
		nil,
		func(a capAccess, r sqlc.Instruction, pm capProjectModes) bool {
			return a.capabilityVisible(instructionEntry(r), r.ID, projectID, pm) && (projectID == "" || r.Scope == "tenant" || r.ProjectID == projectID)
		},
		func(_ capAccess, rows []sqlc.Instruction, modes capModes, _ struct{}) ([]InstructionView, error) {
			return buildInstructionViews(projectID, rows, modes), nil
		},
	)
}

func (s *CapabilityService) GetInstruction(ctx context.Context, id string) (InstructionView, error) {
	return getCapabilityBatched[sqlc.Instruction, struct{}, InstructionView](
		ctx, s, "instruction", "get instruction",
		func(q *sqlc.Queries, tid string) (sqlc.Instruction, error) {
			return q.GetInstruction(ctx, sqlc.GetInstructionParams{TenantID: tid, ID: id})
		},
		func(r sqlc.Instruction) (domain.CapabilityEntry, string) { return instructionEntry(r), r.ID },
		func(a capAccess, r sqlc.Instruction) bool {
			e := instructionEntry(r)
			return a.visible(e.Scope, e.ProjectID, e.Status)
		},
		nil,
		func(_ capAccess, r sqlc.Instruction, modes capModes, _ struct{}) (InstructionView, error) {
			return buildInstructionViews("", []sqlc.Instruction{r}, modes)[0], nil
		},
	)
}

func (s *CapabilityService) CreateInstruction(ctx context.Context, in InstructionInput) (InstructionView, error) {
	mode, err := validMode(in.Mode)
	if err != nil {
		return InstructionView{}, err
	}
	agents, err := normalizeAgents(in.Agents)
	if err != nil {
		return InstructionView{}, err
	}
	content, err := domain.ValidateInstructionContent(deref(in.Content))
	if err != nil {
		return InstructionView{}, invalidArgument("content", err)
	}
	var out InstructionView
	err = s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		if err := newEntryChecks(ctx, q, a, in.Scope, in.ProjectID, in.Name, deref(in.Description)); err != nil {
			return err
		}
		r, err := q.CreateInstruction(ctx, sqlc.CreateInstructionParams{
			ID:               ids.New(ids.Instruction),
			TenantID:         a.tenantID,
			Scope:            in.Scope,
			ProjectID:        in.ProjectID,
			Name:             in.Name,
			Description:      deref(in.Description),
			Content:          content,
			ApplicableAgents: agents,
			CreatedBy:        a.p.UserID,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an instruction with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		if err := setOwnMode(ctx, q, a.tenantID, domain.CapabilityInstruction, r.ID, r.ProjectID, mode); err != nil {
			return err
		}
		views, err := instructionViews(ctx, q, a.tenantID, "", []sqlc.Instruction{r})
		if err != nil {
			return err
		}
		out = views[0]
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createInstruction", ResourceType: "instruction", ResourceID: r.ID,
			Params: map[string]any{"scope": r.Scope, "project_id": r.ProjectID, "name": r.Name, "mode": out.Mode},
		})
	})
	if err != nil {
		return InstructionView{}, fmt.Errorf("create instruction: %w", err)
	}
	return out, nil
}

func (s *CapabilityService) UpdateInstruction(ctx context.Context, id string, in InstructionInput) (InstructionView, error) {
	if in.Description != nil && utf8.RuneCountInString(*in.Description) > 500 {
		return InstructionView{}, invalidArgument("description", errors.New("must be at most 500 characters"))
	}
	var validatedContent *string
	if in.Content != nil {
		c, err := domain.ValidateInstructionContent(*in.Content)
		if err != nil {
			return InstructionView{}, invalidArgument("content", err)
		}
		validatedContent = &c
	}
	var out InstructionView
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadInstruction(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if in.Status != nil && *in.Status != "active" && *in.Status != "disabled" {
			return invalidArgument("status", errors.New("must be active or disabled"))
		}
		if err := statusChange(a, cur.Status, in.Status); err != nil {
			return err
		}
		name := cur.Name
		if in.Name != "" && in.Name != cur.Name {
			if !domain.ValidCapabilityName(in.Name) {
				return invalidArgument("name", errors.New("must be 1-64 lower-case letters, digits or '-'"))
			}
			name = in.Name
		}
		desc := cur.Description
		if in.Description != nil {
			desc = *in.Description
		}
		content := cur.Content
		if validatedContent != nil {
			content = *validatedContent
		}
		agents := cur.ApplicableAgents
		if in.Agents != nil {
			agents, err = normalizeAgents(in.Agents)
			if err != nil {
				return err
			}
		}
		status := cur.Status
		if in.Status != nil {
			status = *in.Status
		}
		r, err := q.UpdateInstruction(ctx, sqlc.UpdateInstructionParams{
			TenantID:         a.tenantID,
			ID:               id,
			Name:             name,
			Description:      desc,
			Content:          content,
			ApplicableAgents: agents,
			Status:           status,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an instruction with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		views, err := instructionViews(ctx, q, a.tenantID, "", []sqlc.Instruction{r})
		if err != nil {
			return err
		}
		out = views[0]
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateInstruction", ResourceType: "instruction", ResourceID: id,
			Params: map[string]any{"name": r.Name, "status": r.Status, "version": r.Version},
		})
	})
	if err != nil {
		return InstructionView{}, fmt.Errorf("update instruction: %w", err)
	}
	return out, nil
}

func (s *CapabilityService) DeleteInstruction(ctx context.Context, id string) error {
	return deleteCapability(ctx, s, id, domain.CapabilityInstruction, "deleteInstruction", "instruction", "delete instruction",
		func(q *sqlc.Queries, a capAccess) (sqlc.Instruction, error) {
			return loadInstruction(ctx, q, a, id, true)
		},
		func(q *sqlc.Queries, tid string) error {
			_, err := q.DeleteInstruction(ctx, sqlc.DeleteInstructionParams{TenantID: tid, ID: id})
			return err
		},
		func(cur sqlc.Instruction) map[string]any {
			return map[string]any{"scope": cur.Scope, "project_id": cur.ProjectID, "name": cur.Name}
		},
	)
}

type SubagentView struct {
	ID               string
	Scope            string
	ProjectID        string
	Name             string
	Description      string
	Model            string
	Effort           string
	Tools            []string
	Prompt           string
	ApplicableAgents []string
	Status           string
	Mode             string
	Version          int32
	CreatedBy        string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type SubagentInput struct {
	Scope, ProjectID, Name, Mode string
	Description                  *string
	Model                        *string
	Effort                       *string
	Tools                        *[]string
	Prompt                       *string
	Agents                       *[]string
	Status                       *string
}

func subagentEntry(r sqlc.Subagent) domain.CapabilityEntry {
	return domain.CapabilityEntry{
		Type: domain.CapabilitySubagent, Scope: r.Scope, ProjectID: r.ProjectID, Status: r.Status, Published: true,
	}
}

func buildSubagentViews(projectID string, rows []sqlc.Subagent, modes capModes) []SubagentView {
	out := make([]SubagentView, 0, len(rows))
	for _, r := range rows {
		tools := r.Tools
		if tools == nil {
			tools = []string{}
		}
		out = append(out, SubagentView{
			ID:               r.ID,
			Scope:            r.Scope,
			ProjectID:        r.ProjectID,
			Name:             r.Name,
			Description:      r.Description,
			Model:            r.Model,
			Effort:           r.Effort,
			Tools:            tools,
			Prompt:           r.Prompt,
			ApplicableAgents: r.ApplicableAgents,
			Status:           r.Status,
			Mode:             ownMode(subagentEntry(r), projectID, modes[capKey(domain.CapabilitySubagent, r.ID)]),
			Version:          r.Version,
			CreatedBy:        r.CreatedBy,
			CreatedAt:        r.CreatedAt.Time.UTC(),
			UpdatedAt:        r.UpdatedAt.Time.UTC(),
		})
	}
	return out
}

func subagentViews(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, rows []sqlc.Subagent) ([]SubagentView, error) {
	modes, err := loadModes(ctx, q, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	return buildSubagentViews(projectID, rows, modes), nil
}

func loadSubagent(ctx context.Context, q *sqlc.Queries, a capAccess, id string, manage bool) (sqlc.Subagent, error) {
	return loadScopedCapability(ctx, q, a, "subagent", manage, func() (sqlc.Subagent, error) {
		return q.GetSubagent(ctx, sqlc.GetSubagentParams{TenantID: a.tenantID, ID: id})
	}, func(r sqlc.Subagent) (domain.CapabilityEntry, string) { return subagentEntry(r), r.ID })
}

func (s *CapabilityService) ListSubagents(ctx context.Context, projectID string) ([]SubagentView, error) {
	return listCapabilitiesBatched[sqlc.Subagent, struct{}, SubagentView](
		ctx, s, projectID, "list subagents",
		func(q *sqlc.Queries, tid string) ([]sqlc.Subagent, error) { return q.ListSubagents(ctx, tid) },
		nil,
		func(a capAccess, r sqlc.Subagent, pm capProjectModes) bool {
			return a.capabilityVisible(subagentEntry(r), r.ID, projectID, pm) && (projectID == "" || r.Scope == "tenant" || r.ProjectID == projectID)
		},
		func(_ capAccess, rows []sqlc.Subagent, modes capModes, _ struct{}) ([]SubagentView, error) {
			return buildSubagentViews(projectID, rows, modes), nil
		},
	)
}

func (s *CapabilityService) GetSubagent(ctx context.Context, id string) (SubagentView, error) {
	return getCapabilityBatched[sqlc.Subagent, struct{}, SubagentView](
		ctx, s, "subagent", "get subagent",
		func(q *sqlc.Queries, tid string) (sqlc.Subagent, error) {
			return q.GetSubagent(ctx, sqlc.GetSubagentParams{TenantID: tid, ID: id})
		},
		func(r sqlc.Subagent) (domain.CapabilityEntry, string) { return subagentEntry(r), r.ID },
		func(a capAccess, r sqlc.Subagent) bool {
			e := subagentEntry(r)
			return a.visible(e.Scope, e.ProjectID, e.Status)
		},
		nil,
		func(_ capAccess, r sqlc.Subagent, modes capModes, _ struct{}) (SubagentView, error) {
			return buildSubagentViews("", []sqlc.Subagent{r}, modes)[0], nil
		},
	)
}

func (s *CapabilityService) CreateSubagent(ctx context.Context, in SubagentInput) (SubagentView, error) {
	mode, err := validMode(in.Mode)
	if err != nil {
		return SubagentView{}, err
	}
	agents, err := normalizeAgents(in.Agents)
	if err != nil {
		return SubagentView{}, err
	}
	prompt, err := domain.ValidateInstructionContent(deref(in.Prompt))
	if err != nil {
		return SubagentView{}, invalidArgument("prompt", err)
	}
	model, err := domain.ValidateSubagentModel(deref(in.Model))
	if err != nil {
		return SubagentView{}, invalidArgument("model", err)
	}
	effort, err := domain.ValidateSubagentEffort(deref(in.Effort))
	if err != nil {
		return SubagentView{}, invalidArgument("effort", err)
	}
	var toolsIn []string
	if in.Tools != nil {
		toolsIn = *in.Tools
	}
	tools, err := domain.NormalizeSubagentTools(toolsIn)
	if err != nil {
		return SubagentView{}, invalidArgument("tools", err)
	}
	var out SubagentView
	err = s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		if err := newEntryChecks(ctx, q, a, in.Scope, in.ProjectID, in.Name, deref(in.Description)); err != nil {
			return err
		}
		r, err := q.CreateSubagent(ctx, sqlc.CreateSubagentParams{
			ID:               ids.New(ids.Subagent),
			TenantID:         a.tenantID,
			Scope:            in.Scope,
			ProjectID:        in.ProjectID,
			Name:             in.Name,
			Description:      deref(in.Description),
			Model:            model,
			Effort:           effort,
			Tools:            tools,
			Prompt:           prompt,
			ApplicableAgents: agents,
			CreatedBy:        a.p.UserID,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a subagent with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		if err := setOwnMode(ctx, q, a.tenantID, domain.CapabilitySubagent, r.ID, r.ProjectID, mode); err != nil {
			return err
		}
		views, err := subagentViews(ctx, q, a.tenantID, "", []sqlc.Subagent{r})
		if err != nil {
			return err
		}
		out = views[0]
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createSubagent", ResourceType: "subagent", ResourceID: r.ID,
			Params: map[string]any{"scope": r.Scope, "project_id": r.ProjectID, "name": r.Name, "mode": out.Mode},
		})
	})
	if err != nil {
		return SubagentView{}, fmt.Errorf("create subagent: %w", err)
	}
	return out, nil
}

func (s *CapabilityService) UpdateSubagent(ctx context.Context, id string, in SubagentInput) (SubagentView, error) {
	if in.Description != nil && utf8.RuneCountInString(*in.Description) > 500 {
		return SubagentView{}, invalidArgument("description", errors.New("must be at most 500 characters"))
	}
	var validatedPrompt *string
	if in.Prompt != nil {
		p, err := domain.ValidateInstructionContent(*in.Prompt)
		if err != nil {
			return SubagentView{}, invalidArgument("prompt", err)
		}
		validatedPrompt = &p
	}
	var validatedModel *string
	if in.Model != nil {
		m, err := domain.ValidateSubagentModel(*in.Model)
		if err != nil {
			return SubagentView{}, invalidArgument("model", err)
		}
		validatedModel = &m
	}
	var validatedEffort *string
	if in.Effort != nil {
		e, err := domain.ValidateSubagentEffort(*in.Effort)
		if err != nil {
			return SubagentView{}, invalidArgument("effort", err)
		}
		validatedEffort = &e
	}
	var out SubagentView
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadSubagent(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if in.Status != nil && *in.Status != "active" && *in.Status != "disabled" {
			return invalidArgument("status", errors.New("must be active or disabled"))
		}
		if err := statusChange(a, cur.Status, in.Status); err != nil {
			return err
		}
		name := cur.Name
		if in.Name != "" && in.Name != cur.Name {
			if !domain.ValidCapabilityName(in.Name) {
				return invalidArgument("name", errors.New("must be 1-64 lower-case letters, digits or '-'"))
			}
			name = in.Name
		}
		desc := cur.Description
		if in.Description != nil {
			desc = *in.Description
		}
		model := cur.Model
		if validatedModel != nil {
			model = *validatedModel
		}
		effort := cur.Effort
		if validatedEffort != nil {
			effort = *validatedEffort
		}
		tools := cur.Tools
		if in.Tools != nil {
			tools, err = domain.NormalizeSubagentTools(*in.Tools)
			if err != nil {
				return invalidArgument("tools", err)
			}
		}
		prompt := cur.Prompt
		if validatedPrompt != nil {
			prompt = *validatedPrompt
		}
		agents := cur.ApplicableAgents
		if in.Agents != nil {
			agents, err = normalizeAgents(in.Agents)
			if err != nil {
				return err
			}
		}
		status := cur.Status
		if in.Status != nil {
			status = *in.Status
		}
		r, err := q.UpdateSubagent(ctx, sqlc.UpdateSubagentParams{
			TenantID:         a.tenantID,
			ID:               id,
			Name:             name,
			Description:      desc,
			Model:            model,
			Effort:           effort,
			Tools:            tools,
			Prompt:           prompt,
			ApplicableAgents: agents,
			Status:           status,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a subagent with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		views, err := subagentViews(ctx, q, a.tenantID, "", []sqlc.Subagent{r})
		if err != nil {
			return err
		}
		out = views[0]
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateSubagent", ResourceType: "subagent", ResourceID: id,
			Params: map[string]any{"name": r.Name, "status": r.Status, "version": r.Version},
		})
	})
	if err != nil {
		return SubagentView{}, fmt.Errorf("update subagent: %w", err)
	}
	return out, nil
}

func (s *CapabilityService) DeleteSubagent(ctx context.Context, id string) error {
	return deleteCapability(ctx, s, id, domain.CapabilitySubagent, "deleteSubagent", "subagent", "delete subagent",
		func(q *sqlc.Queries, a capAccess) (sqlc.Subagent, error) { return loadSubagent(ctx, q, a, id, true) },
		func(q *sqlc.Queries, tid string) error {
			_, err := q.DeleteSubagent(ctx, sqlc.DeleteSubagentParams{TenantID: tid, ID: id})
			return err
		},
		func(cur sqlc.Subagent) map[string]any {
			return map[string]any{"scope": cur.Scope, "project_id": cur.ProjectID, "name": cur.Name}
		},
	)
}
