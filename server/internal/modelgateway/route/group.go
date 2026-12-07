// 来源：yetone/magpie internal/provider/group.go 的成员展开（一个路由组的成员按顺序展开为"供应商 × Key / 账户"候选，
// fallback.go 的 candidate 列表）@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动：路由组 slug → 成员来自 OpenGent 已发布的不可变版本（members_snapshot，由 Host 经 service 读取），不维护
// 第二套 group/* 配置，也不迁 groupmatch.go / grouprule.go 的模式匹配与规则（成员在发布时已经是确定的连接与后端模型）；
// 账户来自 model_gateway_accounts（启用的、按创建顺序），不读 providers.json / logins.json。

package route

import (
	"cmp"
	"slices"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// Member 是已发布版本中的一个成员，带上它的连接当前可用的账户（Host 解析）。
type Member struct {
	// SnapshotIndex 是成员在发布版本 members_snapshot 中的稳定 0-based 序号（HasSnapshotIndex 为 true 时生效）；
	// 当部分成员因项目可见范围或停用被过滤时保持不变，确保 drain 游标与平滑加权在不同调用项目及健康视图间始终对齐（D-125）。
	SnapshotIndex    int
	HasSnapshotIndex bool
	ProviderID       string
	PluginKey        string
	// Conversion is the connection's conversion location: opengent or backend.
	Conversion   string
	Protocol     wire.Protocol
	BackendModel string
	// EffortRoundDown is the connection's effort rounding (its override or the platform setting): a tie
	// between two levels the upstream takes goes to the lower one.
	EffortRoundDown bool
	Priority        int32
	Weight          int32
	// Accounts 是连接当前启用的账户 ID，按连接中的顺序。
	Accounts []string
	// ConnectionCredential 表示凭据在连接上（外部 connector 的推理凭据）：成员展开为一个不带账户的候选（AccountID 为
	// 空），外部后端的账户池在后端内部调度；Accounts 被忽略。
	ConnectionCredential bool
	// SingleUpstreamAccount is the tenant admin's attestation that the external connection's backend serves its
	// models from one upstream account (item 195): its stored Responses replies may be bound for continuation.
	SingleUpstreamAccount bool
	// Limits 是每个账户的调度限制。
	Limits Limits
	// AccountLimits 是个别账户的调度限制（账户 ID → 限制），覆盖 Limits；不在其中的账户用 Limits。
	AccountLimits map[string]Limits
	// ContextTokens 是目录条目声明的上下文长度（0 表示未知，D-124）。
	ContextTokens int64
	// PricePerMillion / CacheReadPricePerMillion / HasPrice 来自目录条目价格快照，供 cheapest / free_first / free_cheapest 排序（D-124）。
	PricePerMillion          float64
	CacheReadPricePerMillion float64
	HasPrice                 bool
	// ReasoningEffort 是成员级可选默认推理强度覆盖（D-124）。
	ReasoningEffort string
}

// Candidates 按 priority 把成员展开为候选（每个账户一个）；usable 为 nil 或返回 true 的成员才展开（Host 用它排除客户端协议
// 无法转换到的上游协议、未注册插件的连接）。没有账户的成员不产生候选（凭据在连接上的成员除外）。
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
			out = append(out, Candidate{
				Member: i, SnapshotIndex: m.SnapshotIndex, HasSnapshotIndex: m.HasSnapshotIndex,
				ProviderID: m.ProviderID, AccountID: acct, PluginKey: m.PluginKey, Conversion: m.Conversion, Protocol: m.Protocol,
				BackendModel: m.BackendModel, Priority: m.Priority, Weight: m.Weight, Rank: rank, Limits: lim, EffortRoundDown: m.EffortRoundDown,
				SingleUpstreamAccount: m.SingleUpstreamAccount, ContextTokens: m.ContextTokens,
				PricePerMillion: m.PricePerMillion, CacheReadPricePerMillion: m.CacheReadPricePerMillion,
				HasPrice: m.HasPrice, ReasoningEffort: m.ReasoningEffort,
			})
		}
	}
	return out
}
