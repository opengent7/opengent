package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/tzcache"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type EgressRequestInput struct {
	ProjectID string
	Rule      domain.EgressRule
	Reason    string
}

type EgressDecision struct {
	Rule         *domain.EgressRule
	ToTenant     bool
	PortsSet     bool
	ExpiresAtSet bool
}

type pendingMail struct {
	to, locale, key string
	data            map[string]any
}

func requestRule(r sqlc.EgressRuleRequest) domain.EgressRule {
	out := domain.EgressRule{Domain: r.Domain, CIDR: r.Cidr, Ports: r.Ports, Action: "allow"}
	if r.ExpiresAt.Valid {
		at := r.ExpiresAt.Time.UTC()
		out.ExpiresAt = &at
	}
	return out
}

func ruleTarget(r domain.EgressRule) string {
	if r.Domain != "" {
		return r.Domain
	}
	return r.CIDR
}

func portsText(ports []int32) string {
	if len(ports) == 0 {
		ports = []int32{80, 443}
	}
	parts := make([]string, 0, len(ports))
	for _, p := range ports {
		parts = append(parts, strconv.Itoa(int(p)))
	}
	return strings.Join(parts, ", ")
}

func (s *EgressService) CreateRequest(ctx context.Context, in EgressRequestInput) (EgressRuleRequestView, error) {
	in.Reason = strings.TrimSpace(in.Reason)
	if in.Reason == "" || utf8.RuneCountInString(in.Reason) > 1000 {
		return EgressRuleRequestView{}, invalidArgument("reason", errors.New("reason is required (at most 1000 characters)"))
	}
	in.Rule.Action = "allow"
	rule, err := in.Rule.Normalize()
	if err != nil {
		return EgressRuleRequestView{}, egressRuleErr(err)
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return EgressRuleRequestView{}, err
	}
	var (
		out   sqlc.EgressRuleRequest
		mails []pendingMail
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if err := projectVisible(ctx, q, sc.TenantID, in.ProjectID, p); err != nil {
			return err
		}
		role, err := projectRole(ctx, q, sc.TenantID, in.ProjectID, p.UserID)
		if err != nil {
			return err
		}
		if err := authz.CanProject(p, role, authz.ProjectUpdate); err != nil {
			return err
		}
		hide, err := hideTenantEgressRules(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		allows, err := tenantAllowRules(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		if (!hide || authz.CanTenant(p, authz.EgressManage) == nil) && rule.CoveredBy(allows, s.clock.Now()) {
			return errs.New(errs.CodeConflict, "the tenant allowlist already covers this rule; add it directly").
				WithDetails(map[string]any{"covered": true})
		}
		arg := sqlc.CreateEgressRequestParams{
			ID: ids.New(ids.EgressRequest), TenantID: sc.TenantID, ProjectID: in.ProjectID, RequestedBy: p.UserID,
			Domain: rule.Domain, Cidr: rule.CIDR, Ports: rule.Ports, Reason: in.Reason,
		}
		if arg.Ports == nil {
			arg.Ports = []int32{}
		}
		if rule.ExpiresAt != nil {
			arg.ExpiresAt = ts(*rule.ExpiresAt)
		}
		if out, err = q.CreateEgressRequest(ctx, arg); err != nil {
			return err
		}
		if mails, err = s.notifyAdmins(ctx, q, out, rule); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createEgressRuleRequest", ResourceType: "egress_rule_request", ResourceID: out.ID,
			Params: map[string]any{"project_id": in.ProjectID, "domain": rule.Domain, "cidr": rule.CIDR, "ports": rule.Ports, "private": rule.Private()},
		})
	})
	if err != nil {
		return EgressRuleRequestView{}, fmt.Errorf("create egress request: %w", err)
	}
	s.sendMails(ctx, mails)
	return newEgressRuleRequestView(out), nil
}

func (s *EgressService) notifyAdmins(ctx context.Context, q *sqlc.Queries, r sqlc.EgressRuleRequest, rule domain.EgressRule) ([]pendingMail, error) {
	if s.notifier == nil {
		return nil, nil
	}
	admins, err := q.ListActiveTenantAdmins(ctx, r.TenantID)
	if err != nil {
		return nil, err
	}
	requester, err := q.GetUser(ctx, r.RequestedBy)
	if err != nil {
		return nil, err
	}
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: r.TenantID, ID: r.ProjectID})
	if err != nil {
		return nil, err
	}
	data := map[string]any{
		"Requester": requester.Name, "Project": project.Name, "Target": ruleTarget(rule), "Ports": portsText(rule.Ports),
		"Reason": r.Reason, "Private": rule.Private(), "URL": s.notifier.Link("/admin/"),
	}
	var mails []pendingMail
	for _, a := range admins {
		locale := i18n.Resolve(a.Locale)
		if err := s.notifyInApp(ctx, q, r.TenantID, a.ID, locale, "egress_request_created", data, map[string]string{"request_id": r.ID}); err != nil {
			return nil, err
		}
		mails = append(mails, pendingMail{to: a.Email, locale: locale, key: "egress_request_created", data: data})
	}
	return mails, nil
}

func (s *EgressService) notifyInApp(ctx context.Context, q *sqlc.Queries, tenantID, userID, locale, key string, data map[string]any, ref map[string]string) error {
	title, body, err := s.notifier.Render(key, locale, data)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(ref)
	if err != nil {
		return err
	}
	return q.CreateNotification(ctx, sqlc.CreateNotificationParams{
		ID: ids.New(ids.Notification), UserID: userID, TenantID: text(tenantID), Type: strings.ReplaceAll(key, "_", "."),
		Title: title, Body: body, Data: raw, CreatedAt: ts(s.clock.Now()),
	})
}

func (s *EgressService) sendMails(ctx context.Context, mails []pendingMail) {
	for _, m := range mails {
		if err := s.notifier.SendTemplate(ctx, m.to, m.locale, m.key, m.data); err != nil {
			s.logger.DebugContext(ctx, "egress notification mail not sent", "template", m.key, "error", err)
		}
	}
}

type EgressRequestListInput struct {
	ProjectID    string
	Status       string
	PageSize     int
	PageToken    string
	IncludeTotal bool
}

type EgressRequestPage struct {
	Items         []EgressRuleRequestView
	NextPageToken string
	Total         *int64
}

func (s *EgressService) ListRequests(ctx context.Context, in EgressRequestListInput) (*EgressRequestPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	beforeAt, beforeID, size, err := pageArgs(in.PageToken, in.PageSize)
	if err != nil {
		return nil, err
	}
	projectID := in.ProjectID
	canManage := authz.CanTenant(p, authz.EgressManage) == nil
	if projectID == "" {
		if err := authz.CanTenant(p, authz.EgressManage); err != nil {
			return nil, fmt.Errorf("list egress requests: %w", err)
		}
	} else {
		if err := checkProjectVisibleBatch(ctx, s.store, sc.TenantID, projectID, p); err != nil {
			return nil, fmt.Errorf("list egress requests: %w", err)
		}
	}

	var (
		out        []sqlc.EgressRuleRequest
		total      int64
		hideTenant bool
	)
	dataSteps := make([]func(q *sqlc.Queries) error, 0, 3)
	dataSteps = append(dataSteps, func(q *sqlc.Queries) error {
		var lerr error
		out, lerr = q.ListEgressRequests(ctx, sqlc.ListEgressRequestsParams{
			TenantID: sc.TenantID, ProjectID: optText(projectID), Status: optText(in.Status),
			BeforeCreatedAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
		})
		return lerr
	})
	if in.IncludeTotal {
		dataSteps = append(dataSteps, func(q *sqlc.Queries) error {
			var cerr error
			total, cerr = q.CountEgressRequests(ctx, sqlc.CountEgressRequestsParams{
				TenantID: sc.TenantID, ProjectID: optText(projectID), Status: optText(in.Status),
			})
			return cerr
		})
	}
	if !canManage {
		dataSteps = append(dataSteps, func(q *sqlc.Queries) error {
			var herr error
			hideTenant, herr = hideTenantEgressRules(ctx, q, sc.TenantID)
			return herr
		})
	}
	err = withScopeReadBatch(ctx, s.store, store.Scope{
		TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true,
	}, dataSteps...)
	if err != nil {
		return nil, fmt.Errorf("list egress requests: %w", err)
	}

	page := &EgressRequestPage{}
	out, page.NextPageToken = paginate(out, size, func(r sqlc.EgressRuleRequest) (time.Time, string) { return r.CreatedAt.Time, r.ID })
	if in.IncludeTotal {
		page.Total = &total
	}
	if !canManage && hideTenant {
		if err := s.hideTenantRuleIDs(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, out); err != nil {
			return nil, fmt.Errorf("list egress requests: %w", err)
		}
	}
	page.Items = newEgressRuleRequestViews(out)
	return page, nil
}

func checkProjectVisibleBatch(ctx context.Context, st Store, tenantID, projectID string, p authz.Principal) error {
	var role string
	err := withScopeReadBatch(ctx, st, store.Scope{TenantID: tenantID, UserID: p.UserID, ReadOnly: true},
		func(q *sqlc.Queries) error {
			if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: projectID}); err != nil {
				return notFoundOr(err, "project")
			}
			return nil
		},
		func(q *sqlc.Queries) error {
			var rerr error
			role, rerr = q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
				TenantID: tenantID, ProjectID: projectID, UserID: p.UserID,
			})
			if rerr != nil && !errors.Is(rerr, pgx.ErrNoRows) {
				return rerr
			}
			return nil
		},
	)
	if err != nil {
		return err
	}
	return authz.CanProject(p, role, authz.ProjectRead)
}

func (s *EgressService) hideTenantRuleIDs(ctx context.Context, sc store.Scope, reqs []sqlc.EgressRuleRequest) error {
	uniqueRuleIDs := make([]string, 0, len(reqs))
	seen := make(map[string]struct{}, len(reqs))
	for i := range reqs {
		id := reqs[i].RuleID
		if !id.Valid || id.String == "" {
			continue
		}
		if _, ok := seen[id.String]; ok {
			continue
		}
		seen[id.String] = struct{}{}
		uniqueRuleIDs = append(uniqueRuleIDs, id.String)
	}
	var keep map[string]bool
	if len(uniqueRuleIDs) > 0 {
		keep = make(map[string]bool, len(uniqueRuleIDs))
		steps := make([]func(q *sqlc.Queries) error, len(uniqueRuleIDs))
		for i, ruleID := range uniqueRuleIDs {
			steps[i] = func(q *sqlc.Queries) error {
				r, err := q.GetEgressRule(ctx, sqlc.GetEgressRuleParams{TenantID: sc.TenantID, ID: ruleID})
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						keep[ruleID] = false
						return nil
					}
					return err
				}
				keep[ruleID] = r.ProjectID.Valid
				return nil
			}
		}
		if err := withScopeReadBatch(ctx, s.store, store.Scope{
			TenantID: sc.TenantID, UserID: sc.UserID, ReadOnly: true,
		}, steps...); err != nil {
			return err
		}
	}
	for i := range reqs {
		if reqs[i].RuleID.Valid && !keep[reqs[i].RuleID.String] {
			reqs[i].RuleID = pgtype.Text{}
		}
	}
	return nil
}

func (s *EgressService) Approve(ctx context.Context, requestID string, d EgressDecision) (EgressRuleRequestView, error) {
	return s.decide(ctx, requestID, "approved", "", &d)
}

func (s *EgressService) Reject(ctx context.Context, requestID, reason string) (EgressRuleRequestView, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > 1000 {
		return EgressRuleRequestView{}, invalidArgument("reason", errors.New("a rejection reason is required (at most 1000 characters)"))
	}
	return s.decide(ctx, requestID, "rejected", reason, nil)
}

func (s *EgressService) decide(ctx context.Context, requestID, status, reason string, d *EgressDecision) (EgressRuleRequestView, error) {
	sc, p, err := tenantAuth(ctx, authz.EgressManage)
	if err != nil {
		return EgressRuleRequestView{}, err
	}
	var (
		out   sqlc.EgressRuleRequest
		mails []pendingMail
	)
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		r, err := q.LockEgressRequest(ctx, sqlc.LockEgressRequestParams{TenantID: sc.TenantID, ID: requestID})
		if err != nil {
			return notFoundOr(err, "egress_rule_request")
		}
		if r.Status != "pending" {
			return errs.New(errs.CodeInvalidState, "the request has already been decided").WithDetails(map[string]any{"status": r.Status})
		}
		rule := requestRule(r)
		arg := sqlc.DecideEgressRequestParams{
			TenantID: sc.TenantID, ID: r.ID, Status: status, DecidedBy: text(p.UserID), DecidedAt: ts(s.clock.Now()), DecisionReason: reason,
		}
		params := map[string]any{"project_id": r.ProjectID}
		if status == "approved" {
			if d.Rule != nil {
				var merr error
				rule, merr = mergeEgressApprovalRule(rule, d, s.clock.Now())
				if merr != nil {
					return merr
				}
			}
			projectID := r.ProjectID
			if d.ToTenant {
				projectID = ""
			}
			created, err := insertEgressRule(ctx, q, sc.TenantID, projectID, rule, r.Reason, "request", p.UserID)
			if err != nil {
				return err
			}
			arg.RuleID = text(created.ID)
			if err := s.scheduleExpiry(ctx, tx, created); err != nil {
				return err
			}
			if err := s.changed(ctx, tx); err != nil {
				return err
			}
			params["rule_id"], params["to_tenant"], params["rule"] = created.ID, d.ToTenant, ruleParams(projectID, rule)
		} else {
			params["reason"] = reason
		}
		if out, err = q.DecideEgressRequest(ctx, arg); err != nil {
			return err
		}
		if mails, err = s.notifyRequester(ctx, q, r, rule, status == "approved", reason); err != nil {
			return err
		}
		action := "approveEgressRuleRequest"
		if status == "rejected" {
			action = "rejectEgressRuleRequest"
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: action, ResourceType: "egress_rule_request", ResourceID: r.ID, Params: params})
	})
	if err != nil {
		return EgressRuleRequestView{}, fmt.Errorf("%s egress request %s: %w", status, requestID, err)
	}
	s.sendMails(ctx, mails)
	return newEgressRuleRequestView(out), nil
}

func mergeEgressApprovalRule(requestedRule domain.EgressRule, d *EgressDecision, now time.Time) (domain.EgressRule, error) {
	if d == nil || d.Rule == nil {
		return requestedRule, nil
	}
	merged := *d.Rule
	if merged.Domain == "" && merged.CIDR == "" {
		merged.Domain = requestedRule.Domain
		merged.CIDR = requestedRule.CIDR
	}
	if !d.PortsSet && len(merged.Ports) == 0 {
		merged.Ports = requestedRule.Ports
	}
	if !d.ExpiresAtSet && merged.ExpiresAt == nil {
		merged.ExpiresAt = requestedRule.ExpiresAt
	}
	merged.Action = "allow"
	rule, err := merged.Normalize()
	if err != nil {
		return domain.EgressRule{}, egressRuleErr(err)
	}
	if !rule.CoveredBy([]domain.EgressRule{requestedRule}, now) {
		return domain.EgressRule{}, invalidArgument("rule", errors.New("approved rule must not expand the requested scope"))
	}
	return rule, nil
}

func (s *EgressService) notifyRequester(ctx context.Context, q *sqlc.Queries, r sqlc.EgressRuleRequest, rule domain.EgressRule, approved bool, reason string) ([]pendingMail, error) {
	if s.notifier == nil {
		return nil, nil
	}
	u, err := q.GetUser(ctx, r.RequestedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: r.TenantID, ID: r.ProjectID})
	if err != nil {
		return nil, err
	}
	locale := i18n.Resolve(u.Locale.String)
	data := map[string]any{"Project": project.Name, "Target": ruleTarget(rule), "Approved": approved, "Reason": reason}
	if err := s.notifyInApp(ctx, q, r.TenantID, u.ID, locale, "egress_request_decided", data, map[string]string{"request_id": r.ID}); err != nil {
		return nil, err
	}
	return []pendingMail{{to: u.Email, locale: locale, key: "egress_request_decided", data: data}}, nil
}

func (s *EgressService) NotifyEgressExpiry(ctx context.Context, tenantID, ruleID string, expiresAt time.Time) error {
	if s.notifier == nil {
		return nil
	}
	var mails []pendingMail
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		r, err := q.GetEgressRule(ctx, sqlc.GetEgressRuleParams{TenantID: tenantID, ID: ruleID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !r.ExpiresAt.Valid || !r.ExpiresAt.Time.Equal(expiresAt) {
			return nil
		}
		view, err := loadView(ctx, q, tenantID)
		if err != nil {
			return err
		}
		hideRef := false
		if !r.ProjectID.Valid {
			if hideRef, err = hideTenantEgressRules(ctx, q, tenantID); err != nil {
				return err
			}
		}
		recipients := []string{r.CreatedBy}
		if r.Source == "request" {
			requesters, err := q.ListEgressRuleRequesters(ctx, sqlc.ListEgressRuleRequestersParams{TenantID: tenantID, RuleID: text(ruleID)})
			if err != nil {
				return err
			}
			for _, uid := range requesters {
				if uid != r.CreatedBy {
					recipients = append(recipients, uid)
				}
			}
		}
		users, err := q.ListUsersByIDs(ctx, recipients)
		if err != nil {
			return err
		}
		usersByID := make(map[string]sqlc.User, len(users))
		for _, u := range users {
			usersByID[u.ID] = u
		}
		for _, uid := range recipients {
			u, ok := usersByID[uid]
			if !ok {
				continue
			}
			locale := i18n.Resolve(u.Locale.String, view.DefaultLocale)
			tz := view.DefaultTimezone
			if u.Timezone.Valid && u.Timezone.String != "" {
				tz = u.Timezone.String
			}
			loc, lerr := tzcache.Load(tz)
			if lerr != nil {
				loc = time.UTC
			}
			data := map[string]any{"Target": ruleTarget(ruleFromRow(r)), "ExpiresAt": expiresAt.In(loc).Format("2006-01-02 15:04 MST")}
			ref := map[string]string{"rule_id": ruleID}
			if hideRef && !u.IsSuperAdmin {
				m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: tenantID, UserID: u.ID})
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				if err != nil || m.Role != authz.TenantAdmin {
					ref = map[string]string{}
				}
			}
			if err := s.notifyInApp(ctx, q, tenantID, u.ID, locale, "egress_rule_expiring", data, ref); err != nil {
				return err
			}
			mails = append(mails, pendingMail{to: u.Email, locale: locale, key: "egress_rule_expiring", data: data})
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("notify expiry of %s: %w", ruleID, err)
	}
	s.sendMails(ctx, mails)
	return nil
}
