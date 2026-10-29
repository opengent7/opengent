package qwencode

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

func TestConfigureProviderInstanceShape(t *testing.T) {
	agent := adapter.ACPAgent{
		Key: Key, DisplayName: "Qwen Code", Version: "0.25.3", Args: []string{"--acp"}, AuthMethodID: "openai",
		ModelProviderType: "openai", Wrapper: "qwen",
	}
	cases := []struct {
		name     string
		provider adapter.ModelProvider
		env      map[string]string
		models   []string
	}{
		{
			name: "substituted provider",
			provider: adapter.ModelProvider{
				ID: "mp_1", Substitute: true, Type: "openai", BaseURL: "http://127.0.0.1:7447/p/mp_1", APIKey: "og-ph-abc",
				Models: []adapter.Model{{Slug: "qwen3-coder-plus", Name: "Qwen3 Coder"}, {Slug: "qwen3-max"}},
			},
			env: map[string]string{EnvBaseURL: "http://127.0.0.1:7447/p/mp_1", EnvAPIKey: "og-ph-abc", EnvModel: "qwen3-coder-plus"},
			// 只有经 OPENAI_MODEL 指定的第一个模型可用，并写成 Qwen Code 的 ACP 模型 ID。
			models: []string{"$runtime|openai|qwen3-coder-plus(openai)"},
		},
		{
			name:     "official endpoint without models",
			provider: adapter.ModelProvider{Type: "openai", APIKey: "og-ph-x"},
			env:      map[string]string{EnvBaseURL: "https://api.openai.com/v1", EnvAPIKey: "og-ph-x"},
			models:   []string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := Configure(agent, tc.provider)
			if len(o.Env) != len(tc.env) {
				t.Fatalf("env = %v, want %v", o.Env, tc.env)
			}
			for k, v := range tc.env {
				if o.Env[k] != v {
					t.Errorf("env %s = %q, want %q", k, o.Env[k], v)
				}
			}
			if len(o.Files) != 0 {
				t.Fatalf("no files expected (system settings live in the image): %+v", o.Files)
			}
			if !regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`).MatchString(o.InstanceID) {
				t.Fatalf("invalid T3 provider instance id %q", o.InstanceID)
			}
			raw, err := json.Marshal(o.Instance)
			if err != nil {
				t.Fatal(err)
			}
			// 与 t3code acpRegistry 驱动（source=local）的设置结构一致（A3 核对）；customModels 是字符串数组。
			want := `{"config":{"authMethodId":"openai","commandArgs":["--acp"],"commandPath":"/opt/opengent/bin/qwen",` +
				`"customModels":` + mustJSON(t, tc.models) + `,"source":"local"},"displayName":"Qwen Code","driver":"acpRegistry","enabled":true}`
			if string(raw) != want {
				t.Fatalf("instance JSON:\n got %s\nwant %s", raw, want)
			}
		})
	}
}

func TestConfigureDefaults(t *testing.T) {
	o := Configure(adapter.ACPAgent{Key: Key}, adapter.ModelProvider{Type: "openai", APIKey: "k"})
	cfg := o.Instance["config"].(map[string]any)
	if o.Instance["displayName"] != "Qwen Code" || cfg["authMethodId"] != "openai" || strings.Join(cfg["commandArgs"].([]string), " ") != "--acp" {
		t.Fatalf("defaults: %+v", o.Instance)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestWrapperScript 执行镜像中的包装脚本 runtime/bin/qwen：拒绝登录子命令、未安装时报错、把 OPENGENT_QWEN_* 映射为
// OPENAI_* 并固定认证方式后执行 current/opengent-entry。
func TestWrapperScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script")
	}
	wrapper, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "..", "runtime", "bin", "qwen"))
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	run := func(env []string, args ...string) (string, int) {
		cmd := exec.Command("/bin/sh", append([]string{wrapper}, args...)...) //nolint:gosec // 测试固定脚本
		cmd.Env = append([]string{"HOME=" + home, "PATH=/usr/bin:/bin"}, env...)
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), code
	}
	if out, code := run(nil, "--acp"); code != 127 || !strings.Contains(out, "not installed") {
		t.Fatalf("not installed: code=%d out=%s", code, out)
	}
	ver := filepath.Join(home, ".opengent", "acp", Key, "0.25.3")
	if err := os.MkdirAll(ver, 0o700); err != nil {
		t.Fatal(err)
	}
	fake := "#!/bin/sh\necho \"args=$*\"\necho \"key=$OPENAI_API_KEY url=$OPENAI_BASE_URL model=$OPENAI_MODEL auth=$QWEN_DEFAULT_AUTH_TYPE sys=$QWEN_CODE_SYSTEM_SETTINGS_PATH\"\n"
	if err := os.WriteFile(filepath.Join(ver, "cli.js"), []byte(fake), 0o700); err != nil { //nolint:gosec // 测试脚本需要可执行
		t.Fatal(err)
	}
	if err := os.Symlink("cli.js", filepath.Join(ver, "opengent-entry")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("0.25.3", filepath.Join(home, ".opengent", "acp", Key, "current")); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		env  []string
		args []string
		code int
		want []string
	}{
		{name: "auth subcommand", args: []string{"auth", "qwen-oauth"}, code: 1, want: []string{"disabled"}},
		{name: "login after flags", args: []string{"--debug", "login"}, code: 1, want: []string{"disabled"}},
		{
			name: "platform provider wins", args: []string{"--acp"},
			env:  []string{"OPENAI_API_KEY=member", "OPENGENT_QWEN_API_KEY=og-ph-1", "OPENGENT_QWEN_BASE_URL=http://127.0.0.1:7447/p/mp_1", "OPENGENT_QWEN_MODEL=qwen3-coder-plus"},
			want: []string{"args=--acp", "key=og-ph-1 url=http://127.0.0.1:7447/p/mp_1 model=qwen3-coder-plus auth=openai sys=/etc/qwen-code/settings.json"},
		},
		{
			name: "member env kept without platform provider", args: []string{"-p", "hi"},
			env:  []string{"OPENAI_API_KEY=member", "OPENAI_BASE_URL=https://llm.example.com/v1"},
			want: []string{"args=-p hi", "key=member url=https://llm.example.com/v1 model= auth=openai"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, code := run(tc.env, tc.args...)
			if code != tc.code {
				t.Fatalf("exit %d, want %d: %s", code, tc.code, out)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Fatalf("output missing %q:\n%s", w, out)
				}
			}
		})
	}
}
