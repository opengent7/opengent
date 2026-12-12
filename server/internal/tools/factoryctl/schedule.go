package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

type ExpectedScheduleEntry struct {
	Automation      string `json:"automation"`
	DisplayName     string `json:"displayName"`
	Enabled         bool   `json:"enabled"`
	Stage           string `json:"stage"`
	ScheduledTaskID string `json:"scheduledTaskId,omitempty"`
	UTCCron         string `json:"utcCron"`
	TimeZone        string `json:"timeZone"`
	LocalTimeOfDay  string `json:"localTimeOfDay"`
	LocalWeekdays   []int  `json:"localWeekdays,omitempty"`
	ThinPrompt      string `json:"thinPrompt"`
}

type ScheduleDiffItem struct {
	Automation      string   `json:"automation"`
	ScheduledTaskID string   `json:"scheduledTaskId,omitempty"`
	Status          string   `json:"status"` // in_sync | drift | missing
	Differences     []string `json:"differences,omitempty"`
}

type SchedulePlanOutput struct {
	TimeZone string                  `json:"timeZone"`
	Expected []ExpectedScheduleEntry `json:"expected"`
	Diffs    []ScheduleDiffItem      `json:"diffs,omitempty"`
}

type T3ScheduledTaskList struct {
	Tasks []T3ScheduledTask `json:"tasks"`
}

type T3ScheduledTask struct {
	ScheduledTaskID string `json:"scheduledTaskId"`
	Title           string `json:"title"`
	Prompt          string `json:"prompt"`
	Enabled         bool   `json:"enabled"`
	Schedule        struct {
		Type      string `json:"type"`
		TimeOfDay string `json:"timeOfDay"`
		Weekdays  []int  `json:"weekdays"`
	} `json:"schedule"`
}

func BuildSchedulePlan(loaded *LoadedFactory, current *T3ScheduledTaskList) (*SchedulePlanOutput, error) {
	tzName := "UTC"
	if loaded.Manifest.XOpengent != nil && loaded.Manifest.XOpengent.TimeZone != "" {
		tzName = loaded.Manifest.XOpengent.TimeZone
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		return nil, fmt.Errorf("load timezone %q: %w", tzName, err)
	}

	out := &SchedulePlanOutput{TimeZone: tzName}
	slugs := sortedKeys(loaded.Automations)
	for _, slug := range slugs {
		auto := loaded.Automations[slug]
		for _, tr := range auto.Triggers {
			if tr.Provider != "schedule" || tr.Event != "cron_fired" || tr.Schedule == nil {
				continue
			}
			localTime, localDays, cerr := utcCronToLocalFixedTime(tr.Schedule.Cron, loc)
			if cerr != nil {
				return nil, fmt.Errorf("automation %s cron %q: %w", slug, tr.Schedule.Cron, cerr)
			}
			taskID := ""
			if auto.XOpengent != nil {
				taskID = auto.XOpengent.ScheduledTaskID
			}
			display := auto.DisplayName
			if display == "" {
				display = slug
			}
			out.Expected = append(out.Expected, ExpectedScheduleEntry{
				Automation:      slug,
				DisplayName:     display,
				Enabled:         auto.IsEnabled(),
				Stage:           auto.Stage,
				ScheduledTaskID: taskID,
				UTCCron:         tr.Schedule.Cron,
				TimeZone:        tzName,
				LocalTimeOfDay:  localTime,
				LocalWeekdays:   localDays,
				ThinPrompt:      renderThinPrompt(slug, auto),
			})
		}
	}

	if current != nil {
		byID := map[string]T3ScheduledTask{}
		byTitle := map[string]T3ScheduledTask{}
		for _, t := range current.Tasks {
			byID[t.ScheduledTaskID] = t
			byTitle[t.Title] = t
		}
		for _, exp := range out.Expected {
			actual, ok := byID[exp.ScheduledTaskID]
			if !ok {
				actual, ok = byTitle[exp.DisplayName]
			}
			if !ok {
				out.Diffs = append(out.Diffs, ScheduleDiffItem{
					Automation:      exp.Automation,
					ScheduledTaskID: exp.ScheduledTaskID,
					Status:          "missing",
					Differences:     []string{"no matching T3 scheduled task found"},
				})
				continue
			}
			var diffs []string
			if actual.Enabled != exp.Enabled {
				diffs = append(diffs, fmt.Sprintf("enabled: actual=%v expected=%v", actual.Enabled, exp.Enabled))
			}
			if actual.Schedule.Type != "fixed_time" {
				diffs = append(diffs, fmt.Sprintf("schedule.type: actual=%q expected=\"fixed_time\"", actual.Schedule.Type))
			}
			if actual.Schedule.TimeOfDay != exp.LocalTimeOfDay {
				diffs = append(diffs, fmt.Sprintf("schedule.timeOfDay: actual=%q expected=%q", actual.Schedule.TimeOfDay, exp.LocalTimeOfDay))
			}
			if !slices.Equal(actual.Schedule.Weekdays, exp.LocalWeekdays) {
				diffs = append(diffs, fmt.Sprintf("schedule.weekdays: actual=%v expected=%v", actual.Schedule.Weekdays, exp.LocalWeekdays))
			}
			if strings.TrimSpace(actual.Prompt) != strings.TrimSpace(exp.ThinPrompt) {
				diffs = append(diffs, "prompt: inline prompt differs from canonical thin trigger")
			}
			status := "in_sync"
			if len(diffs) > 0 {
				status = "drift"
			}
			out.Diffs = append(out.Diffs, ScheduleDiffItem{
				Automation:      exp.Automation,
				ScheduledTaskID: actual.ScheduledTaskID,
				Status:          status,
				Differences:     diffs,
			})
		}
	}
	return out, nil
}

func renderThinPrompt(slug string, auto *AutomationDef) string {
	switch slug {
	case "self-improvement":
		return strings.TrimSpace(`
[Self-Improvement]

在 OpenGent 项目中执行仓库统一 Factory Spec 定义的 self-improvement Automation。

1. 读取 AGENTS.md、.factory/factory.yaml 与 .factory/automations/self-improvement/automation.md；
2. 先执行 make factory-check 校验规范完整性；
3. 严格按 .factory/stages/measure.md 与统一 Blueprint 推进增量评分、PR 状态对账、V2 账本更新（通过 factoryctl）与防过拟合门禁判定；
4. 仅使用当前已授权的工具与操作范围，严禁记录任何明文密钥/Token；规范缺失、校验失败或环境不满足时直接报告 BLOCKED，不得自行推断规则、阈值或发布授权。
`)
	case "t3-sync":
		return strings.TrimSpace(`
在 OpenGent 项目中执行仓库统一 Factory Spec 定义的 t3-sync Automation。

1. 读取 AGENTS.md、.factory/factory.yaml、.factory/automations/t3-sync/automation.md 与注册的同步手册 docs/runtime/dev-t3code-sync.md；
2. 严格按 .factory/stages/sync.md、.factory/stages/deliver.md 与统一 Blueprint 推进上游同步、跨仓边界审计、先发双架构 t3-runtime 制品再提主仓 PR 及本地门禁校验；
3. 保留主工作区已有未提交改动（使用独立临时 worktree 操作，完成后按 handoff.md 清理）；
4. 只执行本自动化原有授权范围内的交付操作，遇到跨仓契约风险、门禁失败或缺少授权时报告 BLOCKED。
`)
	default:
		return fmt.Sprintf("Execute OpenGent Factory automation %q via .factory/factory.yaml and .factory/automations/%s/automation.md (stage: %s).", slug, slug, auto.Stage)
	}
}

func parseFiveFieldCron(expr string) (int, int, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return 0, 0, fmt.Errorf("expected 5-field UTC cron expression, got %d fields", len(fields))
	}
	minVal, err := strconv.Atoi(fields[0])
	if err != nil || minVal < 0 || minVal > 59 {
		return 0, 0, fmt.Errorf("minute field %q must be integer 0..59", fields[0])
	}
	hourVal, err := strconv.Atoi(fields[1])
	if err != nil || hourVal < 0 || hourVal > 23 {
		return 0, 0, fmt.Errorf("hour field %q must be integer 0..23", fields[1])
	}
	if fields[2] != "*" || fields[3] != "*" {
		return 0, 0, fmt.Errorf("day-of-month/month fields (%s %s) must be '* *' for fixed_time mapping", fields[2], fields[3])
	}
	return hourVal, minVal, nil
}

func utcCronToLocalFixedTime(expr string, loc *time.Location) (string, []int, error) {
	hourUTC, minUTC, err := parseFiveFieldCron(expr)
	if err != nil {
		return "", nil, err
	}
	fields := strings.Fields(strings.TrimSpace(expr))
	dowField := fields[4]

	// Fixed reference Sunday (2026-12-06 is Sunday) so day-of-week shifts convert accurately.
	refSunday := time.Date(2026, 12, 6, hourUTC, minUTC, 0, 0, time.UTC)
	localRef := refSunday.In(loc)
	localTime := localRef.Format("15:04")

	if dowField == "*" {
		return localTime, nil, nil
	}
	dayShift := int(localRef.Weekday()) - int(refSunday.Weekday())
	var days []int
	for part := range strings.SplitSeq(dowField, ",") {
		d, derr := strconv.Atoi(strings.TrimSpace(part))
		if derr != nil || d < 0 || d > 7 {
			return "", nil, fmt.Errorf("invalid day-of-week %q", part)
		}
		d %= 7
		shifted := (d + dayShift + 7) % 7
		if !slices.Contains(days, shifted) {
			days = append(days, shifted)
		}
	}
	slices.Sort(days)
	return localTime, days, nil
}
