package domain

import (
	"math/big"
	"strings"
	"time"
)

// 后端实费仅租户管理员可见且不分摊到成员；报表覆盖目录估算但不删原账本记录。

const LLMCostSourceBackend = "backend"

const (
	BackendCostDefaultDays = 7
	BackendCostMaxDays     = 30
)

type BackendCostSwitches struct {
	RecordBackendCost bool `json:"record_backend_cost"`
}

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

type BackendCostAmounts struct {
	Unit, Currency string
	// Actual 为实扣（Sub2API 美元 / New API 额度点数），Standard 为 Sub2API 标准美元价，ActualUSD 为折算美元。
	Actual, Standard, ActualUSD string
	QuotaPerUnit                string
}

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
