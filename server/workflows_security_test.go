package server_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestSecurityWorkflowCodeQLPushScopeAndGoBuildCache(t *testing.T) {
	path := filepath.Join("..", ".github", "workflows", "security.yml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc workflowDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal security.yml: %v", err)
	}

	changesJob, ok := doc.Jobs["changes"]
	if !ok {
		t.Fatal("security.yml missing changes job")
	}
	if _, ok := changesJob.Outputs["cache_week"]; ok {
		t.Error("security.yml changes job must not export obsolete cache_week output")
	}

	hasPushCheckout := false
	hasPushAndPRFilter := false
	hasScheduleFallback := false
	hasManualGoMatrix := false
	for _, step := range changesJob.Steps {
		if strings.HasPrefix(step.Uses, "actions/checkout@") && strings.Contains(step.If, "github.event_name == 'push'") {
			if fd := strings.TrimSpace(strings.ReplaceAll(fmt.Sprintf("%v", step.With["fetch-depth"]), "'", "")); fd == "0" {
				hasPushCheckout = true
			}
		}
		if strings.HasPrefix(step.Uses, "dorny/paths-filter@") &&
			strings.Contains(step.If, "github.event_name == 'pull_request'") &&
			strings.Contains(step.If, "github.event_name == 'push'") {
			hasPushAndPRFilter = true
		}
		if step.ID == "matrix" &&
			strings.Contains(step.Run, `if [ "$EVENT_NAME" != "pull_request" ] && [ "$EVENT_NAME" != "push" ]; then`) {
			hasScheduleFallback = true
		}
		if step.ID == "matrix" && strings.Contains(step.Run, `{language: "go", "build-mode": "manual"}`) {
			hasManualGoMatrix = true
		}
	}
	if !hasPushCheckout {
		t.Error("security.yml changes job must checkout with fetch-depth: 0 on push events for dorny/paths-filter")
	}
	if !hasPushAndPRFilter {
		t.Error("security.yml changes job must run dorny/paths-filter on both pull_request and push events")
	}
	if !hasScheduleFallback {
		t.Error("security.yml changes matrix step must fall back to all 4 languages on non-PR/non-push events (e.g. schedule)")
	}
	if !hasManualGoMatrix {
		t.Error("security.yml changes matrix must configure Go CodeQL with build-mode: manual")
	}

	codeqlJob, ok := doc.Jobs["codeql"]
	if !ok {
		t.Fatal("security.yml missing codeql job")
	}

	initIdx := -1
	buildIdx := -1
	analyzeIdx := -1
	for idx, step := range codeqlJob.Steps {
		if strings.HasPrefix(step.Uses, "actions/cache/restore@") && strings.Contains(step.If, "matrix.language == 'go'") {
			if p, _ := step.With["path"].(string); strings.TrimSpace(p) == "~/.cache/go-build" {
				t.Error("security.yml codeql must not restore ~/.cache/go-build under build-mode: manual")
			}
		}
		if strings.HasPrefix(step.Uses, "actions/cache/save@") {
			t.Error("security.yml codeql must not save duplicate build caches")
		}
		if strings.HasPrefix(step.Uses, "github/codeql-action/init@") {
			initIdx = idx
			if bm := fmt.Sprintf("%v", step.With["build-mode"]); !strings.Contains(bm, "matrix.build-mode") {
				t.Errorf("security.yml codeql init must wire build-mode to matrix.build-mode, got %q", bm)
			}
		}
		if strings.Contains(step.If, "matrix.language == 'go'") && strings.Contains(step.Run, "go build -mod=readonly") {
			buildIdx = idx
			for _, want := range []string{
				"unset GOCACHEPROG",
				"export GOENV=off",
				`export GOCACHE="$tmp_gocache"`,
				"(cd server && go build -mod=readonly ./...)",
				"(cd sdk/go && go build -mod=readonly ./...)",
				"(cd evals/fleet-failures && go build -o /dev/null ./go_ast_check.go)",
			} {
				if !strings.Contains(step.Run, want) {
					t.Errorf("security.yml manual Go CodeQL build step missing %q", want)
				}
			}
		}
		if strings.HasPrefix(step.Uses, "github/codeql-action/analyze@") {
			analyzeIdx = idx
			if v, ok := step.With["upload-database"].(bool); !ok || v {
				t.Error("security.yml codeql analyze step must set upload-database: false")
			}
			if rawUpload, hasUpload := step.With["upload"]; hasUpload {
				if u := fmt.Sprintf("%v", rawUpload); u != "always" {
					t.Errorf("security.yml codeql analyze must keep SARIF upload enabled (default or always), got %q", u)
				}
			}
		}
	}
	if initIdx < 0 || buildIdx < 0 || analyzeIdx < 0 {
		t.Fatalf("security.yml codeql missing required steps: init=%d build=%d analyze=%d", initIdx, buildIdx, analyzeIdx)
	}
	if initIdx >= buildIdx || buildIdx >= analyzeIdx {
		t.Errorf("security.yml codeql step order must be init < manual-build < analyze, got init=%d build=%d analyze=%d", initIdx, buildIdx, analyzeIdx)
	}

	weeklyPath := filepath.Join("..", ".github", "workflows", "harness-weekly.yml")
	weeklyRaw, err := os.ReadFile(weeklyPath)
	if err != nil {
		t.Fatalf("read %s: %v", weeklyPath, err)
	}
	var weeklyDoc workflowDoc
	if err := yaml.Unmarshal(weeklyRaw, &weeklyDoc); err != nil {
		t.Fatalf("unmarshal harness-weekly.yml: %v", err)
	}
	for _, jobName := range []string{"harness-audit", "fault-models", "fuzz-sweep", "deadcode-report"} {
		job, exists := weeklyDoc.Jobs[jobName]
		if !exists {
			t.Errorf("harness-weekly.yml missing parallel job %q", jobName)
			continue
		}
		hasCacheFalse := false
		hasGoModCache := false
		hasReadOnlyBuildRestore := false
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Uses, "actions/setup-go@") {
				if v, ok := step.With["cache"].(bool); ok && !v {
					hasCacheFalse = true
				}
			}
			if strings.HasPrefix(step.Uses, "actions/cache@") {
				if p, _ := step.With["path"].(string); strings.TrimSpace(p) == "~/go/pkg/mod" {
					hasGoModCache = true
				}
			}
			if strings.HasPrefix(step.Uses, "actions/cache/restore@") {
				if p, _ := step.With["path"].(string); strings.TrimSpace(p) == "~/.cache/go-build" {
					hasReadOnlyBuildRestore = true
				}
			}
			if strings.HasPrefix(step.Uses, "actions/cache/save@") {
				t.Errorf("harness-weekly.yml job %s must reuse Go build caches read-only", jobName)
			}
		}
		if !hasCacheFalse {
			t.Errorf("harness-weekly.yml job %s must set cache: false on actions/setup-go", jobName)
		}
		if !hasGoModCache {
			t.Errorf("harness-weekly.yml job %s must share ~/go/pkg/mod cache", jobName)
		}
		if !hasReadOnlyBuildRestore {
			t.Errorf("harness-weekly.yml job %s must restore read-only ~/.cache/go-build", jobName)
		}
	}

	auditJob := weeklyDoc.Jobs["harness-audit"]
	hasNode26 := false
	hasAuditCommands := false
	for _, step := range auditJob.Steps {
		if strings.HasPrefix(step.Uses, "actions/setup-node@") {
			if nv := fmt.Sprintf("%v", step.With["node-version"]); nv == "26" {
				hasNode26 = true
			}
		}
		if strings.Contains(step.Run, "node --test scripts/harness-audit.test.mjs") &&
			strings.Contains(step.Run, "make harness-fast") &&
			strings.Contains(step.Run, "make harness-inventory") {
			hasAuditCommands = true
		}
	}
	if !hasNode26 {
		t.Error("harness-weekly.yml harness-audit must configure actions/setup-node with node-version 26")
	}
	if !hasAuditCommands {
		t.Error("harness-weekly.yml harness-audit must run harness-audit.test.mjs, make harness-fast, and make harness-inventory")
	}

	faultText := fmt.Sprintf("%v", weeklyDoc.Jobs["fault-models"].Steps)
	for _, want := range []string{
		"TestLifecycleDrainToStopFencingModel",
		"TestTunnelSessionHandoffFaultModel",
		"TestModelGatewayAttemptLedgerDifferentialModel",
		"go test -race -count=1",
	} {
		if !strings.Contains(faultText, want) {
			t.Errorf("harness-weekly.yml fault-models missing %q", want)
		}
	}

	fuzzStepOK := false
	for _, step := range weeklyDoc.Jobs["fuzz-sweep"].Steps {
		if strings.Contains(step.Run, `FUZZTIME="$FUZZTIME" make fuzz`) && step.Env["FUZZ_JOBS"] == "2" {
			fuzzStepOK = true
		}
	}
	if !fuzzStepOK {
		t.Error("harness-weekly.yml fuzz-sweep step must set env FUZZ_JOBS=2 and run make fuzz")
	}

	var weeklyRawDoc struct {
		Jobs map[string]struct {
			Steps []struct {
				Run             string `yaml:"run"`
				ContinueOnError bool   `yaml:"continue-on-error"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(weeklyRaw, &weeklyRawDoc); err != nil {
		t.Fatalf("unmarshal harness-weekly.yml steps: %v", err)
	}
	deadcodeFound := false
	for _, step := range weeklyRawDoc.Jobs["deadcode-report"].Steps {
		if strings.Contains(step.Run, "make harness-deadcode") {
			deadcodeFound = true
			if !step.ContinueOnError {
				t.Error("harness-weekly.yml deadcode-report make harness-deadcode step must set continue-on-error: true")
			}
		}
	}
	if !deadcodeFound {
		t.Error("harness-weekly.yml deadcode-report must run make harness-deadcode")
	}
}

func TestGoFuzzScriptRejectsInvalidJobsAndTerminatesWorkersOnSignal(t *testing.T) {
	scriptPath, err := filepath.Abs(filepath.Join("..", "scripts", "go-fuzz.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"0", "-1", "abc", "1000", "9223372036854775808"} {
		cmd := exec.Command("bash", scriptPath, "1s") //nolint:gosec // test invokes repo script directly
		cmd.Env = append(os.Environ(), "FUZZ_JOBS="+bad)
		out, runErr := cmd.CombinedOutput()
		var exitErr *exec.ExitError
		if runErr == nil {
			t.Fatalf("FUZZ_JOBS=%s unexpectedly succeeded: %s", bad, out)
		}
		if !strings.Contains(string(out), "invalid FUZZ_JOBS") {
			t.Errorf("FUZZ_JOBS=%s expected invalid FUZZ_JOBS error, got: %s", bad, out)
		}
		if ok := strings.Contains(runErr.Error(), "exit status 2"); !ok {
			if e, isExit := runErr.(*exec.ExitError); isExit {
				exitErr = e
			}
			t.Errorf("FUZZ_JOBS=%s expected exit status 2, got err=%v exitErr=%v", bad, runErr, exitErr)
		}
	}

	for _, tc := range []struct {
		name        string
		mockCPUs    string
		fuzzJobs    string
		wantWorkers int
	}{
		{name: "single-worker-capped-by-1-cpu", mockCPUs: "1", fuzzJobs: "2", wantWorkers: 1},
		{name: "two-parallel-workers", mockCPUs: "4", fuzzJobs: "2", wantWorkers: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			pidFile := filepath.Join(tmpDir, "workers.pids")
			fakeGo := filepath.Join(tmpDir, "go")
			fakeGoSrc := fmt.Sprintf("#!/usr/bin/env bash\necho $$ >> %q\nexec sleep 30\n", pidFile)
			if err := os.WriteFile(fakeGo, []byte(fakeGoSrc), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(fakeGo, 0o700); err != nil { //nolint:gosec // executable mock binary in temp dir
				t.Fatal(err)
			}
			fakeNproc := filepath.Join(tmpDir, "nproc")
			if err := os.WriteFile(fakeNproc, []byte("#!/usr/bin/env bash\necho "+tc.mockCPUs+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(fakeNproc, 0o700); err != nil { //nolint:gosec // executable mock binary in temp dir
				t.Fatal(err)
			}

			cmd := exec.Command("bash", scriptPath, "1s") //nolint:gosec // test invokes repo script directly
			cmd.Env = append(os.Environ(),
				"FUZZ_JOBS="+tc.fuzzJobs,
				"PATH="+tmpDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			)
			if err := cmd.Start(); err != nil {
				t.Fatalf("start go-fuzz.sh: %v", err)
			}

			deadline := time.Now().Add(5 * time.Second)
			var workerPIDs []int
			for time.Now().Before(deadline) {
				raw, rerr := os.ReadFile(pidFile) //nolint:gosec // test temp file
				if rerr == nil {
					lines := strings.Fields(string(raw))
					if len(lines) >= tc.wantWorkers {
						for _, line := range lines {
							var pid int
							if _, serr := fmt.Sscanf(line, "%d", &pid); serr == nil && pid > 0 {
								workerPIDs = append(workerPIDs, pid)
							}
						}
						break
					}
				}
				time.Sleep(25 * time.Millisecond)
			}
			if len(workerPIDs) < tc.wantWorkers {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Fatalf("expected %d mock fuzz workers to start, got %v", tc.wantWorkers, workerPIDs)
			}

			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatalf("signal SIGTERM: %v", err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			var waitErr error
			select {
			case waitErr = <-done:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				t.Fatal("go-fuzz.sh did not exit promptly after SIGTERM")
			}
			var exitErr *exec.ExitError
			if waitErr == nil || !strings.Contains(waitErr.Error(), "exit status 143") {
				if e, ok := waitErr.(*exec.ExitError); ok {
					exitErr = e
				}
				t.Errorf("expected exit status 143 on SIGTERM, got err=%v exitErr=%v", waitErr, exitErr)
			}

			checkDeadline := time.Now().Add(2 * time.Second)
			for _, pid := range workerPIDs {
				for {
					err := syscall.Kill(pid, 0)
					if err != nil {
						break
					}
					if time.Now().After(checkDeadline) {
						_ = syscall.Kill(pid, syscall.SIGKILL)
						t.Errorf("worker PID %d survived after parent go-fuzz.sh received SIGTERM", pid)
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
			}
		})
	}
}
