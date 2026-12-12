package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func repoRootForTest(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	return abs
}

func copyFactoryFixture(t *testing.T) string {
	t.Helper()
	srcRoot := repoRootForTest(t)
	dstRoot := t.TempDir()

	// Copy .factory, .agents/skills, .github/CODEOWNERS, and referenced docs/runtime files.
	copyTree := func(rel string) {
		src := filepath.Join(srcRoot, rel)
		dst := filepath.Join(dstRoot, rel)
		if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
			t.Fatalf("copy %s: %v", rel, err)
		}
	}

	copyTree(".factory")
	if err := os.MkdirAll(filepath.Join(dstRoot, ".agents", "skills"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dstRoot, ".github"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstRoot, ".github", "CODEOWNERS"), []byte("* @hxp0618\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dstRoot, "docs", "runtime"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, doc := range []string{"dev-local-dev.md", "dev-t3code-sync.md", "dev-release.md", "dev-desktop-release.md"} {
		if err := os.WriteFile(filepath.Join(dstRoot, "docs", "runtime", doc), []byte("# doc\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dstRoot
}

func TestLiveRepositoryFactorySpecValid(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatalf("live .factory validation failed: %v", err)
	}
	if loaded.Manifest.SchemaVersion != "0.1" {
		t.Fatalf("unexpected schemaVersion %q", loaded.Manifest.SchemaVersion)
	}
	if len(loaded.Workers) != 3 {
		t.Fatalf("expected 3 workers, got %d", len(loaded.Workers))
	}
	if len(loaded.Scorers) != 2 {
		t.Fatalf("expected 2 scorers, got %d", len(loaded.Scorers))
	}
	if len(loaded.Automations) != 2 {
		t.Fatalf("expected 2 automations, got %d", len(loaded.Automations))
	}
	if len(loaded.BlueprintAll) != 8 {
		t.Fatalf("expected 8 blueprint stages, got %d", len(loaded.BlueprintAll))
	}
	for _, entry := range []string{"triage", "measure", "sync"} {
		if !canReachEndFrom(loaded.BlueprintAll, entry) {
			t.Fatalf("stage %q cannot reach end", entry)
		}
	}
}

func TestFactoryValidationNegativeCases(t *testing.T) {
	t.Parallel()

	t.Run("rejects unknown top-level core field", func(t *testing.T) {
		t.Parallel()
		root := copyFactoryFixture(t)
		p := filepath.Join(root, ".factory", "factory.yaml")
		raw, _ := os.ReadFile(p)
		_ = os.WriteFile(p, append(raw, []byte("\nselfImprovement:\n  failedRunThreshold: 3\n")...), 0o600)
		_, err := LoadAndValidateFactory(root)
		if err == nil || !strings.Contains(err.Error(), "selfImprovement") {
			t.Fatalf("expected rejection of non-x top-level selfImprovement, got: %v", err)
		}
	})

	t.Run("rejects duplicate YAML keys", func(t *testing.T) {
		t.Parallel()
		root := copyFactoryFixture(t)
		p := filepath.Join(root, ".factory", "factory.yaml")
		raw, _ := os.ReadFile(p)
		_ = os.WriteFile(p, append(raw, []byte("\nname: duplicate\n")...), 0o600)
		_, err := LoadAndValidateFactory(root)
		if err == nil || !strings.Contains(err.Error(), "duplicate YAML key") {
			t.Fatalf("expected duplicate YAML key error, got: %v", err)
		}
	})

	t.Run("rejects multiple foremen", func(t *testing.T) {
		t.Parallel()
		root := copyFactoryFixture(t)
		p := filepath.Join(root, ".factory", "workers", "builder", "worker.md")
		_ = os.WriteFile(p, []byte("---\nworkerRole: foreman\n---\nDuplicate foreman\n"), 0o600)
		_, err := LoadAndValidateFactory(root)
		if err == nil || !strings.Contains(err.Error(), "exactly one worker with workerRole: foreman") {
			t.Fatalf("expected multiple foreman rejection, got: %v", err)
		}
	})

	t.Run("rejects spawnableBy when blueprint exists", func(t *testing.T) {
		t.Parallel()
		root := copyFactoryFixture(t)
		p := filepath.Join(root, ".factory", "workers", "builder", "worker.md")
		_ = os.WriteFile(p, []byte("---\nworkerRole: implement\nspawnableBy: [foreman]\n---\nBuilder\n"), 0o600)
		_, err := LoadAndValidateFactory(root)
		if err == nil || !strings.Contains(err.Error(), "spawnableBy is forbidden") {
			t.Fatalf("expected spawnableBy rejection, got: %v", err)
		}
	})

	t.Run("rejects symlink inside .factory", func(t *testing.T) {
		t.Parallel()
		root := copyFactoryFixture(t)
		if err := os.Symlink(filepath.Join(root, ".github", "CODEOWNERS"), filepath.Join(root, ".factory", "bad-link")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		_, err := LoadAndValidateFactory(root)
		if err == nil || !strings.Contains(err.Error(), "symlinks are forbidden") {
			t.Fatalf("expected symlink rejection, got: %v", err)
		}
	})

	t.Run("rejects stage-targeted automation with model override", func(t *testing.T) {
		t.Parallel()
		root := copyFactoryFixture(t)
		p := filepath.Join(root, ".factory", "automations", "self-improvement", "automation.md")
		_ = os.WriteFile(p, []byte("---\nstage: measure\nmodel: gemini-4-carbon\ntriggers:\n  - provider: schedule\n    event: cron_fired\n    schedule:\n      cron: \"30 20 * * *\"\n---\nRun.\n"), 0o600)
		_, err := LoadAndValidateFactory(root)
		if err == nil || !strings.Contains(err.Error(), "schema validation failed") {
			t.Fatalf("expected stage+model override rejection, got: %v", err)
		}
	})

	t.Run("rejects scorer without failing label", func(t *testing.T) {
		t.Parallel()
		root := copyFactoryFixture(t)
		p := filepath.Join(root, ".factory", "scorers", "efficiency", "scorer.md")
		_ = os.WriteFile(p, []byte("---\nname: Efficiency\nscopeMode: task\npassingScore: 0.5\nlabels:\n  - value: a\n    score: 0.8\n  - value: b\n    score: 1.0\n---\nRubric body.\n"), 0o600)
		_, err := LoadAndValidateFactory(root)
		if err == nil || !strings.Contains(err.Error(), "at least one score >= passingScore") {
			t.Fatalf("expected missing failing label rejection, got: %v", err)
		}
	})

	t.Run("rejects renamed or missing runbook path", func(t *testing.T) {
		t.Parallel()
		root := copyFactoryFixture(t)
		_ = os.Remove(filepath.Join(root, "docs", "runtime", "dev-t3code-sync.md"))
		_, err := LoadAndValidateFactory(root)
		if err == nil || !strings.Contains(err.Error(), "runbooks.sync") {
			t.Fatalf("expected missing runbook error, got: %v", err)
		}
	})

	t.Run("rejects prompt.file path escape", func(t *testing.T) {
		t.Parallel()
		root := copyFactoryFixture(t)
		p := filepath.Join(root, ".factory", "factory.yaml")
		raw, _ := os.ReadFile(p)
		replaced := strings.Replace(string(raw), "file: stages/triage.md", "file: ../AGENTS.md", 1)
		_ = os.WriteFile(p, []byte(replaced), 0o600)
		_, err := LoadAndValidateFactory(root)
		if err == nil || !strings.Contains(err.Error(), "escapes base directory") {
			t.Fatalf("expected path escape error, got: %v", err)
		}
	})

	t.Run("rejects blueprint that cannot reach end", func(t *testing.T) {
		t.Parallel()
		root := copyFactoryFixture(t)
		p := filepath.Join(root, ".factory", "factory.yaml")
		raw, _ := os.ReadFile(p)
		replaced := strings.Replace(string(raw), "to: end", "to: triage", 1)
		_ = os.WriteFile(p, []byte(replaced), 0o600)
		_, err := LoadAndValidateFactory(root)
		if err == nil || !strings.Contains(err.Error(), "cannot reach 'end'") {
			t.Fatalf("expected unreachable end error, got: %v", err)
		}
	})
}

func TestLedgerScoringThresholdsLifecycleAndPrivacy(t *testing.T) {
	t.Parallel()
	root := copyFactoryFixture(t)
	loaded, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatalf("load fixture: %v", err)
	}
	ledgerDir := filepath.Join(t.TempDir(), "ledger")

	// 1. Reject unknown label.
	_, _, err = RecordJudgeScores(loaded, ledgerDir, JudgeInput{
		ProjectID:    "proj-1",
		RootThreadID: "th-bad",
		RunID:        "run-1",
		Status:       "completed",
		Judgments: map[string]JudgeScoreItem{
			"efficiency": {Label: "made_up_label", Category: "pass"},
		},
	}, "abc1234", "antigravity", "gemini-4-carbon")
	if err == nil || !strings.Contains(err.Error(), "not defined in scorer") {
		t.Fatalf("expected invalid label error, got: %v", err)
	}

	// 2. Reject plaintext secret / credential URL.
	_, _, err = RecordJudgeScores(loaded, ledgerDir, JudgeInput{
		ProjectID:    "proj-1",
		RootThreadID: "th-secret",
		RunID:        "run-1",
		Status:       "completed",
		Judgments: map[string]JudgeScoreItem{
			"efficiency": {Label: "highly_efficient", Category: "pass", Summary: "used https://admin:supersecret@example.com"},
		},
	}, "abc1234", "antigravity", "gemini-4-carbon")
	if err == nil || !strings.Contains(err.Error(), "plaintext secret") {
		t.Fatalf("expected secret rejection error, got: %v", err)
	}

	// 3. Test deduplication & 7 threshold boundary cases.
	record := func(threadID, runID, effLabel, effCat, tqLabel, tqCat string) *LedgerStateV2 {
		t.Helper()
		_, st, rerr := RecordJudgeScores(loaded, ledgerDir, JudgeInput{
			ProjectID:    "proj-1",
			RootThreadID: threadID,
			RunID:        runID,
			Status:       "completed",
			Judgments: map[string]JudgeScoreItem{
				"efficiency":   {Label: effLabel, Category: effCat, EvidenceRefs: []string{"activity:10"}},
				"test-quality": {Label: tqLabel, Category: tqCat, EvidenceRefs: []string{"activity:20"}},
			},
		}, "abc1234", "antigravity", "gemini-4-carbon")
		if rerr != nil {
			t.Fatalf("record %s/%s: %v", threadID, runID, rerr)
		}
		return st
	}

	// Boundary A: exact passing score 0.5 (insufficient_evidence) excluded from applicable pass rate and does not trigger failure.
	st := record("th-exempt", "run-1", "highly_efficient", "pass", "insufficient_evidence", "exempt_non_code")
	if st.Gate.Triggered {
		t.Fatalf("passing/exempt task must not trigger gate")
	}
	if st.Metrics["test-quality"].ApplicableTotal != 0 || st.Metrics["test-quality"].RawPassed != 1 {
		t.Fatalf("insufficient_evidence should be raw-passed but excluded from applicable: %+v", st.Metrics["test-quality"])
	}

	// Boundary B: same task recorded 10 times idempotently must NOT trigger.
	for range 10 {
		st = record("th-dup", "run-1", "mostly_inefficient", "cause_a", "missing_or_partial_coverage", "cause_a")
	}
	if st.Gate.Triggered || st.Gate.UnresolvedUniqueTasks != 1 {
		t.Fatalf("duplicate recordings of 1 task must deduplicate to 1 task, got triggered=%v count=%d", st.Gate.Triggered, st.Gate.UnresolvedUniqueTasks)
	}

	// Boundary C: 2 tasks with same cause -> still below sameCauseMin (3).
	st = record("th-a2", "run-1", "mostly_inefficient", "cause_a", "well_tested", "pass")
	if st.Gate.Triggered {
		t.Fatalf("2 tasks with same cause should not trigger (need 3)")
	}

	// Boundary D: 3rd distinct task with same cause -> triggers!
	st = record("th-a3", "run-1", "mostly_inefficient", "cause_a", "well_tested", "pass")
	if !st.Gate.Triggered || len(st.Gate.EligibleCategories) != 1 || st.Gate.EligibleCategories[0] != "cause_a" {
		t.Fatalf("3 distinct tasks with same cause should trigger cause_a, got: %+v", st.Gate)
	}

	// Boundary E: open PR covers cause_a -> suppresses re-trigger!
	_, st, err = RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID: "proj-1",
		Event:     "pr_opened",
		Finding: LedgerFinding{
			Categories: []string{"cause_a"},
			TaskKeys:   []string{"proj-1|th-dup|run-1", "proj-1|th-a2|run-1", "proj-1|th-a3|run-1"},
			RefType:    "pr",
			RefURL:     "https://github.com/opengent7/opengent/pull/999",
		},
	})
	if err != nil {
		t.Fatalf("record pr_opened: %v", err)
	}
	if st.Gate.Triggered {
		t.Fatalf("active PR covering cause_a should suppress re-trigger, got: %+v", st.Gate)
	}

	// Boundary F: PR closed unmerged -> reopens cause_a and triggers again!
	_, st, err = RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID: "proj-1",
		Event:     "pr_closed",
		Finding: LedgerFinding{
			Categories: []string{"cause_a"},
			RefType:    "pr",
			RefURL:     "https://github.com/opengent7/opengent/pull/999",
		},
	})
	if err != nil {
		t.Fatalf("record pr_closed: %v", err)
	}
	if !st.Gate.Triggered || st.Findings["cause_a"].Status != "reopened" {
		t.Fatalf("closed unmerged PR should reopen cause_a and trigger, got gate=%+v finding=%+v", st.Gate, st.Findings["cause_a"])
	}

	// Boundary G: PR merged -> enters monitoring (no longer triggering until recurrence).
	_, st, err = RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID: "proj-1",
		Event:     "pr_merged",
		Finding: LedgerFinding{
			Categories: []string{"cause_a"},
			RefType:    "pr",
			RefURL:     "https://github.com/opengent7/opengent/pull/1000",
		},
	})
	if err != nil {
		t.Fatalf("record pr_merged: %v", err)
	}
	if st.Gate.Triggered || st.Findings["cause_a"].Status != "monitoring" {
		t.Fatalf("merged PR should move cause_a to monitoring and stop trigger, got gate=%+v finding=%+v", st.Gate, st.Findings["cause_a"])
	}

	// Verify 0700 dir & 0600 file permissions.
	dInfo, err := os.Stat(ledgerDir)
	if err != nil || dInfo.Mode().Perm() != 0o700 {
		t.Fatalf("expected ledger dir perm 0700, got %o (err=%v)", dInfo.Mode().Perm(), err)
	}
	fInfo, err := os.Stat(filepath.Join(ledgerDir, eventsV2Name))
	if err != nil || fInfo.Mode().Perm() != 0o600 {
		t.Fatalf("expected events-v2.jsonl perm 0600, got %o (err=%v)", fInfo.Mode().Perm(), err)
	}

	// Verify 10 distinct tasks with zero common cause do NOT trigger, while 10th task sharing a cause (>=2) DOES trigger.
	for i := 1; i <= 9; i++ {
		_ = record("th-uniq-"+string(rune('0'+i)), "run-1", "mostly_inefficient", "unique_cause_"+string(rune('0'+i)), "well_tested", "pass")
	}
	st = record("th-uniq-10", "run-1", "mostly_inefficient", "unique_cause_10", "well_tested", "pass")
	if st.Gate.Triggered {
		t.Fatalf("10 completely distinct causes with no commonCauseMin>=2 must not trigger: %+v", st.Gate)
	}
	st = record("th-uniq-11", "run-1", "mostly_inefficient", "unique_cause_10", "well_tested", "pass")
	if !st.Gate.Triggered || len(st.Gate.EligibleCategories) != 1 || st.Gate.EligibleCategories[0] != "unique_cause_10" {
		t.Fatalf("10+ unresolved tasks with shared cause (>=2) should trigger: %+v", st.Gate)
	}
}

func TestV1MigrationIdempotencyAndCommitVsPRRef(t *testing.T) {
	t.Parallel()
	root := copyFactoryFixture(t)
	loaded, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatalf("load fixture: %v", err)
	}
	ledgerDir := t.TempDir()
	v1Data := strings.Join([]string{
		`{"timestamp":"2026-12-11T16:33:00Z","threadId":"th-1","link":"[t1](t3-thread://v2/e/th-1)","title":"t1","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"win_pkg","reason":"r"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass","reason":"r"},"resolved":true,"prUrl":"https://github.com/opengent7/opengent/pull/534"}`,
		`{"timestamp":"2026-12-11T16:33:00Z","threadId":"th-2","link":"[t2](t3-thread://v2/e/th-2)","title":"t2","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"sync_order","reason":"r"},"testQuality":{"label":"missing_or_partial_coverage","score":0.2,"category":"cors_gap","reason":"r"},"resolved":true,"prUrl":"https://github.com/opengent7/opengent/commit/d8f62ef3"}`,
		`{"timestamp":"2026-12-11T16:33:00Z","threadId":"th-3","link":"[t3](t3-thread://v2/e/th-3)","title":"t3","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"arch_export","reason":"r"},"testQuality":{"label":"insufficient_evidence","score":0.5,"category":"exempt_non_code","reason":"r"},"resolved":false,"prUrl":null}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(ledgerDir, v1ScoresName), []byte(v1Data), 0o600); err != nil {
		t.Fatal(err)
	}

	dryRes, err := MigrateV1Ledger(loaded, ledgerDir, "proj-test", true)
	if err != nil {
		t.Fatalf("dry-run migrate: %v", err)
	}
	if dryRes.SourceRecords != 3 || dryRes.State.TotalTasksScored != 3 {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	if _, serr := os.Stat(filepath.Join(ledgerDir, eventsV2Name)); !os.IsNotExist(serr) {
		t.Fatalf("dry-run must not write events-v2.jsonl")
	}

	res1, err := MigrateV1Ledger(loaded, ledgerDir, "proj-test", false)
	if err != nil {
		t.Fatalf("real migrate #1: %v", err)
	}
	if res1.AppendedEvents != 5 { // 3 task_scored + 2 remediation refs (PR #534 and commit d8f62ef3)
		t.Fatalf("expected 5 appended events, got %d", res1.AppendedEvents)
	}
	if res1.State.Findings["win_pkg"].ActiveRefType != "pr" || res1.State.Findings["cors_gap"].ActiveRefType != "commit" {
		t.Fatalf("expected pr vs commit refType distinction, got: %+v", res1.State.Findings)
	}
	if res1.State.Gate.UnresolvedUniqueTasks != 1 || res1.State.Gate.Triggered {
		t.Fatalf("expected 1 unresolved task (th-3) and no trigger, got: %+v", res1.State.Gate)
	}

	// Second migration must append 0 events (idempotent replay).
	res2, err := MigrateV1Ledger(loaded, ledgerDir, "proj-test", false)
	if err != nil {
		t.Fatalf("real migrate #2: %v", err)
	}
	if res2.AppendedEvents != 0 || res2.State.TotalTasksScored != 3 {
		t.Fatalf("repeat migration must be idempotent, got: %+v", res2)
	}
}

func TestSchedulePlanUTCToShanghaiAndDriftDetection(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatalf("load live factory: %v", err)
	}

	plan, err := BuildSchedulePlan(loaded, nil)
	if err != nil {
		t.Fatalf("build schedule plan: %v", err)
	}
	if len(plan.Expected) != 2 {
		t.Fatalf("expected 2 scheduled automations, got %d", len(plan.Expected))
	}
	bySlug := map[string]ExpectedScheduleEntry{}
	for _, e := range plan.Expected {
		bySlug[e.Automation] = e
	}
	if bySlug["self-improvement"].LocalTimeOfDay != "04:30" {
		t.Fatalf("expected self-improvement UTC 20:30 -> Asia/Shanghai 04:30, got %q", bySlug["self-improvement"].LocalTimeOfDay)
	}
	if bySlug["t3-sync"].LocalTimeOfDay != "03:30" {
		t.Fatalf("expected t3-sync UTC 19:30 -> Asia/Shanghai 03:30, got %q", bySlug["t3-sync"].LocalTimeOfDay)
	}

	// Check drift detection when prompt differs.
	current := &T3ScheduledTaskList{
		Tasks: []T3ScheduledTask{
			{
				ScheduledTaskID: bySlug["self-improvement"].ScheduledTaskID,
				Title:           bySlug["self-improvement"].DisplayName,
				Prompt:          "old giant inline prompt",
				Enabled:         true,
				Schedule: struct {
					Type      string `json:"type"`
					TimeOfDay string `json:"timeOfDay"`
					Weekdays  []int  `json:"weekdays"`
				}{Type: "fixed_time", TimeOfDay: "04:30"},
			},
		},
	}
	diffPlan, err := BuildSchedulePlan(loaded, current)
	if err != nil {
		t.Fatalf("build schedule diff plan: %v", err)
	}
	var foundDrift, foundMissing bool
	for _, d := range diffPlan.Diffs {
		if d.Automation == "self-improvement" && d.Status == "drift" {
			foundDrift = true
		}
		if d.Automation == "t3-sync" && d.Status == "missing" {
			foundMissing = true
		}
	}
	if !foundDrift || !foundMissing {
		raw, _ := json.MarshalIndent(diffPlan.Diffs, "", "  ")
		t.Fatalf("expected drift for self-improvement and missing for t3-sync, got:\n%s", raw)
	}
}

func TestCLICheckAndPlanCommands(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	var out bytes.Buffer
	if err := run([]string{"check", "--repo", root, "--json"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("cli check failed: %v", err)
	}
	if !strings.Contains(out.String(), `"status": "ok"`) {
		t.Fatalf("unexpected check output: %s", out.String())
	}

	out.Reset()
	if err := run([]string{"plan", "--repo", root, "--entry", "measure"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("cli plan failed: %v", err)
	}
	if !strings.Contains(out.String(), `"entryStage": "measure"`) {
		t.Fatalf("unexpected plan output: %s", out.String())
	}
}
