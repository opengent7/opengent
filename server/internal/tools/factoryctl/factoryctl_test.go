package main

import (
	"bytes"
	"encoding/json"
	"fmt"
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

	freshDir := filepath.Join(t.TempDir(), "fresh-ledger")
	freshRes, err := MigrateV1Ledger(loaded, freshDir, "proj-1", false)
	if err != nil {
		t.Fatalf("fresh machine migrate should succeed cleanly, got: %v", err)
	}
	if freshRes.Status != "no_v1_ledger" || freshRes.SourceRecords != 0 {
		t.Fatalf("expected no_v1_ledger, got %+v", freshRes)
	}

	badDir := filepath.Join(t.TempDir(), "bad-v1")
	_ = os.MkdirAll(badDir, 0o700)
	badV1 := `{"timestamp":"2026-12-11T16:33:00Z","threadId":"","efficiency":{"label":"mostly_inefficient","score":0.4,"category":"c1"},"testQuality":{"label":"well_tested","score":1.0,"category":"pass"},"resolved":true,"prUrl":"https://user:secretpass@github.com/opengent7/opengent/pull/1"}` + "\n"
	_ = os.WriteFile(filepath.Join(badDir, v1ScoresName), []byte(badV1), 0o600)
	if _, err := MigrateV1Ledger(loaded, badDir, "proj-1", true); err == nil {
		t.Fatalf("dry-run must reject missing threadId and credential URL")
	}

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

	if _, _, err := record("t3", "r1", "2026-12-12T03:05:00Z", "highly_efficient", "pass", false); err == nil {
		t.Fatalf("expected conflicting score for same task+rubric without supersede to fail")
	}
	ev3Replay, _, err := record("t3", "r1", "2026-12-12T03:06:00Z", "mostly_inefficient", "cause_a", false)
	if err != nil || ev3Replay.EventID != ev3.EventID {
		t.Fatalf("idempotent replay failed: err=%v id=%q want=%q", err, ev3Replay.EventID, ev3.EventID)
	}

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
	if _, _, err := record("brand-new-never-scored", "r1", "2026-12-12T03:08:00Z", "highly_efficient", "pass", true); err == nil {
		t.Fatalf("--supersede without prior task_scored event must be rejected")
	}

	for _, tid := range []string{"t1", "t2", "t3"} {
		_, st, err = record(tid, "r1", "2026-12-12T04:00:00Z", "highly_efficient", "pass", true)
		if err != nil {
			t.Fatalf("supersede %s: %v", tid, err)
		}
	}
	if st.Gate.Triggered || st.Gate.UnresolvedUniqueTasks != 0 || st.Metrics["efficiency"].RawPassed != 3 {
		t.Fatalf("after superseding all 3 tasks to passing, gate must clear: gate=%+v metrics=%+v", st.Gate, st.Metrics["efficiency"])
	}

	for i, tid := range []string{"f1", "f2", "f3"} {
		_, _, err = record(tid, "r1", "2026-12-12T05:0"+string(rune('0'+i))+":00Z", "mostly_inefficient", "cause_b", false)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID: "proj-1",
		Event:     "verification_completed",
		Finding:   LedgerFinding{Categories: []string{"cause_b"}},
	}); err == nil {
		t.Fatalf("verification_completed from observed must be rejected")
	}
	if _, _, err := RecordFindingTransition(loaded, ledgerDir, FindingInput{
		ProjectID: "proj-1",
		Event:     "pr_opened",
		Finding:   LedgerFinding{Categories: []string{"cause_b"}, RefType: "pr", RefURL: ""},
	}); err == nil {
		t.Fatalf("pr_opened with empty URL must be rejected")
	}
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

	_, st, err = record("f4", "r1", "2026-12-12T08:00:00Z", "mostly_inefficient", "cause_b", false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Findings["cause_b"].Status != "reopened" || st.Findings["cause_b"].UnresolvedCount != 1 {
		t.Fatalf("post-merge recurrence must reopen with 1 unresolved, got %+v", st.Findings["cause_b"])
	}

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

	badJSONDir := filepath.Join(t.TempDir(), "invalid-objs")
	_ = os.MkdirAll(badJSONDir, 0o700)
	_ = os.WriteFile(filepath.Join(badJSONDir, eventsV2Name), []byte("{}\nnull\n"), 0o600)
	evs, corrupt, err := readLedgerEvents(badJSONDir, loaded)
	if err != nil || len(evs) != 0 || corrupt != 2 {
		t.Fatalf("expected 0 valid events and 2 corrupt lines for {}/null, got evs=%d corrupt=%d err=%v", len(evs), corrupt, err)
	}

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

	lockDir := filepath.Join(t.TempDir(), "lock-perm")
	_ = os.MkdirAll(lockDir, 0o700)
	_ = os.WriteFile(filepath.Join(lockDir, lockFileName), nil, 0o644) //nolint:gosec // intentional loose mode fixture
	if err := withLedgerLock(lockDir, func(_ *os.Root) error { return nil }); err != nil {
		t.Fatalf("withLedgerLock: %v", err)
	}
	if info, err := os.Stat(filepath.Join(lockDir, lockFileName)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected lock file tightened to 0600, got %o (err=%v)", info.Mode().Perm(), err)
	}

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
	liveTasks[1].Schedule.Weekdays = []int{0, 1, 2, 3, 4, 5, 6}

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
	out.Reset()
	if err := run([]string{"report", "--repo", root, "--ledger-dir", t.TempDir(), "--new-tasks", "-2"}, strings.NewReader(""), &out); err == nil {
		t.Fatalf("report with --new-tasks -2 must return error")
	}
}

func TestRound21FinalRegressions(t *testing.T) {
	t.Parallel()
	repo := repoRootForTest(t)
	loaded, err := LoadAndValidateFactory(repo)
	if err != nil {
		t.Fatalf("load repo: %v", err)
	}
	canary := "R21CANARY987654321"
	signKey := "OPENGENT_AUTH__SIGNING_KEY"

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
		rawSimpleScore, _ := json.Marshal(JudgeInput{
			ProjectID: "proj", RootThreadID: "t-dup-b", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T10:00:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		})
		var dupBudgetOut bytes.Buffer
		if err := run([]string{"score-record", "--repo", repo, "--ledger-dir", d1, "--remaining-budget=0", "--remaining-budget=1", "--judge-driver", "drv", "--judge-model", "mdl"}, bytes.NewReader(rawSimpleScore), &dupBudgetOut); err == nil {
			t.Fatalf("P2-02 duplicate --remaining-budget must be rejected")
		}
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
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: tid, RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T10:05:00Z", TaskFinishedAt: "2026-12-11T10:00:00Z",
				Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_inefficient", Category: "self_cause"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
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
		rawCorrupt := `{"schemaVersion":2,"event":"task_scored","eventId":"evt-pipe-test-0001","recordedAt":"2026-12-11T10:00:00Z","projectId":"A","source":"live","task":{"rootThreadId":"B|thread","runId":"run","status":"completed"},"scores":{"efficiency":{"version":1,"rubricDigest":"d","label":"mostly_efficient","score":0.8,"passingScore":0.5,"passed":true,"applicable":true,"category":"pass"}},"evidenceComplete":true}` + "\n"
		_ = os.WriteFile(filepath.Join(dir, eventsV2Name), []byte(rawCorrupt), 0o600)
		evs, corr, _ := readLedgerEvents(dir, loaded)
		if len(evs) != 0 || corr != 1 {
			t.Fatalf("P2-06 replay must reject '|' delimiter inside identity components: evs=%d corr=%d", len(evs), corr)
		}
	}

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
		for i := range 20 {
			if _, _, err := RecordJudgeScores(loaded, dir, JudgeInput{
				ProjectID: "proj", RootThreadID: fmt.Sprintf("pre-pend-%02d", i), RunID: "r1", Status: "completed",
				RecordedAt: "2026-12-11T11:02:00Z",
				Judgments:  map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
			}, "rev", "drv", "mdl"); err != nil {
				t.Fatal(err)
			}
		}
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
		evBackfill, stBackfill, err := RecordJudgeScores(loaded, dir, JudgeInput{
			ProjectID: "proj", RootThreadID: "unconf-00", RunID: "r1", Status: "completed",
			RecordedAt: "2026-12-11T11:04:00Z", TaskFinishedAt: "2026-12-11T09:00:00Z",
			Judgments: map[string]JudgeScoreItem{"efficiency": {Label: "mostly_efficient", Category: "pass"}},
		}, "rev", "drv", "mdl")
		if err != nil || stBackfill.ScoredOpsDelta != 1 || evBackfill.Task.FinishedAt != "2026-12-11T09:00:00Z" {
			t.Fatalf("P2-07 backfill of missing taskFinishedAt must append updated event: err=%v delta=%d ev=%+v", err, stBackfill.ScoredOpsDelta, evBackfill)
		}
	}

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

func TestValidateResultReviewContract(t *testing.T) {
	t.Parallel()
	repo := repoRootForTest(t)

	validPayloads := []struct {
		name string
		body string
	}{
		{
			name: "legacy single review without reviewMode",
			body: `{"stage":"review","reviewedRevision":"e2906517","verdict":"approved","findings":[]}`,
		},
		{
			name: "legacy single review without reviewMode permits historical should_fix",
			body: `{"stage":"review","reviewedRevision":"e2906517","verdict":"approved","findings":[{"severity":"should_fix","category":"legacy","evidence":"x","requiredAction":"y"}]}`,
		},
		{
			name: "legacy review without reviewMode preserves historical multi-name reviewer model compatibility",
			body: `{"stage":"review","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"deepseek-r1-distill-llama-70b","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[legacy](t3-thread://v2/env/l1)"}],"findings":[]}`,
		},
		{
			name: "legacy review without reviewMode preserves historical bracketed model and threadLink compatibility",
			body: `{"stage":"review","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"deepseek-r1[llama-70b]","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[legacy-a](t3-thread://v2/env/l1)"},{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[legacy-b](t3-thread://v2/env/l1)"}],"findings":[]}`,
		},
		{
			name: "single GPT review bound to revision with threadLink",
			body: `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"codex/gpt-6.3-astra","providerInstanceId":"codex","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[codex](t3-thread://v2/env/x1)"}],"findings":[]}`,
		},
		{
			name: "single GPT review with auto routing alias and context suffix",
			body: `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra[medium/200k]","providerInstanceId":"codex","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[codex](t3-thread://v2/env/x1)"}],"findings":[]}`,
		},
		{
			name: "single GPT review with display-name alias",
			body: `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"GPT-6.3 Astra","providerInstanceId":"codex","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[codex](t3-thread://v2/env/x1)"}],"findings":[]}`,
		},
		{
			name: "single GPT review requesting changes with should_fix finding",
			body: `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"changes_requested","reviewers":[{"model":"auto/gpt-6.3-astra","providerInstanceId":"codex","reviewedRevision":"e2906517","verdict":"changes_requested","threadLink":"[codex](t3-thread://v2/env/x1)"}],"findings":[{"severity":"should_fix","category":"contract","evidence":"x","requiredAction":"fix"}]}`,
		},
		{
			name: "dual review with Gemini and Codex/GPT (Claude not required)",
			body: `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","providerInstanceId":"antigravity","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[gemini](t3-thread://v2/env/g1)"},{"model":"auto/gpt-6.3-astra","providerInstanceId":"codex","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[codex](t3-thread://v2/env/x1)"}],"findings":[]}`,
		},
		{
			name: "dual review with Claude and Codex/GPT remains valid",
			body: `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"claude-opus-5-5","providerInstanceId":"claudeAgent","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[claude](t3-thread://v2/env/c1)"},{"model":"auto/gpt-6.3-astra","providerInstanceId":"codex","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[codex](t3-thread://v2/env/x1)"}],"findings":[]}`,
		},
		{
			name: "dual review with slash inside bracketed context suffix",
			body: `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"google/gemini-4-neon[1m/200k]","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[gemini](t3-thread://v2/env/g1)"},{"model":"auto/gpt-6.3-astra[medium/200k]","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[codex](t3-thread://v2/env/x1)"}],"findings":[]}`,
		},
	}
	for _, tc := range validPayloads {
		var out bytes.Buffer
		if err := run([]string{"validate-result", "--repo", repo, "--input", "-"}, strings.NewReader(tc.body), &out); err != nil {
			t.Fatalf("%s must pass validate-result: %v", tc.name, err)
		}
	}

	invalidPayloads := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name: "empty reviewers array",
			body: `{"stage":"review","reviewedRevision":"e2906517","verdict":"approved","reviewers":[],"findings":[]}`,
		},
		{
			name: "legacy review without reviewMode still rejects blocker on approved",
			body: `{"stage":"review","reviewedRevision":"e2906517","verdict":"approved","findings":[{"severity":"blocker","category":"sec","evidence":"x","requiredAction":"fix"}]}`,
		},
		{
			name: "single review missing reviewers",
			body: `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","findings":[]}`,
		},
		{
			name: "single review with 2 reviewers",
			body: `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"},{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[g1](t3-thread://v2/env/g1)"}],"findings":[]}`,
		},
		{
			name:    "single review substituted with Claude instead of configured GPT",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"claude-opus-5-5","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[c1](t3-thread://v2/env/c1)"}],"findings":[]}`,
			wantErr: "requires configured reviewer model",
		},
		{
			name:    "single review substituted with Gemini instead of configured GPT",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[g1](t3-thread://v2/env/g1)"}],"findings":[]}`,
			wantErr: "requires configured reviewer model",
		},
		{
			name:    "single review substituted with different GPT version",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.2-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
			wantErr: "requires configured reviewer model",
		},
		{
			name:    "single review substituted with colliding major version gpt-63-astra",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gpt-63-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
			wantErr: "requires configured reviewer model",
		},
		{
			name:    "single review substituted with unknown model",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"unknown-model-v1","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[u1](t3-thread://v2/env/u1)"}],"findings":[]}`,
			wantErr: "requires configured reviewer model",
		},
		{
			name:    "single review with non-alphanumeric normalized model",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/---[1m]","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
			wantErr: "must contain alphanumeric model identifier",
		},
		{
			name:    "single review with trailing model path after bracketed qualifier",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gpt-6.3-astra[medium]/claude-opus-5-5","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
			wantErr: "malformed bracketed model qualifier",
		},
		{
			name:    "single review with trailing model suffix after bracketed qualifier",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gpt-6.3-astra[200k]-gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
			wantErr: "malformed bracketed model qualifier",
		},
		{
			name:    "single review with unclosed bracketed qualifier",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gpt-6.3-astra[unclosed","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
			wantErr: "malformed bracketed model qualifier",
		},
		{
			name:    "single review with nested bracketed qualifier",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gpt-6.3-astra[[1m]]","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
			wantErr: "malformed bracketed model qualifier",
		},
		{
			name:    "single review with model family smuggled inside bracketed qualifier",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gpt-6.3-astra[claude-opus-5-5]","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
			wantErr: "model family name inside bracketed qualifier",
		},
		{
			name:    "dual review with trailing model after bracketed qualifier",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gpt-6.3-astra[medium]/claude-opus-5-5","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"},{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[g1](t3-thread://v2/env/g1)"}],"findings":[]}`,
			wantErr: "malformed bracketed model qualifier",
		},
		{
			name: "single review approved while reviewer requested changes",
			body: `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"changes_requested","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
		},
		{
			name: "single review approved with unresolved should_fix finding",
			body: `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[{"severity":"should_fix","category":"contract","evidence":"x","requiredAction":"fix"}]}`,
		},
		{
			name:    "whitespace-only reviewedRevision",
			body:    `{"stage":"review","reviewedRevision":"       ","verdict":"approved","findings":[]}`,
			wantErr: "non-whitespace",
		},
		{
			name:    "whitespace-only reviewer threadLink",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"   "}],"findings":[]}`,
			wantErr: "threadLink must not be blank",
		},
		{
			name:    "duplicate reviewer threadLink",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[same](t3-thread://v2/env/s1)"},{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":" [same](t3-thread://v2/env/s1) "}],"findings":[]}`,
			wantErr: "duplicate reviewer threadLink",
		},
		{
			name:    "duplicate reviewer threadLink URI with different Markdown labels",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[Gemini](t3-thread://v2/env/s1)"},{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[GPT](t3-thread://v2/env/s1)"}],"findings":[]}`,
			wantErr: "duplicate reviewer threadLink",
		},
		{
			name:    "duplicate reviewer threadLink URI with title containing ](",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[Gemini](t3-thread://v2/env/s1 \"review ](copy)\")"},{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[GPT](t3-thread://v2/env/s1)"}],"findings":[]}`,
			wantErr: "duplicate reviewer threadLink",
		},
		{
			name:    "duplicate reviewer threadLink mixing angle-bracketed Markdown URI and plain URI",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[Fix [v2]](<t3-thread://v2/env/s1> \"review ](copy)\")"},{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"t3-thread://v2/env/s1"}],"findings":[]}`,
			wantErr: "duplicate reviewer threadLink",
		},
		{
			name:    "duplicate reviewer threadLink mixing standalone angle-bracket autolink and plain URI",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"<t3-thread://v2/env/s1>"},{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"t3-thread://v2/env/s1"}],"findings":[]}`,
			wantErr: "duplicate reviewer threadLink",
		},
		{
			name:    "duplicate reviewer threadLink mixing standalone angle-bracket autolink and Markdown link",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"<t3-thread://v2/env/s1>"},{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[GPT](t3-thread://v2/env/s1)"}],"findings":[]}`,
			wantErr: "duplicate reviewer threadLink",
		},
		{
			name:    "blank standalone angle-bracket reviewer threadLink",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"<   >"}],"findings":[]}`,
			wantErr: "threadLink must not be blank",
		},
		{
			name:    "nested standalone angle-bracket reviewer threadLink in single mode",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"<<t3-thread://v2/env/s1>>"}],"findings":[]}`,
			wantErr: "threadLink must not be blank",
		},
		{
			name:    "nested standalone angle-bracket reviewer threadLink in dual mode",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"<<t3-thread://v2/env/s1>>"},{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"t3-thread://v2/env/s1"}],"findings":[]}`,
			wantErr: "threadLink must not be blank",
		},
		{
			name:    "unclosed standalone angle-bracket reviewer threadLink",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"<t3-thread://v2/env/s1"}],"findings":[]}`,
			wantErr: "threadLink must not be blank",
		},
		{
			name:    "unmatched closing angle bracket in Markdown reviewer threadLink (single mode)",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[GPT](>)"}],"findings":[]}`,
			wantErr: "threadLink must not be blank",
		},
		{
			name:    "trailing closing angle bracket in Markdown reviewer threadLink (dual mode)",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[Gemini](t3-thread://v2/env/s1>)"},{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"t3-thread://v2/env/s1"}],"findings":[]}`,
			wantErr: "threadLink must not be blank",
		},
		{
			name:    "blank target inside Markdown reviewer threadLink",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[GPT](   )"}],"findings":[]}`,
			wantErr: "threadLink must not be blank",
		},
		{
			name:    "hybrid model string claiming both families",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"claude-gpt-hybrid","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[c1](t3-thread://v2/env/c1)"},{"model":"gemini-4-carbon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[g1](t3-thread://v2/env/g1)"}],"findings":[]}`,
			wantErr: "multiple reviewer families",
		},
		{
			name:    "three-entry dual review containing duplicate canonical model",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon[1m/200k]","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[g1](t3-thread://v2/env/g1)"},{"model":"google/Gemini 4 Neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[g2](t3-thread://v2/env/g2)"},{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
			wantErr: "duplicate canonical reviewer model",
		},
		{
			name: "dual review with single reviewer",
			body: `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
		},
		{
			name: "dual review missing threadLink",
			body: `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved"},{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved"}],"findings":[]}`,
		},
		{
			name:    "dual review with punctuation/spacing alias of same model",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"claude-opus-5-5","providerInstanceId":"claudeAgent","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[c1](t3-thread://v2/env/c1)"},{"model":"Claude Opus 5.5","providerInstanceId":"antigravity","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[c2](t3-thread://v2/env/c2)"}],"findings":[]}`,
			wantErr: "distinct reviewer models",
		},
		{
			name:    "dual review with provider-prefix alias of same model",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"},{"model":"gpt-6.3-astra[1m]","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x2](t3-thread://v2/env/x2)"}],"findings":[]}`,
			wantErr: "distinct reviewer models",
		},
		{
			name:    "dual review with unrecognized unknown models",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"unknown-model-v1","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[u1](t3-thread://v2/env/u1)"},{"model":"unknown-model-v2","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[u2](t3-thread://v2/env/u2)"}],"findings":[]}`,
			wantErr: "recognized reviewer model families",
		},
		{
			name:    "dual review with short unrecognized strings",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"a","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[a1](t3-thread://v2/env/a1)"},{"model":"b","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[b1](t3-thread://v2/env/b1)"}],"findings":[]}`,
			wantErr: "recognized reviewer model families",
		},
		{
			name:    "dual review with non-boundary substring spoof notgpt",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"notgpt","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[n1](t3-thread://v2/env/n1)"},{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[g1](t3-thread://v2/env/g1)"}],"findings":[]}`,
			wantErr: "recognized reviewer model families",
		},
		{
			name:    "dual review with non-boundary substring spoof myastra",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"myastra-1","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[m1](t3-thread://v2/env/m1)"},{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[g1](t3-thread://v2/env/g1)"}],"findings":[]}`,
			wantErr: "recognized reviewer model families",
		},
		{
			name:    "dual review with two distinct OpenAI/GPT models from same family",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"},{"model":"auto/gpt-6.2-sol","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x2](t3-thread://v2/env/x2)"}],"findings":[]}`,
			wantErr: "at least 2 distinct model families",
		},
		{
			name:    "dual review with two distinct Gemini models from same family",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[g1](t3-thread://v2/env/g1)"},{"model":"gemini-4-carbon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[g2](t3-thread://v2/env/g2)"}],"findings":[]}`,
			wantErr: "at least 2 distinct model families",
		},
		{
			name:    "dual review with mismatched reviewer revision",
			body:    `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[g1](t3-thread://v2/env/g1)"},{"model":"auto/gpt-6.3-astra","reviewedRevision":"deadbeef","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
			wantErr: "does not match top-level reviewedRevision",
		},
		{
			name:    "single review with mismatched reviewer revision",
			body:    `{"stage":"review","reviewMode":"single","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"auto/gpt-6.3-astra","reviewedRevision":"deadbeef","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
			wantErr: "does not match top-level reviewedRevision",
		},
		{
			name: "dual review approved while one reviewer requested changes",
			body: `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[g1](t3-thread://v2/env/g1)"},{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"changes_requested","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[]}`,
		},
		{
			name: "dual review approved with unresolved should_fix finding",
			body: `{"stage":"review","reviewMode":"dual","reviewedRevision":"e2906517","verdict":"approved","reviewers":[{"model":"gemini-4-neon","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[g1](t3-thread://v2/env/g1)"},{"model":"auto/gpt-6.3-astra","reviewedRevision":"e2906517","verdict":"approved","threadLink":"[x1](t3-thread://v2/env/x1)"}],"findings":[{"severity":"should_fix","category":"contract","evidence":"x","requiredAction":"fix"}]}`,
		},
	}
	for _, tc := range invalidPayloads {
		var out bytes.Buffer
		err := run([]string{"validate-result", "--repo", repo, "--input", "-"}, strings.NewReader(tc.body), &out)
		if err == nil {
			t.Fatalf("%s must be rejected by validate-result", tc.name)
		}
		if tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr) {
			t.Fatalf("%s error = %q, want substring %q", tc.name, err.Error(), tc.wantErr)
		}
	}
}
