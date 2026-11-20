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
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// EgressRequestInput 是项目的出站放行申请（需求文档 §8.6.7"项目级规则与审批"）。
type EgressRequestInput struct {
	ProjectID string
	Rule      domain.EgressRule
	Reason    string
}

// EgressDecision 是批准申请时的可选修改：Rule 非空时替换申请的范围（例如收窄）；ToTenant 为真时升级为租户级规则。
type EgressDecision struct {
	Rule     *domain.EgressRule
	ToTenant bool
}

// pendingMail 是事务提交后要发送的邮件。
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

// CreateRequest 提交放行申请（项目管理员）：申请的必须是放行规则，云元数据地址不接受；已被租户白名单覆盖的不需要申请。
// 通知本租户的租户管理员（站内信 + 邮件）。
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
		// 隐藏租户级出站规则（第 197 项）时，不能管理出站的调用者不做"已被租户白名单覆盖"的检查（第 332 项）：409 covered 会透露某个
		// 域名在租户白名单中；申请照常提交，由租户管理员处理。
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

// notifyAdmins 为每位租户管理员写站内信（同一事务），返回提交后要发送的邮件。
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

// sendMails 在事务提交后尽力发送邮件；失败只记录日志（站内信已写入）。
func (s *EgressService) sendMails(ctx context.Context, mails []pendingMail) {
	for _, m := range mails {
		if err := s.notifier.SendTemplate(ctx, m.to, m.locale, m.key, m.data); err != nil {
			s.logger.DebugContext(ctx, "egress notification mail not sent", "template", m.key, "error", err)
		}
	}
}

// EgressRequestListInput 是申请列表的筛选与分页参数。
type EgressRequestListInput struct {
	ProjectID    string
	Status       string
	PageSize     int
	PageToken    string
	IncludeTotal bool
}

// EgressRequestPage 是一页申请（最新的在前）；Total 只在 IncludeTotal 时有值。
type EgressRequestPage struct {
	Items         []EgressRuleRequestView
	NextPageToken string
	Total         *int64
}

// ListRequests 返回申请：不指定项目时只有租户管理员可以查看全部；指定项目时项目成员可以查看。
func (s *EgressService) ListRequests(ctx context.Context, in EgressRequestListInput) (*EgressRequestPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	cur, err := pagination.Decode(in.PageToken)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	beforeAt, beforeID, err := cursorArgs(cur)
	if err != nil {
		return nil, err
	}
	size := pagination.PageSize(in.PageSize)
	projectID := in.ProjectID
	var out []sqlc.EgressRuleRequest
	page := &EgressRequestPage{}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if projectID == "" {
			if err := authz.CanTenant(p, authz.EgressManage); err != nil {
				return err
			}
		} else if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
			return err
		}
		out, err = q.ListEgressRequests(ctx, sqlc.ListEgressRequestsParams{
			TenantID: sc.TenantID, ProjectID: optText(projectID), Status: optText(in.Status),
			BeforeCreatedAt: beforeAt, BeforeID: beforeID,
			PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		if len(out) > size {
			out = out[:size]
			last := out[size-1]
			page.NextPageToken = pagination.Encode(pagination.Cursor{
				CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.ID,
			})
		}
		if in.IncludeTotal {
			total, err := q.CountEgressRequests(ctx, sqlc.CountEgressRequestsParams{
				TenantID: sc.TenantID, ProjectID: optText(projectID), Status: optText(in.Status),
			})
			if err != nil {
				return err
			}
			page.Total = &total
		}
		if authz.CanTenant(p, authz.EgressManage) == nil {
			return nil
		}
		return hideTenantRuleIDs(ctx, q, sc.TenantID, out)
	})
	if err != nil {
		return nil, fmt.Errorf("list egress requests: %w", err)
	}
	page.Items = newEgressRuleRequestViews(out)
	return page, nil
}

// hideTenantRuleIDs 在隐藏租户级出站规则（第 197 项）时去掉申请上指向租户级规则（或已不存在的规则）的 rule_id（第 332 项）：不能管理
// 出站的调用者不能从批准的申请拿到租户级规则的 ID。域名、端口与状态是申请人自己提交的，照常返回。
func hideTenantRuleIDs(ctx context.Context, q *sqlc.Queries, tenantID string, reqs []sqlc.EgressRuleRequest) error {
	hide, err := hideTenantEgressRules(ctx, q, tenantID)
	if err != nil || !hide {
		return err
	}
	project := map[string]bool{}
	for i := range reqs {
		id := reqs[i].RuleID
		if !id.Valid {
			continue
		}
		keep, seen := project[id.String]
		if !seen {
			r, err := q.GetEgressRule(ctx, sqlc.GetEgressRuleParams{TenantID: tenantID, ID: id.String})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			keep = err == nil && r.ProjectID.Valid
			project[id.String] = keep
		}
		if !keep {
			reqs[i].RuleID = pgtype.Text{}
		}
	}
	return nil
}

// Approve 批准申请（租户管理员）：按申请（或批准时修改后）的范围创建规则，可升级为租户级；60 秒内下发。通知申请人。
func (s *EgressService) Approve(ctx context.Context, requestID string, d EgressDecision) (EgressRuleRequestView, error) {
	return s.decide(ctx, requestID, "approved", "", &d)
}

// Reject 拒绝申请（租户管理员），必须填写原因。通知申请人。
func (s *EgressService) Reject(ctx context.Context, requestID, reason string) (EgressRuleRequestView, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > 1000 {
		return EgressRuleRequestView{}, invalidArgument("reason", errors.New("a rejection reason is required (at most 1000 characters)"))
	}
	return s.decide(ctx, requestID, "rejected", reason, nil)
}

func (s *EgressService) decide(ctx context.Context, requestID, status, reason string, d *EgressDecision) (EgressRuleRequestView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return EgressRuleRequestView{}, err
	}
	if err := authz.CanTenant(p, authz.EgressManage); err != nil {
		return EgressRuleRequestView{}, err
	}
	var (
		out   sqlc.EgressRuleRequest
		mails []pendingMail
	)
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		r, err := q.LockEgressRequest(ctx, sqlc.LockEgressRequestParams{TenantID: sc.TenantID, ID: requestID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("egress_rule_request")
		}
		if err != nil {
			return err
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
			requestedRule := rule
			if d.Rule != nil {
				d.Rule.Action = "allow"
				if rule, err = d.Rule.Normalize(); err != nil {
					return egressRuleErr(err)
				}
				if !rule.CoveredBy([]domain.EgressRule{requestedRule}, s.clock.Now()) {
					return invalidArgument("rule", errors.New("approved rule must not expand the requested scope"))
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

// NotifyEgressExpiry 提醒临时规则即将到期（规则的创建者；来自申请的规则另提醒申请人）。规则已删除或到期时间已变时什么也不做。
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
		// 隐藏租户级出站规则（第 197 项）时，给不能管理出站的申请人的租户级规则到期提醒不带 rule_id（第 332 项）。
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
		for _, uid := range recipients {
			u, err := q.GetUser(ctx, uid)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			locale := i18n.Resolve(u.Locale.String, view.DefaultLocale)
			tz := view.DefaultTimezone
			if u.Timezone.Valid && u.Timezone.String != "" {
				tz = u.Timezone.String
			}
			loc, lerr := time.LoadLocation(tz)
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
