package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// EgressRuleView 是 EgressService 返回给 HTTP 层的出站规则。时间为 UTC；ProjectID 为空表示租户级规则；
// Ports 不为 nil（没有端口限制时为空切片）。
type EgressRuleView struct {
	ID          string
	ProjectID   string
	Domain      string
	CIDR        string
	Ports       []int32
	Action      string
	Description string
	Source      string
	// Private 表示规则指向私有地址段（需求文档 §8.6.7）。
	Private   bool
	CreatedBy string
	ExpiresAt *time.Time
	CreatedAt time.Time
}

// EgressRuleRequestView 是 EgressService 返回给 HTTP 层的出站放行申请。可空的 ID 以空字符串表示没有。
type EgressRuleRequestView struct {
	ID             string
	ProjectID      string
	RequestedBy    string
	Domain         string
	CIDR           string
	Ports          []int32
	Reason         string
	Status         string
	Private        bool
	DecidedBy      string
	DecisionReason string
	RuleID         string
	ExpiresAt      *time.Time
	DecidedAt      *time.Time
	CreatedAt      time.Time
}

// EgressBlockView 是一条出站拦截记录。
type EgressBlockView struct {
	ID          string
	InstanceID  string
	ProjectID   string
	Host        string
	Addr        string
	Port        int32
	Reason      string
	Count       int32
	FirstSeenAt time.Time
	LastSeenAt  time.Time
}

func newEgressRuleView(r sqlc.EgressRule) EgressRuleView {
	rule := domain.EgressRule{Domain: r.Domain, CIDR: r.Cidr, Ports: r.Ports, Action: r.Action}
	return EgressRuleView{
		ID: r.ID, ProjectID: r.ProjectID.String, Domain: r.Domain, CIDR: r.Cidr, Ports: append([]int32{}, r.Ports...),
		Action: r.Action, Description: r.Description, Source: r.Source, Private: rule.Private(), CreatedBy: r.CreatedBy,
		ExpiresAt: utcTimePtr(r.ExpiresAt), CreatedAt: r.CreatedAt.Time.UTC(),
	}
}

func newEgressRuleViews(rows []sqlc.EgressRule) []EgressRuleView {
	out := make([]EgressRuleView, 0, len(rows))
	for _, r := range rows {
		out = append(out, newEgressRuleView(r))
	}
	return out
}

func newEgressRuleRequestView(r sqlc.EgressRuleRequest) EgressRuleRequestView {
	rule := domain.EgressRule{Domain: r.Domain, CIDR: r.Cidr, Ports: r.Ports, Action: "allow"}
	return EgressRuleRequestView{
		ID: r.ID, ProjectID: r.ProjectID, RequestedBy: r.RequestedBy, Domain: r.Domain, CIDR: r.Cidr,
		Ports: append([]int32{}, r.Ports...), Reason: r.Reason, Status: r.Status, Private: rule.Private(),
		DecidedBy: r.DecidedBy.String, DecisionReason: r.DecisionReason, RuleID: r.RuleID.String,
		ExpiresAt: utcTimePtr(r.ExpiresAt), DecidedAt: utcTimePtr(r.DecidedAt), CreatedAt: r.CreatedAt.Time.UTC(),
	}
}

func newEgressRuleRequestViews(rows []sqlc.EgressRuleRequest) []EgressRuleRequestView {
	out := make([]EgressRuleRequestView, 0, len(rows))
	for _, r := range rows {
		out = append(out, newEgressRuleRequestView(r))
	}
	return out
}

func newEgressBlockViews(rows []sqlc.EgressBlock) []EgressBlockView {
	out := make([]EgressBlockView, 0, len(rows))
	for _, b := range rows {
		out = append(out, EgressBlockView{
			ID: b.ID, InstanceID: b.InstanceID, ProjectID: b.ProjectID, Host: b.Host, Addr: b.Addr, Port: b.Port,
			Reason: b.Reason, Count: b.Count, FirstSeenAt: b.FirstSeenAt.Time.UTC(), LastSeenAt: b.LastSeenAt.Time.UTC(),
		})
	}
	return out
}
