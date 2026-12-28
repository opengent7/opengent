package magpieplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestHostLogUTF8TruncationAndErrorClassAllowlist(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	dir := t.TempDir()
	pkgJSON := `{"name":"log-fixture","version":"1.0.0","type":"module","main":"index.mjs"}`
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(pkgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	pluginJS := `export async function LogFixture() {
  console.log("中".repeat(8000));
  const bad = new Error("SECRET_MSG_LEAK");
  bad.name = "SECRET_CUSTOM_NAME\nINJECTED";
  bad.code = "E_CUSTOM_SECRET_CODE";
  Promise.reject(bad);
  const ok = new TypeError("SECRET_TYPE_MSG");
  ok.code = "ECONNRESET";
  Promise.reject(ok);
  await new Promise((r) => setTimeout(r, 20));
  return {
    async config(cfg) {
      cfg.provider["log-fixture"] = { name: "Log Fixture", api: "https://example.com/v1", models: {} };
    },
  };
}`
	if err := os.WriteFile(filepath.Join(dir, "index.mjs"), []byte(pluginJS), 0o600); err != nil {
		t.Fatal(err)
	}
	hostPath, err := filepath.Abs("host.mjs")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, nodeBin, hostPath) //nolint:gosec // test executes embedded host.mjs via resolved node binary
	reqLine, _ := json.Marshal(map[string]any{"id": 1, "method": "init", "params": map[string]any{"target_dir": dir}})
	cmd.Stdin = bytes.NewReader(append(reqLine, '\n'))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("host.mjs failed: %v stderr=%s", err, stderr.String())
	}
	errOut := stderr.String()
	for _, secret := range []string{"SECRET_MSG_LEAK", "SECRET_CUSTOM_NAME", "INJECTED", "E_CUSTOM_SECRET_CODE", "SECRET_TYPE_MSG"} {
		if strings.Contains(errOut, secret) {
			t.Fatalf("untrusted error field %q leaked into stderr: %s", secret, errOut)
		}
	}
	if !strings.Contains(errOut, "unhandled plugin rejection: Error\n") {
		t.Fatalf("expected unknown error class downgraded to Error, got stderr:\n%s", errOut)
	}
	if !strings.Contains(errOut, "unhandled plugin rejection: TypeError (ECONNRESET)\n") {
		t.Fatalf("expected known TypeError (ECONNRESET) preserved, got stderr:\n%s", errOut)
	}
	lines := strings.Split(strings.TrimSuffix(errOut, "\n"), "\n")
	foundChinese := false
	for _, l := range lines {
		if strings.Contains(l, "中") {
			foundChinese = true
			if len(l)+1 > 16*1024 {
				t.Fatalf("truncated UTF-8 log line exceeded 16 KiB: %d bytes", len(l)+1)
			}
			if !utf8.ValidString(l) {
				t.Fatal("truncated UTF-8 log line split a multi-byte rune")
			}
		}
	}
	if !foundChinese {
		t.Fatalf("expected truncated Chinese log line in stderr:\n%s", errOut)
	}
}
