package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
)

func buildOGInitTestBinary(t *testing.T) (ogInitBin, clientSymlink string) {
	t.Helper()
	binDir := t.TempDir()
	ogInitBin = filepath.Join(binDir, "og-init")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", ogInitBin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build og-init: %v\n%s", err, string(out))
	}
	clientSymlink = filepath.Join(binDir, "og-tokendrop-client")
	if err := os.Symlink("og-init", clientSymlink); err != nil {
		t.Fatalf("create og-tokendrop-client symlink: %v", err)
	}
	return ogInitBin, clientSymlink
}

func isTrustedSubprocessParentDir(dir string) bool {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	euid := uint32(os.Geteuid()) //nolint:gosec // G115: effective uid is non-negative on Unix
	cur := string(filepath.Separator)
	parts := strings.Split(strings.TrimPrefix(filepath.Clean(resolved), string(filepath.Separator)), string(filepath.Separator))
	for _, part := range append([]string{""}, parts...) {
		if part != "" {
			cur = filepath.Join(cur, part)
		}
		info, lerr := os.Lstat(cur)
		if lerr != nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
			return false
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return false
		}
		if euid == 0 && st.Uid != 0 {
			return false
		}
		if euid != 0 && st.Uid != 0 && st.Uid != euid {
			return false
		}
	}
	return true
}

func newShortSubprocessDir(t *testing.T, prefix string) string {
	t.Helper()
	candidates := []string{os.TempDir()}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		candidates = append(candidates, xdg)
	}
	if os.Geteuid() == 0 {
		candidates = append(candidates, "/run")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, home)
	}
	if wd, err := os.Getwd(); err == nil && wd != "" {
		candidates = append(candidates, wd)
	}
	for _, base := range candidates {
		if !isTrustedSubprocessParentDir(base) {
			continue
		}
		dir, err := os.MkdirTemp(base, prefix)
		if err != nil {
			continue
		}
		if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: private 0700 test directory
			_ = os.RemoveAll(dir)
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		return dir
	}
	t.Fatal("no trusted non-group/world-writable test directory available")
	return ""
}

func TestOGInitTokenDropClientSubprocessE2E(t *testing.T) {
	t.Parallel()

	ogInitBin, clientSymlink := buildOGInitTestBinary(t)

	base := newShortSubprocessDir(t, "oginit-e2e-")
	stateDir := filepath.Join(base, "rt")
	if err := os.MkdirAll(filepath.Join(stateDir, "identity"), 0o700); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(base, "td.sock")

	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu      sync.Mutex
		curCred = oginit.PeerCred{UID: 10050, GID: 10050, PID: 1234}
	)
	srv := &oginit.TokenDropServer{
		PeerCred: func(net.Conn) (oginit.PeerCred, error) {
			mu.Lock()
			defer mu.Unlock()
			return curCred, nil
		},
		AllowedUID:          10050,
		HasAllowedUID:       true,
		AllowedGID:          10050,
		RequireGID:          true,
		DenyUIDs:            []uint32{0, 10001, 10002},
		RuntimeStateDir:     stateDir,
		RuntimeUID:          10002,
		RuntimeGID:          10002,
		ExpectedInstanceID:  "ins_e2e_1",
		ExpectedPlacementID: "plm_e2e_1",
		VerifyTmpfs:         func(string, uint32, uint32) error { return nil },
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.ServeContext(ctx, lis) }()
	t.Cleanup(func() {
		cancel()
		_ = lis.Close()
		<-done
	})

	runBin := func(bin string, args []string, extraEnv []string, stdin []byte) (stdout, stderr string, err error) {
		cctx, ccancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer ccancel()
		cmd := exec.CommandContext(cctx, bin, args...)
		cmd.Env = append(os.Environ(), extraEnv...)
		cmd.Stdin = bytes.NewReader(stdin)
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err = cmd.Run()
		return outBuf.String(), errBuf.String(), err
	}

	t.Run("symlink client with --socket writes 0600 bootstrap-token", func(t *testing.T) {
		tok := "ogi_symlink_flag_token_111111"
		wire, err := oginit.EncodeTokenDropFrame(oginit.TokenDropFrame{
			Version:     1,
			InstanceID:  "ins_e2e_1",
			PlacementID: "plm_e2e_1",
			RunID:       "op_e2e.1",
			Token:       tok,
		})
		if err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runBin(clientSymlink, []string{"--socket", sockPath}, nil, wire)
		if err != nil {
			t.Fatalf("og-tokendrop-client failed: %v (stdout=%q stderr=%q)", err, stdout, stderr)
		}
		if stderr != "" {
			t.Fatalf("expected empty stderr, got %q", stderr)
		}
		var resp oginit.TokenDropResponse
		if uerr := json.Unmarshal(bytes.TrimSpace([]byte(stdout)), &resp); uerr != nil || !resp.OK {
			t.Fatalf("stdout = %q, uerr = %v", stdout, uerr)
		}
		tokPath := filepath.Join(stateDir, "identity", oginit.TokenDropTokenFile)
		got, err := os.ReadFile(tokPath)
		if err != nil || string(got) != tok {
			t.Fatalf("bootstrap-token = %q, err = %v; want %q", string(got), err, tok)
		}
		info, err := os.Lstat(tokPath)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("bootstrap-token mode = %v, err = %v; want 0600", info, err)
		}
	})

	t.Run("symlink client with OPENGENT_TOKENDROP_SOCKET env works with zero args", func(t *testing.T) {
		tok := "ogi_symlink_env_token_222222"
		wire, err := oginit.EncodeTokenDropFrame(oginit.TokenDropFrame{
			Version:     1,
			InstanceID:  "ins_e2e_1",
			PlacementID: "plm_e2e_1",
			RunID:       "op_e2e.2",
			Repair:      true,
			Token:       tok,
		})
		if err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runBin(clientSymlink, nil, []string{oginit.EnvTokenDropSocket + "=" + sockPath}, wire)
		if err != nil {
			t.Fatalf("og-tokendrop-client env failed: %v (stdout=%q stderr=%q)", err, stdout, stderr)
		}
		if stderr != "" {
			t.Fatalf("expected empty stderr, got %q", stderr)
		}
		var resp oginit.TokenDropResponse
		if uerr := json.Unmarshal(bytes.TrimSpace([]byte(stdout)), &resp); uerr != nil || !resp.OK {
			t.Fatalf("stdout = %q, uerr = %v", stdout, uerr)
		}
		got, err := os.ReadFile(filepath.Join(stateDir, "identity", oginit.TokenDropTokenFile))
		if err != nil || string(got) != tok {
			t.Fatalf("bootstrap-token = %q, err = %v; want %q", string(got), err, tok)
		}
	})

	t.Run("og-init tokendrop-client subcommand succeeds", func(t *testing.T) {
		tok := "ogi_subcmd_client_token_333333"
		wire, err := oginit.EncodeTokenDropFrame(oginit.TokenDropFrame{
			Version:     1,
			InstanceID:  "ins_e2e_1",
			PlacementID: "plm_e2e_1",
			RunID:       "op_e2e.3",
			Token:       tok,
		})
		if err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runBin(ogInitBin, []string{"tokendrop-client", "--socket", sockPath}, nil, wire)
		if err != nil {
			t.Fatalf("og-init tokendrop-client failed: %v (stdout=%q stderr=%q)", err, stdout, stderr)
		}
		if stderr != "" {
			t.Fatalf("expected empty stderr, got %q", stderr)
		}
		var resp oginit.TokenDropResponse
		if uerr := json.Unmarshal(bytes.TrimSpace([]byte(stdout)), &resp); uerr != nil || !resp.OK {
			t.Fatalf("stdout = %q, uerr = %v", stdout, uerr)
		}
		got, err := os.ReadFile(filepath.Join(stateDir, "identity", oginit.TokenDropTokenFile))
		if err != nil || string(got) != tok {
			t.Fatalf("bootstrap-token = %q, err = %v; want %q", string(got), err, tok)
		}
	})

	secretTok := "ogi_never_leak_this_secret_987654"
	mismatchWire, err := oginit.EncodeTokenDropFrame(oginit.TokenDropFrame{
		Version:     1,
		InstanceID:  "ins_wrong",
		PlacementID: "plm_e2e_1",
		RunID:       "op_e2e.4",
		Token:       secretTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	oversizeWire := append(bytes.Repeat([]byte("x"), oginit.MaxTokenDropFrameBytes+10), '\n')
	invalidJSONWire := []byte(`{"v":1,"token":"` + secretTok + `"` + "\n")

	errCases := []struct {
		name     string
		args     []string
		stdin    []byte
		setup    func()
		wantCode string
	}{
		{
			name:     "invalid json frame",
			args:     []string{"--socket", sockPath},
			stdin:    invalidJSONWire,
			wantCode: oginit.ErrCodeTokenDropInvalidFrame,
		},
		{
			name:     "oversize frame",
			args:     []string{"--socket", sockPath},
			stdin:    oversizeWire,
			wantCode: oginit.ErrCodeTokenDropFrameTooLarge,
		},
		{
			name:     "mismatched instance_id frame",
			args:     []string{"--socket", sockPath},
			stdin:    mismatchWire,
			wantCode: oginit.ErrCodeTokenDropWriteFailed,
		},
		{
			name:  "unauthorized peer",
			args:  []string{"--socket", sockPath},
			stdin: mismatchWire,
			setup: func() {
				mu.Lock()
				curCred = oginit.PeerCred{UID: 10001, GID: 10001, PID: 1234}
				mu.Unlock()
			},
			wantCode: oginit.ErrCodeTokenDropWriteFailed,
		},
		{
			name:     "unknown flag rejected",
			args:     []string{"--bogus"},
			stdin:    mismatchWire,
			wantCode: oginit.ErrCodeTokenDropInvalidFrame,
		},
		{
			name:     "extra positional arg rejected",
			args:     []string{"--socket", sockPath, "unexpected"},
			stdin:    mismatchWire,
			wantCode: oginit.ErrCodeTokenDropInvalidFrame,
		},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			curCred = oginit.PeerCred{UID: 10050, GID: 10050, PID: 1234}
			mu.Unlock()
			if tc.setup != nil {
				tc.setup()
			}
			stdout, stderr, err := runBin(clientSymlink, tc.args, nil, tc.stdin)
			if err == nil {
				t.Fatalf("expected non-zero exit for %s, stdout=%q", tc.name, stdout)
			}
			var resp oginit.TokenDropResponse
			if uerr := json.Unmarshal(bytes.TrimSpace([]byte(stdout)), &resp); uerr != nil {
				t.Fatalf("expected structured JSON error on stdout, got %q (%v)", stdout, uerr)
			}
			if resp.OK || resp.ErrorCode != tc.wantCode {
				t.Fatalf("resp = %+v, want OK=false ErrorCode=%s", resp, tc.wantCode)
			}
			if strings.Contains(stdout, secretTok) || strings.Contains(stderr, secretTok) {
				t.Fatalf("secret token leaked! stdout=%q stderr=%q", stdout, stderr)
			}
		})
	}
}

func TestOGInitTokenDropServeSubprocessMatrix(t *testing.T) {
	t.Parallel()

	ogInitBin, _ := buildOGInitTestBinary(t)
	base := newShortSubprocessDir(t, "oginit-srv-")

	writeEnv := func(name, content string, perm os.FileMode) string {
		t.Helper()
		p := filepath.Join(base, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, perm); err != nil { //nolint:gosec // G302: test fixture sets explicit permission boundary
			t.Fatal(err)
		}
		return p
	}

	secretTok := "ogi_subprocess_secret_token_777888"
	validEnv := writeEnv("valid-env.json", `{"OPENGENT_INSTANCE_ID":"ins_srv_1","OPENGENT_PLACEMENT_ID":"plm_srv_1"}`, 0o600)
	leakedTunnelEnv := writeEnv("leaked-tunnel.json", `{"OPENGENT_INSTANCE_ID":"ins_srv_1","OPENGENT_PLACEMENT_ID":"plm_srv_1","OPENGENT_TUNNEL_TOKEN":"`+secretTok+`"}`, 0o600)
	leakedBootstrapEnv := writeEnv("leaked-bootstrap.json", `{"OPENGENT_INSTANCE_ID":"ins_srv_1","OPENGENT_PLACEMENT_ID":"plm_srv_1","OPENGENT_BOOTSTRAP_TOKEN":"`+secretTok+`"}`, 0o600)
	permEnv := writeEnv("perm-0644.json", `{"OPENGENT_INSTANCE_ID":"ins_srv_1","OPENGENT_PLACEMENT_ID":"plm_srv_1"}`, 0o644)

	regularFileAtSock := filepath.Join(base, "not-a-sock")
	if err := os.WriteFile(regularFileAtSock, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}

	failCases := []struct {
		name      string
		args      []string
		wantInErr string
	}{
		{
			name:      "missing --env-file",
			args:      []string{"tokendrop-serve", "--socket", filepath.Join(base, "a.sock")},
			wantInErr: "--env-file",
		},
		{
			name:      "unknown --skip-tmpfs flag rejected",
			args:      []string{"tokendrop-serve", "--socket", filepath.Join(base, "a.sock"), "--env-file", validEnv, "--skip-tmpfs"},
			wantInErr: "invalid tokendrop-serve arguments",
		},
		{
			name:      "unknown --allow-root flag rejected",
			args:      []string{"tokendrop-serve", "--socket", filepath.Join(base, "a.sock"), "--env-file", validEnv, "--allow-root"},
			wantInErr: "invalid tokendrop-serve arguments",
		},
		{
			name:      "leaked OPENGENT_TUNNEL_TOKEN rejected without echoing token",
			args:      []string{"tokendrop-serve", "--socket", filepath.Join(base, "a.sock"), "--env-file", leakedTunnelEnv},
			wantInErr: "OPENGENT_TUNNEL_TOKEN",
		},
		{
			name:      "leaked OPENGENT_BOOTSTRAP_TOKEN rejected without echoing token",
			args:      []string{"tokendrop-serve", "--socket", filepath.Join(base, "a.sock"), "--env-file", leakedBootstrapEnv},
			wantInErr: "OPENGENT_BOOTSTRAP_TOKEN",
		},
		{
			name:      "permissive 0644 env-file rejected",
			args:      []string{"tokendrop-serve", "--socket", filepath.Join(base, "a.sock"), "--env-file", permEnv},
			wantInErr: "0600 or stricter",
		},
		{
			name:      "disallowed --peer-user root rejected",
			args:      []string{"tokendrop-serve", "--socket", filepath.Join(base, "a.sock"), "--env-file", validEnv, "--peer-user", "root"},
			wantInErr: "disallowed uid 0",
		},
		{
			name:      "missing --peer-user rejected",
			args:      []string{"tokendrop-serve", "--socket", filepath.Join(base, "a.sock"), "--env-file", validEnv, "--peer-user", "og-definitely-nonexistent-user-xyz"},
			wantInErr: "lookup peer user",
		},
	}

	for _, tc := range failCases {
		t.Run(tc.name, func(t *testing.T) {
			cctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(cctx, ogInitBin, tc.args...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err := cmd.Run()
			if err == nil {
				t.Fatalf("expected non-zero exit for %s", tc.name)
			}
			if !strings.Contains(stderr.String(), tc.wantInErr) {
				t.Fatalf("stderr = %q, want substring %q", stderr.String(), tc.wantInErr)
			}
			if strings.Contains(stdout.String(), secretTok) || strings.Contains(stderr.String(), secretTok) {
				t.Fatalf("secret leaked! stdout=%q stderr=%q", stdout.String(), stderr.String())
			}
		})
	}

	curUser, err := user.Current()
	if err != nil {
		return
	}
	curUID, parseErr := strconv.Atoi(curUser.Uid)
	if parseErr != nil || curUID == 0 || curUID == 10001 || curUID == 10002 {
		return
	}

	t.Run("rejects untrusted group/world-writable or symlink socket parent dir", func(t *testing.T) {
		for _, mode := range []os.FileMode{0o775, 0o777} {
			d := filepath.Join(base, "unsafe-"+mode.String())
			if err := os.Mkdir(d, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(d, mode); err != nil { //nolint:gosec // G302: intentional unsafe parent dir fixture
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(d, 0o700) }) //nolint:gosec // G302: restore cleanup permissions

			cctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			cmd := exec.CommandContext(cctx, ogInitBin,
				"tokendrop-serve",
				"--socket", filepath.Join(d, "td.sock"),
				"--env-file", validEnv,
				"--peer-user", curUser.Username,
			)
			out, err := cmd.CombinedOutput()
			cancel()
			if err == nil || !strings.Contains(string(out), "group- or world-writable") {
				t.Fatalf("mode %#o err=%v out=%q, want group- or world-writable rejection", mode, err, string(out))
			}
		}

		cctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		cmd := exec.CommandContext(cctx, ogInitBin,
			"tokendrop-serve",
			"--socket", "/tmp/oginit-reject.sock",
			"--env-file", validEnv,
			"--peer-user", curUser.Username,
		)
		out, err := cmd.CombinedOutput()
		cancel()
		if err == nil {
			t.Fatalf("expected /tmp socket rejection, out=%q", string(out))
		}

		linkParent := filepath.Join(base, "link-parent")
		if err := os.Symlink(base, linkParent); err != nil {
			t.Fatal(err)
		}
		cctx2, cancel2 := context.WithTimeout(t.Context(), 5*time.Second)
		cmd2 := exec.CommandContext(cctx2, ogInitBin,
			"tokendrop-serve",
			"--socket", filepath.Join(linkParent, "td.sock"),
			"--env-file", validEnv,
			"--peer-user", curUser.Username,
		)
		out2, err2 := cmd2.CombinedOutput()
		cancel2()
		if err2 == nil || !strings.Contains(string(out2), "symlink") {
			t.Fatalf("symlink parent err=%v out=%q, want symlink rejection", err2, string(out2))
		}
	})

	t.Run("refuses existing regular file at socket path without deleting it", func(t *testing.T) {
		cctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, ogInitBin,
			"tokendrop-serve",
			"--socket", regularFileAtSock,
			"--env-file", validEnv,
			"--peer-user", curUser.Username,
		)
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("expected failure when regular file exists at socket path, out=%q", string(out))
		}
		got, err := os.ReadFile(regularFileAtSock)
		if err != nil || string(got) != "precious" {
			t.Fatalf("regular file damaged: got=%q err=%v", string(got), err)
		}
	})

	t.Run("live serve binds 0660 socket and removes it cleanly on SIGTERM", func(t *testing.T) {
		liveSock := filepath.Join(base, "live.sock")
		stateDir := filepath.Join(base, "rt")
		if err := os.MkdirAll(filepath.Join(stateDir, "identity"), 0o700); err != nil {
			t.Fatal(err)
		}

		cctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, ogInitBin,
			"tokendrop-serve",
			"--socket", liveSock,
			"--env-file", validEnv,
			"--peer-user", curUser.Username,
			"--state-dir", stateDir,
		)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			t.Fatalf("start tokendrop-serve: %v", err)
		}

		deadline := time.Now().Add(3 * time.Second)
		var sockInfo os.FileInfo
		for time.Now().Before(deadline) {
			info, lerr := os.Lstat(liveSock)
			if lerr == nil && info.Mode()&os.ModeSocket != 0 && info.Mode().Perm() == 0o660 {
				sockInfo = info
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if sockInfo == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("tokendrop-serve did not bind 0660 socket in time (stderr=%q)", stderr.String())
		}

		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("send SIGTERM: %v", err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("tokendrop-serve exited with error on SIGTERM: %v (stderr=%q)", err, stderr.String())
		}
		if _, err := os.Lstat(liveSock); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("live socket was not removed on SIGTERM exit: %v", err)
		}
	})
}
