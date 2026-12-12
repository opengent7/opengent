package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "factoryctl: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: factoryctl <check|plan|migrate-v1|score-record|finding-event|report|schedule-plan> [flags]")
	}
	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "check":
		return runCheck(rest, stdout)
	case "plan":
		return runPlan(rest, stdout)
	case "migrate-v1":
		return runMigrateV1(rest, stdout)
	case "score-record":
		return runScoreRecord(rest, stdin, stdout)
	case "finding-event":
		return runFindingEvent(rest, stdin, stdout)
	case "report":
		return runReport(rest, stdout)
	case "schedule-plan":
		return runSchedulePlan(rest, stdout)
	default:
		return fmt.Errorf("unknown subcommand %q", cmd)
	}
}

func defaultRepoRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	// If invoked from server/, walk up to repo root containing .factory/.
	if _, serr := os.Stat(filepath.Join(wd, ".factory", "factory.yaml")); serr == nil {
		return wd
	}
	parent := filepath.Dir(wd)
	if _, serr := os.Stat(filepath.Join(parent, ".factory", "factory.yaml")); serr == nil {
		return parent
	}
	return wd
}

func resolveLedgerDir(loaded *LoadedFactory, override string) (string, error) {
	raw := override
	if raw == "" && loaded != nil && loaded.Manifest.XOpengent != nil {
		raw = loaded.Manifest.XOpengent.SelfImprovement.LedgerDir
	}
	if raw == "" {
		raw = "~/.opengent/factory-self-improvement"
	}
	return expandHome(raw)
}

func runCheck(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	repo := fs.String("repo", defaultRepoRoot(), "repository root containing .factory/")
	asJSON := fs.Bool("json", false, "output JSON summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	summary := map[string]any{
		"status":        "ok",
		"schemaVersion": loaded.Manifest.SchemaVersion,
		"name":          loaded.Manifest.Name,
		"digest":        loaded.Digest,
		"workers":       len(loaded.Workers),
		"stages":        len(loaded.BlueprintAll),
		"scorers":       len(loaded.Scorers),
		"automations":   len(loaded.Automations),
	}
	if *asJSON {
		return writeJSON(stdout, summary)
	}
	_, err = fmt.Fprintf(stdout, "factory check ok: name=%s schemaVersion=%s workers=%d stages=%d scorers=%d automations=%d digest=%s\n",
		loaded.Manifest.Name, loaded.Manifest.SchemaVersion,
		len(loaded.Workers), len(loaded.BlueprintAll), len(loaded.Scorers), len(loaded.Automations), loaded.Digest)
	return err
}

func runPlan(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	repo := fs.String("repo", defaultRepoRoot(), "repository root containing .factory/")
	entry := fs.String("entry", "triage", "blueprint entry stage (triage|measure|sync)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	if _, ok := loaded.BlueprintAll[*entry]; !ok {
		return fmt.Errorf("unknown entry stage %q", *entry)
	}

	// Collect reachable stages in deterministic BFS order from entry.
	visited := map[string]bool{*entry: true}
	queue := []string{*entry}
	var stages []BlueprintStageInfo
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		info := loaded.BlueprintAll[cur]
		stages = append(stages, info)
		for _, e := range info.Edges {
			if e.Stage != "end" && !visited[e.Stage] {
				visited[e.Stage] = true
				queue = append(queue, e.Stage)
			}
		}
	}

	plan := map[string]any{
		"factory":       loaded.Manifest.Name,
		"schemaVersion": loaded.Manifest.SchemaVersion,
		"digest":        loaded.Digest,
		"entryStage":    *entry,
		"stages":        stages,
		"scorers":       sortedKeys(loaded.Scorers),
		"automations":   sortedKeys(loaded.Automations),
	}
	return writeJSON(stdout, plan)
}

func runMigrateV1(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("migrate-v1", flag.ContinueOnError)
	repo := fs.String("repo", defaultRepoRoot(), "repository root")
	ledgerDir := fs.String("ledger-dir", "", "ledger directory override")
	projectID := fs.String("project-id", "", "project ID override")
	dryRun := fs.Bool("dry-run", false, "validate and preview migration without writing files")
	if err := fs.Parse(args); err != nil {
		return err
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	dir, err := resolveLedgerDir(loaded, *ledgerDir)
	if err != nil {
		return err
	}
	res, err := MigrateV1Ledger(loaded, dir, *projectID, *dryRun)
	if err != nil {
		return err
	}
	return writeJSON(stdout, res)
}

func runScoreRecord(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("score-record", flag.ContinueOnError)
	repo := fs.String("repo", defaultRepoRoot(), "repository root")
	ledgerDir := fs.String("ledger-dir", "", "ledger directory override")
	inputPath := fs.String("input", "-", "JSON input file or '-' for stdin")
	judgeDriver := fs.String("judge-driver", "", "judge driver override")
	judgeModel := fs.String("judge-model", "", "judge model override")
	if err := fs.Parse(args); err != nil {
		return err
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	dir, err := resolveLedgerDir(loaded, *ledgerDir)
	if err != nil {
		return err
	}
	raw, err := readInput(*inputPath, stdin)
	if err != nil {
		return err
	}
	var in JudgeInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return fmt.Errorf("parse judge input JSON: %w", err)
	}
	rev := gitHeadSHA(loaded.RepoRoot)
	ev, state, err := RecordJudgeScores(loaded, dir, in, rev, *judgeDriver, *judgeModel)
	if err != nil {
		return err
	}
	return writeJSON(stdout, map[string]any{
		"event": ev,
		"gate":  state.Gate,
		"total": state.TotalTasksScored,
	})
}

func runFindingEvent(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("finding-event", flag.ContinueOnError)
	repo := fs.String("repo", defaultRepoRoot(), "repository root")
	ledgerDir := fs.String("ledger-dir", "", "ledger directory override")
	inputPath := fs.String("input", "-", "JSON input file or '-' for stdin")
	if err := fs.Parse(args); err != nil {
		return err
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	dir, err := resolveLedgerDir(loaded, *ledgerDir)
	if err != nil {
		return err
	}
	raw, err := readInput(*inputPath, stdin)
	if err != nil {
		return err
	}
	var in FindingInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return fmt.Errorf("parse finding event JSON: %w", err)
	}
	ev, state, err := RecordFindingTransition(loaded, dir, in)
	if err != nil {
		return err
	}
	return writeJSON(stdout, map[string]any{
		"event": ev,
		"gate":  state.Gate,
	})
}

func runReport(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	repo := fs.String("repo", defaultRepoRoot(), "repository root")
	ledgerDir := fs.String("ledger-dir", "", "ledger directory override")
	format := fs.String("format", "md", "output format: md or json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	dir, err := resolveLedgerDir(loaded, *ledgerDir)
	if err != nil {
		return err
	}
	events, corrupt, err := readLedgerEvents(dir)
	if err != nil {
		return err
	}
	state := ComputeLedgerState(loaded, events, corrupt)
	if *format == "json" {
		return writeJSON(stdout, state)
	}
	if *format != "md" {
		return fmt.Errorf("unsupported format %q (expected md or json)", *format)
	}
	return renderMarkdownReport(stdout, state)
}

func runSchedulePlan(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("schedule-plan", flag.ContinueOnError)
	repo := fs.String("repo", defaultRepoRoot(), "repository root")
	currentPath := fs.String("current", "", "optional JSON file exported from T3 list_scheduled_tasks")
	if err := fs.Parse(args); err != nil {
		return err
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	var current *T3ScheduledTaskList
	if *currentPath != "" {
		raw, rerr := os.ReadFile(filepath.Clean(*currentPath)) //nolint:gosec // explicit CLI flag file path
		if rerr != nil {
			return fmt.Errorf("read current schedules file: %w", rerr)
		}
		var parsed T3ScheduledTaskList
		if uerr := json.Unmarshal(raw, &parsed); uerr != nil {
			return fmt.Errorf("parse current schedules JSON: %w", uerr)
		}
		current = &parsed
	}
	plan, err := BuildSchedulePlan(loaded, current)
	if err != nil {
		return err
	}
	return writeJSON(stdout, plan)
}

func renderMarkdownReport(w io.Writer, st LedgerStateV2) error {
	var writeErr error
	printf := func(format string, args ...any) {
		if writeErr != nil {
			return
		}
		_, writeErr = fmt.Fprintf(w, format, args...)
	}

	printf("### Factory Ledger Report (v2)\n\n")
	printf("- **Total scored tasks**: `%d` (`%d` events, `%d` corrupt lines)\n", st.TotalTasksScored, st.TotalEvents, st.CorruptLines)
	printf("- **Self-Improvement Gate**: triggered=`%v` (`%s`), unresolved unique tasks=`%d` (thresholds: sameCause>=`%d`, or unresolved>=`%d` & commonCause>=`%d`)\n",
		st.Gate.Triggered, st.Gate.TriggerReason, st.Gate.UnresolvedUniqueTasks,
		st.Gate.SameCauseMin, st.Gate.UnresolvedTasksMin, st.Gate.CommonCauseMin)
	if st.Windows.InsufficientSamples {
		printf("- **Non-overlapping Window Trend**: insufficient samples for two full `%d`-task windows (have `%d`)\n", st.Windows.WindowSize, st.Windows.TotalTasks)
	} else {
		var parts []string
		for _, slug := range sortedKeys(st.Windows.Latest) {
			latest := st.Windows.Latest[slug]
			prev := st.Windows.Previous[slug]
			delta := (latest.ApplicablePassRate - prev.ApplicablePassRate) * 100
			parts = append(parts, fmt.Sprintf("`%s` %.1f%% -> %.1f%% (%+.1fpp)", slug, prev.ApplicablePassRate*100, latest.ApplicablePassRate*100, delta))
		}
		printf("- **Non-overlapping Window Trend** (prev `%d` vs latest `%d` tasks, applicable pass rate): %s\n",
			st.Windows.WindowSize, st.Windows.WindowSize, strings.Join(parts, "; "))
	}
	printf("\n| Scorer | Total | Raw Pass Rate | Applicable Total | Applicable Pass Rate | Mean (Applicable) |\n")
	printf("| --- | ---: | ---: | ---: | ---: | ---: |\n")
	for _, slug := range sortedKeys(st.Metrics) {
		m := st.Metrics[slug]
		printf("| `%s` | %d | %.1f%% (%d/%d) | %d | %.1f%% (%d/%d) | %.3f |\n",
			slug, m.Total, m.RawPassRate*100, m.RawPassed, m.Total,
			m.ApplicableTotal, m.ApplicablePassRate*100, m.ApplicablePassed, m.ApplicableTotal, m.ApplicableMean)
	}
	if len(st.Gate.EligibleCategories) > 0 {
		printf("\n- **Eligible Improvement Causes**: %s\n", strings.Join(st.Gate.EligibleCategories, ", "))
	}
	if len(st.Gate.CoveredByActivePR) > 0 {
		printf("- **Covered by Active PR**: %s\n", strings.Join(st.Gate.CoveredByActivePR, ", "))
	}
	if len(st.Gate.ObservationPool) > 0 {
		printf("- **Observation Pool (< threshold)**: %s\n", strings.Join(st.Gate.ObservationPool, ", "))
	}
	return writeErr
}

func readInput(path string, stdin io.Reader) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(stdin)
	}
	return os.ReadFile(filepath.Clean(path)) //nolint:gosec // explicit CLI flag file path
}

func gitHeadSHA(repoRoot string) string {
	out, err := exec.Command("git", "-C", repoRoot, "rev-parse", "HEAD").Output() //nolint:gosec // constant git binary with validated repo path
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
