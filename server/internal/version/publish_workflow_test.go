package version_test

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type publishPlanJSON struct {
	Base              string              `json:"base"`
	Head              string              `json:"head"`
	FallbackReason    string              `json:"fallback_reason"`
	ChangedFilesCount int                 `json:"changed_files_count"`
	PlatformTargets   []string            `json:"platform_targets"`
	AliasTargets      []string            `json:"alias_targets"`
	SkippedTargets    []string            `json:"skipped_targets"`
	NeedT3Artifact    bool                `json:"need_t3_artifact"`
	NeedRuntime       bool                `json:"need_runtime"`
	NeedCharts        bool                `json:"need_charts"`
	NeedDesktop       bool                `json:"need_desktop"`
	NeedQEMU          bool                `json:"need_qemu"`
	NeedT3ForGateway  bool                `json:"need_t3_for_gateway"`
	NeedSDKSync       bool                `json:"need_sdk_sync"`
	NeedAPICompat     bool                `json:"need_api_compat"`
	HasAnyImage       bool                `json:"has_any_image"`
	Reasons           map[string][]string `json:"reasons"`
}

func runDetectWithFiles(t *testing.T, repoRoot string, files []string, extraArgs ...string) publishPlanJSON {
	t.Helper()
	args := []string{"scripts/detect-publish-targets.sh", "--format", "json"}
	if files != nil {
		listPath := filepath.Join(t.TempDir(), "changed-files.txt")
		if err := os.WriteFile(listPath, []byte(strings.Join(files, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--files-file", listPath)
	}
	args = append(args, extraArgs...)

	cmd := exec.Command("bash", args...) //nolint:gosec // 测试调用仓库内固定检测脚本
	cmd.Dir = repoRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("detect-publish-targets.sh %v failed: %v\n%s", args, err, out)
	}
	var plan publishPlanJSON
	if err := json.Unmarshal(out, &plan); err != nil {
		t.Fatalf("unmarshal plan JSON failed: %v\nraw:\n%s", err, out)
	}
	return plan
}

func TestDetectPublishTargetsScenarioMatrix(t *testing.T) {
	if raceDetectorEnabled {
		t.Skip("shell-script subprocess contract test runs in non-race go test")
	}
	t.Parallel()
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	allSix := []string{"server", "gateway", "node", "egress", "operator", "relay"}

	cases := []struct {
		name             string
		files            []string
		extraArgs        []string
		wantPlatform     []string
		wantT3           bool
		wantRuntime      bool
		wantCharts       bool
		wantDesktop      bool
		wantQEMU         bool
		wantT3ForGateway bool
		wantSDKSync      bool
		wantAPICompat    bool
		wantAnyImage     bool
	}{
		{
			name:         "docs-only",
			files:        []string{"docs/runtime/dev-release.md", "README.md", "AGENTS.md"},
			wantPlatform: []string{},
			wantAnyImage: false,
		},
		{
			name: "tests-only",
			files: []string{
				"server/internal/service/instance_test.go",
				"server/test/instance_integration_test.go",
				"admin-web/e2e/instances.spec.ts",
				"admin-web/src/App.test.tsx",
			},
			wantPlatform: []string{},
			wantAnyImage: false,
		},
		{
			name:         "bootstrap-runtime-digest-bump",
			files:        []string{"deploy/helm/opengent/values.yaml", "deploy/compose/.env.example"},
			wantPlatform: []string{},
			wantCharts:   true,
			wantAnyImage: false,
		},
		{
			name:             "admin-web-only",
			files:            []string{"admin-web/src/App.tsx"},
			wantPlatform:     []string{"gateway"},
			wantT3ForGateway: true,
			wantAnyImage:     true,
		},
		{
			name:         "server-http-handler-only",
			files:        []string{"server/internal/http/handler/auth.go"},
			wantPlatform: []string{"server"},
			wantAnyImage: true,
		},
		{
			name:             "domain-control-plane-only-does-not-trigger-runtime",
			files:            []string{"server/internal/domain/alert.go"},
			wantPlatform:     []string{"server", "gateway"},
			wantT3ForGateway: true,
			wantRuntime:      false,
			wantAnyImage:     true,
		},
		{
			name:             "domain-managed-policy-triggers-runtime",
			files:            []string{"server/internal/domain/managed_policy.go"},
			wantPlatform:     []string{"server", "gateway", "node"},
			wantQEMU:         true,
			wantT3ForGateway: true,
			wantRuntime:      true,
			wantAnyImage:     true,
		},
		{
			name:         "config-reference-markdown-ignored",
			files:        []string{"server/internal/config/REFERENCE.md"},
			wantPlatform: []string{},
			wantAnyImage: false,
		},
		{
			name:             "config-relay-only",
			files:            []string{"server/internal/config/relay.go"},
			wantPlatform:     []string{"server", "gateway", "relay"},
			wantT3ForGateway: true,
			wantAnyImage:     true,
		},
		{
			name:             "go-embed-sql-migration",
			files:            []string{"server/internal/store/migrations/20261213000000_sample.sql"},
			wantPlatform:     []string{"server", "gateway"},
			wantT3ForGateway: true,
			wantAnyImage:     true,
		},
		{
			name:         "runtime-dockerfile-only",
			files:        []string{"runtime/Dockerfile"},
			wantPlatform: []string{},
			wantRuntime:  true,
			wantAnyImage: true,
		},
		{
			name:             "t3code-gitlink-bump",
			files:            []string{"t3code"},
			wantPlatform:     []string{"gateway"},
			wantT3:           true,
			wantRuntime:      true,
			wantDesktop:      true,
			wantT3ForGateway: true,
			wantSDKSync:      true,
			wantAnyImage:     true,
		},
		{
			name:             "t3-build-dockerfile-triggers-artifact-gateway-and-runtime",
			files:            []string{"runtime/t3/build.Dockerfile"},
			wantPlatform:     []string{"gateway"},
			wantT3:           true,
			wantRuntime:      true,
			wantT3ForGateway: true,
			wantAnyImage:     true,
		},
		{
			name:             "operator-chart-embeds-into-gateway",
			files:            []string{"deploy/helm/opengent-operator/values.yaml"},
			wantPlatform:     []string{"gateway"},
			wantCharts:       true,
			wantT3ForGateway: true,
			wantAnyImage:     true,
		},
		{
			name:             "install-node-script-only-gateway",
			files:            []string{"deploy/scripts/install-node.sh"},
			wantPlatform:     []string{"gateway"},
			wantT3ForGateway: true,
			wantAnyImage:     true,
		},
		{
			name:             "egress-cmd-couples-node-server-gateway",
			files:            []string{"server/cmd/egress/main.go"},
			wantPlatform:     []string{"server", "gateway", "node", "egress"},
			wantQEMU:         true,
			wantT3ForGateway: true,
			wantAnyImage:     true,
		},
		{
			name:          "openapi-spec-embed-and-compat",
			files:         []string{"server/api/openapi.yaml"},
			wantPlatform:  []string{"server"},
			wantAPICompat: true,
			wantAnyImage:  true,
		},
		{
			name:             "platform-dockerfile-builds-six-without-runtime",
			files:            []string{"deploy/docker/Dockerfile"},
			wantPlatform:     allSix,
			wantQEMU:         true,
			wantT3ForGateway: true,
			wantRuntime:      false,
			wantAnyImage:     true,
		},
		{
			name:             "server-gomod-builds-six-and-runtime",
			files:            []string{"server/go.mod"},
			wantPlatform:     allSix,
			wantQEMU:         true,
			wantT3ForGateway: true,
			wantRuntime:      true,
			wantAnyImage:     true,
		},
		{
			name:             "explicit-single-target",
			files:            nil,
			extraArgs:        []string{"--targets", "gateway"},
			wantPlatform:     []string{"gateway"},
			wantT3ForGateway: true,
			wantAnyImage:     true,
		},
		{
			name:             "explicit-all-targets",
			files:            nil,
			extraArgs:        []string{"--all"},
			wantPlatform:     allSix,
			wantT3:           true,
			wantRuntime:      true,
			wantCharts:       true,
			wantQEMU:         true,
			wantT3ForGateway: true,
			wantAnyImage:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plan := runDetectWithFiles(t, repoRoot, tc.files, tc.extraArgs...)
			if !slices.Equal(plan.PlatformTargets, tc.wantPlatform) {
				t.Errorf("platform_targets = %v, want %v (reasons=%v)", plan.PlatformTargets, tc.wantPlatform, plan.Reasons)
			}
			if plan.NeedT3Artifact != tc.wantT3 {
				t.Errorf("need_t3_artifact = %v, want %v", plan.NeedT3Artifact, tc.wantT3)
			}
			if plan.NeedRuntime != tc.wantRuntime {
				t.Errorf("need_runtime = %v, want %v", plan.NeedRuntime, tc.wantRuntime)
			}
			if plan.NeedCharts != tc.wantCharts {
				t.Errorf("need_charts = %v, want %v", plan.NeedCharts, tc.wantCharts)
			}
			if plan.NeedDesktop != tc.wantDesktop {
				t.Errorf("need_desktop = %v, want %v", plan.NeedDesktop, tc.wantDesktop)
			}
			if plan.NeedQEMU != tc.wantQEMU {
				t.Errorf("need_qemu = %v, want %v", plan.NeedQEMU, tc.wantQEMU)
			}
			if plan.NeedT3ForGateway != tc.wantT3ForGateway {
				t.Errorf("need_t3_for_gateway = %v, want %v", plan.NeedT3ForGateway, tc.wantT3ForGateway)
			}
			if plan.NeedSDKSync != tc.wantSDKSync {
				t.Errorf("need_sdk_sync = %v, want %v", plan.NeedSDKSync, tc.wantSDKSync)
			}
			if plan.NeedAPICompat != tc.wantAPICompat {
				t.Errorf("need_api_compat = %v, want %v", plan.NeedAPICompat, tc.wantAPICompat)
			}
			if plan.HasAnyImage != tc.wantAnyImage {
				t.Errorf("has_any_image = %v, want %v", plan.HasAnyImage, tc.wantAnyImage)
			}
		})
	}
}

func TestDetectPublishTargetsMatchesGoListSoundness(t *testing.T) {
	if raceDetectorEnabled {
		t.Skip("shell-script and go list soundness test runs in non-race go test")
	}
	t.Parallel()
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	serverDir := filepath.Join(repoRoot, "server")

	const modPrefix = "github.com/opengent7/opengent/server/"
	cmdToTarget := map[string]string{
		"server":        "server",
		"gateway":       "gateway",
		"node":          "node",
		"egress":        "egress",
		"operator":      "operator",
		"relay":         "relay",
		"og-init":       "runtime",
		"runtime-agent": "runtime",
	}

	cmdNames := slices.Sorted(maps.Keys(cmdToTarget))
	listArgs := make([]string, 0, 4+len(cmdNames))
	listArgs = append(listArgs, "list", "-C", serverDir, "-f", "{{.ImportPath}}\t{{range .Deps}}{{.}} {{end}}")
	for _, cmdName := range cmdNames {
		listArgs = append(listArgs, "./cmd/"+cmdName)
	}
	out, listErr := exec.Command("go", listArgs...).Output() //nolint:gosec // 固定命令名列表
	if listErr != nil {
		t.Fatalf("go list ./cmd/...: %v", listErr)
	}

	pkgExpectedTargets := make(map[string]map[string]bool)
	seenCmds := make(map[string]bool, len(cmdNames))
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		importPath, depsField, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("unexpected go list output line: %q", line)
		}
		cmdName := strings.TrimPrefix(importPath, modPrefix+"cmd/")
		target, found := cmdToTarget[cmdName]
		if !found {
			t.Fatalf("unexpected cmd import path %q", importPath)
		}
		seenCmds[cmdName] = true
		for dep := range strings.FieldsSeq(depsField) {
			if !strings.HasPrefix(dep, modPrefix) {
				continue
			}
			rel := strings.TrimPrefix(dep, modPrefix)
			if pkgExpectedTargets[rel] == nil {
				pkgExpectedTargets[rel] = make(map[string]bool)
			}
			pkgExpectedTargets[rel][target] = true
		}
	}
	if len(seenCmds) != len(cmdToTarget) {
		t.Fatalf("go list returned %d commands (%v), want %d (%v)", len(seenCmds), seenCmds, len(cmdToTarget), cmdNames)
	}

	samplePkgs := []string{
		"internal/http/handler",
		"internal/service",
		"internal/gateway",
		"internal/nodeagent",
		"internal/egress",
		"internal/operator",
		"internal/relay",
		"internal/oginit",
		"internal/runtimeagent",
		"internal/snapshot",
		"internal/pki",
	}

	for _, pkg := range samplePkgs {
		wantTargets := pkgExpectedTargets[pkg]
		if len(wantTargets) == 0 {
			t.Fatalf("expected non-empty go list dependents for %s", pkg)
		}
		t.Run(pkg, func(t *testing.T) {
			t.Parallel()
			plan := runDetectWithFiles(t, repoRoot, []string{"server/" + pkg + "/probe_soundness.go"})
			got := make(map[string]bool, len(plan.PlatformTargets)+1)
			for _, pt := range plan.PlatformTargets {
				got[pt] = true
			}
			if plan.NeedRuntime {
				got["runtime"] = true
			}
			for want := range wantTargets {
				if !got[want] {
					t.Errorf("package %s: go list requires target %q, but detect-publish-targets returned %v", pkg, want, got)
				}
			}
		})
	}
}

func TestPublishChangedIncrementalExecution(t *testing.T) {
	if raceDetectorEnabled {
		t.Skip("shell-script subprocess contract test runs in non-race go test")
	}
	t.Parallel()
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	newSandbox := func(t *testing.T) (dir, logFile string, env []string) {
		t.Helper()
		dir = t.TempDir()
		helperDir := t.TempDir()
		scriptsDir := filepath.Join(dir, "scripts")
		binDir := filepath.Join(helperDir, "bin")
		logFile = filepath.Join(helperDir, "invocations.log")
		for _, d := range []string{scriptsDir, binDir, filepath.Join(dir, "admin-web", "src"), filepath.Join(dir, "docs")} {
			if err := os.MkdirAll(d, 0o750); err != nil {
				t.Fatal(err)
			}
		}

		for _, name := range []string{"detect-publish-targets.sh", "publish-changed.sh", "pr-prep.sh", "t3-version.sh"} {
			raw, readErr := os.ReadFile(filepath.Join(repoRoot, "scripts", name)) //nolint:gosec // 读取仓库内固定脚本
			if readErr != nil {
				t.Fatal(readErr)
			}
			dst := filepath.Join(scriptsDir, name)
			if err := os.WriteFile(dst, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dst, 0o700); err != nil { //nolint:gosec // 测试脚本需要执行位
				t.Fatal(err)
			}
		}

		stubScript := func(name string) {
			body := "#!/usr/bin/env bash\nprintf '%s %s\\n' " + strconv.Quote(name) + " \"$*\" >> " + strconv.Quote(logFile) + "\nexit 0\n"
			p := filepath.Join(scriptsDir, name)
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p, 0o700); err != nil { //nolint:gosec // 测试 stub 需要执行位
				t.Fatal(err)
			}
		}
		for _, stub := range []string{
			"build-image-binaries.sh",
			"build-t3-runtime.sh",
			"publish-t3-runtime.sh",
			"fetch-t3-runtime.sh",
			"build-runtime-multiarch.sh",
			"t3code-preflight.sh",
			"sync-t3code-sdk.sh",
			"package-charts.sh",
		} {
			stubScript(stub)
		}
		if err := os.WriteFile(filepath.Join(scriptsDir, "check-doc-links.mjs"), []byte("process.exit(0);\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		mockDocker := filepath.Join(binDir, "docker")
		mockDockerSrc := `#!/usr/bin/env python3
import os, sys
log_path = ` + strconv.Quote(logFile) + `
args = sys.argv[1:]
if len(args) >= 3 and args[0] == "buildx" and args[1] == "imagetools" and args[2] == "inspect":
    img = args[-1] if len(args) > 3 else ""
    missing = {x.strip() for x in os.environ.get("MOCK_MISSING_IMAGES", "").split(",") if x.strip()}
    if any(m in img for m in missing):
        sys.exit(1)
    if "--format" in args:
        print("{}")
    sys.exit(0)
if len(args) >= 2 and args[0] == "manifest" and args[1] == "inspect":
    img = args[-1] if len(args) > 2 else ""
    missing = {x.strip() for x in os.environ.get("MOCK_MISSING_IMAGES", "").split(",") if x.strip()}
    sys.exit(1 if any(m in img for m in missing) else 0)
with open(log_path, "a", encoding="utf-8") as fh:
    fh.write("docker " + " ".join(args) + "\n")
sys.exit(0)
`
		if err := os.WriteFile(mockDocker, []byte(mockDockerSrc), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(mockDocker, 0o700); err != nil { //nolint:gosec // 测试 mock docker
			t.Fatal(err)
		}

		runGit := func(workDir string, gitArgs ...string) string {
			c := exec.Command("git", gitArgs...) //nolint:gosec // 测试临时 git 仓库
			c.Dir = workDir
			c.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
				"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
			)
			out, gErr := c.CombinedOutput()
			if gErr != nil {
				t.Fatalf("git %v: %v (%s)", gitArgs, gErr, out)
			}
			return strings.TrimSpace(string(out))
		}

		t3Sub := filepath.Join(dir, "t3code")
		if err := os.MkdirAll(t3Sub, 0o750); err != nil {
			t.Fatal(err)
		}
		runGit(t3Sub, "init", "-q", "-b", "main")
		runGit(t3Sub, "commit", "--allow-empty", "-q", "-m", "t3 base")
		t3SHA := runGit(t3Sub, "rev-parse", "HEAD")

		runGit(dir, "init", "-q", "-b", "main")
		if err := os.WriteFile(filepath.Join(dir, "docs", "note.md"), []byte("v1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "admin-web", "src", "App.tsx"), []byte("export const v = 1;\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runGit(dir, "add", "docs/note.md", "admin-web/src/App.tsx", "scripts")
		runGit(dir, "update-index", "--add", "--cacheinfo", "160000,"+t3SHA+",t3code")
		runGit(dir, "commit", "-q", "-m", "base")

		env = append(append([]string{}, os.Environ()...),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		)
		return dir, logFile, env
	}

	commitFile := func(t *testing.T, dir, relPath, content, msg string) {
		t.Helper()
		full := filepath.Join(dir, relPath)
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{"add", relPath},
			{"commit", "-q", "-m", msg},
		} {
			c := exec.Command("git", args...) //nolint:gosec // 测试临时 git 仓库
			c.Dir = dir
			c.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
				"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
			)
			if out, err := c.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v (%s)", args, err, out)
			}
		}
	}

	t.Run("docs-only-skips-all", func(t *testing.T) {
		t.Parallel()
		dir, logFile, env := newSandbox(t)
		commitFile(t, dir, "docs/note.md", "v2\n", "docs: update")

		cmd := exec.Command("bash", "scripts/publish-changed.sh", "--base", "HEAD~1", "--push", "--tag-latest", "--alias-from", "v0.1.15")
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("publish-changed failed: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "nothing to build or publish") {
			t.Fatalf("expected skip message, got:\n%s", out)
		}
		if _, err := os.Stat(logFile); !os.IsNotExist(err) {
			raw, _ := os.ReadFile(logFile)
			t.Fatalf("expected 0 invocations for docs-only change, got:\n%s", raw)
		}
	})

	t.Run("admin-web-only-builds-gateway-and-aliases-rest", func(t *testing.T) {
		t.Parallel()
		dir, logFile, env := newSandbox(t)
		commitFile(t, dir, "admin-web/src/App.tsx", "export const v = 2;\n", "feat(admin-web): ui tweak")

		cmd := exec.Command("bash", "scripts/publish-changed.sh",
			"--base", "HEAD~1",
			"--version", "v0.1.16",
			"--push", "--tag-latest", "--alias-from", "v0.1.15",
		)
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("publish-changed failed: %v\n%s", err, out)
		}
		rawLog, err := os.ReadFile(logFile) //nolint:gosec // 读取测试临时日志文件
		if err != nil {
			t.Fatalf("read log: %v\noutput:\n%s", err, out)
		}
		logText := string(rawLog)
		for _, want := range []string{
			"build-image-binaries.sh --targets gateway amd64 arm64",
			"docker buildx bake -f deploy/docker/docker-bake.hcl --push gateway",
			"docker buildx imagetools create -t registry.cn-hangzhou.aliyuncs.com/opengent/gateway:latest registry.cn-hangzhou.aliyuncs.com/opengent/gateway:v0.1.16",
			"docker buildx imagetools create -t registry.cn-hangzhou.aliyuncs.com/opengent/server:v0.1.16 registry.cn-hangzhou.aliyuncs.com/opengent/server:v0.1.15",
			"docker buildx imagetools create -t registry.cn-hangzhou.aliyuncs.com/opengent/relay:v0.1.16 registry.cn-hangzhou.aliyuncs.com/opengent/relay:v0.1.15",
		} {
			if !strings.Contains(logText, want) {
				t.Errorf("log missing %q\nfull log:\n%s", want, logText)
			}
		}
		for _, forbid := range []string{
			"build-runtime-multiarch.sh",
			"build-t3-runtime.sh",
			"server:latest",
			"relay:latest",
		} {
			if strings.Contains(logText, forbid) {
				t.Errorf("log unexpectedly contains %q\nfull log:\n%s", forbid, logText)
			}
		}
	})

	t.Run("missing-alias-promotes-component-to-build", func(t *testing.T) {
		t.Parallel()
		dir, logFile, env := newSandbox(t)
		commitFile(t, dir, "admin-web/src/App.tsx", "export const v = 3;\n", "feat(admin-web): ui tweak 2")

		cmd := exec.Command("bash", "scripts/publish-changed.sh",
			"--base", "HEAD~1",
			"--version", "v0.1.16",
			"--push", "--alias-from", "v0.1.15",
		)
		cmd.Dir = dir
		cmd.Env = append(env, "MOCK_MISSING_IMAGES=relay:v0.1.15")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("publish-changed failed: %v\n%s", err, out)
		}
		rawLog, err := os.ReadFile(logFile) //nolint:gosec // 读取测试临时日志文件
		if err != nil {
			t.Fatalf("read log: %v\noutput:\n%s", err, out)
		}
		logText := string(rawLog)
		if !strings.Contains(logText, "build-image-binaries.sh --targets gateway relay amd64 arm64") {
			t.Errorf("expected relay to be promoted into build targets, got:\n%s", logText)
		}
		if !strings.Contains(logText, "docker buildx bake -f deploy/docker/docker-bake.hcl --push gateway relay") {
			t.Errorf("expected bake to build gateway and relay, got:\n%s", logText)
		}
		if strings.Contains(logText, "relay:v0.1.15") {
			t.Errorf("promoted relay should not be aliased from missing tag, got:\n%s", logText)
		}
	})

	t.Run("pr-prep-skips-image-builds-for-web-pr", func(t *testing.T) {
		t.Parallel()
		dir, logFile, env := newSandbox(t)
		commitFile(t, dir, "admin-web/src/App.tsx", "export const v = 4;\n", "fix(admin-web): button")

		cmd := exec.Command("bash", "scripts/pr-prep.sh", "--base", "HEAD~1", "--dry-run")
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("pr-prep.sh failed: %v\n%s", err, out)
		}
		text := string(out)
		if !strings.Contains(text, "publish  : gateway") {
			t.Errorf("expected incremental plan showing gateway only, got:\n%s", text)
		}
		if !strings.Contains(text, "t3code artifact unchanged") {
			t.Errorf("expected t3code skip message, got:\n%s", text)
		}
		if _, err := os.Stat(logFile); !os.IsNotExist(err) {
			raw, _ := os.ReadFile(logFile)
			t.Fatalf("pr-prep --dry-run should not invoke builders, got:\n%s", raw)
		}
	})
}

func TestWorkflowsAndDockerfileContracts(t *testing.T) {
	t.Parallel()
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("ci-yml-valid-and-ci-ok-covers-all-jobs", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "ci.yml")) //nolint:gosec // 读取仓库工作流
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Jobs map[string]struct {
				Needs any `yaml:"needs"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("ci.yml invalid YAML: %v", err)
		}
		ciOK, ok := doc.Jobs["ci-ok"]
		if !ok {
			t.Fatal("ci.yml missing ci-ok job")
		}
		rawNeeds, ok := ciOK.Needs.([]any)
		if !ok {
			t.Fatalf("ci-ok.needs has unexpected type %T", ciOK.Needs)
		}
		needSet := make(map[string]bool, len(rawNeeds))
		for _, item := range rawNeeds {
			s, _ := item.(string)
			needSet[s] = true
		}
		for jobName := range doc.Jobs {
			if jobName == "ci-ok" {
				continue
			}
			if !needSet[jobName] {
				t.Errorf("ci-ok.needs missing job %q", jobName)
			}
		}
		text := string(raw)
		if !strings.Contains(text, "github.event_name == 'pull_request' || github.event_name == 'push'") {
			t.Errorf("ci.yml changes filter should apply to both pull_request and push")
		}
	})

	t.Run("images-yml-valid-and-incremental", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "images.yml")) //nolint:gosec // 读取仓库工作流
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Jobs map[string]struct {
				Needs any    `yaml:"needs"`
				If    string `yaml:"if"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("images.yml invalid YAML: %v", err)
		}
		for _, name := range []string{"plan", "publish-prepare", "publish-build", "publish", "runtime-build", "runtime"} {
			if _, ok := doc.Jobs[name]; !ok {
				t.Errorf("images.yml missing job %q", name)
			}
		}
		if !strings.Contains(doc.Jobs["publish-prepare"].If, "needs.plan.outputs.run_publish == 'true'") {
			t.Errorf("images.yml publish-prepare job must be gated on plan.outputs.run_publish, got %q", doc.Jobs["publish-prepare"].If)
		}
		if !strings.Contains(doc.Jobs["publish-build"].If, "needs.publish-prepare.outputs.build_targets_json != '[]'") {
			t.Errorf("images.yml publish-build job must be gated on non-empty build_targets_json, got %q", doc.Jobs["publish-build"].If)
		}
		if !strings.Contains(doc.Jobs["publish"].If, "needs.plan.outputs.run_publish == 'true'") {
			t.Errorf("images.yml publish job must be gated on plan.outputs.run_publish, got %q", doc.Jobs["publish"].If)
		}
		if !strings.Contains(doc.Jobs["runtime"].If, "needs.plan.outputs.need_runtime == 'true'") {
			t.Errorf("images.yml runtime job must be gated on plan.outputs.need_runtime, got %q", doc.Jobs["runtime"].If)
		}
		text := string(raw)
		for _, want := range []string{
			"key: go-mod-${{ runner.os }}-${{ runner.arch }}-${{ hashFiles('server/go.sum', 'sdk/go/go.sum') }}",
			"key: go-build-images-${{ runner.os }}-${{ runner.arch }}-${{ hashFiles('server/go.sum') }}-${{ needs.plan.outputs.cache_week }}",
			"key: go-build-runtime-${{ runner.os }}-${{ runner.arch }}-${{ hashFiles('server/go.sum') }}-${{ needs.plan.outputs.cache_week }}",
			"key: t3-archive-v2-${{ needs.plan.outputs.t3_rev }}-${{ needs.plan.outputs.t3_recipe }}-${{ needs.plan.outputs.t3_digest }}",
			"key: t3-user-web-v2-${{ needs.plan.outputs.t3_rev }}-${{ needs.plan.outputs.t3_recipe }}-${{ needs.plan.outputs.t3_digest }}-${{ needs.plan.outputs.t3_precompress_sha }}",
			`t3_pinned="${NAMESPACE}/t3code@sha256:${digest}"`,
			`T3_DIGEST="$T3_DIGEST" make t3-fetch`,
			"--verify-manifest",
			"--write-manifest",
			`web_dist="web-prebuilt"`,
			`user_web_dist="user-web-prebuilt"`,
			"scope=platform-${TARGET}",
			"inspect_dir=$(mktemp -d)",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("images.yml missing expected compute optimization marker %q", want)
			}
		}
		if strings.Contains(text, `digest="none"`) {
			t.Error("images.yml must fail closed on T3 digest resolution and never fall back to digest=none")
		}
		if strings.Contains(text, "gateway|gateway-plugins)") {
			t.Error("images.yml gateway target must skip redundant GHA BuildKit cache export (only gateway-plugins keeps apt-get cache)")
		}
		if strings.Contains(text, "scope=platform-images") {
			t.Error("images.yml must not share a single scope=platform-images cache across unrelated targets")
		}
		if strings.Contains(text, "go-build-int-") {
			t.Error("images.yml must not restore incompatible CGO_ENABLED=1 go-build-int- cache")
		}
		var fullDoc struct {
			Jobs map[string]struct {
				Outputs map[string]string `yaml:"outputs"`
				Steps   []struct {
					ID   string            `yaml:"id"`
					Name string            `yaml:"name"`
					Uses string            `yaml:"uses"`
					If   string            `yaml:"if"`
					Env  map[string]string `yaml:"env"`
					Run  string            `yaml:"run"`
					With map[string]string `yaml:"with"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(raw, &fullDoc); err != nil {
			t.Fatalf("images.yml full unmarshal: %v", err)
		}
		for _, outKey := range []string{"t3_rev", "t3_recipe", "t3_digest", "t3_precompress_sha"} {
			if fullDoc.Jobs["plan"].Outputs[outKey] == "" {
				t.Errorf("plan job must export %q so all matrix jobs share one pinned T3 artifact digest", outKey)
			}
		}
		foundGatedT3Need := false
		for _, step := range fullDoc.Jobs["plan"].Steps {
			if step.ID == "detect" {
				norm := strings.Join(strings.Fields(step.Run), " ")
				if strings.Contains(norm, `elif [ "$run_publish" = "true" ]; then`) &&
					strings.Contains(norm, `if [ -n "$alias_from" ] && [ "$alias_from" != "$ver" ]; then`) {
					foundGatedT3Need = true
				}
			}
		}
		if !foundGatedT3Need {
			t.Error("plan detect step must gate ALIAS_TARGETS T3 digest resolution on run_publish=true and eligible alias_from != ver")
		}
		extractCaseBranch := func(script, label string) string {
			marker := label + ")\n"
			start := strings.Index(script, marker)
			if start < 0 {
				t.Fatalf("case branch %q not found", label)
			}
			rest := script[start+len(marker):]
			end := strings.Index(rest, ";;")
			if end < 0 {
				t.Fatalf("case branch %q missing ;; terminator", label)
			}
			return rest[:end]
		}
		foundQEMU := false
		foundBuildPush := false
		foundPublishPrebuildDigest := false
		for _, step := range fullDoc.Jobs["publish-build"].Steps {
			if strings.Contains(step.Run, "imagetools inspect") && strings.Contains(step.Run, "t3code:") {
				t.Error("publish-build must consume needs.plan.outputs.t3_digest instead of independently resolving mutable t3code tags")
			}
			if step.ID == "prebuild" && step.Env["T3_DIGEST"] == "${{ needs.plan.outputs.t3_digest }}" && strings.Contains(step.Run, `T3_DIGEST="$T3_DIGEST" make t3-fetch`) {
				foundPublishPrebuildDigest = true
			}
			if strings.HasPrefix(step.Uses, "docker/setup-qemu-action@") {
				foundQEMU = true
				normIf := strings.Join(strings.Fields(step.If), " ")
				if normIf != "matrix.target == 'node' || matrix.target == 'gateway-plugins'" {
					t.Errorf("publish-build QEMU step condition = %q, want exact OR of node and gateway-plugins", normIf)
				}
			}
			if step.Name == "Build and push ${{ matrix.target }}" {
				foundBuildPush = true
				gatewayBranch := extractCaseBranch(step.Run, "gateway")
				gatewayPluginsBranch := extractCaseBranch(step.Run, "gateway-plugins")
				nodeBranch := extractCaseBranch(step.Run, "node")
				egressBranch := extractCaseBranch(step.Run, "egress")
				if strings.Contains(gatewayBranch, "cache-to") || strings.Contains(gatewayBranch, "cache-from") {
					t.Errorf("gateway branch must not configure GHA BuildKit cache args, got:\n%s", gatewayBranch)
				}
				if !strings.Contains(gatewayPluginsBranch, "mode=max,scope=platform-${TARGET}") {
					t.Errorf("gateway-plugins branch must retain mode=max GHA BuildKit cache, got:\n%s", gatewayPluginsBranch)
				}
				if !strings.Contains(nodeBranch, "mode=min,scope=platform-node") {
					t.Errorf("node branch must retain mode=min GHA BuildKit cache, got:\n%s", nodeBranch)
				}
				if !strings.Contains(egressBranch, "mode=max,scope=platform-egress") {
					t.Errorf("egress branch must retain mode=max GHA BuildKit cache, got:\n%s", egressBranch)
				}
			}
		}
		if !foundQEMU {
			t.Error("publish-build missing docker/setup-qemu-action step")
		}
		if !foundBuildPush {
			t.Error("publish-build missing Build and push step")
		}
		if !foundPublishPrebuildDigest {
			t.Error("publish-build prebuild step must bind T3_DIGEST to needs.plan.outputs.t3_digest and pass it to make t3-fetch")
		}
		foundRuntimeFetchDigest := false
		for _, step := range fullDoc.Jobs["runtime-build"].Steps {
			if strings.Contains(step.Run, "imagetools inspect") && strings.Contains(step.Run, "t3code:") {
				t.Error("runtime-build must consume needs.plan.outputs.t3_digest instead of independently resolving mutable t3code tags")
			}
			if strings.Contains(step.Run, "make t3-fetch") && step.Env["T3_DIGEST"] == "${{ needs.plan.outputs.t3_digest }}" {
				foundRuntimeFetchDigest = true
			}
		}
		if !foundRuntimeFetchDigest {
			t.Error("runtime-build fetch step must bind T3_DIGEST to needs.plan.outputs.t3_digest")
		}
		foundNeedQEMU := false
		for _, step := range fullDoc.Jobs["publish-prepare"].Steps {
			normRun := strings.Join(strings.Fields(step.Run), " ")
			if strings.Contains(normRun, `if [ "$c" = "node" ] || [ "$c" = "gateway-plugins" ]; then need_qemu="true"`) {
				foundNeedQEMU = true
			}
		}
		if !foundNeedQEMU {
			t.Error("publish-prepare must set need_qemu=true in the node || gateway-plugins branch")
		}
	})

	t.Run("dockerfile-per-component-stages", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "docker", "Dockerfile")) //nolint:gosec // 读取仓库 Dockerfile
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, c := range []string{"server", "gateway", "node", "egress", "operator", "relay"} {
			for _, want := range []string{
				"AS go-build-" + c,
				"AS go-prebuilt-" + c,
				"FROM ${GO_BINARIES}-" + c + " AS bin-" + c,
			} {
				if !strings.Contains(text, want) {
					t.Errorf("deploy/docker/Dockerfile missing %q", want)
				}
			}
		}
		if !strings.Contains(text, "AS egress-caps") || !strings.Contains(text, "AS build-dirs") {
			t.Errorf("deploy/docker/Dockerfile should isolate build-dirs and egress-caps stages")
		}
		for _, want := range []string{
			"ARG USER_WEB_DIST=user-web",
			"FROM scratch AS user-web-prebuilt",
			"FROM ${USER_WEB_DIST} AS user-web-dist",
			"COPY --from=user-web-dist /opt/opengent/web /opt/opengent/web",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("deploy/docker/Dockerfile missing %q", want)
			}
		}
	})
}

func TestBuildImageBinariesSelectiveTargets(t *testing.T) {
	if raceDetectorEnabled {
		t.Skip("shell-script subprocess contract test runs in non-race go test")
	}
	t.Parallel()
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	scriptRaw, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "build-image-binaries.sh")) //nolint:gosec // 读取仓库脚本
	if err != nil {
		t.Fatal(err)
	}

	setup := func(t *testing.T) (dir, goLog string, env []string) {
		t.Helper()
		dir = t.TempDir()
		binDir := filepath.Join(dir, "bin")
		goLog = filepath.Join(dir, "go-calls.log")
		for _, d := range []string{filepath.Join(dir, "scripts"), filepath.Join(dir, "server"), binDir} {
			if err := os.MkdirAll(d, 0o750); err != nil {
				t.Fatal(err)
			}
		}
		dst := filepath.Join(dir, "scripts", "build-image-binaries.sh")
		if err := os.WriteFile(dst, scriptRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dst, 0o700); err != nil { //nolint:gosec // 测试脚本需要执行位
			t.Fatal(err)
		}
		mockGo := filepath.Join(binDir, "go")
		mockGoSrc := `#!/usr/bin/env python3
import os, sys
log_path = ` + strconv.Quote(goLog) + `
args = sys.argv[1:]
arch = os.environ.get("GOARCH", "")
out_dir = ""
pkgs = []
i = 0
while i < len(args):
    if args[i] == "-o" and i + 1 < len(args):
        out_dir = args[i + 1]
        i += 2
        continue
    if args[i].startswith("./cmd/"):
        pkgs.append(args[i])
    i += 1
with open(log_path, "a", encoding="utf-8") as fh:
    fh.write(f"{arch}:{' '.join(pkgs)}\n")
if out_dir:
    os.makedirs(out_dir, exist_ok=True)
    for p in pkgs:
        name = os.path.basename(p)
        fp = os.path.join(out_dir, name)
        with open(fp, "wb") as bf:
            bf.write(b"fake-bin-" + name.encode() + b"-" + arch.encode())
        os.chmod(fp, 0o755)
`
		if err := os.WriteFile(mockGo, []byte(mockGoSrc), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(mockGo, 0o700); err != nil { //nolint:gosec // 测试 mock go
			t.Fatal(err)
		}
		env = append(append([]string{}, os.Environ()...),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"VERSION=v0.1.16",
			"COMMIT=abcdef1234",
		)
		return dir, goLog, env
	}

	t.Run("server-only-skips-other-cmds-and-node-install", func(t *testing.T) {
		t.Parallel()
		dir, goLog, env := setup(t)
		cmd := exec.Command("bash", "scripts/build-image-binaries.sh", "--targets", "server", "amd64", "arm64")
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build-image-binaries.sh failed: %v\n%s", err, out)
		}
		raw, err := os.ReadFile(goLog) //nolint:gosec // 读取测试日志
		if err != nil {
			t.Fatal(err)
		}
		want := "amd64:./cmd/server\narm64:./cmd/server\n"
		if string(raw) != want {
			t.Fatalf("go calls = %q, want %q", string(raw), want)
		}
		if _, err := os.Stat(filepath.Join(dir, ".build", "images", "install")); !os.IsNotExist(err) {
			t.Fatalf("expected .build/images/install to be omitted when gateway is not selected")
		}
	})

	t.Run("gateway-only-builds-gateway-and-dual-arch-node-install", func(t *testing.T) {
		t.Parallel()
		dir, goLog, env := setup(t)
		cmd := exec.Command("bash", "scripts/build-image-binaries.sh", "--targets", "gateway", "amd64")
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build-image-binaries.sh failed: %v\n%s", err, out)
		}
		raw, err := os.ReadFile(goLog) //nolint:gosec // 读取测试日志
		if err != nil {
			t.Fatal(err)
		}
		want := "amd64:./cmd/gateway ./cmd/node\narm64:./cmd/node\n"
		if string(raw) != want {
			t.Fatalf("go calls = %q, want %q", string(raw), want)
		}
		if _, err := os.Stat(filepath.Join(dir, ".build", "images", "linux-amd64", "node")); !os.IsNotExist(err) {
			t.Fatalf("expected unrequested node binary to be moved out of .build/images/linux-amd64")
		}
		if _, err := os.Stat(filepath.Join(dir, ".build", "images", "linux-amd64", "gateway")); err != nil {
			t.Fatalf("missing expected gateway binary in .build/images/linux-amd64: %v", err)
		}
		for _, f := range []string{
			"opengent-node-linux-amd64",
			"opengent-node-linux-amd64.sha256",
			"opengent-node-linux-arm64",
			"opengent-node-linux-arm64.sha256",
		} {
			if _, err := os.Stat(filepath.Join(dir, ".build", "images", "install", f)); err != nil {
				t.Errorf("missing expected gateway install asset %s: %v", f, err)
			}
		}
	})

	t.Run("parallel-builds-both-archs-and-node-install", func(t *testing.T) {
		t.Parallel()
		dir, _, env := setup(t)
		cmd := exec.Command("bash", "scripts/build-image-binaries.sh", "--parallel", "--targets", "server gateway", "amd64", "arm64")
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build-image-binaries.sh --parallel failed: %v\n%s", err, out)
		}
		for _, rel := range []string{
			".build/images/linux-amd64/server",
			".build/images/linux-amd64/gateway",
			".build/images/linux-arm64/server",
			".build/images/linux-arm64/gateway",
			".build/images/install/opengent-node-linux-amd64",
			".build/images/install/opengent-node-linux-amd64.sha256",
			".build/images/install/opengent-node-linux-arm64",
			".build/images/install/opengent-node-linux-arm64.sha256",
		} {
			if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
				t.Errorf("missing expected parallel artifact %s: %v", rel, err)
			}
		}
	})

	t.Run("parallel-deduplicates-repeated-arch-args", func(t *testing.T) {
		t.Parallel()
		dir, goLog, env := setup(t)
		cmd := exec.Command("bash", "scripts/build-image-binaries.sh", "--parallel", "--targets", "server", "amd64", "amd64")
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build-image-binaries.sh --parallel amd64 amd64 failed: %v\n%s", err, out)
		}
		raw, err := os.ReadFile(goLog) //nolint:gosec // 读取测试日志
		if err != nil {
			t.Fatal(err)
		}
		want := "amd64:./cmd/server\n"
		if string(raw) != want {
			t.Fatalf("go calls = %q, want %q", string(raw), want)
		}
	})

	t.Run("parallel-propagates-background-build-failure", func(t *testing.T) {
		t.Parallel()
		dir, _, env := setup(t)
		failGo := filepath.Join(dir, "bin", "go")
		failSrc := "#!/usr/bin/env bash\nif [ \"${GOARCH:-}\" = \"arm64\" ]; then echo 'simulated arm64 failure' >&2; exit 1; fi\nexit 0\n"
		if err := os.WriteFile(failGo, []byte(failSrc), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(failGo, 0o700); err != nil { //nolint:gosec // 测试 mock go
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "scripts/build-image-binaries.sh", "--parallel", "--targets", "server", "amd64", "arm64")
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("expected failure when arm64 background build fails, got success:\n%s", out)
		}
	})

	for _, tc := range []struct {
		name     string
		parallel bool
	}{
		{name: "custom-arch-gateway-only-serial-skips-extra-node", parallel: false},
		{name: "custom-arch-gateway-only-parallel-skips-extra-node", parallel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, goLog, env := setup(t)
			args := []string{"scripts/build-image-binaries.sh"}
			if tc.parallel {
				args = append(args, "--parallel")
			}
			args = append(args, "--targets", "gateway", "386")
			cmd := exec.Command("bash", args...)
			cmd.Dir = dir
			cmd.Env = env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("build-image-binaries.sh failed: %v\n%s", err, out)
			}
			raw, err := os.ReadFile(goLog) //nolint:gosec // 读取测试日志
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			slices.Sort(lines)
			want := []string{
				"386:./cmd/gateway",
				"amd64:./cmd/node",
				"arm64:./cmd/node",
			}
			if !slices.Equal(lines, want) {
				t.Fatalf("go calls = %v, want %v", lines, want)
			}
			if _, err := os.Stat(filepath.Join(dir, ".build", "images", "linux-386", "gateway")); err != nil {
				t.Fatalf("missing expected 386 gateway binary: %v", err)
			}
			if _, err := os.Stat(filepath.Join(dir, ".build", "images", "linux-386", "node")); !os.IsNotExist(err) {
				t.Fatalf("expected custom arch linux-386 to omit unrequested node binary")
			}
			for _, f := range []string{
				"opengent-node-linux-amd64",
				"opengent-node-linux-amd64.sha256",
				"opengent-node-linux-arm64",
				"opengent-node-linux-arm64.sha256",
			} {
				if _, err := os.Stat(filepath.Join(dir, ".build", "images", "install", f)); err != nil {
					t.Errorf("missing expected gateway install asset %s: %v", f, err)
				}
			}
		})
	}
}

func TestImagesWorkflowResolveParallelInspectStrictDigest(t *testing.T) {
	if raceDetectorEnabled {
		t.Skip("shell-script subprocess contract test runs in non-race go test")
	}
	t.Parallel()
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "images.yml")) //nolint:gosec // 读取仓库工作流
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				ID  string `yaml:"id"`
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatalf("unmarshal images.yml: %v", err)
	}
	var resolveScript string
	for _, s := range wf.Jobs["publish-prepare"].Steps {
		if s.ID == "resolve" {
			resolveScript = s.Run
			break
		}
	}
	if resolveScript == "" {
		t.Fatalf("resolve step not found in images.yml publish-prepare job")
	}

	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o750); err != nil {
		t.Fatal(err)
	}
	validDigest := "sha256:" + strings.Repeat("a1", 32)
	mockDocker := filepath.Join(binDir, "docker")
	mockDockerSrc := `#!/usr/bin/env bash
ref="${@: -1}"
case "$ref" in
  */ok-valid:latest)
    printf '"%s"\n' "` + validDigest + `"
    exit 0
    ;;
  */fail-partial:latest)
    printf '"sha256:abcd"\n'
    exit 1
    ;;
  */fail-full:latest)
    printf '"%s"\n' "` + validDigest + `"
    exit 1
    ;;
  */malformed-short:latest)
    printf '"sha256:deadbeef"\n'
    exit 0
    ;;
  */malformed-upper:latest)
    printf '"sha256:` + strings.Repeat("A1", 32) + `"\n'
    exit 0
    ;;
  */malformed-multiline:latest)
    printf '"sha256:` + strings.Repeat("a1", 16) + `"\n"` + strings.Repeat("b2", 16) + `"\n'
    exit 0
    ;;
  */malformed-unclosed:latest)
    printf '"%s\n' "` + validDigest + `"
    exit 0
    ;;
  *)
    exit 1
    ;;
esac
`
	if err := os.WriteFile(mockDocker, []byte(mockDockerSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(mockDocker, 0o700); err != nil { //nolint:gosec // 测试 mock docker
		t.Fatal(err)
	}
	ghOut := filepath.Join(dir, "github_output.txt")
	if err := os.WriteFile(ghOut, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("bash", "-euo", "pipefail", "-c", resolveScript)
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, os.Environ()...),
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"NAMESPACE=registry.example.com/opengent",
		"PLAN_BUILD=gateway",
		"PLAN_ALIAS=ok-valid fail-partial fail-full malformed-short malformed-upper malformed-multiline malformed-unclosed",
		"ALIAS_FROM=latest",
		"VERSION=abc1234",
		"GITHUB_OUTPUT="+ghOut,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("resolve step script failed: %v\n%s", err, out)
	}

	outBytes, err := os.ReadFile(ghOut) //nolint:gosec // 读取测试输出文件
	if err != nil {
		t.Fatal(err)
	}
	outputs := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(outBytes)), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			outputs[k] = v
		}
	}
	if outputs["alias_targets"] != "ok-valid" {
		t.Fatalf("alias_targets = %q, want %q", outputs["alias_targets"], "ok-valid")
	}
	wantRef := "ok-valid=registry.example.com/opengent/ok-valid@" + validDigest
	if outputs["alias_refs"] != wantRef {
		t.Fatalf("alias_refs = %q, want %q", outputs["alias_refs"], wantRef)
	}
	wantBuild := "gateway fail-partial fail-full malformed-short malformed-upper malformed-multiline malformed-unclosed"
	if outputs["build_targets"] != wantBuild {
		t.Fatalf("build_targets = %q, want %q", outputs["build_targets"], wantBuild)
	}
	if outputs["primary_build_target"] != "gateway" {
		t.Fatalf("primary_build_target = %q, want %q", outputs["primary_build_target"], "gateway")
	}
	var gotJSON []string
	if err := json.Unmarshal([]byte(outputs["build_targets_json"]), &gotJSON); err != nil {
		t.Fatalf("unmarshal build_targets_json %q: %v", outputs["build_targets_json"], err)
	}
	wantSlice := strings.Fields(wantBuild)
	if !slices.Equal(gotJSON, wantSlice) {
		t.Fatalf("build_targets_json = %v, want %v", gotJSON, wantSlice)
	}
}
