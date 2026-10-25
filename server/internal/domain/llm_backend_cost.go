package domain

import (
	"math/big"
	"strings"
	"time"
)

// 外部后端上报的实际费用（`用户待确认下.md` 第 202 项，D-083 / D-084 规则：默认不入账，产品决定 162、166 保持为默认）。租户安全策略
// record_backend_cost 开启后，租户管理员同步的后端逐条费用写成单独的费用口径（cost_source = backend）：原始单位与金额，能换算时的美元，
// 以及对应尝试被冲销的目录估算（报表中替代，账本中不删除）。只对租户管理员可见、不分摊到成员、不改变成员可见的数字。

// LLMCostSourceBackend 是后端上报费用的费用来源（llm_backend_costs.cost_source）。
const LLMCostSourceBackend = "backend"

// 后端费用报表的日期范围。
const (
	// BackendCostDefaultDays 是报表默认覆盖的天数（含今天）。
	BackendCostDefaultDays = 7
	// BackendCostMaxDays 是报表一次最多覆盖的天数；后端费用与尝试记录一样只保留 30 天。
	BackendCostMaxDays = 30
)

// BackendCostSwitches 是租户安全策略中后端实际费用的可选行为。零值表示默认值（不记录）。
type BackendCostSwitches struct {
	// RecordBackendCost 允许记录外部后端上报的实际费用（第 202 项，默认 false）。
	RecordBackendCost bool `json:"record_backend_cost"`
}

// BackendCostDayRange 校验并补全后端费用报表的日期范围（UTC 日期，含两端）：没有给出时为最近 BackendCostDefaultDays 天；结束不能早于
// 开始、不能晚于今天；最多 BackendCostMaxDays 天；开始不能早于今天之前 ReconcileRetentionDays-1 天。返回的错误是带字段的 *GatewayFieldError。
func BackendCostDayRange(from, to *time.Time, now time.Time) (time.Time, time.Time, error) {
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) }
	today := day(now.UTC())
	end := today
	if to != nil {
		end = day(*to)
	}
	start := end.AddDate(0, 0, -(BackendCostDefaultDays - 1))
	if from != nil {
		start = day(*from)
	}
	oldest := today.AddDate(0, 0, -(ReconcileRetentionDays - 1))
	if from == nil && start.Before(oldest) {
		start = oldest
	}
	switch {
	case end.After(today):
		return time.Time{}, time.Time{}, gatewayErr("to", "must not be after today")
	case start.After(end):
		return time.Time{}, time.Time{}, gatewayErr("from", "must not be after to")
	case start.Before(oldest):
		return time.Time{}, time.Time{}, gatewayErr("from", "must be within the last 30 days (backend costs are kept 30 days)")
	case end.Sub(start) > (BackendCostMaxDays-1)*24*time.Hour:
		return time.Time{}, time.Time{}, gatewayErr("to", "the range must be at most 30 days")
	}
	return start, end, nil
}

// BackendCostAmounts 是一条后端记录写入的金额（十进制字符串，空表示没有）。
type BackendCostAmounts struct {
	// Unit 是原始单位（usd / quota_points）；Currency 在原始单位是美元时为 USD。
	Unit, Currency string
	// Actual 是实际扣除（Sub2API actual_cost、New API 额度点数），Standard 是标准费用（Sub2API，美元），ActualUSD 是换算为美元的实际扣除。
	Actual, Standard, ActualUSD string
	// QuotaPerUnit 是 New API 换算所用的 QuotaPerUnit（没有换算时为空）。
	QuotaPerUnit string
}

// BackendCostFrom 计算一条后端记录的金额：unit 为后端金额的单位（"usd" 或 "quota_points"）；standard / actual 是后端按口径分列的费用，
// quota 是记录的额度原值（New API 的额度点数，没有分列的实际扣除时使用）；quotaPerUnit 是可用的 QuotaPerUnit（New API 连接打开了
// reconcile_quota_per_unit 且后端报告了正数时，否则为空）。不是数字的金额视为没有。
func BackendCostFrom(unit, standard, actual, quota, quotaPerUnit string) BackendCostAmounts {
	num := func(v string) string {
		v = strings.TrimSpace(v)
		if _, ok := new(big.Rat).SetString(v); v == "" || !ok {
			return ""
		}
		return v
	}
	out := BackendCostAmounts{Unit: unit, Actual: num(actual)}
	if out.Actual == "" {
		out.Actual = num(quota)
	}
	if unit == "usd" {
		out.Currency, out.Standard, out.ActualUSD = "USD", num(standard), out.Actual
		return out
	}
	if out.Actual != "" && quotaPerUnit != "" {
		if usd := QuotaToUSD(out.Actual, quotaPerUnit); usd != "" {
			out.ActualUSD, out.QuotaPerUnit = usd, quotaPerUnit
		}
	}
	return out
}
