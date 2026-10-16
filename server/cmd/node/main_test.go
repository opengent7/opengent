package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegistrationToken(t *testing.T) {
	if got, err := registrationToken("", "", true, strings.NewReader("ogn_test\n")); err != nil || got != "ogn_test" {
		t.Fatalf("stdin token: %q %v", got, err)
	}
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("ogn_file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := registrationToken("", path, false, nil); err != nil || got != "ogn_file" {
		t.Fatalf("file token: %q %v", got, err)
	}
	if err := os.Chmod(path, 0o644); err != nil { //nolint:gosec // 测试故意制造不安全权限并验证拒绝
		t.Fatal(err)
	}
	if _, err := registrationToken("", path, false, nil); err == nil {
		t.Fatal("world-readable token file must be rejected")
	}
	if _, err := registrationToken("", "", false, nil); err == nil {
		t.Fatal("missing token source must be rejected")
	}
}
