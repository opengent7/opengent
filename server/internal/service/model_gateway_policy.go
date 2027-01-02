package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	mgpolicy "github.com/opengent7/opengent/server/internal/modelgateway/policy"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type ModelGatewayPolicyService struct {
	store Store
	audit *audit.Recorder
	clock clock.Clock
}

func NewModelGatewayPolicyService(s Store, rec *audit.Recorder, clk clock.Clock) *ModelGatewayPolicyService {
	if clk == nil {
		clk = clock.Real{}
	}
	return &ModelGatewayPolicyService{store: s, audit: rec, clock: clk}
}

type ModelGatewayPolicyInput struct {
	Name        *string
	Description *string
	Enabled     *bool
	Priority    *int
	Mode        *string
	Conditions  *domain.ModelGatewayPolicyConditions
	Actions     *domain.ModelGatewayPolicyActions
}

type EvaluatePolicyInput struct {
	CallerKind   string
	ProjectID    string
	RouteGroupID string
	ModelSlug    string
	Protocol     string
	Stream       bool
	RequestBytes int64
	EvaluatedAt  *time.Time
	HasTools     bool
	HasImages    bool
	MessageChars int
	PromptText   string
}

type EvaluatePolicyResult struct {
	ContentInspectionEnabled bool
	Result                   mgpolicy.Result
}

func (s *ModelGatewayPolicyService) List(ctx context.Context, pageSize int, pageToken string) (*Page[*domain.ModelGatewayPolicy], error) {
	limit := pagination.PageSize(pageSize)
	var afterPriority pgtype.Int4
	var afterID pgtype.Text
	if pageToken != "" {
		c, err := pagination.Decode(pageToken)
		if err != nil {
			return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
		}
		prio, err := strconv.Atoi(c.CreatedAt)
		if err != nil || prio < 0 || prio > domain.MaxModelGatewayPolicyPriority || !ids.Valid(ids.ModelGatewayPolicy, c.ID) {
			return nil, errs.New(errs.CodeInvalidArgument, "invalid page_token")
		}
		afterPriority = pgtype.Int4{Int32: int32(prio), Valid: true} //nolint:gosec // bounded by MaxModelGatewayPolicyPriority
		afterID = pgtype.Text{String: c.ID, Valid: true}
	}

	var rows []sqlc.ModelGatewayPolicy
	if err := withGatewayReadBatch(ctx, s.store, authz.ModelGatewayPolicyRead, func(q *sqlc.Queries, tenantID, _ string) error {
		got, err := q.ListModelGatewayPolicies(ctx, sqlc.ListModelGatewayPoliciesParams{
			TenantID:      tenantID,
			AfterPriority: afterPriority,
			AfterID:       afterID,
			PageLimit:     int32(limit + 1), //nolint:gosec // bounded by pagination.MaxPageSize
		})
		if err != nil {
			return fmt.Errorf("list model gateway policies: %w", err)
		}
		rows = got
		return nil
	}); err != nil {
		return nil, err
	}
	var next string
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		next = pagination.Encode(pagination.Cursor{
			CreatedAt: strconv.Itoa(int(last.Priority)),
			ID:        last.ID,
		})
	}
	items, err := mapRowsErr(rows, func(r sqlc.ModelGatewayPolicy) (*domain.ModelGatewayPolicy, error) {
		p, err := decodeModelGatewayPolicy(r)
		return &p, err
	})
	if err != nil {
		return nil, err
	}
	return &Page[*domain.ModelGatewayPolicy]{Items: items, NextPageToken: next}, nil
}

func (s *ModelGatewayPolicyService) Get(ctx context.Context, id string) (*domain.ModelGatewayPolicy, error) {
	if !ids.Valid(ids.ModelGatewayPolicy, id) {
		return nil, errs.NotFound("model_gateway_policy")
	}
	var row sqlc.ModelGatewayPolicy
	if err := withGatewayReadBatch(ctx, s.store, authz.ModelGatewayPolicyRead, func(q *sqlc.Queries, tenantID, _ string) error {
		got, err := q.GetModelGatewayPolicy(ctx, sqlc.GetModelGatewayPolicyParams{TenantID: tenantID, ID: id})
		if err != nil {
			return notFoundOrWrap(err, "model_gateway_policy", fmt.Sprintf("get model gateway policy %s", id))
		}
		row = got
		return nil
	}); err != nil {
		return nil, err
	}
	p, err := decodeModelGatewayPolicy(row)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *ModelGatewayPolicyService) Create(ctx context.Context, in ModelGatewayPolicyInput) (*domain.ModelGatewayPolicy, error) {
	if in.Name == nil || in.Actions == nil {
		return nil, errs.New(errs.CodeInvalidArgument, "name and actions are required")
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	priority := domain.DefaultModelGatewayPolicyPriority
	if in.Priority != nil {
		priority = *in.Priority
	}
	mode := domain.PolicyModeEnforce
	if in.Mode != nil {
		mode = *in.Mode
	}
	var desc string
	if in.Description != nil {
		desc = *in.Description
	}
	var cond domain.ModelGatewayPolicyConditions
	if in.Conditions != nil {
		cond = *in.Conditions
	}
	spec, err := (domain.ModelGatewayPolicySpec{
		Name:        *in.Name,
		Description: desc,
		Enabled:     enabled,
		Priority:    priority,
		Mode:        mode,
		Conditions:  cond,
		Actions:     *in.Actions,
	}).NormalizeAndValidate()
	if err != nil {
		return nil, mapPolicyErr(err)
	}

	condJSON, err := json.Marshal(spec.Conditions)
	if err != nil {
		return nil, fmt.Errorf("encode policy conditions: %w", err)
	}
	actJSON, err := json.Marshal(spec.Actions)
	if err != nil {
		return nil, fmt.Errorf("encode policy actions: %w", err)
	}

	var (
		out             *domain.ModelGatewayPolicy
		changedTenantID string
	)
	err = withTenantTx(ctx, s.store, authz.ModelGatewayPolicyManage, func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, _ authz.Principal) error {
		tenantID, userID := sc.TenantID, sc.UserID
		changedTenantID = tenantID
		if err := q.LockTenantModelGatewayPolicies(ctx, tenantID); err != nil {
			return fmt.Errorf("lock tenant model gateway policies: %w", err)
		}
		count, err := q.CountModelGatewayPolicies(ctx, tenantID)
		if err != nil {
			return fmt.Errorf("count model gateway policies: %w", err)
		}
		if count >= domain.MaxModelGatewayPoliciesPerTenant {
			return errs.New(errs.CodeQuotaExceeded, "model gateway policy limit reached").
				WithDetails(map[string]any{"limit": domain.MaxModelGatewayPoliciesPerTenant})
		}
		if err := verifyPolicyReferences(ctx, q, tenantID, spec, true, true); err != nil {
			return err
		}
		if err := verifyPolicyD129(ctx, q, tenantID, spec); err != nil {
			return err
		}
		id := ids.New(ids.ModelGatewayPolicy)
		row, err := q.CreateModelGatewayPolicy(ctx, sqlc.CreateModelGatewayPolicyParams{
			ID:          id,
			TenantID:    tenantID,
			Name:        spec.Name,
			Description: spec.Description,
			Enabled:     spec.Enabled,
			Priority:    int32(spec.Priority), //nolint:gosec // validated 0..10000
			Mode:        spec.Mode,
			Conditions:  condJSON,
			Actions:     actJSON,
			CreatedBy:   pgtype.Text{String: userID, Valid: userID != ""},
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a policy with this name already exists")
		}
		if err != nil {
			return fmt.Errorf("create model gateway policy: %w", err)
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID:     tenantID,
			Action:       "createModelGatewayPolicy",
			ResourceType: "model_gateway_policy",
			ResourceID:   row.ID,
			Params: map[string]any{
				"enabled":  spec.Enabled,
				"priority": spec.Priority,
				"mode":     spec.Mode,
				"actions":  spec.Actions.ActionNames(),
			},
		}); err != nil {
			return err
		}
		p, err := decodeModelGatewayPolicy(row)
		if err != nil {
			return err
		}
		out = &p
		return notifyModelGatewayConfigChangedTx(ctx, tx, tenantID)
	})
	if err == nil && changedTenantID != "" {
		invalidateModelGatewayCache(changedTenantID)
	}
	return out, err
}

func (s *ModelGatewayPolicyService) Update(ctx context.Context, id string, in ModelGatewayPolicyInput) (*domain.ModelGatewayPolicy, error) {
	if !ids.Valid(ids.ModelGatewayPolicy, id) {
		return nil, errs.NotFound("model_gateway_policy")
	}
	var (
		out             *domain.ModelGatewayPolicy
		changedTenantID string
	)
	err := withTenantTx(ctx, s.store, authz.ModelGatewayPolicyManage, func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, _ authz.Principal) error {
		tenantID := sc.TenantID
		changedTenantID = tenantID
		existingRow, err := q.GetModelGatewayPolicyForUpdate(ctx, sqlc.GetModelGatewayPolicyForUpdateParams{
			TenantID: tenantID,
			ID:       id,
		})
		if err != nil {
			return notFoundOrWrap(err, "model_gateway_policy", fmt.Sprintf("lock model gateway policy %s", id))
		}
		existing, err := decodeModelGatewayPolicy(existingRow)
		if err != nil {
			return err
		}
		merged := domain.ModelGatewayPolicySpec{
			Name:        existing.Name,
			Description: existing.Description,
			Enabled:     existing.Enabled,
			Priority:    existing.Priority,
			Mode:        existing.Mode,
			Conditions:  existing.Conditions,
			Actions:     existing.Actions,
		}
		if in.Name != nil {
			merged.Name = *in.Name
		}
		if in.Description != nil {
			merged.Description = *in.Description
		}
		if in.Enabled != nil {
			merged.Enabled = *in.Enabled
		}
		if in.Priority != nil {
			merged.Priority = *in.Priority
		}
		if in.Mode != nil {
			merged.Mode = *in.Mode
		}
		if in.Conditions != nil {
			merged.Conditions = *in.Conditions
		}
		if in.Actions != nil {
			merged.Actions = *in.Actions
		}
		spec, err := merged.NormalizeAndValidate()
		if err != nil {
			return mapPolicyErr(err)
		}
		if err := verifyPolicyReferences(ctx, q, tenantID, spec, in.Conditions != nil, in.Actions != nil); err != nil {
			return err
		}
		if err := verifyPolicyD129(ctx, q, tenantID, spec); err != nil {
			return err
		}
		condJSON, err := json.Marshal(spec.Conditions)
		if err != nil {
			return fmt.Errorf("encode policy conditions: %w", err)
		}
		actJSON, err := json.Marshal(spec.Actions)
		if err != nil {
			return fmt.Errorf("encode policy actions: %w", err)
		}
		row, err := q.UpdateModelGatewayPolicy(ctx, sqlc.UpdateModelGatewayPolicyParams{
			TenantID:    tenantID,
			ID:          id,
			Name:        spec.Name,
			Description: spec.Description,
			Enabled:     spec.Enabled,
			Priority:    int32(spec.Priority), //nolint:gosec // validated 0..10000
			Mode:        spec.Mode,
			Conditions:  condJSON,
			Actions:     actJSON,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a policy with this name already exists")
		}
		if err != nil {
			return fmt.Errorf("update model gateway policy %s: %w", id, err)
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID:     tenantID,
			Action:       "updateModelGatewayPolicy",
			ResourceType: "model_gateway_policy",
			ResourceID:   row.ID,
			Params: map[string]any{
				"enabled":  spec.Enabled,
				"priority": spec.Priority,
				"mode":     spec.Mode,
				"actions":  spec.Actions.ActionNames(),
			},
		}); err != nil {
			return err
		}
		p, err := decodeModelGatewayPolicy(row)
		if err != nil {
			return err
		}
		out = &p
		return notifyModelGatewayConfigChangedTx(ctx, tx, tenantID)
	})
	if err == nil && changedTenantID != "" {
		invalidateModelGatewayCache(changedTenantID)
	}
	return out, err
}

func (s *ModelGatewayPolicyService) Delete(ctx context.Context, id string) error {
	if !ids.Valid(ids.ModelGatewayPolicy, id) {
		return errs.NotFound("model_gateway_policy")
	}
	var changedTenantID string
	err := withTenantTx(ctx, s.store, authz.ModelGatewayPolicyManage, func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, _ authz.Principal) error {
		tenantID := sc.TenantID
		changedTenantID = tenantID
		n, err := q.DeleteModelGatewayPolicy(ctx, sqlc.DeleteModelGatewayPolicyParams{
			TenantID: tenantID,
			ID:       id,
		})
		if err != nil {
			return fmt.Errorf("delete model gateway policy %s: %w", id, err)
		}
		if n == 0 {
			return errs.NotFound("model_gateway_policy")
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID:     tenantID,
			Action:       "deleteModelGatewayPolicy",
			ResourceType: "model_gateway_policy",
			ResourceID:   id,
		}); err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, tenantID)
	})
	if err == nil && changedTenantID != "" {
		invalidateModelGatewayCache(changedTenantID)
	}
	return err
}

func (s *ModelGatewayPolicyService) Evaluate(ctx context.Context, in EvaluatePolicyInput) (EvaluatePolicyResult, error) {
	callerKind := strings.TrimSpace(in.CallerKind)
	if callerKind == "" {
		callerKind = domain.LLMCallerInstance
	}
	if callerKind != domain.LLMCallerInstance && callerKind != domain.LLMCallerVirtualKey {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "caller_kind must be instance or virtual_key")
	}
	proto := strings.TrimSpace(in.Protocol)
	if proto == "" {
		proto = domain.GatewayProtocolAnthropic
	}
	if !domain.ValidGatewayProtocol(proto) {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "protocol must be anthropic, chat, responses or gemini")
	}
	projectID := strings.TrimSpace(in.ProjectID)
	if projectID != "" && !ids.Valid(ids.Project, projectID) {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "project_id is invalid")
	}
	routeGroupID := strings.TrimSpace(in.RouteGroupID)
	if routeGroupID != "" && !ids.Valid(ids.ModelRouteGroup, routeGroupID) {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "route_group_id is invalid")
	}
	modelSlug := strings.TrimSpace(in.ModelSlug)
	if len(modelSlug) > domain.MaxPolicyModelSlugLen {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "model_slug is too long")
	}
	if in.RequestBytes < 0 || in.RequestBytes > domain.MaxPolicyRequestBytes {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "request_bytes out of range")
	}
	if in.MessageChars < 0 || in.MessageChars > domain.MaxPolicyMessageChars {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "message_chars out of range")
	}
	if len(in.PromptText) > 16384 {
		return EvaluatePolicyResult{}, invalidArgument("prompt_text", errors.New("prompt_text must be at most 16384 bytes"))
	}
	evalAt := s.clock.Now().UTC()
	if in.EvaluatedAt != nil && !in.EvaluatedAt.IsZero() {
		evalAt = in.EvaluatedAt.UTC()
	}

	var (
		secPolicy    domain.SecurityPolicy
		platSettings domain.ModelGatewaySettings
		rows         []sqlc.ModelGatewayPolicy
	)
	err := withGatewayReadBatch(ctx, s.store, authz.ModelGatewayPolicyRead,
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := loadSecurityPolicy(ctx, q, tenantID)
			if err != nil {
				return err
			}
			secPolicy = got
			return nil
		},
		func(q *sqlc.Queries, _, _ string) error {
			got, err := modelGatewaySettings(ctx, q)
			if err != nil {
				return err
			}
			platSettings = got
			return nil
		},
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := q.ListEnabledModelGatewayPolicies(ctx, tenantID)
			if err != nil {
				return fmt.Errorf("list enabled model gateway policies: %w", err)
			}
			rows = got
			return nil
		},
	)
	if err != nil {
		return EvaluatePolicyResult{}, err
	}
	policies, err := decodeModelGatewayPolicies(rows)
	if err != nil {
		return EvaluatePolicyResult{}, err
	}
	d129 := domain.ComputeEffectiveModelGatewayD129(platSettings, secPolicy.ModelGatewayD129Switches)
	return EvaluatePolicyResult{
		ContentInspectionEnabled: secPolicy.ModelGatewayContentRouting,
		Result: mgpolicy.Evaluate(policies, mgpolicy.Input{
			CallerKind:        callerKind,
			ProjectID:         projectID,
			RouteGroupID:      routeGroupID,
			ModelSlug:         modelSlug,
			Protocol:          proto,
			Stream:            in.Stream,
			RequestBytes:      in.RequestBytes,
			NowUTC:            evalAt,
			ContentAvailable:  secPolicy.ModelGatewayContentRouting,
			HasTools:          in.HasTools,
			HasImages:         in.HasImages,
			MessageChars:      in.MessageChars,
			PromptText:        in.PromptText,
			AllowRegex:        d129.PolicyRegex,
			AllowSystemPrompt: d129.PolicySystemPrompt,
		}),
	}, nil
}

func verifyPolicyReferences(ctx context.Context, q *sqlc.Queries, tenantID string, spec domain.ModelGatewayPolicySpec, checkConditions, checkActions bool) error {
	if checkConditions && len(spec.Conditions.ProjectIDs) > 0 {
		found, err := q.ListExistingProjectIDs(ctx, sqlc.ListExistingProjectIDsParams{
			TenantID: tenantID,
			Ids:      spec.Conditions.ProjectIDs,
		})
		if err != nil {
			return fmt.Errorf("verify policy projects: %w", err)
		}
		if len(found) != len(spec.Conditions.ProjectIDs) {
			return errs.New(errs.CodeInvalidArgument, "conditions.project_ids contains an unknown project")
		}
	}
	if checkConditions && len(spec.Conditions.RouteGroupIDs) > 0 {
		found, err := q.ListExistingModelRouteGroupIDs(ctx, sqlc.ListExistingModelRouteGroupIDsParams{
			TenantID: tenantID,
			Ids:      spec.Conditions.RouteGroupIDs,
		})
		if err != nil {
			return fmt.Errorf("verify policy route groups: %w", err)
		}
		if len(found) != len(spec.Conditions.RouteGroupIDs) {
			return errs.New(errs.CodeInvalidArgument, "conditions.route_group_ids contains an unknown route group")
		}
	}
	if checkActions && len(spec.Actions.PreferProviderIDs) > 0 {
		found, err := q.ListExistingModelGatewayProviderIDs(ctx, sqlc.ListExistingModelGatewayProviderIDsParams{
			TenantID: tenantID,
			Ids:      spec.Actions.PreferProviderIDs,
		})
		if err != nil {
			return fmt.Errorf("verify policy providers: %w", err)
		}
		if len(found) != len(spec.Actions.PreferProviderIDs) {
			return errs.New(errs.CodeInvalidArgument, "actions.prefer_provider_ids contains an unknown provider")
		}
	}
	return nil
}

func verifyPolicyD129(ctx context.Context, q *sqlc.Queries, tenantID string, spec domain.ModelGatewayPolicySpec) error {
	if len(spec.Conditions.PromptRegexes) == 0 && spec.Actions.InjectSystemPrompt == nil {
		return nil
	}
	plat, err := modelGatewaySettings(ctx, q)
	if err != nil {
		return err
	}
	secPolicy, err := loadSecurityPolicy(ctx, q, tenantID)
	if err != nil {
		return err
	}
	d129 := domain.ComputeEffectiveModelGatewayD129(plat, secPolicy.ModelGatewayD129Switches)
	if len(spec.Conditions.PromptRegexes) > 0 && !d129.PolicyRegex {
		return errs.New(errs.CodeInvalidState, "conditions.prompt_regexes requires platform allow_policy_regex and tenant model_gateway_policy_regex enabled").
			WithDetails(map[string]any{"field": "conditions.prompt_regexes"})
	}
	if spec.Actions.InjectSystemPrompt != nil && !d129.PolicySystemPrompt {
		return errs.New(errs.CodeInvalidState, "actions.inject_system_prompt requires platform allow_policy_system_prompt and tenant model_gateway_policy_system_prompt enabled").
			WithDetails(map[string]any{"field": "actions.inject_system_prompt"})
	}
	return nil
}

func decodeModelGatewayPolicy(r sqlc.ModelGatewayPolicy) (domain.ModelGatewayPolicy, error) {
	var cond domain.ModelGatewayPolicyConditions
	if len(r.Conditions) > 0 {
		if err := json.Unmarshal(r.Conditions, &cond); err != nil {
			return domain.ModelGatewayPolicy{}, fmt.Errorf("decode conditions of policy %s: %w", r.ID, err)
		}
	}
	var act domain.ModelGatewayPolicyActions
	if len(r.Actions) > 0 {
		if err := json.Unmarshal(r.Actions, &act); err != nil {
			return domain.ModelGatewayPolicy{}, fmt.Errorf("decode actions of policy %s: %w", r.ID, err)
		}
	}
	return domain.ModelGatewayPolicy{
		ID:          r.ID,
		TenantID:    r.TenantID,
		Name:        r.Name,
		Description: r.Description,
		Enabled:     r.Enabled,
		Priority:    int(r.Priority),
		Mode:        r.Mode,
		Conditions:  cond,
		Actions:     act,
		CreatedBy:   r.CreatedBy.String,
		CreatedAt:   r.CreatedAt.Time.UTC(),
		UpdatedAt:   r.UpdatedAt.Time.UTC(),
	}, nil
}

func decodeModelGatewayPolicies(rows []sqlc.ModelGatewayPolicy) ([]domain.ModelGatewayPolicy, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	out := make([]domain.ModelGatewayPolicy, 0, len(rows))
	for _, r := range rows {
		p, err := decodeModelGatewayPolicy(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func mapPolicyErr(err error) error {
	var fe *domain.PolicyFieldError
	if errors.As(err, &fe) {
		return errs.New(errs.CodeInvalidArgument, fe.Error()).WithDetails(map[string]any{"field": fe.Field})
	}
	return errs.Wrap(errs.CodeInvalidArgument, "invalid model gateway policy", err)
}
