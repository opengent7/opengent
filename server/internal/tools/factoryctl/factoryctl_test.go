package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func repoRootForTest(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	// server/internal/tools/factoryctl -> repo root is 4 levels up.
	return filepath.Clean(filepath.Join(wd, "..", "..", "..", ".."))
}

func copyFactoryFixture(t *testing.T) string {
	t.Helper()
	srcRoot := repoRootForTest(t)
	dstRoot := t.TempDir()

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
	for _, f := range []string{"dev-local-dev.md", "dev-t3code-sync.md", "dev-release.md", "dev-desktop-release.md"} {
		if err := os.WriteFile(filepath.Join(dstRoot, "docs", "runtime", f), []byte("# stub\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dstRoot
}

func TestLiveRepositoryFactorySpecValid(t *testing.T) {
	t.Parallel()
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatalf("live .factory validation failed: %v", err)
	}
	if loaded.Manifest.SchemaVersion != "0.1" {
		t.Fatalf("expected schemaVersion 0.1, got %q", loaded.Manifest.SchemaVersion)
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
	if !strings.HasPrefix(loaded.Digest, "sha256:") {
		t.Fatalf("expected sha256 digest, got %q", loaded.Digest)
	}
	// P1-08: ensure factory self-improvement cannot autonomously edit factory control-plane stages.
	for _, area := range loaded.Manifest.XOpengent.SelfImprovement.AllowedAreas {
		if area == "factory-stages" {
			t.Fatalf("factory-stages must not be in allowedAreas")
		}
	}
	foundForbidden := false
	for _, area := range loaded.Manifest.XOpengent.SelfImprovement.ForbiddenAreas {
		if area == "factory-control-plane" {
			foundForbidden = true
		}
	}
	if !foundForbidden {
		t.Fatalf("expected factory-control-plane in forbiddenAreas")
	}
}

func TestFactoryValidationNegativeCases(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		mutate  func(t *testing.T, root string)
		wantErr string
	}{
		{
			name: "rejects unknown top-level core field",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "factory.yaml")
				raw, _ := os.ReadFile(p)
				raw = append(raw, []byte("\nselfImprovement:\n  enabled: true\n")...)
				_ = os.WriteFile(p, raw, 0o600)
			},
			wantErr: "additional properties 'selfImprovement' not allowed",
		},
		{
			name: "rejects duplicate YAML keys",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "factory.yaml")
				raw, _ := os.ReadFile(p)
				raw = append(raw, []byte("\nname: duplicate-name\n")...)
				_ = os.WriteFile(p, raw, 0o600)
			},
			wantErr: "duplicate YAML key",
		},
		{
			name: "rejects multi-document YAML",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "factory.yaml")
				raw, _ := os.ReadFile(p)
				raw = append(raw, []byte("\n---\nextra: doc\n")...)
				_ = os.WriteFile(p, raw, 0o600)
			},
			wantErr: "multi-document YAML is forbidden",
		},
		{
			name: "rejects frontmatter with only --- without panicking",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "workers", "builder", "worker.md")
				_ = os.WriteFile(p, []byte("---"), 0o600)
			},
			wantErr: "missing closing '---'",
		},
		{
			name: "rejects multiple foremen",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "workers", "builder", "worker.md")
				raw, _ := os.ReadFile(p)
				s := strings.Replace(string(raw), "workerRole: implement", "workerRole: foreman", 1)
				_ = os.WriteFile(p, []byte(s), 0o600)
			},
			wantErr: "exactly one worker with workerRole: foreman",
		},
		{
			name: "rejects nested leaf stage staffed by root foreman",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "factory.yaml")
				raw, _ := os.ReadFile(p)
				s := strings.Replace(string(raw),
					"    handoff:\n      displayName: Handoff\n      description: Produce concise evidence-backed final report and enforce workspace hygiene cleanup.\n      worker: foreman\n      inputs: Outputs from completed stages, remaining risks, and temporary worktree/log inventory.\n      outputs: Structured completion summary with verified evidence, explicit unverified boundaries, and workspace cleanup status.\n      prompt:\n        file: stages/handoff.md\n      to: end",
					"    handoff:\n      displayName: Handoff\n      description: Nested handoff.\n      worker: builder\n      start:\n        to: inner_leaf\n      stages:\n        inner_leaf:\n          displayName: Inner\n          worker: foreman\n          prompt: Inline prompt.\n          to: end\n      to: end",
					1)
				_ = os.WriteFile(p, []byte(s), 0o600)
			},
			wantErr: "nested stage \"inner_leaf\" must not use root foreman worker \"foreman\"",
		},
		{
			name: "rejects spawnableBy when blueprint exists",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "workers", "builder", "worker.md")
				raw, _ := os.ReadFile(p)
				s := strings.Replace(string(raw), "workerRole: implement", "workerRole: implement\nspawnableBy:\n  - foreman", 1)
				_ = os.WriteFile(p, []byte(s), 0o600)
			},
			wantErr: "spawnableBy is forbidden",
		},
		{
			name: "rejects stage-targeted automation with model override",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "automations", "self-improvement", "automation.md")
				raw, _ := os.ReadFile(p)
				s := strings.Replace(string(raw), "stage: measure", "stage: measure\nmodel: claude-opus-4-6", 1)
				_ = os.WriteFile(p, []byte(s), 0o600)
			},
			wantErr: "schema validation failed",
		},
		{
			name: "rejects prompt.file path escape",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "factory.yaml")
				raw, _ := os.ReadFile(p)
				s := strings.Replace(string(raw), "file: stages/triage.md", "file: ../AGENTS.md", 1)
				_ = os.WriteFile(p, []byte(s), 0o600)
			},
			wantErr: "escapes base directory",
		},
		{
			name: "rejects prompt.file path escape via YAML alias",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "factory.yaml")
				raw, _ := os.ReadFile(p)
				s := strings.Replace(string(raw),
					"      prompt:\n        file: stages/triage.md",
					"      prompt: &esc\n        file: ../AGENTS.md", 1)
				s = strings.Replace(s,
					"      prompt:\n        file: stages/spec.md",
					"      prompt: *esc", 1)
				_ = os.WriteFile(p, []byte(s), 0o600)
			},
			wantErr: "escapes base directory",
		},
		{
			name: "rejects empty stage prompt file body",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "stages", "measure.md")
				_ = os.WriteFile(p, []byte("   \n\t\n"), 0o600)
			},
			wantErr: "must not be empty",
		},
		{
			name: "rejects symlink inside .factory",
			mutate: func(_ *testing.T, root string) {
				_ = os.Symlink(filepath.Join(root, "docs", "runtime", "dev-t3code-sync.md"), filepath.Join(root, ".factory", "stages", "evil-link.md"))
			},
			wantErr: "symlinks are forbidden",
		},
		{
			name: "rejects symlinked runbook pointing outside repo",
			mutate: func(t *testing.T, root string) {
				outside := filepath.Join(t.TempDir(), "outside.md")
				_ = os.WriteFile(outside, []byte("# outside\n"), 0o600)
				target := filepath.Join(root, "docs", "runtime", "dev-t3code-sync.md")
				_ = os.Remove(target)
				_ = os.Symlink(outside, target)
			},
			wantErr: "symlinks are forbidden",
		},
		{
			name: "rejects deleted opengent extension contract schema",
			mutate: func(_ *testing.T, root string) {
				_ = os.Remove(filepath.Join(root, ".factory", "contracts", "opengent.schema.json"))
			},
			wantErr: "missing required file .factory/contracts/opengent.schema.json",
		},
		{
			name: "rejects emptied ledger-event contract schema",
			mutate: func(_ *testing.T, root string) {
				_ = os.WriteFile(filepath.Join(root, ".factory", "contracts", "ledger-event.schema.json"), []byte("  "), 0o600)
			},
			wantErr: "must not be empty",
		},
		{
			name: "rejects deleted stage-result contract schema",
			mutate: func(_ *testing.T, root string) {
				_ = os.Remove(filepath.Join(root, ".factory", "contracts", "stage-result.schema.json"))
			},
			wantErr: "missing required file .factory/contracts/stage-result.schema.json",
		},
		{
			name: "rejects scorer without failing label",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "scorers", "efficiency", "scorer.md")
				raw, _ := os.ReadFile(p)
				s := strings.Replace(string(raw), "passingScore: 0.5", "passingScore: 0.1", 1)
				_ = os.WriteFile(p, []byte(s), 0o600)
			},
			wantErr: "at least one score >= passingScore",
		},
		{
			name: "rejects renamed or missing runbook path",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "factory.yaml")
				raw, _ := os.ReadFile(p)
				s := strings.Replace(string(raw), "docs/runtime/dev-t3code-sync.md", "docs/runtime/ops-t3code-sync.md", 1)
				_ = os.WriteFile(p, []byte(s), 0o600)
			},
			wantErr: "ops-t3code-sync.md",
		},
		{
			name: "rejects blueprint that cannot reach end",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "factory.yaml")
				raw, _ := os.ReadFile(p)
				s := strings.Replace(string(raw), "to: end", "to: triage", 1)
				_ = os.WriteFile(p, []byte(s), 0o600)
			},
			wantErr: "cannot reach 'end'",
		},
		{
			name: "rejects trapped self-loop stage even when another path reaches end",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "factory.yaml")
				raw, _ := os.ReadFile(p)
				s := strings.Replace(string(raw),
					"    implement:\n      displayName: Implement & Verify\n      description: Execute minimal, well-tested changes using fast inner-loop verification followed by targeted full gates.\n      worker: builder\n      inputs: Work order, target repository and base revision, acceptance matrix, and any prior review findings.\n      outputs: Base revision, diff/commit fingerprint, structured per-check verification statuses (PASS/FAIL/BLOCKED/NOT_RUN/SKIPPED), and remaining risks.\n      prompt:\n        file: stages/implement.md\n      to:\n        - stage: review\n          when: Changes are ready and required verification checks have recorded results.\n        - stage: handoff\n          when: No changes are needed or execution is blocked on an external dependency/missing authorization.",
					"    implement:\n      displayName: Implement & Verify\n      description: Trapped loop.\n      worker: builder\n      prompt:\n        file: stages/implement.md\n      to: implement",
					1)
				_ = os.WriteFile(p, []byte(s), 0o600)
			},
			wantErr: "stage \"implement\" cannot reach 'end'",
		},
		{
			name: "rejects requiredRepos with wrong codeForge",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "workers", "builder", "worker.md")
				raw, _ := os.ReadFile(p)
				s := strings.Replace(string(raw), "workerRole: implement", "workerRole: implement\nrequiredRepos:\n  - owner: opengent7\n    name: opengent\n    codeForge: gitlab", 1)
				_ = os.WriteFile(p, []byte(s), 0o600)
			},
			wantErr: "disabled codeForge \"gitlab\"",
		},
		{
			name: "rejects webhook with credential deliveryIdHeader",
			mutate: func(_ *testing.T, root string) {
				dir := filepath.Join(root, ".factory", "webhooks")
				_ = os.MkdirAll(dir, 0o750)
				_ = os.WriteFile(filepath.Join(dir, "bad.yaml"), []byte("secretName: webhook_secret\ndeliveryIdHeader: Authorization\n"), 0o600)
			},
			wantErr: "must not reference a credential/auth header",
		},
		{
			name: "rejects invalid benchmark suite",
			mutate: func(_ *testing.T, root string) {
				dir := filepath.Join(root, ".factory", "benchmarks", "smoke")
				_ = os.MkdirAll(dir, 0o750)
				_ = os.WriteFile(filepath.Join(dir, "suite.yaml"), []byte("name: Smoke\nworker: nonexistent\n"), 0o600)
			},
			wantErr: "targets unknown worker \"nonexistent\"",
		},
		{
			name: "rejects invalid cron DOW=8",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "automations", "self-improvement", "automation.md")
				raw, _ := os.ReadFile(p)
				s := strings.Replace(string(raw), `cron: "30 20 * * *"`, `cron: "30 20 * * 8"`, 1)
				_ = os.WriteFile(p, []byte(s), 0o600)
			},
			wantErr: "day-of-week field",
		},
		{
			name: "rejects multiple schedule triggers sharing one scheduledTaskId",
			mutate: func(_ *testing.T, root string) {
				p := filepath.Join(root, ".factory", "automations", "self-improvement", "automation.md")
				raw, _ := os.ReadFile(p)
				s := strings.Replace(string(raw),
					`      cron: "30 20 * * *"`,
					"      cron: \"30 20 * * *\"\n  - provider: schedule\n    event: cron_fired\n    schedule:\n      name: second\n      cron: \"0 10 * * *\"",
					1)
				_ = os.WriteFile(p, []byte(s), 0o600)
			},
			wantErr: "has 2 schedule triggers but only one x-opengent.scheduledTaskId",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := copyFactoryFixture(t)
			tc.mutate(t, root)
			_, err := LoadAndValidateFactory(root)
			if err == nil {
				t.Fatalf("expected validation error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got:\n%v", tc.wantErr, err)
			}
		})
	}
}

func TestV1MigrationWatermarkDryRunParityAndFrozenIdentity(t *testing.T) {
	t.Parallel()
	root := copyFactoryFixture(t)
	loaded, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatalf("load fixture: %v", err)
	}

	// 1. Fresh machine with no V1 file returns clean no_v1_ledger status.
	freshDir := filepath.Join(t.TempDir(), "fresh-ledger")
	freshRes, err := MigrateV1Ledger(loaded, freshDir, "proj-1", false)
	if err != nil {
		t.Fatalf("fresh machine migrate should succeed cleanly, got: %v", err)
	}
	if freshRes.Status != "no_v1_ledger" || freshRes.SourceRecords != 0 {
		t.Fatalf("expected no_v1_ledger, got %+v", freshRes)
	}

	// 2. Dry-run parity: invalid V1 record (missing threadId or credential URL) must fail in BOTH dry-run and real run.
	badDir := filepath.Join(t.TempDir(), "bad-v1")
	_ = os.MkdirAll(badDir, 0o700)
	badV1 := `{"timestamp":"2026-12-11T16:33:00Z","threadId":"","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"c1"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass"},"resolved":true,"prUrl":"https://user:secretpass@github.com/opengent7/opengent/pull/1"}` + "\n"
	_ = os.WriteFile(filepath.Join(badDir, v1ScoresName), []byte(badV1), 0o600)
	if _, err := MigrateV1Ledger(loaded, badDir, "proj-1", true); err == nil {
		t.Fatalf("dry-run must reject missing threadId and credential URL")
	}

	// 3. Valid V1 records covering PR ref, commit ref, resolved-without-URL, and bare vs prefixed threadIds.
	ledgerDir := filepath.Join(t.TempDir(), "v1-ledger")
	_ = os.MkdirAll(ledgerDir, 0o700)
	v1Lines := strings.Join([]string{
		`{"timestamp":"2026-12-11T16:33:00Z","threadId":"51474d05-1a48-4e05-be81-759b48dfb793","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"win_pkg"},"testQuality":{"label":"insufficient_evidence","score":0.5,"category":"exempt_non_code"},"resolved":true,"prUrl":"https://github.com/opengent7/opengent/pull/534"}`,
		`{"timestamp":"2026-12-11T16:33:00Z","threadId":"8f1abaf0-69bd-4dde-8b4c-878a9d6bb547","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"win_pkg"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass"},"resolved":true,"prUrl":"https://github.com/opengent7/opengent/pull/534"}`,
		`{"timestamp":"2026-12-11T16:33:00Z","threadId":"cddce2b8-4285-4dd0-bcb5-872017c1ad7b","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"win_pkg"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass"},"resolved":true,"prUrl":"https://github.com/opengent7/opengent/pull/534"}`,
		`{"timestamp":"2026-12-11T20:30:00Z","threadId":"thread:project:proj-1:66e6c43e-7616-4d67-9d1e-4f8d6f6a2f0f","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"cors_gap"},"testQuality":{"label":"missing_or_partial_coverage","score":0.2,"category":"cors_gap"},"resolved":true,"prUrl":"https://github.com/opengent7/opengent/commit/d8f62ef3"}`,
		`{"timestamp":"2026-12-11T16:33:00Z","threadId":"no-ref-thread-1","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"legacy_fixed"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass"},"resolved":true,"prUrl":""}`,
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(ledgerDir, v1ScoresName), []byte(v1Lines), 0o600)
	_ = os.WriteFile(filepath.Join(ledgerDir, v1StateName), []byte(`{"projectId":"proj-1"}`), 0o600)

	dry, err := MigrateV1Ledger(loaded, ledgerDir, "", true)
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if dry.SourceRecords != 5 || dry.AppendedEvents != 0 {
		t.Fatalf("unexpected dry-run result: %+v", dry)
	}
	if dry.State.Findings["legacy_fixed"].UnresolvedCount != 0 {
		t.Fatalf("resolved=true without prUrl must be covered as legacy, got %+v", dry.State.Findings["legacy_fixed"])
	}
	if dry.State.Findings["cors_gap"].ActiveRefType != "commit" || dry.State.Findings["win_pkg"].ActiveRefType != "pr" {
		t.Fatalf("refType mismatch: cors=%+v win=%+v", dry.State.Findings["cors_gap"], dry.State.Findings["win_pkg"])
	}

	res1, err := MigrateV1Ledger(loaded, ledgerDir, "", false)
	if err != nil {
		t.Fatalf("migrate-v1 failed: %v", err)
	}
	if res1.AppendedEvents != 8 || res1.BackupPath == "" {
		t.Fatalf("expected 8 events (5 tasks + 3 findings) and backup, got %+v", res1)
	}

	// Mutate scorer.md rubric digest and re-run migration: must be 100% idempotent (0 new events, no reopen)!
	effPath := filepath.Join(root, ".factory", "scorers", "efficiency", "scorer.md")
	effRaw, _ := os.ReadFile(effPath)
	_ = os.WriteFile(effPath, append(effRaw, []byte("\n<!-- rubric edit -->\n")...), 0o600)
	loadedUpdated, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatalf("reload updated factory: %v", err)
	}
	res2, err := MigrateV1Ledger(loadedUpdated, ledgerDir, "", false)
	if err != nil {
		t.Fatalf("second migrate after rubric change failed: %v", err)
	}
	if res2.AppendedEvents != 0 {
		t.Fatalf("re-migration after rubric change must append 0 events, got %d", res2.AppendedEvents)
	}
	if res2.State.Findings["win_pkg"].Status != "pr_open" || res2.State.Gate.Triggered {
		t.Fatalf("re-migration must keep win_pkg in pr_open without triggering: %+v", res2.State.Findings["win_pkg"])
	}

	// P1-01: SelectCandidates AND RecordJudgeScores must block re-scoring the 3 already-resolved V1 runs!
	candThreads := []T3ThreadSummary{
		{ThreadID: "thread:project:proj-1:51474d05-1a48-4e05-be81-759b48dfb793", ProjectID: "proj-1", Status: "completed", LatestRunID: "run:old:1", UpdatedAt: "2026-12-11T12:00:00.123Z"},
		{ThreadID: "8f1abaf0-69bd-4dde-8b4c-878a9d6bb547", ProjectID: "proj-1", Status: "completed", LatestRunID: "run:old:2", UpdatedAt: "2026-12-11T16:33:00Z"},
		{ThreadID: "66e6c43e-7616-4d67-9d1e-4f8d6f6a2f0f", ProjectID: "proj-1", Status: "completed", LatestRunID: "run:new:9", UpdatedAt: "2026-12-12T08:00:00.456Z"},
	}
	candRes, err := SelectCandidates(loadedUpdated, res2.State, T3ThreadListInput{
		ProjectID: "proj-1",
		Threads:   &candThreads,
	}, "", "")
	if err != nil {
		t.Fatalf("SelectCandidates failed: %v", err)
	}
	if candRes.SelectedCount != 1 || candRes.Selected[0].RootThreadID != "66e6c43e-7616-4d67-9d1e-4f8d6f6a2f0f" {
		t.Fatalf("expected only genuinely newer run after V1 cutoff to be selected, got %+v", candRes)
	}
	if _, err := SelectCandidates(loadedUpdated, res2.State, T3ThreadListInput{}, "", ""); err == nil {
		t.Fatalf("SelectCandidates must reject JSON missing 'threads' array")
	}

	// P1-01: Direct RecordJudgeScores on historical V1 thread with old finishedAt must be rejected EVEN WITH --supersede!
	for _, sup := range []bool{false, true} {
		if _, _, err := RecordJudgeScores(loadedUpdated, ledgerDir, JudgeInput{
			ProjectID:      "proj-1",
			RootThreadID:   "thread:project:proj-1:51474d05-1a48-4e05-be81-759b48dfb793",
			RunID:          "run:old:1",
			TaskFinishedAt: "2026-12-11T12:00:00Z",
			Status:         "completed",
			Supersede:      sup,
			Judgments: map[string]JudgeScoreItem{
				"efficiency":   {Label: "mostly_inefficient", Category: "win_pkg"},
				"test-quality": {Label: "well_tested", Category: "pass"},
			},
		}, "rev1", "antigravity", "gemini-4-neon"); err == nil {
			t.Fatalf("expected RecordJudgeScores (supersede=%v) to reject historical V1 run <= legacy cutoff", sup)
		}
	}

	// P1-04: Bumping scorer version to 2 and re-migrating must succeed with 0 conflicts and 0 new events!
	effRaw2, _ := os.ReadFile(effPath)
	_ = os.WriteFile(effPath, []byte(strings.Replace(string(effRaw2), "version: 1", "version: 2", 1)), 0o600)
	loadedV2Scorer, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatalf("reload v2 scorer: %v", err)
	}
	res3, err := MigrateV1Ledger(loadedV2Scorer, ledgerDir, "", false)
	if err != nil || res3.AppendedEvents != 0 {
		t.Fatalf("re-migration after scorer version bump must append 0 events without conflict: err=%v res=%+v", err, res3)
	}

	// P1-03: V1 PR migrated as pr_open can cleanly close without merge via pr_closed, reopening win_pkg!
	_, stAfterClose, err := RecordFindingTransition(loadedV2Scorer, ledgerDir, FindingInput{
		ProjectID:  "proj-1",
		RecordedAt: "2026-12-12T01:00:00Z",
		Event:      "pr_closed",
		Finding: LedgerFinding{
			Categories: []string{"win_pkg"},
			RefType:    "pr",
			RefURL:     "https://github.com/opengent7/opengent/pull/534",
		},
	})
	if err != nil {
		t.Fatalf("pr_closed on migrated V1 pr_open failed: %v", err)
	}
	if stAfterClose.Findings["win_pkg"].Status != "reopened" || stAfterClose.Findings["win_pkg"].UnresolvedCount != 3 {
		t.Fatalf("closing migrated V1 PR must reopen 3 tasks, got %+v", stAfterClose.Findings["win_pkg"])
	}
}

func TestLedgerRescoreSupersedeConflictAndStateMachine(t *testing.T) {
	t.Parallel()
	root := copyFactoryFixture(t)
	loaded, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatalf("load fixture: %v", err)
	}
	ledgerDir := filepath.Join(t.TempDir(), "ledger")

	record := func(threadID, runID, ts, effLabel, effCat string, supersede bool) (*LedgerEvent, *LedgerStateV2, error) {
		return RecordJudgeScores(loaded, ledgerDir, JudgeInput{
			ProjectID:    "proj-1",
			RecordedAt:   ts,
			RootThreadID: threadID,
			RunID:        runID,
			Status:       "completed",
			Supersede:    supersede,
			Judgments: map[string]JudgeScoreItem{
				"efficiency":   {Label: effLabel, Category: effCat, Summary: "ok"},
				"test-quality": {Label: "well_tested", Category: "pass", Summary: "ok"},
			},
		}, "rev1", "antigravity", "gemini-4-neon")
	}

	// 1. Score 3 tasks failing cause_a -> gate triggers.
	_, _, err = record("t1", "r1", "2026-12-12T01:00:00Z", "mostly_inefficient", "cause_a", false)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = record("t2", "r1", "2026-12-12T02:00:00Z", "mostly_inefficient", "cause_a", false)
	if err != nil {
		t.Fatal(err)
	}
	ev3, st, err := record("t3", "r1", "2026-12-12T03:00:00Z", "mostly_inefficient", "cause_a", false)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Gate.Triggered || st.Gate.UnresolvedUniqueTasks != 3 {
		t.Fatalf("expected gate triggered with 3 unresolved, got %+v", st.Gate)
	}

	// 2. P1-02: Conflicting re-submission without supersede MUST error (never return unsaved passed event!).
	if _, _, err := record("t3", "r1", "2026-12-12T03:05:00Z", "highly_efficient", "pass", false); err == nil {
		t.Fatalf("expected conflicting score for same task+rubric without supersede to fail")
	}
	// Exact idempotent replay returns the stored event cleanly.
	ev3Replay, _, err := record("t3", "r1", "2026-12-12T03:06:00Z", "mostly_inefficient", "cause_a", false)
	if err != nil || ev3Replay.EventID != ev3.EventID {
		t.Fatalf("idempotent replay failed: err=%v id=%q want=%q", err, ev3Replay.EventID, ev3.EventID)
	}

	// P1-02: Partial scorer subset {efficiency} without --supersede must ALSO be rejected!
	if _, _, err := RecordJudgeScores(loaded, ledgerDir, JudgeInput{
		ProjectID:    "proj-1",
		RecordedAt:   "2026-12-12T03:07:00Z",
		RootThreadID: "t3",
		RunID:        "r1",
		Status:       "completed",
		Judgments: map[string]JudgeScoreItem{
			"efficiency": {Label: "highly_efficient", Category: "pass", Summary: "partial override attempt"},
		},
	}, "rev1", "antigravity", "gemini-4-neon"); err == nil {
		t.Fatalf("partial scorer subset conflict without --supersede must be rejected")
	}
	// P1-01: --supersede on a brand-new never-scored task must be rejected!
	if _, _, err := record("brand-new-never-scored", "r1", "2026-12-12T03:08:00Z", "highly_efficient", "pass", true); err == nil {
		t.Fatalf("--supersede without prior task_scored event must be rejected")
	}

	// 3. P1-02: Superseding all 3 failed tasks to passing clears allFailedTasks and stops gate!
	for _, tid := range []string{"t1", "t2", "t3"} {
		_, st, err = record(tid, "r1", "2026-12-12T04:00:00Z", "highly_efficient", "pass", true)
		if err != nil {
			t.Fatalf("supersede %s: %v", tid, err)
		}
	}
	if st.Gate.Triggered || st.Gate.UnresolvedUniqueTasks != 0 || st.Metrics["efficiency"].RawPassed != 3 {
		t.Fatalf("after superseding all 3 tasks to passing, gate must clear: gate=%+v metrics=%+v", st.Gate, st.Metrics["efficiency"])
	}

	// 4. P1-03: Finding lifecycle transition guards & per-ref coverage isolation.
	for i, tid := range []string{"f1", "f2", "f3"} {
		_, _, err = record(tid, "r1", "2026-12-12T05:0"+string(rune('0'+i))+":00Z", "mostly_inefficient", "cause_b", false)
		if err != nil {
			t.Fatal(err)
		}
	}
	// Direct verification_completed without pr_merged must be rejected.
	if _, _, err := RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID: "proj-1",
		Event:     "verification_completed",
		Finding:   LedgerFinding{Categories: []string{"cause_b"}},
	}); err == nil {
		t.Fatalf("verification_completed from observed must be rejected")
	}
	// pr_opened without valid PR URL must be rejected.
	if _, _, err := RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID: "proj-1",
		Event:     "pr_opened",
		Finding:   LedgerFinding{Categories: []string{"cause_b"}, RefType: "pr", RefURL: ""},
	}); err == nil {
		t.Fatalf("pr_opened with empty URL must be rejected")
	}
	// Open and merge PR #10 covering f1, f2, f3.
	_, _, err = RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID:  "proj-1",
		RecordedAt: "2026-12-12T06:00:00Z",
		Event:      "pr_opened",
		Finding: LedgerFinding{
			Categories: []string{"cause_b"},
			TaskKeys:   []string{"proj-1|f1|r1", "proj-1|f2|r1", "proj-1|f3|r1"},
			RefType:    "pr",
			RefURL:     "https://github.com/opengent7/opengent/pull/10",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, st, err = RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID:  "proj-1",
		RecordedAt: "2026-12-12T07:00:00Z",
		Event:      "pr_merged",
		Finding: LedgerFinding{
			Categories: []string{"cause_b"},
			TaskKeys:   []string{"proj-1|f1|r1", "proj-1|f2|r1", "proj-1|f3|r1"},
			RefType:    "pr",
			RefURL:     "https://github.com/opengent7/opengent/pull/10",
		},
	})
	if err != nil || st.Findings["cause_b"].Status != "monitoring" || st.Findings["cause_b"].UnresolvedCount != 0 {
		t.Fatalf("expected monitoring with 0 unresolved, err=%v finding=%+v", err, st.Findings["cause_b"])
	}

	// Post-merge recurrence f4 reopens cause_b!
	_, st, err = record("f4", "r1", "2026-12-12T08:00:00Z", "mostly_inefficient", "cause_b", false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Findings["cause_b"].Status != "reopened" || st.Findings["cause_b"].UnresolvedCount != 1 {
		t.Fatalf("post-merge recurrence must reopen with 1 unresolved, got %+v", st.Findings["cause_b"])
	}

	// Open PR #11 covering f4; closing unrelated PR #99 must fail; closing PR #11 must ONLY un-cover f4 (keeping f1..f3 covered by PR #10)!
	_, _, err = RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID:  "proj-1",
		RecordedAt: "2026-12-12T09:00:00Z",
		Event:      "pr_opened",
		Finding: LedgerFinding{
			Categories: []string{"cause_b"},
			TaskKeys:   []string{"proj-1|f4|r1"},
			RefType:    "pr",
			RefURL:     "https://github.com/opengent7/opengent/pull/11",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID:  "proj-1",
		RecordedAt: "2026-12-12T09:30:00Z",
		Event:      "pr_closed",
		Finding: LedgerFinding{
			Categories: []string{"cause_b"},
			RefType:    "pr",
			RefURL:     "https://github.com/opengent7/opengent/pull/99",
		},
	}); err == nil {
		t.Fatalf("pr_closed for unrelated PR #99 must be rejected")
	}
	_, st, err = RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID:  "proj-1",
		RecordedAt: "2026-12-12T10:00:00Z",
		Event:      "pr_closed",
		Finding: LedgerFinding{
			Categories: []string{"cause_b"},
			RefType:    "pr",
			RefURL:     "https://github.com/opengent7/opengent/pull/11",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if st.Findings["cause_b"].UnresolvedCount != 1 {
		t.Fatalf("closing PR #11 must preserve PR #10 coverage of f1..f3 leaving exactly 1 unresolved (f4), got %+v", st.Findings["cause_b"])
	}

	// 5. P1-03: Implicit pr_opened (no taskKeys) must NEVER swallow future post-merge failures,
	// and fractional-second timestamp 18:00:00.500Z after 18:00:00Z must properly reopen!
	_, _, err = record("c1", "r1", "2026-12-12T17:00:00Z", "mostly_inefficient", "cause_future", false)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID:  "proj-1",
		RecordedAt: "2026-12-12T17:30:00Z",
		Event:      "pr_opened",
		Finding: LedgerFinding{
			Categories: []string{"cause_future"},
			RefType:    "pr",
			RefURL:     "https://github.com/opengent7/opengent/pull/55",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID:  "proj-1",
		RecordedAt: "2026-12-12T18:00:00Z",
		Event:      "pr_merged",
		Finding: LedgerFinding{
			Categories: []string{"cause_future"},
			TaskKeys:   []string{"proj-1|c1|r1"},
			RefType:    "pr",
			RefURL:     "https://github.com/opengent7/opengent/pull/55",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, st, err = record("c2", "r1", "2026-12-12T18:00:00.500Z", "mostly_inefficient", "cause_future", false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Findings["cause_future"].Status != "reopened" || st.Findings["cause_future"].UnresolvedCount != 1 {
		t.Fatalf("18:00:00.500Z failure after 18:00:00Z merge must reopen with 1 unresolved, got %+v", st.Findings["cause_future"])
	}
	_, _, err = record("c3", "r1", "2026-12-12T18:05:00Z", "mostly_inefficient", "cause_future", false)
	if err != nil {
		t.Fatal(err)
	}
	_, st, err = record("c4", "r1", "2026-12-12T18:10:00Z", "mostly_inefficient", "cause_future", false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Findings["cause_future"].UnresolvedCount != 3 || !st.Gate.Triggered {
		t.Fatalf("implicit pr_opened must not swallow 3 post-merge failures: finding=%+v gate=%+v", st.Findings["cause_future"], st.Gate)
	}
	// Non-existent taskKey and unrelated refUrl on finding_reopened must be rejected!
	if _, _, err := RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID:  "proj-1",
		RecordedAt: "2026-12-12T18:15:00Z",
		Event:      "pr_opened",
		Finding: LedgerFinding{
			Categories: []string{"cause_future"},
			TaskKeys:   []string{"proj-1|does-not-exist|r1"},
			RefType:    "pr",
			RefURL:     "https://github.com/opengent7/opengent/pull/56",
		},
	}); err == nil {
		t.Fatalf("pr_opened with non-existent taskKey must be rejected")
	}
}

func TestLedgerTailCorruptionSymlinkAndSecretGuards(t *testing.T) {
	t.Parallel()
	root := copyFactoryFixture(t)
	loaded, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatalf("load fixture: %v", err)
	}

	// 1. P1-05: Unterminated tail line refuses append instead of silently swallowing new events.
	corruptDir := filepath.Join(t.TempDir(), "corrupt-tail")
	_ = os.MkdirAll(corruptDir, 0o700)
	_ = os.WriteFile(filepath.Join(corruptDir, eventsV2Name), []byte(`{"schemaVersion":2,"event":"partial`), 0o600)
	if _, _, err := RecordJudgeScores(loaded, corruptDir, JudgeInput{
		ProjectID:    "proj-1",
		RootThreadID: "th-1",
		RunID:        "run-1",
		Status:       "completed",
		Judgments: map[string]JudgeScoreItem{
			"efficiency": {Label: "highly_efficient", Category: "pass"},
		},
	}, "rev", "antigravity", "gemini-4-neon"); err == nil || !strings.Contains(err.Error(), "unterminated last line") {
		t.Fatalf("expected unterminated last line error, got: %v", err)
	}

	// 2. P1-05: `{}` and `null` lines are counted as corruptLines, NOT valid events.
	badJSONDir := filepath.Join(t.TempDir(), "invalid-objs")
	_ = os.MkdirAll(badJSONDir, 0o700)
	_ = os.WriteFile(filepath.Join(badJSONDir, eventsV2Name), []byte("{}\nnull\n"), 0o600)
	evs, corrupt, err := readLedgerEvents(badJSONDir, loaded)
	if err != nil || len(evs) != 0 || corrupt != 2 {
		t.Fatalf("expected 0 valid events and 2 corrupt lines for {}/null, got evs=%d corrupt=%d err=%v", len(evs), corrupt, err)
	}

	// 3. P1-06: Symlink events-v2.jsonl pointing outside ledgerDir must be rejected.
	symDir := filepath.Join(t.TempDir(), "sym-ledger")
	_ = os.MkdirAll(symDir, 0o700)
	outside := filepath.Join(t.TempDir(), "outside-events.jsonl")
	_ = os.WriteFile(outside, nil, 0o600)
	_ = os.Symlink(outside, filepath.Join(symDir, eventsV2Name))
	if _, _, err := RecordJudgeScores(loaded, symDir, JudgeInput{
		ProjectID:    "proj-1",
		RootThreadID: "th-1",
		RunID:        "run-1",
		Status:       "completed",
		Judgments: map[string]JudgeScoreItem{
			"efficiency": {Label: "highly_efficient", Category: "pass"},
		},
	}, "rev", "antigravity", "gemini-4-neon"); err == nil {
		t.Fatalf("expected symlinked events-v2.jsonl to be rejected")
	}

	// 4. P1-06: Pre-existing 0644 lock file is tightened to 0600 on lock acquire.
	lockDir := filepath.Join(t.TempDir(), "lock-perm")
	_ = os.MkdirAll(lockDir, 0o700)
	_ = os.WriteFile(filepath.Join(lockDir, lockFileName), nil, 0o644) //nolint:gosec // intentional loose mode fixture
	if err := withLedgerLock(lockDir, func(_ *os.Root) error { return nil }); err != nil {
		t.Fatalf("withLedgerLock: %v", err)
	}
	if info, err := os.Stat(filepath.Join(lockDir, lockFileName)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected lock file tightened to 0600, got %o (err=%v)", info.Mode().Perm(), err)
	}

	// 5. P1-06: Secret detector catches short Bearer/Basic, quoted JSON password, query param, fine-grained PAT, PKCS#8, JWT; allows safe redacted text & normal refs.
	mustReject := []string{
		"Authorization header had Bearer abc",
		"Basic dXNlcjpw",
		`{"password": "abc"}`,
		`{"api_key": "supersecretvalue123"}`,
		"leaked github_pat_11ABCDEFGH0123456789_abcdefghijklmnop",
		"https://example.com/api?token=xyz",
		"-----BEGIN PRIVATE KEY-----",
		"-----BEGIN ENCRYPTED PRIVATE KEY-----",
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
	}
	for _, sample := range mustReject {
		if err := checkNoSecrets(sample); err == nil {
			t.Errorf("checkNoSecrets must reject %q", sample)
		}
	}
	mustAllow := []string{
		"secret: REDACTED",
		"secret: <REDACTED>",
		"token: <REDACTED>",
		"password: ***",
		"Commit 462ab1070978989cb6e55a540876359e40b1c986 merged at https://github.com/opengent7/opengent/pull/534",
		"Plain summary with base64-like hash sha256:4f0fde0334eb68c2124488d53f4a50b559511e36454c444a1f360849697fe93f",
	}
	for _, sample := range mustAllow {
		if err := checkNoSecrets(sample); err != nil {
			t.Errorf("checkNoSecrets falsely rejected %q: %v", sample, err)
		}
	}

	// 6. P1-06 end-to-end: writing "secret: <REDACTED>" in Summary must succeed without HTML-escape false positive,
	// and error on credentialed invalid PR URL must NOT echo the credential!
	okDir := filepath.Join(t.TempDir(), "redacted-ok")
	if _, _, err := RecordJudgeScores(loaded, okDir, JudgeInput{
		ProjectID:    "proj-1",
		RootThreadID: "th-ok",
		RunID:        "r1",
		Status:       "completed",
		Judgments: map[string]JudgeScoreItem{
			"efficiency": {Label: "highly_efficient", Category: "pass", Summary: "Verified logs only contained secret: <REDACTED>"},
		},
	}, "rev", "antigravity", "gemini-4-neon"); err != nil {
		t.Fatalf("end-to-end RecordJudgeScores falsely rejected <REDACTED>: %v", err)
	}
	if _, _, err := RecordFindingTransition(loaded, okDir, FindingInput{
		ProjectID: "proj-1",
		Event:     "pr_opened",
		Finding: LedgerFinding{
			Categories: []string{"cat1"},
			RefType:    "pr",
			RefURL:     "https://user:mytopsecret999@github.com/opengent7/opengent/pull/1",
		},
	}); err == nil || strings.Contains(err.Error(), "mytopsecret999") {
		t.Fatalf("credentialed URL must fail WITHOUT echoing password, got: %v", err)
	}

	// 7. P1-05: Raw JSON line missing required `passed` field must be counted as corrupt (NOT zero-filled false!),
	// and oversized `kind` must be rejected on write!
	missingFieldDir := filepath.Join(t.TempDir(), "missing-passed")
	_ = os.MkdirAll(missingFieldDir, 0o700)
	badScoreLine := `{"schemaVersion":2,"event":"task_scored","eventId":"evt_111111111111111111111111","recordedAt":"2026-12-12T00:00:00Z","projectId":"proj-1","source":"live","task":{"rootThreadId":"th1","runId":"r1","status":"completed"},"scores":{"efficiency":{"version":1,"rubricDigest":"sha256:12345678","label":"highly_efficient","score":1,"passingScore":0.5,"applicable":true,"category":"pass"}},"evidenceComplete":true}` + "\n"
	_ = os.WriteFile(filepath.Join(missingFieldDir, eventsV2Name), []byte(badScoreLine), 0o600)
	evs2, corrupt2, err := readLedgerEvents(missingFieldDir, loaded)
	if err != nil || len(evs2) != 0 || corrupt2 != 1 {
		t.Fatalf("line missing required 'passed' field must be counted corrupt, got evs=%d corrupt=%d err=%v", len(evs2), corrupt2, err)
	}
	if _, _, err := RecordJudgeScores(loaded, okDir, JudgeInput{
		ProjectID:    "proj-1",
		RootThreadID: "th-huge",
		RunID:        "r1",
		Kind:         strings.Repeat("x", 1000),
		Status:       "completed",
		Judgments:    map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
	}, "rev", "antigravity", "gemini-4-neon"); err == nil {
		t.Fatalf("oversized task.kind must be rejected")
	}
}

func TestLedgerGateModeEmptyCycleProjectIsolationAndZeroApplicableNA(t *testing.T) {
	t.Parallel()
	root := copyFactoryFixture(t)
	loaded, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatalf("load fixture: %v", err)
	}

	// 1. Cross-project isolation (P2-03): 2 failures in proj-a + 1 in proj-b must NOT combine into >=3!
	ledgerDir := filepath.Join(t.TempDir(), "multi-proj")
	for _, item := range []struct{ proj, th string }{{"proj-a", "a1"}, {"proj-a", "a2"}, {"proj-b", "b1"}} {
		_, _, err = RecordJudgeScores(loaded, ledgerDir, JudgeInput{
			ProjectID:    item.proj,
			RootThreadID: item.th,
			RunID:        "r1",
			Status:       "completed",
			Judgments: map[string]JudgeScoreItem{
				"efficiency":   {Label: "mostly_inefficient", Category: "shared_cat"},
				"test-quality": {Label: "well_tested", Category: "pass"},
			},
		}, "rev", "antigravity", "gemini-4-neon")
		if err != nil {
			t.Fatal(err)
		}
	}
	allEvs, corrupt, err := readLedgerEvents(ledgerDir, loaded)
	if err != nil {
		t.Fatal(err)
	}
	stMulti := ComputeLedgerState(loaded, allEvs, corrupt, "", nil)
	if stMulti.Gate.ThresholdMet || stMulti.Gate.Triggered {
		t.Fatalf("failures across different projects must not combine to trigger gate: %+v", stMulti.Gate)
	}

	// 2. P2-03: evidence_pending keyed by full task key (scoring run-2 must not clear pending run-1).
	evFalse := false
	_, _, err = RecordJudgeScores(loaded, ledgerDir, JudgeInput{
		ProjectID:        "proj-a",
		RootThreadID:     "th-ev",
		RunID:            "run-1",
		Status:           "completed",
		EvidenceComplete: &evFalse,
	}, "rev", "antigravity", "gemini-4-neon")
	if err != nil {
		t.Fatal(err)
	}
	_, stAfterRun2, err := RecordJudgeScores(loaded, ledgerDir, JudgeInput{
		ProjectID:    "proj-a",
		RootThreadID: "th-ev",
		RunID:        "run-2",
		Status:       "completed",
		Judgments:    map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
	}, "rev", "antigravity", "gemini-4-neon")
	if err != nil {
		t.Fatal(err)
	}
	if len(stAfterRun2.EvidencePending) != 1 || stAfterRun2.EvidencePending[0] != "proj-a|th-ev|run-1" {
		t.Fatalf("scoring run-2 must not clear evidence_pending on run-1, got %v", stAfterRun2.EvidencePending)
	}

	// 3. P1-08 & P1-05: Unset newTasks (nil), newTasks=0, report-only, AND corruptLines>0 MUST all block ProposalAllowed!
	_, _, err = RecordJudgeScores(loaded, ledgerDir, JudgeInput{
		ProjectID:    "proj-a",
		RootThreadID: "a3",
		RunID:        "r1",
		Status:       "completed",
		Judgments:    map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "shared_cat"}},
	}, "rev", "antigravity", "gemini-4-neon")
	if err != nil {
		t.Fatal(err)
	}
	allEvs, corrupt, _ = readLedgerEvents(ledgerDir, loaded)
	stNil := ComputeLedgerState(loaded, allEvs, corrupt, "proj-a", nil)
	if !stNil.Gate.ThresholdMet || stNil.Gate.ProposalAllowed || stNil.Gate.Triggered {
		t.Fatalf("omitted newTasksInCycle must default-close ProposalAllowed: %+v", stNil.Gate)
	}
	one := 1
	stCorrupt := ComputeLedgerState(loaded, allEvs, 1, "proj-a", &one)
	if stCorrupt.Gate.ProposalAllowed || stCorrupt.Gate.Triggered {
		t.Fatalf("corruptLines > 0 must block ProposalAllowed even with newTasks=1: %+v", stCorrupt.Gate)
	}
	zero := 0
	stZero := ComputeLedgerState(loaded, allEvs, corrupt, "proj-a", &zero)
	if !stZero.Gate.ThresholdMet || stZero.Gate.ProposalAllowed || stZero.Gate.Triggered {
		t.Fatalf("newTasks=0 must preserve ThresholdMet=true and block ProposalAllowed: %+v", stZero.Gate)
	}
	loadedReportOnly := *loaded
	extCopy := *loaded.Manifest.XOpengent
	extCopy.SelfImprovement.Mode = "report-only"
	loadedReportOnly.Manifest.XOpengent = &extCopy
	stRO := ComputeLedgerState(&loadedReportOnly, allEvs, corrupt, "proj-a", &one)
	if !stRO.Gate.ThresholdMet || stRO.Gate.ProposalAllowed || stRO.Gate.Triggered || stRO.Gate.BlockedReason == "" {
		t.Fatalf("mode=report-only must block ProposalAllowed: %+v", stRO.Gate)
	}

	// 4. P2-03: 40-task window ingested NEWEST-FIRST sorts chronologically by finishedAt (never inverted!),
	// and zero applicable samples in latest 20 renders N/A instead of 0.0% / -100.0pp!
	winDir := filepath.Join(t.TempDir(), "win-na")
	baseDay := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := 39; i >= 0; i-- {
		tq := "well_tested"
		eff := "mostly_inefficient"
		if i >= 20 {
			tq = "insufficient_evidence"
			eff = "highly_efficient"
		}
		taskTime := baseDay.Add(time.Duration(i) * time.Hour).Format(time.RFC3339)
		_, _, err = RecordJudgeScores(loaded, winDir, JudgeInput{
			ProjectID:      "proj-w",
			RecordedAt:     "2026-12-12T00:00:00Z",
			TaskFinishedAt: taskTime,
			RootThreadID:   "wt-" + string(rune('A'+i/26)) + string(rune('a'+i%26)),
			RunID:          "r1",
			Status:         "completed",
			Judgments: map[string]JudgeScoreItem{
				"efficiency":   {Label: eff, Category: "cat_" + string(rune('a'+i%26))},
				"test-quality": {Label: tq, Category: ""},
			},
		}, "rev", "antigravity", "gemini-4-neon")
		if err != nil {
			t.Fatal(err)
		}
	}
	winEvs, winCorrupt, _ := readLedgerEvents(winDir, loaded)
	winState := ComputeLedgerState(loaded, winEvs, winCorrupt, "proj-w", nil)
	if winState.Windows.InsufficientSamples || winState.Windows.Latest["test-quality"].HasApplicable {
		t.Fatalf("expected full 40-task window with HasApplicable=false in latest, got %+v", winState.Windows)
	}
	if winState.Windows.Latest["efficiency"].ApplicablePassRate != 1.0 || winState.Windows.Previous["efficiency"].ApplicablePassRate != 0.0 {
		t.Fatalf("newest-first ingestion must sort chronologically (prev=0%%, latest=100%%), got prev=%.2f latest=%.2f",
			winState.Windows.Previous["efficiency"].ApplicablePassRate, winState.Windows.Latest["efficiency"].ApplicablePassRate)
	}
	var md bytes.Buffer
	if err := renderMarkdownReport(&md, winState); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md.String(), "`test-quality` 100.0% -> N/A") {
		t.Fatalf("expected N/A trend for zero applicable samples, got:\n%s", md.String())
	}

	// 5. P2-03: ObservationPool must NOT duplicate categories already in EligibleCategories when volume gate triggers!
	volDir := filepath.Join(t.TempDir(), "vol-gate")
	for i := 0; i < 9; i++ {
		_, _, err = RecordJudgeScores(loaded, volDir, JudgeInput{
			ProjectID:    "proj-v",
			RootThreadID: "vt-" + string(rune('a'+i)),
			RunID:        "r1",
			Status:       "completed",
			Judgments:    map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "uniq_" + string(rune('a'+i))}},
		}, "rev", "antigravity", "gemini-4-neon")
		if err != nil {
			t.Fatal(err)
		}
	}
	_, stVol, err := RecordJudgeScores(loaded, volDir, JudgeInput{
		ProjectID:    "proj-v",
		RootThreadID: "vt-shared",
		RunID:        "r1",
		Status:       "completed",
		Judgments:    map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "uniq_a"}},
	}, "rev", "antigravity", "gemini-4-neon")
	if err != nil {
		t.Fatal(err)
	}
	if !stVol.Gate.Triggered || len(stVol.Gate.EligibleCategories) != 1 || stVol.Gate.EligibleCategories[0] != "uniq_a" {
		t.Fatalf("expected volume gate eligible=[uniq_a], got %+v", stVol.Gate)
	}
	for _, obs := range stVol.Gate.ObservationPool {
		if strings.HasPrefix(obs, "uniq_a ") {
			t.Fatalf("eligible category uniq_a must not also appear in observationPool: %v", stVol.Gate.ObservationPool)
		}
	}
}

func TestSchedulePlanStrictMatchingWeekdaysAndDynamicStage(t *testing.T) {
	t.Parallel()
	root := copyFactoryFixture(t)
	loaded, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatalf("load fixture: %v", err)
	}

	// 1. Missing 'tasks' field ({}) must error!
	if _, err := BuildSchedulePlan(loaded, &T3ScheduledTaskList{}, ""); err == nil {
		t.Fatalf("expected error when tasks array is missing")
	}

	planNoLive, err := BuildSchedulePlan(loaded, nil, "")
	if err != nil {
		t.Fatalf("BuildSchedulePlan: %v", err)
	}
	if len(planNoLive.Expected) != 2 {
		t.Fatalf("expected 2 schedule entries, got %d", len(planNoLive.Expected))
	}

	// 2. P1-11: Missing ID must report missing even if a task has the exact same title; title drift must report drift!
	liveTasks := []T3ScheduledTask{
		{
			ScheduledTaskID: "scheduled-task:wrong-id",
			Title:           planNoLive.Expected[0].DisplayName,
			Prompt:          planNoLive.Expected[0].ThinPrompt,
			Enabled:         true,
		},
		{
			ScheduledTaskID: planNoLive.Expected[1].ScheduledTaskID,
			Title:           "Renamed Title",
			Prompt:          planNoLive.Expected[1].ThinPrompt,
			Enabled:         true,
		},
	}
	liveTasks[0].Schedule.Type = "fixed_time"
	liveTasks[0].Schedule.TimeOfDay = planNoLive.Expected[0].LocalTimeOfDay
	liveTasks[1].Schedule.Type = "fixed_time"
	liveTasks[1].Schedule.TimeOfDay = planNoLive.Expected[1].LocalTimeOfDay
	liveTasks[1].Schedule.Weekdays = []int{0, 1, 2, 3, 4, 5, 6} // should normalize to daily (nil) without spurious weekday diff!

	planDiff, err := BuildSchedulePlan(loaded, &T3ScheduledTaskList{Tasks: &liveTasks}, "")
	if err != nil {
		t.Fatalf("BuildSchedulePlan diff: %v", err)
	}
	if planDiff.Diffs[0].Status != "missing" {
		t.Fatalf("wrong scheduledTaskId must report missing (never title fallback), got %+v", planDiff.Diffs[0])
	}
	if planDiff.Diffs[1].Status != "drift" || !strings.Contains(strings.Join(planDiff.Diffs[1].Differences, ";"), "title:") {
		t.Fatalf("renamed title must report title drift, got %+v", planDiff.Diffs[1])
	}
	if strings.Contains(strings.Join(planDiff.Diffs[1].Differences, ";"), "weekdays") {
		t.Fatalf("full 7-day weekdays must normalize to daily without drift, got %+v", planDiff.Diffs[1].Differences)
	}

	// 3. P1-11: Changing t3-sync target stage to measure must dynamically update generated thinPrompt!
	t3Path := filepath.Join(root, ".factory", "automations", "t3-sync", "automation.md")
	t3Raw, _ := os.ReadFile(t3Path)
	_ = os.WriteFile(t3Path, []byte(strings.Replace(string(t3Raw), "stage: sync", "stage: measure", 1)), 0o600)
	loadedChanged, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatalf("reload modified automation: %v", err)
	}
	planChanged, err := BuildSchedulePlan(loadedChanged, nil, "")
	if err != nil {
		t.Fatalf("schedule plan on changed stage: %v", err)
	}
	for _, exp := range planChanged.Expected {
		if exp.Automation == "t3-sync" {
			if strings.Contains(exp.ThinPrompt, "sync.md") || !strings.Contains(exp.ThinPrompt, "stages/measure.md") {
				t.Fatalf("thinPrompt must reflect stage: measure dynamically, got: %s", exp.ThinPrompt)
			}
		}
	}

	// 4. P2-02: Cross-day weekday range conversion (UTC 20:30 Mon-Fri -> Asia/Shanghai 04:30 Tue-Sat).
	shanghaiLoc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load Asia/Shanghai: %v", err)
	}
	localTime, localDays, err := utcCronToLocalFixedTime("30 20 * * 1-5", shanghaiLoc)
	if err != nil {
		t.Fatalf("utcCronToLocalFixedTime range: %v", err)
	}
	if localTime != "04:30" || !slices.Equal(localDays, []int{2, 3, 4, 5, 6}) {
		t.Fatalf("expected 04:30 [2 3 4 5 6], got %s %v", localTime, localDays)
	}
	if err := validateStandardCron("0 */6 * * 1-5"); err != nil {
		t.Fatalf("valid standard cron should pass validateStandardCron: %v", err)
	}
	if err := validateStandardCron("@daily"); err != nil {
		t.Fatalf("@daily should pass validateStandardCron: %v", err)
	}
}

func TestCLISubcommandsAndValidateResult(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)

	var out bytes.Buffer
	if err := run([]string{"check", "--repo", root, "--json"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("cli check failed: %v", err)
	}
	var chk map[string]any
	if err := json.Unmarshal(out.Bytes(), &chk); err != nil || chk["status"] != "ok" {
		t.Fatalf("unexpected check JSON: %s", out.String())
	}

	out.Reset()
	if err := run([]string{"plan", "--repo", root, "--entry", "measure"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("cli plan failed: %v", err)
	}
	if !strings.Contains(out.String(), `"entryStage": "measure"`) {
		t.Fatalf("unexpected plan output: %s", out.String())
	}

	// P2-04: validate-result enforces cross-field invariants (rejects empty checks, approved+blocker, measure newTasks=0 + proposalAllowed=true).
	out.Reset()
	validMeasure := `{"stage":"measure","factoryDigest":"sha256:abcdef12","newTasksScored":2,"gateTriggered":false,"proposalAllowed":false}`
	if err := run([]string{"validate-result", "--repo", root, "--input", "-"}, strings.NewReader(validMeasure), &out); err != nil {
		t.Fatalf("validate-result failed on valid measure result: %v", err)
	}
	for _, bad := range []string{
		`{"stage":"measure","newTasksScored":2}`,
		`{"stage":"measure","factoryDigest":"sha256:abcdef12","newTasksScored":0,"gateTriggered":true,"proposalAllowed":true}`,
		`{"stage":"implement","baseRevision":"1234567","diffFingerprint":"1234567","checks":[]}`,
		`{"stage":"review","reviewedRevision":"1234567","verdict":"approved","findings":[{"severity":"blocker","category":"sec","evidence":"x","requiredAction":"fix"}]}`,
	} {
		out.Reset()
		if err := run([]string{"validate-result", "--repo", root, "--input", "-"}, strings.NewReader(bad), &out); err == nil {
			t.Fatalf("validate-result must reject %s", bad)
		}
	}
	// P1-08: negative --new-tasks on CLI must return error!
	out.Reset()
	if err := run([]string{"report", "--repo", root, "--ledger-dir", t.TempDir(), "--new-tasks", "-2"}, strings.NewReader(""), &out); err == nil {
		t.Fatalf("report with --new-tasks -2 must return error")
	}
}

func TestRound3AdditionalEdgeCases(t *testing.T) {
	t.Parallel()

	// 1. Permissive contract schemas ({} or true) must be rejected by LoadAndValidateFactory.
	for _, tc := range []struct {
		file    string
		content string
	}{
		{"stage-result.schema.json", "{}"},
		{"ledger-event.schema.json", "true"},
	} {
		root := copyFactoryFixture(t)
		_ = os.WriteFile(filepath.Join(root, ".factory", "contracts", tc.file), []byte(tc.content), 0o600)
		if _, err := LoadAndValidateFactory(root); err == nil {
			t.Fatalf("expected permissive %s (%s) to be rejected", tc.file, tc.content)
		}
	}

	// 2. Webhook X-Gitlab-Token / X-Hub-Signature-256 (with valid schema!) and invalid benchmark configuration worker must fail.
	rootWh := copyFactoryFixture(t)
	_ = os.MkdirAll(filepath.Join(rootWh, ".factory", "webhooks"), 0o750)
	whPath := filepath.Join(rootWh, ".factory", "webhooks", "gl.yaml")
	_ = os.WriteFile(whPath, []byte("secretName: webhook_secret\ndeliveryIdHeader: X-Gitlab-Event-UUID\n"), 0o600)
	if _, err := LoadAndValidateFactory(rootWh); err != nil {
		t.Fatalf("valid webhook with safe deliveryIdHeader should pass: %v", err)
	}
	for _, badHdr := range []string{"X-Gitlab-Token", "X-Hub-Signature-256"} {
		_ = os.WriteFile(whPath, []byte("secretName: webhook_secret\ndeliveryIdHeader: "+badHdr+"\n"), 0o600)
		if _, err := LoadAndValidateFactory(rootWh); err == nil || !strings.Contains(err.Error(), "credential/auth") {
			t.Fatalf("expected %s deliveryIdHeader to be rejected as credential/auth header, got: %v", badHdr, err)
		}
	}

	rootBench := copyFactoryFixture(t)
	_ = os.MkdirAll(filepath.Join(rootBench, ".factory", "benchmarks", "s1"), 0o750)
	_ = os.WriteFile(filepath.Join(rootBench, ".factory", "benchmarks", "s1", "suite.yaml"),
		[]byte("name: S1\nworker: builder\nconfigurations:\n  - name: c1\n    workers:\n      - worker: ghost_worker\n        model: gpt-5\n"), 0o600)
	if _, err := LoadAndValidateFactory(rootBench); err == nil {
		t.Fatalf("expected unknown configurations[].workers[].worker to be rejected")
	}

	// 3. Rubric rollback A -> B -> A: ScoredSnapshots reflects effective B only, and re-scoring A succeeds cleanly!
	rootRB := copyFactoryFixture(t)
	loadedA, err := LoadAndValidateFactory(rootRB)
	if err != nil {
		t.Fatal(err)
	}
	rbDir := filepath.Join(t.TempDir(), "rollback")
	_, _, err = RecordJudgeScores(loadedA, rbDir, JudgeInput{
		ProjectID: "proj-rb", RootThreadID: "th1", RunID: "r1", Status: "completed",
		Judgments: map[string]JudgeScoreItem{
			"efficiency":   {Label: "highly_efficient", Category: "pass"},
			"test-quality": {Label: "well_tested", Category: "pass"},
		},
	}, "revA", "antigravity", "gemini-4-neon")
	if err != nil {
		t.Fatal(err)
	}
	effPath := filepath.Join(rootRB, ".factory", "scorers", "efficiency", "scorer.md")
	origEff, _ := os.ReadFile(effPath)
	_ = os.WriteFile(effPath, append(origEff, []byte("\n<!-- rubric B -->\n")...), 0o600)
	loadedB, err := LoadAndValidateFactory(rootRB)
	if err != nil {
		t.Fatal(err)
	}
	_, stB, err := RecordJudgeScores(loadedB, rbDir, JudgeInput{
		ProjectID: "proj-rb", RootThreadID: "th1", RunID: "r1", Status: "completed",
		Judgments: map[string]JudgeScoreItem{
			"efficiency":   {Label: "mostly_inefficient", Category: "cat_b"},
			"test-quality": {Label: "well_tested", Category: "pass"},
		},
	}, "revB", "antigravity", "gemini-4-neon")
	if err != nil {
		t.Fatal(err)
	}
	// Roll back to rubric A: SelectCandidates MUST re-select th1 because effective snapshot is B, not A!
	threadsRB := []T3ThreadSummary{{ThreadID: "th1", ProjectID: "proj-rb", Status: "completed", LatestRunID: "r1"}}
	selRB, err := SelectCandidates(loadedA, *stB, T3ThreadListInput{ProjectID: "proj-rb", Threads: &threadsRB}, "", "")
	if err != nil || selRB.SelectedCount != 1 {
		t.Fatalf("rubric rollback A->B->A must re-select task whose effective digest is B: err=%v res=%+v", err, selRB)
	}
	evBackA, stBackA, err := RecordJudgeScores(loadedA, rbDir, JudgeInput{
		ProjectID: "proj-rb", RootThreadID: "th1", RunID: "r1", Status: "completed",
		Judgments: map[string]JudgeScoreItem{
			"efficiency":   {Label: "highly_efficient", Category: "pass"},
			"test-quality": {Label: "well_tested", Category: "pass"},
		},
	}, "revA2", "antigravity", "gemini-4-neon")
	if err != nil || evBackA.SupersedesEventID == "" || stBackA.Metrics["efficiency"].RawPassed != 1 {
		t.Fatalf("rubric rollback re-scoring A failed: err=%v ev=%+v metrics=%+v", err, evBackA, stBackA.Metrics)
	}

	// 4. V1 migration strictness: missing state.json without --project-id, missing score, blank failed category,
	// secret in V1 reason before backup, truncated backup detection, and duplicate conflicting V1 thread in dry-run!
	rootM := copyFactoryFixture(t)
	loadedM, err := LoadAndValidateFactory(rootM)
	if err != nil {
		t.Fatal(err)
	}
	noProjDir := filepath.Join(t.TempDir(), "v1-noproj")
	_ = os.MkdirAll(noProjDir, 0o700)
	_ = os.WriteFile(filepath.Join(noProjDir, v1ScoresName),
		[]byte(`{"timestamp":"2026-12-11T16:33:00Z","threadId":"th1","efficiency":{"label":"highly_efficient","score":1.0,"category":"pass"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass"},"resolved":false}`+"\n"), 0o600)
	if _, err := MigrateV1Ledger(loadedM, noProjDir, "", false); err == nil {
		t.Fatalf("missing state.json without --project-id must fail instead of falling back to 'opengent'")
	}

	missScoreDir := filepath.Join(t.TempDir(), "v1-miss-score")
	_ = os.MkdirAll(missScoreDir, 0o700)
	_ = os.WriteFile(filepath.Join(missScoreDir, v1ScoresName),
		[]byte(`{"timestamp":"2026-12-11T16:33:00Z","threadId":"th1","efficiency":{"label":"highly_efficient","category":"pass"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass"},"resolved":false}`+"\n"), 0o600)
	if _, err := MigrateV1Ledger(loadedM, missScoreDir, "proj-1", true); err == nil {
		t.Fatalf("V1 record missing 'score' must fail instead of decoding as 0.0")
	}

	secretV1Dir := filepath.Join(t.TempDir(), "v1-secret-reason")
	_ = os.MkdirAll(secretV1Dir, 0o700)
	_ = os.WriteFile(filepath.Join(secretV1Dir, v1ScoresName),
		[]byte(`{"timestamp":"2026-12-11T16:33:00Z","threadId":"th1","efficiency":{"label":"highly_efficient","score":1.0,"category":"pass","reason":"leaked Bearer abc"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass"},"resolved":false}`+"\n"), 0o600)
	if _, err := MigrateV1Ledger(loadedM, secretV1Dir, "proj-1", false); err == nil {
		t.Fatalf("V1 record with secret in reason must fail before creating backup")
	}
	entries, _ := os.ReadDir(secretV1Dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), "backup") {
			t.Fatalf("secret-containing V1 migration must NOT write backup file %s", e.Name())
		}
	}

	blankCatDir := filepath.Join(t.TempDir(), "v1-blank-cat")
	_ = os.MkdirAll(blankCatDir, 0o700)
	_ = os.WriteFile(filepath.Join(blankCatDir, v1ScoresName),
		[]byte(`{"timestamp":"2026-12-11T16:33:00Z","threadId":"th1","efficiency":{"label":"mostly_inefficient","score":0.4,"category":""},"testQuality":{"label":"well_tested","score":1.0,"category":"pass"},"resolved":true,"prUrl":"https://github.com/opengent7/opengent/pull/77"}`+"\n"), 0o600)
	bcRes, err := MigrateV1Ledger(loadedM, blankCatDir, "proj-1", false)
	if err != nil || bcRes.State.Findings["efficiency:mostly_inefficient"].Status != "pr_open" || bcRes.State.Gate.UnresolvedUniqueTasks != 0 {
		t.Fatalf("failed resolved V1 task with blank category must synthesize fallback category and cover it: err=%v res=%+v", err, bcRes)
	}
	// Truncate backup file to 0 bytes -> re-migration must detect SHA-256 mismatch!
	_ = os.WriteFile(bcRes.BackupPath, nil, 0o600)
	if _, err := MigrateV1Ledger(loadedM, blankCatDir, "proj-1", false); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("truncated V1 backup must fail SHA-256 verification, got: %v", err)
	}

	// 5. Cron @every, schedule weekday=8 drift, missing projectId drift, and cross-page duplicate thread dedupe.
	if err := validateStandardCron("@every 1h"); err != nil {
		t.Fatalf("@every 1h must pass validateStandardCron: %v", err)
	}
	shanghaiLoc, _ := time.LoadLocation("Asia/Shanghai")
	if _, _, err := utcCronToLocalFixedTime("@every 1h", shanghaiLoc); err == nil {
		t.Fatalf("@every 1h must fail fixed_time mapping cleanly")
	}
	planBase, err := BuildSchedulePlan(loadedM, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	badLive := []T3ScheduledTask{
		{
			ScheduledTaskID: planBase.Expected[0].ScheduledTaskID,
			Title:           planBase.Expected[0].DisplayName,
			Prompt:          planBase.Expected[0].ThinPrompt,
			Enabled:         true,
		},
	}
	badLive[0].Schedule.Type = "fixed_time"
	badLive[0].Schedule.TimeOfDay = planBase.Expected[0].LocalTimeOfDay
	badLive[0].Schedule.Weekdays = []int{8}
	diffBad, err := BuildSchedulePlan(loadedM, &T3ScheduledTaskList{Tasks: &badLive}, "proj-expected")
	if err != nil {
		t.Fatal(err)
	}
	joinedDiff := strings.Join(diffBad.Diffs[0].Differences, "; ")
	if !strings.Contains(joinedDiff, "projectId:") || !strings.Contains(joinedDiff, "out of valid range") {
		t.Fatalf("expected missing projectId and invalid weekday 8 drift, got: %s", joinedDiff)
	}

	dupThreads := []T3ThreadSummary{
		{ThreadID: "t-dup", ProjectID: "proj-1", Status: "completed", LatestRunID: "r1"},
		{ThreadID: "thread:project:proj-1:t-dup", ProjectID: "proj-1", Status: "completed", LatestRunID: "r1"},
	}
	selDup, err := SelectCandidates(loadedM, LedgerStateV2{}, T3ThreadListInput{ProjectID: "proj-1", Threads: &dupThreads}, "", "")
	if err != nil || selDup.SelectedCount != 1 {
		t.Fatalf("SelectCandidates must deduplicate identical threads across pages, got err=%v res=%+v", err, selDup)
	}
}

func TestRound4HardeningRegressions(t *testing.T) {
	t.Parallel()
	root := copyFactoryFixture(t)
	loaded, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatal(err)
	}

	const (
		tsBefore = "2026-12-11T17:00:00Z"
		tsMerge  = "2026-12-11T18:00:00Z"
		tsAfter  = "2026-12-11T18:00:00.500Z"
		prURL    = "https://github.com/opengent7/opengent/pull/10"
		v1Line   = `{"timestamp":"2026-12-11T18:00:00Z","threadId":"first","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"cause"},"testQuality":{"label":"well_tested","score":1},"resolved":true}`
	)

	// 1. Overly restrictive contract schema {"not":{}} rejected; nonexistent gitlink via symlinked ancestor rejected.
	for _, file := range []string{"stage-result.schema.json", "ledger-event.schema.json"} {
		r := copyFactoryFixture(t)
		_ = os.WriteFile(filepath.Join(r, ".factory", "contracts", file), []byte(`{"not":{}}`), 0o600)
		if _, err := LoadAndValidateFactory(r); err == nil {
			t.Fatalf("overly restrictive %s must be rejected", file)
		}
	}
	rAnc := copyFactoryFixture(t)
	fyPath := filepath.Join(rAnc, ".factory", "factory.yaml")
	fyRaw, _ := os.ReadFile(fyPath)
	_ = os.WriteFile(fyPath, []byte(strings.Replace(string(fyRaw), "gitlink: t3code", "gitlink: indirect/missing/t3code", 1)), 0o600)
	_ = os.Symlink(t.TempDir(), filepath.Join(rAnc, "indirect"))
	if _, err := LoadAndValidateFactory(rAnc); err == nil || !strings.Contains(err.Error(), "ancestor directory") {
		t.Fatalf("expected ancestor symlink escape rejection, got: %v", err)
	}

	// 2. Inline stage prompt generates non-empty blueprint reference in schedule-plan.
	rInline := copyFactoryFixture(t)
	fyInPath := filepath.Join(rInline, ".factory", "factory.yaml")
	fyInRaw, _ := os.ReadFile(fyInPath)
	fyInText := strings.Replace(string(fyInRaw), "prompt:\n        file: stages/measure.md", "prompt: Inline measure instructions", 1)
	_ = os.WriteFile(fyInPath, []byte(fyInText), 0o600)
	loadedIn, err := LoadAndValidateFactory(rInline)
	if err != nil {
		t.Fatal(err)
	}
	planIn, err := BuildSchedulePlan(loadedIn, nil, "proj")
	if err != nil {
		t.Fatal(err)
	}
	for _, exp := range planIn.Expected {
		if exp.Stage == "measure" && !strings.Contains(exp.ThinPrompt, `blueprint stage "measure" in .factory/factory.yaml`) {
			t.Fatalf("inline stage must render blueprint stage reference, got: %s", exp.ThinPrompt)
		}
	}

	// 3. SelectCandidates NeedsRunTimestampCheck flag & live runId="legacy" reserved rejection & pending+supersede rejection.
	dirW := t.TempDir()
	_ = os.WriteFile(filepath.Join(dirW, v1ScoresName), []byte(v1Line+"\n"), 0o600)
	migW, err := MigrateV1Ledger(loaded, dirW, "proj", false)
	if err != nil {
		t.Fatal(err)
	}
	candList := []T3ThreadSummary{
		{ThreadID: "first", LatestRunID: "check", Status: "completed", UpdatedAt: tsAfter},
		{ThreadID: "first", LatestRunID: "fresh", Status: "completed", CompletedAt: tsAfter, UpdatedAt: tsBefore},
	}
	picked, err := SelectCandidates(loaded, migW.State, T3ThreadListInput{ProjectID: "proj", Threads: &candList}, "", "")
	if err != nil || picked.SelectedCount != 2 || picked.Selected[0].RunID != "fresh" || picked.Selected[0].NeedsRunTimestampCheck || picked.Selected[1].RunID != "check" || !picked.Selected[1].NeedsRunTimestampCheck {
		t.Fatalf("NeedsRunTimestampCheck mismatch (confirmed fresh must run before speculative V1 fallback): err=%v picked=%+v", err, picked)
	}
	if _, _, err := RecordJudgeScores(loaded, dirW, JudgeInput{
		ProjectID: "proj", RootThreadID: "first", RunID: "legacy", Status: "completed",
		RecordedAt: tsAfter, TaskFinishedAt: tsAfter, Supersede: true,
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
	}, "rev", "drv", "mdl"); err == nil {
		t.Fatalf("live score-record must reject reserved runId=legacy")
	}
	evFalse := false
	if _, _, err := RecordJudgeScores(loaded, t.TempDir(), JudgeInput{
		ProjectID: "proj", RootThreadID: "never", RunID: "r1", Status: "completed",
		EvidenceComplete: &evFalse, Supersede: true,
	}, "rev", "drv", "mdl"); err == nil {
		t.Fatalf("evidence_pending with supersede=true must be rejected")
	}

	// 4. P1-A: Idempotent replay of 3rd failing task returns triggered=false & persisted proposalAllowed=false.
	dirReplay := t.TempDir()
	for _, th := range []string{"one", "two", "three"} {
		_, _, err = RecordJudgeScores(loaded, dirReplay, JudgeInput{
			ProjectID: "proj", RootThreadID: th, RunID: "run", Status: "completed", RecordedAt: tsBefore,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl")
		if err != nil {
			t.Fatal(err)
		}
	}
	_, stReplay, err := RecordJudgeScores(loaded, dirReplay, JudgeInput{
		ProjectID: "proj", RootThreadID: "three", RunID: "run", Status: "completed", RecordedAt: tsBefore,
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
	}, "rev", "drv", "mdl")
	if err != nil || stReplay.Gate.Triggered || stReplay.Gate.ProposalAllowed {
		t.Fatalf("idempotent replay must not authorize proposal: err=%v gate=%+v", err, stReplay.Gate)
	}
	persistedRaw, _ := os.ReadFile(filepath.Join(dirReplay, stateV2Name))
	var persisted LedgerStateV2
	if err := json.Unmarshal(persistedRaw, &persisted); err != nil || persisted.Gate.ProposalAllowed {
		t.Fatalf("persisted state-v2.json must remain default-closed: err=%v gate=%+v", err, persisted.Gate)
	}

	// 5. P1-B: Implicit merge before pass->fail rescore & duplicate pr_merged must NOT swallow failures;
	// finding_reopened mismatched ref rejected; legacy no-URL reopen releases coverage; multiple V1 PRs close independently.
	dirRescore := t.TempDir()
	_, _, err = RecordJudgeScores(loaded, dirRescore, JudgeInput{
		ProjectID: "proj", RootThreadID: "prior", RunID: "run", Status: "completed", RecordedAt: tsBefore,
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
	}, "rev", "drv", "mdl")
	if err != nil {
		t.Fatal(err)
	}
	for _, th := range []string{"one", "two", "three"} {
		_, _, err = RecordJudgeScores(loaded, dirRescore, JudgeInput{
			ProjectID: "proj", RootThreadID: th, RunID: "run", Status: "completed", RecordedAt: tsBefore,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl")
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err = RecordFindingTransition(loaded, dirRescore, FindingInput{
		ProjectID: "proj", Event: "pr_opened", RecordedAt: tsBefore,
		Finding: LedgerFinding{Category: "cause", RefURL: prURL},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = RecordFindingTransition(loaded, dirRescore, FindingInput{
		ProjectID: "proj", Event: "pr_merged", RecordedAt: tsMerge,
		Finding: LedgerFinding{Category: "cause", RefURL: prURL},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = RecordFindingTransition(loaded, dirRescore, FindingInput{
		ProjectID: "proj", Event: "finding_reopened", RecordedAt: tsAfter,
		Finding: LedgerFinding{Category: "cause", RefURL: prURL + "99"},
	}); err == nil {
		t.Fatalf("finding_reopened with mismatched refURL must be rejected")
	}
	var stAfterRescore *LedgerStateV2
	for _, th := range []string{"one", "two", "three"} {
		_, stAfterRescore, err = RecordJudgeScores(loaded, dirRescore, JudgeInput{
			ProjectID: "proj", RootThreadID: th, RunID: "run", Status: "completed", RecordedAt: tsAfter, Supersede: true,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl")
		if err != nil {
			t.Fatal(err)
		}
	}
	if stAfterRescore.Findings["cause"].UnresolvedCount != 3 || !stAfterRescore.Gate.ThresholdMet {
		t.Fatalf("pass->fail rescore after merge must leave 3 unresolved, got %+v", stAfterRescore.Findings["cause"])
	}
	if _, _, err = RecordFindingTransition(loaded, dirRescore, FindingInput{
		ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-12T18:00:00Z",
		Finding: LedgerFinding{Category: "cause", RefURL: prURL},
	}); err == nil {
		t.Fatalf("duplicate pr_merged on already-merged ref must be rejected")
	}

	// Legacy no-URL reopen releases coverage.
	_, stLegacyReopen, err := RecordFindingTransition(loaded, dirW, FindingInput{
		ProjectID: "proj", Event: "finding_reopened", RecordedAt: tsAfter,
		Finding: LedgerFinding{Category: "cause"},
	})
	if err != nil || stLegacyReopen.Findings["cause"].UnresolvedCount != 1 {
		t.Fatalf("reopening legacy no-URL finding must release coverage: err=%v finding=%+v", err, stLegacyReopen)
	}

	// Multiple V1 PRs on one cause close independently.
	dirMultiPR := t.TempDir()
	l1 := strings.TrimSuffix(strings.Replace(v1Line, "first", "old-0", 1), "}") + `,"prUrl":"` + prURL + `0"}`
	l2 := strings.TrimSuffix(strings.Replace(v1Line, "first", "old-1", 1), "}") + `,"prUrl":"` + prURL + `1"}`
	_ = os.WriteFile(filepath.Join(dirMultiPR, v1ScoresName), []byte(l1+"\n"+l2+"\n"), 0o600)
	if _, err := MigrateV1Ledger(loaded, dirMultiPR, "proj", false); err != nil {
		t.Fatal(err)
	}
	_, stClose1, err := RecordFindingTransition(loaded, dirMultiPR, FindingInput{
		ProjectID: "proj", Event: "pr_closed", RecordedAt: tsAfter,
		Finding: LedgerFinding{Category: "cause", RefURL: prURL + "0"},
	})
	if err != nil || stClose1.Findings["cause"].UnresolvedCount != 1 {
		t.Fatalf("closing first V1 PR must leave 1 unresolved: err=%v st=%+v", err, stClose1)
	}
	_, stClose2, err := RecordFindingTransition(loaded, dirMultiPR, FindingInput{
		ProjectID: "proj", Event: "pr_closed", RecordedAt: "2026-12-12T18:00:00Z",
		Finding: LedgerFinding{Category: "cause", RefURL: prURL + "1"},
	})
	if err != nil || stClose2.Findings["cause"].UnresolvedCount != 2 {
		t.Fatalf("closing second V1 PR must succeed leaving 2 unresolved: err=%v st=%+v", err, stClose2)
	}

	// 6. P1-D, P1-E, P1-F: 64 KiB single-line write limit, backup 0444->0600 tightening, dry-run backup SHA check,
	// nested JSON secret in V1 reason, single-userinfo V1 URL, non-echo on all input fields, and 5 integrity damages.
	large := JudgeInput{
		ProjectID: "proj", RootThreadID: "big", RunID: "r1", Status: "completed",
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
	}
	entry := large.Judgments["efficiency"]
	for range 230 {
		entry.EvidenceRefs = append(entry.EvidenceRefs, strings.Repeat("a", 300))
	}
	large.Judgments["efficiency"] = entry
	if _, _, err := RecordJudgeScores(loaded, t.TempDir(), large, "rev", "drv", "mdl"); err == nil || !strings.Contains(err.Error(), "single-line limit") {
		t.Fatalf("expected 64 KiB single-line limit rejection, got: %v", err)
	}

	_ = os.Chmod(migW.BackupPath, 0o444) //nolint:gosec // intentional loose read-only mode fixture
	if _, err := MigrateV1Ledger(loaded, dirW, "proj", false); err != nil {
		t.Fatalf("re-migration with 0444 backup should tighten to 0600: %v", err)
	}
	if info, err := os.Stat(migW.BackupPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected backup tightened to 0600, got %04o (err=%v)", info.Mode().Perm(), err)
	}
	_ = os.WriteFile(migW.BackupPath, []byte(strings.Replace(v1Line, "first", "other", 1)+"\n"), 0o600)
	if _, err := MigrateV1Ledger(loaded, dirW, "proj", true); err == nil {
		t.Fatalf("dry-run must detect corrupted existing backup SHA-256 mismatch")
	}

	nestedDir := t.TempDir()
	encReason, _ := json.Marshal(`{"password":"secret-marker"}`)
	_ = os.WriteFile(filepath.Join(nestedDir, v1ScoresName), []byte(strings.Replace(v1Line, `"score":0.4`, `"score":0.4,"reason":`+string(encReason), 1)+"\n"), 0o600)
	if _, err := MigrateV1Ledger(loaded, nestedDir, "proj", false); err == nil {
		t.Fatalf("nested JSON password in V1 reason must be rejected")
	}

	userinfoDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(userinfoDir, v1ScoresName), []byte(strings.TrimSuffix(v1Line, "}")+`,"prUrl":"https://tok@github.com/org/repo/pull/7"}`+"\n"), 0o600)
	if _, err := MigrateV1Ledger(loaded, userinfoDir, "proj", false); err == nil {
		t.Fatalf("single-userinfo V1 prUrl must be rejected")
	}

	// Non-echo check across label/slug/taskKey/refType/category.
	credMarker := "non-echo-marker"
	credURL := "https://u:" + credMarker + "@github.com/o/r/pull/1"
	if _, _, err := RecordJudgeScores(loaded, t.TempDir(), JudgeInput{
		ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed",
		Judgments: map[string]JudgeScoreItem{credURL: {Label: "well_tested"}},
	}, "rev", "drv", "mdl"); err == nil || strings.Contains(err.Error(), credMarker) {
		t.Fatalf("slug secret must reject without echo: %v", err)
	}
	if _, _, err := RecordFindingTransition(loaded, t.TempDir(), FindingInput{
		ProjectID: "proj", Event: "pr_merged",
		Finding: LedgerFinding{Category: credURL, RefType: "pr", RefURL: prURL},
	}); err == nil || strings.Contains(err.Error(), credMarker) {
		t.Fatalf("category secret must reject without echo: %v", err)
	}

	// 5 ledger integrity damages close proposalAllowed.
	for _, damage := range []string{"unterminated", "invalidFinishedAt", "conflictingEventID", "inconsistentPassed", "oversizeDigest"} {
		dDir := t.TempDir()
		for _, th := range []string{"one", "two", "three"} {
			_, _, err = RecordJudgeScores(loaded, dDir, JudgeInput{
				ProjectID: "proj", RootThreadID: th, RunID: "run", Status: "completed", RecordedAt: tsBefore,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
			}, "rev", "drv", "mdl")
			if err != nil {
				t.Fatal(err)
			}
		}
		raw, _ := os.ReadFile(filepath.Join(dDir, eventsV2Name))
		lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		var ev LedgerEvent
		_ = json.Unmarshal([]byte(lines[2]), &ev)
		sc := ev.Scores["efficiency"]
		suffix := "\n"
		switch damage {
		case "unterminated":
			suffix = ""
		case "invalidFinishedAt":
			ev.Task.FinishedAt = "not-a-time"
		case "conflictingEventID":
			var prev LedgerEvent
			_ = json.Unmarshal([]byte(lines[0]), &prev)
			ev.EventID = prev.EventID
		case "inconsistentPassed":
			sc.Score = 1
			sc.Passed = false
		case "oversizeDigest":
			sc.RubricDigest = strings.Repeat("z", 1024)
		}
		ev.Scores["efficiency"] = sc
		enc, _ := marshalJSONNoEscape(ev)
		lines[2] = string(enc)
		_ = os.WriteFile(filepath.Join(dDir, eventsV2Name), []byte(strings.Join(lines, "\n")+suffix), 0o600)
		evs, corrupt, rerr := readLedgerEvents(dDir, loaded)
		if rerr != nil {
			t.Fatal(rerr)
		}
		one := 1
		stDamaged := ComputeLedgerState(loaded, evs, corrupt, "proj", &one)
		if stDamaged.Gate.ProposalAllowed || stDamaged.Gate.Triggered {
			t.Fatalf("damaged ledger (%s) must block proposals: corrupt=%d gate=%+v", damage, corrupt, stDamaged.Gate)
		}
	}
}

func TestRound5FinalRegressions(t *testing.T) {
	t.Parallel()
	root := copyFactoryFixture(t)
	loaded, err := LoadAndValidateFactory(root)
	if err != nil {
		t.Fatal(err)
	}

	const (
		ts1     = "2026-12-11T17:00:00Z"
		ts2     = "2026-12-11T18:00:00Z"
		ts3     = "2026-12-11T18:03:00Z"
		ts4     = "2026-12-11T18:05:00Z"
		prA     = "https://github.com/opengent7/opengent/pull/10"
		prB     = "https://github.com/opengent7/opengent/pull/99"
		v1Entry = `{"timestamp":"2026-12-11T18:00:00Z","threadId":"first","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"cause"},"testQuality":{"label":"well_tested","score":1},"resolved":true}`
	)

	// 1. P2 mutation killer: verification_completed on monitoring PR A must reject unrelated PR B and accept PR A.
	dirVer := t.TempDir()
	_, _, err = RecordJudgeScores(loaded, dirVer, JudgeInput{
		ProjectID: "proj", RootThreadID: "t1", RunID: "r1", Status: "completed", RecordedAt: ts1,
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
	}, "rev", "drv", "mdl")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = RecordFindingTransition(loaded, dirVer, FindingInput{
		ProjectID: "proj", Event: "pr_merged", RecordedAt: ts2,
		Finding: LedgerFinding{Category: "cause", RefURL: prA},
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		if _, _, err = RecordJudgeScores(loaded, dirVer, JudgeInput{
			ProjectID: "proj", RootThreadID: fmt.Sprintf("post-ver-%d", i), RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T18:01:00Z", TaskFinishedAt: "2026-12-11T18:01:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err = RecordFindingTransition(loaded, dirVer, FindingInput{
		ProjectID: "proj", Event: "verification_completed", RecordedAt: ts3,
		Finding: LedgerFinding{Category: "cause", RefURL: prB},
	}); err == nil {
		t.Fatalf("verification_completed with unrelated PR B must be rejected")
	}
	evsBeforeVer, _, _ := readLedgerEvents(dirVer, loaded)
	if len(evsBeforeVer) != 22 {
		t.Fatalf("rejected verification_completed must not append event, got %d events", len(evsBeforeVer))
	}
	_, stVerOK, err := RecordFindingTransition(loaded, dirVer, FindingInput{
		ProjectID: "proj", Event: "verification_completed", RecordedAt: ts3,
		Finding: LedgerFinding{Category: "cause", RefURL: prA},
	})
	if err != nil || stVerOK.Findings["cause"].Status != "verified" {
		t.Fatalf("verification_completed with matching PR A should succeed: err=%v st=%+v", err, stVerOK)
	}

	// 2. P1-D: Non-HTTP credential URIs (postgresql://, redis://) rejected in score-record & V1 migration before backup!
	for _, scheme := range []string{"postgresql", "redis", "https"} {
		marker := "synthetic-uri-marker"
		uri := scheme + "://review:" + marker + "@example.invalid/sample"
		if _, _, err := RecordJudgeScores(loaded, t.TempDir(), JudgeInput{
			ProjectID: "proj", RootThreadID: "u1", RunID: "r1", Status: "completed",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass", Summary: uri}},
		}, "rev", "drv", "mdl"); err == nil || strings.Contains(err.Error(), marker) {
			t.Fatalf("score-record must reject %s credential URI without echo: %v", scheme, err)
		}
		mDir := t.TempDir()
		encReason, _ := json.Marshal(uri)
		_ = os.WriteFile(filepath.Join(mDir, v1ScoresName), []byte(strings.Replace(v1Entry, `"score":0.4`, `"score":0.4,"reason":`+string(encReason), 1)+"\n"), 0o600)
		if _, err := MigrateV1Ledger(loaded, mDir, "proj", true); err == nil {
			t.Fatalf("dry-run migration must reject %s credential URI", scheme)
		}
		if _, err := MigrateV1Ledger(loaded, mDir, "proj", false); err == nil {
			t.Fatalf("real migration must reject %s credential URI", scheme)
		}
	}

	// 3. P1-C: Multi-PR on same cause: merging or reopening PR 101 while PR 100 remains open keeps status=pr_open & blocks duplicate proposal!
	for _, action := range []string{"pr_closed", "pr_merged", "finding_reopened"} {
		dirMulti := t.TempDir()
		l0 := strings.TrimSuffix(strings.Replace(v1Entry, "first", "old-0", 1), "}") + `,"prUrl":"` + prA + `0"}`
		l1 := strings.TrimSuffix(strings.Replace(v1Entry, "first", "old-1", 1), "}") + `,"prUrl":"` + prA + `1"}`
		_ = os.WriteFile(filepath.Join(dirMulti, v1ScoresName), []byte(l0+"\n"+l1+"\n"), 0o600)
		if _, err := MigrateV1Ledger(loaded, dirMulti, "proj", false); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordFindingTransition(loaded, dirMulti, FindingInput{
			ProjectID: "proj", Event: action, RecordedAt: ts3,
			Finding: LedgerFinding{Category: "cause", RefURL: prA + "1"},
		}); err != nil {
			t.Fatalf("action %s on PR 101 failed: %v", action, err)
		}
		for _, th := range []string{"four", "five", "six"} {
			_, _, err = RecordJudgeScores(loaded, dirMulti, JudgeInput{
				ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "completed", RecordedAt: ts3, TaskFinishedAt: ts3,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
			}, "rev", "drv", "mdl")
			if err != nil {
				t.Fatal(err)
			}
		}
		evs, corrupt, _ := readLedgerEvents(dirMulti, loaded)
		three := 3
		st := ComputeLedgerState(loaded, evs, corrupt, "proj", &three)
		found := st.Findings["cause"]
		if found.Status != "pr_open" || found.ActiveRefURL != prA+"0" || !slices.Contains(st.Gate.CoveredByActivePR, "cause") || st.Gate.ProposalAllowed {
			t.Fatalf("action=%s with PR 100 still open must suppress duplicate proposal: finding=%+v gate=%+v", action, found, st.Gate)
		}
	}

	// 4. P1-B: Trailing-slash variant and post-reopen duplicate pr_merged on same PR URL are both rejected!
	for _, scenario := range []string{"trailing-slash", "reopened"} {
		dirDup := t.TempDir()
		_, _, err = RecordJudgeScores(loaded, dirDup, JudgeInput{
			ProjectID: "proj", RootThreadID: "prior", RunID: "r1", Status: "completed", RecordedAt: ts1,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err = RecordFindingTransition(loaded, dirDup, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: ts2,
			Finding: LedgerFinding{Category: "cause", RefURL: prA},
		}); err != nil {
			t.Fatal(err)
		}
		repeated := prA
		if scenario == "trailing-slash" {
			repeated = prA + "/"
		} else {
			if _, _, err = RecordFindingTransition(loaded, dirDup, FindingInput{
				ProjectID: "proj", Event: "finding_reopened", RecordedAt: ts3,
				Finding: LedgerFinding{Category: "cause", RefURL: prA},
			}); err != nil {
				t.Fatal(err)
			}
		}
		for _, th := range []string{"four", "five", "six"} {
			_, _, err = RecordJudgeScores(loaded, dirDup, JudgeInput{
				ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "completed", RecordedAt: ts3, TaskFinishedAt: ts3,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
			}, "rev", "drv", "mdl")
			if err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err = RecordFindingTransition(loaded, dirDup, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: ts4,
			Finding: LedgerFinding{Category: "cause", RefURL: repeated},
		}); err == nil {
			t.Fatalf("duplicate pr_merged (%s) must be rejected", scenario)
		}
	}

	// 5. P1-E: Semantic damages on disk (incomplete task_scored, live runId=legacy, score-label mismatch, duplicate-time eventId, invalid finding refUrl) mark corrupt & close gate!
	for _, damage := range []string{"incomplete", "legacy-live", "score-label", "duplicate-time", "invalid-finding"} {
		dDir := t.TempDir()
		for _, th := range []string{"one", "two", "three"} {
			_, _, err = RecordJudgeScores(loaded, dDir, JudgeInput{
				ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "completed", RecordedAt: ts1,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
			}, "rev", "drv", "mdl")
			if err != nil {
				t.Fatal(err)
			}
		}
		raw, _ := os.ReadFile(filepath.Join(dDir, eventsV2Name))
		lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		var last LedgerEvent
		_ = json.Unmarshal([]byte(lines[2]), &last)
		switch damage {
		case "incomplete":
			*last.EvidenceComplete = false
		case "legacy-live":
			last.Task.RunID = "legacy"
		case "score-label":
			sc := last.Scores["efficiency"]
			sc.Label = "highly_efficient"
			last.Scores["efficiency"] = sc
		case "duplicate-time":
			lines = append(lines, lines[2])
			last.RecordedAt = ts4
		case "invalid-finding":
			lines = append(lines, lines[2])
			last = LedgerEvent{SchemaVersion: 2, Event: "pr_closed", EventID: "evt_1234567890", ProjectID: "proj", RecordedAt: ts3, Source: "live", Finding: &LedgerFinding{Category: "cause", RefType: "pr", RefURL: "invalid"}}
		}
		enc, _ := marshalJSONNoEscape(last)
		lines[len(lines)-1] = string(enc)
		_ = os.WriteFile(filepath.Join(dDir, eventsV2Name), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
		evs, corrupt, rerr := readLedgerEvents(dDir, loaded)
		if rerr != nil {
			t.Fatal(rerr)
		}
		one := 1
		st := ComputeLedgerState(loaded, evs, corrupt, "proj", &one)
		if corrupt == 0 || st.Gate.ProposalAllowed {
			t.Fatalf("damage=%s must mark corrupt and close gate: corrupt=%d gate=%+v", damage, corrupt, st.Gate)
		}
	}

	// 6. P2: Combined multi-dimension replay after single-dimension supersede returns effective passed=true!
	dirComb := t.TempDir()
	_, _, err = RecordJudgeScores(loaded, dirComb, JudgeInput{
		ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed", RecordedAt: ts1,
		Judgments: map[string]JudgeScoreItem{
			"efficiency":   {Label: "mostly_inefficient", Category: "cause"},
			"test-quality": {Label: "well_tested", Category: "pass"},
		},
	}, "rev", "drv", "mdl")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = RecordJudgeScores(loaded, dirComb, JudgeInput{
		ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed", RecordedAt: ts3, Supersede: true,
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
	}, "rev", "drv", "mdl")
	if err != nil {
		t.Fatal(err)
	}
	replayEv, stComb, err := RecordJudgeScores(loaded, dirComb, JudgeInput{
		ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed", RecordedAt: ts4,
		Judgments: map[string]JudgeScoreItem{
			"efficiency":   {Label: "highly_efficient", Category: "pass"},
			"test-quality": {Label: "well_tested", Category: "pass"},
		},
	}, "rev", "drv", "mdl")
	if err != nil || stComb.TotalEvents != 2 || !replayEv.Scores["efficiency"].Passed || !replayEv.Scores["test-quality"].Passed {
		t.Fatalf("combined replay must return current effective passed=true without appending: err=%v totalEvents=%d scores=%+v", err, stComb.TotalEvents, replayEv.Scores)
	}
}

func TestRound6FinalRegressions(t *testing.T) {
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	const (
		ts1   = "2026-12-11T17:00:00Z"
		ts2   = "2026-12-11T17:00:00.500Z"
		ts3   = "2026-12-11T18:00:00Z"
		ts4   = "2026-12-12T00:00:00Z"
		prURL = "https://github.com/opengent7/opengent/pull/10"
	)

	// 1. P1-D: RFC 3986 URI userinfo guard (apostrophe `'`, 1-char scheme, >20-char scheme, quoted Bearer)
	// blocks score-record (zero echo) AND V1 dry/real migration (zero backup written), without false positives.
	for _, tc := range []struct {
		name, scheme, join string
	}{
		{"postgres-apostrophe", "postgresql", "'"},
		{"https-apostrophe", "https", "'"},
		{"one-char-scheme", "x", "-"},
		{"long-scheme", "examplecustomconnection", "-"},
	} {
		t.Run("uri-guard-"+tc.name, func(t *testing.T) {
			marker := "synthetic" + tc.join + "fixture"
			uri := tc.scheme + "://review:" + marker + "@example.invalid/db"
			dir := t.TempDir()
			in := JudgeInput{
				ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed", RecordedAt: ts1,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass", Summary: uri}},
			}
			enc, _ := json.Marshal(in)
			var out bytes.Buffer
			serr := run([]string{"score-record", "--repo", repoRootForTest(t), "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(enc), &out)
			if serr == nil || strings.Contains(serr.Error(), marker) || bytes.Contains(out.Bytes(), []byte(marker)) {
				t.Fatalf("score-record must reject without echoing %q: err=%v out=%s", marker, serr, out.String())
			}
			mDir := t.TempDir()
			reasonJSON, _ := json.Marshal(uri)
			v1 := `{"timestamp":"2026-12-11T18:00:00Z","threadId":"first","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"cause","reason":` + string(reasonJSON) + `},"testQuality":{"label":"well_tested","score":1},"resolved":true}` + "\n"
			_ = os.WriteFile(filepath.Join(mDir, v1ScoresName), []byte(v1), 0o600)
			if _, derr := MigrateV1Ledger(loaded, mDir, "proj", true); derr == nil {
				t.Fatalf("dry-run V1 migration must reject URI credential %s", tc.name)
			}
			if _, rerr := MigrateV1Ledger(loaded, mDir, "proj", false); rerr == nil {
				t.Fatalf("real V1 migration must reject URI credential %s", tc.name)
			}
			backups, _ := filepath.Glob(filepath.Join(mDir, "opengent-scores.v1.backup-*.jsonl"))
			if len(backups) != 0 {
				t.Fatalf("rejected V1 migration must not write backup files, got %v", backups)
			}
		})
	}
	if err := checkNoSecrets(`Bearer 'quoted-token-123'`); err == nil {
		t.Fatalf("quoted Bearer token must be rejected")
	}
	for _, benign := range []string{
		`{"url":"https://example.com","email":"dev@example.com"}`,
		`https://medium.com/@author/post`,
		`https://github.com/opengent7/opengent/pull/534`,
		`hypers-yum@10.1.5.190`,
	} {
		if err := checkNoSecrets(benign); err != nil {
			t.Fatalf("benign string %q must not trigger false positive: %v", benign, err)
		}
	}

	// 2. P1-B: Canonical ref identity blocks fragment, query, percent-encoded path, host case, default :443, and owner case duplicate merges.
	for _, variant := range []struct{ name, url string }{
		{"trailing-slash", prURL + "/"},
		{"upper-host", "https://GitHub.com/opengent7/opengent/pull/10"},
		{"default-443", "https://github.com:443/opengent7/opengent/pull/10"},
		{"fqdn-dot", "https://github.com.:443/opengent7/opengent/pull/10"},
		{"upper-owner", "https://github.com/OpenGent7/OpenGent/pull/10"},
		{"fragment", prURL + "#issuecomment-123"},
		{"query", prURL + "?diff=split"},
		{"percent-encoded-num", strings.TrimSuffix(prURL, "10") + "%31%30"},
	} {
		t.Run("ref-identity-"+variant.name, func(t *testing.T) {
			dir := t.TempDir()
			_, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: "prior", RunID: "r1", Status: "completed", RecordedAt: ts1,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
			}, "rev", "drv", "mdl")
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
				ProjectID: "proj", Event: "pr_merged", RecordedAt: ts3,
				Finding: LedgerFinding{Category: "cause", RefURL: prURL},
			}); err != nil {
				t.Fatal(err)
			}
			for _, th := range []string{"r1", "r2", "r3"} {
				if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
					ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "completed", RecordedAt: ts4,
					Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
				}, "rev", "drv", "mdl"); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
				ProjectID: "proj", Event: "pr_merged", RecordedAt: ts4,
				Finding: LedgerFinding{Category: "cause", RefURL: variant.url},
			}); err == nil {
				t.Fatalf("duplicate pr_merged via variant %s (%s) must be rejected", variant.name, variant.url)
			}
			evs, corrupt, _ := readLedgerEvents(dir, loaded)
			three := 3
			st := ComputeLedgerState(loaded, evs, corrupt, "proj", &three)
			if st.Findings["cause"].UnresolvedCount != 3 || !st.Gate.ProposalAllowed {
				t.Fatalf("variant %s must not swallow recurrences: finding=%+v gate=%+v", variant.name, st.Findings["cause"], st.Gate)
			}
		})
	}

	// 3. Live pr_merged with refType=legacy (empty or bogus URL) and dot-segment URLs must be rejected.
	dirLiveLegacy := t.TempDir()
	for _, th := range []string{"a", "b", "c"} {
		_, _, err := RecordJudgeScores(loaded, dirLiveLegacy, JudgeInput{
			ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "completed", RecordedAt: ts1,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl")
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []LedgerFinding{
		{Category: "cause", RefType: "legacy", RefURL: ""},
		{Category: "cause", RefType: "legacy", RefURL: "not-a-url"},
		{Category: "cause", RefType: "pr", RefURL: "https://github.com/org/../pull/10"},
		{Category: "cause", RefType: "pr", RefURL: "https://github.com/org/repo/pull/010"},
	} {
		if _, _, err := RecordFindingTransition(loaded, dirLiveLegacy, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: ts3, Finding: bad,
		}); err == nil {
			t.Fatalf("live pr_merged with invalid ref %+v must be rejected", bad)
		}
	}

	// 4. P1-C: Duplicate categories in finding_reopened without refUrl must NOT close multiple open PRs!
	dirMulti := t.TempDir()
	v1Multi := strings.Join([]string{
		`{"timestamp":"2026-12-11T18:00:00Z","threadId":"old-0","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"cause"},"testQuality":{"label":"well_tested","score":1},"resolved":true,"prUrl":"https://github.com/opengent7/opengent/pull/100"}`,
		`{"timestamp":"2026-12-11T18:00:00Z","threadId":"old-1","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"cause"},"testQuality":{"label":"well_tested","score":1},"resolved":true,"prUrl":"https://github.com/opengent7/opengent/pull/101"}`,
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(dirMulti, v1ScoresName), []byte(v1Multi), 0o600)
	if _, err := MigrateV1Ledger(loaded, dirMulti, "proj", false); err != nil {
		t.Fatal(err)
	}
	for _, th := range []string{"n1", "n2", "n3"} {
		if _, _, err := RecordJudgeScores(loaded, dirMulti, JudgeInput{
			ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "completed", RecordedAt: ts4,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := RecordFindingTransition(loaded, dirMulti, FindingInput{
		ProjectID: "proj", Event: "finding_reopened", RecordedAt: ts4,
		Finding: LedgerFinding{Categories: []string{"cause", "cause"}},
	}); err != nil {
		t.Fatal(err)
	}
	evsMulti, corruptMulti, _ := readLedgerEvents(dirMulti, loaded)
	three := 3
	stMulti := ComputeLedgerState(loaded, evsMulti, corruptMulti, "proj", &three)
	if len(stMulti.Findings["cause"].OpenRefs) != 1 || stMulti.Findings["cause"].Status != "pr_open" || stMulti.Gate.ProposalAllowed {
		t.Fatalf("duplicate categories must close at most one open ref: finding=%+v gate=%+v", stMulti.Findings["cause"], stMulti.Gate)
	}

	// 5. P1-E: Disk semantic replay catches removed finding.categories, live applicable=false,
	// frozen passingScore/passed tampering, frozen label-polarity tampering, and omitted source + runId=legacy!
	for _, kind := range []string{"missing-cat", "dup-cat", "live-applicable", "frozen-threshold", "frozen-polarity", "no-source-legacy"} {
		t.Run("semantic-replay-"+kind, func(t *testing.T) {
			dDir := t.TempDir()
			for _, th := range []string{"t1", "t2"} {
				_, _, err := RecordJudgeScores(loaded, dDir, JudgeInput{
					ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "completed", RecordedAt: ts1,
					Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
				}, "rev", "drv", "mdl")
				if err != nil {
					t.Fatal(err)
				}
			}
			switch kind {
			case "missing-cat", "dup-cat":
				_, _, _ = RecordJudgeScores(loaded, dDir, JudgeInput{
					ProjectID: "proj", RootThreadID: "t3", RunID: "r1", Status: "completed", RecordedAt: ts1,
					Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
				}, "rev", "drv", "mdl")
				_, _, err := RecordFindingTransition(loaded, dDir, FindingInput{
					ProjectID: "proj", Event: "pr_opened", RecordedAt: ts3,
					Finding: LedgerFinding{Categories: []string{"cause"}, RefURL: prURL},
				})
				if err != nil {
					t.Fatal(err)
				}
			case "live-applicable", "no-source-legacy":
				_, _, _ = RecordJudgeScores(loaded, dDir, JudgeInput{
					ProjectID: "proj", RootThreadID: "t3", RunID: "r1", Status: "completed", RecordedAt: ts1,
					Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
				}, "rev", "drv", "mdl")
			case "frozen-threshold", "frozen-polarity":
				line := `{"timestamp":"2026-12-11T18:00:00Z","threadId":"v1pass","efficiency":{"label":"mostly_efficient","score":0.8,"category":"pass"},"testQuality":{"label":"well_tested","score":1},"resolved":false}` + "\n"
				_ = os.WriteFile(filepath.Join(dDir, v1ScoresName), []byte(line), 0o600)
				if _, err := MigrateV1Ledger(loaded, dDir, "proj", false); err != nil {
					t.Fatal(err)
				}
			}
			raw, _ := os.ReadFile(filepath.Join(dDir, eventsV2Name))
			lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
			var last LedgerEvent
			_ = json.Unmarshal([]byte(lines[len(lines)-1]), &last)
			switch kind {
			case "missing-cat":
				last.Finding.Categories = nil
				last.Finding.Category = ""
			case "dup-cat":
				last.Finding.Categories = []string{"cause", "cause"}
			case "live-applicable":
				sc := last.Scores["efficiency"]
				sc.Applicable = false
				last.Scores["efficiency"] = sc
			case "frozen-threshold":
				sc := last.Scores["efficiency"]
				sc.PassingScore = 0.9
				sc.Passed = false
				sc.Category = "cause"
				last.Scores["efficiency"] = sc
			case "frozen-polarity":
				sc := last.Scores["efficiency"]
				sc.Score = 0.4
				sc.Passed = false
				sc.Category = "cause"
				last.Scores["efficiency"] = sc
			case "no-source-legacy":
				last.Source = ""
				last.Task.RunID = "legacy"
			}
			enc, _ := marshalJSONNoEscape(last)
			lines[len(lines)-1] = string(enc)
			_ = os.WriteFile(filepath.Join(dDir, eventsV2Name), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
			evs, corrupt, rerr := readLedgerEvents(dDir, loaded)
			if rerr != nil {
				t.Fatal(rerr)
			}
			one := 1
			st := ComputeLedgerState(loaded, evs, corrupt, "proj", &one)
			if corrupt == 0 || st.Gate.ProposalAllowed {
				t.Fatalf("semantic damage %s must mark corrupt and close gate: corrupt=%d gate=%+v", kind, corrupt, st.Gate)
			}
		})
	}

	// 6. P2-1: Multi-dimension idempotent replay anchors on latest appended contributing event across
	// later-second, fractional-second (.500Z), and same-second supersede timestamps!
	for _, sc := range []struct{ name, stamp string }{
		{"later-second", ts3},
		{"fractional-second", ts2},
		{"same-second", ts1},
	} {
		t.Run("replay-anchor-"+sc.name, func(t *testing.T) {
			dir := t.TempDir()
			full := JudgeInput{
				ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed", RecordedAt: ts1,
				Judgments: map[string]JudgeScoreItem{
					"efficiency":   {Label: "mostly_inefficient", Category: "cause"},
					"test-quality": {Label: "well_tested", Category: "pass"},
				},
			}
			if _, _, err := RecordJudgeScores(loaded, dir, full, "rev1", "drv1", "mdl1"); err != nil {
				t.Fatal(err)
			}
			latest, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed", RecordedAt: sc.stamp, Supersede: true,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev2", "drv2", "mdl2")
			if err != nil {
				t.Fatal(err)
			}
			full.Judgments["efficiency"] = JudgeScoreItem{Label: "highly_efficient", Category: "pass"}
			replay, st, err := RecordJudgeScores(loaded, dir, full, "rev3", "drv3", "mdl3")
			if err != nil {
				t.Fatal(err)
			}
			if st.TotalEvents != 2 || replay.EventID != latest.EventID || replay.Factory.JudgeDriver != "drv2" || !replay.Scores["efficiency"].Passed || !replay.Scores["test-quality"].Passed {
				t.Fatalf("replay anchor mismatch (%s): got eventId=%s driver=%s want=%s/drv2 events=%d scores=%+v",
					sc.name, replay.EventID, replay.Factory.JudgeDriver, latest.EventID, st.TotalEvents, replay.Scores)
			}
		})
	}
}

func TestRound7FinalRegressions(t *testing.T) {
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	const (
		ts1       = "2026-12-11T17:00:00Z"
		ts2       = "2026-12-11T18:00:00Z"
		ts3       = "2026-12-11T19:00:00Z"
		ts4       = "2026-12-11T20:00:00Z"
		prURL     = "https://github.com/opengent7/opengent/pull/10"
		commit40  = "https://github.com/opengent7/opengent/commit/950094de1495aef8d9c0b3d4e0b63866a9bc5f80"
		commit8   = "https://github.com/opengent7/opengent/commit/950094de"
		v1Fixture = `{"timestamp":"2026-12-11T17:00:00Z","threadId":"original","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"cause"},"testQuality":{"label":"well_tested","score":1},"resolved":false}`
	)

	// 1. P1-D: OpenGent gateway credentials (og_ticket, og_gw, X-OpenGent-Authorization, __Host-*),
	// percent-encoded query param names (?%74oken=...), and nested percent-encoded redirect credentials
	// are blocked across score-record & V1 migration, while REDACTED placeholders remain allowed.
	marker := "ogt_FixtureFixtureFixtureZ"
	for _, tc := range []struct {
		name, text string
		blocked    bool
	}{
		{"benign-url", "https://example.invalid/help?return_to=%2F", false},
		{"redacted-og-ticket", "https://example.invalid/help?og_ticket=REDACTED&return_to=%2F", false},
		{"redacted-bearer-header", "Authorization: Bearer REDACTED", false},
		{"og-ticket-query", "https://example.invalid/_og/preview-session?og_ticket=" + marker + "&return_to=%2F", true},
		{"og-gw-cookie", "Cookie: og_gw=" + marker, true},
		{"host-cookie", "Cookie: __Host-og_session=" + marker, true},
		{"opengent-auth-header", "X-OpenGent-Authorization: " + marker, true},
		{"percent-encoded-query-key", "https://example.invalid/path?%74oken=" + marker, true},
		{"percent-encoded-og-ticket", "https://example.invalid/path?%6f%67%5f%74%69%63%6b%65%74=" + marker, true},
		{"nested-encoded-userinfo", "https://example.invalid/path?return_to=https%3A%2F%2Fdemo%3A" + marker + "%40example.invalid%2F", true},
	} {
		t.Run("cred-"+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			in := JudgeInput{
				ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed", RecordedAt: ts1,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause", Summary: tc.text}},
			}
			enc, _ := json.Marshal(in)
			var out bytes.Buffer
			serr := run([]string{"score-record", "--repo", repoRootForTest(t), "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(enc), &out)
			if (serr != nil) != tc.blocked {
				t.Fatalf("score-record blocked=%v got err=%v", tc.blocked, serr)
			}
			if bytes.Contains(out.Bytes(), []byte(marker)) || (serr != nil && strings.Contains(serr.Error(), marker)) {
				t.Fatalf("score-record echoed credential marker")
			}
			mDir := t.TempDir()
			reasonJSON, _ := json.Marshal(tc.text)
			line := strings.Replace(v1Fixture, `"score":0.4`, `"score":0.4,"reason":`+string(reasonJSON), 1)
			_ = os.WriteFile(filepath.Join(mDir, v1ScoresName), []byte(line+"\n"), 0o600)
			_, dryErr := MigrateV1Ledger(loaded, mDir, "proj", true)
			_, realErr := MigrateV1Ledger(loaded, mDir, "proj", false)
			if (dryErr != nil) != tc.blocked || (realErr != nil) != tc.blocked {
				t.Fatalf("v1 migration blocked=%v got dryErr=%v realErr=%v", tc.blocked, dryErr, realErr)
			}
			if tc.blocked {
				backups, _ := filepath.Glob(filepath.Join(mDir, "opengent-scores.v1.backup-*.jsonl"))
				if len(backups) != 0 {
					t.Fatalf("blocked v1 migration must not write backup, got %v", backups)
				}
			}
		})
	}

	// 2. P1-D: select-candidates sanitizes credentials in titles/links for BOTH selected and skipped threads.
	for _, status := range []string{"completed", "running"} {
		t.Run("select-sanitize-"+status, func(t *testing.T) {
			threads := []T3ThreadSummary{{
				ProjectID: "proj", ThreadID: "cand", LatestRunID: "r1", Status: status,
				Title: "Inspect https://demo:" + marker + "@example.invalid/",
				Link:  "[t](https://example.invalid/?og_ticket=" + marker + ")",
			}}
			inRaw, _ := json.Marshal(T3ThreadListInput{ProjectID: "proj", Threads: &threads})
			var out bytes.Buffer
			err := run([]string{"select-candidates", "--repo", repoRootForTest(t), "--ledger-dir", t.TempDir()}, bytes.NewReader(inRaw), &out)
			if err != nil {
				t.Fatalf("select-candidates should sanitize title/link rather than fail: %v", err)
			}
			if bytes.Contains(out.Bytes(), []byte(marker)) {
				t.Fatalf("select-candidates echoed credential marker in output: %s", out.String())
			}
			if !bytes.Contains(out.Bytes(), []byte("[REDACTED: contained potential credential]")) {
				t.Fatalf("expected redaction placeholder in select-candidates output: %s", out.String())
			}
		})
	}

	// 3. P1-B: Numeric port normalization (:0443 == :443 == default) and long/short Git commit SHA equivalence (both directions).
	for _, tc := range []struct{ name, first, next string }{
		{"padded-0443", prURL, "https://github.com:0443/opengent7/opengent/pull/10"},
		{"long-then-short-commit", commit40, commit8},
		{"short-then-long-commit", commit8, commit40},
	} {
		t.Run("merge-id-"+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			_, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: "prior", RunID: "r1", Status: "completed", RecordedAt: ts1,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
			}, "rev", "drv", "mdl")
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
				ProjectID: "proj", Event: "pr_merged", RecordedAt: ts2,
				Finding: LedgerFinding{Categories: []string{"cause"}, RefURL: tc.first},
			}); err != nil {
				t.Fatal(err)
			}
			for _, th := range []string{"one", "two", "three"} {
				if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
					ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "completed", RecordedAt: ts3,
					Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
				}, "rev", "drv", "mdl"); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
				ProjectID: "proj", Event: "pr_merged", RecordedAt: ts4,
				Finding: LedgerFinding{Categories: []string{"cause"}, RefURL: tc.next},
			}); err == nil {
				t.Fatalf("equivalent duplicate merge (%s) must be rejected", tc.name)
			}
			evs, corrupt, _ := readLedgerEvents(dir, loaded)
			three := 3
			st := ComputeLedgerState(loaded, evs, corrupt, "proj", &three)
			if st.Findings["cause"].UnresolvedCount != 3 || !st.Gate.ProposalAllowed {
				t.Fatalf("equivalent duplicate merge (%s) must preserve 3 unresolved & proposalAllowed=true: %+v", tc.name, st.Gate)
			}
		})
	}

	// 4. P1-E: Append-order referential integrity catches missing/passed finding.taskKeys and missing/cross-task supersedesEventId.
	for _, badTK := range []string{"proj|one|typo", "proj|passed|r1"} {
		t.Run("replay-taskkey-"+badTK, func(t *testing.T) {
			dir := t.TempDir()
			for _, th := range []string{"one", "two", "three"} {
				_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
					ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "completed", RecordedAt: ts1,
					Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
				}, "rev", "drv", "mdl")
			}
			_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: "passed", RunID: "r1", Status: "completed", RecordedAt: ts1,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl")
			if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
				ProjectID: "proj", Event: "pr_merged", RecordedAt: ts2,
				Finding: LedgerFinding{Categories: []string{"cause"}, RefURL: prURL, TaskKeys: []string{"proj|one|r1"}},
			}); err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(filepath.Join(dir, eventsV2Name))
			lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
			var last LedgerEvent
			_ = json.Unmarshal([]byte(lines[len(lines)-1]), &last)
			last.Finding.TaskKeys = []string{badTK}
			enc, _ := marshalJSONNoEscape(last)
			lines[len(lines)-1] = string(enc)
			_ = os.WriteFile(filepath.Join(dir, eventsV2Name), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
			evs, corrupt, _ := readLedgerEvents(dir, loaded)
			three := 3
			st := ComputeLedgerState(loaded, evs, corrupt, "proj", &three)
			if corrupt == 0 || st.Gate.ProposalAllowed {
				t.Fatalf("invalid replay taskKey %q must mark corrupt & close gate: corrupt=%d gate=%+v", badTK, corrupt, st.Gate)
			}
		})
	}
	for _, kind := range []string{"missing-predecessor", "cross-task-predecessor"} {
		t.Run("replay-supersedes-"+kind, func(t *testing.T) {
			dir := t.TempDir()
			evOne, _, _ := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: "one", RunID: "r1", Status: "completed", RecordedAt: ts1,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
			}, "rev", "drv", "mdl")
			_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: "two", RunID: "r1", Status: "completed", RecordedAt: ts1,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
			}, "rev", "drv", "mdl")
			_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: "three", RunID: "r1", Status: "completed", RecordedAt: ts1,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl")
			_, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: "three", RunID: "r1", Status: "completed", RecordedAt: ts3, Supersede: true,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
			}, "rev", "drv", "mdl")
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(filepath.Join(dir, eventsV2Name))
			lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
			if kind == "missing-predecessor" {
				lines = append(lines[:2], lines[3:]...)
			} else {
				var last LedgerEvent
				_ = json.Unmarshal([]byte(lines[len(lines)-1]), &last)
				last.SupersedesEventID = evOne.EventID
				enc, _ := marshalJSONNoEscape(last)
				lines[len(lines)-1] = string(enc)
			}
			_ = os.WriteFile(filepath.Join(dir, eventsV2Name), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
			evs, corrupt, _ := readLedgerEvents(dir, loaded)
			two := 2
			st := ComputeLedgerState(loaded, evs, corrupt, "proj", &two)
			if corrupt == 0 || st.Gate.ProposalAllowed {
				t.Fatalf("supersedes damage %s must mark corrupt & close gate: corrupt=%d gate=%+v", kind, corrupt, st.Gate)
			}
		})
	}

	// 5. P1-E: Strict v1_migration constraints reject migrated finding_reopened, wrong runId, and missing frozen scorer.
	for _, kind := range []string{"reopen-instead-of-merge", "wrong-run", "missing-score"} {
		t.Run("v1-migration-damage-"+kind, func(t *testing.T) {
			dir := t.TempDir()
			line := v1Fixture
			if kind == "reopen-instead-of-merge" {
				line = strings.Replace(line, `"resolved":false`, `"resolved":true`, 1)
			}
			_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(line+"\n"), 0o600)
			if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(filepath.Join(dir, eventsV2Name))
			lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
			var last LedgerEvent
			_ = json.Unmarshal([]byte(lines[len(lines)-1]), &last)
			switch kind {
			case "reopen-instead-of-merge":
				last.Event = "finding_reopened"
			case "wrong-run":
				last.Task.RunID = "run"
			case "missing-score":
				delete(last.Scores, "efficiency")
			}
			enc, _ := marshalJSONNoEscape(last)
			lines[len(lines)-1] = string(enc)
			_ = os.WriteFile(filepath.Join(dir, eventsV2Name), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
			evs, corrupt, _ := readLedgerEvents(dir, loaded)
			two := 2
			st := ComputeLedgerState(loaded, evs, corrupt, "proj", &two)
			if corrupt == 0 || st.Gate.ProposalAllowed {
				t.Fatalf("v1_migration damage %s must mark corrupt & close gate: corrupt=%d gate=%+v", kind, corrupt, st.Gate)
			}
		})
	}
}

func TestRound8FinalRegressions(t *testing.T) {
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	const (
		tsBefore = "2026-12-11T10:00:00Z"
		tsMiddle = "2026-12-11T11:00:00Z"
		tsCutoff = "2026-12-11T12:00:00Z"
		tsAfter  = "2026-12-11T13:00:00Z"
		v1Base   = `{"timestamp":"2026-12-11T12:00:00Z","threadId":"old","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"cause"},"testQuality":{"label":"well_tested","score":1},"resolved":false}`
	)

	// 1. P1-D: og_pv, ogt_/ogvk. tokens, JSON array values under sensitive keys, parens before %74oken,
	// 4-level embedded JSON, excessive nesting fail-closed, AND safe [REDACTED] brackets.
	marker := "SyntheticMarkerValue1234567890abcd"
	for _, tc := range []struct {
		name, text string
		reject     bool
	}{
		{"safe-brackets", "https://example.invalid/?og_ticket=[REDACTED]&return_to=%2F", false},
		{"og-pv-cookie", "Cookie: og_pv=" + marker, true},
		{"ogt-token", "trace ogt_" + marker, true},
		{"ogvk-token", "trace ogvk.k1." + marker, true},
		{"url-values-array", `{"og_ticket":["` + marker + `"]}`, true},
		{"parens-then-encoded-token", "https://example.invalid/?filter=a(b)&%74oken=" + marker, true},
		{"deep-embedded-json", `{"request":{"context":{"details":{"header":"Cookie: og_gw=` + marker + `"}}}}`, true},
		{"excessive-nesting-fail-closed", strings.Repeat(`{"a":`, 40) + `"ok"` + strings.Repeat(`}`, 40), true},
	} {
		t.Run("r8-cred-"+tc.name, func(t *testing.T) {
			err := checkNoSecrets(tc.text)
			if (err != nil) != tc.reject {
				t.Fatalf("checkNoSecrets(%s) reject=%v got err=%v", tc.name, tc.reject, err)
			}
			// Also verify select-candidates redacts without leaking.
			threads := []T3ThreadSummary{{ProjectID: "proj", ThreadID: "c1", LatestRunID: "r1", Status: "completed", Title: tc.text, Link: tc.text}}
			inRaw, _ := json.Marshal(T3ThreadListInput{ProjectID: "proj", Threads: &threads})
			var out bytes.Buffer
			if serr := run([]string{"select-candidates", "--repo", repoRootForTest(t), "--ledger-dir", t.TempDir()}, bytes.NewReader(inRaw), &out); serr != nil {
				t.Fatalf("select-candidates failed: %v", serr)
			}
			if tc.reject && bytes.Contains(out.Bytes(), []byte(marker)) {
				t.Fatalf("select-candidates leaked marker for %s", tc.name)
			}
		})
	}

	// 2. P1-D: Duplicate JSON object member in V1 line cannot mask earlier secret from backup.
	dupDir := t.TempDir()
	dupLine := strings.Replace(v1Base, `"score":0.4`, `"score":0.4,"reason":"Cookie: og_gw=dup_secret_val","reason":"safe"`, 1)
	_ = os.WriteFile(filepath.Join(dupDir, v1ScoresName), []byte(dupLine+"\n"), 0o600)
	if _, derr := MigrateV1Ledger(loaded, dupDir, "proj", true); derr == nil {
		t.Fatalf("dry-run V1 migration must reject duplicate JSON keys")
	}
	if _, rerr := MigrateV1Ledger(loaded, dupDir, "proj", false); rerr == nil {
		t.Fatalf("real V1 migration must reject duplicate JSON keys")
	}
	if backups, _ := filepath.Glob(filepath.Join(dupDir, "opengent-scores.v1.backup-*.jsonl")); len(backups) != 0 {
		t.Fatalf("rejected duplicate-key V1 migration must not write backup")
	}

	// 3. P1-E: Mutating v1_migration recordedAt away from finishedAt marks corrupt and blocks replay/scoring.
	wmDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(wmDir, v1ScoresName), []byte(v1Base+"\n"), 0o600)
	if _, err := MigrateV1Ledger(loaded, wmDir, "proj", false); err != nil {
		t.Fatal(err)
	}
	rawWM, _ := os.ReadFile(filepath.Join(wmDir, eventsV2Name))
	var wmEv LedgerEvent
	_ = json.Unmarshal(bytes.TrimSpace(rawWM), &wmEv)
	wmEv.RecordedAt = tsBefore
	encWM, _ := marshalJSONNoEscape(wmEv)
	_ = os.WriteFile(filepath.Join(wmDir, eventsV2Name), append(encWM, '\n'), 0o600)
	if _, derr := MigrateV1Ledger(loaded, wmDir, "proj", true); derr == nil {
		t.Fatalf("tampered v1 recordedAt must fail dry-run replay")
	}
	evsWM, corruptWM, _ := readLedgerEvents(wmDir, loaded)
	one := 1
	stWM := ComputeLedgerState(loaded, evsWM, corruptWM, "proj", &one)
	if corruptWM == 0 || stWM.Gate.ProposalAllowed {
		t.Fatalf("tampered v1 recordedAt must mark corrupt & close gate: corrupt=%d", corruptWM)
	}

	// 4. P1-E: Conflicting task_scored revision requires explicit supersedesEventId matching revised scorer (not empty or another scorer).
	for _, mode := range []string{"missing", "wrong-scorer"} {
		t.Run("r8-supersede-"+mode, func(t *testing.T) {
			sDir := t.TempDir()
			for _, th := range []string{"one", "two"} {
				_, _, _ = RecordJudgeScores(loaded, sDir, JudgeInput{
					ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "completed", RecordedAt: tsBefore,
					Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
				}, "rev", "drv", "mdl")
			}
			_, _, _ = RecordJudgeScores(loaded, sDir, JudgeInput{
				ProjectID: "proj", RootThreadID: "three", RunID: "r1", Status: "completed", RecordedAt: tsBefore,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl")
			otherEv, _, err := RecordJudgeScores(loaded, sDir, JudgeInput{
				ProjectID: "proj", RootThreadID: "three", RunID: "r1", Status: "completed", RecordedAt: tsMiddle,
				Judgments: map[string]JudgeScoreItem{"test-quality": {Label: "well_tested", Category: "pass"}},
			}, "rev", "drv", "mdl")
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = RecordJudgeScores(loaded, sDir, JudgeInput{
				ProjectID: "proj", RootThreadID: "three", RunID: "r1", Status: "completed", RecordedAt: tsAfter, Supersede: true,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
			}, "rev", "drv", "mdl")
			if err != nil {
				t.Fatal(err)
			}
			rawS, _ := os.ReadFile(filepath.Join(sDir, eventsV2Name))
			linesS := strings.Split(strings.TrimSuffix(string(rawS), "\n"), "\n")
			var lastS LedgerEvent
			_ = json.Unmarshal([]byte(linesS[len(linesS)-1]), &lastS)
			if mode == "missing" {
				lastS.SupersedesEventID = ""
			} else {
				lastS.SupersedesEventID = otherEv.EventID
			}
			encS, _ := marshalJSONNoEscape(lastS)
			linesS[len(linesS)-1] = string(encS)
			_ = os.WriteFile(filepath.Join(sDir, eventsV2Name), []byte(strings.Join(linesS, "\n")+"\n"), 0o600)
			evsS, corruptS, _ := readLedgerEvents(sDir, loaded)
			three := 3
			stS := ComputeLedgerState(loaded, evsS, corruptS, "proj", &three)
			if corruptS == 0 || stS.Gate.ProposalAllowed {
				t.Fatalf("supersession damage %s must mark corrupt & close gate: corrupt=%d gate=%+v", mode, corruptS, stS.Gate)
			}
		})
	}

	// 5. P1-E: Removing finding.refType on migrated PR/commit event must mark corrupt.
	rtDir := t.TempDir()
	v1PR := strings.Replace(v1Base, `"resolved":false`, `"resolved":true,"prUrl":"https://github.com/org/repo/pull/1"`, 1)
	_ = os.WriteFile(filepath.Join(rtDir, v1ScoresName), []byte(v1PR+"\n"), 0o600)
	if _, err := MigrateV1Ledger(loaded, rtDir, "proj", false); err != nil {
		t.Fatal(err)
	}
	rawRT, _ := os.ReadFile(filepath.Join(rtDir, eventsV2Name))
	linesRT := strings.Split(strings.TrimSuffix(string(rawRT), "\n"), "\n")
	var lastRT LedgerEvent
	_ = json.Unmarshal([]byte(linesRT[len(linesRT)-1]), &lastRT)
	lastRT.Finding.RefType = ""
	encRT, _ := marshalJSONNoEscape(lastRT)
	linesRT[len(linesRT)-1] = string(encRT)
	_ = os.WriteFile(filepath.Join(rtDir, eventsV2Name), []byte(strings.Join(linesRT, "\n")+"\n"), 0o600)
	if _, corruptRT, _ := readLedgerEvents(rtDir, loaded); corruptRT == 0 {
		t.Fatalf("missing finding.refType on migrated pr_opened must mark corrupt")
	}

	// 6. P1-B: Ambiguous short commit SHA in V1 migration must be deterministically rejected regardless of order.
	prefix := "https://github.com/org/repo/commit/1234567"
	makeLine := func(th, u string) string {
		l := strings.Replace(v1Base, `"threadId":"old"`, `"threadId":"`+th+`"`, 1)
		return strings.Replace(l, `"resolved":false`, `"resolved":true,"prUrl":"`+u+`"`, 1)
	}
	for _, shortFirst := range []bool{false, true} {
		ambDir := t.TempDir()
		var rows []string
		if shortFirst {
			rows = append(rows, makeLine("short", prefix))
		}
		for _, ch := range []string{"a", "b", "c", "d"} {
			rows = append(rows, makeLine("full-"+ch, prefix+strings.Repeat(ch, 33)))
		}
		if !shortFirst {
			rows = append(rows, makeLine("short", prefix))
		}
		_ = os.WriteFile(filepath.Join(ambDir, v1ScoresName), []byte(strings.Join(rows, "\n")+"\n"), 0o600)
		_, ambErr := MigrateV1Ledger(loaded, ambDir, "proj", true)
		if ambErr == nil || !strings.Contains(strings.ToLower(ambErr.Error()), "ambig") {
			t.Fatalf("shortFirst=%v must deterministically reject ambiguous short SHA, got: %v", shortFirst, ambErr)
		}
	}
	_ = tsCutoff
}

func TestRound9FinalRegressions(t *testing.T) {
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	const (
		tsBefore = "2026-12-11T10:00:00Z"
		tsMiddle = "2026-12-11T11:00:00Z"
		tsAfter  = "2026-12-11T13:00:00Z"
		tsEnd    = "2026-12-11T14:00:00Z"
		v1Base   = `{"timestamp":"2026-12-11T12:00:00Z","threadId":"old","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"cause"},"testQuality":{"label":"well_tested","score":1},"resolved":false}`
	)

	// 1. P1-D: Platform tokens (ogps2.), AWS/provider compound keys, serialized http.Cookie{Name:og_pv},
	// and apostrophe query value followed by encoded token are all rejected across checkNoSecrets/select-candidates/V1.
	marker := strings.Repeat("TestOnly", 5)
	for _, tc := range []struct {
		name, text string
		reject     bool
	}{
		{"plugin-session", "session ogps2.eyJ0IjoiZGVtbyJ9.zzzzzzzzzzzzzzzzzzzzzz", true},
		{"aws-secret-env", "AWS_SECRET_ACCESS_KEY=" + marker, true},
		{"aws-secret-json", `{"secret_access_key":"` + marker + `"}`, true},
		{"aws-header-array", `{"X-Amz-Security-Token":["` + marker + `"]}`, true},
		{"anthropic-env", `{"ANTHROPIC_AUTH_TOKEN":"` + marker + `"}`, true},
		{"http-cookie-og-pv", `{"Name":"og_pv","Value":"` + marker + `","Path":"/"}`, true},
		{"http-cookie-redacted", `{"Name":"og_pv","Value":"REDACTED","Path":"/"}`, false},
		{"query-apostrophe", "https://example.invalid/list?filter=O'Connor&%74oken=" + marker, true},
		{"benign-tokens-plural", "prompt_tokens=500 completion_tokens=200", false},
	} {
		t.Run("r9-secret-"+tc.name, func(t *testing.T) {
			if (checkNoSecrets(tc.text) != nil) != tc.reject {
				t.Fatalf("checkNoSecrets(%s) reject=%v mismatch", tc.name, tc.reject)
			}
		})
	}

	// 2. P1-E: Order-independent V1 watermark blocks live-before-migration overlap and tampered/missing live finishedAt.
	for _, mode := range []string{"live-before-migration", "damaged-finished-at", "missing-finished-at"} {
		t.Run("r9-watermark-"+mode, func(t *testing.T) {
			dir := t.TempDir()
			hist := JudgeInput{
				ProjectID: "proj", RootThreadID: "old", RunID: "run", Status: "completed",
				RecordedAt: tsAfter, TaskFinishedAt: tsMiddle,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
			}
			if mode == "live-before-migration" {
				if _, _, err := RecordJudgeScores(loaded, dir, hist, "rev", "drv", "mdl"); err != nil {
					t.Fatal(err)
				}
				_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Base+"\n"), 0o600)
				if _, derr := MigrateV1Ledger(loaded, dir, "proj", true); derr == nil {
					t.Fatalf("dry-run migration must reject overlap with existing live task <= cutoff")
				}
				if _, merr := MigrateV1Ledger(loaded, dir, "proj", false); merr == nil {
					t.Fatalf("real migration must reject overlap with existing live task <= cutoff")
				}
				return
			}
			_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Base+"\n"), 0o600)
			if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
				t.Fatal(err)
			}
			newer := hist
			newer.TaskFinishedAt = tsAfter
			if _, _, err := RecordJudgeScores(loaded, dir, newer, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(filepath.Join(dir, eventsV2Name))
			lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
			var last LedgerEvent
			_ = json.Unmarshal([]byte(lines[len(lines)-1]), &last)
			if mode == "damaged-finished-at" {
				last.Task.FinishedAt = tsMiddle
			} else {
				last.Task.FinishedAt = ""
			}
			enc, _ := marshalJSONNoEscape(last)
			lines[len(lines)-1] = string(enc)
			_ = os.WriteFile(filepath.Join(dir, eventsV2Name), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
			evs, corrupt, _ := readLedgerEvents(dir, loaded)
			one := 1
			st := ComputeLedgerState(loaded, evs, corrupt, "proj", &one)
			if corrupt == 0 || st.Gate.ProposalAllowed {
				t.Fatalf("%s must mark corrupt & close gate: corrupt=%d", mode, corrupt)
			}
		})
	}

	// 3. P1-E: Duplicate projectId in V1 state.json must be rejected without creating backup or events.
	stDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(stDir, v1ScoresName), []byte(v1Base+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(stDir, v1StateName), []byte(`{"projectId":"proj","projectId":"other"}`), 0o600)
	if _, derr := MigrateV1Ledger(loaded, stDir, "", true); derr == nil {
		t.Fatalf("duplicate projectId in state.json must fail dry-run")
	}
	if _, merr := MigrateV1Ledger(loaded, stDir, "", false); merr == nil {
		t.Fatalf("duplicate projectId in state.json must fail real migration")
	}
	if backups, _ := filepath.Glob(filepath.Join(stDir, "opengent-scores.v1.backup-*.jsonl")); len(backups) != 0 {
		t.Fatalf("rejected duplicate state.json must not write backup")
	}

	// 4. P1-E: Split-predecessor multi-dimension revision splits cleanly by predecessor and catches tampering/deletion!
	splitDir := t.TempDir()
	_, _, _ = RecordJudgeScores(loaded, splitDir, JudgeInput{
		ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed", RecordedAt: tsBefore,
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
	}, "rev", "drv", "mdl")
	tqEv, _, err := RecordJudgeScores(loaded, splitDir, JudgeInput{
		ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed", RecordedAt: tsMiddle,
		Judgments: map[string]JudgeScoreItem{"test-quality": {Label: "well_tested", Category: "pass"}},
	}, "rev", "drv", "mdl")
	if err != nil {
		t.Fatal(err)
	}
	written, stSplit, err := RecordJudgeScores(loaded, splitDir, JudgeInput{
		ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed", RecordedAt: tsAfter, Supersede: true,
		Judgments: map[string]JudgeScoreItem{
			"efficiency":   {Label: "mostly_inefficient", Category: "cause"},
			"test-quality": {Label: "well_tested", Category: "pass", Summary: "Updated evidence"},
		},
	}, "rev", "drv", "mdl")
	if err != nil || written.SupersedesEventID != tqEv.EventID || stSplit.TotalEvents != 4 {
		t.Fatalf("split-predecessor revision must emit per-predecessor events cleanly: err=%v total=%d sup=%s want=%s", err, stSplit.TotalEvents, written.SupersedesEventID, tqEv.EventID)
	}
	// Deleting the first predecessor event (row 0) must mark the ledger corrupt!
	rawSplit, _ := os.ReadFile(filepath.Join(splitDir, eventsV2Name))
	splitLines := strings.Split(strings.TrimSuffix(string(rawSplit), "\n"), "\n")
	_ = os.WriteFile(filepath.Join(splitDir, eventsV2Name), []byte(strings.Join(splitLines[1:], "\n")+"\n"), 0o600)
	if _, corruptSplit, _ := readLedgerEvents(splitDir, loaded); corruptSplit == 0 {
		t.Fatalf("deleting first predecessor of split revision must mark ledger corrupt")
	}

	// 5. P1-B: Unified 3-state ref resolver rejects ambiguous short SHA in verification, reopen, and replay!
	ambDir := t.TempDir()
	shortRef := "https://example.invalid/owner/repo/commit/1234567"
	refA := shortRef + strings.Repeat("a", 33)
	refB := shortRef + strings.Repeat("b", 33)
	mkV1 := func(th, u string) string {
		s := strings.Replace(v1Base, `"threadId":"old"`, `"threadId":"`+th+`"`, 1)
		return strings.Replace(s, `"resolved":false`, `"resolved":true,"prUrl":"`+u+`"`, 1)
	}
	_ = os.WriteFile(filepath.Join(ambDir, v1ScoresName), []byte(mkV1("o1", refA)+"\n"+mkV1("o2", refB)+"\n"), 0o600)
	if _, err := MigrateV1Ledger(loaded, ambDir, "proj", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RecordFindingTransition(loaded, ambDir, FindingInput{
		ProjectID: "proj", RecordedAt: tsEnd, Event: "verification_completed",
		Finding: LedgerFinding{Category: "cause", RefURL: shortRef},
	}); err == nil {
		t.Fatalf("verification_completed must reject ambiguous short commit SHA")
	}
	if _, _, err := RecordFindingTransition(loaded, ambDir, FindingInput{
		ProjectID: "proj", RecordedAt: tsEnd, Event: "finding_reopened",
		Finding: LedgerFinding{Category: "cause", RefURL: shortRef},
	}); err == nil {
		t.Fatalf("finding_reopened must reject ambiguous short commit SHA")
	}

	// 6. P2: Nested query scanning must scale linearly O(d), not exponentially O(2^d)!
	nestedURL := "https://example.invalid/end?ok=1"
	for range 12 {
		nestedURL = "https://example.invalid/r?next=" + nestedURL
	}
	budget := maxSecretScanOps
	if err := checkNoSecretsDepthBudget(nestedURL, 0, &budget); err != nil {
		t.Fatalf("benign depth-12 nested query must succeed cleanly: %v", err)
	}
	opsUsed := maxSecretScanOps - budget
	if opsUsed > 64 {
		t.Fatalf("nested query depth-12 used %d scan ops (expected linear <= 64, not exponential 2^12)", opsUsed)
	}
}

func TestRound10FinalRegressions(t *testing.T) {
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	const (
		tsBefore = "2026-12-11T10:00:00Z"
		tsMiddle = "2026-12-11T11:00:00Z"
		tsAfter  = "2026-12-11T13:00:00Z"
		tsEnd    = "2026-12-11T14:00:00Z"
		v1Base   = `{"timestamp":"2026-12-11T12:00:00Z","threadId":"old","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"cause"},"testQuality":{"label":"well_tested","score":1},"resolved":false}`
	)

	// 1. P1-01: Global merged select-candidates with 50+ rows succeeds without exhausting per-candidate scan budget.
	rows := make([]T3ThreadSummary, 60)
	for i := range rows {
		rows[i] = T3ThreadSummary{
			ThreadID: fmt.Sprintf("cand-%d", i), Status: "completed", LatestRunID: "r1",
			UpdatedAt: tsAfter, Title: "routine change", Link: fmt.Sprintf("https://example.invalid/t/%d", i),
		}
	}
	inRaw, _ := json.Marshal(T3ThreadListInput{ProjectID: "proj", Threads: &rows})
	var selOut bytes.Buffer
	if err := run([]string{"select-candidates", "--repo", repoRootForTest(t), "--ledger-dir", t.TempDir()}, bytes.NewReader(inRaw), &selOut); err != nil {
		t.Fatalf("select-candidates with 60 rows must succeed: %v", err)
	}
	var selRes CandidateSelectionResult
	if err := json.Unmarshal(selOut.Bytes(), &selRes); err != nil || selRes.SelectedCount != 20 || selRes.DeferredCount != 40 {
		t.Fatalf("unexpected 60-row selection result: err=%v res=%+v", err, selRes)
	}

	// 2. P1-02: X-Hub-Signature-256, SPA hash-route query, ?key=, and log-prefixed JSON Cookie/Env objects are blocked.
	marker := strings.Repeat("a1", 32)
	for _, tc := range []struct{ name, text string }{
		{"hub-sig", "X-Hub-Signature-256: sha256=" + marker},
		{"hub-sig-json", `{"X-Hub-Signature-256":["sha256=` + marker + `"]}`},
		{"hash-route-query", "https://example.invalid/#/callback?%74oken=" + marker},
		{"provider-key-query", "https://example.invalid/endpoint?key=" + marker},
		{"prefixed-cookie-json", `debug: {"Name":"og_pv","Value":"` + marker + `","Path":"/"}`},
		{"prefixed-env-json", `config: {"name":"ANTHROPIC_AUTH_TOKEN","value":"` + marker + `"}`},
	} {
		t.Run("r10-cred-"+tc.name, func(t *testing.T) {
			if checkNoSecrets(tc.text) == nil {
				t.Fatalf("checkNoSecrets must reject %s", tc.name)
			}
		})
	}

	// 3. P1-03: Prior short SHA followed by V1 migration with two distinct full SHAs sharing that prefix must fail.
	shortDir := t.TempDir()
	shortRef := "https://example.invalid/owner/repo/commit/1234567"
	refA := shortRef + strings.Repeat("a", 33)
	refB := shortRef + strings.Repeat("b", 33)
	_, _, _ = RecordJudgeScores(loaded, shortDir, JudgeInput{
		ProjectID: "proj", RootThreadID: "recent", RunID: "r1", Status: "completed", RecordedAt: tsAfter,
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
	}, "rev", "drv", "mdl")
	if _, _, err := RecordFindingTransition(loaded, shortDir, FindingInput{
		ProjectID: "proj", RecordedAt: tsEnd, Event: "pr_merged",
		Finding: LedgerFinding{Category: "cause", RefURL: shortRef, RefType: "commit"},
	}); err != nil {
		t.Fatal(err)
	}
	mkV1 := func(th, u string) string {
		s := strings.Replace(v1Base, `"threadId":"old"`, `"threadId":"`+th+`"`, 1)
		return strings.Replace(s, `"resolved":false`, `"resolved":true,"prUrl":"`+u+`"`, 1)
	}
	_ = os.WriteFile(filepath.Join(shortDir, v1ScoresName), []byte(mkV1("o1", refA)+"\n"+mkV1("o2", refB)+"\n"), 0o600)
	if _, derr := MigrateV1Ledger(loaded, shortDir, "proj", true); derr == nil {
		t.Fatalf("prior short SHA + two full SHAs sharing prefix must fail dry-run")
	}
	if _, merr := MigrateV1Ledger(loaded, shortDir, "proj", false); merr == nil {
		t.Fatalf("prior short SHA + two full SHAs sharing prefix must fail migration")
	}

	// 4. P1-04: Case-insensitive duplicate projectId/projectID in V1 state.json must be rejected.
	caseDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(caseDir, v1ScoresName), []byte(v1Base+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(caseDir, v1StateName), []byte(`{"projectId":"proj","projectID":"different"}`), 0o600)
	if _, derr := MigrateV1Ledger(loaded, caseDir, "", true); derr == nil {
		t.Fatalf("case-folded duplicate projectId/projectID must fail dry-run")
	}
	if _, merr := MigrateV1Ledger(loaded, caseDir, "", false); merr == nil {
		t.Fatalf("case-folded duplicate projectId/projectID must fail migration")
	}

	// 5. P1-05: Deleting finishedAt on a live revision of a V1-migrated thread must mark corrupt on replay.
	revDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(revDir, v1ScoresName), []byte(v1Base+"\n"), 0o600)
	if _, err := MigrateV1Ledger(loaded, revDir, "proj", false); err != nil {
		t.Fatal(err)
	}
	_, _, err = RecordJudgeScores(loaded, revDir, JudgeInput{
		ProjectID: "proj", RootThreadID: "old", RunID: "r1", Status: "completed", RecordedAt: tsAfter, TaskFinishedAt: tsAfter,
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
	}, "rev", "drv", "mdl")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = RecordJudgeScores(loaded, revDir, JudgeInput{
		ProjectID: "proj", RootThreadID: "old", RunID: "r1", Status: "completed", RecordedAt: tsEnd, TaskFinishedAt: tsAfter, Supersede: true,
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
	}, "rev", "drv", "mdl")
	if err != nil {
		t.Fatal(err)
	}
	rawRev, _ := os.ReadFile(filepath.Join(revDir, eventsV2Name))
	revLines := strings.Split(strings.TrimSuffix(string(rawRev), "\n"), "\n")
	var lastRev LedgerEvent
	_ = json.Unmarshal([]byte(revLines[len(revLines)-1]), &lastRev)
	lastRev.Task.FinishedAt = ""
	encRev, _ := marshalJSONNoEscape(lastRev)
	revLines[len(revLines)-1] = string(encRev)
	_ = os.WriteFile(filepath.Join(revDir, eventsV2Name), []byte(strings.Join(revLines, "\n")+"\n"), 0o600)
	if _, corruptRev, _ := readLedgerEvents(revDir, loaded); corruptRev == 0 {
		t.Fatalf("live revision of V1 thread with missing finishedAt must mark corrupt on replay")
	}

	// 6. P1-06: Injecting an unchanged scorer from a different predecessor into a revision event must mark corrupt.
	mixDir := t.TempDir()
	effEv, _, _ := RecordJudgeScores(loaded, mixDir, JudgeInput{
		ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed", RecordedAt: tsBefore,
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
	}, "rev", "drv", "mdl")
	_, _, _ = RecordJudgeScores(loaded, mixDir, JudgeInput{
		ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed", RecordedAt: tsMiddle,
		Judgments: map[string]JudgeScoreItem{"test-quality": {Label: "well_tested", Category: "pass"}},
	}, "rev", "drv", "mdl")
	_, _, err = RecordJudgeScores(loaded, mixDir, JudgeInput{
		ProjectID: "proj", RootThreadID: "th", RunID: "r1", Status: "completed", RecordedAt: tsEnd, Supersede: true,
		Judgments: map[string]JudgeScoreItem{
			"efficiency":   {Label: "highly_efficient", Category: "pass"},
			"test-quality": {Label: "missing_or_partial_coverage", Category: "cause"},
		},
	}, "rev", "drv", "mdl")
	if err != nil {
		t.Fatal(err)
	}
	rawMix, _ := os.ReadFile(filepath.Join(mixDir, eventsV2Name))
	mixLines := strings.Split(strings.TrimSuffix(string(rawMix), "\n"), "\n")
	var lastMix LedgerEvent
	_ = json.Unmarshal([]byte(mixLines[len(mixLines)-1]), &lastMix)
	lastMix.Scores["efficiency"] = effEv.Scores["efficiency"]
	encMix, _ := marshalJSONNoEscape(lastMix)
	mixLines[len(mixLines)-1] = string(encMix)
	_ = os.WriteFile(filepath.Join(mixDir, eventsV2Name), []byte(strings.Join(mixLines, "\n")+"\n"), 0o600)
	if _, corruptMix, _ := readLedgerEvents(mixDir, loaded); corruptMix == 0 {
		t.Fatalf("unchanged overlapped scorer pointing to different predecessor must mark corrupt")
	}
}

func TestRound11FinalRegressions(t *testing.T) {
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	const (
		tsBefore = "2026-12-11T10:00:00Z"
		tsMiddle = "2026-12-11T11:00:00Z"
		tsAfter  = "2026-12-11T13:00:00Z"
		tsEnd    = "2026-12-11T14:00:00Z"
		v1Base   = `{"timestamp":"2026-12-11T12:00:00Z","threadId":"old","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"cause"},"testQuality":{"label":"well_tested","score":1},"resolved":false}`
	)

	// 1. P1-02: X-Management-Key header/JSON and slog.TextHandler escaped cookie JSON are rejected.
	marker := strings.Repeat("sampleOnly", 4)
	for _, tc := range []struct{ name, text string }{
		{"management-header", "X-Management-Key: " + marker},
		{"management-json", `{"X-Management-Key":["` + marker + `"]}`},
		{"slog-text-cookie", `time=2026-12-12T00:00:00Z level=INFO msg=sample cookie="{\"Name\":\"og_pv\",\"Value\":\"` + marker + `\"}"`},
	} {
		t.Run("r11-cred-"+tc.name, func(t *testing.T) {
			if checkNoSecrets(tc.text) == nil {
				t.Fatalf("checkNoSecrets must reject %s", tc.name)
			}
		})
	}

	// 2. P1-04: Unicode SimpleFold duplicate JSON keys (time\u017ftamp, \u017fupersede) are rejected.
	foldDir := t.TempDir()
	foldV1 := strings.Replace(v1Base, `"threadId":`, `"time\u017ftamp":"`+tsBefore+`","threadId":`, 1)
	_ = os.WriteFile(filepath.Join(foldDir, v1ScoresName), []byte(foldV1+"\n"), 0o600)
	if _, derr := MigrateV1Ledger(loaded, foldDir, "proj", true); derr == nil {
		t.Fatalf("Unicode folded duplicate key time\\u017ftamp must fail dry-run migration")
	}
	supDir := t.TempDir()
	rawSup := `{"projectId":"proj","rootThreadId":"th","runId":"r1","status":"completed","recordedAt":"` + tsAfter + `","judgments":{"efficiency":{"label":"mostly_inefficient","category":"cause"}},"supersede":false,"\u017fupersede":true}`
	var supOut bytes.Buffer
	if serr := run([]string{"score-record", "--repo", repoRootForTest(t), "--ledger-dir", supDir, "--judge-driver", "drv", "--judge-model", "mdl"}, strings.NewReader(rawSup), &supOut); serr == nil {
		t.Fatalf("Unicode folded duplicate key \\u017fupersede must fail score-record")
	}

	// 3. P1-03: Short SHA merge -> full SHA A verification -> conflicting sibling full SHA B reopen is rejected on write & replay.
	shortRef := "https://example.invalid/owner/repo/commit/1234567"
	refA := shortRef + strings.Repeat("a", 33)
	refB := shortRef + strings.Repeat("b", 33)
	lifeDir := t.TempDir()
	for _, th := range []string{"a1", "a2", "a3"} {
		_, _, _ = RecordJudgeScores(loaded, lifeDir, JudgeInput{
			ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "completed", RecordedAt: tsBefore,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl")
	}
	if _, _, err := RecordFindingTransition(loaded, lifeDir, FindingInput{
		ProjectID: "proj", RecordedAt: tsMiddle, Event: "pr_merged",
		Finding: LedgerFinding{Category: "cause", RefType: "commit", RefURL: shortRef},
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		if _, _, err := RecordJudgeScores(loaded, lifeDir, JudgeInput{
			ProjectID: "proj", RootThreadID: fmt.Sprintf("post-sha-%d", i), RunID: "r1", Status: "completed",
			RecordedAt: tsAfter, TaskFinishedAt: tsAfter,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := RecordFindingTransition(loaded, lifeDir, FindingInput{
		ProjectID: "proj", RecordedAt: tsAfter, Event: "verification_completed",
		Finding: LedgerFinding{Category: "cause", RefType: "commit", RefURL: refA},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RecordFindingTransition(loaded, lifeDir, FindingInput{
		ProjectID: "proj", RecordedAt: tsEnd, Event: "finding_reopened",
		Finding: LedgerFinding{Category: "cause", RefType: "commit", RefURL: refB},
	}); err == nil {
		t.Fatalf("conflicting full SHA B must not reopen commit refined to full SHA A")
	}
	// Reopening with matching full SHA A succeeds, and mutating on disk to refB marks corrupt!
	if _, _, err := RecordFindingTransition(loaded, lifeDir, FindingInput{
		ProjectID: "proj", RecordedAt: tsEnd, Event: "finding_reopened",
		Finding: LedgerFinding{Category: "cause", RefType: "commit", RefURL: refA},
	}); err != nil {
		t.Fatal(err)
	}
	rawLife, _ := os.ReadFile(filepath.Join(lifeDir, eventsV2Name))
	lifeLines := strings.Split(strings.TrimSuffix(string(rawLife), "\n"), "\n")
	var lastLife LedgerEvent
	_ = json.Unmarshal([]byte(lifeLines[len(lifeLines)-1]), &lastLife)
	lastLife.Finding.RefURL = refB
	encLife, _ := marshalJSONNoEscape(lastLife)
	lifeLines[len(lifeLines)-1] = string(encLife)
	_ = os.WriteFile(filepath.Join(lifeDir, eventsV2Name), []byte(strings.Join(lifeLines, "\n")+"\n"), 0o600)
	if _, corruptLife, _ := readLedgerEvents(lifeDir, loaded); corruptLife == 0 {
		t.Fatalf("mutating finding_reopened to conflicting full SHA B must mark ledger corrupt")
	}

	// 4. P1-04: select-candidates rejects case-folded duplicate keys in candidate rows (projectId/projectID, scheduledTaskId/scheduledTaskID).
	for _, member := range []string{
		`"projectId":"other","projectID":"proj"`,
		`"scheduledTaskId":"scheduled-task:b474e089-2766-4544-8cde-aa107c24ead7","scheduledTaskID":""`,
	} {
		rawCand := `{"projectId":"proj","threads":[{"threadId":"one","latestRunId":"run","status":"completed",` + member + `}]}`
		var out bytes.Buffer
		if err := run([]string{"select-candidates", "--repo", repoRootForTest(t), "--ledger-dir", t.TempDir(), "--project-id", "proj"}, strings.NewReader(rawCand), &out); err == nil {
			t.Fatalf("select-candidates must reject duplicate/case-folded keys: %s", member)
		}
	}
}

func TestRound12FinalRegressions(t *testing.T) {
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatal(err)
	}

	// 1. P1-01: OpenGent pairing credentials (pairing_credential, pairing.credential, slog escaped JSON) rejected across all boundaries,
	// while [REDACTED] controls stay accepted!
	marker := strings.Repeat("Q7R", 4)
	asSlog := func(key, val string) string {
		var buf bytes.Buffer
		slog.New(slog.NewTextHandler(&buf, nil)).Info("pairing", key, val)
		return buf.String()
	}
	issueJSON := func(val string) string {
		b, _ := json.Marshal(map[string]any{
			"ok": true,
			"pairing": map[string]any{
				"id":         "p1",
				"credential": val,
				"scopes":     []string{},
				"expiresAt":  "2026-12-12T00:00:00Z",
			},
		})
		return string(b)
	}
	for _, okSample := range []string{
		`{"pairing_credential":"[REDACTED]"}`,
		issueJSON("[REDACTED]"),
		asSlog("result", issueJSON("[REDACTED]")),
	} {
		if err := checkNoSecrets(okSample); err != nil {
			t.Fatalf("redacted pairing control must be accepted: %s (%v)", okSample, err)
		}
	}
	for _, tc := range []struct{ name, text string }{
		{"pairing_credential", `{"pairing_credential":"` + marker + `"}`},
		{"pairing_response", issueJSON(marker)},
		{"pairing_slog", asSlog("result", issueJSON(marker))},
		{"pairing_code", `{"pairing_code":"` + marker + `"}`},
	} {
		if err := checkNoSecrets(tc.text); err == nil {
			t.Fatalf("checkNoSecrets must reject %s", tc.name)
		}
		sDir := t.TempDir()
		if _, _, err := RecordJudgeScores(loaded, sDir, JudgeInput{
			ProjectID: "proj", RootThreadID: "t1", RunID: "r1", Status: "completed", RecordedAt: "2026-12-11T12:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause", Summary: tc.text}},
		}, "rev", "drv", "mdl"); err == nil {
			t.Fatalf("score-record must reject %s", tc.name)
		}
		var candOut bytes.Buffer
		rawCand, _ := json.Marshal(T3ThreadListInput{
			ProjectID: "proj",
			Threads:   &[]T3ThreadSummary{{ThreadID: "t1", Title: tc.text, LatestRunID: "r1", Status: "completed"}},
		})
		if err := run([]string{"select-candidates", "--repo", repoRootForTest(t), "--ledger-dir", t.TempDir(), "--project-id", "proj"}, bytes.NewReader(rawCand), &candOut); err != nil {
			t.Fatalf("select-candidates %s: %v", tc.name, err)
		}
		if bytes.Contains(candOut.Bytes(), []byte(marker)) {
			t.Fatalf("select-candidates leaked %s marker", tc.name)
		}
	}

	// 2. P1-02: Delayed overnight scoring of a pre-merge task must NOT falsely reopen a monitoring finding,
	// whereas a post-merge task MUST reopen and block verification_completed.
	for _, tc := range []struct {
		name       string
		finishedAt string
		wantStatus string
		wantVerify bool
	}{
		{"pre_merge_deferred", "2026-12-11T11:00:00Z", "monitoring", true},
		{"post_merge_control", "2026-12-11T13:00:00Z", "reopened", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rec := func(th, fin, recAt string, pass bool) {
				eff := JudgeScoreItem{Label: "mostly_inefficient", Category: "cause"}
				if pass {
					eff = JudgeScoreItem{Label: "mostly_efficient", Category: "pass"}
				}
				if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
					ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "completed",
					RecordedAt: recAt, TaskFinishedAt: fin,
					Judgments: map[string]JudgeScoreItem{
						"efficiency":   eff,
						"test-quality": {Label: "well_tested", Category: "pass"},
					},
				}, "rev", "drv", "mdl"); err != nil {
					t.Fatal(err)
				}
			}
			rec("first", "2026-12-11T10:00:00Z", "2026-12-11T10:00:00Z", false)
			ref := LedgerFinding{Category: "cause", RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/23"}
			if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{ProjectID: "proj", Event: "pr_opened", RecordedAt: "2026-12-11T11:00:00Z", Finding: ref}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T12:00:00Z", Finding: ref}); err != nil {
				t.Fatal(err)
			}
			rec("deferred", tc.finishedAt, "2026-12-11T13:00:00Z", false)
			for i := range 20 {
				rec(fmt.Sprintf("clean-%d", i), "2026-12-11T13:30:00Z", "2026-12-11T13:40:00Z", true)
			}
			evs, corrupt, err := readLedgerEvents(dir, loaded)
			if err != nil || corrupt != 0 {
				t.Fatalf("readLedgerEvents: err=%v corrupt=%d", err, corrupt)
			}
			nt := 21
			st := ComputeLedgerState(loaded, evs, corrupt, "proj", &nt)
			obs := st.Findings["cause"]
			if obs.Status != tc.wantStatus || obs.UnresolvedCount != 1 {
				t.Fatalf("want status=%s unresolved=1, got status=%s unresolved=%d", tc.wantStatus, obs.Status, obs.UnresolvedCount)
			}
			_, _, verErr := RecordFindingTransition(loaded, dir, FindingInput{ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T14:00:00Z", Finding: ref})
			if (verErr == nil) != tc.wantVerify {
				t.Fatalf("verification_completed wantOK=%v got err=%v", tc.wantVerify, verErr)
			}
		})
	}

	// 3. P2-01 & R16 P2-07: SelectCandidates enforces project scope across envelope projectId AND qualified thread:project:<P>:<id> prefixes.
	for _, tc := range []struct {
		name, cliProj, envProj, rowProj, prefix string
		wantErr                                 bool
	}{
		{"envelope_mismatch", "proj", "other", "", "", true},
		{"foreign_qualified_id", "", "proj", "", "thread:project:other:", false},
		{"conflicting_row_and_prefix", "proj", "proj", "proj", "thread:project:other:", false},
	} {
		rows := []T3ThreadSummary{{ThreadID: tc.prefix + "id-0", ProjectID: tc.rowProj, LatestRunID: "r1", Status: "completed"}}
		res, err := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: tc.envProj, Threads: &rows}, tc.cliProj, "")
		if tc.wantErr {
			if err == nil {
				t.Fatalf("%s: expected error for conflicting CLI/envelope projectId, got nil", tc.name)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: unexpected err %v", tc.name, err)
		}
		if res.SelectedCount != 0 {
			t.Fatalf("%s: expected 0 selected, got %d (%+v)", tc.name, res.SelectedCount, res.Selected)
		}
	}
	// Also verify direct score-record rejects mismatched thread:project:<other>: prefix!
	if _, _, err := RecordJudgeScores(loaded, t.TempDir(), JudgeInput{
		ProjectID: "proj", RootThreadID: "thread:project:other:id-0", RunID: "r1", Status: "completed", RecordedAt: "2026-12-11T12:00:00Z",
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
	}, "rev", "drv", "mdl"); err == nil {
		t.Fatalf("score-record must reject thread:project:other: under projectId=proj")
	}

	// 4. P2-02: validate-result rejects duplicate and Unicode-folded duplicate JSON keys.
	measureDup := `{"stage":"measure","factoryDigest":"` + loaded.Digest + `","gateTriggered":true,"proposalAllowed":true,"newTasksScored":0,"newTasksScored":1}`
	reviewDup := `{"stage":"review","reviewedRevision":"` + gitHeadSHA(repoRootForTest(t)) + `","verdict":"changes_requested","findings":[{"severity":"blocker","category":"x","evidence":"y","requiredAction":"z"}],"verdict":"approved","findings":[]}`
	for _, payload := range []string{measureDup, reviewDup} {
		var out bytes.Buffer
		if err := run([]string{"validate-result", "--repo", repoRootForTest(t)}, strings.NewReader(payload), &out); err == nil {
			t.Fatalf("validate-result must reject duplicate JSON keys: %s", payload)
		}
	}
}

func TestRound13FinalRegressions(t *testing.T) {
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatal(err)
	}

	// 1. P1-1: Platform signing_key, master_key, and OAuth PKCE code_verifier rejected across score-record/select-candidates/V1 migration,
	// while [REDACTED] controls stay accepted!
	seed := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x51}, 32))
	for _, tc := range []struct {
		name, key, val     string
		jsonForm, redacted bool
	}{
		{"redacted_signing", "OPENGENT_AUTH__SIGNING_KEY", "[REDACTED]", false, true},
		{"redacted_pkce", "code_verifier", "[REDACTED]", true, true},
		{"signing_env", "OPENGENT_AUTH__SIGNING_KEY", seed, false, false},
		{"master_env", "OPENGENT_SECRETS__MASTER_KEY", seed, false, false},
		{"signing_json", "signing_key", seed, true, false},
		{"master_json", "master_key", seed, true, false},
		{"oauth_pkce", "code_verifier", strings.Repeat("pK7", 15), true, false},
	} {
		text := tc.key + "=" + tc.val
		if tc.jsonForm {
			b, _ := json.Marshal(map[string]string{tc.key: tc.val})
			text = string(b)
		}
		if (checkNoSecrets(text) == nil) != tc.redacted {
			t.Fatalf("%s: checkNoSecrets mismatch (wantRedacted=%v)", tc.name, tc.redacted)
		}
		if !tc.redacted {
			if _, _, err := RecordJudgeScores(loaded, t.TempDir(), JudgeInput{
				ProjectID: "proj", RootThreadID: "t1", RunID: "r1", Status: "completed", RecordedAt: "2026-12-12T00:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause", Summary: text}},
			}, "rev", "drv", "mdl"); err == nil {
				t.Fatalf("%s: score-record must reject unredacted key", tc.name)
			}
			var candOut bytes.Buffer
			rawCand, _ := json.Marshal(T3ThreadListInput{
				ProjectID: "proj",
				Threads:   &[]T3ThreadSummary{{ThreadID: "t1", Title: text, LatestRunID: "r1", Status: "completed"}},
			})
			if err := run([]string{"select-candidates", "--repo", repoRootForTest(t), "--ledger-dir", t.TempDir(), "--project-id", "proj"}, bytes.NewReader(rawCand), &candOut); err != nil {
				t.Fatalf("%s: select-candidates failed: %v", tc.name, err)
			}
			if bytes.Contains(candOut.Bytes(), []byte(tc.val)) {
				t.Fatalf("%s: select-candidates leaked value", tc.name)
			}
		}
	}

	// 2. P1-2: schedule-plan sanitizes credentials in drifted titles and report/migrate-v1/schedule-plan reject credential projectId without echo!
	planBase, err := BuildSchedulePlan(loaded, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	marker := strings.Repeat("Q7R", 4)
	exp0 := planBase.Expected[0]
	for _, title := range []string{"pairing_credential=" + marker, "pairing_credential=[REDACTED]", "ordinary title"} {
		task := T3ScheduledTask{ScheduledTaskID: exp0.ScheduledTaskID, Title: title, Prompt: exp0.ThinPrompt, Enabled: exp0.Enabled}
		task.Schedule.Type = "fixed_time"
		task.Schedule.TimeOfDay = exp0.LocalTimeOfDay
		curFile := filepath.Join(t.TempDir(), "sched.json")
		rawSched, _ := json.Marshal(map[string]any{"tasks": []T3ScheduledTask{task}})
		_ = os.WriteFile(curFile, rawSched, 0o600)
		var out bytes.Buffer
		err := run([]string{"schedule-plan", "--repo", repoRootForTest(t), "--current", curFile}, nil, &out)
		if bytes.Contains(out.Bytes(), []byte(marker)) || (err != nil && strings.Contains(err.Error(), marker)) {
			t.Fatalf("schedule-plan leaked marker for title %q", title)
		}
		if !strings.Contains(title, marker) && (err != nil || !bytes.Contains(out.Bytes(), []byte(`"drift"`))) {
			t.Fatalf("safe drift control failed for %q: err=%v out=%s", title, err, out.String())
		}
	}
	for _, cmd := range []string{"report", "migrate-v1", "schedule-plan"} {
		var out bytes.Buffer
		args := []string{cmd, "--repo", repoRootForTest(t), "--project-id", "pairing_credential=" + marker}
		switch cmd {
		case "report":
			args = append(args, "--ledger-dir", t.TempDir(), "--format", "json")
		case "migrate-v1":
			args = append(args, "--ledger-dir", t.TempDir(), "--dry-run")
		}
		err := run(args, nil, &out)
		if err == nil || bytes.Contains(out.Bytes(), []byte(marker)) || strings.Contains(err.Error(), marker) {
			t.Fatalf("%s must reject credential projectId without echo: err=%v out=%s", cmd, err, out.String())
		}
	}

	// 3. P1-3: Live pr_merged requires explicit authentic merge timestamp (finding.mergedAt or recordedAt),
	// and uses finding.mergedAt (not delayed inspection recordedAt) for recurrence & verification gating!
	clockDir := t.TempDir()
	_, _, err = RecordJudgeScores(loaded, clockDir, JudgeInput{
		ProjectID: "proj", RootThreadID: "t0", RunID: "r1", Status: "completed",
		RecordedAt: "2026-12-12T01:00:00Z", TaskFinishedAt: "2026-12-12T01:00:00Z",
		Judgments: map[string]JudgeScoreItem{
			"efficiency":   {Label: "mostly_inefficient", Category: "cause"},
			"test-quality": {Label: "well_tested", Category: "pass"},
		},
	}, "rev", "drv", "mdl")
	if err != nil {
		t.Fatal(err)
	}
	prRef := LedgerFinding{Category: "cause", RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/534"}
	if _, _, err := RecordFindingTransition(loaded, clockDir, FindingInput{
		ProjectID: "proj", Event: "pr_opened", RecordedAt: "2026-12-12T01:30:00Z", Finding: prRef,
	}); err != nil {
		t.Fatal(err)
	}
	// Missing BOTH mergedAt and recordedAt on live pr_merged must be rejected (keeps pr_open)!
	if _, _, err := RecordFindingTransition(loaded, clockDir, FindingInput{
		ProjectID: "proj", Event: "pr_merged", Finding: prRef,
	}); err == nil {
		t.Fatalf("live pr_merged without mergedAt or recordedAt must be rejected")
	}
	// Explicit finding.mergedAt = 02:12:28Z recorded much later at 20:11:37Z MUST still classify 03:12:28Z failure as post-merge recurrence!
	prMergedRef := prRef
	prMergedRef.MergedAt = "2026-12-12T02:12:28Z"
	if _, _, err := RecordFindingTransition(loaded, clockDir, FindingInput{
		ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-12T20:11:37Z", Finding: prMergedRef,
	}); err != nil {
		t.Fatalf("pr_merged with authentic finding.mergedAt failed: %v", err)
	}
	_, stClock, err := RecordJudgeScores(loaded, clockDir, JudgeInput{
		ProjectID: "proj", RootThreadID: "t1", RunID: "r1", Status: "completed",
		RecordedAt: "2026-12-12T20:12:00Z", TaskFinishedAt: "2026-12-12T03:12:28Z",
		Judgments: map[string]JudgeScoreItem{
			"efficiency":   {Label: "mostly_inefficient", Category: "cause"},
			"test-quality": {Label: "well_tested", Category: "pass"},
		},
	}, "rev", "drv", "mdl")
	if err != nil {
		t.Fatal(err)
	}
	if stClock.Findings["cause"].Status != "reopened" {
		t.Fatalf("failure at 03:12:28Z after mergedAt=02:12:28Z must reopen even when reconciled at 20:11:37Z, got %+v", stClock.Findings["cause"])
	}
	if _, _, err := RecordFindingTransition(loaded, clockDir, FindingInput{
		ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-12T20:15:00Z", Finding: prRef,
	}); err == nil {
		t.Fatalf("verification_completed must be rejected on reopened finding")
	}

	// 4. P2-1: Foreign thread:project:<other>: prefix rejected in BOTH V1 migration (before backup) and V2 replay!
	migForeignDir := t.TempDir()
	v1Foreign := `{"timestamp":"2026-12-11T10:00:00Z","threadId":"thread:project:outside:item0","efficiency":{"score":0.4,"category":"cause","reason":"slow"},"testQuality":{"score":1.0,"category":"pass"}}` + "\n"
	_ = os.WriteFile(filepath.Join(migForeignDir, v1ScoresName), []byte(v1Foreign), 0o600)
	_ = os.WriteFile(filepath.Join(migForeignDir, v1StateName), []byte(`{"projectId":"proj"}`), 0o600)
	if _, err := MigrateV1Ledger(loaded, migForeignDir, "", true); err == nil {
		t.Fatalf("dry-run V1 migration must reject foreign thread:project:outside: prefix")
	}
	if _, err := MigrateV1Ledger(loaded, migForeignDir, "", false); err == nil {
		t.Fatalf("real V1 migration must reject foreign thread:project:outside: prefix")
	}
	replayForeignDir := t.TempDir()
	for i := range 3 {
		_, _, err := RecordJudgeScores(loaded, replayForeignDir, JudgeInput{
			ProjectID: "proj", RootThreadID: fmt.Sprintf("old%d", i), RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z",
			Judgments:  map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl")
		if err != nil {
			t.Fatal(err)
		}
	}
	rawEvs, _ := os.ReadFile(filepath.Join(replayForeignDir, eventsV2Name))
	tampered := strings.ReplaceAll(string(rawEvs), `"rootThreadId":"old`, `"rootThreadId":"thread:project:outside:old`)
	_ = os.WriteFile(filepath.Join(replayForeignDir, eventsV2Name), []byte(tampered), 0o600)
	evsF, corruptF, _ := readLedgerEvents(replayForeignDir, loaded)
	nt1 := 1
	stF := ComputeLedgerState(loaded, evsF, corruptF, "proj", &nt1)
	if corruptF != 3 || stF.Gate.ProposalAllowed {
		t.Fatalf("tampered foreign project prefix in V2 replay must mark 3 corrupt lines and block proposals, got corrupt=%d allowed=%v", corruptF, stF.Gate.ProposalAllowed)
	}

	// 5. P2-2 & P2-3: Ordinary non-V1 threads falling back to updatedAt MUST set NeedsRunTimestampCheck=true,
	// and bound self-improvement threadIds passed via ScheduledTasks/--schedules/ExcludeThreadIDs are excluded even when renamed!
	selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
	ordinaryRows := []T3ThreadSummary{
		{ThreadID: "ord-updated-only", ProjectID: "proj", LatestRunID: "r1", Title: "normal", Status: "completed", UpdatedAt: "2026-12-12T13:00:00Z"},
		{ThreadID: "ord-explicit-comp", ProjectID: "proj", LatestRunID: "r1", Title: "normal", Status: "completed", CompletedAt: "2026-12-12T11:00:00Z", UpdatedAt: "2026-12-12T13:00:00Z"},
		{ThreadID: "bound-self-renamed", ProjectID: "proj", LatestRunID: "r1", Title: "renamed-no-marker", Status: "completed", UpdatedAt: "2026-12-12T13:00:00Z"},
	}
	selRes, err := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{
		ProjectID:       "proj",
		CurrentThreadID: "independent-measure",
		ScheduledTasks:  []T3ScheduledTask{{ScheduledTaskID: selfTaskID, ProjectID: "proj", BoundThreadID: "bound-self-renamed"}},
		Threads:         &ordinaryRows,
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if selRes.SelectedCount != 2 || selRes.Selected[0].RootThreadID != "ord-explicit-comp" || selRes.Selected[0].NeedsRunTimestampCheck || selRes.Selected[1].RootThreadID != "ord-updated-only" || !selRes.Selected[1].NeedsRunTimestampCheck {
		t.Fatalf("confirmed explicit CompletedAt must run ahead of ordinary updatedAt fallback with NeedsRunTimestampCheck=true: %+v", selRes.Selected)
	}
	if selRes.SkippedCount != 1 || selRes.Skipped[0].Reason != "self_improvement_bound_thread" {
		t.Fatalf("renamed bound self-improvement thread must be skipped via boundThreadId: %+v", selRes.Skipped)
	}

	// 6. P2-4: schedule-plan distinguishes omitted prompt (status="incomplete") from matching ("in_sync") and changed ("drift").
	for _, mode := range []string{"summary", "full", "changed"} {
		tasks := make([]map[string]any, 0, len(planBase.Expected))
		for _, e := range planBase.Expected {
			row := map[string]any{
				"scheduledTaskId": e.ScheduledTaskID,
				"projectId":       "proj",
				"title":           e.DisplayName,
				"enabled":         e.Enabled,
				"schedule":        map[string]any{"type": "fixed_time", "timeOfDay": e.LocalTimeOfDay, "weekdays": e.LocalWeekdays},
			}
			switch mode {
			case "full":
				row["prompt"] = e.ThinPrompt
			case "changed":
				row["prompt"] = "changed"
			}
			tasks = append(tasks, row)
		}
		curPath := filepath.Join(t.TempDir(), "s.json")
		rawS, _ := json.Marshal(map[string]any{"tasks": tasks})
		_ = os.WriteFile(curPath, rawS, 0o600)
		var out bytes.Buffer
		if err := run([]string{"schedule-plan", "--repo", repoRootForTest(t), "--current", curPath}, nil, &out); err != nil {
			t.Fatalf("schedule-plan %s failed: %v", mode, err)
		}
		var parsed SchedulePlanOutput
		if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
			t.Fatal(err)
		}
		for _, d := range parsed.Diffs {
			switch mode {
			case "summary":
				if d.Status != "incomplete" {
					t.Fatalf("omitted prompt must yield status=incomplete, got %s (%+v)", d.Status, d.Differences)
				}
			case "full":
				if d.Status != "in_sync" {
					t.Fatalf("matching full schedule must yield in_sync, got %s (%+v)", d.Status, d.Differences)
				}
			case "changed":
				if d.Status != "drift" {
					t.Fatalf("changed prompt must yield drift, got %s (%+v)", d.Status, d.Differences)
				}
			}
		}
	}

	// 7. P2-5: validate-result rejects gateTriggered=false with proposalAllowed=true while accepting consistent envelopes!
	for _, tc := range []struct {
		gate, prop bool
		newTasks   int
		wantOK     bool
	}{
		{false, false, 0, true},
		{false, false, 1, true},
		{true, false, 0, true},
		{true, true, 1, true},
		{false, true, 1, false},
		{true, true, 0, false},
	} {
		rawEnv, _ := json.Marshal(map[string]any{
			"stage":           "measure",
			"factoryDigest":   loaded.Digest,
			"newTasksScored":  tc.newTasks,
			"gateTriggered":   tc.gate,
			"proposalAllowed": tc.prop,
		})
		var out bytes.Buffer
		err := run([]string{"validate-result", "--repo", repoRootForTest(t)}, bytes.NewReader(rawEnv), &out)
		if (err == nil) != tc.wantOK {
			t.Fatalf("measure envelope gate=%v prop=%v new=%d: wantOK=%v got err=%v", tc.gate, tc.prop, tc.newTasks, tc.wantOK, err)
		}
	}
}

func TestRound14FinalRegressions(t *testing.T) {
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatal(err)
	}

	// 1. P1-1: YAML env name/value entries and slog.TextHandler name/value pairs rejected for platform keys,
	// while valueFrom.secretKeyRef and [REDACTED] controls stay accepted!
	marker := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x54}, 32))
	var slogBuf bytes.Buffer
	slog.New(slog.NewTextHandler(&slogBuf, nil)).Info("env", "name", "OPENGENT_AUTH__SIGNING_KEY", "value", marker)
	for _, tc := range []struct {
		name, text string
		safe       bool
	}{
		{"yaml_signing", "- name: OPENGENT_AUTH__SIGNING_KEY\n  value: \"" + marker + "\"", false},
		{"yaml_master", "- name: OPENGENT_SECRETS__MASTER_KEY\n  value: " + marker, false},
		{"slog_pair", slogBuf.String(), false},
		{"secret_ref_safe", "- name: OPENGENT_AUTH__SIGNING_KEY\n  valueFrom:\n    secretKeyRef:\n      name: placeholder\n      key: signing-key", true},
		{"yaml_redacted_safe", "- name: OPENGENT_AUTH__SIGNING_KEY\n  value: \"[REDACTED]\"", true},
	} {
		if (checkNoSecrets(tc.text) == nil) != tc.safe {
			t.Fatalf("%s: checkNoSecrets mismatch (wantSafe=%v)", tc.name, tc.safe)
		}
	}

	// 2. P1-2: Delayed pr_merged reconciliation rejects post-merge taskKeys on write AND excludes post-merge tasks on supersede replay!
	for _, mode := range []string{"state_keys_rejected", "supersede_corrected_after_merge"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			recFail := func(th, fin string) {
				if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
					ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "completed",
					RecordedAt: fin, TaskFinishedAt: fin,
					Judgments: map[string]JudgeScoreItem{
						"efficiency":   {Label: "mostly_inefficient", Category: "cause"},
						"test-quality": {Label: "well_tested", Category: "pass"},
					},
				}, "rev", "drv", "mdl"); err != nil {
					t.Fatal(err)
				}
			}
			recFail("seed", "2026-12-11T10:00:00Z")
			if mode == "supersede_corrected_after_merge" {
				for i := range 3 {
					recFail(fmt.Sprintf("new%d", i), "2026-12-11T10:00:00Z")
				}
			}
			ref := LedgerFinding{Category: "cause", RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/77"}
			if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
				ProjectID: "proj", Event: "pr_opened", RecordedAt: "2026-12-11T11:00:00Z", Finding: ref,
			}); err != nil {
				t.Fatal(err)
			}
			if mode == "state_keys_rejected" {
				for i := range 3 {
					recFail(fmt.Sprintf("new%d", i), "2026-12-11T13:00:00Z")
				}
				mergedBad := ref
				mergedBad.MergedAt = "2026-12-11T12:00:00Z"
				mergedBad.TaskKeys = []string{"proj|seed|r1", "proj|new0|r1", "proj|new1|r1", "proj|new2|r1"}
				if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
					ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T14:00:00Z", Finding: mergedBad,
				}); err == nil {
					t.Fatalf("pr_merged must reject taskKeys that completed after mergedAt")
				}
				return
			}
			mergedOK := ref
			mergedOK.MergedAt = "2026-12-11T12:00:00Z"
			if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
				ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T14:00:00Z", Finding: mergedOK,
			}); err != nil {
				t.Fatal(err)
			}
			for i := range 3 {
				if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
					ProjectID: "proj", RootThreadID: fmt.Sprintf("new%d", i), RunID: "r1", Status: "completed",
					RecordedAt: "2026-12-11T14:30:00Z", TaskFinishedAt: "2026-12-11T13:00:00Z", Supersede: true,
					Judgments: map[string]JudgeScoreItem{
						"efficiency":   {Label: "mostly_inefficient", Category: "cause"},
						"test-quality": {Label: "well_tested", Category: "pass"},
					},
				}, "rev", "drv", "mdl"); err != nil {
					t.Fatal(err)
				}
			}
			evs, corrupt, _ := readLedgerEvents(dir, loaded)
			nt3 := 3
			st := ComputeLedgerState(loaded, evs, corrupt, "proj", &nt3)
			if st.Findings["cause"].Status != "reopened" || st.Findings["cause"].UnresolvedCount != 3 || !st.Gate.ProposalAllowed {
				t.Fatalf("superseded post-merge tasks must escape prior merged coverage: finding=%+v gate=%+v", st.Findings["cause"], st.Gate)
			}
		})
	}

	// 3. P1-3: schedule-plan rejects credential-bearing expected displayName without echoing it (with or without --current).
	rootBad := copyFactoryFixture(t)
	autoFile := filepath.Join(rootBad, ".factory", "automations", "self-improvement", "automation.md")
	origAuto, _ := os.ReadFile(autoFile)
	badAuto := strings.Replace(string(origAuto), "每日 Agent 效能评分与自我进化巡检", "OPENGENT_AUTH__SIGNING_KEY="+marker, 1)
	_ = os.WriteFile(autoFile, []byte(badAuto), 0o600)
	var outBad bytes.Buffer
	if err := run([]string{"schedule-plan", "--repo", rootBad}, nil, &outBad); err == nil || bytes.Contains(outBad.Bytes(), []byte(marker)) || strings.Contains(err.Error(), marker) {
		t.Fatalf("schedule-plan must reject credential in expected displayName without echo: err=%v out=%s", err, outBad.String())
	}

	// 4. P2-2: verification_completed enforces full post-merge observation window (0 & 19 rejected, 20 accepted) and replay guards premature verification.
	for _, n := range []int{0, 19, 20} {
		dir := t.TempDir()
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "seed", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		ref := LedgerFinding{Category: "cause", RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/88", MergedAt: "2026-12-11T12:00:00Z"}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T12:00:00Z", Finding: ref}); err != nil {
			t.Fatal(err)
		}
		for i := range n {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("clean-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T13:00:00Z", TaskFinishedAt: "2026-12-11T13:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		verRef := LedgerFinding{Category: "cause", RefType: "pr", RefURL: ref.RefURL}
		_, _, verErr := RecordFindingTransition(loaded, dir, FindingInput{ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T14:00:00Z", Finding: verRef})
		if (verErr == nil) != (n >= 20) {
			t.Fatalf("postMerge=%d: wantOK=%v got err=%v", n, n >= 20, verErr)
		}
	}

	// 5. P2-3: evidence_pending is retryable for BOTH V1-migrated and fresh threads (missing finishedAt -> later finishedAt -> scored),
	// while explicit historical finishedAt <= V1 cutoff is still rejected!
	for _, th := range []string{"old", "fresh"} {
		dir := t.TempDir()
		v1 := `{"timestamp":"2026-12-11T10:00:00Z","threadId":"old","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"cause","reason":"slow"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass"}}` + "\n"
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
			t.Fatal(err)
		}
		evFalse := false
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "interrupted", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatalf("%s: initial evidence_pending without taskFinishedAt failed: %v", th, err)
		}
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: th, RunID: "r1", Status: "interrupted", TaskFinishedAt: "2026-12-11T13:00:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatalf("%s: retry evidence_pending with discovered taskFinishedAt failed: %v", th, err)
		}
		if th == "old" {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: th, RunID: "r2", Status: "interrupted", TaskFinishedAt: "2026-12-11T09:00:00Z", EvidenceComplete: &evFalse,
			}, "rev", "drv", "mdl"); err == nil {
				t.Fatalf("V1 evidence_pending with explicit historical finishedAt <= cutoff must still be rejected")
			}
		}
	}

	// 6. P2-5: Unbound schedule candidates carry NeedsScheduleOriginCheck=true and structured FirstMessageID skips exact self-improvement task!
	selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
	unboundRows := []T3ThreadSummary{
		{ThreadID: "renamed-self", ProjectID: "proj", Title: "renamed", Status: "completed", LatestRunID: "r1", FirstMessageID: "scheduled-task-message:" + selfTaskID + ":1765500000000:scheduled"},
		{ThreadID: "other-task", ProjectID: "proj", Title: "other", Status: "completed", LatestRunID: "r1", FirstMessageID: "scheduled-task-message:scheduled-task:other-id:1765500000000:scheduled"},
		{ThreadID: "unknown-origin", ProjectID: "proj", Title: "normal", Status: "completed", LatestRunID: "r1", UpdatedAt: "2026-12-11T13:00:00Z"},
	}
	selUnbound, err := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{
		ProjectID:      "proj",
		ScheduledTasks: []T3ScheduledTask{{ScheduledTaskID: selfTaskID, ProjectID: "proj"}}, // BoundThreadID empty (unbound!)
		Threads:        &unboundRows,
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if selUnbound.SkippedCount != 1 || selUnbound.Skipped[0].Reason != "self_improvement_scheduled_message" {
		t.Fatalf("structured firstMessageId for self-improvement must skip, got skipped=%+v", selUnbound.Skipped)
	}
	if selUnbound.SelectedCount != 2 || selUnbound.Selected[0].NeedsScheduleOriginCheck || !selUnbound.Selected[1].NeedsScheduleOriginCheck {
		t.Fatalf("NeedsScheduleOriginCheck mismatch: selected=%+v", selUnbound.Selected)
	}
}

func TestRound15FinalRegressions(t *testing.T) {
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatal(err)
	}

	// 1. P1-1: YAML flow mappings (`{name: K, value: V}`, `env: [{...}]`) and `slog.Group` dotted attributes rejected,
	// while flow-redacted, secretKeyRef, and masked group controls stay accepted.
	marker := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x52}, 32))
	key := "OPENGENT_AUTH__SIGNING_KEY"
	var grpBuf, maskedBuf bytes.Buffer
	slog.New(slog.NewTextHandler(&grpBuf, nil)).Info("env", slog.Group("env", "name", key, "value", marker))
	slog.New(slog.NewTextHandler(&maskedBuf, nil)).WithGroup("env").Info("env", "name", key, "value", "[REDACTED]")
	for _, tc := range []struct {
		name, text string
		safe       bool
	}{
		{"yaml_flow", "env:\n  - {name: " + key + ", value: \"" + marker + "\"}", false},
		{"yaml_inline", "env: [{name: " + key + ", value: " + marker + "}]", false},
		{"yaml_flow_redacted", "env: [{name: " + key + ", value: \"[REDACTED]\"}]", true},
		{"slog_group", grpBuf.String(), false},
		{"slog_group_masked", maskedBuf.String(), true},
	} {
		if (checkNoSecrets(tc.text) == nil) != tc.safe {
			t.Fatalf("%s: checkNoSecrets mismatch (wantSafe=%v)", tc.name, tc.safe)
		}
	}

	// 2. P1-2: Invalid manifest diagnostics (stage, cron, timeZone, duplicate scheduledTaskId) redact secret markers across check and schedule-plan.
	unsafe := key + "=" + marker
	for _, tc := range []struct {
		name, file, before, after string
	}{
		{"timeZone", ".factory/factory.yaml", "Asia/Shanghai", unsafe},
		{"cron", ".factory/automations/self-improvement/automation.md", "30 20 * * *", unsafe},
		{"stage", ".factory/automations/self-improvement/automation.md", "stage: measure", "stage: " + unsafe},
	} {
		root := copyFactoryFixture(t)
		p := filepath.Join(root, tc.file)
		orig, _ := os.ReadFile(p)
		_ = os.WriteFile(p, []byte(strings.Replace(string(orig), tc.before, tc.after, 1)), 0o600)
		for _, cmd := range []string{"check", "schedule-plan"} {
			var out bytes.Buffer
			err := run([]string{cmd, "--repo", root}, nil, &out)
			if err == nil || bytes.Contains(out.Bytes(), []byte(marker)) || strings.Contains(err.Error(), marker) {
				t.Fatalf("%s/%s leaked marker or accepted invalid config: err=%v out=%s", tc.name, cmd, err, out.String())
			}
		}
	}

	// 3. P2-1 & P2-2: V1 migration timestamps do not inflate confirmed postMergeTasks; backdated and premature replay verifications are rejected/ignored.
	dirWin := t.TempDir()
	v1Batch := `{"timestamp":"2026-12-12T20:38:49Z","threadId":"v1-batch","efficiency":{"label":"mostly_efficient","score":0.8,"category":"pass"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass"}}` + "\n"
	_ = os.WriteFile(filepath.Join(dirWin, v1ScoresName), []byte(v1Batch), 0o600)
	if _, err := MigrateV1Ledger(loaded, dirWin, "proj", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RecordJudgeScores(loaded, dirWin, JudgeInput{
		ProjectID: "proj", RootThreadID: "seed", RunID: "r1", Status: "completed",
		RecordedAt: "2026-12-12T01:00:00Z", TaskFinishedAt: "2026-12-12T01:00:00Z",
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
	}, "rev", "drv", "mdl"); err != nil {
		t.Fatal(err)
	}
	prRef := LedgerFinding{Category: "cause", RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/534", MergedAt: "2026-12-12T02:12:28Z"}
	if _, _, err := RecordFindingTransition(loaded, dirWin, FindingInput{ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-12T02:12:28Z", Finding: prRef}); err != nil {
		t.Fatal(err)
	}
	evsWin, corruptWin, _ := readLedgerEvents(dirWin, loaded)
	stWin := ComputeLedgerState(loaded, evsWin, corruptWin, "proj", nil)
	if stWin.Findings["cause"].PostMergeTasks != 0 {
		t.Fatalf("uncertain V1 batch timestamp must not count as confirmed postMergeTasks, got %d", stWin.Findings["cause"].PostMergeTasks)
	}
	for i := range 20 {
		if _, _, err := RecordJudgeScores(loaded, dirWin, JudgeInput{
			ProjectID: "proj", RootThreadID: fmt.Sprintf("live-post-%d", i), RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-12T10:00:00Z", TaskFinishedAt: "2026-12-12T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
	}
	verRef := LedgerFinding{Category: "cause", RefType: "pr", RefURL: prRef.RefURL}
	// Backdated verification (02:15 < 10:00 observations) MUST be rejected!
	if _, _, err := RecordFindingTransition(loaded, dirWin, FindingInput{
		ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-12T02:15:00Z", Finding: verRef,
	}); err == nil {
		t.Fatalf("backdated verification_completed before observations must be rejected")
	}
	// Timely verification (11:00 >= 10:00) succeeds!
	if _, stOK, err := RecordFindingTransition(loaded, dirWin, FindingInput{
		ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-12T11:00:00Z", Finding: verRef,
	}); err != nil || stOK.Findings["cause"].Status != "verified" {
		t.Fatalf("timely verification_completed failed: err=%v status=%s", err, stOK.Findings["cause"].Status)
	}

	// 4. P2-3: Supersede without finishedAt updates BOTH effectiveTime and activeFailed consistently!
	dirCov := t.TempDir()
	for _, id := range []string{"seed", "e0", "e1", "e2"} {
		if _, _, err := RecordJudgeScores(loaded, dirCov, JudgeInput{
			ProjectID: "proj", RootThreadID: id, RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z",
			Judgments:  map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
	}
	covRef := LedgerFinding{Category: "cause", RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/91"}
	if _, _, err := RecordFindingTransition(loaded, dirCov, FindingInput{ProjectID: "proj", Event: "pr_opened", RecordedAt: "2026-12-11T11:00:00Z", Finding: covRef}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"e0", "e1", "e2"} {
		if _, _, err := RecordJudgeScores(loaded, dirCov, JudgeInput{
			ProjectID: "proj", RootThreadID: id, RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T13:00:00Z", Supersede: true,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
	}
	if _, stCov, err := RecordFindingTransition(loaded, dirCov, FindingInput{
		ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T14:00:00Z", MergedAt: "2026-12-11T12:00:00Z", Finding: covRef,
	}); err != nil || stCov.Findings["cause"].Status != "reopened" || stCov.Findings["cause"].UnresolvedCount != 3 {
		t.Fatalf("no-finish-fallback supersede across merge must reopen with 3 unresolved: err=%v finding=%+v", err, stCov.Findings["cause"])
	}

	// 5. P2-4: Stale evidence_pending rejected after scoring, and confirmed historical V1 pending dismissed cleanly via evidence_dismissed!
	dirPend := t.TempDir()
	v1Old := `{"timestamp":"2026-12-11T12:00:00Z","threadId":"old","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"cause"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass"}}` + "\n"
	_ = os.WriteFile(filepath.Join(dirPend, v1ScoresName), []byte(v1Old), 0o600)
	if _, err := MigrateV1Ledger(loaded, dirPend, "proj", false); err != nil {
		t.Fatal(err)
	}
	evFalse := false
	if _, _, err := RecordJudgeScores(loaded, dirPend, JudgeInput{
		ProjectID: "proj", RootThreadID: "old", RunID: "r1", Status: "completed", EvidenceComplete: &evFalse,
	}, "rev", "drv", "mdl"); err != nil {
		t.Fatal(err)
	}
	// Dismiss confirmed historical V1 pending run without scoring it!
	_, stDismiss, err := RecordJudgeScores(loaded, dirPend, JudgeInput{
		ProjectID: "proj", RootThreadID: "old", RunID: "r1", Status: "completed",
		TaskFinishedAt: "2026-12-11T10:00:00Z", DismissReason: "covered_by_v1_legacy_cutoff",
	}, "rev", "drv", "mdl")
	if err != nil || len(stDismiss.EvidencePending) != 0 || stDismiss.TotalTasksScored != 1 {
		t.Fatalf("historical dismissal must clear pending without scoring: err=%v pending=%v scored=%d", err, stDismiss.EvidencePending, stDismiss.TotalTasksScored)
	}
	// Stale pending retry on fully scored fresh task must be rejected!
	if _, _, err := RecordJudgeScores(loaded, dirPend, JudgeInput{
		ProjectID: "proj", RootThreadID: "fresh", RunID: "r1", Status: "completed",
		RecordedAt: "2026-12-11T13:00:00Z", TaskFinishedAt: "2026-12-11T13:00:00Z",
		Judgments: map[string]JudgeScoreItem{
			"efficiency":   {Label: "mostly_efficient", Category: "pass"},
			"test-quality": {Label: "well_tested", Category: "pass"},
		},
	}, "rev", "drv", "mdl"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RecordJudgeScores(loaded, dirPend, JudgeInput{
		ProjectID: "proj", RootThreadID: "fresh", RunID: "r1", Status: "completed",
		TaskFinishedAt: "2026-12-11T13:00:00Z", EvidenceComplete: &evFalse,
	}, "rev", "drv", "mdl"); err == nil {
		t.Fatalf("stale evidence_pending on already fully scored task must be rejected")
	}

	// 6. P2-5 & P2-6: --scored-in-cycle enforces cycle budget, foreign binding keeps local origin check,
	// whitespace scheduledTaskId is normalized, and duplicate rows propagate self-exclusion regardless of order!
	selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
	bfRows := make([]T3ThreadSummary, 25)
	for i := range bfRows {
		bfRows[i] = T3ThreadSummary{ThreadID: fmt.Sprintf("r-%d", i), ProjectID: "proj", LatestRunID: "r1", Status: "completed", UpdatedAt: "2026-12-11T13:00:00Z"}
	}
	bfSel, err := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{
		ProjectID:            "proj",
		AlreadyScoredInCycle: 4,
		Threads:              &bfRows,
	}, "", "")
	if err != nil || bfSel.SelectedCount != 16 {
		t.Fatalf("AlreadyScoredInCycle=4 must cap selection to 16 (remaining of 20), got err=%v count=%d", err, bfSel.SelectedCount)
	}
	// Foreign binding in "other" keeps NeedsScheduleOriginCheck=true on local "proj" threads.
	foreignBindRows := []T3ThreadSummary{
		{ThreadID: "local-unknown", ProjectID: "proj", LatestRunID: "r1", Status: "completed", UpdatedAt: "2026-12-11T13:00:00Z"},
	}
	foreignBindSel, err := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{
		ProjectID:      "proj",
		ScheduledTasks: []T3ScheduledTask{{ScheduledTaskID: selfTaskID, ProjectID: "other", BoundThreadID: "other-bound"}},
		Threads:        &foreignBindRows,
	}, "", "")
	if err != nil || foreignBindSel.SelectedCount != 1 || foreignBindSel.Selected[0].RootThreadID != "local-unknown" || !foreignBindSel.Selected[0].NeedsScheduleOriginCheck {
		t.Fatalf("foreign binding origin check failed: err=%v sel=%+v skip=%+v", err, foreignBindSel.Selected, foreignBindSel.Skipped)
	}
	dupRows := []T3ThreadSummary{
		{ThreadID: "renamed", ProjectID: "proj", LatestRunID: "r1", Status: "completed", UpdatedAt: "2026-12-11T13:00:00Z"},
		{ThreadID: "thread:project:proj:renamed", ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "scheduled-task-message:" + selfTaskID + ":1:scheduled"},
		{ThreadID: "padded", ProjectID: "proj", LatestRunID: "r1", Status: "completed", ScheduledTaskID: " " + selfTaskID + " "},
		{ThreadID: "local-unknown", ProjectID: "proj", LatestRunID: "r1", Status: "completed", UpdatedAt: "2026-12-11T13:00:00Z"},
	}
	scopeSel, err := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{
		ProjectID:      "proj",
		ScheduledTasks: []T3ScheduledTask{{ScheduledTaskID: selfTaskID, ProjectID: "proj"}},
		Threads:        &dupRows,
	}, "", "")
	if err != nil || scopeSel.SelectedCount != 1 || scopeSel.Selected[0].RootThreadID != "local-unknown" || !scopeSel.Selected[0].NeedsScheduleOriginCheck {
		t.Fatalf("scope/duplicate propagation failed: err=%v sel=%+v skip=%+v", err, scopeSel.Selected, scopeSel.Skipped)
	}
}

func TestRound16FinalRegressions(t *testing.T) {
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatal(err)
	}

	// 1. P1-1: YAML aliases (*auth, *field), YAML merge keys (<<: *base), and quoted slog.Group keys ("service config") rejected,
	// while aliased [REDACTED] and masked quoted groups stay accepted.
	marker := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x51}, 32))
	key := "OPENGENT_AUTH__SIGNING_KEY"
	logLine := func(group, val string) string {
		var buf bytes.Buffer
		slog.New(slog.NewTextHandler(&buf, nil)).WithGroup(group).Info("env", slog.Group("env", "name", key, "value", val))
		return buf.String()
	}
	for _, tc := range []struct {
		name, text string
		safe       bool
	}{
		{"yaml_aliased_name", "field: &auth " + key + "\nenv: [{name: *auth, value: \"" + marker + "\"}]", false},
		{"yaml_aliased_val", "field: &field \"" + marker + "\"\nenv: [{name: " + key + ", value: *field}]", false},
		{"yaml_merge", "base: &base {name: " + key + "}\nenv: [{<<: *base, value: \"" + marker + "\"}]", false},
		{"yaml_aliased_redacted", "field: &field \"[REDACTED]\"\nenv: [{name: " + key + ", value: *field}]", true},
		{"slog_quoted_group", logLine("service config", marker), false},
		{"slog_quoted_safe", logLine("service config", "[REDACTED]"), true},
	} {
		if (checkNoSecrets(tc.text) == nil) != tc.safe {
			t.Fatalf("%s: checkNoSecrets mismatch (wantSafe=%v)", tc.name, tc.safe)
		}
	}

	// 2. P1-2: check / check --json / plan reject credentials in manifest name, blueprint displayName, and edge conditions without echoing.
	unsafe := key + "=" + marker
	for _, tc := range []struct{ name, before, after string }{
		{"name", "name: opengent", "name: " + unsafe},
		{"stage_displayName", "displayName: Triage", "displayName: " + unsafe},
		{"edge_cond", "Read-only request is answered completely, or prerequisites/authorization are missing.", unsafe},
	} {
		root := copyFactoryFixture(t)
		p := filepath.Join(root, ".factory", "factory.yaml")
		orig, _ := os.ReadFile(p)
		_ = os.WriteFile(p, []byte(strings.Replace(string(orig), tc.before, tc.after, 1)), 0o600)
		for _, args := range [][]string{{"check"}, {"check", "--json"}, {"plan"}} {
			var out bytes.Buffer
			err := run(append(args, "--repo", root), nil, &out)
			if err == nil || bytes.Contains(out.Bytes(), []byte(marker)) || strings.Contains(err.Error(), marker) {
				t.Fatalf("%s/%v leaked marker or accepted: err=%v out=%s", tc.name, args, err, out.String())
			}
		}
	}

	// 3. P2-1: Superseding a verified task below wSize invalidates verification in-place so late arrival does NOT revive old verification
	// and a subsequent legitimate verification_completed succeeds!
	dirVer := t.TempDir()
	_, _, _ = RecordJudgeScores(loaded, dirVer, JudgeInput{
		ProjectID: "proj", RootThreadID: "seed", RunID: "r1", Status: "completed",
		RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
	}, "rev", "drv", "mdl")
	ref := LedgerFinding{Category: "cause", RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/55", MergedAt: "2026-12-11T12:00:00Z"}
	_, _, _ = RecordFindingTransition(loaded, dirVer, FindingInput{ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T12:00:00Z", Finding: ref})
	for i := range 20 {
		_, _, _ = RecordJudgeScores(loaded, dirVer, JudgeInput{
			ProjectID: "proj", RootThreadID: fmt.Sprintf("p-%d", i), RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T13:00:00Z", TaskFinishedAt: "2026-12-11T13:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl")
	}
	verRef := LedgerFinding{Category: "cause", RefType: "pr", RefURL: ref.RefURL}
	if _, _, err := RecordFindingTransition(loaded, dirVer, FindingInput{ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T14:00:00Z", Finding: verRef}); err != nil {
		t.Fatal(err)
	}
	if _, stCor, err := RecordJudgeScores(loaded, dirVer, JudgeInput{
		ProjectID: "proj", RootThreadID: "p-0", RunID: "r1", Status: "completed",
		RecordedAt: "2026-12-11T15:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z", Supersede: true,
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
	}, "rev", "drv", "mdl"); err != nil || stCor.Findings["cause"].Status != "monitoring" {
		t.Fatalf("correction must invalidate verification: err=%v status=%s", err, stCor.Findings["cause"].Status)
	}
	// Late arrival finishing at 13:30 (before old 14:00 verification) must NOT auto-revive old verification!
	if _, stLate, err := RecordJudgeScores(loaded, dirVer, JudgeInput{
		ProjectID: "proj", RootThreadID: "replacement", RunID: "r1", Status: "completed",
		RecordedAt: "2026-12-11T16:00:00Z", TaskFinishedAt: "2026-12-11T13:30:00Z",
		Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
	}, "rev", "drv", "mdl"); err != nil || stLate.Findings["cause"].Status != "monitoring" {
		t.Fatalf("late replacement must stay monitoring until new verification: err=%v status=%s", err, stLate.Findings["cause"].Status)
	}
	// Subsequent valid verification at 17:00 MUST succeed and update status & lastTransitionAt!
	if _, stVer2, err := RecordFindingTransition(loaded, dirVer, FindingInput{ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T17:00:00Z", Finding: verRef}); err != nil ||
		stVer2.Findings["cause"].Status != "verified" || stVer2.Findings["cause"].LastTransitionAt != "2026-12-11T17:00:00Z" {
		t.Fatalf("second valid verification failed: err=%v finding=%+v", err, stVer2.Findings["cause"])
	}

	// 4. P2-2 & P2-3: Dismissal is terminal (blocks stale pending supplements and contradictory reasons),
	// and replay rejects historical dismissal lacking a matching V1 cutoff!
	dirDis := t.TempDir()
	evFalse := false
	if _, _, err := RecordJudgeScores(loaded, dirDis, JudgeInput{
		ProjectID: "proj", RootThreadID: "x1", RunID: "r1", Status: "completed", EvidenceComplete: &evFalse,
	}, "rev", "drv", "mdl"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RecordJudgeScores(loaded, dirDis, JudgeInput{
		ProjectID: "proj", RootThreadID: "x1", RunID: "r1", Status: "completed", DismissReason: "not_applicable",
	}, "rev", "drv", "mdl"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RecordJudgeScores(loaded, dirDis, JudgeInput{
		ProjectID: "proj", RootThreadID: "x1", RunID: "r1", Status: "completed", Kind: "bugfix", EvidenceComplete: &evFalse,
	}, "rev", "drv", "mdl"); err == nil {
		t.Fatalf("stale evidence_pending after dismissal must be rejected")
	}
	if _, _, err := RecordJudgeScores(loaded, dirDis, JudgeInput{
		ProjectID: "proj", RootThreadID: "x1", RunID: "r1", Status: "completed", DismissReason: "excluded_self_improvement",
	}, "rev", "drv", "mdl"); err == nil {
		t.Fatalf("contradictory dismissReason must be rejected")
	}

	// 5. P2-4, P2-5 & P2-6: SelectCandidates surfaces PendingDismissals, rejects negative/conflicting AlreadyScoredInCycle,
	// and rejects whitespace-padded configured scheduledTaskId!
	rowsNeg := []T3ThreadSummary{{ThreadID: "t1", ProjectID: "proj", LatestRunID: "r1", Status: "completed"}}
	if _, err := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "proj", AlreadyScoredInCycle: -1, Threads: &rowsNeg}, "", ""); err == nil {
		t.Fatalf("negative AlreadyScoredInCycle must be rejected")
	}
	var negOut bytes.Buffer
	rawNeg, _ := json.Marshal(T3ThreadListInput{ProjectID: "proj", AlreadyScoredInCycle: -4, Threads: &rowsNeg})
	if err := run([]string{"select-candidates", "--repo", repoRootForTest(t), "--ledger-dir", t.TempDir(), "--scored-in-cycle", "4"}, bytes.NewReader(rawNeg), &negOut); err == nil {
		t.Fatalf("negative JSON alreadyScoredInCycle with positive --scored-in-cycle must be rejected")
	}
	rootPad := copyFactoryFixture(t)
	selfID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
	autoPath := filepath.Join(rootPad, ".factory", "automations", "self-improvement", "automation.md")
	origAuto, _ := os.ReadFile(autoPath)
	_ = os.WriteFile(autoPath, []byte(strings.Replace(string(origAuto), selfID, `" `+selfID+` "`, 1)), 0o600)
	if _, err := LoadAndValidateFactory(rootPad); err == nil {
		t.Fatalf("whitespace-padded scheduledTaskId in automation.md must be rejected")
	}
}

func TestRound17FinalRegressions(t *testing.T) {
	repo := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(repo)
	if err != nil {
		t.Fatalf("load repo: %v", err)
	}
	marker := "R17SYNTHMARKER987654321"
	signKey := "OPENGENT_AUTH__SIGNING_KEY"

	// 1. P1-01: Auth schemes across ALL Go regexp \s ASCII separators (' ', \t, \n, \r, \f),
	// Unicode case folds (\u017f, \u212a), and output sinks (score-record, check --json, plan).
	for _, scheme := range []string{"Bearer", "Basic"} {
		for _, sep := range []struct {
			name string
			ch   string
		}{
			{"space", " "},
			{"tab", "\t"},
			{"lf", "\n"},
			{"cr", "\r"},
			{"ff", "\f"},
		} {
			val := scheme + sep.ch + marker
			if err := checkNoSecrets(val); err == nil {
				t.Fatalf("P1-01: checkNoSecrets missed %s+%s", scheme, sep.name)
			}
		}
	}
	for _, fold := range []string{"Ba\u017fic " + marker, "Ba\u017fic\f" + marker, "api_\u212aey=" + marker} {
		if err := checkNoSecrets(fold); err == nil {
			t.Fatalf("P1-01: checkNoSecrets missed Unicode fold %q", fold)
		}
	}
	// Verify form-feed Bearer in score-record & manifest name / displayName / edge.
	{
		dir := t.TempDir()
		rawScore, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "t-ff", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{
				"efficiency": {Label: "mostly_efficient", Category: "pass", Summary: "Bearer\f" + marker},
			},
		})
		var out bytes.Buffer
		if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawScore), &out); err == nil ||
			bytes.Contains(out.Bytes(), []byte(marker)) || strings.Contains(err.Error(), marker) {
			t.Fatalf("P1-01: score-record leaked form-feed auth token: err=%v out=%s", err, out.String())
		}
		if rawEv, _ := os.ReadFile(filepath.Join(dir, eventsV2Name)); bytes.Contains(rawEv, []byte(marker)) {
			t.Fatalf("P1-01: persisted form-feed auth token in events-v2.jsonl")
		}
		rootFF := copyFactoryFixture(t)
		fp := filepath.Join(rootFF, ".factory", "factory.yaml")
		orig, _ := os.ReadFile(fp)
		_ = os.WriteFile(fp, []byte(strings.Replace(string(orig), "name: opengent", `name: "Bearer\f`+marker+`"`, 1)), 0o600)
		for _, args := range [][]string{{"check", "--json"}, {"plan"}} {
			var sout bytes.Buffer
			if err := run(append(args, "--repo", rootFF), nil, &sout); err == nil ||
				bytes.Contains(sout.Bytes(), []byte(marker)) || strings.Contains(err.Error(), marker) {
				t.Fatalf("P1-01: %v leaked form-feed manifest name: err=%v out=%s", args, err, sout.String())
			}
		}
	}

	// 2. P1-02: Multi-document YAML streams, doc-2 merge keys, Markdown fenced YAML, and safe controls.
	yamlRejects := map[string]string{
		"doc2_alias": "---\nkind: ConfigMap\n---\nref: &k " + signKey + "\nenv:\n  - name: *k\n    value: " + marker + "\n",
		"doc2_merge": "---\nkind: ConfigMap\n---\nbase: &b\n  name: " + signKey + "\nenv:\n  - <<: *b\n    value: " + marker + "\n",
		"md_fence":   "See config:\n```yaml\nref: &k " + signKey + "\nenv:\n  - name: *k\n    value: " + marker + "\n```\n",
		"md_tilde":   "See config:\n~~~yaml\nbase: &b\n  name: " + signKey + "\nenv:\n  - <<: *b\n    value: " + marker + "\n~~~\n",
	}
	for name, payload := range yamlRejects {
		if err := checkNoSecrets(payload); err == nil {
			t.Fatalf("P1-02: %s must be rejected", name)
		}
	}
	yamlAllows := map[string]string{
		"doc2_redacted": "---\nkind: ConfigMap\n---\nref: &k " + signKey + "\nenv:\n  - name: *k\n    value: \"[REDACTED]\"\n",
		"md_valueFrom":  "```yaml\nenv:\n  - name: " + signKey + "\n    valueFrom:\n      secretKeyRef:\n        name: app-secrets\n        key: signing_key\n```\n",
	}
	for name, payload := range yamlAllows {
		if err := checkNoSecrets(payload); err != nil {
			t.Fatalf("P1-02: safe control %s rejected: %v", name, err)
		}
	}

	// 3. P1-03: Actual slog.NewTextHandler outputs with literal leading apostrophe in group or message.
	{
		var buf1 bytes.Buffer
		slog.New(slog.NewTextHandler(&buf1, nil)).WithGroup("'ops").WithGroup("env").Info("cfg", "name", signKey, "value", marker)
		if err := checkNoSecrets(buf1.String()); err == nil {
			t.Fatalf("P1-03: apostrophe group slog output must be rejected: %s", buf1.String())
		}
		var buf2 bytes.Buffer
		slog.New(slog.NewTextHandler(&buf2, nil)).WithGroup("service config").WithGroup("env").Info("'unquoted", "name", signKey, "value", marker)
		if err := checkNoSecrets(buf2.String()); err == nil {
			t.Fatalf("P1-03: apostrophe msg before quoted group slog output must be rejected: %s", buf2.String())
		}
		var bufSafe1 bytes.Buffer
		slog.New(slog.NewTextHandler(&bufSafe1, nil)).WithGroup("'ops").WithGroup("env").Info("cfg", "name", signKey, "value", "[REDACTED]")
		if err := checkNoSecrets(bufSafe1.String()); err != nil {
			t.Fatalf("P1-03: redacted apostrophe slog control rejected: %v (%s)", err, bufSafe1.String())
		}
		var bufSafe2 bytes.Buffer
		slog.New(slog.NewTextHandler(&bufSafe2, nil)).Info("cfg", slog.Group("a", "name", signKey), slog.Group("b", "value", "normal-info"))
		if err := checkNoSecrets(bufSafe2.String()); err != nil {
			t.Fatalf("P1-03: distinct slog groups control rejected: %v (%s)", err, bufSafe2.String())
		}
	}

	// 4. P1-04 & P1-05: Real compiled subprocess stderr checks for %q-escaped tab/newline/ff flag errors,
	// spec worker/stage diagnostics, --help safety, and unsafe --ledger-dir / backupPath rejection.
	{
		bin := filepath.Join(t.TempDir(), "factoryctl-test-bin")
		buildCmd := exec.Command("go", "build", "-o", bin, ".")
		if out, berr := buildCmd.CombinedOutput(); berr != nil {
			t.Fatalf("build factoryctl subprocess binary: %v\n%s", berr, string(out))
		}
		cases := [][]string{
			{"check", "--repo", repo, "--json=Bearer\t" + marker},
			{"report", "--repo", repo, "--ledger-dir", t.TempDir(), "--new-tasks=Bearer\n" + marker},
			{"select-candidates", "--repo", repo, "--ledger-dir", t.TempDir(), "--scored-in-cycle=Basic\f" + marker},
			{"report", "--repo", repo, "--ledger-dir", t.TempDir(), "--format=Bearer\t" + marker},
			{"Bearer\t" + marker},
		}
		for _, args := range cases {
			cmd := exec.Command(bin, args...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err := cmd.Run()
			if err == nil {
				t.Fatalf("P1-04: expected error for args %v", args)
			}
			if bytes.Contains(stdout.Bytes(), []byte(marker)) || bytes.Contains(stderr.Bytes(), []byte(marker)) {
				t.Fatalf("P1-04: subprocess leaked marker for %v\nstdout=%s\nstderr=%s", args, stdout.String(), stderr.String())
			}
		}
		// Verify --help outputs safe usage text cleanly.
		helpCmd := exec.Command(bin, "check", "--help")
		var helpOut, helpErr bytes.Buffer
		helpCmd.Stdout = &helpOut
		helpCmd.Stderr = &helpErr
		_ = helpCmd.Run()
		if !strings.Contains(helpErr.String(), "Usage of check:") {
			t.Fatalf("P1-04: --help lost safe usage output: %s", helpErr.String())
		}

		// Spec diagnostics: invalid root blueprint worker and dead-end stage name containing Bearer\t<marker>.
		rootBadWorker := copyFactoryFixture(t)
		fpW := filepath.Join(rootBadWorker, ".factory", "factory.yaml")
		origW, _ := os.ReadFile(fpW)
		_ = os.WriteFile(fpW, []byte(strings.Replace(string(origW), "blueprint:\n  worker: foreman", "blueprint:\n  worker: \"Bearer\\t"+marker+"\"", 1)), 0o600)
		wCmd := exec.Command(bin, "check", "--repo", rootBadWorker)
		var wOut, wErr bytes.Buffer
		wCmd.Stdout = &wOut
		wCmd.Stderr = &wErr
		if err := wCmd.Run(); err == nil || bytes.Contains(wOut.Bytes(), []byte(marker)) || bytes.Contains(wErr.Bytes(), []byte(marker)) {
			t.Fatalf("P1-04: invalid worker leaked marker: err=%v out=%s stderr=%s", err, wOut.String(), wErr.String())
		}
		for _, deadCase := range []struct {
			name string
			yaml string
		}{
			{
				name: "schema_valid_dead_end",
				yaml: "\n    \"Bearer\\t" + marker + "\":\n      displayName: Dead\n      worker: engineer\n      prompt: \"stub\"\n      to: \"Bearer\\t" + marker + "\"\n",
			},
			{
				name: "schema_invalid_pointer_dead_end",
				yaml: "\n    \"Bearer\\t" + marker + "\":\n      displayName: Dead\n      worker: engineer\n      prompt: \"stub\"\n      to:\n        - stage: \"Bearer\\t" + marker + "\"\n",
			},
		} {
			rootDeadEnd := copyFactoryFixture(t)
			fpD := filepath.Join(rootDeadEnd, ".factory", "factory.yaml")
			origD, _ := os.ReadFile(fpD)
			_ = os.WriteFile(fpD, []byte(strings.Replace(string(origD), "    handoff:\n", deadCase.yaml+"    handoff:\n", 1)), 0o600)
			dCmd := exec.Command(bin, "check", "--repo", rootDeadEnd)
			var dOut, dErr bytes.Buffer
			dCmd.Stdout = &dOut
			dCmd.Stderr = &dErr
			if err := dCmd.Run(); err == nil || bytes.Contains(dOut.Bytes(), []byte(marker)) || bytes.Contains(dErr.Bytes(), []byte(marker)) {
				t.Fatalf("P1-04/%s: dead-end stage name leaked marker: err=%v out=%s stderr=%s", deadCase.name, err, dOut.String(), dErr.String())
			}
		}

		// P1-05: Unsafe ledger directory containing signing-key assignment must be rejected before backup creation.
		unsafeLedgerDir := filepath.Join(t.TempDir(), signKey+"="+marker)
		if err := os.MkdirAll(unsafeLedgerDir, 0o700); err != nil {
			t.Fatal(err)
		}
		v1Line := `{"timestamp":"2026-12-11T12:00:00Z","threadId":"old-1","link":"https://example.invalid/t/1","title":"ok","efficiency":{"label":"mostly_efficient","score":0.8,"category":"pass","reason":"ok"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass","reason":"ok"},"resolved":false,"prUrl":""}` + "\n"
		_ = os.WriteFile(filepath.Join(unsafeLedgerDir, v1ScoresName), []byte(v1Line), 0o600)
		mCmd := exec.Command(bin, "migrate-v1", "--repo", repo, "--ledger-dir", unsafeLedgerDir, "--project-id", "proj")
		var mOut, mErr bytes.Buffer
		mCmd.Stdout = &mOut
		mCmd.Stderr = &mErr
		if err := mCmd.Run(); err == nil || bytes.Contains(mOut.Bytes(), []byte(marker)) || bytes.Contains(mErr.Bytes(), []byte(marker)) {
			t.Fatalf("P1-05: unsafe ledgerDir leaked marker or succeeded: err=%v out=%s stderr=%s", err, mOut.String(), mErr.String())
		}
		entries, _ := os.ReadDir(unsafeLedgerDir)
		for _, ent := range entries {
			if ent.Name() != v1ScoresName {
				t.Fatalf("P1-05: unexpected file created inside rejected ledgerDir: %s", ent.Name())
			}
		}
	}

	// 5. P2-01: Retracted recurrence restores monitoring for merged ref so a fresh verification succeeds,
	// while explicit finding_reopened remains reopened.
	{
		dir := t.TempDir()
		_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "seed", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl")
		ref := LedgerFinding{Category: "cause", RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/77", MergedAt: "2026-12-11T12:00:00Z"}
		_, _, _ = RecordFindingTransition(loaded, dir, FindingInput{ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T12:00:00Z", Finding: ref})
		for i := range 20 {
			_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("ok-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T13:00:00Z", TaskFinishedAt: "2026-12-11T13:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl")
		}
		verRef := LedgerFinding{Category: "cause", RefType: "pr", RefURL: ref.RefURL}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T14:00:00Z", Finding: verRef}); err != nil {
			t.Fatal(err)
		}
		// Change verified task ok-0 to failure -> reopened, and new verification rejected while failing!
		_, stFail, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "ok-0", RunID: "r1", Status: "completed", Supersede: true,
			RecordedAt: "2026-12-11T15:00:00Z", TaskFinishedAt: "2026-12-11T13:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl")
		if err != nil || stFail.Findings["cause"].Status != "reopened" {
			t.Fatalf("P2-01: expected reopened on active recurrence: err=%v finding=%+v", err, stFail.Findings["cause"])
		}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T15:30:00Z", Finding: verRef}); err == nil {
			t.Fatalf("P2-01: verification must fail while recurrence is active")
		}
		// Supersede ok-0 back to pass -> must restore monitoring (NOT reopened and NOT silently verified)!
		_, stRetract, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "ok-0", RunID: "r1", Status: "completed", Supersede: true,
			RecordedAt: "2026-12-11T16:00:00Z", TaskFinishedAt: "2026-12-11T13:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl")
		if err != nil || stRetract.Findings["cause"].Status != "monitoring" || stRetract.Findings["cause"].PostMergeTasks != 20 {
			t.Fatalf("P2-01: retracted recurrence must restore monitoring: err=%v finding=%+v", err, stRetract.Findings["cause"])
		}
		// Fresh verification MUST succeed now!
		_, stVer2, err := RecordFindingTransition(loaded, dir, FindingInput{ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T17:00:00Z", Finding: verRef})
		if err != nil || stVer2.Findings["cause"].Status != "verified" || stVer2.Findings["cause"].LastTransitionAt != "2026-12-11T17:00:00Z" {
			t.Fatalf("P2-01: fresh verification after retraction failed: err=%v finding=%+v", err, stVer2.Findings["cause"])
		}
		// Explicit finding_reopened stays reopened!
		_, stExpReopen, err := RecordFindingTransition(loaded, dir, FindingInput{ProjectID: "proj", Event: "finding_reopened", RecordedAt: "2026-12-11T18:00:00Z", Finding: verRef})
		if err != nil || stExpReopen.Findings["cause"].Status != "reopened" {
			t.Fatalf("P2-01: explicit finding_reopened failed: err=%v finding=%+v", err, stExpReopen.Findings["cause"])
		}
	}

	// 6. P2-02: Dismissed attempts stay skipped in SelectCandidates, cannot be scored (even 3x),
	// padded runId cannot append contradictory dismissal, and tampered replay marks corrupt!
	{
		dir := t.TempDir()
		evFalse := false
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "d-1", RunID: "r1", Status: "completed", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "d-1", RunID: "r1", Status: "completed", DismissReason: "excluded_self_improvement",
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		// Padded runId contradictory dismissal must fail!
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "d-1", RunID: " r1 ", Status: "completed", DismissReason: "not_applicable",
		}, "rev", "drv", "mdl"); err == nil {
			t.Fatalf("P2-02: padded runId contradictory dismissal must be rejected")
		}
		// Scoring a dismissed attempt must fail!
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "d-1", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T15:00:00Z", TaskFinishedAt: "2026-12-11T15:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl"); err == nil {
			t.Fatalf("P2-02: scoring a dismissed attempt must be rejected")
		}
		// Unenriched SelectCandidates must skip dismissed attempt!
		evs, corr, _ := readLedgerEvents(dir, loaded)
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		rows := []T3ThreadSummary{{ThreadID: "d-1", ProjectID: "proj", LatestRunID: "r1", Status: "completed", UpdatedAt: "2026-12-11T15:00:00Z"}}
		sel, serr := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", Threads: &rows}, "proj", "")
		if serr != nil || sel.SelectedCount != 0 || sel.SkippedCount != 1 || sel.Skipped[0].Reason != "dismissed:excluded_self_improvement" {
			t.Fatalf("P2-02: dismissed attempt must be skipped by SelectCandidates: err=%v sel=%+v", serr, sel)
		}
		// Tampered replay appending schema-valid task_scored after dismissal must mark corrupt
		// (verified against a positive control without dismissal that produces corrupt=0)!
		evTrue := true
		tamperedEv := LedgerEvent{
			SchemaVersion: 2, Event: "task_scored", EventID: "evt-tamper-dismiss-score",
			RecordedAt: "2026-12-11T16:00:00Z", ProjectID: "proj", Source: "live",
			Task:             &LedgerTaskRef{RootThreadID: "d-1", RunID: "r1", Status: "completed", FinishedAt: "2026-12-11T16:00:00Z"},
			EvidenceComplete: &evTrue,
			Factory:          &LedgerFactoryMeta{Revision: "rev", Digest: loaded.Digest, JudgeDriver: "drv", JudgeModel: "mdl"},
			Scores: map[string]LedgerScore{
				"efficiency": {Version: 1, RubricDigest: loaded.Scorers["efficiency"].RubricDigest, Label: "mostly_inefficient", Score: 0.4, PassingScore: 0.5, Passed: false, Applicable: true, Category: "cause", Summary: "tampered"},
			},
		}
		if _, verr := validateLedgerEventStruct(loaded, tamperedEv); verr != nil {
			t.Fatalf("P2-02 test bug: tamperedEv must pass schema validation: %v", verr)
		}
		rawLine, _ := marshalJSONNoEscape(tamperedEv)
		// Control without dismissal: exact same event MUST be accepted with corrupt=0!
		dirCtrl := t.TempDir()
		_ = os.WriteFile(filepath.Join(dirCtrl, eventsV2Name), append(rawLine, '\n'), 0o600)
		ctrlEvs, ctrlCorr, _ := readLedgerEvents(dirCtrl, loaded)
		if ctrlCorr != 0 || len(ctrlEvs) != 1 {
			t.Fatalf("P2-02 control failed: want 1 valid event 0 corrupt, got evs=%d corr=%d", len(ctrlEvs), ctrlCorr)
		}
		evPath := filepath.Join(dir, eventsV2Name)
		origBytes, _ := os.ReadFile(evPath)
		_ = os.WriteFile(evPath, append(origBytes, append(rawLine, '\n')...), 0o600)
		_, afterCorr, _ := readLedgerEvents(dir, loaded)
		if afterCorr != 1 {
			t.Fatalf("P2-02: tampered task_scored after dismissal must be marked corrupt, got corrupt=%d", afterCorr)
		}
	}

	// 7. P2-03 & Suggestion (missing-cutoff replay): Rejected conflicting V1 event at 14:00 must NOT advance
	// validator's cutoff from 12:00, so a subsequent 13:00 historical dismissal is ALSO rejected as corrupt!
	{
		dir := t.TempDir()
		v1Line := `{"timestamp":"2026-12-11T12:00:00Z","threadId":"t-v1","link":"https://example.invalid/t/1","title":"ok","efficiency":{"label":"mostly_efficient","score":0.8,"category":"pass","reason":"ok"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass","reason":"ok"},"resolved":false,"prUrl":""}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Line), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
			t.Fatal(err)
		}
		baseEvs, baseCorr, err := readLedgerEvents(dir, loaded)
		if err != nil || baseCorr != 0 || len(baseEvs) != 1 {
			t.Fatalf("P2-03 baseline migrate failed: err=%v corr=%d evs=%d", err, baseCorr, len(baseEvs))
		}
		v1Valid := baseEvs[0]
		evFalse := false
		pendingEv := LedgerEvent{
			SchemaVersion: 2, Event: "evidence_pending", EventID: "evt-pend-1",
			RecordedAt: "2026-12-11T12:30:00Z", ProjectID: "proj", Source: "live",
			Task: &LedgerTaskRef{RootThreadID: "t-v1", RunID: "r2", Status: "completed"}, EvidenceComplete: &evFalse,
		}
		// Schema-valid conflicting V1 event on same taskKey (t-v1|legacy) with changed score and NO supersedesEventId, dated 14:00!
		v1Conflict := v1Valid
		v1Conflict.EventID = "evt-v1-14-conflict"
		v1Conflict.RecordedAt = "2026-12-11T14:00:00Z"
		taskCopy := *v1Valid.Task
		taskCopy.FinishedAt = "2026-12-11T14:00:00Z"
		v1Conflict.Task = &taskCopy
		v1Conflict.Scores = map[string]LedgerScore{
			"efficiency":   {Version: 1, RubricDigest: "v1-legacy-frozen:efficiency", Label: "mostly_inefficient", Score: 0.4, PassingScore: 0.5, Passed: false, Applicable: true, Category: "bad", Summary: "conflict"},
			"test-quality": v1Valid.Scores["test-quality"],
		}
		if _, verr := validateLedgerEventStruct(loaded, v1Conflict); verr != nil {
			t.Fatalf("P2-03 test bug: v1Conflict must pass schema validation so it reaches replayIntegrityState: %v", verr)
		}
		dismiss13 := LedgerEvent{
			SchemaVersion: 2, Event: "evidence_dismissed", EventID: "evt-dis-13",
			RecordedAt: "2026-12-11T14:05:00Z", ProjectID: "proj", Source: "live",
			Task:             &LedgerTaskRef{RootThreadID: "t-v1", RunID: "r2", Status: "completed", FinishedAt: "2026-12-11T13:00:00Z"},
			EvidenceComplete: &evFalse, DismissReason: "covered_by_v1_legacy_cutoff",
		}
		var buf bytes.Buffer
		for _, e := range []LedgerEvent{v1Valid, pendingEv, v1Conflict, dismiss13} {
			b, _ := marshalJSONNoEscape(e)
			buf.Write(b)
			buf.WriteByte('\n')
		}
		_ = os.WriteFile(filepath.Join(dir, eventsV2Name), buf.Bytes(), 0o600)
		evs, corr, rerr := readLedgerEvents(dir, loaded)
		if rerr != nil {
			t.Fatal(rerr)
		}
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		if len(evs) != 2 || corr != 2 || len(st.EvidencePending) != 1 || st.LegacyCutoffs[legacyCutoffKey("proj", "t-v1")] != "2026-12-11T12:00:00Z" {
			t.Fatalf("P2-03: rejected V1 event leaked cutoff into validator! evs=%d corrupt=%d pending=%v cutoff=%s", len(evs), corr, st.EvidencePending, st.LegacyCutoffs[legacyCutoffKey("proj", "t-v1")])
		}
		// Missing-cutoff replay check (Suggestion): only pendingEv + dismiss13 without v1Valid -> corrupt=1, pending=1!
		dirMissing := t.TempDir()
		var bufM bytes.Buffer
		for _, e := range []LedgerEvent{pendingEv, dismiss13} {
			b, _ := marshalJSONNoEscape(e)
			bufM.Write(b)
			bufM.WriteByte('\n')
		}
		_ = os.WriteFile(filepath.Join(dirMissing, eventsV2Name), bufM.Bytes(), 0o600)
		evsM, corrM, _ := readLedgerEvents(dirMissing, loaded)
		stM := ComputeLedgerState(loaded, evsM, corrM, "proj", nil)
		if corrM != 1 || len(stM.EvidencePending) != 1 {
			t.Fatalf("missing-cutoff replay must reject historical dismissal: corrupt=%d pending=%v", corrM, stM.EvidencePending)
		}
	}

	// 8. P2-04, P2-07, P2-08, & conflicting positive cycle counts:
	{
		selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
		st := LedgerStateV2{
			LegacyCutoffs: map[string]string{
				legacyCutoffKey("proj", "t-hist"): "2026-12-11T12:00:00Z",
			},
			EvidencePending: []string{
				taskKeyFor("proj", "t-self-msg", "run-old"),
				taskKeyFor("proj", "t-bound", "run-b1"),
				taskKeyFor("proj", "t-hist", "run-h1"),
				taskKeyFor("proj", "t-generic", "run-g1"),
			},
		}
		rows := []T3ThreadSummary{
			// Newer run-new of proven self-improvement thread must STILL surface pending hint for run-old, even when in excludeThreadIds!
			{ThreadID: "t-self-msg", ProjectID: "proj", LatestRunID: "run-new", Status: "completed", FirstMessageID: "scheduled-task-message:" + selfTaskID + ":1:scheduled", LastRunCompletedAt: "2026-12-11T13:00:00Z"},
			// Bound thread ALSO in excludeThreadIds must surface pending hint for run-b1!
			{ThreadID: "t-bound", ProjectID: "proj", LatestRunID: "run-b1", Status: "completed", LastRunCompletedAt: "2026-12-11T13:00:00Z"},
			// Historical V1 thread ALSO in excludeThreadIds with explicit completedAt <= cutoff must surface run-specific hint!
			{ThreadID: "t-hist", ProjectID: "proj", LatestRunID: "run-h1", Status: "completed", LastRunCompletedAt: "2026-12-11T11:00:00Z"},
			// Generic excluded thread with NO self/V1 proof must NOT emit a dismissal hint!
			{ThreadID: "t-generic", ProjectID: "proj", LatestRunID: "run-g1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T13:00:00Z"},
		}
		sel, err := SelectCandidates(loaded, st, T3ThreadListInput{
			ProjectID:        "proj",
			ExcludeThreadIDs: []string{"t-self-msg", "t-bound", "t-hist", "t-generic"},
			ScheduledTasks:   []T3ScheduledTask{{ScheduledTaskID: selfTaskID, ProjectID: "proj", BoundThreadID: "t-bound"}},
			Threads:          &rows,
		}, "proj", "")
		if err != nil {
			t.Fatalf("P2-04 select failed: %v", err)
		}
		if sel.SelectedCount != 0 || len(sel.PendingDismissals) != 3 {
			t.Fatalf("P2-04 expected 0 selected and 3 confirmed pending dismissal hints, got selected=%d hints=%+v", sel.SelectedCount, sel.PendingDismissals)
		}
		wantHints := map[string]string{
			"t-self-msg|run-old": "excluded_self_improvement",
			"t-bound|run-b1":     "excluded_self_improvement",
			"t-hist|run-h1":      "covered_by_v1_legacy_cutoff",
		}
		for _, h := range sel.PendingDismissals {
			if wantHints[h.RootThreadID+"|"+h.RunID] != h.DismissReason {
				t.Fatalf("P2-04 unexpected dismissal hint: %+v", h)
			}
		}

		// P2-07: Conflicting CLI --project-id vs envelope projectId must be rejected even when rows carry CLI project (bare and qualified)!
		rowsConflict := []T3ThreadSummary{
			{ThreadID: "plain-1", ProjectID: "proj", LatestRunID: "r1", Status: "completed"},
			{ThreadID: "thread:project:proj:qual-1", ProjectID: "proj", LatestRunID: "r1", Status: "completed"},
		}
		if _, err := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "other", Threads: &rowsConflict}, "proj", ""); err == nil {
			t.Fatalf("P2-07: conflicting CLI projectId and envelope projectId must be rejected")
		}

		// Conflicting positive --scored-in-cycle vs JSON alreadyScoredInCycle must be rejected!
		var conflictOut bytes.Buffer
		rawConflict, _ := json.Marshal(T3ThreadListInput{ProjectID: "proj", AlreadyScoredInCycle: 4, Threads: &rowsConflict})
		if err := run([]string{"select-candidates", "--repo", repo, "--ledger-dir", t.TempDir(), "--project-id", "proj", "--scored-in-cycle", "2"}, bytes.NewReader(rawConflict), &conflictOut); err == nil {
			t.Fatalf("conflicting positive --scored-in-cycle and JSON alreadyScoredInCycle must be rejected")
		}

		// P2-08: 20 unreadable pending attempts + 1 fresh candidate: excluding the 20 via --exclude-attempt
		// selects the 21st fresh candidate without dismissing the 20 or charging cycle budget, and next cycle retries the 20!
		dirStarve := t.TempDir()
		evFalse := false
		var starveRows []T3ThreadSummary
		var excludeArgs []string
		for i := range 20 {
			tid := fmt.Sprintf("unreadable-%02d", i)
			_, _, _ = RecordJudgeScores(loaded, dirStarve, JudgeInput{
				ProjectID: "proj", RootThreadID: tid, RunID: "r1", Status: "completed", EvidenceComplete: &evFalse,
			}, "rev", "drv", "mdl")
			starveRows = append(starveRows, T3ThreadSummary{ThreadID: tid, ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T15:00:00Z"})
			excludeArgs = append(excludeArgs, "--exclude-attempt", tid+"|r1")
		}
		starveRows = append(starveRows, T3ThreadSummary{ThreadID: "fresh-21", ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T15:05:00Z"})
		rawStarve, _ := json.Marshal(T3ThreadListInput{ProjectID: "proj", Threads: &starveRows})
		// With --exclude-attempt for the 20 unreadable attempts -> selects fresh-21 without consuming batchSize or dismissing the 20!
		argsBackfill := append([]string{"select-candidates", "--repo", repo, "--ledger-dir", dirStarve, "--project-id", "proj"}, excludeArgs...)
		var bfOut bytes.Buffer
		if err := run(argsBackfill, bytes.NewReader(rawStarve), &bfOut); err != nil {
			t.Fatalf("P2-08 backfill select failed: %v", err)
		}
		var bfRes CandidateSelectionResult
		if err := json.Unmarshal(bfOut.Bytes(), &bfRes); err != nil {
			t.Fatal(err)
		}
		if bfRes.SelectedCount != 1 || bfRes.Selected[0].RootThreadID != "fresh-21" || bfRes.DeferredCount != 0 {
			t.Fatalf("P2-08 expected fresh-21 selected with 0 deferred, got %+v", bfRes)
		}
		// Next cycle (no --exclude-attempt): fresh-21 is prioritized first, and pending attempts fill remaining slots & stay retryable!
		var nextOut bytes.Buffer
		if err := run([]string{"select-candidates", "--repo", repo, "--ledger-dir", dirStarve, "--project-id", "proj"}, bytes.NewReader(rawStarve), &nextOut); err != nil {
			t.Fatalf("P2-08 next-cycle select failed: %v", err)
		}
		var nextRes CandidateSelectionResult
		if err := json.Unmarshal(nextOut.Bytes(), &nextRes); err != nil {
			t.Fatal(err)
		}
		if nextRes.SelectedCount != 20 || nextRes.Selected[0].RootThreadID != "fresh-21" || nextRes.Selected[1].RootThreadID != "unreadable-00" || nextRes.PendingTotal != 20 || nextRes.NextPendingOffset != 19 {
			t.Fatalf("P2-08 fresh-first + pending rotation mismatch: got %+v", nextRes)
		}
		evsS, corrS, _ := readLedgerEvents(dirStarve, loaded)
		stS := ComputeLedgerState(loaded, evsS, corrS, "proj", nil)
		if len(stS.EvidencePending) != 20 || len(stS.DismissedTasks) != 0 {
			t.Fatalf("P2-08 must keep 20 pending and 0 dismissed, got pending=%d dismissed=%d", len(stS.EvidencePending), len(stS.DismissedTasks))
		}
	}
}

func TestRound18FinalRegressions(t *testing.T) {
	repo := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(repo)
	if err != nil {
		t.Fatalf("load repo: %v", err)
	}
	marker := "R18SYNTHMARKER555444333"
	signKey := "OPENGENT_AUTH__SIGNING_KEY"

	// 1. P1-01: Prose before AND after YAML (with anchor/alias & merge), plus Markdown blockquote fenced YAML!
	yamlRejects := map[string]string{
		"prose_wrap_alias": "Before prose line\nref: &k " + signKey + "\nenv:\n  - name: *k\n    value: " + marker + "\nAfter prose line\n",
		"prose_wrap_merge": "Before prose line\nbase: &b\n  name: " + signKey + "\nenv:\n  - <<: *b\n    value: " + marker + "\nAfter prose line\n",
		"blockquote_fence": "> Intro\n> ```yaml\n> ref: &k " + signKey + "\n> env:\n>   - name: *k\n>     value: " + marker + "\n> ```\n> Outro\n",
		"blockquote_merge": "> Intro\n> ```yaml\n> base: &b\n>   name: " + signKey + "\n> env:\n>   - <<: *b\n>     value: " + marker + "\n> ```\n",
		"blockquote_raw":   "> Intro\n> ref: &k " + signKey + "\n> env:\n>   - name: *k\n>     value: " + marker + "\n> Outro\n",
	}
	for name, payload := range yamlRejects {
		dir := t.TempDir()
		rawScore, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "t-yaml", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{
				"efficiency": {Label: "mostly_efficient", Category: "pass", Summary: payload},
			},
		})
		var out bytes.Buffer
		if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawScore), &out); err == nil ||
			bytes.Contains(out.Bytes(), []byte(marker)) || strings.Contains(err.Error(), marker) {
			t.Fatalf("P1-01/%s leaked marker or accepted: err=%v out=%s", name, err, out.String())
		}
		if rawEv, _ := os.ReadFile(filepath.Join(dir, eventsV2Name)); bytes.Contains(rawEv, []byte(marker)) {
			t.Fatalf("P1-01/%s persisted marker in events-v2.jsonl", name)
		}
	}
	// Safe controls in blockquote/prose-wrapped YAML must remain accepted!
	for name, payload := range map[string]string{
		"blockquote_redacted": "> ```yaml\n> ref: &k " + signKey + "\n> env:\n>   - name: *k\n>     value: \"[REDACTED]\"\n> ```\n",
		"prose_valueFrom":     "Before\nenv:\n  - name: " + signKey + "\n    valueFrom:\n      secretKeyRef:\n        name: app-secrets\n        key: signing_key\nAfter\n",
	} {
		if err := checkNoSecrets(payload); err != nil {
			t.Fatalf("P1-01 safe control %s rejected: %v", name, err)
		}
	}

	// 2. P1-02, P1-03, P2-07 & P2-09: Subprocess tests for spoofed " for flag -" values, quiet Makefile targets,
	// explicit empty --ledger-dir / FACTORY_LEDGER_DIR, and API_KEY=[REDACTED] dry-run + live parity!
	{
		bin := filepath.Join(t.TempDir(), "factoryctl-r18-bin")
		if out, berr := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); berr != nil {
			t.Fatalf("build subprocess binary: %v\n%s", berr, string(out))
		}
		// P1-02: Invalid flag values embedding " for flag -<marker>" must NEVER echo marker in stderr!
		for _, args := range [][]string{
			{"check", "--repo", repo, "--json=x for flag -" + marker},
			{"report", "--repo", repo, "--ledger-dir", t.TempDir(), "--new-tasks=x for flag -" + marker},
			{"select-candidates", "--repo", repo, "--ledger-dir", t.TempDir(), "--scored-in-cycle=x for flag -" + marker},
			{"check", "--repo", repo, "--" + marker},
		} {
			cmd := exec.Command(bin, args...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err == nil || bytes.Contains(stdout.Bytes(), []byte(marker)) || bytes.Contains(stderr.Bytes(), []byte(marker)) {
				t.Fatalf("P1-02 spoofed flag leaked marker for %v: err=%v out=%s stderr=%s", args, err, stdout.String(), stderr.String())
			}
		}

		// P2-07: Explicit empty --ledger-dir "" MUST fail without writing to $HOME default ledger!
		isoHome := t.TempDir()
		rawScore, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "t-empty-dir", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		})
		cmdEmpty := exec.Command(bin, "score-record", "--repo", repo, "--ledger-dir", "", "--judge-driver", "drv", "--judge-model", "mdl")
		cmdEmpty.Stdin = bytes.NewReader(rawScore)
		cmdEmpty.Env = append(os.Environ(), "HOME="+isoHome)
		if out, err := cmdEmpty.CombinedOutput(); err == nil {
			t.Fatalf("P2-07: explicit empty --ledger-dir must fail, got success: %s", string(out))
		}
		if _, statErr := os.Stat(filepath.Join(isoHome, ".opengent", "factory-self-improvement")); !os.IsNotExist(statErr) {
			t.Fatalf("P2-07: explicit empty --ledger-dir touched default $HOME ledger!")
		}

		// P1-03 & P2-07 via real Makefile recipes (using quiet @ recipes & origin check)!
		goPathOut, _ := exec.Command("go", "env", "GOPATH").Output()
		goCacheOut, _ := exec.Command("go", "env", "GOCACHE").Output()
		baseMakeEnv := append(os.Environ(),
			"HOME="+isoHome,
			"GOPATH="+strings.TrimSpace(string(goPathOut)),
			"GOCACHE="+strings.TrimSpace(string(goCacheOut)),
		)
		for _, target := range []string{"factory-migrate", "factory-report"} {
			mkSecret := exec.Command("make", "-C", repo, target, "FACTORY_LEDGER_DIR=/tmp/"+signKey+"="+marker)
			mkSecret.Env = baseMakeEnv
			var mOut, mErr bytes.Buffer
			mkSecret.Stdout = &mOut
			mkSecret.Stderr = &mErr
			if err := mkSecret.Run(); err == nil || bytes.Contains(mOut.Bytes(), []byte(marker)) || bytes.Contains(mErr.Bytes(), []byte(marker)) {
				t.Fatalf("P1-03: make %s echoed secret FACTORY_LEDGER_DIR or succeeded: err=%v out=%s stderr=%s", target, err, mOut.String(), mErr.String())
			}
			mkEmpty := exec.Command("make", "-C", repo, target, "FACTORY_LEDGER_DIR=")
			mkEmpty.Env = baseMakeEnv
			if out, err := mkEmpty.CombinedOutput(); err == nil {
				t.Fatalf("P2-07: make %s FACTORY_LEDGER_DIR='' must fail without creating default ledger, got ok: %s", target, string(out))
			}
		}
		if _, statErr := os.Stat(filepath.Join(isoHome, ".opengent", "factory-self-improvement")); !os.IsNotExist(statErr) {
			t.Fatalf("P2-07: make FACTORY_LEDGER_DIR='' created default $HOME ledger!")
		}

		// P2-09: Masked directory name API_KEY=[REDACTED] must fail consistently in BOTH dry-run and real migration BEFORE creating any backup!
		maskedDir := filepath.Join(t.TempDir(), "API_KEY=[REDACTED]")
		if err := os.MkdirAll(maskedDir, 0o700); err != nil {
			t.Fatal(err)
		}
		v1Line := `{"timestamp":"2026-12-11T12:00:00Z","threadId":"old-1","link":"https://example.invalid/t/1","title":"ok","efficiency":{"label":"mostly_efficient","score":0.8,"category":"pass","reason":"ok"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass","reason":"ok"},"resolved":false,"prUrl":""}` + "\n"
		_ = os.WriteFile(filepath.Join(maskedDir, v1ScoresName), []byte(v1Line), 0o600)
		if _, err := MigrateV1Ledger(loaded, maskedDir, "proj", true); err == nil {
			t.Fatalf("P2-09: dry-run must reject masked dir whose child backup path matches secret pattern")
		}
		if _, err := MigrateV1Ledger(loaded, maskedDir, "proj", false); err == nil {
			t.Fatalf("P2-09: real migration must reject masked dir before writing backup")
		}
		entries, _ := os.ReadDir(maskedDir)
		for _, ent := range entries {
			if ent.Name() != v1ScoresName {
				t.Fatalf("P2-09: real migration created %s before rejecting backup path", ent.Name())
			}
		}
	}

	// 3. P2-01: After verification + 3 same-cause post-merge recurrences, proposal_created transitions status
	// to "proposed" on replay and updates lastTransitionAt!
	{
		dir := t.TempDir()
		_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "seed", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl")
		ref := LedgerFinding{Category: "cause", RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/88", MergedAt: "2026-12-11T12:00:00Z"}
		_, _, _ = RecordFindingTransition(loaded, dir, FindingInput{ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T12:00:00Z", Finding: ref})
		for i := range 20 {
			_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("clean-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T13:00:00Z", TaskFinishedAt: "2026-12-11T13:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl")
		}
		verRef := LedgerFinding{Category: "cause", RefType: "pr", RefURL: ref.RefURL}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T14:00:00Z", Finding: verRef}); err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("rec-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T15:00:00Z", TaskFinishedAt: "2026-12-11T15:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
			}, "rev", "drv", "mdl")
		}
		propRef := LedgerFinding{Category: "cause", Note: "follow-up proposal after recurrence"}
		_, stProp, err := RecordFindingTransition(loaded, dir, FindingInput{ProjectID: "proj", Event: "proposal_created", RecordedAt: "2026-12-11T16:00:00Z", Finding: propRef})
		if err != nil {
			t.Fatalf("P2-01 proposal_created failed: %v", err)
		}
		if stProp.Findings["cause"].Status != "proposed" || stProp.Findings["cause"].LastTransitionAt != "2026-12-11T16:00:00Z" {
			t.Fatalf("P2-01 proposal_created after recurrence ignored on replay: %+v", stProp.Findings["cause"])
		}
	}

	// 4. P2-02: Partial score (1 of 2 scorers) + pending + dismissal stays backward-compatible (corrupt=0),
	// allows executing SelectCandidates dismissal hints, and blocks subsequent writes on that attempt while allowing other tasks!
	{
		dir := t.TempDir()
		evFalse := false
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "partial-1", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "partial-1", RunID: "r1", Status: "completed", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "partial-1", RunID: "r1", Status: "completed", DismissReason: "not_applicable",
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatalf("P2-02 partial score + pending + dismissal must succeed: %v", err)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		if corr != 0 || len(evs) != 3 {
			t.Fatalf("P2-02 backward-compatible partial+dismissal must have corrupt=0: corr=%d evs=%d", corr, len(evs))
		}
		// Other tasks can still be written cleanly!
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "other-1", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:00:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatalf("P2-02 other task write must not be blocked: %v", err)
		}
		// Further scoring on partial-1 after terminal dismissal is blocked!
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "partial-1", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T12:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"test-quality": {Label: "well_tested", Category: "pass"}},
		}, "rev", "drv", "mdl"); err == nil {
			t.Fatalf("P2-02 scoring partial-1 after terminal dismissal must be rejected")
		}
	}

	// 5. P2-03: Legacy ledger with space-padded projectId (" proj ") normalizes cleanly across state, selection, and scoring!
	{
		dir := t.TempDir()
		evFalse := false
		padDismiss := LedgerEvent{
			SchemaVersion: 2, Event: "evidence_dismissed", EventID: "evt-pad-proj-dis",
			RecordedAt: "2026-12-11T10:00:00Z", ProjectID: " proj ", Source: "live",
			Task:             &LedgerTaskRef{RootThreadID: "t-pad", RunID: "r1", Status: "completed"},
			EvidenceComplete: &evFalse, DismissReason: "excluded_self_improvement",
		}
		rawPad, _ := marshalJSONNoEscape(padDismiss)
		_ = os.WriteFile(filepath.Join(dir, eventsV2Name), append(rawPad, '\n'), 0o600)
		evs, corr, _ := readLedgerEvents(dir, loaded)
		if corr != 0 || len(evs) != 1 {
			t.Fatalf("P2-03 padded projectId event must read cleanly: corr=%d evs=%d", corr, len(evs))
		}
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		rows := []T3ThreadSummary{{ThreadID: "t-pad", ProjectID: "proj", LatestRunID: "r1", Status: "completed"}}
		sel, serr := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", Threads: &rows}, "proj", "")
		if serr != nil || sel.SelectedCount != 0 || sel.SkippedCount != 1 || sel.Skipped[0].Reason != "dismissed:excluded_self_improvement" {
			t.Fatalf("P2-03 canonical projectId query missed padded legacy dismissal: err=%v sel=%+v", serr, sel)
		}
	}

	// 6. P2-04: Unscoped row with same bare threadId in projects A and B (only A bound) emits ONLY A's hint (with ProjectID="A")!
	{
		selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
		st := LedgerStateV2{
			EvidencePending: []string{
				taskKeyFor("proj-A", "shared-bare", "r1"),
				taskKeyFor("proj-B", "shared-bare", "r1"),
			},
		}
		rows := []T3ThreadSummary{{ThreadID: "shared-bare", LatestRunID: "r1", Status: "completed"}}
		sel, err := SelectCandidates(loaded, st, T3ThreadListInput{
			ScheduledTasks: []T3ScheduledTask{{ScheduledTaskID: selfTaskID, ProjectID: "proj-A", BoundThreadID: "shared-bare"}},
			Threads:        &rows,
		}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(sel.PendingDismissals) != 1 || sel.PendingDismissals[0].ProjectID != "proj-A" || sel.PendingDismissals[0].RootThreadID != "shared-bare" {
			t.Fatalf("P2-04 cross-project dismissal leaked! want only proj-A hint, got %+v", sel.PendingDismissals)
		}
	}

	// 7. P2-05: Duplicate rows for the same pending run with conflicting timestamps (13:00 vs 11:00 around 12:00 V1 cutoff)
	// must NEVER both select and recommend dismissal, and MUST produce identical results in both row orders!
	{
		st := LedgerStateV2{
			LegacyCutoffs:   map[string]string{legacyCutoffKey("proj", "t-dup"): "2026-12-11T12:00:00Z"},
			EvidencePending: []string{taskKeyFor("proj", "t-dup", "r1")},
		}
		r13 := T3ThreadSummary{ThreadID: "t-dup", ProjectID: "proj", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T13:00:00Z", FirstMessageID: "ordinary"}
		r11 := T3ThreadSummary{ThreadID: "t-dup", ProjectID: "proj", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T11:00:00Z", FirstMessageID: "ordinary"}
		for _, order := range [][]T3ThreadSummary{{r13, r11}, {r11, r13}} {
			rows := order
			sel, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", Threads: &rows}, "proj", "")
			if err != nil {
				t.Fatal(err)
			}
			if sel.SelectedCount != 0 || len(sel.PendingDismissals) != 0 {
				t.Fatalf("P2-05 conflicting duplicate timestamps must select 0 and dismiss 0 in both orders: sel=%+v", sel)
			}
		}
	}

	// 8. P2-06: Re-scoring 1 of 3 existing failing tasks under a changed rubric returns newTasksDelta=0 & newTaskScored=false!
	{
		dir := t.TempDir()
		for i := range 3 {
			rawS, _ := json.Marshal(JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("fail-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{
					"efficiency":   {Label: "mostly_inefficient", Category: "same_cause"},
					"test-quality": {Label: "well_tested", Category: "pass"},
				},
			})
			var out bytes.Buffer
			if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawS), &out); err != nil {
				t.Fatal(err)
			}
			var parsed struct {
				NewTaskScored bool `json:"newTaskScored"`
				NewTasksDelta int  `json:"newTasksDelta"`
			}
			_ = json.Unmarshal(out.Bytes(), &parsed)
			if !parsed.NewTaskScored || parsed.NewTasksDelta != 1 {
				t.Fatalf("P2-06 brand-new task must return newTaskScored=true delta=1, got %+v", parsed)
			}
		}
		// Change rubric digest on a copied repo fixture and rescore fail-0 -> MUST return newTasksDelta=0!
		rootNewRubric := copyFactoryFixture(t)
		effPath := filepath.Join(rootNewRubric, ".factory", "scorers", "efficiency", "scorer.md")
		origEff, _ := os.ReadFile(effPath)
		_ = os.WriteFile(effPath, append(origEff, []byte("\n<!-- rubric bump -->\n")...), 0o600)
		rawRescore, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "fail-0", RunID: "r1", Status: "completed", Supersede: true,
			RecordedAt: "2026-12-11T12:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{
				"efficiency":   {Label: "mostly_inefficient", Category: "same_cause"},
				"test-quality": {Label: "well_tested", Category: "pass"},
			},
		})
		var rescoreOut bytes.Buffer
		if err := run([]string{"score-record", "--repo", rootNewRubric, "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawRescore), &rescoreOut); err != nil {
			t.Fatalf("P2-06 rubric rescore failed: %v", err)
		}
		var rescoreParsed struct {
			NewTaskScored bool `json:"newTaskScored"`
			NewTasksDelta int  `json:"newTasksDelta"`
			Total         int  `json:"total"`
		}
		_ = json.Unmarshal(rescoreOut.Bytes(), &rescoreParsed)
		if rescoreParsed.NewTaskScored || rescoreParsed.NewTasksDelta != 0 || rescoreParsed.Total != 3 {
			t.Fatalf("P2-06 rubric rescore must return newTasksDelta=0 total=3, got %+v", rescoreParsed)
		}
	}

	// 9. P2-08: 220 unreadable pending attempts + 1 fresh readable candidate at index 221:
	// fresh-221 is selected immediately on call 1, AND circular --pending-offset advances fairly across all 220 pending attempts!
	{
		var pendingKeys []string
		var rows []T3ThreadSummary
		for i := range 220 {
			tid := fmt.Sprintf("pend-%03d", i)
			pendingKeys = append(pendingKeys, taskKeyFor("proj", tid, "r1"))
			rows = append(rows, T3ThreadSummary{ThreadID: tid, ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T15:00:00Z"})
		}
		rows = append(rows, T3ThreadSummary{ThreadID: "fresh-221", ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T15:05:00Z"})
		st := LedgerStateV2{EvidencePending: pendingKeys}
		sel1, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", Threads: &rows}, "proj", "")
		if err != nil {
			t.Fatal(err)
		}
		if sel1.SelectedCount != 20 || sel1.Selected[0].RootThreadID != "fresh-221" || sel1.PendingTotal != 220 || sel1.NextPendingOffset != 19 {
			t.Fatalf("P2-08 fresh-221 starved behind 220 pending attempts: %+v", sel1)
		}
		// Now remove fresh-221 (simulate scored) and advance across all 220 pending attempts in 11 bounded passes using NextPendingOffset!
		pendingOnly := rows[:220]
		visited := map[string]bool{}
		offset := 0
		for pass := range 11 {
			selP, perr := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", PendingOffset: offset, Threads: &pendingOnly}, "proj", "")
			if perr != nil || selP.SelectedCount != 20 {
				t.Fatalf("P2-08 pass %d failed: err=%v count=%d", pass, perr, selP.SelectedCount)
			}
			for _, c := range selP.Selected {
				visited[c.RootThreadID] = true
			}
			offset = selP.NextPendingOffset
		}
		if len(visited) != 220 || offset != 0 {
			t.Fatalf("P2-08 circular pending rotation failed to cover all 220 pending runs cleanly: visited=%d finalOffset=%d", len(visited), offset)
		}
	}
}

func TestRound19FinalRegressions(t *testing.T) {
	repo := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(repo)
	if err != nil {
		t.Fatalf("load repo: %v", err)
	}
	marker := "R19SYNTHMARKER777888999"
	signKey := "OPENGENT_AUTH__SIGNING_KEY"

	// 1. P1-01: Leading prose containing a colon ("Build failed at 10:30 UTC.") before YAML alias/merge + trailing prose.
	for name, payload := range map[string]string{
		"colon_prose_alias":          "Build failed at 10:30 UTC.\nref: &k " + signKey + "\nenv:\n  - name: *k\n    value: " + marker + "\nAfter prose.\n",
		"colon_prose_both_sides":     "Build failed at 10:30 UTC.\nbase: &b\n  name: " + signKey + "\nenv:\n  - <<: *b\n    value: " + marker + "\nDone at 10:45 UTC.\n",
		"colon_prose_no_trail_alias": "Build failed at 10:30 UTC.\nref: &k " + signKey + "\nenv:\n  - name: *k\n    value: " + marker + "\n",
	} {
		dir := t.TempDir()
		rawScore, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "t-p101", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{
				"efficiency": {Label: "mostly_efficient", Category: "pass", Summary: payload},
			},
		})
		var out bytes.Buffer
		if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawScore), &out); err == nil ||
			bytes.Contains(out.Bytes(), []byte(marker)) || strings.Contains(err.Error(), marker) {
			t.Fatalf("P1-01/%s leaked marker or accepted: err=%v out=%s", name, err, out.String())
		}
		if rawEv, _ := os.ReadFile(filepath.Join(dir, eventsV2Name)); bytes.Contains(rawEv, []byte(marker)) {
			t.Fatalf("P1-01/%s persisted marker in events-v2.jsonl", name)
		}
	}

	// 2. P1-03 & P2-07: Make -n / Bash syntax error must NEVER expose FACTORY_LEDGER_DIR;
	// stray positional args or omitted flag values must NEVER redirect writes to $HOME!
	{
		isoHome := t.TempDir()
		goPathOut, _ := exec.Command("go", "env", "GOPATH").Output()
		goCacheOut, _ := exec.Command("go", "env", "GOCACHE").Output()
		baseEnv := append(os.Environ(),
			"HOME="+isoHome,
			"GOPATH="+strings.TrimSpace(string(goPathOut)),
			"GOCACHE="+strings.TrimSpace(string(goCacheOut)),
		)
		secretDir := "/tmp/" + signKey + "=" + marker
		for _, target := range []string{"factory-migrate", "factory-report"} {
			// make -n must NOT print secretDir!
			mkDry := exec.Command("make", "-n", "-C", repo, target, "FACTORY_LEDGER_DIR="+secretDir)
			mkDry.Env = baseEnv
			outDry, _ := mkDry.CombinedOutput()
			if bytes.Contains(outDry, []byte(marker)) {
				t.Fatalf("P1-03: make -n %s leaked FACTORY_LEDGER_DIR: %s", target, string(outDry))
			}
			// Syntax error in FACTORY_ARGS must NOT echo secretDir!
			mkSyn := exec.Command("make", "-C", repo, target, "FACTORY_LEDGER_DIR="+secretDir, "FACTORY_ARGS=--project-id ui (test)")
			mkSyn.Env = baseEnv
			outSyn, errSyn := mkSyn.CombinedOutput()
			if errSyn == nil || bytes.Contains(outSyn, []byte(marker)) {
				t.Fatalf("P1-03: make %s with shell syntax error leaked FACTORY_LEDGER_DIR: err=%v out=%s", target, errSyn, string(outSyn))
			}
		}

		// P2-07: Stray positional argument or omitted --judge-driver value must reject BEFORE resolving ledger (never touch $HOME)!
		bin := filepath.Join(t.TempDir(), "factoryctl-r19-bin")
		if out, berr := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); berr != nil {
			t.Fatalf("build subprocess binary: %v\n%s", berr, string(out))
		}
		rawScore, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "t-pos", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		})
		rehDir := t.TempDir()
		for _, args := range [][]string{
			{"score-record", "stray-positional", "--repo", repo, "--ledger-dir", rehDir, "--judge-driver", "drv", "--judge-model", "mdl"},
			{"score-record", "--repo", repo, "--judge-driver", "--ledger-dir", rehDir, "--judge-model", "mdl"},
			{"score-record", "--repo", repo, "--judge-driver", "--ledger-dir", "", "--judge-model", "mdl"},
		} {
			cmd := exec.Command(bin, args...)
			cmd.Stdin = bytes.NewReader(rawScore)
			cmd.Env = baseEnv
			if out, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("P2-07: expected failure for %v, got success: %s", args, string(out))
			}
		}
		if _, statErr := os.Stat(filepath.Join(isoHome, ".opengent", "factory-self-improvement")); !os.IsNotExist(statErr) {
			t.Fatalf("P2-07: unparsed flags silently created/wrote to default $HOME ledger!")
		}
	}

	// 3. P2-02a: Rubric rollback (A -> B -> pending + dismiss -> restore A) keeps corruptLines=0,
	// preserves dismissal, and allows writes to another project!
	{
		dir := t.TempDir()
		rootB := copyFactoryFixture(t)
		effPath := filepath.Join(rootB, ".factory", "scorers", "efficiency", "scorer.md")
		origEff, _ := os.ReadFile(effPath)
		_ = os.WriteFile(effPath, append(origEff, []byte("\n<!-- rubric B -->\n")...), 0o600)
		loadedB, err := LoadAndValidateFactory(rootB)
		if err != nil {
			t.Fatal(err)
		}
		// Fully score under rubric A.
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj-A", RootThreadID: "t-roll", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{
				"efficiency":   {Label: "mostly_efficient", Category: "pass"},
				"test-quality": {Label: "well_tested", Category: "pass"},
			},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		// Under rubric B, record pending + dismissal.
		evFalse := false
		if _, _, err := RecordJudgeScores(loadedB, dir, JudgeInput{
			ProjectID: "proj-A", RootThreadID: "t-roll", RunID: "r1", Status: "completed", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordJudgeScores(loadedB, dir, JudgeInput{
			ProjectID: "proj-A", RootThreadID: "t-roll", RunID: "r1", Status: "completed", DismissReason: "not_applicable",
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		// Restore rubric A (loaded): replay MUST stay corrupt=0, dismissal intact, and another project can write!
		evs, corr, rerr := readLedgerEvents(dir, loaded)
		if rerr != nil || corr != 0 || len(evs) != 3 {
			t.Fatalf("P2-02a rubric rollback corrupted valid history: err=%v corr=%d evs=%d", rerr, corr, len(evs))
		}
		stA := ComputeLedgerState(loaded, evs, corr, "proj-A", nil)
		if stA.DismissedTasks[taskKeyFor("proj-A", "t-roll", "r1")] != "not_applicable" {
			t.Fatalf("P2-02a dismissal lost after rubric rollback: %+v", stA.DismissedTasks)
		}
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj-B", RootThreadID: "t-other", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:00:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatalf("P2-02a rubric rollback blocked writes to another project: %v", err)
		}
	}

	// 4. P2-02b: Dismissed partial scores MUST be excluded from effective failures, metrics, gate, and verification windows!
	{
		dir := t.TempDir()
		for i := range 3 {
			tid := fmt.Sprintf("part-fail-%d", i)
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: tid, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "bad_cause"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: tid, RunID: "r1", Status: "completed", DismissReason: "excluded_self_improvement",
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		// One fresh passing task MUST see 0 unresolved failures and proposalAllowed=false!
		_, stGate, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "fresh-pass", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:00:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl")
		if err != nil {
			t.Fatal(err)
		}
		if stGate.TotalTasksScored != 1 || stGate.Gate.UnresolvedUniqueTasks != 0 || stGate.Gate.ProposalAllowed {
			t.Fatalf("P2-02b dismissed partial failures leaked into gate/metrics: total=%d gate=%+v", stGate.TotalTasksScored, stGate.Gate)
		}

		// Verification window check: 19 real post-merge tasks + 1 dismissed partial task MUST NOT satisfy 20-task window!
		dirVer := t.TempDir()
		_, _, _ = RecordJudgeScores(loaded, dirVer, JudgeInput{
			ProjectID: "proj", RootThreadID: "seed", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl")
		ref := LedgerFinding{Category: "cause", RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/99", MergedAt: "2026-12-11T12:00:00Z"}
		_, _, _ = RecordFindingTransition(loaded, dirVer, FindingInput{ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T12:00:00Z", Finding: ref})
		for i := range 19 {
			_, _, _ = RecordJudgeScores(loaded, dirVer, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("pm-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T13:00:00Z", TaskFinishedAt: "2026-12-11T13:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl")
		}
		// 20th task is partially scored then dismissed!
		_, _, _ = RecordJudgeScores(loaded, dirVer, JudgeInput{
			ProjectID: "proj", RootThreadID: "pm-dismissed", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T13:30:00Z", TaskFinishedAt: "2026-12-11T13:30:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl")
		_, _, _ = RecordJudgeScores(loaded, dirVer, JudgeInput{
			ProjectID: "proj", RootThreadID: "pm-dismissed", RunID: "r1", Status: "completed", DismissReason: "excluded_self_improvement",
		}, "rev", "drv", "mdl")
		verRef := LedgerFinding{Category: "cause", RefType: "pr", RefURL: ref.RefURL}
		if _, _, err := RecordFindingTransition(loaded, dirVer, FindingInput{ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T14:00:00Z", Finding: verRef}); err == nil {
			t.Fatalf("P2-02b dismissed partial task must NOT count toward 20-task verification window")
		}
	}

	// 5. P2-03: Legacy finding event with space-padded projectId (" proj ") and canonical taskKey ("proj|t1|r1") replays cleanly!
	{
		dir := t.TempDir()
		evTrue := true
		scoreEv := LedgerEvent{
			SchemaVersion: 2, Event: "task_scored", EventID: "evt-pad-score",
			RecordedAt: "2026-12-11T10:00:00Z", ProjectID: " proj ", Source: "live",
			Task:             &LedgerTaskRef{RootThreadID: "t1", RunID: "r1", Status: "completed", FinishedAt: "2026-12-11T10:00:00Z"},
			EvidenceComplete: &evTrue,
			Factory:          &LedgerFactoryMeta{Revision: "rev", Digest: loaded.Digest, JudgeDriver: "drv", JudgeModel: "mdl"},
			Scores: map[string]LedgerScore{
				"efficiency": {Version: 1, RubricDigest: loaded.Scorers["efficiency"].RubricDigest, Label: "mostly_inefficient", Score: 0.4, PassingScore: 0.5, Passed: false, Applicable: true, Category: "cause", Summary: "fail"},
			},
		}
		prOpenEv := LedgerEvent{
			SchemaVersion: 2, Event: "pr_opened", EventID: "evt-pad-pr-open",
			RecordedAt: "2026-12-11T11:00:00Z", ProjectID: " proj ", Source: "live",
			Finding: &LedgerFinding{
				Categories: []string{"cause"},
				TaskKeys:   []string{"proj|t1|r1"},
				RefType:    "pr",
				RefURL:     "https://example.invalid/org/repo/pull/101",
			},
		}
		var buf bytes.Buffer
		for _, e := range []LedgerEvent{scoreEv, prOpenEv} {
			b, _ := marshalJSONNoEscape(e)
			buf.Write(b)
			buf.WriteByte('\n')
		}
		_ = os.WriteFile(filepath.Join(dir, eventsV2Name), buf.Bytes(), 0o600)
		evs, corr, rerr := readLedgerEvents(dir, loaded)
		if rerr != nil || corr != 0 || len(evs) != 2 {
			t.Fatalf("P2-03 padded projectId finding event failed replay: err=%v corr=%d evs=%d", rerr, corr, len(evs))
		}
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		if st.Findings["cause"].Status != "pr_open" {
			t.Fatalf("P2-03 expected pr_open, got %+v", st.Findings["cause"])
		}
	}

	// 6. P2-04: Unscoped binding with pending runs in projects A & B AND scoped rows supplied for BOTH projects -> 0 hints!
	{
		selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
		st := LedgerStateV2{
			EvidencePending: []string{
				taskKeyFor("proj-A", "shared-bare", "r1"),
				taskKeyFor("proj-B", "shared-bare", "r1"),
			},
		}
		rows := []T3ThreadSummary{
			{ThreadID: "shared-bare", ProjectID: "proj-A", LatestRunID: "r1", Status: "completed"},
			{ThreadID: "shared-bare", ProjectID: "proj-B", LatestRunID: "r1", Status: "completed"},
		}
		sel, err := SelectCandidates(loaded, st, T3ThreadListInput{
			ScheduledTasks: []T3ScheduledTask{{ScheduledTaskID: selfTaskID, ProjectID: "", BoundThreadID: "shared-bare"}},
			Threads:        &rows,
		}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(sel.PendingDismissals) != 0 {
			t.Fatalf("P2-04 unscoped binding must NOT dismiss ambiguous multi-project rows: %+v", sel.PendingDismissals)
		}
	}

	// 7. P2-06: 19 rubric rescores yield scoredOpsDelta=1, newTasksDelta=0; backfill with --scored-in-cycle 19 caps at 1 remaining!
	{
		dir := t.TempDir()
		rootB := copyFactoryFixture(t)
		effPath := filepath.Join(rootB, ".factory", "scorers", "efficiency", "scorer.md")
		origEff, _ := os.ReadFile(effPath)
		_ = os.WriteFile(effPath, append(origEff, []byte("\n<!-- rubric bump R19 -->\n")...), 0o600)
		var rows []T3ThreadSummary
		for i := range 25 {
			tid := fmt.Sprintf("rs-%02d", i)
			rows = append(rows, T3ThreadSummary{ThreadID: tid, ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T10:00:00Z"})
			if i < 19 {
				_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
					ProjectID: "proj", RootThreadID: tid, RunID: "r1", Status: "completed",
					RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
					Judgments: map[string]JudgeScoreItem{
						"efficiency":   {Label: "mostly_efficient", Category: "pass"},
						"test-quality": {Label: "well_tested", Category: "pass"},
					},
				}, "rev", "drv", "mdl")
			}
		}
		scoredOps := 0
		newTasks := 0
		for i := range 19 {
			rawRe, _ := json.Marshal(JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("rs-%02d", i), RunID: "r1", Status: "completed", Supersede: true,
				RecordedAt: "2026-12-11T12:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{
					"efficiency":   {Label: "mostly_efficient", Category: "pass"},
					"test-quality": {Label: "well_tested", Category: "pass"},
				},
			})
			var out bytes.Buffer
			if err := run([]string{"score-record", "--repo", rootB, "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawRe), &out); err != nil {
				t.Fatal(err)
			}
			var parsed struct {
				ScoredOpsDelta int `json:"scoredOpsDelta"`
				NewTasksDelta  int `json:"newTasksDelta"`
			}
			_ = json.Unmarshal(out.Bytes(), &parsed)
			scoredOps += parsed.ScoredOpsDelta
			newTasks += parsed.NewTasksDelta
		}
		if scoredOps != 19 || newTasks != 0 {
			t.Fatalf("P2-06 expected scoredOps=19 newTasks=0 after 19 rescores, got scoredOps=%d newTasks=%d", scoredOps, newTasks)
		}
		rawList, _ := json.Marshal(T3ThreadListInput{ProjectID: "proj", Threads: &rows})
		var selOut bytes.Buffer
		if err := run([]string{"select-candidates", "--repo", rootB, "--ledger-dir", dir, "--project-id", "proj", "--scored-in-cycle", fmt.Sprint(scoredOps), "--exclude-attempt", "rs-19|r1"}, bytes.NewReader(rawList), &selOut); err != nil {
			t.Fatal(err)
		}
		var selRes CandidateSelectionResult
		_ = json.Unmarshal(selOut.Bytes(), &selRes)
		if selRes.SelectedCount != 1 {
			t.Fatalf("P2-06 backfill after 19 rescores must select at most 1 remaining (batchSize=20), got %d", selRes.SelectedCount)
		}
	}

	// 8. P2-08: 220 pending runs, 2 passes per cycle, accumulating attemptedRuns within each cycle
	// AND carrying nextPendingOffset across cycles -> visits ALL 220 of 220 pending runs without skipping chunks!
	{
		var pendingKeys []string
		var rows []T3ThreadSummary
		for i := range 220 {
			tid := fmt.Sprintf("p220-%03d", i)
			pendingKeys = append(pendingKeys, taskKeyFor("proj", tid, "r1"))
			rows = append(rows, T3ThreadSummary{ThreadID: tid, ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T15:00:00Z"})
		}
		st := LedgerStateV2{EvidencePending: pendingKeys}
		visited := map[string]bool{}
		offset := 0
		for cycle := range 6 {
			var attempted []AttemptedRunRef
			for pass := range 2 {
				if len(visited) == 220 {
					break
				}
				sel, err := SelectCandidates(loaded, st, T3ThreadListInput{
					ProjectID:     "proj",
					PendingOffset: offset,
					AttemptedRuns: attempted,
					Threads:       &rows,
				}, "proj", "")
				if err != nil {
					t.Fatalf("P2-08 cycle %d pass %d failed: %v", cycle, pass, err)
				}
				if sel.SelectedCount != 20 {
					t.Fatalf("P2-08 cycle %d pass %d expected 20 selected, got %d", cycle, pass, sel.SelectedCount)
				}
				for _, c := range sel.Selected {
					visited[c.RootThreadID] = true
					attempted = append(attempted, AttemptedRunRef{ProjectID: "proj", RootThreadID: c.RootThreadID, RunID: c.RunID})
				}
				offset = sel.NextPendingOffset
			}
		}
		if len(visited) != 220 || offset != 0 {
			t.Fatalf("P2-08 2-pass-per-cycle with attemptedRuns missed candidates: visited=%d/220 finalOffset=%d", len(visited), offset)
		}
	}
}

func TestRound20FinalRegressions(t *testing.T) {
	repo := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(repo)
	if err != nil {
		t.Fatalf("load repo: %v", err)
	}
	marker := "R20SYNTHMARKER314159265"
	signKey := "OPENGENT_AUTH__SIGNING_KEY"

	// 1. P1-01: Indented YAML (2-space & 4-space Markdown) after prose, 13 timestamped prose lines,
	// and fail-closed on exhausted retry cap (40 colon-space prose lines before YAML credential cue), plus safe controls!
	thirteenTimestamps := strings.Repeat("Build failed at 10:30 UTC.\n", 13)
	fortyColonProse := strings.Repeat("Note: check step output\n", 40)
	for name, payload := range map[string]string{
		"indent2_alias":          "Build failed at 10:30 UTC.\n  ref: &k " + signKey + "\n  env:\n    - name: *k\n      value: " + marker + "\nAfter.\n",
		"indent2_merge":          "Build failed at 10:30 UTC.\n  base: &b\n    name: " + signKey + "\n  env:\n    - <<: *b\n      value: " + marker + "\nAfter.\n",
		"markdown_indent4":       "Build failed at 10:30 UTC.\n\n    ref: &k " + signKey + "\n    env:\n      - name: *k\n        value: " + marker + "\n",
		"markdown_indent4_nocol": "Intro sentence without colon\n\n    name: " + signKey + "\n    value: " + marker + "\n",
		"markdown_indent4_mrg":   "Build failed at 10:30 UTC.\n\n    base: &b\n      name: " + signKey + "\n    env:\n      - <<: *b\n        value: " + marker + "\n",
		"thirteen_ts_alias":      thirteenTimestamps + "ref: &k " + signKey + "\nenv:\n  - name: *k\n    value: " + marker + "\n",
		"thirteen_ts_merge":      thirteenTimestamps + "base: &b\n  name: " + signKey + "\nenv:\n  - <<: *b\n    value: " + marker + "\n",
		"forty_prose_exhausted":  fortyColonProse + "ref: &k " + signKey + "\nenv:\n  - name: *k\n    value: " + marker + "\n",
	} {
		dir := t.TempDir()
		rawScore, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "t-r20-yaml", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{
				"efficiency": {Label: "mostly_efficient", Category: "pass", Summary: payload},
			},
		})
		var out bytes.Buffer
		if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawScore), &out); err == nil ||
			bytes.Contains(out.Bytes(), []byte(marker)) || strings.Contains(err.Error(), marker) {
			t.Fatalf("P1-01/%s leaked marker or accepted: err=%v out=%s", name, err, out.String())
		}
		if rawEv, _ := os.ReadFile(filepath.Join(dir, eventsV2Name)); bytes.Contains(rawEv, []byte(marker)) {
			t.Fatalf("P1-01/%s persisted marker in events-v2.jsonl", name)
		}
	}
	for name, safePayload := range map[string]string{
		"indent4_redacted":  "Build failed at 10:30 UTC.\n\n    ref: &k " + signKey + "\n    env:\n      - name: *k\n        value: \"[REDACTED]\"\n",
		"indent2_valueFrom": "Build failed at 10:30 UTC.\n  env:\n    - name: " + signKey + "\n      valueFrom:\n        secretKeyRef:\n          name: app\n          key: signing_key\n",
		"forty_benign":      fortyColonProse + "Summary: all unit tests passed cleanly.\n",
	} {
		if err := checkNoSecrets(safePayload); err != nil {
			t.Fatalf("P1-01 safe control %s rejected: %v", name, err)
		}
	}

	// 2. P1-03 & P2-07: Raw FACTORY_ARGS transport never exposes sensitive args in make -n or syntax errors,
	// --args-from-env allowlists ONLY FACTORY_ARGS, and equals-form / repeated consumed flags NEVER touch $HOME!
	{
		isoHome := t.TempDir()
		goPathOut, _ := exec.Command("go", "env", "GOPATH").Output()
		goCacheOut, _ := exec.Command("go", "env", "GOCACHE").Output()
		baseEnv := append(os.Environ(),
			"HOME="+isoHome,
			"GOPATH="+strings.TrimSpace(string(goPathOut)),
			"GOCACHE="+strings.TrimSpace(string(goCacheOut)),
		)
		secretDir := "/tmp/" + signKey + "=" + marker
		for _, target := range []string{"factory-migrate", "factory-report"} {
			for _, fa := range []string{
				"--ledger-dir " + secretDir,
				"--ledger-dir " + secretDir + " --project-id ui (test)",
				"--project-id " + signKey + "=" + marker,
			} {
				mkDry := exec.Command("make", "-n", "-C", repo, target, "FACTORY_ARGS="+fa)
				mkDry.Env = baseEnv
				outDry, _ := mkDry.CombinedOutput()
				if bytes.Contains(outDry, []byte(marker)) {
					t.Fatalf("P1-03: make -n %s leaked FACTORY_ARGS (%q): %s", target, fa, string(outDry))
				}
				mkRun := exec.Command("make", "-C", repo, target, "FACTORY_ARGS="+fa)
				mkRun.Env = baseEnv
				outRun, errRun := mkRun.CombinedOutput()
				if errRun == nil || bytes.Contains(outRun, []byte(marker)) {
					t.Fatalf("P1-03: make %s leaked FACTORY_ARGS (%q) or succeeded: err=%v out=%s", target, fa, errRun, string(outRun))
				}
			}
		}

		// Disallow arbitrary env var probing via --args-from-env.
		var envOut bytes.Buffer
		if err := run([]string{"check", "--repo", repo, "--args-from-env", "AWS_SECRET_ACCESS_KEY"}, nil, &envOut); err == nil {
			t.Fatalf("P1-03: --args-from-env must reject non-allowlisted env var")
		}

		// P2-07: Equals-form consumed flags and repeated flags MUST fail BEFORE touching $HOME!
		bin := filepath.Join(t.TempDir(), "factoryctl-r20-bin")
		if out, berr := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); berr != nil {
			t.Fatalf("build subprocess binary: %v\n%s", berr, string(out))
		}
		rawScore, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "t-eq", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		})
		rehDir := t.TempDir()
		for _, args := range [][]string{
			{"score-record", "--repo", repo, "--judge-driver", "--ledger-dir=" + rehDir, "--judge-model", "mdl"},
			{"score-record", "--repo", repo, "--judge-driver", "--ledger-dir=", "--judge-model", "mdl"},
			{"score-record", "--repo", repo, "--judge-driver", "-ledger-dir=" + rehDir, "--judge-model", "mdl"},
			{"score-record", "--repo", repo, "--judge-driver", "--ledger-dir=" + rehDir, "--judge-driver", "antigravity", "--judge-model", "mdl"},
		} {
			cmd := exec.Command(bin, args...)
			cmd.Stdin = bytes.NewReader(rawScore)
			cmd.Env = baseEnv
			if out, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("P2-07: expected failure for %v, got success: %s", args, string(out))
			}
		}
		if _, statErr := os.Stat(filepath.Join(isoHome, ".opengent", "factory-self-improvement")); !os.IsNotExist(statErr) {
			t.Fatalf("P2-07: equals-form/repeated consumed flag redirected write to default $HOME ledger!")
		}
		// Control: stdin sentinel "-" still works cleanly!
		okCmd := exec.Command(bin, "score-record", "--repo", repo, "--ledger-dir", rehDir, "--input", "-", "--judge-driver", "drv", "--judge-model", "mdl")
		okCmd.Stdin = bytes.NewReader(rawScore)
		okCmd.Env = baseEnv
		if out, err := okCmd.CombinedOutput(); err != nil {
			t.Fatalf("P2-07 stdin sentinel '-' control failed: %v\n%s", err, string(out))
		}
	}

	// 3. P2-02b-1: Dismissing a partially scored task removes it from scoredThreads (reverting to prior valid run!)
	// and reports taskKey + effectiveTasksDelta=-1 so cycle task-key tracking subtracts it cleanly!
	{
		dir := t.TempDir()
		// Thread th-multi has an earlier valid run r1, then a partial run r2 that gets dismissed -> scoredThreads["th-multi"] must revert to "r1"!
		_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "th-multi", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{
				"efficiency":   {Label: "mostly_inefficient", Category: "hist_cause"},
				"test-quality": {Label: "well_tested", Category: "pass"},
			},
		}, "rev", "drv", "mdl")
		for i := range 2 {
			_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("hist-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:30:00Z", TaskFinishedAt: "2026-12-11T09:30:00Z",
				Judgments: map[string]JudgeScoreItem{
					"efficiency":   {Label: "mostly_inefficient", Category: "hist_cause"},
					"test-quality": {Label: "well_tested", Category: "pass"},
				},
			}, "rev", "drv", "mdl")
		}
		// Cycle begins: track NEW_TASK_KEYS_IN_CYCLE via score-record JSON output!
		newKeys := map[string]bool{}
		runScoreJSON := func(in JudgeInput, extraArgs ...string) struct {
			TaskKey             string `json:"taskKey"`
			NewTasksDelta       int    `json:"newTasksDelta"`
			EffectiveTasksDelta int    `json:"effectiveTasksDelta"`
		} {
			raw, _ := json.Marshal(in)
			var out bytes.Buffer
			args := append([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, extraArgs...)
			if err := run(args, bytes.NewReader(raw), &out); err != nil {
				t.Fatalf("score-record %v failed: %v", extraArgs, err)
			}
			var resp struct {
				TaskKey             string `json:"taskKey"`
				NewTasksDelta       int    `json:"newTasksDelta"`
				EffectiveTasksDelta int    `json:"effectiveTasksDelta"`
			}
			_ = json.Unmarshal(out.Bytes(), &resp)
			return resp
		}
		rPartial := runScoreJSON(JudgeInput{
			ProjectID: "proj", RootThreadID: "th-multi", RunID: "r2", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		})
		if rPartial.NewTasksDelta != 1 || rPartial.EffectiveTasksDelta != 1 || rPartial.TaskKey != "proj|th-multi|r2" {
			t.Fatalf("P2-02b-1 partial score response mismatch: %+v", rPartial)
		}
		newKeys[rPartial.TaskKey] = true

		evFalse := false
		_ = runScoreJSON(JudgeInput{
			ProjectID: "proj", RootThreadID: "th-multi", RunID: "r2", Status: "completed", EvidenceComplete: &evFalse,
		})
		rDismiss := runScoreJSON(JudgeInput{
			ProjectID: "proj", RootThreadID: "th-multi", RunID: "r2", Status: "completed",
		}, "--dismiss-reason", "excluded_self_improvement")
		if rDismiss.EffectiveTasksDelta != -1 || rDismiss.TaskKey != "proj|th-multi|r2" {
			t.Fatalf("P2-02b-1 dismissal response mismatch: %+v", rDismiss)
		}
		delete(newKeys, rDismiss.TaskKey)
		if len(newKeys) != 0 {
			t.Fatalf("P2-02b-1 expected 0 net new tasks after same-cycle dismissal")
		}
		// Report with len(newKeys) == 0 -> proposalAllowed MUST be false AND scoredThreads["th-multi"] MUST revert to "r1"!
		var repOut bytes.Buffer
		if err := run([]string{"report", "--repo", repo, "--ledger-dir", dir, "--project-id", "proj", "--new-tasks", fmt.Sprint(len(newKeys)), "--format", "json"}, nil, &repOut); err != nil {
			t.Fatal(err)
		}
		var repState LedgerStateV2
		_ = json.Unmarshal(repOut.Bytes(), &repState)
		if repState.Gate.ProposalAllowed || repState.ScoredThreads["th-multi"] != "r1" {
			t.Fatalf("P2-02b-1 gate/scoredThreads mismatch: proposalAllowed=%v scoredThreads=%+v", repState.Gate.ProposalAllowed, repState.ScoredThreads)
		}
	}

	// 4. P2-02b-2: Backward-compatible replay of historical pr_opened (from bef73abc) citing a dismissed partial taskKey
	// stays corruptLines=0, pr_open, excludes dismissed task from effective failures/coverage, allows writes to unrelated project,
	// while newly submitted finding-event citing a dismissed task is rejected!
	{
		dir := t.TempDir()
		for i := range 4 {
			_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("f-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
			}, "rev", "drv", "mdl")
		}
		_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "f-0", RunID: "r1", Status: "completed", DismissReason: "excluded_self_improvement",
		}, "rev", "drv", "mdl")
		// Live write citing dismissed f-0 MUST be rejected!
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_opened", RecordedAt: "2026-12-11T11:00:00Z",
			Finding: LedgerFinding{
				Categories: []string{"cause"},
				TaskKeys:   []string{"proj|f-0|r1", "proj|f-1|r1", "proj|f-2|r1", "proj|f-3|r1"},
				RefType:    "pr", RefURL: "https://example.invalid/org/repo/pull/202",
			},
		}); err == nil {
			t.Fatalf("P2-02b-2 live finding-event citing dismissed taskKey must be rejected")
		}
		// Historical ledger event written by bef73abc citing all 4 taskKeys MUST replay cleanly with corrupt=0 & pr_open!
		histPR := LedgerEvent{
			SchemaVersion: 2, Event: "pr_opened", EventID: "evt-hist-bef73abc-pr",
			RecordedAt: "2026-12-11T11:00:00Z", ProjectID: "proj", Source: "live",
			Finding: &LedgerFinding{
				Categories: []string{"cause"},
				TaskKeys:   []string{"proj|f-0|r1", "proj|f-1|r1", "proj|f-2|r1", "proj|f-3|r1"},
				RefType:    "pr", RefURL: "https://example.invalid/org/repo/pull/202",
			},
		}
		rawHist, _ := marshalJSONNoEscape(histPR)
		evPath := filepath.Join(dir, eventsV2Name)
		orig, _ := os.ReadFile(evPath)
		_ = os.WriteFile(evPath, append(orig, append(rawHist, '\n')...), 0o600)
		evs, corr, rerr := readLedgerEvents(dir, loaded)
		if rerr != nil || corr != 0 || len(evs) != 6 {
			t.Fatalf("P2-02b-2 historical bef73abc pr_opened failed replay: err=%v corr=%d evs=%d", rerr, corr, len(evs))
		}
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		if st.Findings["cause"].Status != "pr_open" || len(st.Findings["cause"].UniqueTaskKeys) != 3 {
			t.Fatalf("P2-02b-2 expected pr_open with 3 effective taskKeys (excluding dismissed f-0), got %+v", st.Findings["cause"])
		}
		// Unrelated project writes remain unblocked!
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj-other", RootThreadID: "o-1", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T12:00:00Z", TaskFinishedAt: "2026-12-11T12:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatalf("P2-02b-2 write to unrelated project failed: %v", err)
		}
	}

	// 5. P2-04: Ambiguous unscoped binding must NOT suppress needsScheduleOriginCheck AND must preserve ProjectID on candidates!
	{
		selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
		st := LedgerStateV2{
			EvidencePending: []string{
				taskKeyFor("proj-A", "shared-bare", "r1"),
				taskKeyFor("proj-B", "shared-bare", "r1"),
			},
		}
		rows := []T3ThreadSummary{
			{ThreadID: "shared-bare", ProjectID: "proj-A", LatestRunID: "r1", Status: "completed"},
			{ThreadID: "shared-bare", ProjectID: "proj-B", LatestRunID: "r1", Status: "completed"},
		}
		sel, err := SelectCandidates(loaded, st, T3ThreadListInput{
			ScheduledTasks: []T3ScheduledTask{{ScheduledTaskID: selfTaskID, ProjectID: "", BoundThreadID: "shared-bare"}},
			Threads:        &rows,
		}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(sel.PendingDismissals) != 0 || sel.SelectedCount != 2 {
			t.Fatalf("P2-04 expected 0 hints and 2 selected, got hints=%d sel=%+v", len(sel.PendingDismissals), sel)
		}
		seenProj := map[string]bool{}
		for _, c := range sel.Selected {
			if !c.NeedsScheduleOriginCheck || c.ProjectID == "" {
				t.Fatalf("P2-04 ambiguous binding suppressed origin check or dropped ProjectID: %+v", c)
			}
			seenProj[c.ProjectID] = true
		}
		if !seenProj["proj-A"] || !seenProj["proj-B"] {
			t.Fatalf("P2-04 missing project identities on multi-project candidates: %+v", sel.Selected)
		}
	}

	// 6. P2-06: Split-predecessor rubric rescores report exact appended event count (scoredOpsDelta=2)
	// AND --remaining-budget rejects multi-event appends exceeding remaining write budget BEFORE writing!
	{
		dir := t.TempDir()
		rootB := copyFactoryFixture(t)
		for _, scSlug := range []string{"efficiency", "test-quality"} {
			p := filepath.Join(rootB, ".factory", "scorers", scSlug, "scorer.md")
			orig, _ := os.ReadFile(p)
			_ = os.WriteFile(p, append(orig, []byte("\n<!-- R20 bump -->\n")...), 0o600)
		}
		// Seed 11 split-predecessor tasks (efficiency and test-quality in separate events).
		for i := range 11 {
			tid := fmt.Sprintf("split-%02d", i)
			_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: tid, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl")
			_, _, _ = RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: tid, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:05:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"test-quality": {Label: "well_tested", Category: "pass"}},
			}, "rev", "drv", "mdl")
		}
		// Ordinary rubric rescore (NO --supersede) on split-00 with --remaining-budget 1 MUST be rejected BEFORE appending!
		rawSplit0, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "split-00", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T12:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{
				"efficiency":   {Label: "mostly_efficient", Category: "pass"},
				"test-quality": {Label: "well_tested", Category: "pass"},
			},
		})
		beforeEvs, _, _ := readLedgerEvents(dir, loaded)
		var rejOut bytes.Buffer
		if err := run([]string{"score-record", "--repo", rootB, "--ledger-dir", dir, "--remaining-budget", "1", "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawSplit0), &rejOut); err == nil {
			t.Fatalf("P2-06: 2-event rubric rescore must fail when --remaining-budget is 1")
		}
		afterRejEvs, _, _ := readLedgerEvents(dir, loaded)
		if len(afterRejEvs) != len(beforeEvs) {
			t.Fatalf("P2-06: rejected over-budget write still appended events! before=%d after=%d", len(beforeEvs), len(afterRejEvs))
		}
		// Now run 10 split-predecessor rescores with remaining budget tracked -> exact 20 writes, scoredOps=20!
		scoredOps := 0
		for i := range 10 {
			rawS, _ := json.Marshal(JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("split-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T12:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{
					"efficiency":   {Label: "mostly_efficient", Category: "pass"},
					"test-quality": {Label: "well_tested", Category: "pass"},
				},
			})
			rem := 20 - scoredOps
			var out bytes.Buffer
			if err := run([]string{"score-record", "--repo", rootB, "--ledger-dir", dir, "--remaining-budget", fmt.Sprint(rem), "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawS), &out); err != nil {
				t.Fatalf("P2-06 rescore %d failed: %v", i, err)
			}
			var resp struct {
				ScoredOpsDelta int `json:"scoredOpsDelta"`
				NewTasksDelta  int `json:"newTasksDelta"`
			}
			_ = json.Unmarshal(out.Bytes(), &resp)
			if resp.ScoredOpsDelta != 2 || resp.NewTasksDelta != 0 {
				t.Fatalf("P2-06 expected scoredOpsDelta=2 newTasksDelta=0, got %+v", resp)
			}
			scoredOps += resp.ScoredOpsDelta
		}
		if scoredOps != 20 {
			t.Fatalf("P2-06 expected scoredOps=20, got %d", scoredOps)
		}
		// Backfill after 20 appended writes MUST select 0!
		rows := []T3ThreadSummary{{ThreadID: "split-10", ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T10:00:00Z"}}
		rawRows, _ := json.Marshal(T3ThreadListInput{ProjectID: "proj", Threads: &rows})
		var selOut bytes.Buffer
		if err := run([]string{"select-candidates", "--repo", rootB, "--ledger-dir", dir, "--project-id", "proj", "--scored-in-cycle", fmt.Sprint(scoredOps)}, bytes.NewReader(rawRows), &selOut); err != nil {
			t.Fatal(err)
		}
		var selRes CandidateSelectionResult
		_ = json.Unmarshal(selOut.Bytes(), &selRes)
		if selRes.SelectedCount != 0 {
			t.Fatalf("P2-06 backfill after 20 appended writes must select 0, got %d", selRes.SelectedCount)
		}
		// --remaining-budget 0 MUST reject any new write, while still permitting a 0-write idempotent replay!
		rawSplit10, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "split-10", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T12:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{
				"efficiency":   {Label: "mostly_efficient", Category: "pass"},
				"test-quality": {Label: "well_tested", Category: "pass"},
			},
		})
		var zeroOut bytes.Buffer
		if err := run([]string{"score-record", "--repo", rootB, "--ledger-dir", dir, "--remaining-budget", "0", "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawSplit10), &zeroOut); err == nil {
			t.Fatalf("P2-06: --remaining-budget 0 must reject a new score write")
		}
		var idemOut bytes.Buffer
		if err := run([]string{"score-record", "--repo", rootB, "--ledger-dir", dir, "--remaining-budget", "0", "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawSplit0), &idemOut); err != nil {
			t.Fatalf("P2-06: --remaining-budget 0 should allow 0-write idempotent replay: %v", err)
		}
	}
}

func TestRound21FinalRegressions(t *testing.T) {
	repo := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(repo)
	if err != nil {
		t.Fatalf("load repo: %v", err)
	}
	canary := "R21CANARY987654321"
	signKey := "OPENGENT_AUTH__SIGNING_KEY"

	// 1. P1-01: YAML block scalars (log: | and data.config.yaml: |) conceal embedded credentials -> MUST reject,
	// while safe controls (value: "[REDACTED]" and valueFrom) inside block scalars MUST pass!
	for name, payload := range map[string]string{
		"log_block_alias":  "log: |\n  ref: &k " + signKey + "\n  env:\n    - name: *k\n      value: " + canary + "\n",
		"data_config_yaml": "data:\n  config.yaml: |\n    base: &b\n      name: " + signKey + "\n    env:\n      - <<: *b\n        value: " + canary + "\n",
	} {
		dir := t.TempDir()
		rawScore, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "t-p1-01", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass", Summary: payload}},
		})
		var out bytes.Buffer
		if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawScore), &out); err == nil ||
			bytes.Contains(out.Bytes(), []byte(canary)) || strings.Contains(err.Error(), canary) {
			t.Fatalf("P1-01/%s accepted or leaked canary: err=%v out=%s", name, err, out.String())
		}
		if rawEv, _ := os.ReadFile(filepath.Join(dir, eventsV2Name)); bytes.Contains(rawEv, []byte(canary)) {
			t.Fatalf("P1-01/%s persisted canary in events-v2.jsonl", name)
		}
	}
	for name, safePayload := range map[string]string{
		"block_redacted":  "log: |\n  ref: &k " + signKey + "\n  env:\n    - name: *k\n      value: \"[REDACTED]\"\n",
		"block_valueFrom": "data:\n  config.yaml: |\n    env:\n      - name: " + signKey + "\n        valueFrom:\n          secretKeyRef:\n            name: app\n            key: signing_key\n",
	} {
		if err := checkNoSecrets(safePayload); err != nil {
			t.Fatalf("P1-01 safe control %s rejected: %v", name, err)
		}
	}

	// 2. P1-02: Structured credential values bypassing old 16-item cap (JSON, YAML sequence, validate-result, & V1 migration backup)!
	{
		vals17 := make([]string, 0, 17)
		for range 16 {
			vals17 = append(vals17, "[REDACTED]")
		}
		vals17 = append(vals17, canary)
		jsonOver16, _ := json.Marshal(map[string]any{"name": signKey, "value": vals17})
		yamlSeq := "name: " + signKey + "\nvalue:\n" + strings.Repeat("  - \"[REDACTED]\"\n", 16) + "  - " + canary + "\n"
		for name, payload := range map[string]string{
			"json_over_16": string(jsonOver16),
			"yaml_seq_17":  yamlSeq,
		} {
			dir := t.TempDir()
			rawScore, _ := json.Marshal(JudgeInput{
				ProjectID: "proj", RootThreadID: "t-p1-02", RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass", Summary: payload}},
			})
			var out bytes.Buffer
			if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawScore), &out); err == nil ||
				bytes.Contains(out.Bytes(), []byte(canary)) || strings.Contains(err.Error(), canary) {
				t.Fatalf("P1-02/%s accepted or leaked: err=%v out=%s", name, err, out.String())
			}
			// V1 migration MUST reject before creating any backup file!
			migDir := t.TempDir()
			v1Rec, _ := json.Marshal(map[string]any{
				"timestamp": "2026-12-11T10:00:00Z", "threadId": "v1-t",
				"efficiency":  map[string]any{"label": "mostly_efficient", "score": 0.8, "category": "pass", "summary": payload},
				"testQuality": map[string]any{"label": "well_tested", "score": 1.0, "category": "pass"},
			})
			_ = os.WriteFile(filepath.Join(migDir, v1ScoresName), append(v1Rec, '\n'), 0o600)
			if _, merr := MigrateV1Ledger(loaded, migDir, "proj", false); merr == nil {
				t.Fatalf("P1-02/%s V1 migration accepted structured secret", name)
			}
			matches, _ := filepath.Glob(filepath.Join(migDir, "opengent-scores.v1.backup-*.jsonl"))
			if len(matches) != 0 {
				t.Fatalf("P1-02/%s V1 migration wrote backup despite secret: %v", name, matches)
			}
		}
		// validate-result decoded container value > 16 items MUST reject with credential-specific error,
		// while an identical schema-valid envelope with masked values MUST pass!
		safeVals := make([]string, 20)
		for i := range safeVals {
			safeVals[i] = "[REDACTED]"
		}
		badStageRes, _ := json.Marshal(map[string]any{
			"stage":           "measure",
			"factoryDigest":   "sha256:0123456789abcdef",
			"newTasksScored":  0,
			"gateTriggered":   false,
			"proposalAllowed": false,
			"extra":           map[string]any{"name": signKey, "value": vals17},
		})
		var vrOut bytes.Buffer
		vrErr := run([]string{"validate-result", "--repo", repo, "--input", "-"}, bytes.NewReader(badStageRes), &vrOut)
		if vrErr == nil || !strings.Contains(strings.ToLower(vrErr.Error()), "credential") {
			t.Fatalf("P1-02 validate-result must reject >16 structured secret with credential error, got err=%v out=%s", vrErr, vrOut.String())
		}
		safeStageRes, _ := json.Marshal(map[string]any{
			"stage":           "measure",
			"factoryDigest":   "sha256:0123456789abcdef",
			"newTasksScored":  0,
			"gateTriggered":   false,
			"proposalAllowed": false,
			"extra":           map[string]any{"name": signKey, "value": safeVals},
		})
		var vrSafeOut bytes.Buffer
		if serr := run([]string{"validate-result", "--repo", repo, "--input", "-"}, bytes.NewReader(safeStageRes), &vrSafeOut); serr != nil {
			t.Fatalf("P1-02 validate-result masked safe control rejected: %v (%s)", serr, vrSafeOut.String())
		}
		safeJSON, _ := json.Marshal(map[string]any{"name": signKey, "value": safeVals})
		if err := checkNoSecrets(string(safeJSON)); err != nil {
			t.Fatalf("P1-02 safe control rejected: %v", err)
		}
	}

	// 3. P1-03 & P2-02: GNU Make MUST NOT evaluate $(warning ...), $(shell ...), or $alpha in CLI or ENV
	// FACTORY_ARGS / FACTORY_LEDGER_DIR, AND duplicate singleton flags MUST be rejected!
	{
		isoHome := t.TempDir()
		goPathOut, _ := exec.Command("go", "env", "GOPATH").Output()
		goCacheOut, _ := exec.Command("go", "env", "GOCACHE").Output()
		baseEnv := append(os.Environ(),
			"HOME="+isoHome,
			"GOPATH="+strings.TrimSpace(string(goPathOut)),
			"GOCACHE="+strings.TrimSpace(string(goCacheOut)),
		)
		d1 := t.TempDir()
		d2 := t.TempDir()
		// Make warning / shell injection via CLI assignment on FACTORY_ARGS & FACTORY_LEDGER_DIR:
		warnArgs := `--project-id $(warning ` + signKey + `=` + canary + `)proj --format json`
		mkWarn := exec.Command("make", "-C", repo, "factory-report", "FACTORY_LEDGER_DIR="+d1, "FACTORY_ARGS="+warnArgs)
		mkWarn.Env = baseEnv
		outWarn, errWarn := mkWarn.CombinedOutput()
		if errWarn == nil || bytes.Contains(outWarn, []byte(canary)) {
			t.Fatalf("P1-03 CLI $(warning ...) executed or leaked canary: err=%v out=%s", errWarn, string(outWarn))
		}
		shellArgs := `--project-id $(shell printf EXEC_SHOULD_NOT_RUN) --format json`
		mkShell := exec.Command("make", "-C", repo, "factory-report", "FACTORY_LEDGER_DIR="+d1, "FACTORY_ARGS="+shellArgs)
		mkShell.Env = baseEnv
		outShell, _ := mkShell.CombinedOutput()
		if bytes.Contains(outShell, []byte("EXEC_SHOULD_NOT_RUN")) && !bytes.Contains(outShell, []byte("$(shell")) {
			t.Fatalf("P1-03 CLI $(shell ...) executed: %s", string(outShell))
		}
		dollarArgs := `--project-id project$alpha --format json`
		mkDollar := exec.Command("make", "-C", repo, "factory-report", "FACTORY_LEDGER_DIR="+d1, "FACTORY_ARGS="+dollarArgs)
		mkDollar.Env = baseEnv
		outDollar, errDollar := mkDollar.CombinedOutput()
		if errDollar != nil || !bytes.Contains(outDollar, []byte(`"projectId": "project$alpha"`)) {
			t.Fatalf("P1-03 CLI $alpha mangled: err=%v out=%s", errDollar, string(outDollar))
		}
		// Inherited ENV with $(warning ...) and $alpha:
		mkEnv := exec.Command("make", "-C", repo, "factory-report")
		mkEnv.Env = append(append([]string{}, baseEnv...), "FACTORY_LEDGER_DIR="+d1, "FACTORY_ARGS="+dollarArgs)
		outEnv, errEnv := mkEnv.CombinedOutput()
		if errEnv != nil || !bytes.Contains(outEnv, []byte(`"projectId": "project$alpha"`)) {
			t.Fatalf("P1-03 ENV $alpha mangled: err=%v out=%s", errEnv, string(outEnv))
		}
		mkEnvWarn := exec.Command("make", "-C", repo, "factory-report")
		mkEnvWarn.Env = append(append([]string{}, baseEnv...), "FACTORY_LEDGER_DIR="+d1, "FACTORY_ARGS="+warnArgs)
		outEnvWarn, errEnvWarn := mkEnvWarn.CombinedOutput()
		if errEnvWarn == nil || bytes.Contains(outEnvWarn, []byte(canary)) {
			t.Fatalf("P1-03 ENV $(warning ...) leaked canary: err=%v out=%s", errEnvWarn, string(outEnvWarn))
		}
		// P2-02: Duplicate --ledger-dir across FACTORY_LEDGER_DIR and FACTORY_ARGS MUST fail without mutating either dir!
		for _, ldVal := range []string{d1, ""} {
			mkDup := exec.Command("make", "-C", repo, "factory-migrate", "FACTORY_LEDGER_DIR="+ldVal, "FACTORY_ARGS=--ledger-dir "+d2)
			mkDup.Env = baseEnv
			if outDup, errDup := mkDup.CombinedOutput(); errDup == nil {
				t.Fatalf("P2-02 duplicate --ledger-dir (%q vs %q) must fail, got: %s", ldVal, d2, string(outDup))
			}
			if _, serr := os.Stat(filepath.Join(d2, eventsV2Name)); serr == nil {
				t.Fatalf("P2-02 duplicate --ledger-dir mutated d2")
			}
		}
		// P2-02: Duplicate --remaining-budget MUST fail!
		rawSimpleScore, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "t-dup-b", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		})
		var dupBudgetOut bytes.Buffer
		if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", d1, "--remaining-budget=0", "--remaining-budget=1", "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawSimpleScore), &dupBudgetOut); err == nil {
			t.Fatalf("P2-02 duplicate --remaining-budget must be rejected")
		}
		// P2-01: Flag-shaped inline value AND misspelled unknown flag value MUST fail BEFORE creating $HOME/.opengent!
		bin := filepath.Join(t.TempDir(), "factoryctl-r21-bin")
		if out, berr := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); berr != nil {
			t.Fatalf("build factoryctl: %v (%s)", berr, string(out))
		}
		for _, badArgs := range [][]string{
			{"score-record", "--repo", repo, "--judge-driver=--ledger-dir", "--judge-model", "mdl"},
			{"score-record", "--repo", repo, "--judge-driver", "--ledger-dri=" + d1, "--judge-model", "mdl"},
		} {
			cmd := exec.Command(bin, badArgs...)
			cmd.Env = baseEnv
			cmd.Stdin = bytes.NewReader(rawSimpleScore)
			if out, cerr := cmd.CombinedOutput(); cerr == nil {
				t.Fatalf("P2-01 %v must fail closed, got: %s", badArgs, string(out))
			}
			if _, serr := os.Stat(filepath.Join(isoHome, ".opengent")); serr == nil {
				t.Fatalf("P2-01 %v created default $HOME/.opengent ledger!", badArgs)
			}
		}
	}

	// 4. P1-04: Space-separated CLI credential flags rejected in score-record, redacted in select-candidates,
	// and blocked before backup in migrate-v1 (with safe controls accepted)!
	for name, cliLine := range map[string]string{
		"kubectl_token": "kubectl --token " + canary + " get ns",
		"api_key_quote": `cli --api-key "` + canary + `"`,
		"pairing_code":  "cli --pairing-code " + canary,
		"password_flag": "cli --password " + canary,
	} {
		dir := t.TempDir()
		rawScore, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "t-p1-04", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass", Summary: cliLine}},
		})
		var out bytes.Buffer
		if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawScore), &out); err == nil ||
			bytes.Contains(out.Bytes(), []byte(canary)) || strings.Contains(err.Error(), canary) {
			t.Fatalf("P1-04/%s accepted or leaked: err=%v out=%s", name, err, out.String())
		}
		rows := []T3ThreadSummary{{ThreadID: "t-cli", ProjectID: "proj", LatestRunID: "r1", Status: "completed", Title: cliLine}}
		sel, serr := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "proj", Threads: &rows}, "proj", "")
		if serr != nil || sel.SelectedCount != 1 || strings.Contains(sel.Selected[0].Title, canary) {
			t.Fatalf("P1-04/%s select-candidates failed to redact title: err=%v sel=%+v", name, serr, sel)
		}
	}
	for _, safeCLI := range []string{
		`kubectl --token "[REDACTED]" get ns`,
		`cli --api-key "${API_KEY}"`,
		`gh auth login --with-token --hostname github.com`,
		`gh auth login --with-token < token.txt`,
		`cli --token -`,
	} {
		if err := checkNoSecrets(safeCLI); err != nil {
			t.Fatalf("P1-04 safe CLI control %q rejected: %v", safeCLI, err)
		}
	}

	// 5. P2-03: State-file preflight prevents partial commit when state-v2.json is a directory,
	// AND --cycle-baseline-events durably enforces batchSize even after a simulated post-append crash!
	{
		dir := t.TempDir()
		for i := range 19 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("b-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		// Replace state-v2.json with a directory -> task 20 MUST fail BEFORE appending to events-v2.jsonl!
		statePath := filepath.Join(dir, stateV2Name)
		_ = os.Remove(statePath)
		if err := os.Mkdir(statePath, 0o700); err != nil {
			t.Fatal(err)
		}
		raw20, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "b-19", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:05:00Z", TaskFinishedAt: "2026-12-11T10:05:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		})
		var failOut bytes.Buffer
		if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--remaining-budget", "1", "--cycle-baseline-events", "0", "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(raw20), &failOut); err == nil {
			t.Fatalf("P2-03: expected failure when state-v2.json is a directory")
		}
		evsAfterFail, _, _ := readLedgerEvents(dir, loaded)
		if len(evsAfterFail) != 19 {
			t.Fatalf("P2-03: state-file preflight must prevent appending before state failure, got %d events", len(evsAfterFail))
		}
		// Remove blocking dir and retry task 20 -> succeeds with scoredOpsDelta=1 and ledgerScoredEvents=20!
		_ = os.Remove(statePath)
		var ok20Out bytes.Buffer
		if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--remaining-budget", "1", "--cycle-baseline-events", "0", "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(raw20), &ok20Out); err != nil {
			t.Fatalf("P2-03 retry task 20 failed: %v", err)
		}
		var resp20 struct {
			ScoredOpsDelta     int `json:"scoredOpsDelta"`
			LedgerScoredEvents int `json:"ledgerScoredEvents"`
		}
		_ = json.Unmarshal(ok20Out.Bytes(), &resp20)
		if resp20.ScoredOpsDelta != 1 || resp20.LedgerScoredEvents != 20 {
			t.Fatalf("P2-03 expected scoredOpsDelta=1 ledgerScoredEvents=20, got %+v", resp20)
		}
		// Even if caller lost stdout and still passed --remaining-budget 1, --cycle-baseline-events 0 blocks task 21!
		raw21, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "b-20", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:10:00Z", TaskFinishedAt: "2026-12-11T10:10:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		})
		var rej21Out bytes.Buffer
		if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--remaining-budget", "1", "--cycle-baseline-events", "0", "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(raw21), &rej21Out); err == nil {
			t.Fatalf("P2-03: --cycle-baseline-events 0 must block task 21 even if caller passed stale --remaining-budget 1")
		}
	}

	// 6. P2-04: Unscoped self-exclusion evidence with schedule scoped to B must NEVER dismiss pending A|same|rA!
	{
		selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
		st := LedgerStateV2{EvidencePending: []string{taskKeyFor("A", "same", "rA")}}
		rows := []T3ThreadSummary{
			{ThreadID: "same", ProjectID: "B", LatestRunID: "rB", Status: "completed", ScheduledTaskID: selfTaskID},
			{ThreadID: "same", ProjectID: "", LatestRunID: "rB", Status: "completed", ScheduledTaskID: selfTaskID},
		}
		sel, err := SelectCandidates(loaded, st, T3ThreadListInput{
			ScheduledTasks: []T3ScheduledTask{{ScheduledTaskID: selfTaskID, ProjectID: "B"}},
			Threads:        &rows,
		}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(sel.PendingDismissals) != 0 {
			t.Fatalf("P2-04 unscoped row for B-owned schedule must NOT dismiss A|same|rA: %+v", sel.PendingDismissals)
		}
	}

	// 7. P2-05: Pending -> partial failing score -> pending retry preserves pending & dismissal eligibility!
	{
		dir := t.TempDir()
		selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
		evFalse := false
		var rows []T3ThreadSummary
		for i := range 3 {
			tid := fmt.Sprintf("p205-%d", i)
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: tid, RunID: "r1", Status: "completed", EvidenceComplete: &evFalse,
				RecordedAt: "2026-12-11T10:00:00Z",
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
			// Partial failing efficiency score (test-quality still missing).
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: tid, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:05:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "self_cause"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
			// Retry original pending request.
			_, stRetry, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: tid, RunID: "r1", Status: "completed", EvidenceComplete: &evFalse,
				RecordedAt: "2026-12-11T10:10:00Z",
			}, "rev", "drv", "mdl")
			if err != nil || !slices.Contains(stRetry.EvidencePending, taskKeyFor("proj", tid, "r1")) {
				t.Fatalf("P2-05 pending retry lost evidencePending for %s: err=%v pending=%v", tid, err, stRetry.EvidencePending)
			}
			rows = append(rows, T3ThreadSummary{
				ThreadID: tid, ProjectID: "proj", LatestRunID: "r1", Status: "completed",
				FirstMessageID: "scheduled-task-message:" + selfTaskID + ":run-" + fmt.Sprint(i),
			})
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		stNow := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		sel, err := SelectCandidates(loaded, stNow, T3ThreadListInput{ProjectID: "proj", Threads: &rows}, "proj", "")
		if err != nil || len(sel.PendingDismissals) != 3 {
			t.Fatalf("P2-05 expected 3 pendingDismissals for partial self-improvement runs, err=%v hints=%+v", err, sel.PendingDismissals)
		}
		for _, hint := range sel.PendingDismissals {
			if _, _, derr := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: hint.ProjectID, RootThreadID: hint.RootThreadID, RunID: hint.RunID,
				Status: "completed", DismissReason: hint.DismissReason,
			}, "rev", "drv", "mdl"); derr != nil {
				t.Fatal(derr)
			}
		}
		evsAfter, corrAfter, _ := readLedgerEvents(dir, loaded)
		three := 3
		stAfter := ComputeLedgerState(loaded, evsAfter, corrAfter, "proj", &three)
		if stAfter.Gate.ThresholdMet || stAfter.Gate.ProposalAllowed || len(stAfter.EvidencePending) != 0 {
			t.Fatalf("P2-05 dismissed self-improvement runs still opened gate: %+v pending=%v", stAfter.Gate, stAfter.EvidencePending)
		}
	}

	// 8. P2-06: Composite task keys MUST reject reserved '|' delimiter across ingress and replay!
	{
		dir := t.TempDir()
		for name, in := range map[string]JudgeInput{
			"pipe_in_thread": {
				ProjectID: "A", RootThreadID: "B|thread", RunID: "run", Status: "completed",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
			},
			"pipe_in_project": {
				ProjectID: "A|B", RootThreadID: "thread", RunID: "run", Status: "completed",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
			},
			"pipe_in_run": {
				ProjectID: "A", RootThreadID: "abc", RunID: "def|ghi", Status: "completed",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
			},
		} {
			if _, _, err := RecordJudgeScores(loaded, dir, in, "rev", "drv", "mdl"); err == nil {
				t.Fatalf("P2-06/%s must reject reserved '|' delimiter", name)
			}
		}
		// Replay of raw line with '|' inside rootThreadId MUST be counted as corrupt!
		rawCorrupt := `{"schemaVersion":2,"event":"task_scored","eventId":"evt-pipe-test-0001","recordedAt":"2026-12-11T10:00:00Z","projectId":"A","source":"live","task":{"rootThreadId":"B|thread","runId":"run","status":"completed"},"scores":{"efficiency":{"version":1,"rubricDigest":"d","label":"mostly_efficient","score":0.8,"passingScore":0.5,"passed":true,"applicable":true,"category":"pass"}},"evidenceComplete":true}` + "\n"
		_ = os.WriteFile(filepath.Join(dir, eventsV2Name), []byte(rawCorrupt), 0o600)
		evs, corr, _ := readLedgerEvents(dir, loaded)
		if len(evs) != 0 || corr != 1 {
			t.Fatalf("P2-06 replay must reject '|' delimiter inside identity components: evs=%d corr=%d", len(evs), corr)
		}
	}

	// 9. P2-07: Missing completion timestamps MUST NOT falsely verify remediation; preserved pending timestamps
	// AND backfilling missing taskFinishedAt on identical replay MUST take effect!
	{
		dir := t.TempDir()
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "seed-fail", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T08:00:00Z", TaskFinishedAt: "2026-12-11T08:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evFalse := false
		for i := range 20 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("pre-pend-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:05:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z", EvidenceComplete: &evFalse,
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		prURL := "https://github.com/opengent7/opengent/pull/777"
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T11:00:00Z", MergedAt: "2026-12-11T11:00:00Z",
			Finding: LedgerFinding{Category: "cause", RefType: "pr", RefURL: prURL},
		}); err != nil {
			t.Fatal(err)
		}
		// Score all 20 previously pending tasks at 11:02Z WITHOUT resupplying taskFinishedAt -> MUST inherit 09:00Z!
		for i := range 20 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("pre-pend-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T11:02:00Z",
				Judgments:  map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		// Also score 20 brand-new tasks at 11:02Z WITHOUT taskFinishedAt (unconfirmed!) -> MUST NOT count toward verification!
		for i := range 20 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("unconf-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T11:02:00Z",
				Judgments:  map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T11:03:00Z",
			Finding: LedgerFinding{Category: "cause", RefType: "pr", RefURL: prURL},
		}); err == nil {
			t.Fatalf("P2-07: verification_completed MUST fail when only pre-merge pending or unconfirmed-timestamp tasks exist")
		}
		// Replaying identical judgments WITH authentic earlier taskFinishedAt on unconf-00 MUST append a backfill event!
		evBackfill, stBackfill, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "unconf-00", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:04:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl")
		if err != nil || stBackfill.ScoredOpsDelta != 1 || evBackfill.Task.FinishedAt != "2026-12-11T09:00:00Z" {
			t.Fatalf("P2-07 backfill of missing taskFinishedAt must append updated event: err=%v delta=%d ev=%+v", err, stBackfill.ScoredOpsDelta, evBackfill)
		}
	}

	// 10. P2-08 & P2-09: Missing threadId/runId MUST be quarantined (never starving valid #21 or synthesizing "latest"),
	// and measure.md MUST initialize BATCH_SIZE and BASELINE_SCORED_EVENTS!
	{
		rows := make([]T3ThreadSummary, 0, 22)
		for i := range 20 {
			rows = append(rows, T3ThreadSummary{ProjectID: "proj", LatestRunID: fmt.Sprintf("r-%d", i), Status: "completed"})
		}
		rows = append(rows, T3ThreadSummary{ThreadID: "no-run-id", ProjectID: "proj", Status: "completed"})
		rows = append(rows, T3ThreadSummary{ThreadID: "valid-21", ProjectID: "proj", LatestRunID: "r-valid", Status: "completed", LastRunCompletedAt: "2026-12-11T10:00:00Z"})
		sel, err := SelectCandidates(loaded, LedgerStateV2{LedgerScoredEvents: 7}, T3ThreadListInput{ProjectID: "proj", Threads: &rows}, "proj", "")
		if err != nil {
			t.Fatal(err)
		}
		if sel.SelectedCount != 1 || sel.Selected[0].RootThreadID != "valid-21" || sel.BatchSize != 20 || sel.LedgerScoredEvents != 7 {
			t.Fatalf("P2-08/P2-09 expected only valid-21 selected with batchSize=20 ledgerScoredEvents=7, got %+v", sel)
		}
		foundMissingRun := false
		for _, sk := range sel.Skipped {
			if sk.RootThreadID == "no-run-id" && sk.Reason == "missing_run_id" && sk.NeedsRunIDCheck && sk.RunID == "" {
				foundMissingRun = true
			}
		}
		if !foundMissingRun {
			t.Fatalf("P2-08 missing latestRunId must be skipped with missing_run_id and empty runId (never 'latest'): %+v", sel.Skipped)
		}
		if _, _, err := RecordJudgeScores(loaded, t.TempDir(), JudgeInput{
			ProjectID: "proj", RootThreadID: "t1", RunID: "latest", Status: "completed",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err == nil {
			t.Fatalf("P2-08 score-record must reject synthetic runId 'latest'")
		}
		measureRaw, rerr := os.ReadFile(filepath.Join(repo, ".factory", "stages", "measure.md"))
		if rerr != nil || !bytes.Contains(measureRaw, []byte("BATCH_SIZE=")) || !bytes.Contains(measureRaw, []byte("BASELINE_SCORED_EVENTS=")) {
			t.Fatalf("P2-09 measure.md must initialize BATCH_SIZE and BASELINE_SCORED_EVENTS")
		}
	}
}

func TestRound22FinalRegressions(t *testing.T) {
	repo := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(repo)
	if err != nil {
		t.Fatalf("load repo: %v", err)
	}
	canary := "TestOnlyR22Fixture9911"
	signKey := "OPENGENT_AUTH__SIGNING_KEY"

	// 1. R21 P1-01: Colon-free folded YAML scalar AND >32KB comment-padded alias YAML block MUST fail closed!
	{
		foldedScalar := ">-\n  tool --password\n  " + canary + "\n"
		quotedMulti := "\"tool --password\n  " + canary + "\"\n"
		paddedYAML := strings.Repeat("# padding comment line\n", 1500) + "ref: &k " + signKey + "\nenv:\n  - name: *k\n    value: " + canary + "\n"
		if len(paddedYAML) <= 32768 {
			t.Fatalf("expected >32768 paddedYAML, got %d", len(paddedYAML))
		}
		for name, payload := range map[string]string{
			"folded_scalar": foldedScalar,
			"quoted_multi":  quotedMulti,
			"padded_33kb":   paddedYAML,
		} {
			if err := checkNoSecrets(payload); err == nil {
				t.Fatalf("R21 P1-01/%s checkNoSecrets accepted secret", name)
			}
			// V1 migration MUST reject before creating any backup file!
			migDir := t.TempDir()
			v1Rec, _ := json.Marshal(map[string]any{
				"timestamp": "2026-12-11T10:00:00Z", "threadId": "v1-r22",
				"efficiency":  map[string]any{"label": "mostly_efficient", "score": 0.8, "category": "pass", "summary": payload},
				"testQuality": map[string]any{"label": "well_tested", "score": 1.0, "category": "pass"},
			})
			_ = os.WriteFile(filepath.Join(migDir, v1ScoresName), append(v1Rec, '\n'), 0o600)
			if _, merr := MigrateV1Ledger(loaded, migDir, "proj", false); merr == nil {
				t.Fatalf("R21 P1-01/%s V1 migration accepted secret", name)
			}
			if matches, _ := filepath.Glob(filepath.Join(migDir, "opengent-scores.v1.backup-*.jsonl")); len(matches) != 0 {
				t.Fatalf("R21 P1-01/%s V1 migration created backup despite secret: %v", name, matches)
			}
		}
		// Score-record test for folded scalar (within maxSummaryLen):
		dir := t.TempDir()
		rawFold, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "t-fold", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass", Summary: foldedScalar}},
		})
		var foldOut bytes.Buffer
		if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawFold), &foldOut); err == nil ||
			bytes.Contains(foldOut.Bytes(), []byte(canary)) {
			t.Fatalf("R21 P1-01 folded scalar score-record accepted or leaked: err=%v out=%s", err, foldOut.String())
		}
	}

	// 2. R21 P1-02: Token-aware CLI credential detection (quoted flags, adjacent flags, Markdown wrappers,
	// JSON/YAML argv arrays) AND safe unquoted `${TOKEN}` placeholder!
	{
		badCases := map[string]string{
			"quoted_flag":     `tool "--password" "` + canary + `"`,
			"adjacent_flags":  `tool --with-token --password ` + canary,
			"markdown_ticks":  "Run `--password` `" + canary + "`",
			"markdown_bold":   "**--password** " + canary,
			"markdown_inline": "Ran `tool --password " + canary + "`",
			"json_argv_array": `["tool", "--password", "` + canary + `"]`,
			"json_argv_adj":   `["tool", "--with-token", "--password", "` + canary + `"]`,
			"yaml_argv_seq":   "- tool\n- --password\n- " + canary + "\n",
		}
		for name, payload := range badCases {
			if err := checkNoSecrets(payload); err == nil {
				t.Fatalf("R21 P1-02/%s checkNoSecrets failed to reject", name)
			}
			dir := t.TempDir()
			rawScore, _ := json.Marshal(JudgeInput{
				ProjectID: "proj", RootThreadID: "t-cli-" + name, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass", Summary: payload}},
			})
			var out bytes.Buffer
			if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", dir, "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawScore), &out); err == nil ||
				bytes.Contains(out.Bytes(), []byte(canary)) {
				t.Fatalf("R21 P1-02/%s score-record accepted or leaked: err=%v out=%s", name, err, out.String())
			}
		}
		// JSON argv array directly inside validate-result envelope MUST also reject, while `${TOKEN}` passes!
		badArgvVR, _ := json.Marshal(map[string]any{
			"stage": "measure", "factoryDigest": "sha256:0123456789abcdef", "newTasksScored": 0, "gateTriggered": false, "proposalAllowed": false,
			"argv": []string{"kubectl", "--token", canary, "get", "ns"},
		})
		var vrBad bytes.Buffer
		if err := run([]string{"validate-result", "--repo", repo, "--input", "-"}, bytes.NewReader(badArgvVR), &vrBad); err == nil {
			t.Fatalf("R21 P1-02 validate-result accepted JSON argv credential array")
		}
		safeArgvVR, _ := json.Marshal(map[string]any{
			"stage": "measure", "factoryDigest": "sha256:0123456789abcdef", "newTasksScored": 0, "gateTriggered": false, "proposalAllowed": false,
			"argv": []string{"kubectl", "--token", "${TOKEN}", "get", "ns"},
		})
		var vrSafe bytes.Buffer
		if err := run([]string{"validate-result", "--repo", repo, "--input", "-"}, bytes.NewReader(safeArgvVR), &vrSafe); err != nil {
			t.Fatalf("R21 P1-02 validate-result rejected safe ${TOKEN} argv array: %v", err)
		}
		for _, safeCLI := range []string{
			"cli --token ${TOKEN}",
			`cli --token "${TOKEN}"`,
			`cli --password [REDACTED]`,
			`gh auth login --with-token --hostname github.com`,
		} {
			if err := checkNoSecrets(safeCLI); err != nil {
				t.Fatalf("R21 P1-02 safe control %q rejected: %v", safeCLI, err)
			}
		}
	}

	// 3. R21 P1-03: --project-id A MUST NOT emit cross-project dismissal for A|same|runA when B owns schedule+rows,
	// AND scoped+bare duplicates MUST NEVER put one attempt in BOTH selected and pendingDismissals!
	{
		dir := t.TempDir()
		selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
		evFalse := false
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "A", RootThreadID: "same", RunID: "runA", Status: "completed", EvidenceComplete: &evFalse,
			RecordedAt: "2026-12-11T10:00:00Z",
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		rows := []T3ThreadSummary{
			{ThreadID: "same", ProjectID: "B", LatestRunID: "runB", Status: "completed", ScheduledTaskID: selfTaskID},
			{ThreadID: "same", ProjectID: "", LatestRunID: "runB", Status: "completed", ScheduledTaskID: selfTaskID},
		}
		inRaw, _ := json.Marshal(T3ThreadListInput{
			ScheduledTasks: []T3ScheduledTask{{ScheduledTaskID: selfTaskID, ProjectID: "B"}},
			Threads:        &rows,
		})
		var out bytes.Buffer
		if err := run([]string{"select-candidates", "--repo", repo, "--ledger-dir", dir, "--project-id", "A"}, bytes.NewReader(inRaw), &out); err != nil {
			t.Fatal(err)
		}
		var sel CandidateSelectionResult
		_ = json.Unmarshal(out.Bytes(), &sel)
		if len(sel.PendingDismissals) != 0 {
			t.Fatalf("R21 P1-03 --project-id A emitted cross-project dismissal: %+v", sel.PendingDismissals)
		}

		// Scoped + bare duplicates for single project A: NEVER both selected and pendingDismissals!
		dirDup := t.TempDir()
		if _, _, err := RecordJudgeScores(loaded, dirDup, JudgeInput{
			ProjectID: "A", RootThreadID: "t-both", RunID: "r1", Status: "completed", EvidenceComplete: &evFalse,
			RecordedAt: "2026-12-11T10:00:00Z",
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		dupRows := []T3ThreadSummary{
			{ThreadID: "t-both", ProjectID: "A", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T10:00:00Z"},
			{ThreadID: "t-both", ProjectID: "", LatestRunID: "r1", Status: "completed", FirstMessageID: "scheduled-task-message:" + selfTaskID + ":1"},
		}
		dupRaw, _ := json.Marshal(T3ThreadListInput{Threads: &dupRows})
		var dupOut bytes.Buffer
		if err := run([]string{"select-candidates", "--repo", repo, "--ledger-dir", dirDup, "--project-id", "A"}, bytes.NewReader(dupRaw), &dupOut); err != nil {
			t.Fatal(err)
		}
		var dupSel CandidateSelectionResult
		_ = json.Unmarshal(dupOut.Bytes(), &dupSel)
		if dupSel.SelectedCount != 0 || len(dupSel.PendingDismissals) != 1 {
			t.Fatalf("R21 P1-03 scoped+bare duplicate must NOT select while recommending dismissal: selected=%d hints=%+v", dupSel.SelectedCount, dupSel.PendingDismissals)
		}
	}

	// 4. R21 P1-04: Adding test-quality with conflicting 11:00Z timestamp without --supersede MUST fail;
	// AND later judgment without timestamp MUST inherit authorized 11:00Z correction (not stale 09:00Z pending)!
	{
		dir := t.TempDir()
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "seed-f", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T08:00:00Z", TaskFinishedAt: "2026-12-11T08:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		prURL := "https://github.com/opengent7/opengent/pull/888"
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T10:00:00Z", MergedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Category: "cause", RefType: "pr", RefURL: prURL},
		}); err != nil {
			t.Fatal(err)
		}
		for i := range 20 {
			tid := fmt.Sprintf("pre-%02d", i)
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: tid, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:05:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
			// Adding test-quality with conflicting 11:00Z timestamp without --supersede MUST be rejected!
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: tid, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T11:05:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z",
				Judgments: map[string]JudgeScoreItem{"test-quality": {Label: "well_tested", Category: "pass"}},
			}, "rev", "drv", "mdl"); err == nil {
				t.Fatalf("R21 P1-04 adding test-quality with conflicting 11:00Z timestamp without --supersede must fail")
			}
		}
		// Verification MUST still fail!
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T11:10:00Z",
			Finding: LedgerFinding{Category: "cause", RefType: "pr", RefURL: prURL},
		}); err == nil {
			t.Fatalf("R21 P1-04 verification_completed must fail")
		}
		// Pending(09:00Z) -> efficiency(09:00Z) -> --supersede(11:00Z) -> test-quality(no timestamp) MUST inherit 11:00Z!
		dirCorr := t.TempDir()
		evFalse := false
		_, _, _ = RecordJudgeScores(loaded, dirCorr, JudgeInput{
			ProjectID: "proj", RootThreadID: "t-corr", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T09:01:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl")
		_, _, _ = RecordJudgeScores(loaded, dirCorr, JudgeInput{
			ProjectID: "proj", RootThreadID: "t-corr", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T09:05:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl")
		_, _, _ = RecordJudgeScores(loaded, dirCorr, JudgeInput{
			ProjectID: "proj", RootThreadID: "t-corr", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:01:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z", Supersede: true,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl")
		evTQ, _, err := RecordJudgeScores(loaded, dirCorr, JudgeInput{
			ProjectID: "proj", RootThreadID: "t-corr", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:05:00Z",
			Judgments:  map[string]JudgeScoreItem{"test-quality": {Label: "well_tested", Category: "pass"}},
		}, "rev", "drv", "mdl")
		if err != nil || evTQ.Task.FinishedAt != "2026-12-11T11:00:00Z" {
			t.Fatalf("R21 P1-04 later judgment without timestamp reversed correction: err=%v fin=%q", err, evTQ.Task.FinishedAt)
		}
	}

	// 5. R21 P2-05, P2-06, P2-11, P2-13, P2-14, P2-15:
	{
		// P2-05: Frozen V1 legacy record must NOT generate dismissal hint on later self-scheduled run!
		dirV1 := t.TempDir()
		selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
		v1Line := `{"timestamp":"2026-12-11T12:00:00Z","threadId":"v1-t","efficiency":{"label":"mostly_efficient","score":0.8,"category":"pass"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass"}}` + "\n"
		_ = os.WriteFile(filepath.Join(dirV1, v1ScoresName), []byte(v1Line), 0o600)
		migRes, err := MigrateV1Ledger(loaded, dirV1, "A", false)
		if err != nil {
			t.Fatal(err)
		}
		selfRows := []T3ThreadSummary{{ThreadID: "v1-t", ProjectID: "A", LatestRunID: "run-2", Status: "completed", ScheduledTaskID: selfTaskID}}
		selV1, err := SelectCandidates(loaded, migRes.State, T3ThreadListInput{ProjectID: "A", Threads: &selfRows}, "A", "")
		if err != nil || len(selV1.PendingDismissals) != 0 {
			t.Fatalf("R21 P2-05 V1 legacy record generated impossible dismissal hint: err=%v hints=%+v", err, selV1.PendingDismissals)
		}

		// P2-14: V1 migrated thread with missing completion and absent/older updatedAt routes through enrichment!
		uncertainRows := []T3ThreadSummary{
			{ThreadID: "v1-t", ProjectID: "A", LatestRunID: "run-absent", Status: "completed"},
			{ThreadID: "v1-t", ProjectID: "A", LatestRunID: "run-older", Status: "completed", UpdatedAt: "2026-12-11T11:00:00Z"},
		}
		selUnc, err := SelectCandidates(loaded, migRes.State, T3ThreadListInput{ProjectID: "A", Threads: &uncertainRows}, "A", "")
		if err != nil || selUnc.SelectedCount != 0 || len(selUnc.Skipped) != 2 {
			t.Fatalf("R21 P2-14 expected 2 uncertain skipped rows: err=%v sel=%+v", err, selUnc)
		}
		for _, sk := range selUnc.Skipped {
			if !sk.NeedsRunTimestampCheck || (!strings.HasPrefix(sk.Reason, "needs_v1_cutoff_timestamp_check") && !strings.HasPrefix(sk.Reason, "covered_by_v1_legacy_cutoff_unconfirmed:")) {
				t.Fatalf("R21 P2-14 uncertain V1 cutoff row missing enrichment signal: %+v", sk)
			}
		}
		enrichedRows := []T3ThreadSummary{
			{ThreadID: "v1-t", ProjectID: "A", LatestRunID: "run-older", Status: "completed", LastRunCompletedAt: "2026-12-12T10:00:00Z"},
		}
		selEnr, err := SelectCandidates(loaded, migRes.State, T3ThreadListInput{ProjectID: "A", Threads: &enrichedRows}, "A", "")
		if err != nil || selEnr.SelectedCount != 1 {
			t.Fatalf("R21 P2-14 enriched post-cutoff V1 thread should be selected: err=%v sel=%+v", err, selEnr)
		}

		// P2-06: Synthetic "latest" rejected in evidence_pending & evidence_dismissed replay!
		dirLat := t.TempDir()
		rawLat := `{"schemaVersion":2,"event":"evidence_pending","eventId":"evt-lat-pend-001","recordedAt":"2026-12-11T10:00:00Z","projectId":"A","source":"live","task":{"rootThreadId":"t1","runId":"latest","status":"completed"},"evidenceComplete":false}` + "\n" +
			`{"schemaVersion":2,"event":"evidence_dismissed","eventId":"evt-lat-dism-001","recordedAt":"2026-12-11T10:01:00Z","projectId":"A","source":"live","task":{"rootThreadId":"t2","runId":"latest","status":"completed"},"evidenceComplete":false,"dismissReason":"not_applicable"}` + "\n"
		_ = os.WriteFile(filepath.Join(dirLat, eventsV2Name), []byte(rawLat), 0o600)
		evsLat, corrLat, _ := readLedgerEvents(dirLat, loaded)
		if len(evsLat) != 0 || corrLat != 2 {
			t.Fatalf("R21 P2-06 replay must reject runId 'latest' in pending & dismissed events: evs=%d corr=%d", len(evsLat), corrLat)
		}

		// P2-11: Migration dry-run rejects directory or symlink at state-v2.json!
		dirDry := t.TempDir()
		_ = os.WriteFile(filepath.Join(dirDry, v1ScoresName), []byte(v1Line), 0o600)
		if err := os.Mkdir(filepath.Join(dirDry, stateV2Name), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := MigrateV1Ledger(loaded, dirDry, "A", true); err == nil {
			t.Fatalf("R21 P2-11 migrate-v1 --dry-run must reject directory at state-v2.json")
		}

		// P2-13: Omitted, explicit empty, and whitespace judge attribution MUST fail!
		rawScoreOK, _ := json.Marshal(JudgeInput{
			ProjectID: "A", RootThreadID: "t-judge", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		})
		for _, badJudgeArgs := range [][]string{
			{"score-record", "--repo", repo, "--ledger-dir", t.TempDir()},
			{"score-record", "--repo", repo, "--ledger-dir", t.TempDir(), "--judge-driver", "", "--judge-model", ""},
			{"score-record", "--repo", repo, "--ledger-dir", t.TempDir(), "--judge-driver", "   ", "--judge-model", "   "},
		} {
			var jOut bytes.Buffer
			if err := run(badJudgeArgs, bytes.NewReader(rawScoreOK), &jOut); err == nil {
				t.Fatalf("R21 P2-13 %v must fail closed", badJudgeArgs)
			}
		}

		// P2-15: schedule-plan with --project-id A detects B-owned schedules as drift, and measure.md requires --project-id!
		planBase, _ := BuildSchedulePlan(loaded, nil, "")
		bTasks := make([]map[string]any, 0, len(planBase.Expected))
		for _, e := range planBase.Expected {
			bTasks = append(bTasks, map[string]any{
				"scheduledTaskId": e.ScheduledTaskID, "projectId": "B", "title": e.DisplayName, "enabled": e.Enabled,
				"schedule": map[string]any{"type": "fixed_time", "timeOfDay": e.LocalTimeOfDay, "weekdays": e.LocalWeekdays},
				"prompt":   e.ThinPrompt,
			})
		}
		bFile := filepath.Join(t.TempDir(), "b-sched.json")
		bRaw, _ := json.Marshal(map[string]any{"tasks": bTasks})
		_ = os.WriteFile(bFile, bRaw, 0o600)
		var spOut bytes.Buffer
		if err := run([]string{"schedule-plan", "--repo", repo, "--project-id", "A", "--current", bFile}, nil, &spOut); err != nil {
			t.Fatal(err)
		}
		var sp SchedulePlanOutput
		_ = json.Unmarshal(spOut.Bytes(), &sp)
		for _, d := range sp.Diffs {
			if d.Status != "drift" || d.ActualProjectID != "B" {
				t.Fatalf("R21 P2-15 expected drift with actualProjectId=B under --project-id A, got %+v", d)
			}
		}
		measureRaw, _ := os.ReadFile(filepath.Join(repo, ".factory", "stages", "measure.md"))
		if !bytes.Contains(measureRaw, []byte("schedule-plan --repo .. --project-id")) || !bytes.Contains(measureRaw, []byte("--since-event-count")) {
			t.Fatalf("R21 P2-15/P2-08 measure.md missing --project-id on schedule-plan or --since-event-count on report")
		}
	}

	// 6. R21 P2-07, P2-08, P2-09, P2-12: Unwritable candidates quarantined, durable --since-event-count proposal accounting,
	// repeatable --exclude-thread unioned with currentThreadId, AND 201+ attemptedRuns bounded rollover!
	{
		// P2-07: 20 legacy/unwritable rows + 1 valid row -> valid row selected!
		var uwRows []T3ThreadSummary
		for i := range 5 {
			uwRows = append(uwRows, T3ThreadSummary{ThreadID: fmt.Sprintf("leg-%d", i), ProjectID: "proj", LatestRunID: "legacy", Status: "completed"})
			uwRows = append(uwRows, T3ThreadSummary{ThreadID: fmt.Sprintf("noproj-%d", i), LatestRunID: "r1", Status: "completed"})
			uwRows = append(uwRows, T3ThreadSummary{ThreadID: strings.Repeat("x", maxIDLen+10) + fmt.Sprint(i), ProjectID: "proj", LatestRunID: "r1", Status: "completed"})
			uwRows = append(uwRows, T3ThreadSummary{ThreadID: fmt.Sprintf("badts-%d", i), ProjectID: "proj", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "not-a-ts"})
		}
		uwRows = append(uwRows, T3ThreadSummary{ThreadID: "valid-after-20", ProjectID: "proj", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T10:00:00Z"})
		selUW, err := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{Threads: &uwRows}, "", "")
		if err != nil || selUW.SelectedCount != 1 || selUW.Selected[0].RootThreadID != "valid-after-20" {
			t.Fatalf("R21 P2-07 unwritable rows starved valid candidate: err=%v sel=%+v", err, selUW)
		}

		// P2-09: Repeatable --exclude-thread=a --exclude-thread=b unioned with envelope currentThreadId="current"!
		exRows := []T3ThreadSummary{
			{ThreadID: "a", ProjectID: "proj", LatestRunID: "r1", Status: "completed"},
			{ThreadID: "b", ProjectID: "proj", LatestRunID: "r1", Status: "completed"},
			{ThreadID: "current", ProjectID: "proj", LatestRunID: "r1", Status: "completed"},
			{ThreadID: "keep", ProjectID: "proj", LatestRunID: "r1", Status: "completed"},
		}
		exRaw, _ := json.Marshal(T3ThreadListInput{ProjectID: "proj", CurrentThreadID: "current", Threads: &exRows})
		var exOut bytes.Buffer
		if err := run([]string{"select-candidates", "--repo", repo, "--ledger-dir", t.TempDir(), "--project-id", "proj", "--exclude-thread=a", "--exclude-thread=b"}, bytes.NewReader(exRaw), &exOut); err != nil {
			t.Fatalf("R21 P2-09 repeatable --exclude-thread failed: %v", err)
		}
		var exSel CandidateSelectionResult
		_ = json.Unmarshal(exOut.Bytes(), &exSel)
		if exSel.SelectedCount != 1 || exSel.Selected[0].RootThreadID != "keep" {
			t.Fatalf("R21 P2-09 expected only 'keep' selected (a, b, current all excluded), got %+v", exSel)
		}

		// P2-12 & R23 P2-03: 205 attemptedRuns MUST NOT fail selection AND must exclude all 205 without repeating,
		// selecting ONLY the remaining eligible candidate fresh-206!
		var att205 []AttemptedRunRef
		var attRows []T3ThreadSummary
		for i := range 205 {
			tid := fmt.Sprintf("u-%03d", i)
			att205 = append(att205, AttemptedRunRef{ProjectID: "proj", RootThreadID: tid, RunID: "r1"})
			attRows = append(attRows, T3ThreadSummary{ThreadID: tid, ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T10:00:00Z"})
		}
		attRows = append(attRows, T3ThreadSummary{ThreadID: "fresh-206", ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T10:00:00Z"})
		sel205, err := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "proj", AttemptedRuns: att205, Threads: &attRows}, "proj", "")
		if err != nil || sel205.SelectedCount != 1 || sel205.Selected[0].RootThreadID != "fresh-206" {
			t.Fatalf("R21 P2-12 / R23 P2-03 205 attemptedRuns must select only fresh-206 without repeating: err=%v sel=%+v", err, sel205)
		}

		// P2-08: Durable --since-event-count accurately handles lost stdout on BOTH 3rd failing score AND dismissal!
		dirDur := t.TempDir()
		for i := range 2 {
			_, _, _ = RecordJudgeScores(loaded, dirDur, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("pre-f-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "dur_cause"}},
			}, "rev", "drv", "mdl")
		}
		// Cycle start: baseline = 2 total events.
		// Commit 3rd failure (imagine stdout lost!):
		_, _, _ = RecordJudgeScores(loaded, dirDur, JudgeInput{
			ProjectID: "proj", RootThreadID: "cyc-f-3", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "dur_cause"}},
		}, "rev", "drv", "mdl")
		var repOpen bytes.Buffer
		if err := run([]string{"report", "--repo", repo, "--ledger-dir", dirDur, "--project-id", "proj", "--since-event-count", "2", "--format", "json"}, nil, &repOpen); err != nil {
			t.Fatal(err)
		}
		var stOpen LedgerStateV2
		_ = json.Unmarshal(repOpen.Bytes(), &stOpen)
		if stOpen.CycleNewTasks == nil || *stOpen.CycleNewTasks != 1 || !stOpen.Gate.ProposalAllowed {
			t.Fatalf("R21 P2-08 lost-stdout 3rd failure must still open gate via --since-event-count: cycleNew=%v gate=%+v", stOpen.CycleNewTasks, stOpen.Gate)
		}
		// Now dismiss cyc-f-3 (imagine dismissal stdout lost!):
		_, _, _ = RecordJudgeScores(loaded, dirDur, JudgeInput{
			ProjectID: "proj", RootThreadID: "cyc-f-3", RunID: "r1", Status: "completed",
			DismissReason: "excluded_self_improvement",
		}, "rev", "drv", "mdl")
		var repClosed bytes.Buffer
		if err := run([]string{"report", "--repo", repo, "--ledger-dir", dirDur, "--project-id", "proj", "--since-event-count", "2", "--format", "json"}, nil, &repClosed); err != nil {
			t.Fatal(err)
		}
		var stClosed LedgerStateV2
		_ = json.Unmarshal(repClosed.Bytes(), &stClosed)
		if stClosed.CycleNewTasks == nil || *stClosed.CycleNewTasks != 0 || stClosed.Gate.ProposalAllowed {
			t.Fatalf("R21 P2-08 lost-stdout dismissal must close gate via --since-event-count: cycleNew=%v gate=%+v", stClosed.CycleNewTasks, stClosed.Gate)
		}
	}
}

func TestRound23FinalRegressions(t *testing.T) {
	repo := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(repo)
	if err != nil {
		t.Fatalf("load repo: %v", err)
	}
	canary := "R23SYNTHCANARY918273"

	// 1. P1-01 & P1-02: Colon-free YAML forms (standalone dashes, escaped/multiline quoted scalars, plain folded scalars,
	// >32KB comment-padded colon-free YAML), embedded argv arrays, Markdown backtick/bold splits, and shell line continuations
	// MUST be rejected across ALL four credential-sensitive commands (score-record, select-candidates, validate-result, migrate-v1)!
	{
		yamlPayloads := map[string]string{
			"standalone_dash_seq":    "-\n  tool\n-\n  --password\n-\n  " + canary + "\n",
			"escaped_multiline_quot": "\"tool \\\n  --password " + canary + "\"",
			"escaped_hex_quoted":     `"tool \x2d\x2dpassword ` + canary + `"`,
			"plain_folded_scalar":    "tool\n--password\n" + canary + "\n",
			"padded_32k_dash_seq":    strings.Repeat("# comment pad line\n", 1800) + "-\n  tool\n-\n  --password\n-\n  " + canary + "\n",
			"padded_32k_plain_fold":  strings.Repeat("# comment pad line\n", 1800) + "tool\n --password\n " + canary + "\n",
			"embedded_json_argv":     `argv=["tool","--password","` + canary + `"]`,
			"embedded_yaml_argv":     `argv=['tool', '--password', '` + canary + `']`,
			"markdown_backtick_cmd":  "`tool --password` `" + canary + "`",
			"markdown_bold_cmd":      "**tool --password** " + canary,
			"shell_line_cont_split":  "tool --pass\\\nword " + canary,
			"shell_line_cont_spaced": "tool --password \\\n" + canary,
		}
		for name, payload := range yamlPayloads {
			// score-record
			dirSR := t.TempDir()
			if _, _, serr := RecordJudgeScores(loaded, dirSR, JudgeInput{
				ProjectID: "proj", RootThreadID: "th-" + name, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass", Summary: payload}},
			}, "rev", "drv", "mdl"); serr == nil {
				t.Fatalf("R22 P1-01/02 score-record accepted %s", name)
			}
			// select-candidates (summary title sanitized, metadata fields rejected)
			selRows := []T3ThreadSummary{{ThreadID: "th-" + name, ProjectID: "proj", LatestRunID: "r1", Status: "completed", Title: payload, LastRunCompletedAt: "2026-12-11T10:00:00Z"}}
			selRes, selErr := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "proj", Threads: &selRows}, "proj", "")
			if selErr == nil && (len(selRes.Selected) == 0 || strings.Contains(selRes.Selected[0].Title, canary)) {
				t.Fatalf("R22 P1-01/02 select-candidates leaked %s in title: %+v", name, selRes)
			}
			badRows := []T3ThreadSummary{{ThreadID: "th-" + name, ProjectID: "proj", LatestRunID: "r1", Status: payload, LastRunCompletedAt: "2026-12-11T10:00:00Z"}}
			if _, berr := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "proj", Threads: &badRows}, "proj", ""); berr == nil {
				t.Fatalf("R22 P1-01/02 select-candidates accepted %s in metadata field", name)
			}
			// validate-result (schema-valid baseline first, then assert explicit credential rejection!)
			baseVR, _ := json.Marshal(map[string]any{
				"schemaVersion": "0.1", "stage": "measure", "status": "completed",
				"factoryDigest": loaded.Digest, "newTasksScored": 0, "gateTriggered": false, "proposalAllowed": false,
				"summary": "clean baseline summary", "artifacts": []string{}, "metrics": map[string]any{},
			})
			var vrBaseOut bytes.Buffer
			if berr := run([]string{"validate-result", "--repo", repo, "--input", "-"}, bytes.NewReader(baseVR), &vrBaseOut); berr != nil {
				t.Fatalf("R22/R23 validate-result baseline must pass schema validation: %v", berr)
			}
			vrJSON, _ := json.Marshal(map[string]any{
				"schemaVersion": "0.1", "stage": "measure", "status": "completed",
				"factoryDigest": loaded.Digest, "newTasksScored": 0, "gateTriggered": false, "proposalAllowed": false,
				"summary": payload, "artifacts": []string{}, "metrics": map[string]any{},
			})
			var vrOut bytes.Buffer
			if verr := run([]string{"validate-result", "--repo", repo, "--input", "-"}, bytes.NewReader(vrJSON), &vrOut); verr == nil || !strings.Contains(verr.Error(), "payload rejected:") {
				t.Fatalf("R22 P1-01/02 validate-result did not reject %s with credential error: %v", name, verr)
			}
			// migrate-v1 (must fail AND create zero backup files!)
			dirMig := t.TempDir()
			v1Line, _ := json.Marshal(map[string]any{
				"threadId": "v1-" + name, "timestamp": "2026-12-11T09:00:00Z",
				"efficiency":  map[string]any{"score": 1.0, "label": "highly_efficient", "category": "pass", "reason": payload},
				"testQuality": map[string]any{"score": 1.0, "label": "well_tested", "category": "pass"},
			})
			_ = os.WriteFile(filepath.Join(dirMig, v1ScoresName), append(v1Line, '\n'), 0o600)
			if _, merr := MigrateV1Ledger(loaded, dirMig, "proj", false); merr == nil || !strings.Contains(merr.Error(), "payload rejected:") {
				t.Fatalf("R22 P1-01/02 migrate-v1 did not reject %s with secret error: %v", name, merr)
			}
			entries, _ := os.ReadDir(dirMig)
			for _, ent := range entries {
				if strings.Contains(ent.Name(), "backup") {
					t.Fatalf("R22 P1-01/02 migrate-v1 created backup despite rejected %s: %s", name, ent.Name())
				}
			}
		}
	}

	// 2. P1-03: Top-level envelope "projectId":"A" MUST NOT override B-owned schedule or B-owned duplicate rows!
	{
		dir := t.TempDir()
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "A", RootThreadID: "same", RunID: "runA", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "real_bug"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatalf("seed partial failure A|same|runA: %v", err)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		st := ComputeLedgerState(loaded, evs, corr, "", nil)
		selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
		schedB := []T3ScheduledTask{{ScheduledTaskID: selfTaskID, ProjectID: "B"}}
		rowB := T3ThreadSummary{ThreadID: "same", LatestRunID: "runA", Status: "completed", ScheduledTaskID: selfTaskID, LastRunCompletedAt: "2026-12-11T10:00:00Z"}
		rowA := T3ThreadSummary{ThreadID: "same", ProjectID: "A", LatestRunID: "runA", Status: "completed", FirstMessageID: "ordinary-msg", LastRunCompletedAt: "2026-12-11T10:00:00Z"}
		for idx, rows := range [][]T3ThreadSummary{{rowB, rowA}, {rowA, rowB}} {
			r := rows
			sel, serr := SelectCandidates(loaded, st, T3ThreadListInput{
				ProjectID: "A", ScheduledTasks: schedB, Threads: &r,
			}, "A", "")
			if serr != nil {
				t.Fatalf("R22 P1-03 order %d failed: %v", idx, serr)
			}
			if len(sel.PendingDismissals) != 0 {
				t.Fatalf("R22 P1-03 order %d B-owned schedule under envelope A must NOT dismiss A|same|runA: %+v", idx, sel.PendingDismissals)
			}
			if sel.SelectedCount != 1 || sel.Selected[0].ProjectID != "A" || sel.Selected[0].RootThreadID != "same" {
				t.Fatalf("R22 P1-03 order %d expected A|same|runA selected, got %+v", idx, sel)
			}
		}
		// Ordinary B-owned duplicate row + bare duplicate under envelope "projectId":"A" MUST NOT select under A!
		dupRows := []T3ThreadSummary{
			{ThreadID: "dup-b", ProjectID: "B", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T10:00:00Z"},
			{ThreadID: "dup-b", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T10:00:00Z"},
		}
		selDup, err := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "A", Threads: &dupRows}, "A", "")
		if err != nil || selDup.SelectedCount != 0 {
			t.Fatalf("R22 P1-03 bare duplicate of B-owned row under envelope A must NOT be selected: err=%v sel=%+v", err, selDup)
		}
	}

	// 3. P1-04: Confirmed pending timestamps MUST be enforced on write AND replay; rewriting requires explicit --supersede!
	{
		dir := t.TempDir()
		// Seed 3 pre-merge failures + pr_merged at 10:00Z
		for i := range 3 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("pre-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T08:00:00Z", TaskFinishedAt: "2026-12-11T08:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "win_bug"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Categories: []string{"win_bug"}, RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/901", MergedAt: "2026-12-11T10:00:00Z"},
		}); err != nil {
			t.Fatal(err)
		}
		// 19 legitimate post-merge tasks at 11:00Z
		for i := range 19 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("post-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T11:00:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		// 1 pending task confirmed at 09:00Z (pre-merge!)
		evFalse := false
		pendingEv, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "pend-09", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:05:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl")
		if err != nil {
			t.Fatal(err)
		}
		// Verification MUST fail at 19/20
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T12:00:00Z",
			Finding: LedgerFinding{Categories: []string{"win_bug"}, RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/901"},
		}); err == nil {
			t.Fatalf("R22 P1-04 verification must fail at 19/20")
		}
		// Second evidence_pending at 11:00Z MUST be rejected!
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "pend-09", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:06:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err == nil {
			t.Fatalf("R22 P1-04 conflicting second evidence_pending must be rejected")
		}
		// Scoring pend-09 at 11:00Z WITHOUT --supersede MUST be rejected!
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "pend-09", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:10:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err == nil {
			t.Fatalf("R22 P1-04 silent rewrite of confirmed pending timestamp without --supersede must be rejected")
		}
		// Raw injected task_scored(11:00Z) without supersedesEventId MUST fail replay (corruptLines == 1)!
		evPath := filepath.Join(dir, eventsV2Name)
		origRaw, _ := os.ReadFile(evPath)
		evTrue := true
		effBuilt, _ := buildValidatedScore(loaded.Scorers["efficiency"], JudgeScoreItem{Label: "highly_efficient", Category: "pass"})
		tampered := LedgerEvent{
			SchemaVersion: 2, Event: "task_scored", EventID: "evt-r22-p104-tamper",
			RecordedAt: "2026-12-11T11:10:00Z", ProjectID: "proj", Source: "live",
			Task:    &LedgerTaskRef{RootThreadID: "pend-09", RunID: "r1", FinishedAt: "2026-12-11T11:00:00Z", Status: "completed"},
			Factory: &LedgerFactoryMeta{Revision: "rev", Digest: loaded.Digest, JudgeDriver: "drv", JudgeModel: "mdl"},
			Scores:  map[string]LedgerScore{"efficiency": effBuilt}, EvidenceComplete: &evTrue,
		}
		rawTamper, _ := marshalJSONNoEscape(tampered)
		_ = os.WriteFile(evPath, append(append([]byte{}, origRaw...), append(rawTamper, '\n')...), 0o600)
		_, corrT, _ := readLedgerEvents(dir, loaded)
		if corrT != 1 {
			t.Fatalf("R22 P1-04 tampered task_scored contradicting pending timestamp must fail replay (corrupt=1), got %d", corrT)
		}
		// Restore clean ledger and perform EXPLICIT --supersede correction -> succeeds, links pendingEv, replays clean!
		_ = os.WriteFile(evPath, origRaw, 0o600)
		supEv, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "pend-09", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:10:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z", Supersede: true,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl")
		if err != nil || supEv.SupersedesEventID != pendingEv.EventID {
			t.Fatalf("R22 P1-04 explicit --supersede against timestamped pending failed: err=%v sup=%+v wantPred=%s", err, supEv, pendingEv.EventID)
		}
		_, corrClean, _ := readLedgerEvents(dir, loaded)
		if corrClean != 0 {
			t.Fatalf("R22 P1-04 audited --supersede must replay cleanly, got corrupt=%d", corrClean)
		}
	}

	// 4. P1-05: Contradictory V1 cutoff dismissal MUST be rejected across selection, write, AND replay!
	{
		dir := t.TempDir()
		v1Line := `{"threadId":"v1th","timestamp":"2026-12-11T10:00:00Z","efficiency":{"score":1.0,"label":"highly_efficient","category":"pass"},"testQuality":{"score":1.0,"label":"well_tested","category":"pass"}}` + "\n"
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Line), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
			t.Fatal(err)
		}
		// Partial live failure confirmed at 11:00Z (after 10:00Z V1 cutoff)
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "v1th", RunID: "r-live", Status: "completed",
			RecordedAt: "2026-12-11T11:05:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "real_bug"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		// Selection with contradictory 09:00Z timestamp emits 0 dismissal hints and quarantines as conflicting_ledger_timestamp!
		rows := []T3ThreadSummary{{ThreadID: "v1th", ProjectID: "proj", LatestRunID: "r-live", Status: "completed", LastRunCompletedAt: "2026-12-11T09:00:00Z"}}
		sel, serr := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", Threads: &rows}, "proj", "")
		if serr != nil || len(sel.PendingDismissals) != 0 || sel.SelectedCount != 0 || len(sel.Skipped) != 1 || sel.Skipped[0].Reason != "conflicting_ledger_timestamp" {
			t.Fatalf("R22 P1-05 selection must block contradictory V1 dismissal hint: err=%v sel=%+v", serr, sel)
		}
		// Direct write dismissal with 09:00Z MUST be rejected!
		if _, _, derr := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "v1th", RunID: "r-live", Status: "completed",
			TaskFinishedAt: "2026-12-11T09:00:00Z", DismissReason: "covered_by_v1_legacy_cutoff",
		}, "rev", "drv", "mdl"); derr == nil {
			t.Fatalf("R22 P1-05 live write must reject contradictory V1 dismissal timestamp")
		}
		// Raw injected evidence_dismissed(09:00Z) MUST fail replay (corruptLines == 1)!
		evPath := filepath.Join(dir, eventsV2Name)
		origRaw, _ := os.ReadFile(evPath)
		evFalse := false
		badDis := LedgerEvent{
			SchemaVersion: 2, Event: "evidence_dismissed", EventID: "evt-r22-p105-bad-dis",
			RecordedAt: "2026-12-11T11:10:00Z", ProjectID: "proj", Source: "live",
			Task:             &LedgerTaskRef{RootThreadID: "v1th", RunID: "r-live", FinishedAt: "2026-12-11T09:00:00Z", Status: "completed"},
			EvidenceComplete: &evFalse, DismissReason: "covered_by_v1_legacy_cutoff",
		}
		rawBadDis, _ := marshalJSONNoEscape(badDis)
		_ = os.WriteFile(evPath, append(origRaw, append(rawBadDis, '\n')...), 0o600)
		_, corrDis, _ := readLedgerEvents(dir, loaded)
		if corrDis != 1 {
			t.Fatalf("R22 P1-05 contradictory evidence_dismissed must fail replay (corrupt=1), got %d", corrDis)
		}
	}

	// 5. P2-06 & P2-07: V1 migration events excluded from CountEffectiveNewTasksSince AND raw JSON emits explicit cycleNewTasks:0 & cycleNewTaskKeys:[]!
	{
		dir := t.TempDir()
		var v1Buf strings.Builder
		for i := range 3 {
			fmt.Fprintf(&v1Buf, `{"threadId":"mig-%d","timestamp":"2026-12-11T09:0%d:00Z","efficiency":{"score":0.4,"label":"mostly_inefficient","category":"v1_cause"},"testQuality":{"score":1.0,"label":"well_tested","category":"pass"}}`+"\n", i, i)
		}
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Buf.String()), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
			t.Fatal(err)
		}
		var repOut bytes.Buffer
		if err := run([]string{"report", "--repo", repo, "--ledger-dir", dir, "--project-id", "proj", "--since-event-count", "0", "--format", "json"}, nil, &repOut); err != nil {
			t.Fatal(err)
		}
		var rawMap map[string]any
		if err := json.Unmarshal(repOut.Bytes(), &rawMap); err != nil {
			t.Fatal(err)
		}
		if cnt, ok := rawMap["cycleNewTasks"].(float64); !ok || cnt != 0 {
			t.Fatalf("R22 P2-06/07 expected explicit JSON cycleNewTasks=0 after V1 migration, got raw=%s", repOut.String())
		}
		if keys, ok := rawMap["cycleNewTaskKeys"].([]any); !ok || len(keys) != 0 {
			t.Fatalf("R22 P2-06/07 expected explicit JSON cycleNewTaskKeys=[], got raw=%s", repOut.String())
		}
		var st LedgerStateV2
		_ = json.Unmarshal(repOut.Bytes(), &st)
		if st.Gate.ProposalAllowed {
			t.Fatalf("R22 P2-06 V1 migration alone must NOT set proposalAllowed=true: %+v", st.Gate)
		}
		// Without --since-event-count, both cycle fields stay omitted.
		var repNoSince bytes.Buffer
		if err := run([]string{"report", "--repo", repo, "--ledger-dir", dir, "--project-id", "proj", "--format", "json"}, nil, &repNoSince); err != nil {
			t.Fatal(err)
		}
		var rawNoSince map[string]any
		_ = json.Unmarshal(repNoSince.Bytes(), &rawNoSince)
		if _, has1 := rawNoSince["cycleNewTasks"]; has1 {
			t.Fatalf("R22 P2-07 cycleNewTasks must be omitted when --since-event-count is not passed")
		}
		if _, has2 := rawNoSince["cycleNewTaskKeys"]; has2 {
			t.Fatalf("R22 P2-07 cycleNewTaskKeys must be omitted when --since-event-count is not passed")
		}
	}

	// 6. P2-08: 201 unreadable pending attempts terminate finitely with zero repeats AND resume cleanly on next cycle!
	{
		var pendingKeys []string
		var rows []T3ThreadSummary
		for i := range 201 {
			tid := fmt.Sprintf("u%03d", i)
			pendingKeys = append(pendingKeys, taskKeyFor("proj", tid, "r1"))
			rows = append(rows, T3ThreadSummary{ThreadID: tid, ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T10:00:00Z"})
		}
		st := LedgerStateV2{EvidencePending: pendingKeys}
		var attempted []AttemptedRunRef
		offset := 0
		seen := map[string]int{}
		terminated := false
		for pass := range 25 {
			sel, serr := SelectCandidates(loaded, st, T3ThreadListInput{
				ProjectID: "proj", PendingOffset: offset, AttemptedRuns: attempted, Threads: &rows,
			}, "proj", "")
			if serr != nil {
				t.Fatalf("R22 P2-08 pass %d failed: %v", pass, serr)
			}
			if sel.SelectedCount == 0 {
				if !sel.PendingCycleComplete {
					t.Fatalf("R22 P2-08 expected PendingCycleComplete=true on termination")
				}
				terminated = true
				offset = sel.NextPendingOffset
				break
			}
			for _, c := range sel.Selected {
				seen[c.RootThreadID]++
				if seen[c.RootThreadID] > 1 {
					t.Fatalf("R22 P2-08 repeated candidate %s on pass %d", c.RootThreadID, pass)
				}
				attempted = append(attempted, AttemptedRunRef{ProjectID: "proj", RootThreadID: c.RootThreadID, RunID: c.RunID})
			}
			offset = sel.NextPendingOffset
		}
		if !terminated {
			t.Fatalf("R22 P2-08 201 unreadable pending attempts did not terminate finitely")
		}
		// Next cycle starting at returned offset (200) immediately visits u200!
		selNext, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", PendingOffset: offset, Threads: &rows}, "proj", "")
		if err != nil || selNext.SelectedCount == 0 || selNext.Selected[0].RootThreadID != "u200" {
			t.Fatalf("R22 P2-08 next cycle must resume at u200: err=%v sel=%+v", err, selNext)
		}
		// Even feeding all 201 + duplicate u000 at end retains newest occurrence and returns 0 selected!
		att202 := make([]AttemptedRunRef, 0, 202)
		for i := range 201 {
			att202 = append(att202, AttemptedRunRef{ProjectID: "proj", RootThreadID: fmt.Sprintf("u%03d", i), RunID: "r1"})
		}
		att202 = append(att202, AttemptedRunRef{ProjectID: "proj", RootThreadID: "u000", RunID: "r1"})
		sel202, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", PendingOffset: 0, AttemptedRuns: att202, Threads: &rows}, "proj", "")
		if err != nil || sel202.SelectedCount != 0 || !sel202.PendingCycleComplete {
			t.Fatalf("R22 P2-08 201+dup attempts must return 0 selected & PendingCycleComplete=true: err=%v sel=%+v", err, sel202)
		}
	}

	// 7. P2-09: Foreign, current, excluded, terminally dismissed, and already-scored rows NEVER set needsRunTimestampCheck!
	{
		allSnaps := []string{}
		for _, slug := range sortedKeys(loaded.Scorers) {
			allSnaps = append(allSnaps, slug+":"+loaded.Scorers[slug].RubricDigest)
		}
		st := LedgerStateV2{
			LegacyCutoffs: map[string]string{
				"proj|v1-dismissed": "2026-12-11T10:00:00Z",
				"proj|v1-scored":    "2026-12-11T10:00:00Z",
				"proj|v1-uncertain": "2026-12-11T10:00:00Z",
			},
			DismissedTasks:  map[string]string{"proj|v1-dismissed|r1": "covered_by_v1_legacy_cutoff"},
			ScoredSnapshots: map[string][]string{"proj|v1-scored|r1": allSnaps},
		}
		rows := []T3ThreadSummary{
			{ThreadID: "foreign", ProjectID: "other", LatestRunID: "r1", Status: "completed", UpdatedAt: "2026-12-11T09:00:00Z"},
			{ThreadID: "cur", ProjectID: "proj", LatestRunID: "r1", Status: "completed", UpdatedAt: "2026-12-11T09:00:00Z"},
			{ThreadID: "excl", ProjectID: "proj", LatestRunID: "r1", Status: "completed", UpdatedAt: "2026-12-11T09:00:00Z"},
			{ThreadID: "v1-dismissed", ProjectID: "proj", LatestRunID: "r1", Status: "completed", UpdatedAt: "2026-12-11T09:00:00Z"},
			{ThreadID: "v1-scored", ProjectID: "proj", LatestRunID: "r1", Status: "completed", UpdatedAt: "2026-12-11T09:00:00Z"},
			{ThreadID: "v1-uncertain", ProjectID: "proj", LatestRunID: "r1", Status: "completed", UpdatedAt: "2026-12-11T09:00:00Z"},
		}
		sel, serr := SelectCandidates(loaded, st, T3ThreadListInput{
			ProjectID: "proj", CurrentThreadID: "cur", ExcludeThreadIDs: []string{"excl"}, Threads: &rows,
		}, "proj", "")
		if serr != nil || sel.SelectedCount != 0 {
			t.Fatalf("R22 P2-09 select failed: err=%v sel=%+v", serr, sel)
		}
		for _, sk := range sel.Skipped {
			if sk.RootThreadID == "v1-uncertain" {
				if !sk.NeedsRunTimestampCheck || !strings.HasPrefix(sk.Reason, "covered_by_v1_legacy_cutoff_unconfirmed:") {
					t.Fatalf("R22 P2-09 v1-uncertain must remain flagged for timestamp check: %+v", sk)
				}
			} else {
				if sk.NeedsRunTimestampCheck || sk.NeedsScheduleOriginCheck {
					t.Fatalf("R22 P2-09 non-uncertain skipped row %s (%s) must NOT set enrichment flags: %+v", sk.RootThreadID, sk.Reason, sk)
				}
			}
		}
	}

	// 8. P2-10: pr_opened citing ONLY a dismissed failure MUST be rejected on replay AND must NOT suppress active failures!
	{
		dir := t.TempDir()
		for i := range 4 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("f-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause_p210"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "f-0", RunID: "r1", Status: "completed", DismissReason: "excluded_self_improvement",
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		badPR := LedgerEvent{
			SchemaVersion: 2, Event: "pr_opened", EventID: "evt-r22-p210-dismissed-only",
			RecordedAt: "2026-12-11T11:00:00Z", ProjectID: "proj", Source: "live",
			Finding: &LedgerFinding{
				Categories: []string{"cause_p210"}, TaskKeys: []string{"proj|f-0|r1"},
				RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/210",
			},
		}
		rawBadPR, _ := marshalJSONNoEscape(badPR)
		evPath := filepath.Join(dir, eventsV2Name)
		orig, _ := os.ReadFile(evPath)
		_ = os.WriteFile(evPath, append(orig, append(rawBadPR, '\n')...), 0o600)
		evs, corr, _ := readLedgerEvents(dir, loaded)
		if corr != 1 {
			t.Fatalf("R22 P2-10 pr_opened citing only dismissed failure must fail replay (corrupt=1), got %d", corr)
		}
		// Defense-in-depth: even if ComputeLedgerState is handed the event directly, it must NOT create a pr_open suppressing f-1..f-3!
		stDirect := ComputeLedgerState(loaded, append(evs, badPR), 0, "proj", nil)
		if stDirect.Findings["cause_p210"].Status == "pr_open" || stDirect.Findings["cause_p210"].UnresolvedCount != 3 {
			t.Fatalf("R22 P2-10 zero-coverage pr_opened must not suppress 3 active failures: %+v", stDirect.Findings["cause_p210"])
		}
	}

	// 9. P2-11: Multi-project shared ledger preserves A's open finding in persisted state-v2.json after B writes!
	{
		dir := t.TempDir()
		for i := range 3 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "A", RootThreadID: fmt.Sprintf("a-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "cause_a"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "A", Event: "pr_opened", RecordedAt: "2026-12-11T10:30:00Z",
			Finding: LedgerFinding{Categories: []string{"cause_a"}, RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/211"},
		}); err != nil {
			t.Fatal(err)
		}
		// Project B writes a score
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "B", RootThreadID: "b-1", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:00:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		persistedRaw, err := os.ReadFile(filepath.Join(dir, stateV2Name))
		if err != nil {
			t.Fatal(err)
		}
		var persisted LedgerStateV2
		if err := json.Unmarshal(persistedRaw, &persisted); err != nil {
			t.Fatal(err)
		}
		if persisted.Findings["A|cause_a"].Status != "pr_open" {
			t.Fatalf("R22 P2-11 persisted state-v2.json lost A's open finding after B wrote: %+v", persisted.Findings)
		}
	}

	// 10. P2-12: Safe CLI controls pass; adversarial lookalikes still fail!
	{
		for _, safe := range []string{
			"tool --password ***",
			"note\ntool --password ***",
			"tool --password=${TOKEN}",
			"Authorization: Bearer ${TOKEN}",
			`gh auth login --with-token "--hostname" github.com`,
		} {
			if err := checkNoSecrets(safe); err != nil {
				t.Fatalf("R22 P2-12 safe input falsely rejected (%q): %v", safe, err)
			}
		}
		for _, unsafe := range []string{
			"tool --password=${TOKEN}" + canary,
			"Authorization: Bearer ${TOKEN}" + canary,
			`gh auth login --with-token "--SECRET" github.com`,
		} {
			if err := checkNoSecrets(unsafe); err == nil {
				t.Fatalf("R22 P2-12 unsafe input falsely accepted: %q", unsafe)
			}
		}
	}

	// 11. P2-13: Canonical project A schedule bound to thread:project:B:foreign or nested prefix MUST report drift!
	{
		basePlan, err := BuildSchedulePlan(loaded, nil, "A")
		if err != nil || len(basePlan.Expected) == 0 {
			t.Fatalf("build base plan: %v", err)
		}
		makeCurrent := func(boundID string) *T3ScheduledTaskList {
			tasks := make([]T3ScheduledTask, 0, len(basePlan.Expected))
			for _, exp := range basePlan.Expected {
				tItem := T3ScheduledTask{
					ScheduledTaskID: exp.ScheduledTaskID,
					ProjectID:       "A",
					Title:           exp.DisplayName,
					Enabled:         exp.Enabled,
					Prompt:          exp.ThinPrompt,
				}
				tItem.Schedule.Type = "fixed_time"
				tItem.Schedule.TimeOfDay = exp.LocalTimeOfDay
				tItem.Schedule.Weekdays = exp.LocalWeekdays
				if exp.Automation == "self-improvement" {
					tItem.BoundThreadID = boundID
				}
				tasks = append(tasks, tItem)
			}
			return &T3ScheduledTaskList{Tasks: &tasks}
		}
		for _, badBound := range []string{"thread:project:B:foreign", "thread:project:A:thread:project:B:nested"} {
			planBad, perr := BuildSchedulePlan(loaded, makeCurrent(badBound), "A")
			if perr != nil {
				t.Fatalf("R22 P2-13 plan(%s) err: %v", badBound, perr)
			}
			foundDrift := false
			for _, d := range planBad.Diffs {
				if d.Automation == "self-improvement" && d.Status == "drift" {
					foundDrift = true
				}
			}
			if !foundDrift {
				t.Fatalf("R22 P2-13 incompatible boundThreadId %q must report drift, got %+v", badBound, planBad.Diffs)
			}
		}
		planGood, err := BuildSchedulePlan(loaded, makeCurrent("thread:project:A:valid"), "A")
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range planGood.Diffs {
			if d.Status != "in_sync" {
				t.Fatalf("R22 P2-13 valid qualified boundThreadId should be in_sync, got %+v", d)
			}
		}
	}

	// 12. P2-14: Invalid RFC3339 offsets +24:00 and +01:60 rejected across selection, write, and replay!
	{
		for _, badTS := range []string{"2026-12-11T10:00:00+24:00", "2026-12-11T10:00:00+01:60", "2026-12-11T10:00:00-24:00"} {
			if _, perr := parseTimestamp(badTS); perr == nil {
				t.Fatalf("R22 P2-14 parseTimestamp accepted invalid offset %s", badTS)
			}
			rows := []T3ThreadSummary{{ThreadID: "bad-ts", ProjectID: "proj", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: badTS}}
			sel, serr := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "proj", Threads: &rows}, "proj", "")
			if serr != nil || sel.SelectedCount != 0 || len(sel.Skipped) != 1 || sel.Skipped[0].Reason != "invalid_finished_at" {
				t.Fatalf("R22 P2-14 selection must reject %s as invalid_finished_at: err=%v sel=%+v", badTS, serr, sel)
			}
			dir := t.TempDir()
			if _, _, werr := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: "bad-ts", RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: badTS,
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); werr == nil {
				t.Fatalf("R22 P2-14 score-record accepted invalid offset %s", badTS)
			}
		}
		for _, goodTS := range []string{"2026-12-11T10:00:00+08:00", "2026-12-11T10:00:00-23:59", "2026-12-11T10:00:00Z"} {
			if _, perr := parseTimestamp(goodTS); perr != nil {
				t.Fatalf("R22 P2-14 valid RFC3339 %s rejected: %v", goodTS, perr)
			}
		}
	}

	// 13. P2-15: 20 nested thread:project:A:thread:project:B:badNN IDs MUST be quarantined BEFORE batch allocation!
	{
		rows := make([]T3ThreadSummary, 0, 21)
		for i := range 20 {
			rows = append(rows, T3ThreadSummary{
				ThreadID:  fmt.Sprintf("thread:project:A:thread:project:B:bad%02d", i),
				ProjectID: "A", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T10:00:00Z",
			})
		}
		rows = append(rows, T3ThreadSummary{
			ThreadID: "thread:project:A:good-01", ProjectID: "A", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T10:00:00Z",
		})
		sel, serr := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "A", Threads: &rows}, "A", "")
		if serr != nil || sel.SelectedCount != 1 || sel.Selected[0].RootThreadID != "good-01" || sel.SkippedCount != 20 {
			t.Fatalf("R22 P2-15 nested thread IDs must be quarantined before batch allocation: err=%v sel=%+v", serr, sel)
		}
		for _, sk := range sel.Skipped {
			if sk.Reason != "invalid_identity" {
				t.Fatalf("R22 P2-15 expected invalid_identity skip, got %+v", sk)
			}
		}
		dir := t.TempDir()
		if _, _, werr := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "A", RootThreadID: "thread:project:A:thread:project:B:bad00", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); werr == nil {
			t.Fatalf("R22 P2-15 score-record must reject nested thread:project prefix")
		}
	}
}

func TestRound24FinalRegressions(t *testing.T) {
	repo := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(repo)
	if err != nil {
		t.Fatalf("load repo: %v", err)
	}
	canary := "R24SYNTHCANARY847261"

	// 1. R23 P1-01, P1-02 & P2-06: Blockquote colon-free YAML, CR-only YAML, YAML arrays nested inside invalid
	// outer brackets, Markdown underline/strikethrough CLI, and quote/backslash-spliced CLI flags MUST be rejected
	// across ALL 4 CLI commands with explicit credential error (on a verified schema-valid baseline)!
	{
		baseVR, _ := json.Marshal(map[string]any{
			"schemaVersion": "0.1", "stage": "measure", "status": "completed",
			"factoryDigest": loaded.Digest, "newTasksScored": 0, "gateTriggered": false, "proposalAllowed": false,
			"summary": "clean baseline summary", "artifacts": []string{}, "metrics": map[string]any{},
		})
		var baseOut bytes.Buffer
		if berr := run([]string{"validate-result", "--repo", repo, "--input", "-"}, bytes.NewReader(baseVR), &baseOut); berr != nil {
			t.Fatalf("R23 P2-06 clean validate-result baseline failed: %v", berr)
		}

		payloads := map[string]string{
			"blockquote_yaml_seq":     "> - tool\n> - --password\n> - " + canary,
			"blockquote_dash_seq":     "> -\n>   tool\n> -\n>   --password\n> -\n>   " + canary,
			"cr_only_yaml_seq":        "- tool\r- --password\r- " + canary,
			"cr_only_standalone_dash": "-\r  tool\r-\r  --password\r-\r  " + canary,
			"nested_invalid_bracket":  "[outer [tool, --password, " + canary + "]]",
			"nested_invalid_brace":    "{outer [tool, --password, " + canary + "]}",
			"md_double_underline_cli": "__tool --password__ " + canary,
			"md_single_underline_cli": "_tool --password_ " + canary,
			"md_strikethrough_cli":    "~~tool --password~~ " + canary,
			"single_quote_splice_cli": "tool --pa'ss'word " + canary,
			"double_quote_splice_cli": `tool --pa"ss"word ` + canary,
			"backslash_splice_cli":    `tool --pa\ssword ` + canary,
			"empty_quote_env_assign":  "password=''" + canary,
			"empty_quote_bearer":      "Bearer ''" + canary,
		}
		for name, payload := range payloads {
			dirSR := t.TempDir()
			if _, _, serr := RecordJudgeScores(loaded, dirSR, JudgeInput{
				ProjectID: "proj", RootThreadID: "th-" + name, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass", Summary: payload}},
			}, "rev", "drv", "mdl"); serr == nil || !strings.Contains(serr.Error(), "payload rejected:") {
				t.Fatalf("R23 P1-01/02 score-record failed to reject %s with credential error: %v", name, serr)
			}
			selRows := []T3ThreadSummary{{ThreadID: "th-" + name, ProjectID: "proj", LatestRunID: "r1", Status: "completed", Title: payload, LastRunCompletedAt: "2026-12-11T10:00:00Z"}}
			selRes, selErr := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "proj", Threads: &selRows}, "proj", "")
			if selErr == nil && (len(selRes.Selected) == 0 || strings.Contains(selRes.Selected[0].Title, canary)) {
				t.Fatalf("R23 P1-01/02 select-candidates leaked %s in title: %+v", name, selRes)
			}
			vrJSON, _ := json.Marshal(map[string]any{
				"schemaVersion": "0.1", "stage": "measure", "status": "completed",
				"factoryDigest": loaded.Digest, "newTasksScored": 0, "gateTriggered": false, "proposalAllowed": false,
				"summary": payload, "artifacts": []string{}, "metrics": map[string]any{},
			})
			var vrOut bytes.Buffer
			if verr := run([]string{"validate-result", "--repo", repo, "--input", "-"}, bytes.NewReader(vrJSON), &vrOut); verr == nil || !strings.Contains(verr.Error(), "payload rejected:") {
				t.Fatalf("R23 P1-01/02 validate-result failed to reject %s with credential error: %v", name, verr)
			}
			dirMig := t.TempDir()
			v1Line, _ := json.Marshal(map[string]any{
				"threadId": "v1-" + name, "timestamp": "2026-12-11T09:00:00Z",
				"efficiency":  map[string]any{"score": 1.0, "label": "highly_efficient", "category": "pass", "reason": payload},
				"testQuality": map[string]any{"score": 1.0, "label": "well_tested", "category": "pass"},
			})
			_ = os.WriteFile(filepath.Join(dirMig, v1ScoresName), append(v1Line, '\n'), 0o600)
			if _, merr := MigrateV1Ledger(loaded, dirMig, "proj", false); merr == nil || !strings.Contains(merr.Error(), "payload rejected:") {
				t.Fatalf("R23 P1-01/02 migrate-v1 failed to reject %s with credential error: %v", name, merr)
			}
			entries, _ := os.ReadDir(dirMig)
			for _, ent := range entries {
				if strings.Contains(ent.Name(), "backup") {
					t.Fatalf("R23 P1-01/02 migrate-v1 leaked backup on %s: %s", name, ent.Name())
				}
			}
		}
		// Safe controls MUST pass!
		for _, safe := range []string{
			"tool --pa'ss'word ***",
			"tool --pa'ss'word=${TOKEN}",
			`password=""`,
			"ordinary prose with hyphen - and 'single quotes'",
		} {
			if err := checkNoSecrets(safe); err != nil {
				t.Fatalf("R23 P1-02 safe control falsely rejected (%q): %v", safe, err)
			}
		}
	}

	// 2. R23 P1-03: Explicit projectId=A with B-owned schedule ID is quarantined without dismissing A's failure,
	// AND two bare duplicates (only one tagged with B's schedule ID) NEVER select the untagged duplicate under A in either order!
	{
		dir := t.TempDir()
		for i := range 3 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "A", RootThreadID: fmt.Sprintf("fa-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "a_cause"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		st := ComputeLedgerState(loaded, evs, corr, "", nil)
		selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
		schedB := []T3ScheduledTask{{ScheduledTaskID: selfTaskID, ProjectID: "B"}}
		conflictRows := []T3ThreadSummary{
			{ThreadID: "fa-0", ProjectID: "A", LatestRunID: "r1", Status: "completed", ScheduledTaskID: selfTaskID, LastRunCompletedAt: "2026-12-11T10:00:00Z"},
		}
		selC, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "A", ScheduledTasks: schedB, Threads: &conflictRows}, "A", "")
		if err != nil || len(selC.PendingDismissals) != 0 || selC.SelectedCount != 0 || len(selC.Skipped) != 1 || selC.Skipped[0].Reason != "conflicting_schedule_project" {
			t.Fatalf("R23 P1-03 explicit A + B-schedule conflict must quarantine without dismissing A: err=%v sel=%+v", err, selC)
		}
		// Part 2: Two bare duplicates (one carrying B's schedule ID, one bare untagged) under envelope A -> 0 selected in both orders!
		bareTagged := T3ThreadSummary{ThreadID: "bare-b", LatestRunID: "r1", Status: "completed", ScheduledTaskID: selfTaskID, LastRunCompletedAt: "2026-12-11T10:00:00Z"}
		barePlain := T3ThreadSummary{ThreadID: "bare-b", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T10:00:00Z"}
		for idx, rows := range [][]T3ThreadSummary{{bareTagged, barePlain}, {barePlain, bareTagged}} {
			r := rows
			selB, serr := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "A", ScheduledTasks: schedB, Threads: &r}, "A", "")
			if serr != nil || selB.SelectedCount != 0 {
				t.Fatalf("R23 P1-03 order %d untagged bare sibling of B-scheduled row must NOT be selected under A: err=%v sel=%+v", idx, serr, selB)
			}
		}
	}

	// 3. R23 P1-04: Replay MUST reject reusing a stale evidence_pending predecessor after a --supersede correction!
	{
		dir := t.TempDir()
		for i := range 3 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("pre-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T08:00:00Z", TaskFinishedAt: "2026-12-11T08:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "p104_bug"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Categories: []string{"p104_bug"}, RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/904", MergedAt: "2026-12-11T10:00:00Z"},
		}); err != nil {
			t.Fatal(err)
		}
		for i := range 19 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("post-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T11:00:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		evFalse := false
		pendEv, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "pend-stale", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:05:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl")
		if err != nil {
			t.Fatal(err)
		}
		// Correct timestamp from 11:00 -> 09:00 via explicit --supersede on efficiency
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "pend-stale", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:10:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z", Supersede: true,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		// Tamper: inject test-quality referencing stale pendEv to rewrite timestamp back to 11:00Z!
		evTrue := true
		tqBuilt, _ := buildValidatedScore(loaded.Scorers["test-quality"], JudgeScoreItem{Label: "well_tested", Category: "pass"})
		tamper := LedgerEvent{
			SchemaVersion: 2, Event: "task_scored", EventID: "evt-r23-p104-stale-pend",
			RecordedAt: "2026-12-11T11:15:00Z", ProjectID: "proj", Source: "live",
			SupersedesEventID: pendEv.EventID,
			Task:              &LedgerTaskRef{RootThreadID: "pend-stale", RunID: "r1", FinishedAt: "2026-12-11T11:00:00Z", Status: "completed"},
			Factory:           &LedgerFactoryMeta{Revision: "rev", Digest: loaded.Digest, JudgeDriver: "drv", JudgeModel: "mdl"},
			Scores:            map[string]LedgerScore{"test-quality": tqBuilt}, EvidenceComplete: &evTrue,
		}
		rawTamper, _ := marshalJSONNoEscape(tamper)
		evPath := filepath.Join(dir, eventsV2Name)
		orig, _ := os.ReadFile(evPath)
		_ = os.WriteFile(evPath, append(orig, append(rawTamper, '\n')...), 0o600)
		evs, corr, _ := readLedgerEvents(dir, loaded)
		if corr != 1 {
			t.Fatalf("R23 P1-04 stale evidence_pending predecessor must fail replay (corrupt=1), got %d", corr)
		}
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		if st.Findings["p104_bug"].PostMergeTasks != 19 {
			t.Fatalf("R23 P1-04 expected 19 postMergeTasks after rejecting stale pending predecessor, got %d", st.Findings["p104_bug"].PostMergeTasks)
		}
	}

	// 4. R23 P2-01: First --supersede correcting a pending timestamp counts identically whether combined or split!
	{
		for _, split := range []bool{false, true} {
			dir := t.TempDir()
			for i := range 2 {
				if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
					ProjectID: "proj", RootThreadID: fmt.Sprintf("old-%d", i), RunID: "r1", Status: "completed",
					RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
					Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "p201_cause"}},
				}, "rev", "drv", "mdl"); err != nil {
					t.Fatal(err)
				}
			}
			evFalse := false
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: "pend-new", RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:30:00Z", TaskFinishedAt: "2026-12-11T09:10:00Z", EvidenceComplete: &evFalse,
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
			// Baseline = 3 events (2 pre-cycle scored + 1 pending)
			if !split {
				_, st1, err := RecordJudgeScores(loaded, dir, JudgeInput{
					ProjectID: "proj", RootThreadID: "pend-new", RunID: "r1", Status: "completed",
					RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T09:50:00Z", Supersede: true,
					Judgments: map[string]JudgeScoreItem{
						"efficiency":   {Label: "mostly_inefficient", Category: "p201_cause"},
						"test-quality": {Label: "well_tested", Category: "pass"},
					},
				}, "rev", "drv", "mdl")
				if err != nil || st1.NewTasksDelta != 1 {
					t.Fatalf("R23 P2-01 combined first --supersede expected newTasksDelta=1, got err=%v delta=%d", err, st1.NewTasksDelta)
				}
			} else {
				_, st1, err := RecordJudgeScores(loaded, dir, JudgeInput{
					ProjectID: "proj", RootThreadID: "pend-new", RunID: "r1", Status: "completed",
					RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T09:50:00Z", Supersede: true,
					Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "p201_cause"}},
				}, "rev", "drv", "mdl")
				if err != nil || st1.NewTasksDelta != 1 {
					t.Fatalf("R23 P2-01 split first --supersede expected newTasksDelta=1, got err=%v delta=%d", err, st1.NewTasksDelta)
				}
				_, st2, err := RecordJudgeScores(loaded, dir, JudgeInput{
					ProjectID: "proj", RootThreadID: "pend-new", RunID: "r1", Status: "completed",
					RecordedAt: "2026-12-11T10:01:00Z", TaskFinishedAt: "2026-12-11T09:50:00Z",
					Judgments: map[string]JudgeScoreItem{"test-quality": {Label: "well_tested", Category: "pass"}},
				}, "rev", "drv", "mdl")
				if err != nil || st2.NewTasksDelta != 0 {
					t.Fatalf("R23 P2-01 split second write expected newTasksDelta=0, got err=%v delta=%d", err, st2.NewTasksDelta)
				}
			}
			var rep bytes.Buffer
			if err := run([]string{"report", "--repo", repo, "--ledger-dir", dir, "--project-id", "proj", "--since-event-count", "3", "--format", "json"}, nil, &rep); err != nil {
				t.Fatal(err)
			}
			var stRep LedgerStateV2
			_ = json.Unmarshal(rep.Bytes(), &stRep)
			if stRep.CycleNewTasks == nil || *stRep.CycleNewTasks != 1 || !stRep.Gate.ProposalAllowed {
				t.Fatalf("R23 P2-01 (split=%v) expected cycleNewTasks=1 & proposalAllowed=true, got %+v", split, stRep)
			}
		}
	}

	// 5. R23 P2-02: Late evidence_pending confirming finishedAt immediately updates existing partial score's
	// effectiveTime, finding status (monitoring vs reopened), AND postMergeTasks / verification window!
	{
		dir := t.TempDir()
		for i := range 3 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("seed-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T08:00:00Z", TaskFinishedAt: "2026-12-11T08:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "p202_bug"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Categories: []string{"p202_bug"}, RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/902", MergedAt: "2026-12-11T10:00:00Z"},
		}); err != nil {
			t.Fatal(err)
		}
		// Partial failure scored at 11:00 WITHOUT taskFinishedAt -> temporarily reopened
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "late-fail", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:00:00Z",
			Judgments:  map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "p202_bug"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		// Late evidence_pending confirms actual completion at 09:00 (pre-merge!) -> immediately restores monitoring!
		evFalse := false
		if _, stAfterPend, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "late-fail", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:05:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil || stAfterPend.Findings["p202_bug"].Status != "monitoring" {
			t.Fatalf("R23 P2-02 late pending 09:00 must immediately restore monitoring: err=%v finding=%+v", err, stAfterPend.Findings["p202_bug"])
		}
		// Reverse direction: 19 confirmed post-merge tasks + 1 partial passing task confirmed late at 11:00 -> 20/20 verified!
		for i := range 19 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("pm-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T11:00:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "pm-late", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:10:00Z",
			Judgments:  map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, stConf, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "pm-late", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:15:00Z", TaskFinishedAt: "2026-12-11T11:10:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil || stConf.Findings["p202_bug"].PostMergeTasks != 20 {
			t.Fatalf("R23 P2-02 late pending confirmation must count as 20th postMergeTask: err=%v post=%d", err, stConf.Findings["p202_bug"].PostMergeTasks)
		}
		if _, stVer, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T12:00:00Z",
			Finding: LedgerFinding{Categories: []string{"p202_bug"}, RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/902"},
		}); err != nil || stVer.Findings["p202_bug"].Status != "verified" {
			t.Fatalf("R23 P2-02 verification_completed must succeed at 20/20: err=%v finding=%+v", err, stVer.Findings["p202_bug"])
		}
	}

	// 6. R23 P2-03: 201 deferred fresh tasks + 1 writable task reaches the 202nd task without looping,
	// AND 240 pending items with alreadyScoredInCycle=1 (remainingLimit=19) caps strictly at 200 attempts (never 209)!
	{
		rows := make([]T3ThreadSummary, 0, 202)
		for i := range 201 {
			rows = append(rows, T3ThreadSummary{ThreadID: fmt.Sprintf("split-%03d", i), ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T10:00:00Z"})
		}
		rows = append(rows, T3ThreadSummary{ThreadID: "writable-last", ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T10:00:00Z"})
		var att []AttemptedRunRef
		reachedLast := false
		for pass := range 205 {
			sel, serr := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{
				ProjectID: "proj", AlreadyScoredInCycle: 19, AttemptedRuns: att, Threads: &rows,
			}, "proj", "")
			if serr != nil || sel.SelectedCount != 1 {
				t.Fatalf("R23 P2-03 fresh pass %d expected 1 selected: err=%v sel=%+v", pass, serr, sel)
			}
			got := sel.Selected[0].RootThreadID
			if got == "writable-last" {
				reachedLast = true
				break
			}
			att = append(att, AttemptedRunRef{ProjectID: "proj", RootThreadID: got, RunID: "r1"})
		}
		if !reachedLast {
			t.Fatalf("R23 P2-03 failed to reach writable-last after 201 deferred fresh tasks")
		}

		// Part 2: 240 pending items, alreadyScoredInCycle=1 (remainingLimit=19) -> total pending attempts MUST be <= 200 (exact 200)!
		pKeys := make([]string, 0, 240)
		pRows := make([]T3ThreadSummary, 0, 240)
		for i := range 240 {
			tid := fmt.Sprintf("p240-%03d", i)
			pKeys = append(pKeys, taskKeyFor("proj", tid, "r1"))
			pRows = append(pRows, T3ThreadSummary{ThreadID: tid, ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T10:00:00Z"})
		}
		stP := LedgerStateV2{EvidencePending: pKeys}
		var attP []AttemptedRunRef
		offset := 0
		for pass := range 20 {
			sel, serr := SelectCandidates(loaded, stP, T3ThreadListInput{
				ProjectID: "proj", AlreadyScoredInCycle: 1, PendingOffset: offset, AttemptedRuns: attP, Threads: &pRows,
			}, "proj", "")
			if serr != nil {
				t.Fatalf("R23 P2-03 pending pass %d err: %v", pass, serr)
			}
			if sel.SelectedCount == 0 {
				if !sel.PendingCycleComplete {
					t.Fatalf("R23 P2-03 expected PendingCycleComplete=true")
				}
				break
			}
			for _, c := range sel.Selected {
				attP = append(attP, AttemptedRunRef{ProjectID: "proj", RootThreadID: c.RootThreadID, RunID: c.RunID})
			}
			offset = sel.NextPendingOffset
		}
		if len(attP) != maxAttemptedRunsPerCycle || offset != maxAttemptedRunsPerCycle {
			t.Fatalf("R23 P2-03 240 pending with remainingLimit=19 must stop at exact 200 attempts (offset=200), got attempts=%d offset=%d", len(attP), offset)
		}
	}

	// 7. R23 P2-04: Excluded V1 pending run MUST skip as attempted_in_cycle with needsRunTimestampCheck=false!
	{
		st := LedgerStateV2{
			LegacyCutoffs:   map[string]string{"proj|v1-item": "2026-12-11T10:00:00Z"},
			EvidencePending: []string{"proj|v1-item|r1"},
		}
		rows := []T3ThreadSummary{{ThreadID: "v1-item", ProjectID: "proj", LatestRunID: "r1", Status: "completed", UpdatedAt: "2026-12-11T09:00:00Z"}}
		sel, serr := SelectCandidates(loaded, st, T3ThreadListInput{
			ProjectID:     "proj",
			AttemptedRuns: []AttemptedRunRef{{ProjectID: "proj", RootThreadID: "v1-item", RunID: "r1"}},
			Threads:       &rows,
		}, "proj", "")
		if serr != nil || sel.SelectedCount != 0 || len(sel.Skipped) != 1 ||
			sel.Skipped[0].Reason != "attempted_in_cycle" || sel.Skipped[0].NeedsRunTimestampCheck {
			t.Fatalf("R23 P2-04 excluded V1 pending must skip as attempted_in_cycle with needsRunTimestampCheck=false: err=%v sel=%+v", serr, sel)
		}
	}

	// 8. R23 P2-05: Multi-project finding keys MUST NOT collide across ("A", "B:defect") vs ("A:B", "defect")!
	{
		dir := t.TempDir()
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "A", RootThreadID: "t-a", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "B:defect"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "A:B", RootThreadID: "t-ab", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:01:00Z", TaskFinishedAt: "2026-12-11T10:01:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "defect"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		rawPersisted, err := os.ReadFile(filepath.Join(dir, stateV2Name))
		if err != nil {
			t.Fatal(err)
		}
		var persisted LedgerStateV2
		_ = json.Unmarshal(rawPersisted, &persisted)
		if len(persisted.Findings) != 2 || persisted.Findings["A|B:defect"].ProjectID != "A" || persisted.Findings["A:B|defect"].ProjectID != "A:B" {
			t.Fatalf("R23 P2-05 persisted multi-project findings collided: %+v", persisted.Findings)
		}
		for runIdx := range 10 {
			var rep bytes.Buffer
			if err := run([]string{"report", "--repo", repo, "--ledger-dir", dir, "--format", "json"}, nil, &rep); err != nil {
				t.Fatal(err)
			}
			var stRep LedgerStateV2
			_ = json.Unmarshal(rep.Bytes(), &stRep)
			if len(stRep.Findings) != 2 || stRep.Findings["A|B:defect"].ProjectID != "A" || stRep.Findings["A:B|defect"].ProjectID != "A:B" {
				t.Fatalf("R23 P2-05 unfiltered report run %d lost or collided findings: %+v", runIdx, stRep.Findings)
			}
		}
	}
}

func TestRound25FinalRegressions(t *testing.T) {
	repo := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(repo)
	if err != nil {
		t.Fatalf("load repo: %v", err)
	}
	canary := "R25SYNTHCANARY629104"

	// 1. R24 P1-01..P1-04: Embedded Markdown YAML, combined Markdown+shell quoting, nested assignment-only commands,
	// redirection literal/structured bypasses, and quoted redaction prefix + plaintext suffix MUST all be rejected
	// across ALL 4 CLI boundaries on a verified schema-valid baseline, while preserving benign controls!
	{
		baseVR, _ := json.Marshal(map[string]any{
			"schemaVersion": "0.1", "stage": "measure", "status": "completed",
			"factoryDigest": loaded.Digest, "newTasksScored": 0, "gateTriggered": false, "proposalAllowed": false,
			"summary": "clean baseline summary", "artifacts": []string{}, "metrics": map[string]any{},
		})
		var baseOut bytes.Buffer
		if berr := run([]string{"validate-result", "--repo", repo, "--input", "-"}, bytes.NewReader(baseVR), &baseOut); berr != nil {
			t.Fatalf("R24 clean validate-result baseline failed: %v", berr)
		}

		payloads := map[string]string{
			"md_quote_explicit_map":     "note\n\n> ? password\n> : " + canary + "\n\nend",
			"md_quote_folded_scalar":    "note\n\n> tool\n> --password\n> " + canary + "\n\nend",
			"para_explicit_map":         "note\n\n? password\n: " + canary + "\n\nend",
			"para_folded_scalar":        "note\n\ntool\n--password\n" + canary + "\n\nend",
			"prose_then_quoted_cont":    "prose line\n\"tool --pass\\\nword " + canary + "\"",
			"prose_then_hex_quoted":     "prose line\n\"tool --pa\\x73\\x73word " + canary + "\"",
			"fd_herestring_secret":      "tool --password 0<<<" + canary,
			"redir_target_nested_sh":    `tool > "sh -c 'tool --password ` + canary + `'"`,
			"md_under_quoted_flag":      `__tool "--password"__ ` + canary,
			"md_under_spliced_flag":     "__tool --pa'ss'word__ " + canary,
			"md_strike_spliced_flag":    `~~tool --pa"ss"word~~ ` + canary,
			"md_bold_squoted_flag":      "**tool '--password'** " + canary,
			"nested_sh_export_assign":   `sh -c "export PASSWORD=''` + canary + `; run"`,
			"quoted_gt_cli_arg":         `tool --password ">` + canary + `"`,
			"json_argv_gt_arg":          `["tool","--password",">` + canary + `"]`,
			"yaml_argv_gt_arg":          "- tool\n- --password\n- \">" + canary + "\"\n",
			"redir_attached_then_arg":   "tool --password >out.txt " + canary,
			"redir_spaced_then_arg":     "tool --password > out.txt " + canary,
			"redir_fd_then_arg":         "tool --password 2>/dev/null " + canary,
			"herestring_secret":         "gh auth login --with-token <<< " + canary,
			"bearer_dquoted_suffix":     `Authorization: Bearer "***"` + canary,
			"bearer_squoted_suffix":     `Bearer '${TOKEN}'` + canary,
			"bearer_unquoted_suffix":    `Bearer ***'` + canary + `'`,
			"kv_dquoted_suffix":         `password="***"` + canary,
			"kv_squoted_suffix":         `password='${TOKEN}'` + canary,
			"bearer_empty_quote_splice": `Authorization: Bearer ***''` + canary,
			"kv_empty_quote_splice":     `password: ***""` + canary,
			"json_glued_suffix":         `{"Authorization": "Bearer '${TOKEN}'` + canary + `"}`,
		}
		for name, payload := range payloads {
			dirSR := t.TempDir()
			if _, _, serr := RecordJudgeScores(loaded, dirSR, JudgeInput{
				ProjectID: "proj", RootThreadID: "th-" + name, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass", Summary: payload}},
			}, "rev", "drv", "mdl"); serr == nil || !strings.Contains(serr.Error(), "payload rejected:") {
				t.Fatalf("R24 P1-01..04 score-record did not reject %s with credential error: %v", name, serr)
			}
			selRows := []T3ThreadSummary{{ThreadID: "th-" + name, ProjectID: "proj", LatestRunID: "r1", Status: "completed", Title: payload, LastRunCompletedAt: "2026-12-11T10:00:00Z"}}
			selRes, selErr := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "proj", Threads: &selRows}, "proj", "")
			if selErr == nil && (len(selRes.Selected) == 0 || strings.Contains(selRes.Selected[0].Title, canary)) {
				t.Fatalf("R24 P1-01..04 select-candidates leaked %s in title: %+v", name, selRes)
			}
			vrJSON, _ := json.Marshal(map[string]any{
				"schemaVersion": "0.1", "stage": "measure", "status": "completed",
				"factoryDigest": loaded.Digest, "newTasksScored": 0, "gateTriggered": false, "proposalAllowed": false,
				"summary": payload, "artifacts": []string{}, "metrics": map[string]any{},
			})
			var vrOut bytes.Buffer
			if verr := run([]string{"validate-result", "--repo", repo, "--input", "-"}, bytes.NewReader(vrJSON), &vrOut); verr == nil || !strings.Contains(verr.Error(), "payload rejected:") {
				t.Fatalf("R24 P1-01..04 validate-result did not reject %s with credential error: %v", name, verr)
			}
			dirMig := t.TempDir()
			v1Line, _ := json.Marshal(map[string]any{
				"threadId": "v1-" + name, "timestamp": "2026-12-11T09:00:00Z",
				"efficiency":  map[string]any{"score": 1.0, "label": "highly_efficient", "category": "pass", "reason": payload},
				"testQuality": map[string]any{"score": 1.0, "label": "well_tested", "category": "pass"},
			})
			_ = os.WriteFile(filepath.Join(dirMig, v1ScoresName), append(v1Line, '\n'), 0o600)
			if _, merr := MigrateV1Ledger(loaded, dirMig, "proj", false); merr == nil || !strings.Contains(merr.Error(), "payload rejected:") {
				t.Fatalf("R24 P1-01..04 migrate-v1 did not reject %s with credential error: %v", name, merr)
			}
			entries, _ := os.ReadDir(dirMig)
			for _, ent := range entries {
				if strings.Contains(ent.Name(), "backup") {
					t.Fatalf("R24 P1-01..04 migrate-v1 created backup despite rejected %s: %s", name, ent.Name())
				}
			}
		}
		for _, safe := range []string{
			`gh auth login --with-token < token.txt`,
			`tool --password <secret>`,
			`sh -c "export PASSWORD='***'; run"`,
			`Authorization: Bearer "***"`,
			"Authorization: Bearer \"***\"\nother: ok",
			`Authorization: Bearer '${TOKEN}'`,
			`{"Authorization": "Bearer '${TOKEN}'"}`,
			`{"Authorization": "Bearer [REDACTED]", "other": "val"}`,
		} {
			if err := checkNoSecrets(safe); err != nil {
				t.Fatalf("R24 safe control falsely rejected (%q): %v", safe, err)
			}
		}
	}

	// 2. R24 P1-05: Identical writer & replay predecessor tracking across same-timestamp supersedes AND late pending confirmation!
	{
		dir := t.TempDir()
		for i := range 3 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("pre-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T08:00:00Z", TaskFinishedAt: "2026-12-11T08:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "p105_bug"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Categories: []string{"p105_bug"}, RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/905", MergedAt: "2026-12-11T10:00:00Z"},
		}); err != nil {
			t.Fatal(err)
		}
		for i := range 19 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("post-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T11:00:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		// E1 at 09:00, then same-timestamp supersede E2 at 09:00
		e1, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "same-ts", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:01:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl")
		if err != nil {
			t.Fatal(err)
		}
		e2, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "same-ts", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:02:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z", Supersede: true,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl")
		if err != nil {
			t.Fatal(err)
		}
		// Snapshot ledger before adding test-quality to test BOTH stale E1 (rejected) AND current E2 (accepted)!
		evPath := filepath.Join(dir, eventsV2Name)
		snapRaw, _ := os.ReadFile(evPath)
		evTrue := true
		tqBuilt, _ := buildValidatedScore(loaded.Scorers["test-quality"], JudgeScoreItem{Label: "well_tested", Category: "pass"})
		staleE3 := LedgerEvent{
			SchemaVersion: 2, Event: "task_scored", EventID: "evt-r24-p105-stale-e1",
			RecordedAt: "2026-12-11T11:03:00Z", ProjectID: "proj", Source: "live",
			SupersedesEventID: e1.EventID,
			Task:              &LedgerTaskRef{RootThreadID: "same-ts", RunID: "r1", FinishedAt: "2026-12-11T11:03:00Z", Status: "completed"},
			Factory:           &LedgerFactoryMeta{Revision: "rev", Digest: loaded.Digest, JudgeDriver: "drv", JudgeModel: "mdl"},
			Scores:            map[string]LedgerScore{"test-quality": tqBuilt}, EvidenceComplete: &evTrue,
		}
		rawStale, _ := marshalJSONNoEscape(staleE3)
		_ = os.WriteFile(evPath, append(append([]byte{}, snapRaw...), append(rawStale, '\n')...), 0o600)
		evsStale, corrStale, _ := readLedgerEvents(dir, loaded)
		stStale := ComputeLedgerState(loaded, evsStale, corrStale, "proj", nil)
		if corrStale != 1 || stStale.Findings["p105_bug"].PostMergeTasks != 19 {
			t.Fatalf("R24 P1-05 stale E1 predecessor must be rejected (corrupt=1, post=19), got corrupt=%d post=%d", corrStale, stStale.Findings["p105_bug"].PostMergeTasks)
		}
		// Restore snapshot and run legitimate RecordJudgeScores --supersede -> picks E2, replays with corrupt=0 & post=20!
		_ = os.WriteFile(evPath, snapRaw, 0o600)
		e3, stE3, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "same-ts", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:03:00Z", TaskFinishedAt: "2026-12-11T11:03:00Z", Supersede: true,
			Judgments: map[string]JudgeScoreItem{"test-quality": {Label: "well_tested", Category: "pass"}},
		}, "rev", "drv", "mdl")
		if err != nil || e3.SupersedesEventID != e2.EventID || stE3.CorruptLines != 0 || stE3.Findings["p105_bug"].PostMergeTasks != 20 {
			t.Fatalf("R24 P1-05 current E2 predecessor must succeed & replay clean (post=20): err=%v pred=%s want=%s corr=%d post=%d",
				err, e3.SupersedesEventID, e2.EventID, stE3.CorruptLines, stE3.Findings["p105_bug"].PostMergeTasks)
		}

		// Also verify late pending confirmation: E1 (no fin) -> P1 (09:00) -> E2 (tq, 11:03, --supersede) uses P1 and replays clean!
		dirLate := t.TempDir()
		if _, _, err := RecordJudgeScores(loaded, dirLate, JudgeInput{
			ProjectID: "proj", RootThreadID: "late-p", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:00:00Z",
			Judgments:  map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evFalse := false
		p1, _, err := RecordJudgeScores(loaded, dirLate, JudgeInput{
			ProjectID: "proj", RootThreadID: "late-p", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:01:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl")
		if err != nil {
			t.Fatal(err)
		}
		eLate, _, err := RecordJudgeScores(loaded, dirLate, JudgeInput{
			ProjectID: "proj", RootThreadID: "late-p", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:03:00Z", TaskFinishedAt: "2026-12-11T11:03:00Z", Supersede: true,
			Judgments: map[string]JudgeScoreItem{"test-quality": {Label: "well_tested", Category: "pass"}},
		}, "rev", "drv", "mdl")
		if err != nil || eLate.SupersedesEventID != p1.EventID {
			t.Fatalf("R24 P1-05 late pending --supersede expected pred=%s, got err=%v ev=%+v", p1.EventID, err, eLate)
		}
		if _, corrLate, _ := readLedgerEvents(dirLate, loaded); corrLate != 0 {
			t.Fatalf("R24 P1-05 late pending --supersede must replay cleanly, got corrupt=%d", corrLate)
		}
	}

	// 3. R24 P1-06: Conflicting threadId/id and runId aliases MUST preserve project isolation and block dismissal!
	{
		dir := t.TempDir()
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "A", RootThreadID: "one", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "real_bug"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		st := ComputeLedgerState(loaded, evs, corr, "", nil)
		selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
		rows := []T3ThreadSummary{
			{
				ThreadID: "one", ID: "thread:project:B:one", LatestRunID: "r1", Status: "completed",
				LastRunCompletedAt: "2026-12-11T10:00:00Z",
				FirstMessageID:     "scheduled-task-message:" + selfTaskID + ":1:scheduled",
			},
			{ThreadID: "dup-canon", ID: "other-canon", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T10:00:00Z"},
			{ThreadID: "dup-run", LatestRunID: "r1", LastRunID: "r2", Status: "completed", LastRunCompletedAt: "2026-12-11T10:00:00Z"},
		}
		sel, serr := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "A", Threads: &rows}, "A", "")
		if serr != nil || sel.SelectedCount != 0 || len(sel.PendingDismissals) != 0 {
			t.Fatalf("R24 P1-06 alias row with B-qualified id must NOT select or dismiss A|one|r1: err=%v sel=%+v", serr, sel)
		}
		if len(sel.Skipped) != 3 || sel.Skipped[0].Reason != "different_project" ||
			sel.Skipped[1].Reason != "conflicting_thread_id_aliases" ||
			sel.Skipped[2].Reason != "conflicting_run_id_aliases" {
			t.Fatalf("R24 P1-06 unexpected skip reasons: %+v", sel.Skipped)
		}
	}

	// 4. R24 P1-07: Duplicate schedule IDs and contradictory boundThreadId MUST be rejected before owner derivation!
	{
		selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID
		validB := T3ScheduledTask{ScheduledTaskID: selfTaskID, ProjectID: "B"}
		badA := T3ScheduledTask{ScheduledTaskID: selfTaskID, ProjectID: "A", BoundThreadID: "thread:project:B:one"}
		rows := []T3ThreadSummary{{ThreadID: "one", ProjectID: "A", LatestRunID: "r1", Status: "completed", ScheduledTaskID: selfTaskID, LastRunCompletedAt: "2026-12-11T10:00:00Z"}}
		for idx, scheds := range [][]T3ScheduledTask{{validB, badA}, {badA, validB}, {badA}} {
			if _, serr := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "A", ScheduledTasks: scheds, Threads: &rows}, "A", ""); serr == nil {
				t.Fatalf("R24 P1-07 schedule case %d with duplicate/conflicting binding must be rejected", idx)
			}
		}
	}

	// 5. R24 P2-01: Rubric rollback preserves late pending timestamp consistency across rubric A and synthetic rubric B!
	{
		dir := t.TempDir()
		for i := range 3 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("pre-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T08:00:00Z", TaskFinishedAt: "2026-12-11T08:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "p201_rb"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Categories: []string{"p201_rb"}, RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/911", MergedAt: "2026-12-11T10:00:00Z"},
		}); err != nil {
			t.Fatal(err)
		}
		for i := range 19 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("post-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T11:00:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		// Fully score task #20 WITHOUT finishedAt under rubric A
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "rb-20", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:02:00Z",
			Judgments: map[string]JudgeScoreItem{
				"efficiency":   {Label: "highly_efficient", Category: "pass"},
				"test-quality": {Label: "well_tested", Category: "pass"},
			},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		// Switch to synthetic rubric B (different factory Digest + efficiency RubricDigest) and submit late pending confirmation at 11:04
		loadedB := *loaded
		loadedB.Digest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		loadedB.Scorers = make(map[string]*ScorerDef, len(loaded.Scorers))
		for k, v := range loaded.Scorers {
			cp := *v
			if k == "efficiency" {
				cp.RubricDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			}
			loadedB.Scorers[k] = &cp
		}
		evFalse := false
		if _, _, err := RecordJudgeScores(&loadedB, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "rb-20", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:04:00Z", TaskFinishedAt: "2026-12-11T11:04:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordFindingTransition(&loadedB, dir, FindingInput{
			ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T11:10:00Z",
			Finding: LedgerFinding{Categories: []string{"p201_rb"}, RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/911"},
		}); err != nil {
			t.Fatal(err)
		}
		// Rollback to rubric A -> MUST STILL report 20 postMergeTasks, verified, corrupt=0, and NOT pending!
		evsA, corrA, err := readLedgerEvents(dir, loaded)
		if err != nil || corrA != 0 {
			t.Fatalf("R24 P2-01 replay under rubric A failed: err=%v corr=%d", err, corrA)
		}
		stA := ComputeLedgerState(loaded, evsA, corrA, "proj", nil)
		if stA.Findings["p201_rb"].PostMergeTasks != 20 || stA.Findings["p201_rb"].Status != "verified" || slices.Contains(stA.EvidencePending, "proj|rb-20|r1") {
			t.Fatalf("R24 P2-01 rollback to rubric A lost timestamp sync: finding=%+v pending=%v", stA.Findings["p201_rb"], stA.EvidencePending)
		}
	}

	// 6. R24 P2-02: Late pending confirmation of a post-merge recurrence permanently invalidates old verification!
	{
		dir := t.TempDir()
		for i := range 3 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("pre-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T08:00:00Z", TaskFinishedAt: "2026-12-11T08:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "p202_inv"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		// Unconfirmed partial failure recorded at 09:59 (before merge at 10:00, no finishedAt!)
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "ambig-fail", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T09:59:00Z",
			Judgments:  map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "p202_inv"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Categories: []string{"p202_inv"}, RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/912", MergedAt: "2026-12-11T10:00:00Z"},
		}); err != nil {
			t.Fatal(err)
		}
		for i := range 20 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("pass-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T11:00:00Z", TaskFinishedAt: "2026-12-11T11:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		if _, stVer, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T11:05:00Z",
			Finding: LedgerFinding{Categories: []string{"p202_inv"}, RefType: "pr", RefURL: "https://example.invalid/org/repo/pull/912"},
		}); err != nil || stVer.Findings["p202_inv"].Status != "verified" {
			t.Fatalf("R24 P2-02 initial verification failed: err=%v finding=%+v", err, stVer.Findings["p202_inv"])
		}
		// Late pending confirmation reveals ambig-fail actually finished at 10:01 (post-merge recurrence!)
		evFalse := false
		if _, stReopen, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "ambig-fail", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:06:00Z", TaskFinishedAt: "2026-12-11T10:01:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil || stReopen.Findings["p202_inv"].Status != "reopened" {
			t.Fatalf("R24 P2-02 late pending 10:01 must reopen finding: err=%v finding=%+v", err, stReopen.Findings["p202_inv"])
		}
		// Retracting the failure to passing MUST restore monitoring (NEVER resurrect the invalidated verified status)!
		if _, stRetract, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "ambig-fail", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:07:00Z", TaskFinishedAt: "2026-12-11T10:01:00Z", Supersede: true,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil || stRetract.Findings["p202_inv"].Status != "monitoring" {
			t.Fatalf("R24 P2-02 retracting pending-confirmed recurrence must restore monitoring (not verified!): err=%v finding=%+v", err, stRetract.Findings["p202_inv"])
		}
	}

	// 7. R24 P2-03: Pending cycle budget stays independent of changing pool membership AND caps uncertain V1 pending enrichments!
	{
		allSnaps := []string{}
		for _, slug := range sortedKeys(loaded.Scorers) {
			allSnaps = append(allSnaps, slug+":"+loaded.Scorers[slug].RubricDigest)
		}
		// Sub-case A: 240 pending runs + 200 attempted IDs; 1st attempted run is now fully scored (239 remain pending) -> 0 selected!
		pKeys239 := make([]string, 0, 239)
		rows240 := make([]T3ThreadSummary, 0, 240)
		att200 := make([]AttemptedRunRef, 0, 200)
		for i := range 240 {
			tid := fmt.Sprintf("p240-%03d", i)
			if i > 0 {
				pKeys239 = append(pKeys239, taskKeyFor("proj", tid, "r1"))
			}
			if i < 200 {
				att200 = append(att200, AttemptedRunRef{ProjectID: "proj", RootThreadID: tid, RunID: "r1"})
			}
			rows240 = append(rows240, T3ThreadSummary{ThreadID: tid, ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T10:00:00Z"})
		}
		stScoredOne := LedgerStateV2{
			EvidencePending: pKeys239,
			ScoredSnapshots: map[string][]string{taskKeyFor("proj", "p240-000", "r1"): allSnaps},
		}
		selA, err := SelectCandidates(loaded, stScoredOne, T3ThreadListInput{ProjectID: "proj", AttemptedRuns: att200, Threads: &rows240}, "proj", "")
		if err != nil || selA.SelectedCount != 0 || !selA.PendingCycleComplete {
			t.Fatalf("R24 P2-03 scoring 1 of 200 attempted pending runs must NOT select a 201st: err=%v sel=%+v", err, selA)
		}

		// Sub-case B & C: 240 uncertain V1 pending rows with 200 attempts -> 0 enrichments; with 0 attempts -> at most 20 enrichments!
		v1Keys240 := make([]string, 0, 240)
		v1Cutoffs := make(map[string]string, 240)
		v1Rows240 := make([]T3ThreadSummary, 0, 240)
		v1Att200 := make([]AttemptedRunRef, 0, 200)
		for i := range 240 {
			tid := fmt.Sprintf("v1p-%03d", i)
			v1Keys240 = append(v1Keys240, taskKeyFor("proj", tid, "r1"))
			v1Cutoffs[legacyCutoffKey("proj", tid)] = "2026-12-11T10:00:00Z"
			if i < 200 {
				v1Att200 = append(v1Att200, AttemptedRunRef{ProjectID: "proj", RootThreadID: tid, RunID: "r1"})
			}
			v1Rows240 = append(v1Rows240, T3ThreadSummary{ThreadID: tid, ProjectID: "proj", LatestRunID: "r1", Status: "completed", UpdatedAt: "2026-12-11T09:00:00Z"})
		}
		stV1 := LedgerStateV2{EvidencePending: v1Keys240, LegacyCutoffs: v1Cutoffs}
		selV1Full, err := SelectCandidates(loaded, stV1, T3ThreadListInput{ProjectID: "proj", AttemptedRuns: v1Att200, Threads: &v1Rows240}, "proj", "")
		if err != nil || !selV1Full.PendingCycleComplete || selV1Full.SelectedCount != 0 {
			t.Fatalf("R24 P2-03 240 uncertain V1 pending + 200 attempts must mark PendingCycleComplete: err=%v sel=%+v", err, selV1Full)
		}
		for _, sk := range selV1Full.Skipped {
			if sk.NeedsRunTimestampCheck {
				t.Fatalf("R24 P2-03 exhausted pending budget must emit 0 enrichment requests, found %+v", sk)
			}
		}
		selV1Zero, err := SelectCandidates(loaded, stV1, T3ThreadListInput{ProjectID: "proj", Threads: &v1Rows240}, "proj", "")
		if err != nil {
			t.Fatal(err)
		}
		enrichCount := 0
		for _, sk := range selV1Zero.Skipped {
			if sk.NeedsRunTimestampCheck {
				enrichCount++
			}
		}
		if enrichCount != 20 {
			t.Fatalf("R24 P2-03 240 uncertain V1 pending with 0 attempts must cap enrichment requests to batchSize=20, got %d", enrichCount)
		}
	}

	// 8. R24 P2-04: Finding eventIds MUST NOT collide across ["A","B"] vs ["A,B"] while remaining idempotent!
	{
		dir := t.TempDir()
		for idx, cat := range []string{"A", "B", "A,B"} {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("cat-%d", idx), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: cat}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		prURL := "https://example.invalid/org/repo/pull/924"
		evAB, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Categories: []string{"A", "B"}, RefType: "pr", RefURL: prURL, MergedAt: "2026-12-11T10:00:00Z"},
		})
		if err != nil {
			t.Fatalf("R24 P2-04 pr_merged [A,B] failed: %v", err)
		}
		evComma, stComma, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Categories: []string{"A,B"}, RefType: "pr", RefURL: prURL, MergedAt: "2026-12-11T10:00:00Z"},
		})
		if err != nil || evComma.EventID == evAB.EventID || stComma.Findings["A,B"].Status != "monitoring" {
			t.Fatalf("R24 P2-04 pr_merged ['A,B'] collided or failed: err=%v evAB=%s evComma=%s finding=%+v",
				err, evAB.EventID, evComma.EventID, stComma.Findings["A,B"])
		}
		// Verify legacy comma-free EventID stability: ["A","B"] keeps exact deterministicEventID("finding",...,"A,B",...)
		wantLegacyID := deterministicEventID("finding", "pr_merged", "proj", "A,B", prURL, "2026-12-11T10:00:00Z")
		if evAB.EventID != wantLegacyID {
			t.Fatalf("R24 P2-04 comma-free categories changed historical EventID: got=%s want=%s", evAB.EventID, wantLegacyID)
		}
	}
}

func TestRound26FinalRegressions(t *testing.T) {
	repo := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(repo)
	if err != nil {
		t.Fatalf("LoadAndValidateFactory: %v", err)
	}
	selfTaskID := loaded.Automations["self-improvement"].XOpengent.ScheduledTaskID

	// 1. R25 P1-01..P1-04: Secret detection across all 4 CLI boundaries (score-record, select-candidates, validate-result, migrate-v1)
	//    plus safe controls!
	{
		const canary = "FAKEVAL9257"
		var thirtyThreeQuotes strings.Builder
		for i := range 32 {
			fmt.Fprintf(&thirtyThreeQuotes, "> benign quote %d\n\n", i)
		}
		thirtyThreeQuotes.WriteString("> tool\n> --password\n> " + canary + "\n")

		payloads := map[string]string{
			"p101_33rd_quote_block":      thirtyThreeQuotes.String(),
			"p101_nested_blockquote":     "> outer prose\n> > tool\n> > --password\n> > " + canary,
			"p101_ws_blank_line_para":    "note\n   \t \ntool\n--password\n" + canary + "\n   \nend",
			"p101_quote_ws_blank_line":   "> note\n>    \n> tool\n> --password\n> " + canary,
			"p102_md_under_quoted_comma": `__tool "--password"__, ` + canary,
			"p102_md_bold_squoted_comma": "**tool '--password'**, " + canary,
			"p102_spaceless_semi_export": `sh -c "export;PASSWORD=''` + canary + `"`,
			"p102_spaceless_semi_flag":   `sh -c "tool;--password=` + canary + `"`,
			"p102_spliced_key_in_sh":     `sh -c "PASS''WORD=` + canary + `"`,
			"p103_attached_gt_redir":     "tool --password>out.log " + canary,
			"p103_attached_lt_redir":     "tool --password</dev/null " + canary,
			"p103_attached_amp_gt_redir": "tool --password&>out.log " + canary,
			"p104_bearer_quoted_comma":   `Bearer ***"` + canary + `,rest"`,
			"p104_kv_squoted_comma":      `password: redacted'` + canary + `,rest'`,
			"p104_bearer_unclosed_quote": `Authorization: Bearer "` + canary,
			"p104_kv_unclosed_quote":     `password: "` + canary,
			"p104_bearer_unclosed_stars": `Authorization: Bearer "***`,
		}
		for name, payload := range payloads {
			dirSR := t.TempDir()
			if _, _, serr := RecordJudgeScores(loaded, dirSR, JudgeInput{
				ProjectID: "proj", RootThreadID: "th-" + name, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass", Summary: payload}},
			}, "rev", "drv", "mdl"); serr == nil || !strings.Contains(serr.Error(), "payload rejected:") {
				t.Fatalf("R25 %s score-record must reject with credential error: %v", name, serr)
			}
			selRows := []T3ThreadSummary{{ThreadID: "th-" + name, ProjectID: "proj", LatestRunID: "r1", Status: "completed", Title: payload, LastRunCompletedAt: "2026-12-11T10:00:00Z"}}
			selRes, selErr := SelectCandidates(loaded, LedgerStateV2{}, T3ThreadListInput{ProjectID: "proj", Threads: &selRows}, "proj", "")
			if selErr == nil && (len(selRes.Selected) == 0 || strings.Contains(selRes.Selected[0].Title, canary)) {
				t.Fatalf("R25 %s select-candidates leaked canary: %+v", name, selRes)
			}
			vrJSON, _ := json.Marshal(map[string]any{
				"schemaVersion": "0.1", "stage": "measure", "status": "completed",
				"factoryDigest": loaded.Digest, "newTasksScored": 0, "gateTriggered": false, "proposalAllowed": false,
				"summary": payload, "artifacts": []string{}, "metrics": map[string]any{},
			})
			var vrOut bytes.Buffer
			if verr := run([]string{"validate-result", "--repo", repo, "--input", "-"}, bytes.NewReader(vrJSON), &vrOut); verr == nil || !strings.Contains(verr.Error(), "payload rejected:") {
				t.Fatalf("R25 %s validate-result must reject with credential error: %v", name, verr)
			}
			dirMig := t.TempDir()
			v1Line, _ := json.Marshal(map[string]any{
				"threadId": "v1-" + name, "timestamp": "2026-12-11T09:00:00Z",
				"efficiency":  map[string]any{"score": 1.0, "label": "highly_efficient", "category": "pass", "reason": payload},
				"testQuality": map[string]any{"score": 1.0, "label": "well_tested", "category": "pass"},
			})
			_ = os.WriteFile(filepath.Join(dirMig, v1ScoresName), append(v1Line, '\n'), 0o600)
			if _, merr := MigrateV1Ledger(loaded, dirMig, "proj", false); merr == nil || !strings.Contains(merr.Error(), "payload rejected:") {
				t.Fatalf("R25 %s migrate-v1 must reject with credential error: %v", name, merr)
			}
			entries, _ := os.ReadDir(dirMig)
			for _, ent := range entries {
				if strings.Contains(ent.Name(), "backup") {
					t.Fatalf("R25 %s migrate-v1 created backup despite rejection: %s", name, ent.Name())
				}
			}
		}
		// Safe controls (including P1-03 `gh auth login --with-token <"token.txt"` and 40 benign quotes)
		var fortySafeQuotes strings.Builder
		for i := range 40 {
			fmt.Fprintf(&fortySafeQuotes, "> benign status %d\n\n", i)
		}
		for _, safe := range []string{
			fortySafeQuotes.String(),
			`gh auth login --with-token <"token.txt"`,
			`gh auth login --with-token < token.txt`,
			`tool --password <secret>`,
			`{"Authorization": "Bearer ***", "other": "val"}`,
			`{"Authorization": "Bearer '${TOKEN}'"}`,
			`{"a": "Authorization: Bearer "}`,
			`curl -H "Authorization: Bearer ***" -v`,
			`Authorization: Bearer "***"`,
			`password: ""`,
			`sh -c "export PASSWORD='***'; run"`,
		} {
			if err := checkNoSecrets(safe); err != nil {
				t.Fatalf("R25 safe control falsely rejected (%q): %v", safe, err)
			}
		}
	}

	// 2. R25 P1-05: Malformed sibling alias (`id="bad|alias"` or swapped) MUST NOT drop valid alias's project ownership!
	{
		dir := t.TempDir()
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "A", RootThreadID: "one", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "p105_cat"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		st := ComputeLedgerState(loaded, evs, corr, "A", nil)
		scheds := []T3ScheduledTask{{ScheduledTaskID: selfTaskID, ProjectID: "A"}}

		for _, tc := range []struct {
			name   string
			badRow T3ThreadSummary
		}{
			{
				name:   "valid_threadId_bad_id",
				badRow: T3ThreadSummary{ThreadID: "thread:project:B:one", ID: "bad|alias", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T10:00:00Z"},
			},
			{
				name:   "bad_threadId_valid_id",
				badRow: T3ThreadSummary{ThreadID: "bad|alias", ID: "thread:project:B:one", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T10:00:00Z"},
			},
		} {
			rowsSelf := []T3ThreadSummary{
				tc.badRow,
				{ThreadID: "one", LatestRunID: "r1", Status: "completed", ScheduledTaskID: selfTaskID, LastRunCompletedAt: "2026-12-11T10:00:00Z"},
			}
			selSelf, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "A", ScheduledTasks: scheds, Threads: &rowsSelf}, "A", "")
			if err != nil {
				t.Fatalf("R25 P1-05/%s self failed: %v", tc.name, err)
			}
			if len(selSelf.PendingDismissals) != 0 {
				t.Fatalf("R25 P1-05/%s must NOT emit cross-project dismissal for A|one|r1: %+v", tc.name, selSelf.PendingDismissals)
			}
			rowsNormal := []T3ThreadSummary{
				tc.badRow,
				{ThreadID: "one", LatestRunID: "r2", Status: "completed", LastRunCompletedAt: "2026-12-11T10:05:00Z"},
			}
			selNorm, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "A", ScheduledTasks: scheds, Threads: &rowsNormal}, "A", "")
			if err != nil {
				t.Fatalf("R25 P1-05/%s normal failed: %v", tc.name, err)
			}
			if selNorm.SelectedCount != 0 {
				t.Fatalf("R25 P1-05/%s bare sibling row must NOT be selected into A: %+v", tc.name, selNorm.Selected)
			}
		}
	}

	// 3. R25 P1-06: Tampered live task_scored events claiming current Factory Digest MUST be rejected on replay!
	{
		makeBaseDir := func() string {
			d := t.TempDir()
			for i := range 3 {
				if _, _, err := RecordJudgeScores(loaded, d, JudgeInput{
					ProjectID: "A", RootThreadID: fmt.Sprintf("t-%d", i), RunID: "r1", Status: "completed",
					RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
					Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "p106_bug"}},
				}, "rev", "drv", "mdl"); err != nil {
					t.Fatal(err)
				}
			}
			return d
		}
		for _, tc := range []struct {
			name   string
			mutate func(ev *LedgerEvent)
		}{
			{
				name: "strip_judge_attribution",
				mutate: func(ev *LedgerEvent) {
					ev.Factory.JudgeDriver = ""
					ev.Factory.JudgeModel = ""
				},
			},
			{
				name: "forged_rubric_digest_and_contradictory_label",
				mutate: func(ev *LedgerEvent) {
					sc := ev.Scores["efficiency"]
					sc.RubricDigest = "anything"
					sc.Label = "highly_efficient"
					sc.Score = 0.0
					sc.Passed = false
					ev.Scores["efficiency"] = sc
				},
			},
			{
				name: "unknown_scorer_for_current_factory",
				mutate: func(ev *LedgerEvent) {
					sc := ev.Scores["efficiency"]
					delete(ev.Scores, "efficiency")
					ev.Scores["ghost-scorer"] = sc
				},
			},
		} {
			d := makeBaseDir()
			evPath := filepath.Join(d, eventsV2Name)
			raw, _ := os.ReadFile(evPath)
			var out []byte
			for _, ln := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				var ev LedgerEvent
				if err := json.Unmarshal([]byte(ln), &ev); err != nil {
					t.Fatal(err)
				}
				tc.mutate(&ev)
				b, _ := marshalJSONNoEscape(ev)
				out = append(out, append(b, '\n')...)
			}
			_ = os.WriteFile(evPath, out, 0o600)
			evs, corr, rerr := readLedgerEvents(d, loaded)
			if rerr != nil || corr != 3 || len(evs) != 0 {
				t.Fatalf("R25 P1-06/%s expected corrupt=3 evs=0, got corr=%d evs=%d err=%v", tc.name, corr, len(evs), rerr)
			}
			nt := 3
			st := ComputeLedgerState(loaded, evs, corr, "A", &nt)
			if st.Gate.ProposalAllowed {
				t.Fatalf("R25 P1-06/%s must block proposalAllowed on tampered events: %+v", tc.name, st.Gate)
			}
		}
		// Positive control: historical factory digest with retired scorer & valid judge attribution replays cleanly!
		dHist := t.TempDir()
		evTrue := true
		histEv := LedgerEvent{
			SchemaVersion: 2, Event: "task_scored", EventID: "evt-hist-v0-1",
			RecordedAt: "2026-12-10T09:00:00Z", ProjectID: "A", Source: "live",
			Task:             &LedgerTaskRef{RootThreadID: "hist-1", RunID: "r1", Status: "completed", FinishedAt: "2026-12-10T09:00:00Z"},
			Factory:          &LedgerFactoryMeta{Revision: "old", Digest: "sha256:historical-factory-v0", JudgeDriver: "drv", JudgeModel: "mdl"},
			EvidenceComplete: &evTrue,
			Scores: map[string]LedgerScore{
				"legacy-custom-scorer": {Version: 1, RubricDigest: "sha256:old-rubric-v0", Label: "pass_v0", Score: 1.0, PassingScore: 0.5, Passed: true, Applicable: true, Category: "pass"},
			},
		}
		hb, _ := marshalJSONNoEscape(histEv)
		_ = os.WriteFile(filepath.Join(dHist, eventsV2Name), append(hb, '\n'), 0o600)
		if evs, corr, err := readLedgerEvents(dHist, loaded); err != nil || corr != 0 || len(evs) != 1 {
			t.Fatalf("R25 P1-06 historical factory control must replay cleanly: err=%v corr=%d evs=%d", err, corr, len(evs))
		}
	}

	// 4. R25 P1-07: V1 inline `projectId` mismatch aborts migration BEFORE backup or append!
	{
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, v1StateName), []byte(`{"projectId":"A"}`+"\n"), 0o600)
		v1Bad := `{"timestamp":"2026-12-10T09:00:00Z","projectId":"B","threadId":"v0","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}` + "\n" +
			`{"timestamp":"2026-12-10T09:05:00Z","threadId":"v1","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}` + "\n"
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Bad), 0o600)
		if _, merr := MigrateV1Ledger(loaded, dir, "", false); merr == nil {
			t.Fatalf("R25 P1-07 must reject V1 record with conflicting inline projectId")
		}
		entries, _ := os.ReadDir(dir)
		for _, ent := range entries {
			if strings.Contains(ent.Name(), "backup") || ent.Name() == eventsV2Name {
				t.Fatalf("R25 P1-07 must not create backup or events on conflict, found %s", ent.Name())
			}
		}
		// Matching inline projectId succeeds
		dirOK := t.TempDir()
		_ = os.WriteFile(filepath.Join(dirOK, v1StateName), []byte(`{"projectId":"A"}`+"\n"), 0o600)
		v1OK := `{"timestamp":"2026-12-10T09:00:00Z","projectId":"A","threadId":"v0","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}` + "\n"
		_ = os.WriteFile(filepath.Join(dirOK, v1ScoresName), []byte(v1OK), 0o600)
		if res, merr := MigrateV1Ledger(loaded, dirOK, "", false); merr != nil || res.AppendedEvents != 1 {
			t.Fatalf("R25 P1-07 matching inline projectId failed: err=%v res=%+v", merr, res)
		}
	}

	// 5. R25 P2-01: Unified cycle budget across fresh uncertain V1 rows AND completed pending V1 checks!
	{
		dir := t.TempDir()
		var v1Buf strings.Builder
		for i := range 25 {
			fmt.Fprintf(&v1Buf, `{"timestamp":"2026-12-10T09:00:00Z","threadId":"fv1-%02d","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}`+"\n", i)
		}
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Buf.String()), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
			t.Fatal(err)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		rows := make([]T3ThreadSummary, 0, 25)
		for i := range 25 {
			rows = append(rows, T3ThreadSummary{
				ThreadID: fmt.Sprintf("fv1-%02d", i), ProjectID: "proj", LatestRunID: "r2", Status: "completed",
				UpdatedAt: "2026-12-10T08:00:00Z", // unconfirmed pre-cutoff
			})
		}
		for _, tc := range []struct {
			scored int
			want   int
		}{{0, 20}, {19, 1}, {20, 0}} {
			sel, serr := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", AlreadyScoredInCycle: tc.scored, Threads: &rows}, "proj", "")
			if serr != nil {
				t.Fatalf("R25 P2-01 fresh V1 scored=%d err=%v", tc.scored, serr)
			}
			got := 0
			for _, sk := range sel.Skipped {
				if sk.NeedsRunTimestampCheck {
					got++
				}
			}
			if got != tc.want {
				t.Fatalf("R25 P2-01 fresh V1 scored=%d expected %d timestamp checks, got %d", tc.scored, tc.want, got)
			}
		}

		// Scenario 2: 199 attemptedRuns + 2 pending uncertain V1 runs (v0, v1) -> enriching v0 pre-cutoff caps v1 to 0!
		dir2 := t.TempDir()
		v1Two := `{"timestamp":"2026-12-10T09:00:00Z","threadId":"pv0","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}` + "\n" +
			`{"timestamp":"2026-12-10T09:00:00Z","threadId":"pv1","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}` + "\n"
		_ = os.WriteFile(filepath.Join(dir2, v1ScoresName), []byte(v1Two), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir2, "proj", false); err != nil {
			t.Fatal(err)
		}
		evFalse := false
		for _, tid := range []string{"pv0", "pv1"} {
			if _, _, err := RecordJudgeScores(loaded, dir2, JudgeInput{
				ProjectID: "proj", RootThreadID: tid, RunID: "r2", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", EvidenceComplete: &evFalse,
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		evs2, corr2, _ := readLedgerEvents(dir2, loaded)
		st2 := ComputeLedgerState(loaded, evs2, corr2, "proj", nil)
		attempts199 := make([]AttemptedRunRef, 0, 199)
		for i := range 199 {
			attempts199 = append(attempts199, AttemptedRunRef{ProjectID: "proj", RootThreadID: fmt.Sprintf("prev-%03d", i), RunID: "r1"})
		}
		pRows1 := []T3ThreadSummary{
			{ThreadID: "pv0", ProjectID: "proj", LatestRunID: "r2", Status: "completed", UpdatedAt: "2026-12-10T08:00:00Z"},
			{ThreadID: "pv1", ProjectID: "proj", LatestRunID: "r2", Status: "completed", UpdatedAt: "2026-12-10T08:00:00Z"},
		}
		sel1, err := SelectCandidates(loaded, st2, T3ThreadListInput{ProjectID: "proj", AttemptedRuns: attempts199, Threads: &pRows1}, "proj", "")
		if err != nil {
			t.Fatal(err)
		}
		c1 := 0
		for _, sk := range sel1.Skipped {
			if sk.NeedsRunTimestampCheck {
				c1++
			}
		}
		if c1 != 1 {
			t.Fatalf("R25 P2-01 pass 1 with 199 attempts must request exactly 1 check, got %d", c1)
		}
		// Pass 2a: enrich pv0 with confirmed pre-cutoff timestamp (even BEFORE adding pv0 to attemptedRuns!)
		pRows2 := []T3ThreadSummary{
			{ThreadID: "pv0", ProjectID: "proj", LatestRunID: "r2", Status: "completed", LastRunCompletedAt: "2026-12-10T08:00:00Z"},
			{ThreadID: "pv1", ProjectID: "proj", LatestRunID: "r2", Status: "completed", UpdatedAt: "2026-12-10T08:00:00Z"},
		}
		sel2a, err := SelectCandidates(loaded, st2, T3ThreadListInput{ProjectID: "proj", AttemptedRuns: attempts199, Threads: &pRows2}, "proj", "")
		if err != nil {
			t.Fatal(err)
		}
		c2a := 0
		for _, sk := range sel2a.Skipped {
			if sk.NeedsRunTimestampCheck {
				c2a++
			}
		}
		if len(sel2a.PendingDismissals) != 1 || c2a != 0 || !sel2a.PendingCycleComplete {
			t.Fatalf("R25 P2-01 pass 2a must emit pv0 dismissal and 0 checks for pv1 (PendingCycleComplete=true): dismissals=%d checks=%d complete=%v",
				len(sel2a.PendingDismissals), c2a, sel2a.PendingCycleComplete)
		}
	}

	// 6. R25 P2-02: Multi-category PR transition with partial taskKeys MUST be rejected atomically!
	{
		dir := t.TempDir()
		for _, tc := range []struct{ id, cat string }{{"tA", "catA"}, {"tB", "catB"}} {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: tc.id, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: tc.cat}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		prURL := "https://example.invalid/org/repo/pull/925"
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_opened", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Categories: []string{"catA", "catB"}, TaskKeys: []string{"proj|tA|r1"}, RefType: "pr", RefURL: prURL},
		}); err == nil {
			t.Fatalf("R25 P2-02 must reject multi-category pr_opened whose taskKeys omit catB")
		}
		// Full coverage succeeds atomically and closes cleanly with the same category set
		if _, stOpen, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_opened", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Categories: []string{"catA", "catB"}, TaskKeys: []string{"proj|tA|r1", "proj|tB|r1"}, RefType: "pr", RefURL: prURL},
		}); err != nil || stOpen.Findings["catA"].Status != "pr_open" || stOpen.Findings["catB"].Status != "pr_open" {
			t.Fatalf("R25 P2-02 atomic pr_opened failed: err=%v catA=%+v catB=%+v", err, stOpen.Findings["catA"], stOpen.Findings["catB"])
		}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_closed", RecordedAt: "2026-12-11T10:05:00Z",
			Finding: LedgerFinding{Categories: []string{"catA", "catB"}, RefType: "pr", RefURL: prURL},
		}); err != nil {
			t.Fatalf("R25 P2-02 pr_closed for [catA,catB] failed: %v", err)
		}
	}

	// 7. R25 P2-03: Out-of-order merge backfill MUST align activeRefUrl, latestMergedAt, and verification target by authentic mergedAt!
	{
		pr1 := "https://example.invalid/org/repo/pull/101"
		pr2 := "https://example.invalid/org/repo/pull/102"
		for _, reverseOrder := range []bool{false, true} {
			dir := t.TempDir()
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: "f0", RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "ooo_cat"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
			merges := []struct{ url, mt, rt string }{
				{pr1, "2026-12-11T11:00:00Z", "2026-12-11T11:01:00Z"},
				{pr2, "2026-12-11T10:00:00Z", "2026-12-11T11:02:00Z"},
			}
			if reverseOrder {
				merges[0], merges[1] = merges[1], merges[0]
			}
			var st *LedgerStateV2
			for _, m := range merges {
				var err error
				_, st, err = RecordFindingTransition(loaded, dir, FindingInput{
					ProjectID: "proj", Event: "pr_merged", RecordedAt: m.rt,
					Finding: LedgerFinding{Categories: []string{"ooo_cat"}, RefType: "pr", RefURL: m.url, MergedAt: m.mt},
				})
				if err != nil {
					t.Fatalf("R25 P2-03 reverse=%v merge %s failed: %v", reverseOrder, m.url, err)
				}
			}
			if st.Findings["ooo_cat"].ActiveRefURL != pr1 || st.Findings["ooo_cat"].LatestMergedAt != "2026-12-11T11:00:00Z" {
				t.Fatalf("R25 P2-03 reverse=%v activeRef/latestMergedAt mismatch: %+v", reverseOrder, st.Findings["ooo_cat"])
			}
			for i := range 20 {
				if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
					ProjectID: "proj", RootThreadID: fmt.Sprintf("obs-%02d", i), RunID: "r1", Status: "completed",
					RecordedAt: "2026-12-11T12:00:00Z", TaskFinishedAt: "2026-12-11T12:00:00Z",
					Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
				}, "rev", "drv", "mdl"); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
				ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T12:30:00Z",
				Finding: LedgerFinding{Categories: []string{"ooo_cat"}, RefType: "pr", RefURL: pr2},
			}); err == nil {
				t.Fatalf("R25 P2-03 reverse=%v verifying older backfilled PR #2 must fail", reverseOrder)
			}
			if _, stVer, err := RecordFindingTransition(loaded, dir, FindingInput{
				ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T12:30:00Z",
				Finding: LedgerFinding{Categories: []string{"ooo_cat"}, RefType: "pr", RefURL: pr1},
			}); err != nil || stVer.Findings["ooo_cat"].Status != "verified" {
				t.Fatalf("R25 P2-03 reverse=%v verifying latest PR #1 failed: err=%v finding=%+v", reverseOrder, err, stVer.Findings["ooo_cat"])
			}
		}
	}

	// 8. R25 P2-04: Same-second repeated lifecycle transitions (`pr_opened -> pr_closed -> pr_opened`) must append distinct events!
	{
		dir := t.TempDir()
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "ss-1", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "ss_cat"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		sameTS := "2026-12-11T10:00:00Z"
		prURL := "https://example.invalid/org/repo/pull/204"
		ev1, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_opened", RecordedAt: sameTS,
			Finding: LedgerFinding{Categories: []string{"ss_cat"}, RefType: "pr", RefURL: prURL},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_closed", RecordedAt: sameTS,
			Finding: LedgerFinding{Categories: []string{"ss_cat"}, RefType: "pr", RefURL: prURL},
		}); err != nil {
			t.Fatal(err)
		}
		ev3, st3, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_opened", RecordedAt: sameTS,
			Finding: LedgerFinding{Categories: []string{"ss_cat"}, RefType: "pr", RefURL: prURL},
		})
		evsAfter, corrAfter, _ := readLedgerEvents(dir, loaded)
		if err != nil || ev3.EventID == ev1.EventID || st3.Findings["ss_cat"].Status != "pr_open" || corrAfter != 0 || len(evsAfter) != 4 {
			t.Fatalf("R25 P2-04 same-second reopen failed: err=%v ev1=%s ev3=%s status=%s events=%d corr=%d",
				err, ev1.EventID, ev3.EventID, st3.Findings["ss_cat"].Status, len(evsAfter), corrAfter)
		}
	}

	// 9. R25 P2-05: Enforce configured `selfImprovement.statuses` on live `score-record` AND replay; reserve `legacy` for V1!
	{
		dir := t.TempDir()
		for _, badStatus := range []string{"cancelled", "rolled_back", "legacy"} {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: "st-" + badStatus, RunID: "r1", Status: badStatus,
				RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "bad_st"}},
			}, "rev", "drv", "mdl"); err == nil {
				t.Fatalf("R25 P2-05 score-record must reject status %q", badStatus)
			}
			// Replay check on raw tampered line
			dirReplay := t.TempDir()
			evTrue := true
			badEv := LedgerEvent{
				SchemaVersion: 2, Event: "task_scored", EventID: "evt-bad-st-" + badStatus,
				RecordedAt: "2026-12-11T09:00:00Z", ProjectID: "proj", Source: "live",
				Task:             &LedgerTaskRef{RootThreadID: "st-" + badStatus, RunID: "r1", Status: badStatus, FinishedAt: "2026-12-11T09:00:00Z"},
				Factory:          &LedgerFactoryMeta{Revision: "rev", Digest: loaded.Digest, JudgeDriver: "drv", JudgeModel: "mdl"},
				EvidenceComplete: &evTrue,
				Scores: map[string]LedgerScore{
					"efficiency": {Version: 1, RubricDigest: loaded.Scorers["efficiency"].RubricDigest, Label: "mostly_inefficient", Score: 0.4, PassingScore: 0.5, Passed: false, Applicable: true, Category: "bad_st"},
				},
			}
			b, _ := marshalJSONNoEscape(badEv)
			_ = os.WriteFile(filepath.Join(dirReplay, eventsV2Name), append(b, '\n'), 0o600)
			if evs, corr, err := readLedgerEvents(dirReplay, loaded); err != nil || corr != 1 || len(evs) != 0 {
				t.Fatalf("R25 P2-05 replay must count status=%q as corrupt: err=%v corr=%d evs=%d", badStatus, err, corr, len(evs))
			}
		}
	}

	// 10. R25 P2-06: Reject hard-linked V1 backup AND hard-linked events-v2.jsonl without mutating original/external file!
	{
		dirV1 := t.TempDir()
		rawV1 := []byte(`{"timestamp":"2026-12-10T09:00:00Z","threadId":"hl-1","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}` + "\n")
		v1Path := filepath.Join(dirV1, v1ScoresName)
		_ = os.WriteFile(v1Path, rawV1, 0o640) //nolint:gosec // test fixture verifies hard-link guard preserves 0640 source permissions
		_ = os.Chmod(v1Path, 0o640)            //nolint:gosec // test fixture verifies hard-link guard preserves 0640 source permissions
		sum := sha256.Sum256(rawV1)
		bakPath := filepath.Join(dirV1, fmt.Sprintf("opengent-scores.v1.backup-%s.jsonl", hex.EncodeToString(sum[:4])))
		if err := os.Link(v1Path, bakPath); err != nil {
			t.Fatalf("os.Link v1 backup failed: %v", err)
		}
		if _, err := MigrateV1Ledger(loaded, dirV1, "proj", true); err == nil {
			t.Fatalf("R25 P2-06 dry-run must reject hard-linked V1 backup")
		}
		if _, err := MigrateV1Ledger(loaded, dirV1, "proj", false); err == nil {
			t.Fatalf("R25 P2-06 migration must reject hard-linked V1 backup")
		}
		if st, err := os.Stat(v1Path); err != nil || st.Mode().Perm() != 0o640 {
			t.Fatalf("R25 P2-06 original V1 file permissions must remain 0640, got %v (err=%v)", st.Mode().Perm(), err)
		}

		// Hard-linked events-v2.jsonl to file outside ledgerDir
		outerDir := t.TempDir()
		extPath := filepath.Join(outerDir, "external.txt")
		_ = os.WriteFile(extPath, nil, 0o644) //nolint:gosec // test fixture verifies hard-link guard preserves 0644 external permissions
		_ = os.Chmod(extPath, 0o644)          //nolint:gosec // test fixture verifies hard-link guard preserves 0644 external permissions
		ledgerDir := filepath.Join(outerDir, "ledger")
		_ = os.MkdirAll(ledgerDir, 0o700)
		if err := os.Link(extPath, filepath.Join(ledgerDir, eventsV2Name)); err != nil {
			t.Fatalf("os.Link events-v2 failed: %v", err)
		}
		if _, _, err := RecordJudgeScores(loaded, ledgerDir, JudgeInput{
			ProjectID: "proj", RootThreadID: "hl-2", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err == nil {
			t.Fatalf("R25 P2-06 score-record must reject hard-linked events-v2.jsonl")
		}
		extData, _ := os.ReadFile(extPath)
		extSt, _ := os.Stat(extPath)
		if len(extData) != 0 || extSt.Mode().Perm() != 0o644 {
			t.Fatalf("R25 P2-06 external hard-linked file must remain untouched (len=%d mode=%04o)", len(extData), extSt.Mode().Perm())
		}
	}

	// 11. R25 P2-07: V1 `resolved=true` with valid issue URL migrates cleanly to informational `finding_observed`!
	{
		dir := t.TempDir()
		issueURL := "https://github.com/opengent7/opengent/issues/123"
		v1Issue := `{"timestamp":"2026-12-10T09:00:00Z","threadId":"iss-1","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"issue_cat"},"testQuality":{"label":"well_tested","score":1,"category":"pass"},"resolved":true,"prUrl":"` + issueURL + `"}` + "\n"
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Issue), 0o600)
		res, err := MigrateV1Ledger(loaded, dir, "proj", false)
		if err != nil {
			t.Fatalf("R25 P2-07 V1 issue migration failed: %v", err)
		}
		if res.AppendedEvents != 2 {
			t.Fatalf("R25 P2-07 expected 2 events (task_scored + finding_observed), got %d", res.AppendedEvents)
		}
		fs := res.State.Findings["issue_cat"]
		if fs.Status != "observed" || fs.ActiveRefType != "issue" || fs.ActiveRefURL != issueURL || fs.UnresolvedCount != 1 {
			t.Fatalf("R25 P2-07 migrated issue finding must remain informational observed (unresolved=1), got %+v", fs)
		}
	}

	// 12. R25 P3-01 & P3-02: Multi-project `scoredThreads` scoping AND explicit `nextPendingOffset: 0` JSON serialization!
	{
		dir := t.TempDir()
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "A", RootThreadID: "one", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "B", RootThreadID: "one", RunID: "r3", Status: "completed",
			RecordedAt: "2026-12-11T09:01:00Z", TaskFinishedAt: "2026-12-11T09:01:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		stAll := ComputeLedgerState(loaded, evs, corr, "", nil)
		if stAll.ScoredThreads["A|one"] != "r1" || stAll.ScoredThreads["B|one"] != "r3" {
			t.Fatalf("R25 P3-01 multi-project scoredThreads must scope keys by projectId, got %+v", stAll.ScoredThreads)
		}
		stA := ComputeLedgerState(loaded, evs, corr, "A", nil)
		if stA.ScoredThreads["one"] != "r1" {
			t.Fatalf("R25 P3-01 single-project scoredThreads must keep compatible bare key, got %+v", stA.ScoredThreads)
		}

		// P3-02: Wrap-around to 0 explicitly serialized as `"nextPendingOffset":0`!
		dirWrap := t.TempDir()
		evFalse := false
		for i := range 2 {
			if _, _, err := RecordJudgeScores(loaded, dirWrap, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("w-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:00:00Z", EvidenceComplete: &evFalse,
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		wEvs, wCorr, _ := readLedgerEvents(dirWrap, loaded)
		wSt := ComputeLedgerState(loaded, wEvs, wCorr, "proj", nil)
		wRows := []T3ThreadSummary{
			{ThreadID: "w-0", ProjectID: "proj", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T09:00:00Z"},
			{ThreadID: "w-1", ProjectID: "proj", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T09:00:00Z"},
		}
		selWrap, err := SelectCandidates(loaded, wSt, T3ThreadListInput{ProjectID: "proj", AlreadyScoredInCycle: 19, PendingOffset: 1, Threads: &wRows}, "proj", "")
		if err != nil {
			t.Fatal(err)
		}
		rawJSON, _ := marshalJSONNoEscape(selWrap)
		if selWrap.NextPendingOffset != 0 || !strings.Contains(string(rawJSON), `"nextPendingOffset":0`) {
			t.Fatalf("R25 P3-02 nextPendingOffset=0 must be serialized explicitly in JSON: %s", string(rawJSON))
		}
	}
}

func copyFactorySpec(t *testing.T) string {
	t.Helper()
	repo := repoRootForTest(t)
	dstRepo := t.TempDir()
	srcFactory := filepath.Join(repo, ".factory")
	dstFactory := filepath.Join(dstRepo, ".factory")
	if err := filepath.WalkDir(srcFactory, func(path string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, err := filepath.Rel(srcFactory, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstFactory, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		raw, rerr := os.ReadFile(path) //nolint:gosec // test helper copies local .factory fixtures
		if rerr != nil {
			return rerr
		}
		return os.WriteFile(target, raw, 0o600)
	}); err != nil {
		t.Fatalf("copy .factory spec: %v", err)
	}
	// Copy CODEOWNERS + .agents/skills/opengent-ops + docs referenced by factory.yaml if validated.
	for _, relFile := range []string{
		".github/CODEOWNERS",
		".agents/skills/opengent-ops/SKILL.md",
		"docs/runtime/dev-local-dev.md",
		"docs/runtime/dev-t3code-sync.md",
		"docs/runtime/dev-release.md",
		"docs/runtime/dev-desktop-release.md",
	} {
		src := filepath.Join(repo, relFile)
		if raw, rerr := os.ReadFile(src); rerr == nil { //nolint:gosec // test fixture copy
			dst := filepath.Join(dstRepo, relFile)
			_ = os.MkdirAll(filepath.Dir(dst), 0o750)
			_ = os.WriteFile(dst, raw, 0o600)
		}
	}
	return dstRepo
}

func TestRound27FinalRegressions(t *testing.T) {
	repo := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(repo)
	if err != nil {
		t.Fatalf("LoadAndValidateFactory: %v", err)
	}

	// 1. R26 P1-01: Narrowing selfImprovement.statuses MUST NOT corrupt historical events or lock the shared ledger!
	{
		dir := t.TempDir()
		// Write 3 legitimate `interrupted` events: task_scored, evidence_pending, evidence_dismissed
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "projA", RootThreadID: "int-scored", RunID: "r1", Status: "interrupted",
			RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evFalse := false
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "projA", RootThreadID: "int-pending", RunID: "r1", Status: "interrupted",
			RecordedAt: "2026-12-11T09:01:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "projA", RootThreadID: "int-dismiss", RunID: "r1", Status: "interrupted",
			RecordedAt: "2026-12-11T09:02:00Z", EvidenceComplete: &evFalse, DismissReason: "excluded_self_improvement",
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}

		narrowRepo := copyFactorySpec(t)
		fyPath := filepath.Join(narrowRepo, ".factory", "factory.yaml")
		fyRaw, err := os.ReadFile(fyPath) //nolint:gosec // temp repo fixture
		if err != nil {
			t.Fatal(err)
		}
		fyNarrow := strings.Replace(string(fyRaw), "      - interrupted\n", "", 1)
		if fyNarrow == string(fyRaw) {
			t.Fatalf("failed to remove interrupted from factory.yaml fixture")
		}
		_ = os.WriteFile(fyPath, []byte(fyNarrow), 0o600)
		loadedNarrow, err := LoadAndValidateFactory(narrowRepo)
		if err != nil {
			t.Fatalf("R26 P1-01 narrowed factory spec must validate cleanly: %v", err)
		}
		if loadedNarrow.Digest == loaded.Digest {
			t.Fatalf("R26 P1-01 narrowed factory must produce distinct digest")
		}
		evs, corr, err := readLedgerEvents(dir, loadedNarrow)
		if err != nil || corr != 0 || len(evs) != 3 {
			t.Fatalf("R26 P1-01 historical interrupted events must replay cleanly after narrowing statuses: err=%v corr=%d evs=%d", err, corr, len(evs))
		}
		// New completed write for unrelated project B MUST succeed!
		if _, _, err := RecordJudgeScores(loadedNarrow, dir, JudgeInput{
			ProjectID: "projB", RootThreadID: "ok-1", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatalf("R26 P1-01 new completed write must succeed after narrowing statuses: %v", err)
		}
		// New interrupted write under narrowed spec MUST still be rejected!
		if _, _, err := RecordJudgeScores(loadedNarrow, dir, JudgeInput{
			ProjectID: "projB", RootThreadID: "bad-int", RunID: "r1", Status: "interrupted",
			RecordedAt: "2026-12-11T10:01:00Z", TaskFinishedAt: "2026-12-11T10:01:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err == nil {
			t.Fatalf("R26 P1-01 new interrupted write under narrowed spec must be rejected")
		}
		// Tampered event claiming CURRENT narrowed digest with `interrupted` MUST be rejected on replay!
		dirTamper := t.TempDir()
		evTrue := true
		tamperEv := LedgerEvent{
			SchemaVersion: 2, Event: "task_scored", EventID: "evt-r26-p101-tamper",
			RecordedAt: "2026-12-11T10:02:00Z", ProjectID: "projB", Source: "live",
			Task:             &LedgerTaskRef{RootThreadID: "t1", RunID: "r1", Status: "interrupted", FinishedAt: "2026-12-11T10:02:00Z"},
			Factory:          &LedgerFactoryMeta{Revision: "rev", Digest: loadedNarrow.Digest, JudgeDriver: "drv", JudgeModel: "mdl"},
			EvidenceComplete: &evTrue,
			Scores: map[string]LedgerScore{
				"efficiency": {Version: 1, RubricDigest: loadedNarrow.Scorers["efficiency"].RubricDigest, Label: "highly_efficient", Score: 1.0, PassingScore: 0.5, Passed: true, Applicable: true, Category: "pass"},
			},
		}
		tb, _ := marshalJSONNoEscape(tamperEv)
		_ = os.WriteFile(filepath.Join(dirTamper, eventsV2Name), append(tb, '\n'), 0o600)
		if _, corrT, errT := readLedgerEvents(dirTamper, loadedNarrow); errT != nil || corrT != 1 {
			t.Fatalf("R26 P1-01 tampered current-digest interrupted event must fail replay: err=%v corr=%d", errT, corrT)
		}
	}

	// 2. R26 P2-01: Selected uncertain V1 fallback timestamps (`updatedAt > cutoff`) MUST honor 200-attempt cap
	//    while preserving selection of confirmed fresh work!
	{
		dir := t.TempDir()
		var v1Buf strings.Builder
		for i := range 4 {
			fmt.Fprintf(&v1Buf, `{"timestamp":"2026-12-10T09:00:00Z","threadId":"v1f-%d","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}`+"\n", i)
		}
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Buf.String()), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
			t.Fatal(err)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		rows := []T3ThreadSummary{
			{ThreadID: "v1f-0", ProjectID: "proj", LatestRunID: "r2", Status: "completed", FirstMessageID: "ordinary", UpdatedAt: "2026-12-10T10:00:00Z"},
			{ThreadID: "v1f-1", ProjectID: "proj", LatestRunID: "r2", Status: "completed", FirstMessageID: "ordinary", UpdatedAt: "2026-12-10T10:00:00Z"},
			{ThreadID: "v1f-2", ProjectID: "proj", LatestRunID: "r2", Status: "completed", FirstMessageID: "ordinary", UpdatedAt: "2026-12-10T10:00:00Z"},
			{ThreadID: "v1f-3", ProjectID: "proj", LatestRunID: "r2", Status: "completed", FirstMessageID: "ordinary", UpdatedAt: "2026-12-10T10:00:00Z"},
			{ThreadID: "fresh-ok", ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-10T10:00:00Z"},
		}
		for _, tc := range []struct {
			existingAttempts int
			wantV1Checks     int
		}{{199, 1}, {200, 0}} {
			atts := make([]AttemptedRunRef, 0, tc.existingAttempts)
			for i := range tc.existingAttempts {
				atts = append(atts, AttemptedRunRef{ProjectID: "proj", RootThreadID: fmt.Sprintf("a-%03d", i), RunID: "r1"})
			}
			sel, serr := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", AttemptedRuns: atts, Threads: &rows}, "proj", "")
			if serr != nil {
				t.Fatalf("R26 P2-01 attempts=%d err=%v", tc.existingAttempts, serr)
			}
			v1Checks := 0
			hasFreshOK := false
			for _, s := range sel.Selected {
				if s.RootThreadID == "fresh-ok" {
					hasFreshOK = true
				}
				if s.NeedsRunTimestampCheck {
					v1Checks++
				}
			}
			for _, sk := range sel.Skipped {
				if sk.NeedsRunTimestampCheck {
					v1Checks++
				}
			}
			if v1Checks != tc.wantV1Checks || !hasFreshOK {
				t.Fatalf("R26 P2-01 attempts=%d expected v1Checks=%d and fresh-ok selected, got v1Checks=%d hasFreshOK=%v sel=%+v",
					tc.existingAttempts, tc.wantV1Checks, v1Checks, hasFreshOK, sel)
			}
		}
	}

	// 3. R26 P2-02: Fresh V1 enrichment MUST NOT starve ready pending work AND >200 fresh V1 rows must make cross-cycle progress!
	{
		dir := t.TempDir()
		var v1Buf strings.Builder
		for i := range 201 {
			fmt.Fprintf(&v1Buf, `{"timestamp":"2026-12-10T09:00:00Z","threadId":"fv-%03d","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}`+"\n", i)
		}
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Buf.String()), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
			t.Fatal(err)
		}
		evFalse := false
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "ready-pend", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)

		// Fixture A: 200 fresh uncertain V1 rows + 1 ready pending run -> ready-pend MUST be selected immediately!
		rowsA := make([]T3ThreadSummary, 0, 201)
		for i := range 200 {
			rowsA = append(rowsA, T3ThreadSummary{ThreadID: fmt.Sprintf("fv-%03d", i), ProjectID: "proj", LatestRunID: "r2", Status: "completed", UpdatedAt: "2026-12-10T08:00:00Z"})
		}
		rowsA = append(rowsA, T3ThreadSummary{ThreadID: "ready-pend", ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T10:00:00Z"})
		selA, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", Threads: &rowsA}, "proj", "")
		if err != nil || selA.SelectedCount != 1 || selA.Selected[0].RootThreadID != "ready-pend" {
			t.Fatalf("R26 P2-02 ready pending run must NOT be starved by 200 fresh V1 rows: err=%v sel=%+v", err, selA)
		}
		// Confirm pre-cutoff on fv-000 -> emits ConfirmedV1Cutoffs hint -> persisting it permanently skips fv-000!
		rowsConfirm := []T3ThreadSummary{
			{ThreadID: "fv-000", ProjectID: "proj", LatestRunID: "r2", Status: "completed", LastRunCompletedAt: "2026-12-10T08:00:00Z"},
		}
		selConf, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", Threads: &rowsConfirm}, "proj", "")
		if err != nil || len(selConf.ConfirmedV1Cutoffs) != 1 || selConf.ConfirmedV1Cutoffs[0].RootThreadID != "fv-000" {
			t.Fatalf("R26 P2-02 confirmed fresh pre-cutoff V1 row must emit ConfirmedV1Cutoffs hint: err=%v sel=%+v", err, selConf)
		}
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "fv-000", RunID: "r2", Status: "completed",
			RecordedAt: "2026-12-11T10:05:00Z", TaskFinishedAt: "2026-12-10T08:00:00Z",
			EvidenceComplete: &evFalse, DismissReason: "covered_by_v1_legacy_cutoff",
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatalf("R26 P2-02 persisting ConfirmedV1Cutoffs dismissal failed: %v", err)
		}

		// Fixture B: 201 fresh uncertain V1 rows (without dismissing) -> Cycle 1 advances offset to 200; Cycle 2 reaches row #201!
		rows201 := make([]T3ThreadSummary, 0, 201)
		for i := range 201 {
			rows201 = append(rows201, T3ThreadSummary{ThreadID: fmt.Sprintf("fv-%03d", i), ProjectID: "proj", LatestRunID: "r3", Status: "completed", UpdatedAt: "2026-12-10T08:00:00Z"})
		}
		evsB, corrB, _ := readLedgerEvents(dir, loaded)
		stB := ComputeLedgerState(loaded, evsB, corrB, "proj", nil)
		var atts []AttemptedRunRef
		offset := 0
		seen201 := map[string]bool{}
		for range 11 {
			sel, serr := SelectCandidates(loaded, stB, T3ThreadListInput{ProjectID: "proj", PendingOffset: offset, AttemptedRuns: atts, Threads: &rows201}, "proj", "")
			if serr != nil {
				t.Fatal(serr)
			}
			for _, sk := range sel.Skipped {
				if sk.NeedsRunTimestampCheck {
					seen201[sk.RootThreadID] = true
					atts = append(atts, AttemptedRunRef{ProjectID: "proj", RootThreadID: sk.RootThreadID, RunID: sk.RunID})
				}
			}
			offset = sel.NextPendingOffset
			if sel.PendingCycleComplete {
				break
			}
		}
		if len(seen201) != 200 || offset != 200 {
			t.Fatalf("R26 P2-02 cycle 1 must check 200 rows and advance nextPendingOffset=200, got seen=%d offset=%d", len(seen201), offset)
		}
		// Cycle 2 resumes at offset=200 with empty cycle attempts -> MUST immediately check row #201 (`fv-200`)!
		selC2, err := SelectCandidates(loaded, stB, T3ThreadListInput{ProjectID: "proj", PendingOffset: offset, Threads: &rows201}, "proj", "")
		if err != nil {
			t.Fatal(err)
		}
		reached200 := false
		for _, sk := range selC2.Skipped {
			if sk.RootThreadID == "fv-200" && sk.NeedsRunTimestampCheck {
				reached200 = true
			}
		}
		if !reached200 {
			t.Fatalf("R26 P2-02 cycle 2 resuming at offset=200 must reach 201st row fv-200")
		}
	}

	// 4. R26 P2-03: Historical multi-category PR event covering only one of two declared categories MUST NOT replay partially!
	{
		dir := t.TempDir()
		for _, tc := range []struct{ id, cat string }{{"tA", "alpha"}, {"tB", "beta"}} {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: tc.id, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: tc.cat}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		halfEv := LedgerEvent{
			SchemaVersion: 2, Event: "pr_opened", EventID: "evt-r26-p203-half",
			RecordedAt: "2026-12-11T10:00:00Z", ProjectID: "proj", Source: "live",
			Finding: &LedgerFinding{
				Categories: []string{"alpha", "beta"},
				TaskKeys:   []string{"proj|tA|r1"},
				RefType:    "pr",
				RefURL:     "https://example.invalid/org/repo/pull/203",
			},
		}
		hb, _ := marshalJSONNoEscape(halfEv)
		evPath := filepath.Join(dir, eventsV2Name)
		orig, _ := os.ReadFile(evPath) //nolint:gosec // temp ledger fixture
		_ = os.WriteFile(evPath, append(orig, append(hb, '\n')...), 0o600)
		evs, corr, err := readLedgerEvents(dir, loaded)
		if err != nil || corr != 1 {
			t.Fatalf("R26 P2-03 half-covered historical pr_opened must be flagged corrupt on replay: err=%v corr=%d", err, corr)
		}
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		if st.Findings["alpha"].Status != "observed" || st.Findings["beta"].Status != "observed" {
			t.Fatalf("R26 P2-03 replay must leave both alpha and beta in observed (zero partial apply): alpha=%+v beta=%+v", st.Findings["alpha"], st.Findings["beta"])
		}
	}

	// 5. R26 P2-04: Order-independent mixed PR merge/close AND preserving verification on older merge backfill!
	{
		pr1 := "https://example.invalid/org/repo/pull/241"
		pr2 := "https://example.invalid/org/repo/pull/242"
		for _, mergeFirst := range []bool{true, false} {
			dir := t.TempDir()
			v1Dual := `{"timestamp":"2026-12-10T09:00:00Z","threadId":"d1","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"mix_cat"},"testQuality":{"label":"well_tested","score":1,"category":"pass"},"resolved":true,"prUrl":"` + pr1 + `"}` + "\n" +
				`{"timestamp":"2026-12-10T09:05:00Z","threadId":"d2","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"mix_cat"},"testQuality":{"label":"well_tested","score":1,"category":"pass"},"resolved":true,"prUrl":"` + pr2 + `"}` + "\n"
			_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Dual), 0o600)
			if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
				t.Fatal(err)
			}
			doMerge := func() (*LedgerStateV2, error) {
				_, st, err := RecordFindingTransition(loaded, dir, FindingInput{
					ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T11:00:00Z",
					Finding: LedgerFinding{Categories: []string{"mix_cat"}, RefType: "pr", RefURL: pr1, MergedAt: "2026-12-11T11:00:00Z"},
				})
				return st, err
			}
			doClose := func() (*LedgerStateV2, error) {
				_, st, err := RecordFindingTransition(loaded, dir, FindingInput{
					ProjectID: "proj", Event: "pr_closed", RecordedAt: "2026-12-11T12:00:00Z",
					Finding: LedgerFinding{Categories: []string{"mix_cat"}, RefType: "pr", RefURL: pr2},
				})
				return st, err
			}
			var st *LedgerStateV2
			var err error
			if mergeFirst {
				if _, err = doMerge(); err != nil {
					t.Fatal(err)
				}
				st, err = doClose()
			} else {
				if _, err = doClose(); err != nil {
					t.Fatal(err)
				}
				st, err = doMerge()
			}
			if err != nil || st.Findings["mix_cat"].Status != "monitoring" || st.Findings["mix_cat"].ActiveRefURL != pr1 {
				t.Fatalf("R26 P2-04A mergeFirst=%v expected status=monitoring activeRef=%s, got err=%v finding=%+v",
					mergeFirst, pr1, err, st.Findings["mix_cat"])
			}
		}

		// Reproduction B: Verified PR 102 (11:00) MUST remain verified after backfilling older PR 101 (10:00)!
		dirB := t.TempDir()
		pr101 := "https://example.invalid/org/repo/pull/101"
		pr102 := "https://example.invalid/org/repo/pull/102"
		if _, _, err := RecordJudgeScores(loaded, dirB, JudgeInput{
			ProjectID: "proj", RootThreadID: "seed", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "ver_cat"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordFindingTransition(loaded, dirB, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T11:00:00Z",
			Finding: LedgerFinding{Categories: []string{"ver_cat"}, RefType: "pr", RefURL: pr102, MergedAt: "2026-12-11T11:00:00Z"},
		}); err != nil {
			t.Fatal(err)
		}
		for i := range 20 {
			if _, _, err := RecordJudgeScores(loaded, dirB, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("p-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T12:00:00Z", TaskFinishedAt: "2026-12-11T12:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		if _, stV, err := RecordFindingTransition(loaded, dirB, FindingInput{
			ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T13:00:00Z",
			Finding: LedgerFinding{Categories: []string{"ver_cat"}, RefType: "pr", RefURL: pr102},
		}); err != nil || stV.Findings["ver_cat"].Status != "verified" {
			t.Fatalf("R26 P2-04B initial verification failed: err=%v finding=%+v", err, stV.Findings["ver_cat"])
		}
		if _, stAfterBackfill, err := RecordFindingTransition(loaded, dirB, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T14:00:00Z",
			Finding: LedgerFinding{Categories: []string{"ver_cat"}, RefType: "pr", RefURL: pr101, MergedAt: "2026-12-11T10:00:00Z"},
		}); err != nil || stAfterBackfill.Findings["ver_cat"].Status != "verified" || stAfterBackfill.Findings["ver_cat"].ActiveRefURL != pr102 {
			t.Fatalf("R26 P2-04B older merge backfill must preserve verified status on pr102: err=%v finding=%+v", err, stAfterBackfill.Findings["ver_cat"])
		}
	}

	// 6. R26 P2-05: Exact retries of chained finding events (`1 -> 2 -> 1 -> 1`) AND immediate `pr_opened`/`pr_closed` retries MUST be idempotent!
	{
		dir := t.TempDir()
		sameTS := "2026-12-11T10:00:00Z"
		iss1 := "https://github.com/opengent7/opengent/issues/1"
		iss2 := "https://github.com/opengent7/opengent/issues/2"
		var ids []string
		for _, ref := range []string{iss1, iss2, iss1, iss1} {
			ev, _, err := RecordFindingTransition(loaded, dir, FindingInput{
				ProjectID: "proj", Event: "finding_observed", RecordedAt: sameTS,
				Finding: LedgerFinding{Categories: []string{"retry_cat"}, RefType: "issue", RefURL: ref},
			})
			if err != nil {
				t.Fatalf("R26 P2-05 finding_observed %s failed: %v", ref, err)
			}
			ids = append(ids, ev.EventID)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		if corr != 0 || len(evs) != 3 || ids[2] != ids[3] || ids[0] == ids[2] {
			t.Fatalf("R26 P2-05 1->2->1->1 must produce 3 events with 4th retrying 3rd chained ID: len=%d corr=%d ids=%v", len(evs), corr, ids)
		}
		// Immediate exact retries of pr_opened and pr_closed MUST also be idempotent!
		prURL := "https://example.invalid/org/repo/pull/205"
		evOpen1, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_opened", RecordedAt: sameTS,
			Finding: LedgerFinding{Categories: []string{"retry_cat"}, RefType: "pr", RefURL: prURL},
		})
		if err != nil {
			t.Fatal(err)
		}
		evOpen2, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_opened", RecordedAt: sameTS,
			Finding: LedgerFinding{Categories: []string{"retry_cat"}, RefType: "pr", RefURL: prURL},
		})
		if err != nil || evOpen2.EventID != evOpen1.EventID {
			t.Fatalf("R26 P2-05 immediate exact retry of pr_opened must be idempotent: err=%v id1=%s id2=%s", err, evOpen1.EventID, evOpen2.EventID)
		}
		evClose1, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_closed", RecordedAt: sameTS,
			Finding: LedgerFinding{Categories: []string{"retry_cat"}, RefType: "pr", RefURL: prURL},
		})
		if err != nil {
			t.Fatal(err)
		}
		evClose2, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_closed", RecordedAt: sameTS,
			Finding: LedgerFinding{Categories: []string{"retry_cat"}, RefType: "pr", RefURL: prURL},
		})
		if err != nil || evClose2.EventID != evClose1.EventID {
			t.Fatalf("R26 P2-05 immediate exact retry of pr_closed must be idempotent: err=%v id1=%s id2=%s", err, evClose1.EventID, evClose2.EventID)
		}
	}

	// 7. R26 P2-06: Scorer with `samplingRate: 0` MUST NOT be mandatory; partial sampling rates (e.g. 50) rejected!
	{
		zeroRepo := copyFactorySpec(t)
		tqPath := filepath.Join(zeroRepo, ".factory", "scorers", "test-quality", "scorer.md")
		tqRaw, err := os.ReadFile(tqPath) //nolint:gosec // temp repo fixture
		if err != nil {
			t.Fatal(err)
		}
		tqZero := strings.Replace(string(tqRaw), "samplingRate: 100", "samplingRate: 0", 1)
		_ = os.WriteFile(tqPath, []byte(tqZero), 0o600)
		loadedZero, err := LoadAndValidateFactory(zeroRepo)
		if err != nil {
			t.Fatalf("R26 P2-06 samplingRate=0 on one scorer must validate cleanly: %v", err)
		}
		dir := t.TempDir()
		if _, _, err := RecordJudgeScores(loadedZero, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "s-1", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evs, corr, _ := readLedgerEvents(dir, loadedZero)
		st := ComputeLedgerState(loadedZero, evs, corr, "proj", nil)
		rows := []T3ThreadSummary{{ThreadID: "s-1", ProjectID: "proj", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T09:00:00Z"}}
		sel, err := SelectCandidates(loadedZero, st, T3ThreadListInput{ProjectID: "proj", Threads: &rows}, "proj", "")
		if err != nil || !slices.Equal(sel.RequiredScorers, []string{"efficiency"}) || sel.SelectedCount != 0 {
			t.Fatalf("R26 P2-06 disabled scorer must not be mandatory: err=%v req=%v selected=%d", err, sel.RequiredScorers, sel.SelectedCount)
		}
		// Partial samplingRate: 50 MUST be rejected during check!
		tqHalf := strings.Replace(string(tqRaw), "samplingRate: 100", "samplingRate: 50", 1)
		_ = os.WriteFile(tqPath, []byte(tqHalf), 0o600)
		if _, err := LoadAndValidateFactory(zeroRepo); err == nil {
			t.Fatalf("R26 P2-06 unsupported partial samplingRate=50 must fail validation")
		}
	}

	// 8. R26 P2-07: Concurrent projects in a shared ledger MUST NOT consume each other's scoring budgets!
	{
		dir := t.TempDir()
		for i := range 20 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "B", RootThreadID: fmt.Sprintf("b-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		// Report for A: project-scoped ledgerScoredEvents == 0, global ledgerEventsTotal == 20!
		stA := ComputeLedgerState(loaded, evs, corr, "A", nil)
		if stA.TotalEvents != 0 || stA.LedgerEventsTotal != 20 || stA.LedgerScoredEvents != 0 {
			t.Fatalf("R26 P2-07 project A report baseline mismatch: total=%d global=%d scored=%d", stA.TotalEvents, stA.LedgerEventsTotal, stA.LedgerScoredEvents)
		}
		// CLI select-candidates path computes unfiltered state then filters by --project-id A!
		stUnfiltered := ComputeLedgerState(loaded, evs, corr, "", nil)
		rowsA := []T3ThreadSummary{{ThreadID: "a-00", ProjectID: "A", LatestRunID: "r1", Status: "completed", LastRunCompletedAt: "2026-12-11T10:00:00Z"}}
		selA, err := SelectCandidates(loaded, stUnfiltered, T3ThreadListInput{ProjectID: "A", Threads: &rowsA}, "A", "")
		if err != nil || selA.LedgerEventsTotal != 20 || selA.LedgerScoredEvents != 0 {
			t.Fatalf("R26 P2-07 select-candidates for A must report project-scoped ledgerScoredEvents=0 (global=20): err=%v sel=%+v", err, selA)
		}
		// Project A first score with cycleBaselineEvents=0, remainingBudget=20 MUST succeed!
		base0, rem20 := 0, 20
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "A", RootThreadID: "a-00", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			RemainingBudget: &rem20, CycleBaselineEvents: &base0,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatalf("R26 P2-07 project A score with baseline=0 must succeed despite project B's 20 scores: %v", err)
		}
		// Project B 21st score with cycleBaselineEvents=0 MUST fail!
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "B", RootThreadID: "b-20", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:01:00Z", TaskFinishedAt: "2026-12-11T10:01:00Z",
			RemainingBudget: &rem20, CycleBaselineEvents: &base0,
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err == nil {
			t.Fatalf("R26 P2-07 project B 21st score must fail batchSize check")
		}
	}

	// 9. R26 P3-01: Valid scored taskKey up to 3*256+2 (e.g. 185+184+184+2 = 555 bytes) MUST be accepted in finding.taskKeys[]!
	{
		dir := t.TempDir()
		proj185 := strings.Repeat("p", 185)
		th184 := strings.Repeat("t", 184)
		run184 := strings.Repeat("r", 184)
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: proj185, RootThreadID: th184, RunID: run184, Status: "completed",
			RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "long_tk_cat"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatalf("R26 P3-01 score-record with 185/184/184 IDs failed: %v", err)
		}
		longTK := taskKeyFor(proj185, th184, run184)
		if len(longTK) != 555 {
			t.Fatalf("expected 555-byte taskKey, got %d", len(longTK))
		}
		if _, st, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: proj185, Event: "pr_opened", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{
				Categories: []string{"long_tk_cat"},
				TaskKeys:   []string{longTK},
				RefType:    "pr",
				RefURL:     "https://example.invalid/org/repo/pull/301",
			},
		}); err != nil || st.Findings["long_tk_cat"].Status != "pr_open" {
			t.Fatalf("R26 P3-01 pr_opened must accept valid 555-byte taskKey: err=%v finding=%+v", err, st.Findings["long_tk_cat"])
		}
		if _, corr, err := readLedgerEvents(dir, loaded); err != nil || corr != 0 {
			t.Fatalf("R26 P3-01 replay with 555-byte taskKey must have 0 corrupt lines: err=%v corr=%d", err, corr)
		}
	}
}

func TestRound28FinalRegressions(t *testing.T) {
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatal(err)
	}

	// 1. R27 P1-01 & P1-02: Undelimited env-var / camelCase credential names (PGPASSWORD, dbPassword, apiToken, MYSQL_PWD)
	//    AND curl `-u` / `--user` / `--proxy-user` credentials (both shell lines AND JSON/YAML argv arrays) MUST be rejected/redacted
	//    across score-record, select-candidates, validate-result, and migrate-v1, while safe controls (valueFrom, username-only,
	//    redacted values, docker uid:gid, date -u, functionSignature) remain accepted!
	{
		secretPayloads := []struct {
			name    string
			payload string
			marker  string
		}{
			{"json-pgpassword", `{"PGPASSWORD":"PGPW_R28_SECRET"}`, "PGPW_R28_SECRET"},
			{"json-dbpassword", `{"dbPassword":"DBPW_R28_SECRET"}`, "DBPW_R28_SECRET"},
			{"json-apitoken", `{"apiToken":"APITOK_R28_SECRET"}`, "APITOK_R28_SECRET"},
			{"json-mysqlpwd", `{"MYSQL_PWD":"MYPWD_R28_SECRET"}`, "MYPWD_R28_SECRET"},
			{"pair-pgpassword", `{"name":"PGPASSWORD","value":"PAIR_PGPW_R28"}`, "PAIR_PGPW_R28"},
			{"pair-dbpassword", `{"name":"dbPassword","value":"PAIR_DBPW_R28"}`, "PAIR_DBPW_R28"},
			{"pair-apitoken", `{"key":"apiToken","raw":"PAIR_APITOK_R28"}`, "PAIR_APITOK_R28"},
			{"kv-pgpassword", `PGPASSWORD=KV_PGPW_R28 psql`, "KV_PGPW_R28"},
			{"kv-dbpassword", `dbPassword: KV_DBPW_R28`, "KV_DBPW_R28"},
			{"kv-apitoken", `apiToken=KV_APITOK_R28`, "KV_APITOK_R28"},
			{"curl-short-u", `curl -u alice:CURL_SHORT_R28 https://example.invalid/api`, "CURL_SHORT_R28"},
			{"curl-long-user", `curl --user alice:CURL_LONG_R28 https://example.invalid/api`, "CURL_LONG_R28"},
			{"curl-eq-user", `curl --user=alice:CURL_EQ_R28 https://example.invalid/api`, "CURL_EQ_R28"},
			{"curl-attached-u", `curl -ualice:CURL_ATT_R28 https://example.invalid/api`, "CURL_ATT_R28"},
			{"curl-empty-user", `curl -u :CURL_EMPTYUSER_R28 https://example.invalid/api`, "CURL_EMPTYUSER_R28"},
			{"curl-bundled-su", `curl -su alice:CURL_BUNDLED_R28 https://example.invalid/api`, "CURL_BUNDLED_R28"},
			{"curl-proxy-user", `curl --proxy-user proxy:CURL_PROXY_R28 https://example.invalid/api`, "CURL_PROXY_R28"},
			{"curl-numeric", `curl -u 1234:567890 https://example.invalid/api`, "567890"},
			{"json-argv-short-u", `["curl","-u","alice:ARGV_SHORT_R28","https://example.invalid"]`, "ARGV_SHORT_R28"},
			{"json-argv-long-user", `["curl","--user","alice:ARGV_LONG_R28","https://example.invalid"]`, "ARGV_LONG_R28"},
			{"json-argv-bundled", `["curl","-su","alice:ARGV_BUNDLED_R28","https://example.invalid"]`, "ARGV_BUNDLED_R28"},
			{"yaml-argv-short-u", "args:\n  - curl\n  - -u\n  - alice:YAML_ARGV_R28\n", "YAML_ARGV_R28"},
		}
		for _, tc := range secretPayloads {
			// Boundary 1: score-record CLI (both embedded in summary AND structured JSON)
			inScore, _ := marshalJSONNoEscape(JudgeInput{
				ProjectID: "proj", RootThreadID: "t-sec", RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass", Summary: tc.payload}},
			})
			var outScore bytes.Buffer
			if err := run([]string{"score-record", "--repo", repoRootForTest(t), "--ledger-dir", t.TempDir(), "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(inScore), &outScore); err == nil || strings.Contains(err.Error(), tc.marker) {
				t.Fatalf("R27 P1 score-record must reject %s without echoing marker: err=%v", tc.name, err)
			}
			// Boundary 2: select-candidates CLI (title must be redacted, zero marker echo)
			inSel, _ := marshalJSONNoEscape(T3ThreadListInput{
				ProjectID: "proj",
				Threads: &[]T3ThreadSummary{{
					ThreadID: "t-sel", ProjectID: "proj", LatestRunID: "r1", Status: "completed",
					LastRunCompletedAt: "2026-12-11T10:00:00Z", Title: tc.payload,
				}},
			})
			var outSel bytes.Buffer
			if err := run([]string{"select-candidates", "--repo", repoRootForTest(t), "--ledger-dir", t.TempDir()}, bytes.NewReader(inSel), &outSel); err != nil {
				t.Fatalf("R27 P1 select-candidates %s unexpected error: %v", tc.name, err)
			}
			if strings.Contains(outSel.String(), tc.marker) || !strings.Contains(outSel.String(), "[REDACTED: contained potential credential]") {
				t.Fatalf("R27 P1 select-candidates must redact %s without echoing marker: %s", tc.name, outSel.String())
			}
			// Boundary 3: validate-result CLI (schema-valid measure result + positive control!)
			validMeasure := map[string]any{
				"stage": "measure", "status": "completed", "next": "handoff",
				"factoryDigest": loaded.Digest, "newTasksScored": 0, "gateTriggered": false, "proposalAllowed": false,
				"summary": tc.payload,
			}
			inVal, _ := marshalJSONNoEscape(validMeasure)
			var outVal bytes.Buffer
			if err := run([]string{"validate-result", "--repo", repoRootForTest(t)}, bytes.NewReader(inVal), &outVal); err == nil || strings.Contains(err.Error(), tc.marker) || !strings.Contains(err.Error(), "payload rejected:") {
				t.Fatalf("R27 P1 validate-result must reject %s with credential error (no echo): err=%v", tc.name, err)
			}
			// Boundary 4: migrate-v1 CLI (must reject before creating backup)
			dirMig := t.TempDir()
			encReason, _ := json.Marshal(tc.payload)
			v1Line := fmt.Sprintf(`{"timestamp":"2026-12-10T09:00:00Z","threadId":"v1-sec","efficiency":{"label":"highly_efficient","score":1,"category":"pass","reason":%s},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}`+"\n", string(encReason))
			_ = os.WriteFile(filepath.Join(dirMig, v1ScoresName), []byte(v1Line), 0o600)
			if _, merr := MigrateV1Ledger(loaded, dirMig, "proj", false); merr == nil || strings.Contains(merr.Error(), tc.marker) {
				t.Fatalf("R27 P1 migrate-v1 must reject %s without echoing marker: err=%v", tc.name, merr)
			}
		}

		// Positive control for schema-valid measure result MUST pass validate-result!
		posCtrl, _ := marshalJSONNoEscape(map[string]any{
			"stage": "measure", "status": "completed", "next": "handoff",
			"factoryDigest": loaded.Digest, "newTasksScored": 0, "gateTriggered": false, "proposalAllowed": false,
			"summary": "clean sanitized summary without secrets",
		})
		var posOut bytes.Buffer
		if err := run([]string{"validate-result", "--repo", repoRootForTest(t)}, bytes.NewReader(posCtrl), &posOut); err != nil {
			t.Fatalf("R28 P3-01 positive-control measure result must pass validate-result: %v", err)
		}

		// Direct structured top-level / nested JSON properties & argv in schema-valid measure result!
		basePrefix := fmt.Sprintf(`{"stage":"measure","status":"completed","next":"handoff","factoryDigest":%q,"newTasksScored":0,"gateTriggered":false,"proposalAllowed":false,"summary":"ok","artifacts":`, loaded.Digest)
		for _, artJSON := range []string{
			`{"PGPASSWORD":"DIRECT_PG_R28"}`,
			`{"dbPassword":"DIRECT_DB_R28"}`,
			`{"apiToken":"DIRECT_TOK_R28"}`,
			`{"env":[{"name":"PGPASSWORD","value":"DIRECT_ENV_R28"}]}`,
			`{"argv":["curl","-u","alice:DIRECT_ARGV_R28","https://example.invalid"]}`,
			`{"argv":["curl","--user","alice:DIRECT_ARGV2_R28","https://example.invalid"]}`,
		} {
			rawStruct := basePrefix + artJSON + `}`
			var outVal bytes.Buffer
			if err := run([]string{"validate-result", "--repo", repoRootForTest(t)}, strings.NewReader(rawStruct), &outVal); err == nil || !strings.Contains(err.Error(), "payload rejected:") {
				t.Fatalf("R27 P1 structured validate-result must reject with credential error: err=%v raw=%s", err, rawStruct)
			}
		}

		// Safe benign controls MUST remain accepted!
		safePayloads := []string{
			`{"name":"PGPASSWORD","valueFrom":{"secretKeyRef":{"name":"pg-creds","key":"password"}}}`,
			`{"name":"PGPASSWORD","value":"${PGPASSWORD}"}`,
			`{"dbPassword":"[REDACTED]","apiToken":"***"}`,
			`curl -u alice https://example.invalid/api`,
			`curl --user alice https://example.invalid/api`,
			`curl --user=alice https://example.invalid/api`,
			`curl -u alice: https://example.invalid/api`,
			`curl -u alice:*** https://example.invalid/api`,
			`curl -u alice:[REDACTED] https://example.invalid/api`,
			`curl -u alice:${PASS} https://example.invalid/api`,
			`curl --user ${USER}:${PASS} https://example.invalid/api`,
			`["curl","-u","alice","https://example.invalid"]`,
			`["curl","--user","alice:***","https://example.invalid"]`,
			`docker run -u 1000:1000 alpine id`,
			`date -u +%Y-%m-%dT%H:%M:%SZ`,
			`tool -u https://example.invalid/api`,
			`functionSignature: func Foo() error`,
		}
		for _, safe := range safePayloads {
			if err := checkNoSecrets(safe); err != nil {
				t.Fatalf("R27 P1 benign control was falsely rejected (%s): %v", safe, err)
			}
		}
	}

	// 2. R27 P2-01: Successful post-cutoff V1 enrichment MUST NOT permit a 201st timestamp check
	//    (both via explicit --checked-run / checkedRuns AND automatically on immediate Pass 2 rerun)!
	{
		dir := t.TempDir()
		var v1Buf strings.Builder
		for i := range 2 {
			fmt.Fprintf(&v1Buf, `{"timestamp":"2026-12-10T09:00:00Z","threadId":"f-%d","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}`+"\n", i)
		}
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Buf.String()), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
			t.Fatal(err)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		atts199 := make([]AttemptedRunRef, 0, 199)
		for i := range 199 {
			atts199 = append(atts199, AttemptedRunRef{ProjectID: "proj", RootThreadID: fmt.Sprintf("att-%03d", i), RunID: "r1"})
		}
		// Pass 1: 199 attempts + 2 unconfirmed V1 fallbacks -> requests exactly 1 check (f-0), defers f-1!
		rowsP1 := []T3ThreadSummary{
			{ThreadID: "f-0", ProjectID: "proj", LatestRunID: "r2", Status: "completed", FirstMessageID: "ordinary", UpdatedAt: "2026-12-10T10:00:00Z"},
			{ThreadID: "f-1", ProjectID: "proj", LatestRunID: "r2", Status: "completed", FirstMessageID: "ordinary", UpdatedAt: "2026-12-10T10:00:00Z"},
		}
		selP1, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", AttemptedRuns: atts199, Threads: &rowsP1}, "proj", "")
		if err != nil || selP1.SelectedCount != 1 || selP1.Selected[0].RootThreadID != "f-0" || !selP1.Selected[0].NeedsRunTimestampCheck {
			t.Fatalf("R27 P2-01 Pass 1 expected 1 check on f-0, got err=%v sel=%+v", err, selP1)
		}
		// Pass 2A (with explicit --checked-run / CheckedRuns): f-0 enriched post-cutoff -> f-0 selected AND 0 checks on f-1!
		rowsP2 := []T3ThreadSummary{
			{ThreadID: "f-0", ProjectID: "proj", LatestRunID: "r2", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-10T10:00:00Z"},
			{ThreadID: "f-1", ProjectID: "proj", LatestRunID: "r2", Status: "completed", FirstMessageID: "ordinary", UpdatedAt: "2026-12-10T10:00:00Z"},
		}
		selP2Checked, err := SelectCandidates(loaded, st, T3ThreadListInput{
			ProjectID:     "proj",
			AttemptedRuns: atts199,
			CheckedRuns:   []AttemptedRunRef{{ProjectID: "proj", RootThreadID: "f-0", RunID: "r2"}},
			Threads:       &rowsP2,
		}, "proj", "")
		if err != nil || selP2Checked.SelectedCount != 1 || selP2Checked.Selected[0].RootThreadID != "f-0" || selP2Checked.Selected[0].NeedsRunTimestampCheck || !selP2Checked.PendingCycleComplete {
			t.Fatalf("R27 P2-01 Pass 2A (checkedRuns) must select confirmed f-0 and cap f-1 at 0 checks: err=%v sel=%+v", err, selP2Checked)
		}
		// Pass 2B (EVEN without checkedRuns): confirmed post-cutoff V1 f-0 still charges its 1 check so f-1 cannot become check #201!
		selP2Auto, err := SelectCandidates(loaded, st, T3ThreadListInput{
			ProjectID:     "proj",
			AttemptedRuns: atts199,
			Threads:       &rowsP2,
		}, "proj", "")
		if err != nil || selP2Auto.SelectedCount != 1 || selP2Auto.Selected[0].RootThreadID != "f-0" || !selP2Auto.PendingCycleComplete {
			t.Fatalf("R27 P2-01 Pass 2B (auto) must select confirmed f-0 and cap f-1 at 0 checks: err=%v sel=%+v", err, selP2Auto)
		}
		// Pass 3 (CLI --checked-run flag after f-0 is scored): f-0 becomes already_scored, checkedRuns preserves 200 budget -> f-1 still 0 checks!
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "f-0", RunID: "r2", Status: "completed",
			RecordedAt: "2026-12-10T10:05:00Z", TaskFinishedAt: "2026-12-10T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{
				"efficiency":   {Label: "highly_efficient", Category: "pass"},
				"test-quality": {Label: "well_tested", Category: "pass"},
			},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		inP3, _ := marshalJSONNoEscape(T3ThreadListInput{ProjectID: "proj", AttemptedRuns: atts199, Threads: &rowsP2})
		var outP3 bytes.Buffer
		if err := run([]string{"select-candidates", "--repo", repoRootForTest(t), "--ledger-dir", dir, "--project-id", "proj", "--checked-run", "proj|f-0|r2"}, bytes.NewReader(inP3), &outP3); err != nil {
			t.Fatalf("R27 P2-01 CLI --checked-run failed: %v", err)
		}
		var resP3 CandidateSelectionResult
		if err := json.Unmarshal(outP3.Bytes(), &resP3); err != nil || resP3.SelectedCount != 0 || !resP3.PendingCycleComplete {
			t.Fatalf("R27 P2-01 CLI Pass 3 after scoring f-0 must block 201st check on f-1: err=%v res=%+v", err, resP3)
		}
	}

	// 3. R27 P2-02: Late V1 fallbacks (`updatedAt > cutoff`) MUST NOT starve ready pending runs AND MUST rotate across 201 rows!
	{
		dir := t.TempDir()
		var v1Buf strings.Builder
		for i := range 201 {
			fmt.Fprintf(&v1Buf, `{"timestamp":"2026-12-10T09:00:00Z","threadId":"lf-%03d","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}`+"\n", i)
		}
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Buf.String()), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
			t.Fatal(err)
		}
		evFalse := false
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "ready-pend", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)

		// Case A: 201 late V1 fallbacks (`updatedAt: 10:00 > cutoff 09:00`) + 1 ready pending -> ready-pend MUST be Selected[0]!
		rowsWithPend := make([]T3ThreadSummary, 0, 202)
		for i := range 201 {
			rowsWithPend = append(rowsWithPend, T3ThreadSummary{ThreadID: fmt.Sprintf("lf-%03d", i), ProjectID: "proj", LatestRunID: "r2", Status: "completed", UpdatedAt: "2026-12-10T10:00:00Z"})
		}
		rowsWithPend = append(rowsWithPend, T3ThreadSummary{ThreadID: "ready-pend", ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T10:00:00Z"})
		selA, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", Threads: &rowsWithPend}, "proj", "")
		if err != nil || selA.SelectedCount != 20 || selA.Selected[0].RootThreadID != "ready-pend" {
			t.Fatalf("R27 P2-02A ready-pend must be prioritized ahead of late V1 fallbacks: err=%v sel0=%+v count=%d", err, selA.Selected, selA.SelectedCount)
		}
		// Case B: 199 attempts -> the 1 remaining slot MUST go to ready-pend, NOT a speculative late V1 fallback!
		atts199 := make([]AttemptedRunRef, 0, 199)
		for i := range 199 {
			atts199 = append(atts199, AttemptedRunRef{ProjectID: "proj", RootThreadID: fmt.Sprintf("a-%03d", i), RunID: "r1"})
		}
		selB, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", AttemptedRuns: atts199, Threads: &rowsWithPend}, "proj", "")
		if err != nil || selB.SelectedCount != 1 || selB.Selected[0].RootThreadID != "ready-pend" {
			t.Fatalf("R27 P2-02B 199 attempts must give the 1 remaining slot to ready-pend: err=%v sel=%+v", err, selB)
		}
		// Case C: 201 late V1 fallbacks only -> 10 passes check 200 rows (offset=200), pass 11 completes cycle, cycle 2 reaches lf-200!
		rowsOnlyLate := rowsWithPend[:201]
		var checked []AttemptedRunRef
		offset := 0
		seen := map[string]bool{}
		for pass := range 12 {
			sel, serr := SelectCandidates(loaded, st, T3ThreadListInput{
				ProjectID:     "proj",
				PendingOffset: offset,
				AttemptedRuns: checked,
				Threads:       &rowsOnlyLate,
			}, "proj", "")
			if serr != nil {
				t.Fatal(serr)
			}
			for _, s := range sel.Selected {
				seen[s.RootThreadID] = true
				checked = append(checked, AttemptedRunRef{ProjectID: "proj", RootThreadID: s.RootThreadID, RunID: s.RunID})
			}
			offset = sel.NextPendingOffset
			if sel.PendingCycleComplete {
				if pass < 10 {
					t.Fatalf("R27 P2-02C premature pendingCycleComplete at pass %d (seen=%d offset=%d)", pass, len(seen), offset)
				}
				break
			}
		}
		if len(seen) != 200 || offset != 200 {
			t.Fatalf("R27 P2-02C expected 200 checked and nextPendingOffset=200, got seen=%d offset=%d", len(seen), offset)
		}
		selNextCycle, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", PendingOffset: offset, Threads: &rowsOnlyLate}, "proj", "")
		if err != nil || selNextCycle.SelectedCount == 0 || selNextCycle.Selected[0].RootThreadID != "lf-200" {
			t.Fatalf("R27 P2-02C next cycle at offset=200 must start with lf-200: err=%v sel=%+v", err, selNextCycle)
		}
	}

	// 4. R27 P2-03: Multi-category PR replay where one category already merged PR #1 MUST NOT partially apply
	//    to the other category OR mutate lastImprovementRef (both via readLedgerEvents AND ComputeLedgerState directly)!
	{
		dir := t.TempDir()
		pr1 := "https://example.invalid/org/repo/pull/1"
		prBad := "https://example.invalid/org/repo/pull/2"
		for _, tc := range []struct{ id, cat string }{{"tA", "alpha"}, {"tB", "beta"}} {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: tc.id, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: tc.cat}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "pr_merged", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Categories: []string{"alpha"}, RefType: "pr", RefURL: pr1, MergedAt: "2026-12-11T10:00:00Z"},
		}); err != nil {
			t.Fatal(err)
		}
		baseEvs, _, _ := readLedgerEvents(dir, loaded)
		// Test BOTH pr_opened and pr_merged referencing already-merged pr1 for ["alpha", "beta"] with valid taskKeys for both!
		for _, badKind := range []string{"pr_opened", "pr_merged"} {
			badEv := LedgerEvent{
				SchemaVersion: 2, Event: badKind, EventID: "evt-r27-p203-" + badKind,
				RecordedAt: "2026-12-11T11:00:00Z", ProjectID: "proj", Source: "live",
				Finding: &LedgerFinding{
					Categories: []string{"alpha", "beta"},
					TaskKeys:   []string{"proj|tA|r1", "proj|tB|r1"},
					RefType:    "pr",
					RefURL:     pr1,
				},
			}
			if badKind == "pr_merged" {
				badEv.Finding.MergedAt = "2026-12-11T11:00:00Z"
			}
			// Direct ComputeLedgerState replay must leave beta=observed (zero partial apply)!
			stDirect := ComputeLedgerState(loaded, append(append([]LedgerEvent{}, baseEvs...), badEv), 0, "proj", nil)
			if stDirect.Findings["alpha"].Status != "monitoring" || stDirect.Findings["beta"].Status != "observed" {
				t.Fatalf("R27 P2-03 direct ComputeLedgerState (%s) must not partially apply beta: alpha=%+v beta=%+v",
					badKind, stDirect.Findings["alpha"], stDirect.Findings["beta"])
			}
			// Disk replay via readLedgerEvents must flag corrupt=1 and leave beta=observed!
			dCopy := t.TempDir()
			orig, _ := os.ReadFile(filepath.Join(dir, eventsV2Name)) //nolint:gosec // temp ledger fixture
			hb, _ := marshalJSONNoEscape(badEv)
			_ = os.WriteFile(filepath.Join(dCopy, eventsV2Name), append(orig, append(hb, '\n')...), 0o600)
			evsR, corrR, errR := readLedgerEvents(dCopy, loaded)
			if errR != nil || corrR != 1 {
				t.Fatalf("R27 P2-03 readLedgerEvents (%s) must mark corrupt=1: err=%v corr=%d", badKind, errR, corrR)
			}
			stR := ComputeLedgerState(loaded, evsR, corrR, "proj", nil)
			if stR.Findings["alpha"].Status != "monitoring" || stR.Findings["beta"].Status != "observed" {
				t.Fatalf("R27 P2-03 disk replay (%s) must leave beta=observed: alpha=%+v beta=%+v", badKind, stR.Findings["alpha"], stR.Findings["beta"])
			}
		}
		// Invalid pr_merged (post-merge taskKey failing coverage preflight) MUST NOT mutate lastImprovementRef!
		badRefEv := LedgerEvent{
			SchemaVersion: 2, Event: "pr_merged", EventID: "evt-r27-p203-badref",
			RecordedAt: "2026-12-11T11:00:00Z", ProjectID: "proj", Source: "live",
			Finding: &LedgerFinding{
				Categories: []string{"beta"},
				TaskKeys:   []string{"proj|tB|r1"},
				RefType:    "pr",
				RefURL:     prBad,
				MergedAt:   "2026-12-11T08:00:00Z", // before tB finishedAt 09:00!
			},
		}
		stNoMut := ComputeLedgerState(loaded, append(append([]LedgerEvent{}, baseEvs...), badRefEv), 0, "proj", nil)
		if stNoMut.LastImprovementRef != pr1 || stNoMut.Findings["beta"].Status != "observed" {
			t.Fatalf("R27 P2-03 rejected pr_merged must not mutate lastImprovementRef (got %q want %q) or beta status (%q)",
				stNoMut.LastImprovementRef, pr1, stNoMut.Findings["beta"].Status)
		}
	}

	// 5. R27 P2-04: CLI `score-record --dismiss-reason covered_by_v1_legacy_cutoff --task-finished-at ...` MUST work
	//    and MUST reject conflicting JSON vs CLI --task-finished-at!
	{
		dir := t.TempDir()
		v1Line := `{"timestamp":"2026-12-10T09:00:00Z","threadId":"v1-cli","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}` + "\n"
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Line), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
			t.Fatal(err)
		}
		inDismiss := `{"projectId":"proj","rootThreadId":"v1-cli","runId":"r1","status":"completed","evidenceComplete":false}`
		var outDismiss bytes.Buffer
		if err := run([]string{
			"score-record", "--repo", repoRootForTest(t), "--ledger-dir", dir,
			"--judge-driver", "drv", "--judge-model", "mdl",
			"--dismiss-reason", "covered_by_v1_legacy_cutoff",
			"--task-finished-at", "2026-12-10T08:30:00Z",
		}, strings.NewReader(inDismiss), &outDismiss); err != nil {
			t.Fatalf("R27 P2-04 documented --task-finished-at flag failed: %v", err)
		}
		// Conflicting JSON taskFinishedAt vs --task-finished-at flag MUST fail!
		inConflict := `{"projectId":"proj","rootThreadId":"v1-cli","runId":"r2","status":"completed","evidenceComplete":false,"taskFinishedAt":"2026-12-10T08:00:00Z"}`
		var outConflict bytes.Buffer
		if err := run([]string{
			"score-record", "--repo", repoRootForTest(t), "--ledger-dir", dir,
			"--judge-driver", "drv", "--judge-model", "mdl",
			"--dismiss-reason", "covered_by_v1_legacy_cutoff",
			"--task-finished-at", "2026-12-10T08:30:00Z",
		}, strings.NewReader(inConflict), &outConflict); err == nil {
			t.Fatalf("R27 P2-04 conflicting --task-finished-at vs JSON must fail")
		}
	}

	// 6. R27 P2-05: Disabled automatic scorers (`samplingRate: 0`) MUST be rejected on score-record
	//    AND historical failures from a now-disabled scorer MUST NOT trigger thresholdMet / proposalAllowed!
	{
		zeroRepo := copyFactorySpec(t)
		tqPath := filepath.Join(zeroRepo, ".factory", "scorers", "test-quality", "scorer.md")
		tqRaw, err := os.ReadFile(tqPath) //nolint:gosec // temp repo fixture
		if err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(tqPath, []byte(strings.Replace(string(tqRaw), "samplingRate: 100", "samplingRate: 0", 1)), 0o600)
		loadedZero, err := LoadAndValidateFactory(zeroRepo)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		// Live write including disabled scorer MUST fail!
		if _, _, err := RecordJudgeScores(loadedZero, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "d-1", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{
				"efficiency":   {Label: "highly_efficient", Category: "pass"},
				"test-quality": {Label: "missing_or_partial_coverage", Category: "disabled_cat"},
			},
		}, "rev", "drv", "mdl"); err == nil {
			t.Fatalf("R27 P2-05 score-record must reject disabled samplingRate=0 scorer")
		}
		// Historical ledger with 3 failures recorded while test-quality was enabled MUST still replay with corrupt=0
		// under loadedZero, AND MUST NOT trigger thresholdMet or proposalAllowed once test-quality is disabled!
		dirHist := t.TempDir()
		for i := range 3 {
			if _, _, err := RecordJudgeScores(loaded, dirHist, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("h-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{
					"efficiency":   {Label: "highly_efficient", Category: "pass"},
					"test-quality": {Label: "missing_or_partial_coverage", Category: "disabled_cat"},
				},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		evsH, corrH, errH := readLedgerEvents(dirHist, loadedZero)
		if errH != nil || corrH != 0 {
			t.Fatalf("R27 P2-05 historical scores from now-disabled scorer must still replay cleanly: err=%v corr=%d", errH, corrH)
		}
		three := 3
		stDisabled := ComputeLedgerState(loadedZero, evsH, corrH, "proj", &three)
		if stDisabled.Gate.ThresholdMet || stDisabled.Gate.ProposalAllowed {
			t.Fatalf("R27 P2-05 disabled scorer failures must not trigger gate: gate=%+v", stDisabled.Gate)
		}
	}

	// 7. R27 P2-06: Empty scorer set (`scorers: []` + empty or missing `scorers/` dir) MUST fail `factoryctl check`!
	{
		for _, removeDir := range []bool{false, true} {
			emptyRepo := copyFactorySpec(t)
			fPath := filepath.Join(emptyRepo, ".factory", "factory.yaml")
			fRaw, err := os.ReadFile(fPath) //nolint:gosec // temp repo fixture
			if err != nil {
				t.Fatal(err)
			}
			fUpdated := strings.Replace(string(fRaw), "  scorers:\n    - efficiency\n    - test-quality\n", "  scorers: []\n", 1)
			if fUpdated == string(fRaw) {
				t.Fatalf("expected to replace scorers list in factory.yaml fixture")
			}
			_ = os.WriteFile(fPath, []byte(fUpdated), 0o600)
			scorersDir := filepath.Join(emptyRepo, ".factory", "scorers")
			if removeDir {
				_ = os.RemoveAll(scorersDir)
			} else {
				_ = os.RemoveAll(filepath.Join(scorersDir, "efficiency"))
				_ = os.RemoveAll(filepath.Join(scorersDir, "test-quality"))
			}
			if _, err := LoadAndValidateFactory(emptyRepo); err == nil {
				t.Fatalf("R27 P2-06 empty scorer set (removeDir=%v) must fail factory validation", removeDir)
			}
		}
	}

	// 8. R27 P2-07: Legacy no-URL verification MUST reject any explicit unrelated PR URL (and succeed only with empty refUrl)!
	{
		dir := t.TempDir()
		v1ResolvedNoURL := `{"timestamp":"2026-12-10T09:00:00Z","threadId":"leg-1","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"legacy_cat"},"testQuality":{"label":"well_tested","score":1,"category":"pass"},"resolved":true}` + "\n"
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1ResolvedNoURL), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
			t.Fatal(err)
		}
		for i := range 20 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("post-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		evsBefore, _, _ := readLedgerEvents(dir, loaded)
		// Explicit unrelated PR URL on legacy no-URL merged ref MUST be rejected without appending!
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T12:00:00Z",
			Finding: LedgerFinding{
				Categories: []string{"legacy_cat"},
				RefType:    "pr",
				RefURL:     "https://example.invalid/org/repo/pull/999",
			},
		}); err == nil {
			t.Fatalf("R27 P2-07 legacy no-URL verification must reject unrelated PR URL")
		}
		evsAfterReject, _, _ := readLedgerEvents(dir, loaded)
		if len(evsAfterReject) != len(evsBefore) {
			t.Fatalf("R27 P2-07 rejected verification must not append event (before=%d after=%d)", len(evsBefore), len(evsAfterReject))
		}
		// Empty refUrl on legacy no-URL merged ref MUST succeed and transition monitoring -> verified!
		if _, stOK, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "proj", Event: "verification_completed", RecordedAt: "2026-12-11T12:00:00Z",
			Finding: LedgerFinding{Categories: []string{"legacy_cat"}},
		}); err != nil || stOK.Findings["legacy_cat"].Status != "verified" {
			t.Fatalf("R27 P2-07 legacy no-URL verification with empty refUrl must succeed: err=%v finding=%+v", err, stOK.Findings["legacy_cat"])
		}
	}
}

func TestRound29FinalRegressions(t *testing.T) {
	loaded, err := LoadAndValidateFactory(repoRootForTest(t))
	if err != nil {
		t.Fatal(err)
	}

	// 1. R28 P1-01 & P1-02: Delimiter-prefixed assignment values (PGPASSWORD=,Q28Demo, PGPASSWORD={Q28Demo},
	//    ["env","PGPASSWORD={Q28Demo}","psql"]) AND attached/bundled/numeric curl credentials (-ualice:Q28Demo==,
	//    -Ualice:Q28Demo==, -sSualice:Q28Demo, -4u alice:Q28Demo, ["curl","-u1234:987654"]) MUST fail across
	//    all 4 CLI boundaries without echoing secrets, with schema-valid validate-result positive control!
	{
		posCtrl, _ := marshalJSONNoEscape(map[string]any{
			"stage": "measure", "status": "completed", "next": "handoff",
			"factoryDigest": loaded.Digest, "newTasksScored": 0, "gateTriggered": false, "proposalAllowed": false,
			"summary": "clean positive control",
		})
		var posOut bytes.Buffer
		if err := run([]string{"validate-result", "--repo", repoRootForTest(t)}, bytes.NewReader(posCtrl), &posOut); err != nil {
			t.Fatalf("R28 P3-01 positive control failed: %v", err)
		}

		cases := []struct {
			name, payload, marker string
		}{
			{"pg-leading-comma", `PGPASSWORD=,Q28Demo psql`, "Q28Demo"},
			{"pg-leading-brace", `PGPASSWORD={Q28Demo} psql`, "Q28Demo"},
			{"pg-leading-rbrace", `PGPASSWORD=}Q28Demo psql`, "Q28Demo"},
			{"colon-leading-comma", `dbPassword: ,Q28Demo`, "Q28Demo"},
			{"colon-leading-brace", `dbPassword: {Q28Demo}`, "Q28Demo"},
			{"env-argv-brace", `["env","PGPASSWORD={Q28Demo}","psql"]`, "Q28Demo"},
			{"env-argv-semi", `["env","PGPASSWORD=;Q28Demo","psql"]`, "Q28Demo"},
			{"curl-attached-eq", `curl -ualice:Q28Demo== https://example.invalid`, "Q28Demo"},
			{"curl-attached-U-eq", `curl -Ualice:Q28Demo== https://example.invalid`, "Q28Demo"},
			{"curl-bundled-attached", `curl -sSualice:Q28Demo https://example.invalid`, "Q28Demo"},
			{"curl-4u-space", `curl -4u alice:Q28Demo https://example.invalid`, "Q28Demo"},
			{"curl-4u-attached", `curl -4ualice:Q28Demo== https://example.invalid`, "Q28Demo"},
			{"curl-argv-numeric", `["curl","-u1234:987654"]`, "987654"},
			{"curl-argv-bundled-attached", `["curl","-sSualice:Q28Demo"]`, "Q28Demo"},
			{"curl-argv-4u-numeric", `["curl","-4u","1234:987654"]`, "987654"},
		}
		for _, tc := range cases {
			inScore, _ := marshalJSONNoEscape(JudgeInput{
				ProjectID: "p", RootThreadID: "t", RunID: "r", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass", Summary: tc.payload}},
			})
			var outScore bytes.Buffer
			if err := run([]string{"score-record", "--repo", repoRootForTest(t), "--ledger-dir", t.TempDir(), "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(inScore), &outScore); err == nil || strings.Contains(err.Error(), tc.marker) {
				t.Fatalf("R28 P1 score-record must reject %s without echo: err=%v", tc.name, err)
			}
			inSel, _ := marshalJSONNoEscape(T3ThreadListInput{
				ProjectID: "p",
				Threads: &[]T3ThreadSummary{{
					ThreadID: "t", ProjectID: "p", LatestRunID: "r", Status: "completed",
					FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T10:00:00Z", Title: tc.payload,
				}},
			})
			var outSel bytes.Buffer
			if err := run([]string{"select-candidates", "--repo", repoRootForTest(t), "--ledger-dir", t.TempDir()}, bytes.NewReader(inSel), &outSel); err != nil {
				t.Fatalf("R28 P1 select-candidates %s err=%v", tc.name, err)
			}
			if strings.Contains(outSel.String(), tc.marker) || !strings.Contains(outSel.String(), "[REDACTED: contained potential credential]") {
				t.Fatalf("R28 P1 select-candidates must redact %s: %s", tc.name, outSel.String())
			}
			inVal, _ := marshalJSONNoEscape(map[string]any{
				"stage": "measure", "status": "completed", "next": "handoff",
				"factoryDigest": loaded.Digest, "newTasksScored": 0, "gateTriggered": false, "proposalAllowed": false,
				"summary": tc.payload,
			})
			var outVal bytes.Buffer
			if err := run([]string{"validate-result", "--repo", repoRootForTest(t)}, bytes.NewReader(inVal), &outVal); err == nil || strings.Contains(err.Error(), tc.marker) || !strings.Contains(err.Error(), "payload rejected:") {
				t.Fatalf("R28 P1 validate-result must reject %s with credential error: err=%v", tc.name, err)
			}
			dirMig := t.TempDir()
			encReason, _ := json.Marshal(tc.payload)
			v1Line := fmt.Sprintf(`{"timestamp":"2026-12-10T09:00:00Z","threadId":"v1","efficiency":{"label":"highly_efficient","score":1,"category":"pass","reason":%s},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}`+"\n", string(encReason))
			_ = os.WriteFile(filepath.Join(dirMig, v1ScoresName), []byte(v1Line), 0o600)
			if _, merr := MigrateV1Ledger(loaded, dirMig, "p", false); merr == nil || strings.Contains(merr.Error(), tc.marker) {
				t.Fatalf("R28 P1 migrate-v1 must reject %s without echo: err=%v", tc.name, merr)
			}
		}

		// Structured JSON argv directly in validate-result artifacts!
		basePrefix := fmt.Sprintf(`{"stage":"measure","status":"completed","next":"handoff","factoryDigest":%q,"newTasksScored":0,"gateTriggered":false,"proposalAllowed":false,"summary":"ok","artifacts":`, loaded.Digest)
		for _, art := range []string{
			`{"argv":["env","PGPASSWORD={Q28Demo}","psql"]}`,
			`{"argv":["curl","-u1234:987654"]}`,
			`{"argv":["curl","-sSualice:Q28Demo"]}`,
			`{"argv":["curl","-4u","1234:987654"]}`,
		} {
			var outVal bytes.Buffer
			if err := run([]string{"validate-result", "--repo", repoRootForTest(t)}, strings.NewReader(basePrefix+art+"}"), &outVal); err == nil || !strings.Contains(err.Error(), "payload rejected:") {
				t.Fatalf("R28 P1 structured validate-result must reject %s: err=%v", art, err)
			}
		}
		// Benign controls remain accepted!
		for _, safe := range []string{
			`{"password": {"nested": "***"}}`,
			`{"password": {}}`,
			`password: , other: 1`,
			`["docker","run","-u","1000:1000","alpine"]`,
			`["docker","run","-u1000:1000","alpine"]`,
			`curl -sSualice:*** https://example.invalid`,
			`curl -4u alice:[REDACTED] https://example.invalid`,
		} {
			if err := checkNoSecrets(safe); err != nil {
				t.Fatalf("R28 P1 benign control falsely rejected (%s): %v", safe, err)
			}
		}
	}

	// 2. R28 P2-01: Unified 200-check budget covers ordinary + V1 enrichment AND does NOT double-charge confirmed ordinary pending retries!
	{
		dir := t.TempDir()
		v1 := `{"timestamp":"2026-12-10T09:00:00Z","threadId":"v1-mix","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}` + "\n"
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
			t.Fatal(err)
		}
		evFalse := false
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "ord-pend", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-10T10:00:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		atts199 := make([]AttemptedRunRef, 0, 199)
		for i := range 199 {
			atts199 = append(atts199, AttemptedRunRef{ProjectID: "proj", RootThreadID: fmt.Sprintf("a-%03d", i), RunID: "r1"})
		}
		// 199 attempts + 1 ordinary unconfirmed fresh + 1 V1 unconfirmed fallback -> AT MOST 1 total enrichment request!
		rowsMix := []T3ThreadSummary{
			{ThreadID: "ord-fresh", ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", UpdatedAt: "2026-12-10T10:00:00Z"},
			{ThreadID: "v1-mix", ProjectID: "proj", LatestRunID: "r2", Status: "completed", FirstMessageID: "ordinary", UpdatedAt: "2026-12-10T10:00:00Z"},
		}
		selMix, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", AttemptedRuns: atts199, Threads: &rowsMix}, "proj", "")
		if err != nil {
			t.Fatal(err)
		}
		enrichCount := 0
		for _, c := range append(append([]CandidateDecision{}, selMix.Selected...), selMix.Skipped...) {
			if c.NeedsRunTimestampCheck || c.NeedsScheduleOriginCheck {
				enrichCount++
			}
		}
		if enrichCount != 1 {
			t.Fatalf("R28 P2-01 mixed ordinary+V1 with 199 attempts must emit at most 1 enrichment request, got %d sel=%+v", enrichCount, selMix)
		}
		// With 200 checked runs, ordinary unconfirmed candidate MUST NOT request enrichment!
		chk200 := append(append([]AttemptedRunRef{}, atts199...), AttemptedRunRef{ProjectID: "proj", RootThreadID: "a-199", RunID: "r1"})
		selCap, err := SelectCandidates(loaded, st, T3ThreadListInput{ProjectID: "proj", CheckedRuns: chk200, Threads: &rowsMix}, "proj", "")
		if err != nil || selCap.SelectedCount != 0 || !selCap.PendingCycleComplete {
			t.Fatalf("R28 P2-01 200 checkedRuns must block ordinary unconfirmed enrichment: err=%v sel=%+v", err, selCap)
		}
		// 199 attempts + ordinary pending retry enriched to confirmed + --checked-run ord-pend|r1 MUST select ord-pend (not double-charged)!
		rowsOrdPend := []T3ThreadSummary{
			{ThreadID: "ord-pend", ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-10T10:00:00Z"},
			{ThreadID: "v1-mix", ProjectID: "proj", LatestRunID: "r2", Status: "completed", FirstMessageID: "ordinary", UpdatedAt: "2026-12-10T10:00:00Z"},
		}
		selPaid, err := SelectCandidates(loaded, st, T3ThreadListInput{
			ProjectID:     "proj",
			AttemptedRuns: atts199,
			CheckedRuns:   []AttemptedRunRef{{ProjectID: "proj", RootThreadID: "ord-pend", RunID: "r1"}},
			Threads:       &rowsOrdPend,
		}, "proj", "")
		if err != nil || selPaid.SelectedCount != 1 || selPaid.Selected[0].RootThreadID != "ord-pend" || !selPaid.PendingCycleComplete {
			t.Fatalf("R28 P2-01 confirmed ordinary pending in checkedRuns must be selected without double-charging (and v1-mix blocked): err=%v sel=%+v", err, selPaid)
		}
	}

	// 3. R28 P2-02: Nonzero --pending-offset MUST NOT defeat ready-pending priority over 201 late V1 fallbacks!
	{
		dir := t.TempDir()
		var v1Buf strings.Builder
		for i := range 201 {
			fmt.Fprintf(&v1Buf, `{"timestamp":"2026-12-10T09:00:00Z","threadId":"lf-%03d","efficiency":{"label":"highly_efficient","score":1,"category":"pass"},"testQuality":{"label":"well_tested","score":1,"category":"pass"}}`+"\n", i)
		}
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1Buf.String()), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir, "proj", false); err != nil {
			t.Fatal(err)
		}
		evFalse := false
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "ready-p", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evs, corr, _ := readLedgerEvents(dir, loaded)
		st := ComputeLedgerState(loaded, evs, corr, "proj", nil)
		rows := make([]T3ThreadSummary, 0, 202)
		for i := range 201 {
			rows = append(rows, T3ThreadSummary{ThreadID: fmt.Sprintf("lf-%03d", i), ProjectID: "proj", LatestRunID: "r2", Status: "completed", FirstMessageID: "ordinary", UpdatedAt: "2026-12-10T10:00:00Z"})
		}
		rows = append(rows, T3ThreadSummary{ThreadID: "ready-p", ProjectID: "proj", LatestRunID: "r1", Status: "completed", FirstMessageID: "ordinary", LastRunCompletedAt: "2026-12-11T10:00:00Z"})
		atts199 := make([]AttemptedRunRef, 0, 199)
		for i := range 199 {
			atts199 = append(atts199, AttemptedRunRef{ProjectID: "proj", RootThreadID: fmt.Sprintf("a-%03d", i), RunID: "r1"})
		}
		for _, off := range []int{0, 1, 200} {
			sel, serr := SelectCandidates(loaded, st, T3ThreadListInput{
				ProjectID: "proj", PendingOffset: off, AttemptedRuns: atts199, Threads: &rows,
			}, "proj", "")
			if serr != nil || sel.SelectedCount != 1 || sel.Selected[0].RootThreadID != "ready-p" {
				t.Fatalf("R28 P2-02 offset=%d must prioritize ready-p over late V1 fallbacks: err=%v sel=%+v", off, serr, sel)
			}
		}
	}

	// 4. R28 P2-03: Invalid multi-category finding_reopened, unrelated pr_merged while open PR exists, and mixed pre/post-merge taskKeys
	//    MUST be rejected atomically in BOTH replayIntegrityState (corrupt=1) AND ComputeLedgerState (zero mutation)!
	{
		dir := t.TempDir()
		pr1 := "https://example.invalid/org/repo/pull/1"
		pr2 := "https://example.invalid/org/repo/pull/2"
		for i := range 3 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "p", RootThreadID: fmt.Sprintf("a-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "alpha"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "p", RootThreadID: "b-0", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "beta"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "p", RootThreadID: "b-post", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T12:00:00Z", TaskFinishedAt: "2026-12-11T12:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "beta"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "p", Event: "pr_opened", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Categories: []string{"alpha"}, RefType: "pr", RefURL: pr1},
		}); err != nil {
			t.Fatal(err)
		}
		baseEvs, _, _ := readLedgerEvents(dir, loaded)
		origRaw, _ := os.ReadFile(filepath.Join(dir, eventsV2Name)) //nolint:gosec // temp ledger fixture

		badEvents := []struct {
			name string
			ev   LedgerEvent
		}{
			{"multi-cat-reopen", LedgerEvent{
				SchemaVersion: 2, Event: "finding_reopened", EventID: "evt-r28-bad-reopen",
				RecordedAt: "2026-12-11T11:00:00Z", ProjectID: "p", Source: "live",
				Finding: &LedgerFinding{Categories: []string{"alpha", "beta"}, RefType: "pr", RefURL: pr1},
			}},
			{"multi-cat-unrelated-merge", LedgerEvent{
				SchemaVersion: 2, Event: "pr_merged", EventID: "evt-r28-bad-merge2",
				RecordedAt: "2026-12-11T11:00:00Z", ProjectID: "p", Source: "live",
				Finding: &LedgerFinding{Categories: []string{"alpha", "beta"}, RefType: "pr", RefURL: pr2, MergedAt: "2026-12-11T11:00:00Z"},
			}},
			{"mixed-pre-post-merge-taskkeys", LedgerEvent{
				SchemaVersion: 2, Event: "pr_merged", EventID: "evt-r28-bad-mixed-tk",
				RecordedAt: "2026-12-11T13:00:00Z", ProjectID: "p", Source: "live",
				Finding: &LedgerFinding{Categories: []string{"beta"}, TaskKeys: []string{"p|b-0|r1", "p|b-post|r1"}, RefType: "pr", RefURL: pr2, MergedAt: "2026-12-11T11:00:00Z"},
			}},
		}
		for _, tc := range badEvents {
			dCopy := t.TempDir()
			hb, _ := marshalJSONNoEscape(tc.ev)
			_ = os.WriteFile(filepath.Join(dCopy, eventsV2Name), append(append([]byte{}, origRaw...), append(hb, '\n')...), 0o600)
			_, corrR, errR := readLedgerEvents(dCopy, loaded)
			if errR != nil || corrR != 1 {
				t.Fatalf("R28 P2-03 %s must be marked corrupt=1 on disk replay: err=%v corr=%d", tc.name, errR, corrR)
			}
			one := 1
			stDir := ComputeLedgerState(loaded, append(append([]LedgerEvent{}, baseEvs...), tc.ev), 0, "p", &one)
			if stDir.Findings["alpha"].Status != "pr_open" || stDir.Findings["beta"].Status != "observed" || stDir.Gate.ProposalAllowed || stDir.LastImprovementRef != pr1 {
				t.Fatalf("R28 P2-03 %s direct replay must not mutate state: alpha=%s beta=%s proposal=%v lastRef=%s",
					tc.name, stDir.Findings["alpha"].Status, stDir.Findings["beta"].Status, stDir.Gate.ProposalAllowed, stDir.LastImprovementRef)
			}
		}
	}

	// 5. R28 P2-07: Historical verification referencing an OLDER backfilled PR while active merge is legacy no-URL MUST fail replay integrity!
	{
		dir := t.TempDir()
		v1 := `{"timestamp":"2026-12-10T10:00:00Z","threadId":"leg-old","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"leg_cause"},"testQuality":{"label":"well_tested","score":1,"category":"pass"},"resolved":true}` + "\n"
		_ = os.WriteFile(filepath.Join(dir, v1ScoresName), []byte(v1), 0o600)
		if _, err := MigrateV1Ledger(loaded, dir, "p", false); err != nil {
			t.Fatal(err)
		}
		olderPR := "https://example.invalid/org/repo/pull/80"
		if _, _, err := RecordFindingTransition(loaded, dir, FindingInput{
			ProjectID: "p", Event: "pr_merged", RecordedAt: "2026-12-10T11:00:00Z",
			Finding: LedgerFinding{Categories: []string{"leg_cause"}, RefType: "pr", RefURL: olderPR, MergedAt: "2026-12-10T08:00:00Z"},
		}); err != nil {
			t.Fatal(err)
		}
		for i := range 20 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "p", RootThreadID: fmt.Sprintf("ok-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		badVer := LedgerEvent{
			SchemaVersion: 2, Event: "verification_completed", EventID: "evt-r28-p207-older-pr",
			RecordedAt: "2026-12-11T12:00:00Z", ProjectID: "p", Source: "live",
			Finding: &LedgerFinding{Categories: []string{"leg_cause"}, RefType: "pr", RefURL: olderPR},
		}
		orig, _ := os.ReadFile(filepath.Join(dir, eventsV2Name)) //nolint:gosec // temp ledger fixture
		hb, _ := marshalJSONNoEscape(badVer)
		_ = os.WriteFile(filepath.Join(dir, eventsV2Name), append(orig, append(hb, '\n')...), 0o600)
		_, corr, err := readLedgerEvents(dir, loaded)
		if err != nil || corr != 1 {
			t.Fatalf("R28 P2-07 historical verification referencing older PR over active legacy merge must fail replay integrity: err=%v corr=%d", err, corr)
		}
	}

	// 6. R28 P2-08: Valid sequences (late evidence_pending timestamp backfill -> pr_merged, AND pr_opened -> empty-ref finding_reopened -> pr_opened)
	//    MUST succeed on write AND replay with 0 corrupt lines!
	{
		// Subcase A: partial failure at 12:00 without finishedAt -> evidence_pending confirming 09:00 -> pr_merged at 10:00 with explicit taskKeys!
		dirA := t.TempDir()
		if _, _, err := RecordJudgeScores(loaded, dirA, JudgeInput{
			ProjectID: "p", RootThreadID: "late-ts", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T12:00:00Z",
			Judgments:  map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "late_cat"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evFalse := false
		if _, _, err := RecordJudgeScores(loaded, dirA, JudgeInput{
			ProjectID: "p", RootThreadID: "late-ts", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T13:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordFindingTransition(loaded, dirA, FindingInput{
			ProjectID: "p", Event: "pr_merged", RecordedAt: "2026-12-11T14:00:00Z",
			Finding: LedgerFinding{
				Categories: []string{"late_cat"},
				TaskKeys:   []string{"p|late-ts|r1"},
				RefType:    "pr",
				RefURL:     "https://example.invalid/org/repo/pull/208",
				MergedAt:   "2026-12-11T10:00:00Z",
			},
		}); err != nil {
			t.Fatalf("R28 P2-08A pr_merged after late evidence_pending timestamp confirmation failed: %v", err)
		}
		if _, corr, err := readLedgerEvents(dirA, loaded); err != nil || corr != 0 {
			t.Fatalf("R28 P2-08A replay must have 0 corrupt lines: err=%v corr=%d", err, corr)
		}

		// Subcase B: pr_opened PR 1 -> finding_reopened without explicit refUrl -> pr_opened PR 1 again!
		dirB := t.TempDir()
		pr1 := "https://example.invalid/org/repo/pull/209"
		if _, _, err := RecordJudgeScores(loaded, dirB, JudgeInput{
			ProjectID: "p", RootThreadID: "reopen-t", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "reopen_cat"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordFindingTransition(loaded, dirB, FindingInput{
			ProjectID: "p", Event: "pr_opened", RecordedAt: "2026-12-11T10:00:00Z",
			Finding: LedgerFinding{Categories: []string{"reopen_cat"}, RefType: "pr", RefURL: pr1},
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordFindingTransition(loaded, dirB, FindingInput{
			ProjectID: "p", Event: "finding_reopened", RecordedAt: "2026-12-11T11:00:00Z",
			Finding: LedgerFinding{Categories: []string{"reopen_cat"}},
		}); err != nil {
			t.Fatal(err)
		}
		if _, stReopen, err := RecordFindingTransition(loaded, dirB, FindingInput{
			ProjectID: "p", Event: "pr_opened", RecordedAt: "2026-12-11T12:00:00Z",
			Finding: LedgerFinding{Categories: []string{"reopen_cat"}, RefType: "pr", RefURL: pr1},
		}); err != nil || stReopen.Findings["reopen_cat"].Status != "pr_open" {
			t.Fatalf("R28 P2-08B re-opening PR 1 after empty-ref finding_reopened failed: err=%v finding=%+v", err, stReopen.Findings["reopen_cat"])
		}
		if _, corr, err := readLedgerEvents(dirB, loaded); err != nil || corr != 0 {
			t.Fatalf("R28 P2-08B replay must have 0 corrupt lines: err=%v corr=%d", err, corr)
		}
	}

	// 7. R28 P2-09: Removing a retired scorer from .factory/scorers/ MUST NOT reactivate its historical failures!
	{
		dir := t.TempDir()
		for i := range 3 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "p", RootThreadID: fmt.Sprintf("ret-%d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T09:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
				Judgments: map[string]JudgeScoreItem{
					"efficiency":   {Label: "highly_efficient", Category: "pass"},
					"test-quality": {Label: "missing_or_partial_coverage", Category: "retired_tests"},
				},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
		retiredRepo := copyFactorySpec(t)
		_ = os.RemoveAll(filepath.Join(retiredRepo, ".factory", "scorers", "test-quality"))
		fyPath := filepath.Join(retiredRepo, ".factory", "factory.yaml")
		fyRaw, _ := os.ReadFile(fyPath) //nolint:gosec // temp repo fixture
		_ = os.WriteFile(fyPath, []byte(strings.Replace(string(fyRaw), "    - test-quality\n", "", 1)), 0o600)
		loadedRetired, err := LoadAndValidateFactory(retiredRepo)
		if err != nil {
			t.Fatalf("R28 P2-09 retired-scorer repo must validate cleanly: %v", err)
		}
		if _, _, err := RecordJudgeScores(loadedRetired, dir, JudgeInput{
			ProjectID: "p", RootThreadID: "ret-new", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "highly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		evs, corr, err := readLedgerEvents(dir, loadedRetired)
		if err != nil || corr != 0 {
			t.Fatalf("R28 P2-09 historical scores from retired scorer must replay with 0 corrupt lines: err=%v corr=%d", err, corr)
		}
		one := 1
		stRet := ComputeLedgerState(loadedRetired, evs, corr, "p", &one)
		if stRet.Gate.ThresholdMet || stRet.Gate.ProposalAllowed {
			t.Fatalf("R28 P2-09 retired scorer failures must NOT trigger gate: gate=%+v", stRet.Gate)
		}
	}

	// 8. R28 P3-02: Scorer slug containing a colon (`team:tests`) MUST clear evidencePending once all active scorers complete!
	{
		colonRepo := copyFactorySpec(t)
		oldDir := filepath.Join(colonRepo, ".factory", "scorers", "test-quality")
		newDir := filepath.Join(colonRepo, ".factory", "scorers", "team:tests")
		if err := os.Rename(oldDir, newDir); err != nil {
			t.Fatal(err)
		}
		fyPath := filepath.Join(colonRepo, ".factory", "factory.yaml")
		fyRaw, _ := os.ReadFile(fyPath) //nolint:gosec // temp repo fixture
		_ = os.WriteFile(fyPath, []byte(strings.Replace(string(fyRaw), "    - test-quality\n", "    - team:tests\n", 1)), 0o600)
		loadedColon, err := LoadAndValidateFactory(colonRepo)
		if err != nil {
			t.Fatalf("R28 P3-02 colon scorer slug repo must validate cleanly: %v", err)
		}
		dir := t.TempDir()
		evFalse := false
		if _, _, err := RecordJudgeScores(loadedColon, dir, JudgeInput{
			ProjectID: "p", RootThreadID: "a", RunID: "r", Status: "completed",
			RecordedAt: "2026-12-11T09:00:00Z", EvidenceComplete: &evFalse,
		}, "rev", "drv", "mdl"); err != nil {
			t.Fatal(err)
		}
		if _, stDone, err := RecordJudgeScores(loadedColon, dir, JudgeInput{
			ProjectID: "p", RootThreadID: "a", RunID: "r", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{
				"efficiency": {Label: "highly_efficient", Category: "pass"},
				"team:tests": {Label: "well_tested", Category: "pass"},
			},
		}, "rev", "drv", "mdl"); err != nil || len(stDone.EvidencePending) != 0 {
			t.Fatalf("R28 P3-02 completing colon-named scorer must clear evidencePending: err=%v pending=%v", err, stDone.EvidencePending)
		}
	}

	// 9. R28 P3-03: DST-observing timeZone (e.g. America/New_York) MUST be rejected by check AND schedule-plan!
	{
		dstRepo := copyFactorySpec(t)
		fyPath := filepath.Join(dstRepo, ".factory", "factory.yaml")
		fyRaw, _ := os.ReadFile(fyPath) //nolint:gosec // temp repo fixture
		_ = os.WriteFile(fyPath, []byte(strings.Replace(string(fyRaw), "Asia/Shanghai", "America/New_York", 1)), 0o600)
		if _, err := LoadAndValidateFactory(dstRepo); err == nil || !strings.Contains(err.Error(), "daylight saving time") {
			t.Fatalf("R28 P3-03 DST timezone America/New_York must fail factory validation: err=%v", err)
		}
		nyLoc, _ := time.LoadLocation("America/New_York")
		if _, _, err := utcCronToLocalFixedTime("30 20 * * *", nyLoc); err == nil || !strings.Contains(err.Error(), "daylight saving time") {
			t.Fatalf("R28 P3-03 utcCronToLocalFixedTime must reject DST timezone America/New_York: err=%v", err)
		}
	}
}
