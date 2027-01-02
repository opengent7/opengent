package server_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// external: GitHub Actions context availability rules per official GitHub Actions documentation.
// https://docs.github.com/en/actions/writing-workflows/choosing-what-your-workflow-does/accessing-contextual-information-about-workflow-runs
var (
	jobIfAllowedContexts  = []string{"github", "needs", "vars", "inputs"}
	stepIfAllowedContexts = []string{"github", "needs", "strategy", "matrix", "job", "runner", "env", "vars", "steps", "inputs"}
	allKnownContexts      = []string{"github", "needs", "strategy", "matrix", "job", "jobs", "runner", "env", "vars", "secrets", "steps", "inputs"}

	ghaBuiltinFuncs = map[string]bool{
		"contains": true, "startsWith": true, "endsWith": true, "format": true,
		"join": true, "toJSON": true, "fromJSON": true, "hashFiles": true,
		"success": true, "always": true, "cancelled": true, "failure": true,
		"true": true, "false": true, "null": true,
	}

	identChainRe = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_-]*(?:\.[A-Za-z_][A-Za-z0-9_-]*)*`)
)

func TestGitHubWorkflowsStaticValidity(t *testing.T) {
	workflowDir := filepath.Join("..", ".github", "workflows")
	entries, err := os.ReadDir(workflowDir)
	if err != nil {
		t.Fatalf("read workflows directory %s: %v", workflowDir, err)
	}
	checked := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := filepath.Ext(entry.Name())
		if ext != ".yml" && ext != ".yaml" {
			continue
		}
		checked++
		path := filepath.Join(workflowDir, entry.Name())
		t.Run(entry.Name(), func(t *testing.T) {
			raw, rerr := os.ReadFile(path)
			if rerr != nil {
				t.Fatalf("read %s: %v", path, rerr)
			}
			if verrs := validateWorkflowYAML(entry.Name(), raw); len(verrs) > 0 {
				for _, verr := range verrs {
					t.Error(verr)
				}
			}
		})
	}
	if checked == 0 {
		t.Fatalf("no workflow files found in %s", workflowDir)
	}
}

func TestCIWorkflowComputeAndRoutingInvariants(t *testing.T) {
	path := filepath.Join("..", ".github", "workflows", "ci.yml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc workflowDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal ci.yml: %v", err)
	}

	changesJob, ok := doc.Jobs["changes"]
	if !ok {
		t.Fatal("ci.yml missing changes job")
	}
	if _, ok := changesJob.Outputs["go-contracts"]; !ok {
		t.Error("changes job must expose go-contracts output")
	}
	if _, ok := changesJob.Outputs["cache-week"]; !ok {
		t.Error("changes job must expose cache-week output for bounded weekly Go build caches")
	}
	for _, outKey := range []string{"go-heavy", "web-full", "race-shards", "race-shard-count", "web-test-shards", "web-test-shard-count"} {
		if _, ok := changesJob.Outputs[outKey]; !ok {
			t.Errorf("changes job must expose %q output for PR/main tiered sharding", outKey)
		}
	}

	var filtersRaw string
	for _, step := range changesJob.Steps {
		if strings.HasPrefix(step.Uses, "dorny/paths-filter@") {
			if s, ok := step.With["filters"].(string); ok {
				filtersRaw = s
			}
		}
	}
	if filtersRaw == "" {
		t.Fatal("changes job missing dorny/paths-filter filters")
	}
	var filters map[string]any
	if err := yaml.Unmarshal([]byte(filtersRaw), &filters); err != nil {
		t.Fatalf("unmarshal paths-filter filters: %v", err)
	}
	goFilterText := fmt.Sprintf("%v", filters["go"])
	if !strings.Contains(goFilterText, "runtime/bin/**") {
		t.Error(`go filter must retain "runtime/bin/**" because Go integration and adapter tests execute runtime/bin/*`)
	}
	for _, nonGoPath := range []string{"docs/runtime/**", "docs/design/**", "admin-web/src/i18n/locales/**", ".github/workflows/images.yml"} {
		if strings.Contains(goFilterText, nonGoPath) {
			t.Errorf("go filter must not trigger full Go suite on %q (belongs in go-contracts)", nonGoPath)
		}
	}
	contractsFilterText := fmt.Sprintf("%v", filters["go-contracts"])
	if strings.Contains(contractsFilterText, "runtime/bin/**") {
		t.Error(`go-contracts filter must not contain "runtime/bin/**" (owned by full go filter)`)
	}
	for _, contractPath := range []string{".github/workflows/images.yml", "docs/runtime/**", "docs/design/**", "admin-web/src/i18n/locales/**", "runtime/Dockerfile", "runtime/scripts/**", "scripts/**"} {
		if !strings.Contains(contractsFilterText, contractPath) {
			t.Errorf("go-contracts filter missing %q", contractPath)
		}
	}

	contractsJob, ok := doc.Jobs["go-contracts"]
	if !ok {
		t.Fatal("ci.yml missing go-contracts job")
	}
	if !strings.Contains(contractsJob.If, "needs.changes.outputs.go != 'true'") || !strings.Contains(contractsJob.If, "needs.changes.outputs.go-contracts == 'true'") {
		t.Errorf("go-contracts.if must gate on go != true && go-contracts == true, got %q", contractsJob.If)
	}

	ciOKNeeds, err := parseJobNeeds(doc.Jobs["ci-ok"].Needs)
	if err != nil {
		t.Fatalf("parse ci-ok.needs: %v", err)
	}
	if !slices.Contains(ciOKNeeds, "go-contracts") {
		t.Error("ci-ok.needs must include go-contracts")
	}

	if _, ok := doc.Jobs["go-lint-sdk"]; ok {
		t.Error("go-lint-sdk must stay merged into go-lint to avoid redundant runner setup")
	}

	goTestJob := doc.Jobs["go-test"]
	if strategy, ok := goTestJob.Strategy.(map[string]any); ok {
		if matrix, ok := strategy["matrix"].(map[string]any); ok {
			if shards, ok := matrix["shard"].([]any); !ok || len(shards) != 4 {
				t.Errorf("go-test matrix.shard must have 4 shards, got %v", matrix["shard"])
			}
		}
	}
	goTestStepsText := fmt.Sprintf("%v", goTestJob.Steps)
	if !strings.Contains(goTestStepsText, "scripts/ci/go-test-shard.sh 4") {
		t.Error("go-test must invoke scripts/ci/go-test-shard.sh 4")
	}
	if !strings.Contains(goTestStepsText, "go-build-int-") {
		t.Error("go-test must use go-build-int- rolling cache prefix")
	}
	if !strings.Contains(goTestStepsText, "needs.changes.outputs.cache-week") {
		t.Error("go-test rolling cache key must use weekly bucket needs.changes.outputs.cache-week")
	}
	if !strings.Contains(goTestStepsText, "github.event_name == 'push' && matrix.shard == 0") {
		t.Error("go-test rolling cache save must be scoped to push shard 0")
	}

	goRaceJob := doc.Jobs["go-race"]
	if strategy, ok := goRaceJob.Strategy.(map[string]any); ok {
		if matrix, ok := strategy["matrix"].(map[string]any); ok {
			if shardExpr, ok := matrix["shard"].(string); !ok || !strings.Contains(shardExpr, "needs.changes.outputs.race-shards") {
				t.Errorf("go-race matrix.shard must derive from needs.changes.outputs.race-shards, got %v", matrix["shard"])
			}
		}
	}
	goRaceStepsText := fmt.Sprintf("%v", goRaceJob.Steps)
	if !strings.Contains(goRaceStepsText, "scripts/ci/go-race-shard.sh ${{ needs.changes.outputs.race-shard-count }}") {
		t.Error("go-race must invoke scripts/ci/go-race-shard.sh with dynamic race-shard-count")
	}
	if !strings.Contains(goRaceStepsText, "GO_RACE_CHANGED_BASE") {
		t.Error("go-race must pass GO_RACE_CHANGED_BASE for PR affected-package scoping")
	}
	if !strings.Contains(goRaceStepsText, "go-build-race-s${{ matrix.shard }}-") {
		t.Error("go-race must use per-shard go-build-race-s${{ matrix.shard }}- cache prefix")
	}
	if !strings.Contains(goRaceStepsText, "needs.changes.outputs.cache-week") {
		t.Error("go-race rolling cache key must use weekly bucket needs.changes.outputs.cache-week")
	}
	if !strings.Contains(goRaceStepsText, "github.event_name == 'push' && steps.go-build-cache.outputs.cache-hit != 'true'") {
		t.Error("go-race rolling cache save must be scoped to push on cache miss")
	}

	if !strings.Contains(goTestStepsText, "GO_TEST_SCOPE") || !strings.Contains(goTestStepsText, "GO_TEST_CHANGED_BASE") {
		t.Error("go-test must pass GO_TEST_SCOPE and GO_TEST_CHANGED_BASE for PR fast-tiering")
	}

	goLintStepsText := fmt.Sprintf("%v", doc.Jobs["go-lint"].Steps)
	if !strings.Contains(goLintStepsText, "GOLANGCI_LINT_CACHE") {
		t.Error("go-lint must export GOLANGCI_LINT_CACHE to match cached ~/.cache/golangci-lint")
	}
	if !strings.Contains(goLintStepsText, "scripts/ci/go-affected-pkgs.mjs --mode lint") {
		t.Error("go-lint must compute affected PR packages via scripts/ci/go-affected-pkgs.mjs --mode lint")
	}

	webE2EJob := doc.Jobs["web-e2e"]
	webE2ENeeds, err := parseJobNeeds(webE2EJob.Needs)
	if err != nil {
		t.Fatalf("parse web-e2e.needs: %v", err)
	}
	if !slices.Contains(webE2ENeeds, "changes") || slices.Contains(webE2ENeeds, "web-build") {
		t.Errorf("web-e2e must overlap setup with web-build by depending on changes (not web-build), got needs=%v", webE2ENeeds)
	}
	if !strings.Contains(webE2EJob.If, "needs.changes.outputs.web == 'true'") {
		t.Errorf("web-e2e.if must gate on needs.changes.outputs.web == 'true', got %q", webE2EJob.If)
	}
	strategy, ok := webE2EJob.Strategy.(map[string]any)
	if !ok {
		t.Fatalf("web-e2e missing strategy map, got %T", webE2EJob.Strategy)
	}
	matrix, ok := strategy["matrix"].(map[string]any)
	if !ok {
		t.Fatalf("web-e2e strategy missing matrix map, got %T", strategy["matrix"])
	}
	shards, ok := matrix["shard"].([]any)
	wantShards := []int{1, 2, 3, 4, 5, 6, 7, 8}
	if !ok || len(shards) != len(wantShards) {
		t.Errorf("web-e2e matrix.shard must be [1..8] on free ubuntu-latest, got %v", matrix["shard"])
	} else {
		for idx, want := range wantShards {
			if fmt.Sprintf("%v", shards[idx]) != fmt.Sprintf("%d", want) {
				t.Errorf("web-e2e matrix.shard[%d] = %v, want %d", idx, shards[idx], want)
			}
		}
	}
	webE2EStepsText := fmt.Sprintf("%v", webE2EJob.Steps)
	if !strings.Contains(webE2EStepsText, "scripts/ci/wait-workflow-artifact.mjs") {
		t.Error("web-e2e must wait for web-build artifact via scripts/ci/wait-workflow-artifact.mjs")
	}
	if !strings.Contains(webE2EStepsText, `--ready-step "upload admin-web-dist"`) {
		t.Error(`web-e2e must use --ready-step "upload admin-web-dist" for early artifact handoff`)
	}
	if !strings.Contains(webE2EStepsText, "scripts/ci/web-shard.mjs --mode e2e") ||
		!strings.Contains(webE2EStepsText, "--total 8") {
		t.Error("web-e2e must assign balanced Playwright specs via scripts/ci/web-shard.mjs --mode e2e with --total 8")
	}

	if got := changesJob.Outputs["web-test-shards"]; !strings.Contains(got, "[1, 2, 3, 4, 5, 6]") {
		t.Errorf("changes.outputs.web-test-shards must configure 6 full-mode shards, got %q", got)
	}
	if got := changesJob.Outputs["web-test-shard-count"]; !strings.Contains(got, "'6'") {
		t.Errorf("changes.outputs.web-test-shard-count must expose '6' for full mode, got %q", got)
	}

	webBuildJob := doc.Jobs["web-build"]
	wbInstall, wbRestore, wbBuild, wbUpload, wbSave := -1, -1, -1, -1, -1
	for i, step := range webBuildJob.Steps {
		if strings.Contains(step.Run, "pnpm install --frozen-lockfile") {
			wbInstall = i
		}
		if strings.HasPrefix(step.Uses, "actions/cache/restore@") && step.ID == "react-compiler-cache" {
			wbRestore = i
			keyStr, _ := step.With["key"].(string)
			restoreStr, _ := step.With["restore-keys"].(string)
			if !strings.HasPrefix(keyStr, "react-compiler-admin-web-v1-") ||
				!strings.Contains(keyStr, "needs.changes.outputs.cache-week") ||
				!strings.Contains(restoreStr, "react-compiler-admin-web-v1-") ||
				!strings.Contains(restoreStr, "needs.changes.outputs.cache-week") {
				t.Errorf("web-build react-compiler-cache must rotate weekly via cache-week, got key=%q restore-keys=%q", keyStr, restoreStr)
			}
		}
		if strings.Contains(step.Run, "pnpm -C admin-web build") {
			wbBuild = i
		}
		if strings.HasPrefix(step.Uses, "actions/upload-artifact@") && step.Name == "upload admin-web-dist" {
			wbUpload = i
		}
		if strings.HasPrefix(step.Uses, "actions/cache/save@") {
			wbSave = i
			if !strings.Contains(step.If, "github.event_name == 'push'") ||
				!strings.Contains(step.If, "steps.react-compiler-cache.outputs.cache-hit != 'true'") {
				t.Errorf("web-build react-compiler cache save must be push-only on cache miss, got if=%q", step.If)
			}
		}
	}
	if wbInstall < 0 || wbRestore < 0 || wbBuild < 0 || wbUpload < 0 || wbSave < 0 {
		t.Errorf("web-build missing expected React Compiler cache / upload steps: install=%d restore=%d build=%d upload=%d save=%d", wbInstall, wbRestore, wbBuild, wbUpload, wbSave)
	} else if wbInstall >= wbRestore || wbRestore >= wbBuild || wbBuild >= wbUpload || wbUpload >= wbSave {
		t.Errorf("web-build step order must be install < restore < build < upload < save, got %d < %d < %d < %d < %d", wbInstall, wbRestore, wbBuild, wbUpload, wbSave)
	}

	webTestJob := doc.Jobs["web-test"]
	webTestStepsText := fmt.Sprintf("%v", webTestJob.Steps)
	if !strings.Contains(webTestStepsText, `--changed="$BASE_SHA"`) {
		t.Error("web-test must run --changed on PRs when web-full is false")
	}
	if !strings.Contains(webTestStepsText, "scripts/ci/web-shard.mjs --mode unit") {
		t.Error("web-test must assign balanced Vitest files via scripts/ci/web-shard.mjs --mode unit on full runs")
	}
	wtInstall, wtRestore, wtRun, wtSave := -1, -1, -1, -1
	for i, step := range webTestJob.Steps {
		if strings.Contains(step.Run, "pnpm install --frozen-lockfile") {
			wtInstall = i
		}
		if strings.HasPrefix(step.Uses, "actions/cache/restore@") && step.ID == "react-compiler-bailouts-cache" {
			wtRestore = i
			keyStr, _ := step.With["key"].(string)
			restoreStr, _ := step.With["restore-keys"].(string)
			if !strings.HasPrefix(keyStr, "react-compiler-bailouts-admin-web-v1-") ||
				!strings.Contains(keyStr, "needs.changes.outputs.cache-week") ||
				!strings.Contains(restoreStr, "react-compiler-bailouts-admin-web-v1-") ||
				!strings.Contains(restoreStr, "needs.changes.outputs.cache-week") {
				t.Errorf("web-test bailouts cache must rotate weekly via cache-week, got key=%q restore-keys=%q", keyStr, restoreStr)
			}
		}
		if step.ID == "unit-tests" {
			wtRun = i
		}
		if strings.HasPrefix(step.Uses, "actions/cache/save@") {
			wtSave = i
			if !strings.Contains(step.If, "github.event_name == 'push'") ||
				!strings.Contains(step.If, "steps.unit-tests.outputs.save_bailout_cache == 'true'") ||
				!strings.Contains(step.If, "steps.react-compiler-bailouts-cache.outputs.cache-hit != 'true'") {
				t.Errorf("web-test bailouts cache save must be push-only on the bailouts shard cache miss, got if=%q", step.If)
			}
		}
	}
	if wtInstall < 0 || wtRestore < 0 || wtRun < 0 || wtSave < 0 {
		t.Errorf("web-test missing expected bailouts cache steps: install=%d restore=%d run=%d save=%d", wtInstall, wtRestore, wtRun, wtSave)
	} else if wtInstall >= wtRestore || wtRestore >= wtRun || wtRun >= wtSave {
		t.Errorf("web-test step order must be install < restore < run < save, got %d < %d < %d < %d", wtInstall, wtRestore, wtRun, wtSave)
	}

	goContractsStepsText := fmt.Sprintf("%v", doc.Jobs["go-contracts"].Steps)
	if strings.Contains(goContractsStepsText, "./internal/service") {
		t.Error("go-contracts must not run full ./internal/service unit tests")
	}
	if !strings.Contains(goContractsStepsText, "TestHelmRequiredMigrationVersionSync") {
		t.Error("go-contracts must retain TestHelmRequiredMigrationVersionSync contract check")
	}
	for jobName, job := range doc.Jobs {
		for _, step := range job.Steps {
			if fd, ok := step.With["fetch-depth"].(string); ok {
				if strings.Contains(fd, "&& 0 ||") {
					t.Errorf("ci.yml job %s uses falsy numeric '&& 0 ||' in fetch-depth (%q); quote '0' so GitHub Actions treats it as truthy", jobName, fd)
				}
			}
		}
	}
	if !strings.Contains(goLintStepsText, "go-build-lint-") {
		t.Error("go-lint must use go-build-lint- rolling cache prefix on non-Blacksmith runners")
	}
	if !strings.Contains(goLintStepsText, "golangci-lint-cache-v2-") {
		t.Error("go-lint must cache ~/.cache/golangci-lint separately via golangci-lint-cache-v2-")
	}
	if !strings.Contains(goLintStepsText, "needs.changes.outputs.cache-week") {
		t.Error("go-lint rolling cache key must use weekly bucket needs.changes.outputs.cache-week")
	}
	if !strings.Contains(goLintStepsText, "scripts/ci/install-go-tools.sh --golangci-lint") {
		t.Error("go-lint must install verified golangci-lint binary once via install-go-tools.sh --golangci-lint")
	}
	if !strings.Contains(goLintStepsText, "GOLANGCI_LINT_CACHE=\"$HOME/.cache/golangci-lint/server\"") ||
		!strings.Contains(goLintStepsText, "GOLANGCI_LINT_CACHE=\"$HOME/.cache/golangci-lint/sdk\"") ||
		!strings.Contains(goLintStepsText, "golangci-lint config verify --config server/.golangci.yml") ||
		!strings.Contains(goLintStepsText, "--allow-parallel-runners --timeout=15m") ||
		!strings.Contains(goLintStepsText, "--allow-parallel-runners --config ../../server/.golangci.yml --timeout=15m") {
		t.Error("go-lint must verify config schema and run server and sdk/go in parallel with --allow-parallel-runners, isolated cache subdirs, and shared .golangci.yml")
	}
	if !strings.Contains(goLintStepsText, "github.event_name == 'push'") {
		t.Error("go-lint rolling cache save must be scoped to push")
	}

	genStepsText := fmt.Sprintf("%v", doc.Jobs["gen"].Steps)
	if !strings.Contains(genStepsText, "OAPI_CODEGEN=oapi-codegen") {
		t.Error("gen must pass prebuilt OAPI_CODEGEN=oapi-codegen to make gen")
	}
	if !strings.Contains(genStepsText, "hashFiles('server/go.mod', 'server/go.sum', 'scripts/ci/install-go-tools.sh')") {
		t.Error("gen tools cache key must include server/go.mod, server/go.sum, and scripts/ci/install-go-tools.sh")
	}

	for _, step := range doc.Jobs["go-vuln"].Steps {
		if strings.HasPrefix(step.Uses, "actions/cache/restore@") {
			if p, _ := step.With["path"].(string); strings.TrimSpace(p) == "~/.cache/go-build" {
				t.Error("go-vuln must not restore unused ~/.cache/go-build (govulncheck runs source analysis)")
			}
		}
	}

	factoryStepsText := fmt.Sprintf("%v", doc.Jobs["factory-check"].Steps)
	if !strings.Contains(factoryStepsText, "go-mod-") || !strings.Contains(factoryStepsText, "make factory-check") {
		t.Error("factory-check must reuse shared go-mod- cache and run make factory-check")
	}
	for _, step := range doc.Jobs["factory-check"].Steps {
		if strings.HasPrefix(step.Uses, "actions/setup-go@") {
			if v, ok := step.With["cache"].(bool); !ok || v {
				t.Error("factory-check must set cache: false on actions/setup-go and reuse shared go-mod-/go-build caches")
			}
		}
	}

	for _, roJobName := range []string{"gen", "go-vuln", "factory-check"} {
		for _, step := range doc.Jobs[roJobName].Steps {
			if strings.HasPrefix(step.Uses, "actions/cache/save@") {
				t.Errorf("%s must reuse build caches read-only without saving duplicate build caches", roJobName)
			}
		}
	}

	for _, tc := range []struct {
		jobName     string
		buildPrefix string
	}{
		{jobName: "go-test", buildPrefix: "go-build-int-"},
		{jobName: "go-race", buildPrefix: "go-build-race-"},
		{jobName: "go-lint", buildPrefix: "go-build-lint-"},
	} {
		job := doc.Jobs[tc.jobName]
		hasSetupGoCacheFalse := false
		hasGoModCache := false
		hasRollingBuildCache := false
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Uses, "actions/setup-go@") {
				if v, ok := step.With["cache"].(bool); ok && !v {
					hasSetupGoCacheFalse = true
				}
			}
			if strings.HasPrefix(step.Uses, "actions/cache@") {
				pathStr, _ := step.With["path"].(string)
				keyStr, _ := step.With["key"].(string)
				if strings.TrimSpace(pathStr) == "~/go/pkg/mod" && strings.HasPrefix(keyStr, "go-mod-") {
					hasGoModCache = true
				}
			}
			if strings.HasPrefix(step.Uses, "actions/cache/restore@") {
				keyStr, _ := step.With["key"].(string)
				if strings.HasPrefix(keyStr, tc.buildPrefix) {
					hasRollingBuildCache = true
				}
			}
		}
		if !hasSetupGoCacheFalse {
			t.Errorf("%s must set cache: false on actions/setup-go to avoid double-caching ~/.cache/go-build", tc.jobName)
		}
		if !hasGoModCache {
			t.Errorf("%s must cache ~/go/pkg/mod with go-mod- key", tc.jobName)
		}
		if !hasRollingBuildCache {
			t.Errorf("%s must restore rolling build cache with prefix %q", tc.jobName, tc.buildPrefix)
		}
	}

	e2eJob := doc.Jobs["e2e-m1b"]
	e2eStepsText := fmt.Sprintf("%v", e2eJob.Steps)
	if !strings.Contains(e2eStepsText, `IMAGE_TARGETS="server gateway node egress"`) {
		t.Error(`e2e-m1b must scope make image-binaries to IMAGE_TARGETS="server gateway node egress"`)
	}
	if strings.Contains(e2eStepsText, "go-build-int-") {
		t.Error("e2e-m1b must not restore incompatible CGO_ENABLED=1 go-build-int- cache")
	}
	if !strings.Contains(e2eStepsText, "needs.changes.outputs.cache-week") {
		t.Error("e2e-m1b rolling cache key must use weekly bucket needs.changes.outputs.cache-week")
	}
	e2eInstall, e2eRestoreRC, e2eRun := -1, -1, -1
	for i, step := range e2eJob.Steps {
		if strings.Contains(step.Run, "pnpm install --frozen-lockfile") {
			e2eInstall = i
		}
		if strings.HasPrefix(step.Uses, "actions/cache/restore@") {
			if p, _ := step.With["path"].(string); strings.TrimSpace(p) == "admin-web/node_modules/.cache/react-compiler" {
				e2eRestoreRC = i
			}
		}
		if strings.Contains(step.Run, "make e2e-m1b") {
			e2eRun = i
		}
	}
	if e2eInstall < 0 || e2eRestoreRC < 0 || e2eRun < 0 || e2eInstall >= e2eRestoreRC || e2eRestoreRC >= e2eRun {
		t.Errorf("e2e-m1b must restore React Compiler build cache between pnpm install and make e2e-m1b: install=%d restore=%d run=%d", e2eInstall, e2eRestoreRC, e2eRun)
	}

	imagesRaw, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "images.yml"))
	if err != nil {
		t.Fatalf("read images.yml: %v", err)
	}
	var imagesDoc workflowDoc
	if err := yaml.Unmarshal(imagesRaw, &imagesDoc); err != nil {
		t.Fatalf("unmarshal images.yml: %v", err)
	}
	normalizeT3ArchiveKey := func(job workflowJob, jobLabel string) string {
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Uses, "actions/cache/restore@") {
				if p, _ := step.With["path"].(string); strings.TrimSpace(p) == "runtime/.build/t3-archive" {
					k, _ := step.With["key"].(string)
					k = strings.ReplaceAll(k, "needs.plan.outputs.t3_", "t3.")
					k = strings.ReplaceAll(k, "steps.t3-archive-key.outputs.", "t3.")
					return k
				}
			}
		}
		t.Errorf("%s missing runtime/.build/t3-archive cache restore step", jobLabel)
		return ""
	}
	ciT3Key := normalizeT3ArchiveKey(doc.Jobs["t3-artifacts"], "ci.yml:t3-artifacts")
	runtimeT3Key := normalizeT3ArchiveKey(imagesDoc.Jobs["runtime-build"], "images.yml:runtime-build")
	publishT3Key := normalizeT3ArchiveKey(imagesDoc.Jobs["publish-build"], "images.yml:publish-build")
	const wantNormalizedT3Key = "t3-archive-v2-${{ t3.rev }}-${{ t3.recipe }}-${{ t3.digest }}"
	if ciT3Key != wantNormalizedT3Key || runtimeT3Key != wantNormalizedT3Key || publishT3Key != wantNormalizedT3Key {
		t.Errorf("t3-archive cache keys must match identically across ci.yml and images.yml: ci=%q runtime=%q publish=%q want=%q", ciT3Key, runtimeT3Key, publishT3Key, wantNormalizedT3Key)
	}
	ciT3FetchPinned := false
	for _, step := range doc.Jobs["t3-artifacts"].Steps {
		if strings.Contains(step.Run, `digest="none"`) {
			t.Error("ci.yml:t3-artifacts must fail closed on digest resolution instead of falling back to digest=none")
		}
		if strings.Contains(step.Run, "make t3-fetch") {
			if step.Env["T3_DIGEST"] == "${{ steps.t3-archive-key.outputs.digest }}" {
				ciT3FetchPinned = true
			}
		}
	}
	if !ciT3FetchPinned {
		t.Error("ci.yml:t3-artifacts fetch step must bind T3_DIGEST to steps.t3-archive-key.outputs.digest")
	}

	const forkGuardSub = "github.event_name == 'pull_request' && github.event.pull_request.head.repo.full_name != github.repository"
	for jobName, job := range doc.Jobs {
		runsOn := fmt.Sprintf("%v", job.RunsOn)
		if strings.Contains(runsOn, "vars.CI_RUNNER_LINUX") && !strings.Contains(runsOn, forkGuardSub) {
			t.Errorf("ci.yml job %s uses vars.CI_RUNNER_LINUX* without fork-PR ubuntu-latest fallback", jobName)
		}
	}
	if strings.Contains(fmt.Sprintf("%v", doc.Jobs["factory-check"].RunsOn), "CI_RUNNER_LINUX_LARGE") {
		t.Error("ci.yml factory-check must stay on CI_RUNNER_LINUX instead of consuming CI_RUNNER_LINUX_LARGE")
	}

	for _, jobName := range []string{"go-test", "go-race", "go-lint", "e2e-m1b"} {
		for _, step := range doc.Jobs[jobName].Steps {
			if strings.HasPrefix(step.Uses, "actions/cache/restore@") || strings.HasPrefix(step.Uses, "actions/cache/save@") {
				keyStr, _ := step.With["key"].(string)
				if strings.HasPrefix(keyStr, "go-build-") || strings.Contains(keyStr, "go-build-cache") || strings.Contains(keyStr, "go-lint-build-cache") || strings.Contains(keyStr, "go-e2e-cache") {
					if !strings.Contains(step.If, "!startsWith(vars.CI_RUNNER_LINUX_LARGE, 'blacksmith-')") {
						t.Errorf("ci.yml %s step %q must skip Go build tarball cache on Blacksmith runners (native GOCACHEPROG)", jobName, step.Name)
					}
				}
			}
			if jobName == "e2e-m1b" && strings.Contains(step.Run, "docker system prune") {
				if !strings.Contains(step.If, "!startsWith(vars.CI_RUNNER_LINUX_LARGE, 'blacksmith-')") {
					t.Error("ci.yml e2e-m1b must skip docker system prune on Blacksmith runners to preserve sticky Docker image cache")
				}
			}
		}
	}

	secPath := filepath.Join("..", ".github", "workflows", "security.yml")
	secRaw, err := os.ReadFile(secPath)
	if err != nil {
		t.Fatalf("read %s: %v", secPath, err)
	}
	var secDoc workflowDoc
	if err := yaml.Unmarshal(secRaw, &secDoc); err != nil {
		t.Fatalf("unmarshal security.yml: %v", err)
	}
	for jobName, job := range secDoc.Jobs {
		runsOn := fmt.Sprintf("%v", job.RunsOn)
		if strings.Contains(runsOn, "vars.CI_RUNNER_LINUX") && !strings.Contains(runsOn, forkGuardSub) {
			t.Errorf("security.yml job %s uses vars.CI_RUNNER_LINUX* without fork-PR ubuntu-latest fallback", jobName)
		}
	}
	if strings.Contains(fmt.Sprintf("%v", secDoc.Jobs["codeql"].RunsOn), "CI_RUNNER_LINUX_LARGE") {
		t.Error("security.yml codeql must stay on CI_RUNNER_LINUX instead of consuming CI_RUNNER_LINUX_LARGE")
	}
}

func TestWorkflowValidatorCatchesInvalidContextsAndRefs(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		wantSub string
	}{
		{
			name: "secrets in step if (PR 531 regression)",
			yaml: `
name: bad-step-if
on: push
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - name: register
        if: secrets.OPENGENT_BASE_URL != ''
        run: echo hi
`,
			wantSub: `context "secrets" is not allowed in jobs.build.steps[0].if`,
		},
		{
			name: "secrets and env in job if",
			yaml: `
name: bad-job-if
on: push
jobs:
  build:
    if: env.FOO == 'bar'
    runs-on: ubuntu-latest
    steps:
      - run: echo hi
`,
			wantSub: `context "env" is not allowed in jobs.build.if`,
		},
		{
			name: "step output referenced before step is declared",
			yaml: `
name: bad-step-ref
on: push
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - if: steps.later.outputs.ok == 'true'
        run: echo hi
      - id: later
        run: echo "ok=true" >> "$GITHUB_OUTPUT"
`,
			wantSub: `unknown or forward-referenced step id "later"`,
		},
		{
			name: "needs output from undeclared job dependency",
			yaml: `
name: bad-needs-ref
on: push
jobs:
  prep:
    runs-on: ubuntu-latest
    outputs:
      go: "true"
    steps:
      - run: echo hi
  build:
    runs-on: ubuntu-latest
    if: needs.prep.outputs.go == 'true'
    steps:
      - run: echo hi
`,
			wantSub: `references needs.prep without declaring "prep" in job needs`,
		},
		{
			name: "unclosed expression braces",
			yaml: `
name: unclosed
on: push
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo "${{ github.sha "
`,
			wantSub: "unclosed ${{ expression",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := validateWorkflowYAML("test.yml", []byte(tc.yaml))
			if len(errs) == 0 {
				t.Fatalf("expected error containing %q, got none", tc.wantSub)
			}
			joined := strings.Join(errs, "\n")
			if !strings.Contains(joined, tc.wantSub) {
				t.Fatalf("expected error containing %q, got:\n%s", tc.wantSub, joined)
			}
		})
	}
}

type workflowDoc struct {
	Name        string                 `yaml:"name"`
	On          any                    `yaml:"on"`
	Env         map[string]string      `yaml:"env"`
	Concurrency any                    `yaml:"concurrency"`
	Jobs        map[string]workflowJob `yaml:"jobs"`
}

type workflowJob struct {
	If          string            `yaml:"if"`
	Needs       any               `yaml:"needs"`
	RunsOn      any               `yaml:"runs-on"`
	Uses        string            `yaml:"uses"`
	Env         map[string]string `yaml:"env"`
	Outputs     map[string]string `yaml:"outputs"`
	Concurrency any               `yaml:"concurrency"`
	Strategy    any               `yaml:"strategy"`
	Steps       []workflowStep    `yaml:"steps"`
}

type workflowStep struct {
	ID   string            `yaml:"id"`
	Name string            `yaml:"name"`
	If   string            `yaml:"if"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	Env  map[string]string `yaml:"env"`
	With map[string]any    `yaml:"with"`
}

func validateWorkflowYAML(file string, raw []byte) []string {
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return []string{fmt.Sprintf("%s: invalid YAML: %v", file, err)}
	}
	var doc workflowDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return []string{fmt.Sprintf("%s: decode workflow structure: %v", file, err)}
	}

	var errs []string
	if doc.On == nil {
		errs = append(errs, fmt.Sprintf("%s: missing top-level 'on' trigger", file))
	}
	if len(doc.Jobs) == 0 {
		errs = append(errs, fmt.Sprintf("%s: workflow declares no jobs", file))
		return errs
	}

	checkYAMLNodeExpressions(file, &root, &errs)

	jobOutputs := make(map[string]map[string]bool, len(doc.Jobs))
	jobNeeds := make(map[string][]string, len(doc.Jobs))
	for jobID, job := range doc.Jobs {
		outs := make(map[string]bool, len(job.Outputs))
		for k := range job.Outputs {
			outs[k] = true
		}
		jobOutputs[jobID] = outs

		needs, nerr := parseJobNeeds(job.Needs)
		if nerr != nil {
			errs = append(errs, fmt.Sprintf("%s: jobs.%s.needs: %v", file, jobID, nerr))
		}
		for _, dep := range needs {
			if _, ok := doc.Jobs[dep]; !ok {
				errs = append(errs, fmt.Sprintf("%s: jobs.%s.needs references unknown job %q", file, jobID, dep))
			}
			if dep == jobID {
				errs = append(errs, fmt.Sprintf("%s: jobs.%s.needs references itself", file, jobID))
			}
		}
		jobNeeds[jobID] = needs
	}

	for jobID := range doc.Jobs {
		if hasNeedsCycle(jobID, jobNeeds, map[string]int{}) {
			errs = append(errs, fmt.Sprintf("%s: jobs.%s is part of a dependency cycle", file, jobID))
		}
	}

	for jobID, job := range doc.Jobs {
		needsSet := make(map[string]bool, len(jobNeeds[jobID]))
		for _, dep := range jobNeeds[jobID] {
			needsSet[dep] = true
		}

		if strings.TrimSpace(job.If) != "" {
			loc := fmt.Sprintf("jobs.%s.if", jobID)
			for _, expr := range extractIfExpressions(job.If) {
				validateExpression(file, loc, expr, jobIfAllowedContexts, nil, needsSet, jobOutputs, &errs)
			}
		}
		for k, v := range job.Env {
			jobEnvContexts := []string{"github", "needs", "strategy", "matrix", "vars", "secrets", "inputs"}
			for _, expr := range extractBracedExpressions(v) {
				validateExpression(file, fmt.Sprintf("jobs.%s.env.%s", jobID, k), expr, jobEnvContexts, nil, needsSet, jobOutputs, &errs)
			}
		}

		seenStepIDs := map[string]bool{}
		for idx, step := range job.Steps {
			stepLoc := fmt.Sprintf("jobs.%s.steps[%d]", jobID, idx)
			if strings.TrimSpace(step.If) != "" {
				for _, expr := range extractIfExpressions(step.If) {
					validateExpression(file, stepLoc+".if", expr, stepIfAllowedContexts, seenStepIDs, needsSet, jobOutputs, &errs)
				}
			}
			for k, v := range step.Env {
				for _, expr := range extractBracedExpressions(v) {
					validateExpression(file, fmt.Sprintf("%s.env.%s", stepLoc, k), expr, allKnownContexts, seenStepIDs, needsSet, jobOutputs, &errs)
				}
			}
			for k, v := range step.With {
				if s, ok := v.(string); ok {
					for _, expr := range extractBracedExpressions(s) {
						validateExpression(file, fmt.Sprintf("%s.with.%s", stepLoc, k), expr, allKnownContexts, seenStepIDs, needsSet, jobOutputs, &errs)
					}
				}
			}
			for _, expr := range extractBracedExpressions(step.Run) {
				validateExpression(file, stepLoc+".run", expr, allKnownContexts, seenStepIDs, needsSet, jobOutputs, &errs)
			}
			if step.ID != "" {
				if seenStepIDs[step.ID] {
					errs = append(errs, fmt.Sprintf("%s: %s declares duplicate step id %q", file, stepLoc, step.ID))
				}
				seenStepIDs[step.ID] = true
			}
		}

		for k, v := range job.Outputs {
			for _, expr := range extractBracedExpressions(v) {
				validateExpression(file, fmt.Sprintf("jobs.%s.outputs.%s", jobID, k), expr, allKnownContexts, seenStepIDs, needsSet, jobOutputs, &errs)
			}
		}
	}

	return errs
}

func parseJobNeeds(v any) ([]string, error) {
	if v == nil {
		return nil, nil
	}
	switch val := v.(type) {
	case string:
		if strings.TrimSpace(val) == "" {
			return nil, nil
		}
		return []string{val}, nil
	case []any:
		out := make([]string, 0, len(val))
		for _, item := range val {
			s, ok := item.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("invalid needs item %v", item)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unexpected needs type %T", v)
	}
}

func hasNeedsCycle(cur string, adj map[string][]string, state map[string]int) bool {
	switch state[cur] {
	case 1:
		return true
	case 2:
		return false
	}
	state[cur] = 1
	for _, next := range adj[cur] {
		if hasNeedsCycle(next, adj, state) {
			return true
		}
	}
	state[cur] = 2
	return false
}

func checkYAMLNodeExpressions(file string, node *yaml.Node, errs *[]string) {
	if node == nil {
		return
	}
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" && strings.Contains(node.Value, "${{") {
		if err := verifyBalancedBracedExpressions(node.Value); err != nil {
			*errs = append(*errs, fmt.Sprintf("%s:%d: %v", file, node.Line, err))
		}
	}
	for _, child := range node.Content {
		checkYAMLNodeExpressions(file, child, errs)
	}
}

func verifyBalancedBracedExpressions(s string) error {
	rest := s
	for {
		start := strings.Index(rest, "${{")
		if start < 0 {
			return nil
		}
		body := rest[start+3:]
		end, err := findExpressionClose(body)
		if err != nil {
			return err
		}
		inner := strings.TrimSpace(body[:end])
		if inner == "" {
			return fmt.Errorf("empty ${{ }} expression")
		}
		rest = body[end+2:]
	}
}

func findExpressionClose(s string) (int, error) {
	inSingleQuote := false
	for i := 0; i < len(s); i++ {
		if s[i] == '\'' {
			if inSingleQuote && i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			inSingleQuote = !inSingleQuote
			continue
		}
		if !inSingleQuote && i+1 < len(s) && s[i] == '}' && s[i+1] == '}' {
			return i, nil
		}
	}
	return -1, fmt.Errorf("unclosed ${{ expression")
}

func extractBracedExpressions(s string) []string {
	var out []string
	rest := s
	for {
		start := strings.Index(rest, "${{")
		if start < 0 {
			return out
		}
		body := rest[start+3:]
		end, err := findExpressionClose(body)
		if err != nil {
			return out
		}
		out = append(out, strings.TrimSpace(body[:end]))
		rest = body[end+2:]
	}
}

func extractIfExpressions(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if strings.Contains(trimmed, "${{") {
		return extractBracedExpressions(trimmed)
	}
	return []string{trimmed}
}

func stripSingleQuotedLiterals(expr string) (string, error) {
	var b strings.Builder
	inQuote := false
	parenDepth := 0
	for i := 0; i < len(expr); i++ {
		ch := expr[i]
		if ch == '\'' {
			if inQuote && i+1 < len(expr) && expr[i+1] == '\'' {
				i++
				continue
			}
			inQuote = !inQuote
			b.WriteByte(' ')
			continue
		}
		if inQuote {
			continue
		}
		switch ch {
		case '(':
			parenDepth++
		case ')':
			parenDepth--
			if parenDepth < 0 {
				return "", fmt.Errorf("unbalanced ')' in expression %q", expr)
			}
		}
		b.WriteByte(ch)
	}
	if inQuote {
		return "", fmt.Errorf("unclosed single quote in expression %q", expr)
	}
	if parenDepth != 0 {
		return "", fmt.Errorf("unbalanced '(' in expression %q", expr)
	}
	return b.String(), nil
}

func validateExpression(
	file, loc, expr string,
	allowedContexts []string,
	seenStepIDs map[string]bool,
	needsSet map[string]bool,
	jobOutputs map[string]map[string]bool,
	errs *[]string,
) {
	cleaned, err := stripSingleQuotedLiterals(expr)
	if err != nil {
		*errs = append(*errs, fmt.Sprintf("%s: %s: %v", file, loc, err))
		return
	}

	matches := identChainRe.FindAllStringIndex(cleaned, -1)
	for _, span := range matches {
		chain := cleaned[span[0]:span[1]]
		if span[0] > 0 && (cleaned[span[0]-1] == '.' || cleaned[span[0]-1] == ']') {
			continue
		}
		parts := strings.Split(chain, ".")
		rawRoot := parts[0]
		root := strings.ToLower(rawRoot)

		afterIdx := span[1]
		for afterIdx < len(cleaned) && cleaned[afterIdx] == ' ' {
			afterIdx++
		}
		if len(parts) == 1 && (ghaBuiltinFuncs[rawRoot] || ghaBuiltinFuncs[root] || (afterIdx < len(cleaned) && cleaned[afterIdx] == '(')) {
			if !ghaBuiltinFuncs[rawRoot] && !ghaBuiltinFuncs[root] {
				*errs = append(*errs, fmt.Sprintf("%s: %s: unknown function %q in expression %q", file, loc, rawRoot, expr))
			}
			continue
		}

		if !slices.Contains(allKnownContexts, root) {
			*errs = append(*errs, fmt.Sprintf("%s: %s: unknown context or identifier %q in expression %q", file, loc, root, expr))
			continue
		}
		if !slices.Contains(allowedContexts, root) {
			*errs = append(*errs, fmt.Sprintf("%s: %s: context %q is not allowed in %s (expression: %s)", file, loc, root, loc, expr))
			continue
		}

		if root == "steps" && seenStepIDs != nil && len(parts) >= 2 {
			stepID := parts[1]
			if !seenStepIDs[stepID] {
				*errs = append(*errs, fmt.Sprintf("%s: %s: unknown or forward-referenced step id %q in %q", file, loc, stepID, chain))
			}
		}

		if root == "needs" && needsSet != nil && len(parts) >= 2 {
			depJob := parts[1]
			if !needsSet[depJob] {
				*errs = append(*errs, fmt.Sprintf("%s: %s: expression %q references needs.%s without declaring %q in job needs", file, loc, chain, depJob, depJob))
				continue
			}
			if len(parts) >= 4 && parts[2] == "outputs" {
				outKey := parts[3]
				if outs, ok := jobOutputs[depJob]; ok && !outs[outKey] {
					*errs = append(*errs, fmt.Sprintf("%s: %s: job %q does not declare output %q (referenced via %q)", file, loc, depJob, outKey, chain))
				}
			}
		}
	}
}
