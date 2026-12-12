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
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

// Check is a bounded, credential-free diagnostic result.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

func (a *AgentExec) SelfCheck(ctx context.Context) ([]Check, error) {
	out, err := a.runFor(ctx, 45*time.Second, nil, a.Self, "selfcheck", a.T3Bin)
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
	checks := make([]Check, 0, 4)
	for _, cli := range []struct {
		name, bin, cliKey string
		optional          bool
	}{
		{"t3", t3, "", false},
		{"codex", "codex", "codex", true},
		{"claude", "claude", "claude-code", true},
	} {
		realPath := ""
		if realBinDir != "" {
			realPath = filepath.Join(realBinDir, cli.bin)
		}
		// 模块化/裁剪版 Runtime 镜像仍保留 /opt/opengent/bin 包装脚本；若清单未声明该 CLI，
		// 且未通过通道 C 覆盖或租户自定义层安装真实二进制，则标记为 skip 避免因包装脚本返回 127 误报失败（D-143）。
		if cli.optional && hasManifest && !installedCLIs[cli.cliKey] && !hasOptionalCLIBinary(home, cli.cliKey, realPath) {
			checks = append(checks, Check{Name: cli.name, Status: "skip", Detail: "not included in runtime image"})
			continue
		}
		out, err := run(ctx, cli.bin)
		c := Check{Name: cli.name, Status: "pass", Detail: "version command succeeded"}
		switch {
		case cli.optional && errors.Is(err, exec.ErrNotFound):
			c.Status, c.Detail = "skip", "not installed"
		case err != nil:
			c.Status, c.Detail = "fail", "version command failed"
		default:
			if version := cliVersion.Find(out); len(version) > 0 {
				c.Detail = string(version)
			}
		}
		checks = append(checks, c)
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
	return append(checks, c)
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
	m, err := domain.ParseRuntimeManifestJSON(raw)
	if err != nil {
		return nil, false
	}
	installed := make(map[string]bool, len(m.CLIs))
	for k := range m.CLIs {
		installed[k] = true
	}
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
				installed[frag.Key] = true
			}
		}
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
