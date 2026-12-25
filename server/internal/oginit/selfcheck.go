package oginit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

const SelfCheckTimeout = 75 * time.Second

func (a *AgentExec) SelfCheck(ctx context.Context) ([]Check, error) {
	out, err := a.runFor(ctx, SelfCheckTimeout, nil, a.Self, "selfcheck", a.T3Bin)
	if err != nil {
		return nil, errors.New("agent selfcheck subprocess failed")
	}
	var checks []Check
	err = json.Unmarshal(out, &checks)
	return checks, err
}

func RunSelfCheck(ctx context.Context, home, t3 string) []Check {
	return selfCheckWithOptions(ctx, home, t3, domain.RuntimeManifestPath, "/usr/local/bin", func(ctx context.Context, bin string) ([]byte, error) {
		path, err := exec.LookPath(bin)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, path, "--version").Output() //nolint:gosec // fixed executable names from the Runtime image
	})
}

var cliVersion = regexp.MustCompile(`\b[0-9]{1,12}\.[0-9]{1,12}\.[0-9]{1,12}(?:[-+][A-Za-z0-9.-]{1,80})?\b`)

func selfCheck(ctx context.Context, home, t3 string, run func(context.Context, string) ([]byte, error)) []Check {
	return selfCheckWithOptions(ctx, home, t3, "", "", run)
}

func selfCheckWithOptions(ctx context.Context, home, t3, manifestPath, realBinDir string, run func(context.Context, string) ([]byte, error)) []Check {
	installedCLIs, hasManifest := loadSelfCheckManifestCLIs(manifestPath)
	checks := make([]Check, 8)
	runCLICheck := func(name, bin, cliKey string, optional bool) Check {
		realPath := ""
		if realBinDir != "" {
			realPath = filepath.Join(realBinDir, bin)
		}
		if optional && hasManifest && !installedCLIs[cliKey] && !hasOptionalCLIBinary(home, cliKey, realPath) {
			return Check{Name: name, Status: "skip", Detail: "not included in runtime image"}
		}
		out, err := run(ctx, bin)
		c := Check{Name: name, Status: "pass", Detail: "version command succeeded"}
		switch {
		case optional && errors.Is(err, exec.ErrNotFound):
			if hasManifest && installedCLIs[cliKey] {
				c.Status, c.Detail = "fail", "declared CLI binary not found"
			} else {
				c.Status, c.Detail = "skip", "not installed"
			}
		case err != nil:
			c.Status, c.Detail = "fail", "version command failed"
		default:
			if version := cliVersion.Find(out); len(version) > 0 {
				c.Detail = string(version)
			}
		}
		return c
	}

	type cliCheckSpec struct {
		idx               int
		name, bin, cliKey string
		optional          bool
	}
	cliSpecs := [...]cliCheckSpec{
		{0, "t3", t3, "", false},
		{1, "codex", "codex", "codex", true},
		{2, "claude", "claude", "claude-code", true},
		{4, "opencode", "opencode", "opencode", true},
		{5, "pi", "pi", "pi", true},
		{6, "antigravity", "agy", "antigravity", true},
	}

	var wg sync.WaitGroup
	wg.Add(len(cliSpecs))
	for _, spec := range cliSpecs {
		go func(spec cliCheckSpec) {
			defer wg.Done()
			checks[spec.idx] = runCLICheck(spec.name, spec.bin, spec.cliKey, spec.optional)
		}(spec)
	}

	c := Check{Name: "home_writable", Status: "pass", Detail: "temporary file created and removed"}
	f, err := os.CreateTemp(home, ".opengent-selfcheck-*")
	if err == nil {
		err = f.Close()
		err = errors.Join(err, os.Remove(f.Name()))
	}
	if err != nil {
		c.Status, c.Detail = "fail", "home temporary file check failed"
	}
	checks[3] = c
	checks[7] = checkCapabilityAdapters(home)

	wg.Wait()
	return checks
}

func checkCapabilityAdapters(home string) Check {
	info, err := os.Stat(home)
	if err != nil || !info.IsDir() {
		return Check{Name: "capability_adapters", Status: "fail", Detail: "home directory unavailable for capability adapters"}
	}
	targets := []string{".claude", ".codex", filepath.Join(".config", "opencode"), filepath.Join(".pi", "agent")}
	for _, rel := range targets {
		cur := home
		for _, seg := range strings.Split(rel, string(filepath.Separator)) {
			cur = filepath.Join(cur, seg)
			st, serr := os.Stat(cur)
			if errors.Is(serr, os.ErrNotExist) {
				break
			}
			if serr != nil || !st.IsDir() {
				return Check{Name: "capability_adapters", Status: "fail", Detail: "adapter path obstructed: " + filepath.ToSlash(rel)}
			}
			probe, perr := os.CreateTemp(cur, ".opengent-adapter-check-*")
			if perr != nil {
				return Check{Name: "capability_adapters", Status: "fail", Detail: "adapter directory not writable: " + filepath.ToSlash(rel)}
			}
			cerr := errors.Join(probe.Close(), os.Remove(probe.Name()))
			if cerr != nil {
				return Check{Name: "capability_adapters", Status: "fail", Detail: "adapter directory cleanup failed: " + filepath.ToSlash(rel)}
			}
		}
	}
	return Check{Name: "capability_adapters", Status: "pass", Detail: "adapter directories ready"}
}

func loadSelfCheckManifestCLIs(manifestPath string) (map[string]bool, bool) {
	if manifestPath == "" {
		return nil, false
	}
	f, err := os.Open(manifestPath) //nolint:gosec // 仅读取固定镜像只读清单或单测临时文件
	if err != nil {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, domain.MaxRuntimeManifestBytes+1))
	_ = f.Close()
	if err != nil || len(raw) > domain.MaxRuntimeManifestBytes {
		return nil, false
	}
	m, err := domain.DecodeRuntimeManifestBase(raw)
	if err != nil {
		return nil, false
	}
	var frags []domain.RuntimeCLIFragment
	fragDir := filepath.Join(filepath.Dir(manifestPath), "runtime.d", "cli")
	if entries, err := os.ReadDir(fragDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			ff, err := os.Open(filepath.Join(fragDir, e.Name())) //nolint:gosec // 固定只读片段目录
			if err != nil {
				continue
			}
			fraw, rerr := io.ReadAll(io.LimitReader(ff, domain.MaxRuntimeCLIFragmentBytes+1))
			_ = ff.Close()
			if rerr != nil || len(fraw) > domain.MaxRuntimeCLIFragmentBytes {
				continue
			}
			if frag, perr := domain.ParseRuntimeCLIFragmentJSON(fraw); perr == nil {
				frags = append(frags, frag)
			}
		}
	}
	m, err = domain.MergeRuntimeCLIFragments(m, frags)
	if err != nil {
		return nil, false
	}
	installed := make(map[string]bool, len(m.CLIs))
	for k := range m.CLIs {
		installed[k] = true
	}
	return installed, true
}

func hasOptionalCLIBinary(home, cliKey, realPath string) bool {
	if home != "" && cliKey != "" && isExecutableFile(filepath.Join(home, ".opengent", "cli", cliKey, "current", "opengent-entry")) {
		return true
	}
	return realPath != "" && isExecutableFile(realPath)
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path) //nolint:gosec // 仅检查镜像固定路径与 agent 主目录下的已知 CLI 入口
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}
