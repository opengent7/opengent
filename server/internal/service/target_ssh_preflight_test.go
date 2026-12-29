package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSSHPreflightRequiresAndReportsSystemdCapabilityBoundary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, systemctl, want string
		v2, success           bool
	}{
		{"missing", "", "requires systemd", true, false},
		{"failed probe", "echo systemd 257; exit 1", "unable to query version", true, false},
		{"invalid output", "echo systemd next", ">= 245", true, false},
		{"old systemd", "echo systemd 244", ">= 245", true, false},
		{"legacy cgroups", "echo systemd 257", "requires cgroup v2", false, false},
		{"minimum version", "echo systemd 245", "systemd: 245", true, true},
		{"current version", "echo 'systemd 257 (257.8)'; echo '+PAM'", "systemd: 257", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			for name, body := range map[string]string{
				"systemctl": tc.systemctl, "uname": "echo test", "id": "echo 1000", "sudo": "exit 0",
				"curl": "exit 0", "df": "echo filesystem", "tail": "read -r line; echo \"$line\"",
			} {
				if body == "" {
					continue
				}
				stub, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				_, err = stub.WriteString("#!/bin/sh\n" + body + "\n")
				if err == nil {
					err = unix.Fchmod(int(stub.Fd()), 0o700)
				}
				if err := errors.Join(err, stub.Close()); err != nil {
					t.Fatal(err)
				}
			}
			if tc.v2 {
				if err := os.WriteFile(filepath.Join(dir, "controllers"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			script := strings.Replace(sshPreflight, "/sys/fs/cgroup/cgroup.controllers", "./controllers", 1)
			cmd := exec.CommandContext(t.Context(), "bash", "-s")
			cmd.Dir, cmd.Env, cmd.Stdin = dir, []string{"PATH=" + dir}, strings.NewReader(script)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.success || !strings.Contains(string(out), tc.want) {
				t.Fatalf("preflight err=%v output=%s", err, out)
			}
			if tc.success && (!strings.Contains(string(out), "data_protection") || !strings.Contains(string(out), "in_place_identity_repair")) {
				t.Fatal("missing node capability guidance")
			}
		})
	}
}
