package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "factoryctl: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout io.Writer) (retErr error) {
	defer func() {
		if retErr != nil && checkNoSecrets(retErr.Error()) != nil {
			retErr = errors.New("command rejected: diagnostic redacted because input or configuration matched secret pattern")
		}
	}()
	if len(args) == 0 {
		return errors.New("usage: factoryctl <check|plan|migrate-v1|select-candidates|score-record|finding-event|report|schedule-plan|validate-result> [flags]")
	}
	cmd := args[0]
	rest, err := expandSafeEnvArgs(args[1:])
	if err != nil {
		return err
	}

	switch cmd {
	case "check":
		return runCheck(rest, stdout)
	case "plan":
		return runPlan(rest, stdout)
	case "migrate-v1":
		return runMigrateV1(rest, stdout)
	case "select-candidates":
		return runSelectCandidates(rest, stdin, stdout)
	case "score-record":
		return runScoreRecord(rest, stdin, stdout)
	case "finding-event":
		return runFindingEvent(rest, stdin, stdout)
	case "report":
		return runReport(rest, stdout)
	case "schedule-plan":
		return runSchedulePlan(rest, stdout)
	case "validate-result":
		return runValidateResult(rest, stdin, stdout)
	default:
		return fmt.Errorf("unknown subcommand %q", safeDiagValue(cmd))
	}
}

func defaultRepoRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	cur := wd
	for {
		if _, serr := os.Stat(filepath.Join(cur, ".factory", "factory.yaml")); serr == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return wd
}

func flagWasSet(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

func resolveLedgerDir(loaded *LoadedFactory, override string, explicit bool) (string, error) {
	if explicit && strings.TrimSpace(override) == "" {
		return "", errors.New("--ledger-dir was provided with an empty value; refusing to fall back to the default ledger")
	}
	raw := override
	if raw == "" && loaded != nil && loaded.Manifest.XOpengent != nil {
		raw = loaded.Manifest.XOpengent.SelfImprovement.LedgerDir
	}
	if raw == "" {
		raw = "~/.opengent/factory-self-improvement"
	}
	if err := validateLedgerDirSafe(raw); err != nil {
		return "", err
	}
	expanded, err := expandHome(raw)
	if err != nil {
		return "", err
	}
	if err := validateLedgerDirSafe(expanded); err != nil {
		return "", err
	}
	return expanded, nil
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string {
	return strings.Join(*s, ",")
}

func (s *stringSliceFlag) Set(val string) error {
	*s = append(*s, val)
	return nil
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func safeRegisteredFlagNameFromError(fs *flag.FlagSet, msg string) string {
	for _, marker := range []string{" for flag -", " for -", "flag needs an argument: -"} {
		if idx := strings.LastIndex(msg, marker); idx >= 0 {
			rest := msg[idx+len(marker):]
			end := 0
			for end < len(rest) {
				c := rest[end]
				if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
					end++
					continue
				}
				break
			}
			if end > 0 && end <= 64 {
				cand := rest[:end]
				if fs.Lookup(cand) != nil {
					return cand
				}
			}
		}
	}
	return ""
}

func expandSafeEnvArgs(args []string) ([]string, error) {
	var out []string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		var envName string
		switch {
		case tok == "--args-from-env" || tok == "-args-from-env":
			rem := args[i+1:]
			if len(rem) == 0 {
				return nil, errors.New("flag -args-from-env requires an argument")
			}
			envName = rem[0]
			i++
		case strings.HasPrefix(tok, "--args-from-env="):
			envName = strings.TrimPrefix(tok, "--args-from-env=")
		case strings.HasPrefix(tok, "-args-from-env="):
			envName = strings.TrimPrefix(tok, "-args-from-env=")
		default:
			out = append(out, tok)
			continue
		}
		if envName != "FACTORY_ARGS" {
			return nil, errors.New("unsupported --args-from-env variable (only FACTORY_ARGS is allowed)")
		}
		raw, ok := os.LookupEnv(envName) //nolint:forbidigo // standalone CLI tool reads allowlisted Makefile FACTORY_ARGS transport env var (not server config)
		if !ok || strings.TrimSpace(raw) == "" {
			continue
		}
		parsed, err := splitCLIArgs(raw)
		if err != nil {
			return nil, errors.New("invalid FACTORY_ARGS syntax")
		}
		out = append(out, parsed...)
	}
	return out, nil
}

func splitCLIArgs(raw string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inTok := false
	var quote byte
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if quote != 0 {
			if quote == '"' && ch == '\\' && i+1 < len(raw) {
				next := raw[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					cur.WriteByte(next)
					i++
					continue
				}
			}
			if ch == quote {
				quote = 0
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		switch ch {
		case ' ', '\t', '\r', '\n':
			if inTok {
				out = append(out, cur.String())
				cur.Reset()
				inTok = false
			}
		case '"', '\'':
			quote = ch
			inTok = true
		case '\\':
			if i+1 >= len(raw) {
				return nil, errors.New("dangling escape")
			}
			i++
			cur.WriteByte(raw[i])
			inTok = true
		default:
			cur.WriteByte(ch)
			inTok = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unclosed quote")
	}
	if inTok {
		out = append(out, cur.String())
	}
	return out, nil
}

type boolFlagValue interface {
	IsBoolFlag() bool
}

func validateRawFlagTokens(fs *flag.FlagSet, args []string) error {
	seenSingleton := map[string]bool{}
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			if i+1 < len(args) {
				return errors.New("unexpected positional arguments (all options must be passed as flags)")
			}
			return nil
		}
		if tok == "-" || !strings.HasPrefix(tok, "-") {
			return errors.New("unexpected positional arguments (all options must be passed as flags)")
		}
		namePart := strings.TrimPrefix(strings.TrimPrefix(tok, "-"), "-")
		flagName, inlineVal, hasEq := strings.Cut(namePart, "=")
		if flagName == "" {
			return errors.New("unknown command-line flag")
		}
		if flagName == "h" || flagName == "help" {
			continue
		}
		f := fs.Lookup(flagName)
		if f == nil {
			return errors.New("unknown command-line flag")
		}
		_, isRepeatable := f.Value.(*stringSliceFlag)
		if !isRepeatable {
			if seenSingleton[flagName] {
				return fmt.Errorf("duplicate flag -%s is not allowed", flagName)
			}
			seenSingleton[flagName] = true
		}
		isBool := false
		if bf, ok := f.Value.(boolFlagValue); ok && bf.IsBoolFlag() {
			isBool = true
		}
		if isBool {
			continue
		}
		var val string
		if hasEq {
			val = inlineVal
		} else {
			rem := args[i+1:]
			if len(rem) == 0 {
				return fmt.Errorf("flag -%s requires an argument", flagName)
			}
			val = rem[0]
			i++
		}
		if strings.HasPrefix(val, "-") {
			if val == "-" && (flagName == "input" || flagName == "threads") {
				continue
			}
			isIntFlag := false
			if g, ok := f.Value.(flag.Getter); ok {
				_, isIntFlag = g.Get().(int)
			}
			if isIntFlag {
				if _, perr := strconv.Atoi(val); perr == nil {
					continue
				}
				return fmt.Errorf("invalid value for flag -%s", flagName)
			}
			if !hasEq {
				nextPart := strings.TrimPrefix(strings.TrimPrefix(val, "-"), "-")
				nextName, _, _ := strings.Cut(nextPart, "=")
				if nextName == "h" || nextName == "help" || (nextName != "" && fs.Lookup(nextName) != nil) {
					return fmt.Errorf("flag -%s requires an argument", flagName)
				}
			}
			return fmt.Errorf("invalid flag-shaped value for flag -%s", flagName)
		}
	}
	return nil
}

func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := validateRawFlagTokens(fs, args); err != nil {
		return err
	}
	err := fs.Parse(args)
	if err == nil {
		if fs.NArg() > 0 {
			return errors.New("unexpected positional arguments (all options must be passed as flags)")
		}
		return nil
	}
	if errors.Is(err, flag.ErrHelp) {
		var buf bytes.Buffer
		fs.SetOutput(&buf)
		fs.Usage()
		fs.SetOutput(io.Discard)
		if checkNoSecrets(buf.String()) == nil {
			_, _ = os.Stderr.Write(buf.Bytes())
		}
		return err
	}
	msg := err.Error()
	if strings.Contains(msg, "flag provided but not defined:") {
		return errors.New("unknown command-line flag")
	}
	if name := safeRegisteredFlagNameFromError(fs, msg); name != "" {
		if strings.Contains(msg, "needs an argument") {
			return fmt.Errorf("flag -%s requires an argument", name)
		}
		return fmt.Errorf("invalid value for flag -%s", name)
	}
	return errors.New("invalid command-line flags")
}

func runCheck(args []string, stdout io.Writer) error {
	fs := newFlagSet("check")
	repo := fs.String("repo", defaultRepoRoot(), "repository root containing .factory/")
	asJSON := fs.Bool("json", false, "output JSON summary")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	if checkNoSecrets(loaded.Manifest.Name) != nil || checkNoSecrets(loaded.Manifest.SchemaVersion) != nil {
		return errors.New("check output blocked: potential credential detected")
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
		raw, merr := marshalJSONIndentNoEscape(summary)
		if merr != nil {
			return merr
		}
		if checkNoSecrets(string(raw)) != nil {
			return errors.New("check output blocked: potential credential detected")
		}
		_, err = stdout.Write(raw)
		return err
	}
	line := fmt.Sprintf("factory check ok: name=%s schemaVersion=%s workers=%d stages=%d scorers=%d automations=%d digest=%s\n",
		loaded.Manifest.Name, loaded.Manifest.SchemaVersion,
		len(loaded.Workers), len(loaded.BlueprintAll), len(loaded.Scorers), len(loaded.Automations), loaded.Digest)
	if checkNoSecrets(line) != nil {
		return errors.New("check output blocked: potential credential detected")
	}
	_, err = io.WriteString(stdout, line)
	return err
}

func runPlan(args []string, stdout io.Writer) error {
	fs := newFlagSet("plan")
	repo := fs.String("repo", defaultRepoRoot(), "repository root containing .factory/")
	entry := fs.String("entry", "triage", "blueprint entry stage (triage|measure|sync)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	if _, ok := loaded.BlueprintAll[*entry]; !ok {
		return fmt.Errorf("unknown entry stage %q", safeDiagValue(*entry))
	}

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
	if checkNoSecrets(loaded.Manifest.Name) != nil || checkNoSecrets(loaded.Manifest.SchemaVersion) != nil || checkNoSecrets(*entry) != nil {
		return errors.New("plan output blocked: potential credential detected")
	}
	for _, s := range sortedKeys(loaded.Scorers) {
		if checkNoSecrets(s) != nil {
			return errors.New("plan output blocked: potential credential detected")
		}
	}
	for _, a := range sortedKeys(loaded.Automations) {
		if checkNoSecrets(a) != nil {
			return errors.New("plan output blocked: potential credential detected")
		}
	}
	for _, st := range stages {
		for _, field := range []string{st.Name, st.DisplayName, st.Worker, st.ScopeWorker, st.PromptFile} {
			if checkNoSecrets(field) != nil {
				return errors.New("plan output blocked: potential credential detected")
			}
		}
		for _, e := range st.Edges {
			if checkNoSecrets(e.Stage) != nil || checkNoSecrets(e.When) != nil {
				return errors.New("plan output blocked: potential credential detected")
			}
		}
		stRaw, merr := marshalJSONNoEscape(st)
		if merr != nil {
			return merr
		}
		if checkNoSecrets(string(stRaw)) != nil {
			return errors.New("plan output blocked: potential credential detected")
		}
	}
	return writeJSON(stdout, plan)
}

func runMigrateV1(args []string, stdout io.Writer) error {
	fs := newFlagSet("migrate-v1")
	repo := fs.String("repo", defaultRepoRoot(), "repository root")
	ledgerDir := fs.String("ledger-dir", "", "ledger directory override")
	projectID := fs.String("project-id", "", "project ID override")
	dryRun := fs.Bool("dry-run", false, "validate and preview migration without writing files")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := checkNoSecrets(*projectID); err != nil {
		return errors.New("project-id rejected: matched secret pattern")
	}
	if err := validateIdentityComponent("projectId", *projectID, false); err != nil {
		return err
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	dir, err := resolveLedgerDir(loaded, *ledgerDir, flagWasSet(fs, "ledger-dir"))
	if err != nil {
		return err
	}
	res, err := MigrateV1Ledger(loaded, dir, *projectID, *dryRun)
	if err != nil {
		return err
	}
	return writeJSON(stdout, res)
}

func runSelectCandidates(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := newFlagSet("select-candidates")
	repo := fs.String("repo", defaultRepoRoot(), "repository root")
	ledgerDir := fs.String("ledger-dir", "", "ledger directory override")
	threadsPath := fs.String("threads", "-", "JSON file from t3_thread_list or '-' for stdin")
	schedulesPath := fs.String("schedules", "", "optional JSON file from list_scheduled_tasks to exclude bound self-improvement threadIds")
	projectID := fs.String("project-id", "", "project ID filter")
	var excludeThreads stringSliceFlag
	fs.Var(&excludeThreads, "exclude-thread", "repeatable thread ID to exclude (unioned with envelope currentThreadId)")
	scoredInCycle := fs.Int("scored-in-cycle", 0, "number of tasks already scored in the current cycle (subtracts from batchSize on mid-cycle backfill)")
	pendingOffset := fs.Int("pending-offset", 0, "stateless circular rotation offset for retryable evidence_pending candidates (use nextPendingOffset from previous selection)")
	var excludeAttempts stringSliceFlag
	fs.Var(&excludeAttempts, "exclude-attempt", "repeatable per-cycle attempted run to skip without dismissing (<threadId>|<runId> or <projectId>|<threadId>|<runId>)")
	var checkedRuns stringSliceFlag
	fs.Var(&checkedRuns, "checked-run", "repeatable per-cycle enrichment-checked run counted toward the 200-check cap without suppressing confirmed selection (<threadId>|<runId> or <projectId>|<threadId>|<runId>)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	scoredFlagSet := flagWasSet(fs, "scored-in-cycle")
	pendingOffsetFlagSet := flagWasSet(fs, "pending-offset")
	if *scoredInCycle < 0 {
		return fmt.Errorf("--scored-in-cycle must be >= 0 (got %d)", *scoredInCycle)
	}
	if *pendingOffset < 0 {
		return fmt.Errorf("--pending-offset must be >= 0 (got %d)", *pendingOffset)
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	dir, err := resolveLedgerDir(loaded, *ledgerDir, flagWasSet(fs, "ledger-dir"))
	if err != nil {
		return err
	}
	raw, err := readInput(*threadsPath, stdin)
	if err != nil {
		return err
	}
	if err := validateJSONNoDuplicateKeys(raw); err != nil {
		return fmt.Errorf("parse threads JSON: %w", err)
	}
	var list T3ThreadListInput
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("parse threads JSON: %w", err)
	}
	if *schedulesPath != "" {
		sraw, serr := os.ReadFile(filepath.Clean(*schedulesPath)) //nolint:gosec // explicit CLI flag file path
		if serr != nil {
			return fmt.Errorf("read schedules file: %w", serr)
		}
		if derr := validateJSONNoDuplicateKeys(sraw); derr != nil {
			return fmt.Errorf("parse schedules JSON: %w", derr)
		}
		var slist T3ScheduledTaskList
		if uerr := json.Unmarshal(sraw, &slist); uerr != nil {
			return fmt.Errorf("parse schedules JSON: %w", uerr)
		}
		if slist.Tasks == nil {
			return errors.New("invalid schedules JSON: missing required 'tasks' array")
		}
		list.ScheduledTasks = append(list.ScheduledTasks, *slist.Tasks...)
	}
	if list.AlreadyScoredInCycle < 0 {
		return errors.New("invalid alreadyScoredInCycle in threads JSON: must be >= 0")
	}
	if scoredFlagSet {
		if list.AlreadyScoredInCycle > 0 && list.AlreadyScoredInCycle != *scoredInCycle {
			return fmt.Errorf("conflicting --scored-in-cycle (%d) and threads JSON alreadyScoredInCycle (%d)", *scoredInCycle, list.AlreadyScoredInCycle)
		}
		list.AlreadyScoredInCycle = *scoredInCycle
	}
	if list.PendingOffset < 0 {
		return errors.New("invalid pendingOffset in threads JSON: must be >= 0")
	}
	if pendingOffsetFlagSet {
		if list.PendingOffset > 0 && list.PendingOffset != *pendingOffset {
			return fmt.Errorf("conflicting --pending-offset (%d) and threads JSON pendingOffset (%d)", *pendingOffset, list.PendingOffset)
		}
		list.PendingOffset = *pendingOffset
	}
	parseRunRefFlag := func(flagName string, rawVals []string) ([]AttemptedRunRef, error) {
		out := make([]AttemptedRunRef, 0, len(rawVals))
		for _, rawAtt := range rawVals {
			if err := checkNoSecrets(rawAtt); err != nil {
				return nil, fmt.Errorf("%s rejected: matched secret pattern", flagName)
			}
			parts := strings.Split(strings.TrimSpace(rawAtt), "|")
			switch len(parts) {
			case 2:
				out = append(out, AttemptedRunRef{
					RootThreadID: strings.TrimSpace(parts[0]),
					RunID:        strings.TrimSpace(parts[1]),
				})
			case 3:
				out = append(out, AttemptedRunRef{
					ProjectID:    strings.TrimSpace(parts[0]),
					RootThreadID: strings.TrimSpace(parts[1]),
					RunID:        strings.TrimSpace(parts[2]),
				})
			default:
				return nil, fmt.Errorf("invalid %s format (expected <threadId>|<runId> or <projectId>|<threadId>|<runId>)", flagName)
			}
		}
		return out, nil
	}
	parsedAttempts, err := parseRunRefFlag("--exclude-attempt", excludeAttempts)
	if err != nil {
		return err
	}
	list.AttemptedRuns = append(list.AttemptedRuns, parsedAttempts...)
	parsedChecked, err := parseRunRefFlag("--checked-run", checkedRuns)
	if err != nil {
		return err
	}
	list.CheckedRuns = append(list.CheckedRuns, parsedChecked...)
	events, corrupt, err := readLedgerEvents(dir, loaded)
	if err != nil {
		return err
	}
	state := ComputeLedgerState(loaded, events, corrupt, "", nil)
	excludeCurrent := ""
	if len(excludeThreads) == 1 && strings.TrimSpace(list.CurrentThreadID) == "" {
		excludeCurrent = excludeThreads[0]
	} else if len(excludeThreads) > 0 {
		list.ExcludeThreadIDs = append(list.ExcludeThreadIDs, excludeThreads...)
	}
	res, err := SelectCandidates(loaded, state, list, *projectID, excludeCurrent)
	if err != nil {
		return err
	}
	if err := checkNoSecrets(res.ProjectID); err != nil {
		return errors.New("select-candidates output blocked: potential credential detected")
	}
	for _, s := range res.RequiredScorers {
		if err := checkNoSecrets(s); err != nil {
			return errors.New("select-candidates output blocked: potential credential detected")
		}
	}
	for _, group := range [][]CandidateDecision{res.Selected, res.Skipped} {
		for _, item := range group {
			itemRaw, merr := marshalJSONNoEscape(item)
			if merr != nil {
				return merr
			}
			if err := checkNoSecrets(string(itemRaw)); err != nil {
				return errors.New("select-candidates output blocked: potential credential detected")
			}
		}
	}
	for _, hints := range [][]PendingDismissalHint{res.PendingDismissals, res.ConfirmedV1Cutoffs} {
		for _, hint := range hints {
			hintRaw, merr := marshalJSONNoEscape(hint)
			if merr != nil {
				return merr
			}
			if err := checkNoSecrets(string(hintRaw)); err != nil {
				return errors.New("select-candidates output blocked: potential credential detected")
			}
		}
	}
	encoded, err := marshalJSONIndentNoEscape(res)
	if err != nil {
		return err
	}
	_, err = stdout.Write(encoded)
	return err
}

func runScoreRecord(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := newFlagSet("score-record")
	repo := fs.String("repo", defaultRepoRoot(), "repository root")
	ledgerDir := fs.String("ledger-dir", "", "ledger directory override")
	inputPath := fs.String("input", "-", "JSON input file or '-' for stdin")
	judgeDriver := fs.String("judge-driver", "", "actual executing judge driver")
	judgeModel := fs.String("judge-model", "", "actual executing judge model")
	supersede := fs.Bool("supersede", false, "record an explicit superseding revision for an already-scored task")
	dismissReason := fs.String("dismiss-reason", "", "dismiss an evidence_pending run without scoring (covered_by_v1_legacy_cutoff|excluded_self_improvement|not_applicable)")
	taskFinishedAt := fs.String("task-finished-at", "", "optional RFC3339 completion timestamp for the task run (validated against input JSON taskFinishedAt if also provided)")
	remainingBudget := fs.Int("remaining-budget", 0, "optional remaining event write budget for this cycle (rejects multi-event appends exceeding this cap)")
	cycleBaselineEvents := fs.Int("cycle-baseline-events", 0, "optional ledger task_scored event count captured at cycle start to enforce durable batchSize budget across crashes/retries")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *remainingBudget < 0 {
		return fmt.Errorf("--remaining-budget must be >= 0 (got %d)", *remainingBudget)
	}
	if *cycleBaselineEvents < 0 {
		return fmt.Errorf("--cycle-baseline-events must be >= 0 (got %d)", *cycleBaselineEvents)
	}
	if flagWasSet(fs, "judge-driver") && strings.TrimSpace(*judgeDriver) == "" {
		return errors.New("--judge-driver must not be empty or whitespace")
	}
	if flagWasSet(fs, "judge-model") && strings.TrimSpace(*judgeModel) == "" {
		return errors.New("--judge-model must not be empty or whitespace")
	}
	if flagWasSet(fs, "dismiss-reason") && strings.TrimSpace(*dismissReason) == "" {
		return errors.New("--dismiss-reason must not be empty or whitespace")
	}
	var flagFinishedAtTime time.Time
	hasFlagFinishedAt := flagWasSet(fs, "task-finished-at")
	if hasFlagFinishedAt {
		tf := strings.TrimSpace(*taskFinishedAt)
		if tf == "" {
			return errors.New("--task-finished-at must not be empty or whitespace")
		}
		if err := checkNoSecrets(tf); err != nil {
			return errors.New("--task-finished-at rejected: matched secret pattern")
		}
		parsedTF, perr := parseTimestamp(tf)
		if perr != nil {
			return errors.New("--task-finished-at must be a valid RFC3339 timestamp")
		}
		flagFinishedAtTime = parsedTF
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	dir, err := resolveLedgerDir(loaded, *ledgerDir, flagWasSet(fs, "ledger-dir"))
	if err != nil {
		return err
	}
	raw, err := readInput(*inputPath, stdin)
	if err != nil {
		return err
	}
	if serr := scanJSONTokensNoSecrets(raw, true, 0); serr != nil {
		if rawErr := checkNoSecrets(string(raw)); rawErr != nil {
			return rawErr
		}
		return serr
	}
	var in JudgeInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return fmt.Errorf("parse judge input JSON: %w", err)
	}
	if *supersede {
		in.Supersede = true
	}
	if flagWasSet(fs, "dismiss-reason") {
		dr := strings.TrimSpace(*dismissReason)
		if existingDR := strings.TrimSpace(in.DismissReason); existingDR != "" && existingDR != dr {
			return fmt.Errorf("conflicting --dismiss-reason (%s) and input JSON dismissReason (%s)", safeDiagValue(dr), safeDiagValue(existingDR))
		}
		in.DismissReason = dr
	}
	if hasFlagFinishedAt {
		tf := strings.TrimSpace(*taskFinishedAt)
		if existingTF := strings.TrimSpace(in.TaskFinishedAt); existingTF != "" {
			if existingTime, ierr := parseTimestamp(existingTF); ierr != nil || !flagFinishedAtTime.Equal(existingTime) {
				return fmt.Errorf("conflicting --task-finished-at (%s) and input JSON taskFinishedAt (%s)", safeDiagValue(tf), safeDiagValue(existingTF))
			}
		}
		in.TaskFinishedAt = tf
	}
	if flagWasSet(fs, "remaining-budget") {
		if in.RemainingBudget != nil && *in.RemainingBudget != *remainingBudget {
			return fmt.Errorf("conflicting --remaining-budget (%d) and input JSON remainingBudget (%d)", *remainingBudget, *in.RemainingBudget)
		}
		rb := *remainingBudget
		in.RemainingBudget = &rb
	}
	if flagWasSet(fs, "cycle-baseline-events") {
		if in.CycleBaselineEvents != nil && *in.CycleBaselineEvents != *cycleBaselineEvents {
			return fmt.Errorf("conflicting --cycle-baseline-events (%d) and input JSON cycleBaselineEvents (%d)", *cycleBaselineEvents, *in.CycleBaselineEvents)
		}
		cb := *cycleBaselineEvents
		in.CycleBaselineEvents = &cb
	}
	rev := gitHeadSHA(loaded.RepoRoot)
	ev, state, err := RecordJudgeScores(loaded, dir, in, rev, *judgeDriver, *judgeModel)
	if err != nil {
		return err
	}
	return writeJSON(stdout, map[string]any{
		"event":               ev,
		"taskKey":             state.LastTaskKey,
		"gate":                state.Gate,
		"total":               state.TotalTasksScored,
		"ledgerEventsTotal":   state.LedgerEventsTotal,
		"ledgerScoredEvents":  state.LedgerScoredEvents,
		"newTaskScored":       state.NewTasksDelta > 0,
		"newTasksDelta":       state.NewTasksDelta,
		"effectiveTasksDelta": state.EffectiveTasksDelta,
		"scoredOpsDelta":      state.ScoredOpsDelta,
	})
}

func runFindingEvent(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := newFlagSet("finding-event")
	repo := fs.String("repo", defaultRepoRoot(), "repository root")
	ledgerDir := fs.String("ledger-dir", "", "ledger directory override")
	inputPath := fs.String("input", "-", "JSON input file or '-' for stdin")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	dir, err := resolveLedgerDir(loaded, *ledgerDir, flagWasSet(fs, "ledger-dir"))
	if err != nil {
		return err
	}
	raw, err := readInput(*inputPath, stdin)
	if err != nil {
		return err
	}
	if serr := scanJSONTokensNoSecrets(raw, true, 0); serr != nil {
		if rawErr := checkNoSecrets(string(raw)); rawErr != nil {
			return rawErr
		}
		return serr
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
	fs := newFlagSet("report")
	repo := fs.String("repo", defaultRepoRoot(), "repository root")
	ledgerDir := fs.String("ledger-dir", "", "ledger directory override")
	projectID := fs.String("project-id", "", "optional project ID filter")
	newTasks := fs.Int("new-tasks", 0, "number of new tasks scored in this cycle (must be >= 0; required > 0 to authorize proposals)")
	sinceEventCount := fs.Int("since-event-count", 0, "durable baseline ledgerEventsTotal captured at cycle start; derives exact effective new tasks from events-v2.jsonl (immune to lost stdout on writes or dismissals)")
	format := fs.String("format", "md", "output format: md or json")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	newTasksProvided := flagWasSet(fs, "new-tasks")
	sinceProvided := flagWasSet(fs, "since-event-count")
	if newTasksProvided && *newTasks < 0 {
		return fmt.Errorf("--new-tasks must be >= 0 (got %d)", *newTasks)
	}
	if sinceProvided && *sinceEventCount < 0 {
		return fmt.Errorf("--since-event-count must be >= 0 (got %d)", *sinceEventCount)
	}
	if newTasksProvided && sinceProvided {
		return errors.New("--new-tasks and --since-event-count cannot be combined")
	}
	if err := checkNoSecrets(*projectID); err != nil {
		return errors.New("project-id rejected: matched secret pattern")
	}
	if err := validateIdentityComponent("projectId", *projectID, false); err != nil {
		return err
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	dir, err := resolveLedgerDir(loaded, *ledgerDir, flagWasSet(fs, "ledger-dir"))
	if err != nil {
		return err
	}
	events, corrupt, err := readLedgerEvents(dir, loaded)
	if err != nil {
		return err
	}
	var newTasksPtr *int
	var cycleKeys []string
	if sinceProvided {
		cnt, keys, cerr := CountEffectiveNewTasksSince(events, *projectID, *sinceEventCount)
		if cerr != nil {
			return cerr
		}
		newTasksPtr = &cnt
		cycleKeys = keys
	} else if newTasksProvided {
		v := *newTasks
		newTasksPtr = &v
	}
	state := ComputeLedgerState(loaded, events, corrupt, *projectID, newTasksPtr)
	if sinceProvided {
		cnt := *newTasksPtr
		if cycleKeys == nil {
			cycleKeys = []string{}
		}
		state.CycleNewTasks = &cnt
		state.CycleNewTaskKeys = &cycleKeys
	}
	if *format == "json" {
		return writeJSON(stdout, state)
	}
	if *format != "md" {
		return fmt.Errorf("unsupported format %q (expected md or json)", safeDiagValue(*format))
	}
	return renderMarkdownReport(stdout, state)
}

func runSchedulePlan(args []string, stdout io.Writer) error {
	fs := newFlagSet("schedule-plan")
	repo := fs.String("repo", defaultRepoRoot(), "repository root")
	currentPath := fs.String("current", "", "optional JSON file exported from T3 scheduled tasks (enrich prompt via list_scheduled_tasks({scheduledTaskId}) when default summary omits prompt)")
	projectID := fs.String("project-id", "", "optional expected T3 projectId")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := checkNoSecrets(*projectID); err != nil {
		return errors.New("project-id rejected: matched secret pattern")
	}
	if err := validateIdentityComponent("projectId", *projectID, false); err != nil {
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
		if derr := validateJSONNoDuplicateKeys(raw); derr != nil {
			return fmt.Errorf("parse current schedules JSON: %w", derr)
		}
		var parsed T3ScheduledTaskList
		if uerr := json.Unmarshal(raw, &parsed); uerr != nil {
			return fmt.Errorf("parse current schedules JSON: %w", uerr)
		}
		current = &parsed
	}
	plan, err := BuildSchedulePlan(loaded, current, *projectID)
	if err != nil {
		return err
	}
	for _, item := range plan.Expected {
		itemRaw, merr := marshalJSONNoEscape(item)
		if merr != nil {
			return merr
		}
		if err := checkNoSecrets(string(itemRaw)); err != nil {
			return errors.New("schedule-plan output blocked: potential credential detected")
		}
	}
	for _, item := range plan.Diffs {
		itemRaw, merr := marshalJSONNoEscape(item)
		if merr != nil {
			return merr
		}
		if err := checkNoSecrets(string(itemRaw)); err != nil {
			return errors.New("schedule-plan output blocked: potential credential detected")
		}
	}
	return writeJSON(stdout, plan)
}

func runValidateResult(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := newFlagSet("validate-result")
	repo := fs.String("repo", defaultRepoRoot(), "repository root")
	inputPath := fs.String("input", "-", "stage result JSON file or '-' for stdin")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	loaded, err := LoadAndValidateFactory(*repo)
	if err != nil {
		return err
	}
	raw, err := readInput(*inputPath, stdin)
	if err != nil {
		return err
	}
	if serr := scanJSONTokensNoSecrets(raw, true, 0); serr != nil {
		if rawErr := checkNoSecrets(string(raw)); rawErr != nil {
			return fmt.Errorf("stage result: %w", rawErr)
		}
		return fmt.Errorf("stage result: %w", serr)
	}
	var obj any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("parse stage result JSON: %w", err)
	}
	if err := validateAgainstSchema(loaded.Schemas.stageResult, obj, "stage-result"); err != nil {
		return err
	}
	if err := validateReviewResultSemantics(loaded, obj); err != nil {
		return err
	}
	return writeJSON(stdout, map[string]any{"status": "ok"})
}

func validateReviewResultSemantics(loaded *LoadedFactory, obj any) error {
	m, ok := obj.(map[string]any)
	if !ok {
		return nil
	}
	stage, _ := m["stage"].(string)
	if stage != "review" {
		return nil
	}
	topRev, _ := m["reviewedRevision"].(string)
	if len(strings.TrimSpace(topRev)) < 7 {
		return errors.New("stage-result: reviewedRevision must contain at least 7 non-whitespace characters")
	}
	mode, _ := m["reviewMode"].(string)
	explicitMode := mode == "single" || mode == "dual"
	rawReviewers, _ := m["reviewers"].([]any)
	models := make(map[string]struct{}, len(rawReviewers))
	families := make(map[string]struct{}, len(rawReviewers))
	threadLinks := make(map[string]struct{}, len(rawReviewers))
	type parsedReviewer struct {
		rawModel string
		canon    string
		family   string
		known    bool
	}
	parsed := make([]parsedReviewer, 0, len(rawReviewers))
	for i, item := range rawReviewers {
		entry, _ := item.(map[string]any)
		rev, _ := entry["reviewedRevision"].(string)
		if rev != topRev {
			return fmt.Errorf("stage-result: reviewers[%d].reviewedRevision %q does not match top-level reviewedRevision %q", i, rev, topRev)
		}
		var threadLinkKey string
		if explicitMode {
			threadLinkKey = canonicalThreadLinkIdentity(asString(entry["threadLink"]))
		} else {
			threadLinkKey = strings.TrimSpace(asString(entry["threadLink"]))
		}
		if threadLinkKey == "" {
			return fmt.Errorf("stage-result: reviewers[%d].threadLink must not be blank", i)
		}
		if _, dup := threadLinks[threadLinkKey]; dup {
			return fmt.Errorf("stage-result: duplicate reviewer threadLink %q", threadLinkKey)
		}
		threadLinks[threadLinkKey] = struct{}{}
		rawModel := asString(entry["model"])
		var (
			stripped string
			canon    string
		)
		if explicitMode {
			var serr error
			stripped, serr = stripModelQualifiers(rawModel)
			if serr != nil {
				return fmt.Errorf("stage-result: reviewers[%d].model %q %w", i, rawModel, serr)
			}
			canon = canonicalizeExplicitModel(stripped)
		} else {
			canon = legacyCanonicalModelIdentity(rawModel)
		}
		if canon == "" {
			return fmt.Errorf("stage-result: reviewers[%d].model must contain alphanumeric model identifier", i)
		}
		if _, dup := models[canon]; dup {
			return fmt.Errorf("stage-result: duplicate canonical reviewer model %q (reviewers must use distinct reviewer models)", canon)
		}
		models[canon] = struct{}{}
		var (
			family string
			known  bool
		)
		if explicitMode {
			var ferr error
			family, known, ferr = detectReviewerModelFamily(stripped)
			if ferr != nil {
				return fmt.Errorf("stage-result: reviewers[%d].model %q %w", i, rawModel, ferr)
			}
			if known {
				families[family] = struct{}{}
			}
		} else {
			isClaude := strings.Contains(canon, "claude")
			isCodexOrGPT := strings.Contains(canon, "gpt") || strings.Contains(canon, "codex") || strings.Contains(canon, "astra")
			if isClaude && isCodexOrGPT {
				return fmt.Errorf("stage-result: reviewers[%d].model %q ambiguously matches multiple reviewer families", i, rawModel)
			}
		}
		parsed = append(parsed, parsedReviewer{rawModel: rawModel, canon: canon, family: family, known: known})
	}
	switch mode {
	case "single":
		if len(parsed) != 1 {
			return fmt.Errorf("stage-result: reviewMode \"single\" requires exactly 1 reviewer entry (got %d)", len(parsed))
		}
		expectedRaw := configuredSingleReviewerModel(loaded)
		expectedStripped, serr := stripModelQualifiers(expectedRaw)
		expectedCanon := ""
		if serr == nil {
			expectedCanon = canonicalizeExplicitModel(expectedStripped)
		}
		if expectedCanon == "" {
			return errors.New(`stage-result: reviewMode "single" requires a configured reviewer worker model in .factory/workers/reviewer/worker.md`)
		}
		if parsed[0].canon != expectedCanon {
			return fmt.Errorf("stage-result: reviewMode \"single\" requires configured reviewer model %q (got %q)", expectedRaw, parsed[0].rawModel)
		}
		return nil
	case "dual":
		if len(models) < 2 {
			return fmt.Errorf("stage-result: reviewMode \"dual\" requires at least 2 distinct reviewer models (got %d)", len(models))
		}
		for i, r := range parsed {
			if !r.known {
				return fmt.Errorf("stage-result: reviewMode \"dual\" requires recognized reviewer model families (reviewers[%d].model %q is unrecognized)", i, r.rawModel)
			}
		}
		if len(families) < 2 {
			return fmt.Errorf("stage-result: reviewMode \"dual\" requires reviewers from at least 2 distinct model families (got %d)", len(families))
		}
		return nil
	default:
		return nil
	}
}

func configuredSingleReviewerModel(loaded *LoadedFactory) string {
	if loaded == nil {
		return ""
	}
	workerSlug := "reviewer"
	if info, ok := loaded.BlueprintAll["review"]; ok && strings.TrimSpace(info.Worker) != "" {
		workerSlug = strings.TrimSpace(info.Worker)
	}
	w := loaded.Workers[workerSlug]
	if w == nil {
		return ""
	}
	if w.Harness != nil && w.Harness.Model != nil && strings.TrimSpace(*w.Harness.Model) != "" {
		return strings.TrimSpace(*w.Harness.Model)
	}
	if w.Model != nil && strings.TrimSpace(*w.Model) != "" {
		return strings.TrimSpace(*w.Model)
	}
	return ""
}

type reviewerFamilySpec struct {
	name   string
	tokens []string
}

var reviewerModelFamilies = []reviewerFamilySpec{
	{name: "claude", tokens: []string{"claude"}},
	{name: "openai", tokens: []string{"gpt", "codex", "astra", "chatgpt"}},
	{name: "gemini", tokens: []string{"gemini"}},
	{name: "kimi", tokens: []string{"kimi"}},
	{name: "deepseek", tokens: []string{"deepseek"}},
	{name: "glm", tokens: []string{"glm"}},
	{name: "qwen", tokens: []string{"qwen"}},
	{name: "grok", tokens: []string{"grok"}},
	{name: "llama", tokens: []string{"llama"}},
	{name: "minimax", tokens: []string{"minimax"}},
	{name: "mistral", tokens: []string{"mistral"}},
}

func detectReviewerModelFamily(stripped string) (string, bool, error) {
	tokens := modelIdentityTokens(stripped)
	if len(tokens) == 0 {
		return "", false, nil
	}
	tokenSet := make(map[string]struct{}, len(tokens))
	for _, tok := range tokens {
		tokenSet[tok] = struct{}{}
	}
	var matched []string
	for _, spec := range reviewerModelFamilies {
		for _, kw := range spec.tokens {
			if _, ok := tokenSet[kw]; ok {
				matched = append(matched, spec.name)
				break
			}
		}
	}
	if len(matched) > 1 {
		return "", false, fmt.Errorf("ambiguously matches multiple reviewer families (%s)", strings.Join(matched, ", "))
	}
	if len(matched) == 1 {
		return matched[0], true, nil
	}
	return "", false, nil
}

func stripModelQualifiers(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if strings.ContainsAny(s, "[]") {
		openIdx := strings.IndexByte(s, '[')
		closeIdx := strings.IndexByte(s, ']')
		if openIdx < 0 || closeIdx != len(s)-1 || openIdx >= closeIdx {
			return "", errors.New("contains malformed bracketed model qualifier")
		}
		qual := strings.TrimSpace(s[openIdx+1 : closeIdx])
		if qual == "" || strings.ContainsAny(qual, "[]") {
			return "", errors.New("contains malformed bracketed model qualifier")
		}
		if _, known, ferr := detectReviewerModelFamily(qual); ferr != nil || known {
			return "", errors.New("contains model family name inside bracketed qualifier")
		}
		s = strings.TrimSpace(s[:openIdx])
	}
	if idx := strings.LastIndexByte(s, '/'); idx >= 0 {
		s = strings.TrimSpace(s[idx+1:])
	}
	return s, nil
}

func canonicalizeExplicitModel(stripped string) string {
	return strings.Join(modelIdentityTokens(stripped), "-")
}

func canonicalizeStrippedModel(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func modelIdentityTokens(s string) []string {
	lower := strings.ToLower(s)
	var tokens []string
	var cur strings.Builder
	var lastKind byte
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
		lastKind = 0
	}
	for _, r := range lower {
		var kind byte
		switch {
		case r >= 'a' && r <= 'z':
			kind = 'a'
		case r >= '0' && r <= '9':
			kind = 'd'
		default:
			flush()
			continue
		}
		if lastKind != 0 && kind != lastKind {
			flush()
		}
		cur.WriteRune(r)
		lastKind = kind
	}
	flush()
	return tokens
}

func legacyCanonicalModelIdentity(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "["); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = s[idx+1:]
	}
	return canonicalizeStrippedModel(s)
}

func canonicalThreadLinkIdentity(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "<") || strings.HasSuffix(s, ">") {
		if !strings.HasPrefix(s, "<") || strings.IndexByte(s, '>') != len(s)-1 {
			return ""
		}
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" || strings.ContainsAny(inner, "<> \t\r\n") {
			return ""
		}
		return inner
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, ")") {
		depth := 0
		escaped := false
		closeLabel := -1
		for i := 0; i < len(s); i++ {
			ch := s[i]
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '[' {
				depth++
			} else if ch == ']' {
				depth--
				if depth == 0 {
					closeLabel = i
					break
				}
			}
		}
		if closeLabel > 0 && closeLabel+1 < len(s) && s[closeLabel+1] == '(' {
			target := strings.TrimSpace(s[closeLabel+2 : len(s)-1])
			if target == "" {
				return ""
			}
			if strings.HasPrefix(target, "<") {
				end := strings.IndexByte(target, '>')
				if end <= 0 {
					return ""
				}
				inner := strings.TrimSpace(target[1:end])
				rest := strings.TrimSpace(target[end+1:])
				if inner == "" || strings.ContainsAny(inner, "<> \t\r\n") || strings.ContainsAny(rest, "<>") {
					return ""
				}
				return inner
			}
			if fields := strings.Fields(target); len(fields) > 0 {
				target = fields[0]
			}
			if strings.ContainsAny(target, "<>") {
				return ""
			}
			return target
		}
	}
	if strings.ContainsAny(s, "<>") {
		return ""
	}
	return s
}

func asString(v any) string {
	s, _ := v.(string)
	return s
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
	printf("- **Self-Improvement Gate**: mode=`%s`, thresholdMet=`%v`, proposalAllowed=`%v` (`%s`), unresolved unique tasks=`%d` (thresholds: sameCause>=`%d`, or unresolved>=`%d` & commonCause>=`%d`)\n",
		st.Gate.Mode, st.Gate.ThresholdMet, st.Gate.ProposalAllowed, st.Gate.TriggerReason, st.Gate.UnresolvedUniqueTasks,
		st.Gate.SameCauseMin, st.Gate.UnresolvedTasksMin, st.Gate.CommonCauseMin)
	if st.Gate.BlockedReason != "" {
		printf("- **Gate Guard**: %s\n", st.Gate.BlockedReason)
	}
	if st.Windows.InsufficientSamples {
		printf("- **Non-overlapping Window Trend**: insufficient samples for two full `%d`-task windows (have `%d`)\n", st.Windows.WindowSize, st.Windows.TotalTasks)
	} else {
		var parts []string
		for _, slug := range sortedKeys(st.Windows.Latest) {
			latest := st.Windows.Latest[slug]
			prev := st.Windows.Previous[slug]
			switch {
			case !latest.HasApplicable && !prev.HasApplicable:
				parts = append(parts, fmt.Sprintf("`%s` N/A -> N/A", slug))
			case !prev.HasApplicable:
				parts = append(parts, fmt.Sprintf("`%s` N/A -> %.1f%%", slug, latest.ApplicablePassRate*100))
			case !latest.HasApplicable:
				parts = append(parts, fmt.Sprintf("`%s` %.1f%% -> N/A", slug, prev.ApplicablePassRate*100))
			default:
				delta := (latest.ApplicablePassRate - prev.ApplicablePassRate) * 100
				parts = append(parts, fmt.Sprintf("`%s` %.1f%% -> %.1f%% (%+.1fpp)", slug, prev.ApplicablePassRate*100, latest.ApplicablePassRate*100, delta))
			}
		}
		printf("- **Non-overlapping Window Trend** (prev `%d` vs latest `%d` tasks, applicable pass rate): %s\n",
			st.Windows.WindowSize, st.Windows.WindowSize, strings.Join(parts, "; "))
	}
	printf("\n| Scorer | Total | Raw Pass Rate | Applicable Total | Applicable Pass Rate | Mean (Applicable) |\n")
	printf("| --- | ---: | ---: | ---: | ---: | ---: |\n")
	for _, slug := range sortedKeys(st.Metrics) {
		m := st.Metrics[slug]
		appRate := "N/A"
		appMean := "N/A"
		if m.HasApplicable {
			appRate = fmt.Sprintf("%.1f%% (%d/%d)", m.ApplicablePassRate*100, m.ApplicablePassed, m.ApplicableTotal)
			appMean = fmt.Sprintf("%.3f", m.ApplicableMean)
		}
		printf("| `%s` | %d | %.1f%% (%d/%d) | %d | %s | %s |\n",
			slug, m.Total, m.RawPassRate*100, m.RawPassed, m.Total,
			m.ApplicableTotal, appRate, appMean)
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
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
