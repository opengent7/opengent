// 来源：yetone/magpie internal/provider/group.go 的成员展开（一个路由组的成员按顺序展开为"供应商 × Key / 账户"候选，
// fallback.go 的 candidate 列表）@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package route

import (
	"cmp"
	"slices"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

type Member struct {
	// members_snapshot 稳定 0-based 序号，过滤成员时不变以保持 drain/加权对齐。
	SnapshotIndex    int
	HasSnapshotIndex bool
	ProviderID       string
	PluginKey        string
	Conversion       string
	Protocol         wire.Protocol
	BackendModel     string
	EffortRoundDown  bool
	Priority         int32
	Weight           int32
	Accounts         []string
	// 外部 connector 连接级凭据：展开为单一 AccountID="" 候选，忽略 Accounts。
	ConnectionCredential bool
	// 租户管理员声明外部后端单账户服务，允许绑定 Responses continuation。
	SingleUpstreamAccount    bool
	Limits                   Limits
	AccountLimits            map[string]Limits
	AccountQuotas            map[string]AccountQuota
	ContextTokens            int64
	PricePerMillion          float64
	CacheReadPricePerMillion float64
	HasPrice                 bool
	ReasoningEffort          string
	UseFirst                 bool
	NoStandIn                bool
}

func Candidates(members []Member, usable func(Member) bool) []Candidate {
	idx := make([]int, len(members))
	for i := range idx {
		idx[i] = i
	}
	slices.SortStableFunc(idx, func(a, b int) int { return cmp.Compare(members[a].Priority, members[b].Priority) })
	var out []Candidate
	for _, i := range idx {
		m := members[i]
		if usable != nil && !usable(m) {
			continue
		}
		accounts := m.Accounts
		if m.ConnectionCredential {
			accounts = []string{""}
		}
		for rank, acct := range accounts {
			lim := m.Limits
			if l, ok := m.AccountLimits[acct]; ok {
				lim = l
			}
			quota := m.AccountQuotas[acct]
			out = append(out, Candidate{
				Member: i, SnapshotIndex: m.SnapshotIndex, HasSnapshotIndex: m.HasSnapshotIndex,
				ProviderID: m.ProviderID, AccountID: acct, PluginKey: m.PluginKey, Conversion: m.Conversion, Protocol: m.Protocol,
				BackendModel: m.BackendModel, Priority: m.Priority, Weight: m.Weight, Rank: rank, Limits: lim, EffortRoundDown: m.EffortRoundDown,
				SingleUpstreamAccount: m.SingleUpstreamAccount, ContextTokens: m.ContextTokens,
				PricePerMillion: m.PricePerMillion, CacheReadPricePerMillion: m.CacheReadPricePerMillion,
				HasPrice: m.HasPrice, ReasoningEffort: m.ReasoningEffort,
				UseFirst: m.UseFirst, NoStandIn: m.NoStandIn, Quota: quota,
			})
		}
	}
	return out
}
