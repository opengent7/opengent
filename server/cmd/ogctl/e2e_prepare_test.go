package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegisterArgsUsesStdinToken(t *testing.T) {
	install := `(set -eu; curl -fsSL 'https://opengent.test/install/node.sh' | sudo bash -s -- --url 'https://opengent.test' --mode 'docker' --enroll 'enroll.test:8443' --hub 'hub.test:8444' --server-name 'opengent.test' --ca-fingerprint 'abc123' --token-file "$og_token_file")`
	got, err := registerArgs(install)
	if err != nil {
		t.Fatal(err)
	}
	want := "--enroll enroll.test:8443 --hub hub.test:8444 --server-name opengent.test --ca-fingerprint abc123 --token-stdin"
	if got != want || strings.Contains(got, "og_token_file") {
		t.Fatalf("register args = %q, want %q", got, want)
	}
}

func TestWriteNodeTokenIsOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node-token")
	if err := os.WriteFile(path, []byte("stale"), 0o644); err != nil { //nolint:gosec // 测试旧的不安全权限会被替换
		t.Fatal(err)
	}
	if err := writeNodeToken(path, "ogn_secret"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path) //nolint:gosec // 测试临时文件
	if err != nil || info.Mode().Perm() != 0o600 || string(b) != "ogn_secret" {
		t.Fatalf("token file: mode=%o content=%q err=%v", info.Mode().Perm(), b, err)
	}
}
