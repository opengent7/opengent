package main

import (
	"bytes"
	"encoding/json"
	"errors"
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
	StagePromptFile string `json:"stagePromptFile,omitempty"`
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
	ActualProjectID string   `json:"actualProjectId,omitempty"`
	Status          string   `json:"status"` // in_sync | drift | missing | incomplete
	Differences     []string `json:"differences,omitempty"`
}

type SchedulePlanOutput struct {
	TimeZone string                  `json:"timeZone"`
	Expected []ExpectedScheduleEntry `json:"expected"`
	Diffs    []ScheduleDiffItem      `json:"diffs,omitempty"`
}

type T3ScheduledTaskList struct {
	Tasks *[]T3ScheduledTask `json:"tasks"`
}

type T3ScheduledTask struct {
	ScheduledTaskID string `json:"scheduledTaskId"`
	ProjectID       string `json:"projectId,omitempty"`
	BoundThreadID   string `json:"boundThreadId,omitempty"`
	Title           string `json:"title"`
	Prompt          string `json:"prompt"`
	Enabled         bool   `json:"enabled"`
	Schedule        struct {
		Type      string `json:"type"`
		TimeOfDay string `json:"timeOfDay"`
		Weekdays  []int  `json:"weekdays"`
	} `json:"schedule"`
	promptOmitted bool
}

func (t *T3ScheduledTask) UnmarshalJSON(data []byte) error {
	type alias T3ScheduledTask
	var aux alias
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawMap); err != nil {
		return err
	}
	hasPrompt := false
	for k, v := range rawMap {
		if strings.EqualFold(k, "prompt") {
			trimmed := bytes.TrimSpace(v)
			if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
				hasPrompt = true
			}
		}
	}
	*t = T3ScheduledTask(aux)
	t.promptOmitted = !hasPrompt
	return nil
}

func BuildSchedulePlan(loaded *LoadedFactory, current *T3ScheduledTaskList, projectIDFilter string) (*SchedulePlanOutput, error) {
	if err := checkNoSecrets(projectIDFilter); err != nil {
		return nil, errors.New("projectId rejected: matched secret pattern")
	}
	if current != nil && current.Tasks == nil {
		return nil, errors.New("invalid current schedules JSON: missing required 'tasks' array")
	}

	tzName := "UTC"
	if loaded.Manifest.XOpengent != nil && loaded.Manifest.XOpengent.TimeZone != "" {
		tzName = loaded.Manifest.XOpengent.TimeZone
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		return nil, fmt.Errorf("load timezone %q: %w", tzName, err)
	}

	out := &SchedulePlanOutput{TimeZone: tzName}
	seenIDs := map[string]string{}
	slugs := sortedKeys(loaded.Automations)
	for _, slug := range slugs {
		auto := loaded.Automations[slug]
		schedCount := 0
		for _, tr := range auto.Triggers {
			if tr.Provider != "schedule" || tr.Event != "cron_fired" || tr.Schedule == nil {
				continue
			}
			schedCount++
			localTime, localDays, cerr := utcCronToLocalFixedTime(tr.Schedule.Cron, loc)
			if cerr != nil {
				return nil, fmt.Errorf("automation %s cron %q cannot map to T3 fixed_time schedule: %w", slug, tr.Schedule.Cron, cerr)
			}
			taskID := ""
			if auto.XOpengent != nil {
				taskID = auto.XOpengent.ScheduledTaskID
			}
			if taskID != "" {
				if schedCount > 1 {
					return nil, fmt.Errorf("automation %s has multiple schedule triggers sharing one scheduledTaskId %q", slug, taskID)
				}
				if prev, dup := seenIDs[taskID]; dup {
					return nil, fmt.Errorf("duplicate scheduledTaskId %q across automations %s and %s", taskID, prev, slug)
				}
				seenIDs[taskID] = slug
			}
			display := auto.DisplayName
			if display == "" {
				display = slug
			}
			stagePrompt := ""
			if auto.Stage != "" {
				if info, ok := loaded.BlueprintAll[auto.Stage]; ok {
					stagePrompt = info.PromptFile
				}
			}
			entry := ExpectedScheduleEntry{
				Automation:      slug,
				DisplayName:     display,
				Enabled:         auto.IsEnabled(),
				Stage:           auto.Stage,
				StagePromptFile: stagePrompt,
				ScheduledTaskID: taskID,
				UTCCron:         tr.Schedule.Cron,
				TimeZone:        tzName,
				LocalTimeOfDay:  localTime,
				LocalWeekdays:   localDays,
				ThinPrompt:      renderThinPrompt(loaded, slug, auto),
			}
			for _, field := range []string{entry.Automation, entry.DisplayName, entry.Stage, entry.StagePromptFile, entry.ScheduledTaskID, entry.ThinPrompt} {
				if err := checkNoSecrets(field); err != nil {
					return nil, errors.New("expected schedule plan rejected: matched secret pattern")
				}
			}
			out.Expected = append(out.Expected, entry)
		}
	}

	if current != nil {
		tasks := *current.Tasks
		byID := map[string]T3ScheduledTask{}
		byTitle := map[string][]T3ScheduledTask{}
		for _, t := range tasks {
			for _, field := range []string{t.ScheduledTaskID, t.ProjectID, t.BoundThreadID, t.Schedule.Type, t.Schedule.TimeOfDay} {
				if err := checkNoSecrets(field); err != nil {
					return nil, errors.New("current schedules JSON rejected: matched secret pattern")
				}
			}
			if schedID := strings.TrimSpace(t.ScheduledTaskID); schedID != "" {
				if _, dup := byID[schedID]; dup {
					return nil, fmt.Errorf("current schedules JSON contains duplicate scheduledTaskId %q", safeDiagValue(schedID))
				}
				byID[schedID] = t
			}
			byTitle[t.Title] = append(byTitle[t.Title], t)
		}

		for _, exp := range out.Expected {
			var actual T3ScheduledTask
			var ok bool
			if exp.ScheduledTaskID != "" {
				// Strict ID match whenever scheduledTaskId is declared in automation.md.
				actual, ok = byID[exp.ScheduledTaskID]
			} else if matches := byTitle[exp.DisplayName]; len(matches) == 1 {
				actual, ok = matches[0], true
			} else if len(matches) > 1 {
				out.Diffs = append(out.Diffs, ScheduleDiffItem{
					Automation:  exp.Automation,
					Status:      "drift",
					Differences: []string{fmt.Sprintf("ambiguous title match: %d tasks share title %q; pin x-opengent.scheduledTaskId", len(matches), exp.DisplayName)},
				})
				continue
			}

			if !ok {
				out.Diffs = append(out.Diffs, ScheduleDiffItem{
					Automation:      exp.Automation,
					ScheduledTaskID: exp.ScheduledTaskID,
					Status:          "missing",
					Differences:     []string{fmt.Sprintf("no T3 scheduled task found for id=%q", exp.ScheduledTaskID)},
				})
				continue
			}

			var diffs []string
			if projectIDFilter != "" && actual.ProjectID != projectIDFilter {
				diffs = append(diffs, fmt.Sprintf("projectId: actual=%q expected=%q", actual.ProjectID, projectIDFilter))
			}
			// R22 P2-13: Detect ownership drift or nested non-canonical qualified boundThreadId prefixes!
			if boundRaw := strings.TrimSpace(actual.BoundThreadID); boundRaw != "" {
				if berr := validateThreadIDCanonical("boundThreadId", boundRaw); berr != nil {
					diffs = append(diffs, fmt.Sprintf("boundThreadId: %v", berr))
				} else if boundEmbProj := embeddedThreadProject(boundRaw); boundEmbProj != "" {
					actualProj := strings.TrimSpace(actual.ProjectID)
					if actualProj != "" && boundEmbProj != actualProj {
						diffs = append(diffs, fmt.Sprintf("boundThreadId: qualified project %q conflicts with schedule projectId %q", boundEmbProj, actualProj))
					} else if projectIDFilter != "" && boundEmbProj != projectIDFilter {
						diffs = append(diffs, fmt.Sprintf("boundThreadId: qualified project %q conflicts with expected projectId %q", boundEmbProj, projectIDFilter))
					}
				}
			}
			if strings.TrimSpace(actual.Title) != strings.TrimSpace(exp.DisplayName) {
				safeActualTitle := actual.Title
				if checkNoSecrets(safeActualTitle) != nil {
					safeActualTitle = "[REDACTED: contained potential credential]"
				}
				diffs = append(diffs, fmt.Sprintf("title: actual=%q expected=%q", safeActualTitle, exp.DisplayName))
			}
			if actual.Enabled != exp.Enabled {
				diffs = append(diffs, fmt.Sprintf("enabled: actual=%v expected=%v", actual.Enabled, exp.Enabled))
			}
			if actual.Schedule.Type != "fixed_time" {
				diffs = append(diffs, fmt.Sprintf("schedule.type: actual=%q expected=\"fixed_time\"", actual.Schedule.Type))
			}
			if actual.Schedule.TimeOfDay != exp.LocalTimeOfDay {
				diffs = append(diffs, fmt.Sprintf("schedule.timeOfDay: actual=%q expected=%q", actual.Schedule.TimeOfDay, exp.LocalTimeOfDay))
			}
			actualDays, wdErr := validateAndNormalizeWeekdays(actual.Schedule.Weekdays)
			if wdErr != nil {
				diffs = append(diffs, fmt.Sprintf("schedule.weekdays: %v", wdErr))
			} else if !slices.Equal(actualDays, exp.LocalWeekdays) {
				diffs = append(diffs, fmt.Sprintf("schedule.weekdays: actual=%v expected=%v", actualDays, exp.LocalWeekdays))
			}
			status := "in_sync"
			if actual.promptOmitted {
				diffs = append(diffs, "prompt: omitted from schedule summary; fetch full task via list_scheduled_tasks({scheduledTaskId}) and merge before determining sync/drift")
				status = "incomplete"
			} else {
				if strings.TrimSpace(actual.Prompt) != strings.TrimSpace(exp.ThinPrompt) {
					diffs = append(diffs, "prompt: inline prompt differs from canonical thin trigger")
				}
				if len(diffs) > 0 {
					status = "drift"
				}
			}
			safeActualProj := strings.TrimSpace(actual.ProjectID)
			if checkNoSecrets(safeActualProj) != nil {
				safeActualProj = "[REDACTED: contained potential credential]"
			}
			out.Diffs = append(out.Diffs, ScheduleDiffItem{
				Automation:      exp.Automation,
				ScheduledTaskID: actual.ScheduledTaskID,
				ActualProjectID: safeActualProj,
				Status:          status,
				Differences:     diffs,
			})
		}
		// R21 P2-15: If --project-id was omitted and matched schedules span multiple distinct projects,
		// flag drift rather than silently reporting in_sync across mixed project ownership.
		if projectIDFilter == "" {
			seenProj := map[string]bool{}
			for _, d := range out.Diffs {
				if d.ActualProjectID != "" {
					seenProj[d.ActualProjectID] = true
				}
			}
			if len(seenProj) > 1 {
				for i := range out.Diffs {
					if out.Diffs[i].ActualProjectID != "" && out.Diffs[i].Status != "missing" {
						out.Diffs[i].Differences = append(out.Diffs[i].Differences, "projectId: matched schedules span multiple projects; pass --project-id explicitly")
						if out.Diffs[i].Status == "in_sync" {
							out.Diffs[i].Status = "drift"
						}
					}
				}
			}
		}
	}
	return out, nil
}

func renderThinPrompt(loaded *LoadedFactory, slug string, auto *AutomationDef) string {
	stageRef := ""
	if auto.Stage != "" {
		if info, ok := loaded.BlueprintAll[auto.Stage]; ok && info.PromptFile != "" {
			stageRef = ".factory/" + info.PromptFile
		} else {
			stageRef = fmt.Sprintf("blueprint stage %q in .factory/factory.yaml", auto.Stage)
		}
	}
	if slug == "self-improvement" && auto.Stage == "measure" {
		return strings.TrimSpace(fmt.Sprintf(`
[Self-Improvement]

在 OpenGent 项目中执行仓库统一 Factory Spec 定义的 self-improvement Automation（entry stage: %s）。

1. 读取 AGENTS.md、.factory/factory.yaml 与 .factory/automations/self-improvement/automation.md；
2. 先执行 make factory-check 校验规范完整性；
3. 严格按 %s 与统一 Blueprint 推进增量评分、PR/Commit 状态对账、V2 账本更新（通过 factoryctl）与防过拟合门禁判定；
4. 仅使用当前已授权的工具与操作范围，严禁记录任何明文密钥/Token；规范缺失、校验失败或环境不满足时直接报告 BLOCKED，不得自行推断规则、阈值或发布授权。
`, auto.Stage, stageRef))
	}
	if slug == "t3-sync" && auto.Stage == "sync" {
		syncRunbook := "docs/runtime/dev-t3code-sync.md"
		if loaded.Manifest.XOpengent != nil && loaded.Manifest.XOpengent.Runbooks["sync"] != "" {
			syncRunbook = loaded.Manifest.XOpengent.Runbooks["sync"]
		}
		return strings.TrimSpace(fmt.Sprintf(`
在 OpenGent 项目中执行仓库统一 Factory Spec 定义的 t3-sync Automation（entry stage: %s）。

1. 读取 AGENTS.md、.factory/factory.yaml、.factory/automations/t3-sync/automation.md 与注册的同步手册 %s；
2. 严格按 %s、.factory/stages/deliver.md 与统一 Blueprint 推进上游同步、跨仓边界审计、先发双架构 t3-runtime 制品再提主仓 PR 及本地门禁校验；
3. 保留主工作区已有未提交改动（使用独立临时 worktree 操作，完成后按 .factory/stages/handoff.md 清理）；
4. 只执行本自动化原有授权范围内的交付操作，遇到跨仓契约风险、门禁失败或缺少授权时报告 BLOCKED。
`, auto.Stage, syncRunbook, stageRef))
	}
	if auto.Stage != "" {
		return fmt.Sprintf("Execute OpenGent Factory automation %q via .factory/factory.yaml, .factory/automations/%s/automation.md, and %s (stage: %s).", slug, slug, stageRef, auto.Stage)
	}
	return fmt.Sprintf("Execute OpenGent Factory automation %q via .factory/factory.yaml and .factory/automations/%s/automation.md (worker: %s).", slug, slug, auto.Worker)
}

func validateStandardCron(expr string) error {
	trimmed := strings.TrimSpace(expr)
	if strings.HasPrefix(trimmed, "@every ") {
		durStr := strings.TrimSpace(strings.TrimPrefix(trimmed, "@every "))
		d, err := time.ParseDuration(durStr)
		if err != nil || d <= 0 {
			return fmt.Errorf("invalid @every duration %q", durStr)
		}
		return nil
	}
	switch trimmed {
	case "@yearly", "@annually", "@monthly", "@weekly", "@daily", "@midnight", "@hourly":
		return nil
	}
	fields := strings.Fields(trimmed)
	if len(fields) != 5 {
		return fmt.Errorf("expected 5-field UTC cron expression or standard @macro, got %d fields", len(fields))
	}
	bounds := [5][2]int{
		{0, 59}, // minute
		{0, 23}, // hour
		{1, 31}, // day of month
		{1, 12}, // month
		{0, 7},  // day of week (0 and 7 both mean Sunday)
	}
	names := [5]string{"minute", "hour", "day-of-month", "month", "day-of-week"}
	for i, f := range fields {
		if err := validateCronField(f, bounds[i][0], bounds[i][1]); err != nil {
			return fmt.Errorf("%s field %q: %w", names[i], f, err)
		}
	}
	return nil
}

func validateCronField(field string, minVal, maxVal int) error {
	if field == "" {
		return errors.New("empty field")
	}
	for part := range strings.SplitSeq(field, ",") {
		if part == "" {
			return errors.New("empty list element")
		}
		base := part
		if strings.Contains(part, "/") {
			segs := strings.Split(part, "/")
			if len(segs) != 2 || segs[1] == "" {
				return fmt.Errorf("invalid step expression %q", part)
			}
			step, err := strconv.Atoi(segs[1])
			if err != nil || step <= 0 || step > maxVal-minVal+1 {
				return fmt.Errorf("invalid step value %q", segs[1])
			}
			base = segs[0]
		}
		if base == "*" {
			continue
		}
		if strings.Contains(base, "-") {
			bounds := strings.Split(base, "-")
			if len(bounds) != 2 {
				return fmt.Errorf("invalid range %q", base)
			}
			lo, err1 := strconv.Atoi(bounds[0])
			hi, err2 := strconv.Atoi(bounds[1])
			if err1 != nil || err2 != nil || lo < minVal || hi > maxVal || lo > hi {
				return fmt.Errorf("range %q out of bounds [%d..%d]", base, minVal, maxVal)
			}
			continue
		}
		val, err := strconv.Atoi(base)
		if err != nil || val < minVal || val > maxVal {
			return fmt.Errorf("value %q out of bounds [%d..%d]", base, minVal, maxVal)
		}
	}
	return nil
}

func validateAndNormalizeWeekdays(days []int) ([]int, error) {
	if len(days) == 0 {
		return nil, nil
	}
	var out []int
	for _, d := range days {
		if d < 0 || d > 7 {
			return nil, fmt.Errorf("weekday %d out of valid range [0..7]", d)
		}
		norm := d % 7
		if !slices.Contains(out, norm) {
			out = append(out, norm)
		}
	}
	slices.Sort(out)
	if len(out) == 7 {
		return nil, nil
	}
	return out, nil
}

func locationHasConstantOffset(loc *time.Location) bool {
	if loc == nil {
		return true
	}
	_, baseOff := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC).In(loc).Zone()
	for m := time.February; m <= time.December; m++ {
		if _, off := time.Date(2026, m, 1, 12, 0, 0, 0, time.UTC).In(loc).Zone(); off != baseOff {
			return false
		}
	}
	return true
}

func utcCronToLocalFixedTime(expr string, loc *time.Location) (string, []int, error) {
	if err := validateStandardCron(expr); err != nil {
		return "", nil, err
	}
	if !locationHasConstantOffset(loc) {
		return "", nil, fmt.Errorf("timezone %q observes daylight saving time; fixed UTC cron %q cannot map losslessly to a single year-round local fixed_time (use UTC or a fixed-offset timezone)", loc.String(), expr)
	}
	trimmed := strings.TrimSpace(expr)
	if strings.HasPrefix(trimmed, "@every ") {
		return "", nil, fmt.Errorf("interval expression %q is not expressible as a T3 fixed_time schedule", trimmed)
	}
	switch trimmed {
	case "@daily", "@midnight":
		trimmed = "0 0 * * *"
	case "@weekly":
		trimmed = "0 0 * * 0"
	case "@hourly", "@monthly", "@yearly", "@annually":
		return "", nil, fmt.Errorf("macro %q is not expressible as a T3 fixed_time schedule", trimmed)
	}

	fields := strings.Fields(trimmed)
	minVal, err := strconv.Atoi(fields[0])
	if err != nil {
		return "", nil, fmt.Errorf("minute field %q must be a single integer for T3 fixed_time mapping", fields[0])
	}
	hourVal, err := strconv.Atoi(fields[1])
	if err != nil {
		return "", nil, fmt.Errorf("hour field %q must be a single integer for T3 fixed_time mapping", fields[1])
	}
	if fields[2] != "*" || fields[3] != "*" {
		return "", nil, fmt.Errorf("day-of-month/month (%s %s) must be '* *' for T3 fixed_time mapping", fields[2], fields[3])
	}

	// Fixed reference Sunday (2026-12-06 is Sunday) so day-of-week shifts convert accurately.
	refSunday := time.Date(2026, 12, 6, hourVal, minVal, 0, 0, time.UTC)
	localRef := refSunday.In(loc)
	localTime := localRef.Format("15:04")

	dowField := fields[4]
	if dowField == "*" {
		return localTime, nil, nil
	}
	dayShift := int(localRef.Weekday()) - int(refSunday.Weekday())
	var days []int
	for part := range strings.SplitSeq(dowField, ",") {
		if strings.Contains(part, "/") {
			return "", nil, fmt.Errorf("step expression %q in day-of-week is not expressible as T3 fixed_time", part)
		}
		if strings.Contains(part, "-") {
			bounds := strings.Split(part, "-")
			lo, _ := strconv.Atoi(bounds[0])
			hi, _ := strconv.Atoi(bounds[1])
			for d := lo; d <= hi; d++ {
				shifted := ((d % 7) + dayShift + 7) % 7
				days = append(days, shifted)
			}
			continue
		}
		d, _ := strconv.Atoi(part)
		shifted := ((d % 7) + dayShift + 7) % 7
		days = append(days, shifted)
	}
	norm, err := validateAndNormalizeWeekdays(days)
	if err != nil {
		return "", nil, err
	}
	return localTime, norm, nil
}
