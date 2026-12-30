package oginit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func writeTestBootstrapEnvFile(t *testing.T, dir, name string, data []byte, perm os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, perm); err != nil { //nolint:gosec // G302: test fixture sets explicit permission boundary
		t.Fatal(err)
	}
	return p
}

func testEffectiveUID() uint32 {
	return uint32(os.Geteuid()) //nolint:gosec // G115: effective uid is non-negative on Unix
}

func testEffectiveGID() uint32 {
	return uint32(os.Getegid()) //nolint:gosec // G115: effective gid is non-negative on Unix
}

func newTrustedSocketTestDir(t *testing.T, prefix string) string {
	t.Helper()
	euid := testEffectiveUID()
	candidates := []string{os.TempDir()}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		candidates = append(candidates, xdg)
	}
	if euid == 0 {
		candidates = append(candidates, "/run")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, home)
	}
	if wd, err := os.Getwd(); err == nil && wd != "" {
		candidates = append(candidates, wd)
	}
	for _, base := range candidates {
		if _, err := validateTrustedSocketParentDir(base, euid); err != nil {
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
		if _, err := validateTrustedSocketParentDir(dir, euid); err != nil {
			_ = os.RemoveAll(dir)
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		return dir
	}
	t.Fatalf("no trusted non-group/world-writable test directory available for euid %d", euid)
	return ""
}

type fakeStatFileInfo struct {
	name string
	mode os.FileMode
	uid  uint32
	gid  uint32
}

func (f fakeStatFileInfo) Name() string       { return f.name }
func (f fakeStatFileInfo) Size() int64        { return 0 }
func (f fakeStatFileInfo) Mode() os.FileMode  { return f.mode }
func (f fakeStatFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeStatFileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeStatFileInfo) Sys() any           { return &syscall.Stat_t{Uid: f.uid, Gid: f.gid} }

func TestValidateTrustedSocketParentDirMatrix(t *testing.T) {
	t.Parallel()

	metaCases := []struct {
		name    string
		uid     uint32
		mode    os.FileMode
		euid    uint32
		wantErr string
	}{
		{"root 0755 as root", 0, os.ModeDir | 0o755, 0, ""},
		{"root 0750 as root", 0, os.ModeDir | 0o750, 0, ""},
		{"root 0700 as root", 0, os.ModeDir | 0o700, 0, ""},
		{"non-root 0700 as root rejected", 1000, os.ModeDir | 0o700, 0, "owned by uid 0"},
		{"non-root 0755 as root rejected", 1000, os.ModeDir | 0o755, 0, "owned by uid 0"},
		{"root 0755 as non-root allowed", 0, os.ModeDir | 0o755, 1000, ""},
		{"self 0700 as non-root allowed", 1000, os.ModeDir | 0o700, 1000, ""},
		{"other user 0700 as non-root rejected", 2000, os.ModeDir | 0o700, 1000, "owned by uid 0 or 1000"},
		{"0770 group-writable as root rejected", 0, os.ModeDir | 0o770, 0, "group- or world-writable"},
		{"0775 group-writable as root rejected", 0, os.ModeDir | 0o775, 0, "group- or world-writable"},
		{"0720 group-writable as root rejected", 0, os.ModeDir | 0o720, 0, "group- or world-writable"},
		{"0777 world-writable as root rejected", 0, os.ModeDir | 0o777, 0, "group- or world-writable"},
		{"0702 world-writable as root rejected", 0, os.ModeDir | 0o702, 0, "group- or world-writable"},
		{"sticky 01777 (/tmp) as root rejected", 0, os.ModeDir | os.ModeSticky | 0o777, 0, "group- or world-writable"},
		{"0770 group-writable as non-root rejected", 1000, os.ModeDir | 0o770, 1000, "group- or world-writable"},
		{"0775 group-writable as non-root rejected", 1000, os.ModeDir | 0o775, 1000, "group- or world-writable"},
		{"0720 group-writable as non-root rejected", 1000, os.ModeDir | 0o720, 1000, "group- or world-writable"},
		{"0777 world-writable as non-root rejected", 1000, os.ModeDir | 0o777, 1000, "group- or world-writable"},
		{"0702 world-writable as non-root rejected", 1000, os.ModeDir | 0o702, 1000, "group- or world-writable"},
		{"sticky 01777 as non-root rejected", 0, os.ModeDir | os.ModeSticky | 0o777, 1000, "group- or world-writable"},
		{"regular file rejected", 0, 0o600, 0, "not a directory"},
		{"symlink rejected", 0, os.ModeSymlink | 0o777, 0, "not a directory"},
	}

	for _, tc := range metaCases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateTrustedDirMeta("/run/opengent", tc.uid, tc.mode, tc.euid)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}

	walkCases := []struct {
		name     string
		parent   string
		euid     uint32
		entries  map[string]fakeStatFileInfo
		links    map[string]string
		wantPath string
		wantErr  string
	}{
		{
			name:   "linux /run/opengent root 0755 allowed",
			parent: "/run/opengent",
			euid:   0,
			entries: map[string]fakeStatFileInfo{
				"/":             {name: "/", mode: os.ModeDir | 0o755, uid: 0},
				"/run":          {name: "run", mode: os.ModeDir | 0o755, uid: 0},
				"/run/opengent": {name: "opengent", mode: os.ModeDir | 0o755, uid: 0},
			},
			wantPath: "/run/opengent",
		},
		{
			name:   "linux root-owned intermediate symlink /var/run -> /run allowed",
			parent: "/var/run/opengent",
			euid:   0,
			entries: map[string]fakeStatFileInfo{
				"/":             {name: "/", mode: os.ModeDir | 0o755, uid: 0},
				"/var":          {name: "var", mode: os.ModeDir | 0o755, uid: 0},
				"/var/run":      {name: "run", mode: os.ModeSymlink | 0o777, uid: 0},
				"/run":          {name: "run", mode: os.ModeDir | 0o755, uid: 0},
				"/run/opengent": {name: "opengent", mode: os.ModeDir | 0o750, uid: 0},
			},
			links:    map[string]string{"/var/run": "/run"},
			wantPath: "/run/opengent",
		},
		{
			name:   "linux root-owned relative symlink /var/run -> ../run allowed",
			parent: "/var/run/opengent",
			euid:   0,
			entries: map[string]fakeStatFileInfo{
				"/":             {name: "/", mode: os.ModeDir | 0o755, uid: 0},
				"/var":          {name: "var", mode: os.ModeDir | 0o755, uid: 0},
				"/var/run":      {name: "run", mode: os.ModeSymlink | 0o777, uid: 0},
				"/run":          {name: "run", mode: os.ModeDir | 0o755, uid: 0},
				"/run/opengent": {name: "opengent", mode: os.ModeDir | 0o700, uid: 0},
			},
			links:    map[string]string{"/var/run": "../run"},
			wantPath: "/run/opengent",
		},
		{
			name:   "root-owned final symlink parent rejected",
			parent: "/var/run",
			euid:   0,
			entries: map[string]fakeStatFileInfo{
				"/":        {name: "/", mode: os.ModeDir | 0o755, uid: 0},
				"/var":     {name: "var", mode: os.ModeDir | 0o755, uid: 0},
				"/var/run": {name: "run", mode: os.ModeSymlink | 0o777, uid: 0},
				"/run":     {name: "run", mode: os.ModeDir | 0o755, uid: 0},
			},
			links:   map[string]string{"/var/run": "/run"},
			wantErr: "must not be a symlink",
		},
		{
			name:   "non-root intermediate symlink rejected",
			parent: "/opt/link/sub",
			euid:   1000,
			entries: map[string]fakeStatFileInfo{
				"/":             {name: "/", mode: os.ModeDir | 0o755, uid: 0},
				"/opt":          {name: "opt", mode: os.ModeDir | 0o755, uid: 0},
				"/opt/link":     {name: "link", mode: os.ModeSymlink | 0o777, uid: 1000},
				"/opt/real":     {name: "real", mode: os.ModeDir | 0o700, uid: 1000},
				"/opt/real/sub": {name: "sub", mode: os.ModeDir | 0o700, uid: 1000},
			},
			links:   map[string]string{"/opt/link": "/opt/real"},
			wantErr: "owned by uid 0",
		},
		{
			name:   "root-owned intermediate symlink pointing to world-writable /tmp rejected",
			parent: "/var/tmp-link/opengent",
			euid:   0,
			entries: map[string]fakeStatFileInfo{
				"/":             {name: "/", mode: os.ModeDir | 0o755, uid: 0},
				"/var":          {name: "var", mode: os.ModeDir | 0o755, uid: 0},
				"/var/tmp-link": {name: "tmp-link", mode: os.ModeSymlink | 0o777, uid: 0},
				"/tmp":          {name: "tmp", mode: os.ModeDir | os.ModeSticky | 0o777, uid: 0},
				"/tmp/opengent": {name: "opengent", mode: os.ModeDir | 0o700, uid: 0},
			},
			links:   map[string]string{"/var/tmp-link": "/tmp"},
			wantErr: "group- or world-writable",
		},
		{
			name:   "symlink loop rejected",
			parent: "/a/sub",
			euid:   0,
			entries: map[string]fakeStatFileInfo{
				"/":  {name: "/", mode: os.ModeDir | 0o755, uid: 0},
				"/a": {name: "a", mode: os.ModeSymlink | 0o777, uid: 0},
				"/b": {name: "b", mode: os.ModeSymlink | 0o777, uid: 0},
			},
			links:   map[string]string{"/a": "/b", "/b": "/a"},
			wantErr: "exceeds symlink limit",
		},
		{
			name:   "non-root ancestor rejected for euid 0",
			parent: "/run/opengent",
			euid:   0,
			entries: map[string]fakeStatFileInfo{
				"/":             {name: "/", mode: os.ModeDir | 0o755, uid: 0},
				"/run":          {name: "run", mode: os.ModeDir | 0o755, uid: 1000},
				"/run/opengent": {name: "opengent", mode: os.ModeDir | 0o700, uid: 0},
			},
			wantErr: "owned by uid 0",
		},
	}

	for _, tc := range walkCases {
		t.Run(tc.name, func(t *testing.T) {
			lstatFn := func(p string) (os.FileInfo, error) {
				if fi, ok := tc.entries[p]; ok {
					return fi, nil
				}
				return nil, os.ErrNotExist
			}
			readlinkFn := func(p string) (string, error) {
				if target, ok := tc.links[p]; ok {
					return target, nil
				}
				return "", os.ErrInvalid
			}
			got, _, err := walkTrustedSocketParentDir(tc.parent, tc.euid, false, lstatFn, readlinkFn)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.wantPath {
				t.Fatalf("canonical path = %q, want %q", got, tc.wantPath)
			}
		})
	}
}

func TestTokenDropBootstrapEnvOwnerAndModeMatrix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		uid     uint32
		mode    os.FileMode
		euid    int
		wantErr string
	}{
		{"root owns 0600 as root", 0, 0o600, 0, ""},
		{"root owns 0400 as root", 0, 0o400, 0, ""},
		{"non-root owns 0600 as root", 1000, 0o600, 0, "owned by uid 0"},
		{"root owns 0644 as root", 0, 0o644, 0, "0600 or stricter"},
		{"root owns 0640 as root", 0, 0o640, 0, "0600 or stricter"},
		{"root owns 0604 as root", 0, 0o604, 0, "0600 or stricter"},
		{"setuid bit rejected", 0, 0o600 | os.ModeSetuid, 0, "special mode bits"},
		{"setgid bit rejected", 0, 0o600 | os.ModeSetgid, 0, "special mode bits"},
		{"sticky bit rejected", 0, 0o600 | os.ModeSticky, 0, "special mode bits"},
		{"directory rejected", 0, os.ModeDir | 0o700, 0, "regular file"},
		{"symlink rejected", 0, os.ModeSymlink | 0o600, 0, "regular file"},
		{"non-root 0600 passes", 1000, 0o600, 1000, ""},
		{"non-root 0400 passes", 1000, 0o400, 1000, ""},
		{"non-root 0644 fails", 1000, 0o644, 1000, "0600 or stricter"},
		{"non-root 0640 fails", 1000, 0o640, 1000, "0600 or stricter"},
		{"non-root 0604 fails", 1000, 0o604, 1000, "0600 or stricter"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateTokenDropEnvFileOwnerAndMode(tc.uid, tc.mode, tc.euid)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestTokenDropBootstrapEnvBoundaryMatrix(t *testing.T) {
	t.Parallel()

	secretValue := "ogi_super_secret_leaked_bootstrap_999111"
	dir := t.TempDir()

	validJSON := []byte(`{"OPENGENT_INSTANCE_ID":"ins_cloudvm_1","OPENGENT_PLACEMENT_ID":"plm_cloudvm_1","OPENGENT_PERSISTENT_CONTROL_REQUIRED":"1","OPENGENT_TOKENDROP_SOCKET":"/run/opengent/tokendrop.sock","OPENGENT_TUNNEL_ENROLL":"enroll.example:8443"}`)
	validPath := writeTestBootstrapEnvFile(t, dir, "valid.json", validJSON, 0o600)
	got, err := loadTokenDropBootstrapEnv(validPath, 1000)
	if err != nil {
		t.Fatalf("load valid bootstrap env: %v", err)
	}
	if got.InstanceID != "ins_cloudvm_1" || got.PlacementID != "plm_cloudvm_1" {
		t.Fatalf("got identity = %+v", got)
	}

	if os.Geteuid() != 0 {
		if _, err := loadTokenDropBootstrapEnv(validPath, 0); err == nil || !strings.Contains(err.Error(), "owned by uid 0") {
			t.Fatalf("euid=0 on non-root file err = %v, want owned by uid 0", err)
		}
	}

	symlinkPath := filepath.Join(dir, "env-link.json")
	if err := os.Symlink(validPath, symlinkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := loadTokenDropBootstrapEnv(symlinkPath, 1000); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink env-file err = %v, want symlink error", err)
	}

	subDir := filepath.Join(dir, "env-dir")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := loadTokenDropBootstrapEnv(subDir, 1000); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("directory env-file err = %v, want regular file error", err)
	}

	fifoPath := filepath.Join(dir, "env.fifo")
	if err := unix.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadTokenDropBootstrapEnv(fifoPath, 1000); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("fifo env-file err = %v, want regular file error", err)
	}

	if _, err := loadTokenDropBootstrapEnv(filepath.Join(dir, "missing.json"), 1000); err == nil {
		t.Fatal("missing env-file accepted")
	}
	if _, err := loadTokenDropBootstrapEnv("relative/env.json", 1000); err == nil {
		t.Fatal("relative env-file accepted")
	}

	for _, perm := range []os.FileMode{0o644, 0o640, 0o604} {
		p := writeTestBootstrapEnvFile(t, dir, "perm-"+perm.String()+".json", validJSON, perm)
		if _, err := loadTokenDropBootstrapEnv(p, 1000); err == nil || !strings.Contains(err.Error(), "0600 or stricter") {
			t.Fatalf("perm %#o err = %v, want 0600 or stricter", perm, err)
		}
	}

	strictPath := writeTestBootstrapEnvFile(t, dir, "strict-0400.json", validJSON, 0o400)
	if _, err := loadTokenDropBootstrapEnv(strictPath, 1000); err != nil {
		t.Fatalf("0400 env-file rejected: %v", err)
	}

	oversizePayload := append([]byte(`{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1","PAD":"`), bytes.Repeat([]byte("a"), maxTokenDropEnvFileBytes)...)
	oversizePayload = append(oversizePayload, []byte(`"}`)...)
	oversizePath := writeTestBootstrapEnvFile(t, dir, "oversize.json", oversizePayload, 0o600)
	if _, err := loadTokenDropBootstrapEnv(oversizePath, 1000); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversize env-file err = %v, want exceeds", err)
	}

	jsonCases := []struct {
		name    string
		payload string
		wantErr string
	}{
		{"empty file", "", "malformed json"},
		{"malformed json with secret", `{"OPENGENT_INSTANCE_ID":"ins_1","SECRET":"` + secretValue + `"`, "malformed json"},
		{"json null", `null`, "json object"},
		{"json array", `["ins_1"]`, "json object"},
		{"trailing json object", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1"}{}`, "trailing json"},
		{"trailing garbage", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1"} garbage`, "trailing json"},
		{"non-string number value", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1","NUM":1}`, "must be strings"},
		{"null field value", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1","X":null}`, "must be strings"},
		{"nested object value", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1","X":{}}`, "must be strings"},
		{"duplicate key", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_INSTANCE_ID":"ins_2","OPENGENT_PLACEMENT_ID":"plm_1"}`, "duplicate key"},
		{"missing instance id", `{"OPENGENT_PLACEMENT_ID":"plm_1"}`, tokenDropEnvInstanceID},
		{"empty instance id", `{"OPENGENT_INSTANCE_ID":"","OPENGENT_PLACEMENT_ID":"plm_1"}`, tokenDropEnvInstanceID},
		{"missing placement id", `{"OPENGENT_INSTANCE_ID":"ins_1"}`, tokenDropEnvPlacementID},
		{"empty placement id", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":""}`, tokenDropEnvPlacementID},
		{"control char in instance id", `{"OPENGENT_INSTANCE_ID":"ins_1\u0000` + secretValue + `","OPENGENT_PLACEMENT_ID":"plm_1"}`, tokenDropEnvInstanceID},
		{"space in placement id", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm 1"}`, tokenDropEnvPlacementID},
		{"too long instance id", `{"OPENGENT_INSTANCE_ID":"` + strings.Repeat("a", 129) + `","OPENGENT_PLACEMENT_ID":"plm_1"}`, tokenDropEnvInstanceID},
		{"leaked tunnel token exact", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1","OPENGENT_TUNNEL_TOKEN":"` + secretValue + `"}`, tokenDropEnvTunnelToken},
		{"leaked tunnel token trimmed", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1"," OPENGENT_TUNNEL_TOKEN ":"` + secretValue + `"}`, tokenDropEnvTunnelToken},
		{"leaked tunnel token empty value", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1","OPENGENT_TUNNEL_TOKEN":""}`, tokenDropEnvTunnelToken},
		{"leaked bootstrap token exact", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1","OPENGENT_BOOTSTRAP_TOKEN":"` + secretValue + `"}`, tokenDropEnvBootstrapTok},
		{"leaked bootstrap token trimmed", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1"," OPENGENT_BOOTSTRAP_TOKEN ":"` + secretValue + `"}`, tokenDropEnvBootstrapTok},
		{"leaked bootstrap token empty value", `{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1","OPENGENT_BOOTSTRAP_TOKEN":""}`, tokenDropEnvBootstrapTok},
	}

	for _, tc := range jsonCases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTestBootstrapEnvFile(t, dir, strings.ReplaceAll(tc.name, " ", "_")+".json", []byte(tc.payload), 0o600)
			_, err := loadTokenDropBootstrapEnv(p, 1000)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("load(%s) err = %v, want substring %q", tc.name, err, tc.wantErr)
			}
			if strings.Contains(err.Error(), secretValue) {
				t.Fatalf("load(%s) leaked secret in error: %v", tc.name, err)
			}
		})
	}
}

func TestTokenDropPeerUserResolutionMatrix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		peerUser  string
		lookupRes *user.User
		lookupErr error
		wantUID   uint32
		wantGID   uint32
		wantErr   string
	}{
		{"empty username", "", nil, nil, 0, 0, "invalid"},
		{"whitespace username", "og tokendrop", nil, nil, 0, 0, "invalid"},
		{"missing user", "og-missing", nil, user.UnknownUserError("og-missing"), 0, 0, "lookup peer user"},
		{"nil user without error", "og-nil", nil, nil, 0, 0, "lookup peer user"},
		{"non-numeric uid", "og-bad", &user.User{Uid: "abc", Gid: "10050"}, nil, 0, 0, "invalid uid"},
		{"negative uid", "og-neg", &user.User{Uid: "-1", Gid: "10050"}, nil, 0, 0, "invalid uid"},
		{"overflow uint32 uid", "og-ovf", &user.User{Uid: "4294967296", Gid: "10050"}, nil, 0, 0, "invalid uid"},
		{"max uint32 uid", "og-maxu32", &user.User{Uid: "4294967295", Gid: "10050"}, nil, 0, 0, "invalid uid"},
		{"above int32 uid", "og-max31", &user.User{Uid: "2147483648", Gid: "10050"}, nil, 0, 0, "invalid uid"},
		{"non-numeric gid", "og-badg", &user.User{Uid: "10050", Gid: "xyz"}, nil, 0, 0, "invalid gid"},
		{"negative gid", "og-negg", &user.User{Uid: "10050", Gid: "-2"}, nil, 0, 0, "invalid gid"},
		{"overflow gid", "og-ovfg", &user.User{Uid: "10050", Gid: "4294967296"}, nil, 0, 0, "invalid gid"},
		{"root uid 0 rejected", "root", &user.User{Uid: "0", Gid: "0"}, nil, 0, 0, "disallowed uid 0"},
		{"agent uid 10001 rejected", "agent", &user.User{Uid: "10001", Gid: "10001"}, nil, 0, 0, "disallowed uid 10001"},
		{"runtime uid 10002 rejected", "og-runtime", &user.User{Uid: "10002", Gid: "10002"}, nil, 0, 0, "disallowed uid 10002"},
		{"valid peer user", DefaultTokenDropPeerUser, &user.User{Uid: "10050", Gid: "10051"}, nil, 10050, 10051, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			uid, gid, err := resolveTokenDropPeerUser(tc.peerUser, func(string) (*user.User, error) {
				return tc.lookupRes, tc.lookupErr
			})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if uid != tc.wantUID || gid != tc.wantGID {
				t.Fatalf("got uid=%d gid=%d, want %d/%d", uid, gid, tc.wantUID, tc.wantGID)
			}
		})
	}

	cfg := TokenDropServeConfig{
		SocketPath: DefaultTokenDropSocketPath,
		EnvFile:    "/etc/opengent/bootstrap-env.json",
		PeerUser:   DefaultTokenDropPeerUser,
		StateDir:   "/var/lib/opengent-runtime",
	}
	srv := buildTokenDropServer(cfg, tokenDropBootstrapIdentity{InstanceID: "ins_1", PlacementID: "plm_1"}, 10050, 10051, tokenDropServeDeps{})
	if !srv.HasAllowedUID || srv.AllowedUID != 10050 || !srv.RequireGID || srv.AllowedGID != 10051 {
		t.Fatalf("unexpected peer auth config: %+v", srv)
	}
	if !slices.Equal(srv.DenyUIDs, []uint32{0, 10001, 10002}) {
		t.Fatalf("DenyUIDs = %v, want [0 10001 10002]", srv.DenyUIDs)
	}
	if srv.RuntimeStateDir != RuntimeStateDir || srv.RuntimeUID != 10002 || srv.RuntimeGID != 10002 || !srv.ChownTokenFile {
		t.Fatalf("unexpected runtime state config: %+v", srv)
	}
	if srv.ExpectedInstanceID != "ins_1" || srv.ExpectedPlacementID != "plm_1" {
		t.Fatalf("unexpected expected ids: %+v", srv)
	}
	if srv.PeerCred != nil || srv.VerifyTmpfs != nil {
		t.Fatal("production TokenDropServer must not override PeerCred or VerifyTmpfs")
	}
}

func TestParseTokenDropServeArgsMatrix(t *testing.T) {
	t.Parallel()

	cfg, err := ParseTokenDropServeArgs([]string{"--env-file", "/etc/opengent/bootstrap-env.json"})
	if err != nil {
		t.Fatalf("defaults parse: %v", err)
	}
	if cfg.SocketPath != DefaultTokenDropSocketPath || cfg.PeerUser != DefaultTokenDropPeerUser || cfg.StateDir != RuntimeStateDir {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	cfg, err = ParseTokenDropServeArgs([]string{
		"--socket", DefaultTokenDropSocketPath,
		"--env-file", "/etc/opengent/bootstrap-env.json",
	})
	if err != nil {
		t.Fatalf("nocloud ExecStart parse: %v", err)
	}
	if cfg.EnvFile != "/etc/opengent/bootstrap-env.json" {
		t.Fatalf("unexpected env-file: %+v", cfg)
	}

	badArgSets := []struct {
		name string
		args []string
	}{
		{"missing env-file", []string{"--socket", "/run/opengent/tokendrop.sock"}},
		{"relative socket", []string{"--socket", "tokendrop.sock", "--env-file", "/etc/opengent/bootstrap-env.json"}},
		{"root socket", []string{"--socket", "/", "--env-file", "/etc/opengent/bootstrap-env.json"}},
		{"trailing slash socket", []string{"--socket", "/run/opengent/", "--env-file", "/etc/opengent/bootstrap-env.json"}},
		{"relative env-file", []string{"--env-file", "bootstrap-env.json"}},
		{"relative state-dir", []string{"--env-file", "/etc/opengent/bootstrap-env.json", "--state-dir", "state"}},
		{"empty peer-user", []string{"--env-file", "/etc/opengent/bootstrap-env.json", "--peer-user", ""}},
		{"unknown skip-tmpfs flag", []string{"--env-file", "/etc/opengent/bootstrap-env.json", "--skip-tmpfs"}},
		{"unknown allow-root flag", []string{"--env-file", "/etc/opengent/bootstrap-env.json", "--allow-root"}},
		{"extra positional arg", []string{"--env-file", "/etc/opengent/bootstrap-env.json", "extra"}},
	}
	for _, tc := range badArgSets {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseTokenDropServeArgs(tc.args); err == nil {
				t.Fatalf("ParseTokenDropServeArgs(%v) accepted invalid args", tc.args)
			}
		})
	}
}

func TestTokenDropSocketBindingAndCleanupMatrix(t *testing.T) {
	euid := testEffectiveUID()
	base := newTrustedSocketTestDir(t, "td-")

	t.Run("relative path rejected", func(t *testing.T) {
		if _, err := bindTokenDropSocket("relative.sock", 10050, euid, tokenDropServeDeps{}); err == nil {
			t.Fatal("relative socket path accepted")
		}
	})

	t.Run("group-writable and world-writable parent dirs rejected before creating subdirs or binding", func(t *testing.T) {
		unsafeModes := []struct {
			name string
			mode os.FileMode
		}{
			{"0770", 0o770},
			{"0775", 0o775},
			{"0720", 0o720},
			{"0777", 0o777},
			{"0702", 0o702},
			{"01777", os.ModeSticky | 0o777},
		}
		for _, tc := range unsafeModes {
			t.Run(tc.name, func(t *testing.T) {
				d := filepath.Join(base, "unsafe-"+tc.name)
				if err := os.Mkdir(d, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(d, tc.mode); err != nil { //nolint:gosec // G302: intentional unsafe parent dir fixture
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(d, 0o700) }) //nolint:gosec // G302: restore cleanup permissions

				directSock := filepath.Join(d, "td.sock")
				if _, err := bindTokenDropSocket(directSock, 10050, euid, tokenDropServeDeps{}); err == nil || !strings.Contains(err.Error(), "group- or world-writable") {
					t.Fatalf("direct sock in %s err = %v, want group- or world-writable", tc.name, err)
				}
				if _, err := os.Lstat(directSock); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("socket created in unsafe dir %s: %v", tc.name, err)
				}

				nestedParent := filepath.Join(d, "never-created")
				nestedSock := filepath.Join(nestedParent, "td.sock")
				if _, err := bindTokenDropSocket(nestedSock, 10050, euid, tokenDropServeDeps{}); err == nil || !strings.Contains(err.Error(), "group- or world-writable") {
					t.Fatalf("nested sock under %s err = %v, want group- or world-writable", tc.name, err)
				}
				if _, err := os.Lstat(nestedParent); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("nested subdir was created under unsafe dir %s: %v", tc.name, err)
				}
			})
		}

		tmpDirect := filepath.Join("/tmp", "ogtd-should-reject.sock")
		if _, err := bindTokenDropSocket(tmpDirect, 10050, euid, tokenDropServeDeps{}); err == nil {
			t.Fatal("/tmp socket path accepted")
		}
		tmpNestedParent := filepath.Join("/tmp", "ogtd-never-create-nested-dir")
		if _, err := bindTokenDropSocket(filepath.Join(tmpNestedParent, "td.sock"), 10050, euid, tokenDropServeDeps{}); err == nil {
			t.Fatal("/tmp nested socket path accepted")
		}
		if _, err := os.Lstat(tmpNestedParent); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("subdir created under /tmp: %v", err)
		}
	})

	t.Run("symlink parent dir and symlink ancestor rejected", func(t *testing.T) {
		trustedTarget := filepath.Join(base, "real-trusted")
		if err := os.Mkdir(trustedTarget, 0o700); err != nil {
			t.Fatal(err)
		}
		writableTarget := filepath.Join(base, "real-writable")
		if err := os.Mkdir(writableTarget, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(writableTarget, 0o777); err != nil { //nolint:gosec // G302: intentional world-writable target fixture
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(writableTarget, 0o700) }) //nolint:gosec // G302: restore cleanup permissions

		linkToTrusted := filepath.Join(base, "parent-link-trusted")
		if err := os.Symlink(trustedTarget, linkToTrusted); err != nil {
			t.Fatal(err)
		}
		if _, err := bindTokenDropSocket(filepath.Join(linkToTrusted, "td.sock"), 10050, euid, tokenDropServeDeps{}); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("symlink parent dir err = %v, want symlink error", err)
		}

		linkToWritable := filepath.Join(base, "parent-link-writable")
		if err := os.Symlink(writableTarget, linkToWritable); err != nil {
			t.Fatal(err)
		}
		if _, err := bindTokenDropSocket(filepath.Join(linkToWritable, "td.sock"), 10050, euid, tokenDropServeDeps{}); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("symlink parent dir to writable err = %v, want symlink error", err)
		}

		if euid != 0 {
			if _, err := bindTokenDropSocket(filepath.Join(linkToTrusted, "sub", "td.sock"), 10050, euid, tokenDropServeDeps{}); err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Fatalf("non-root symlink ancestor err = %v, want symlink error", err)
			}
			if _, err := bindTokenDropSocket(filepath.Join(base, "root-reject.sock"), 10050, 0, tokenDropServeDeps{}); err == nil || !strings.Contains(err.Error(), "owned by uid 0") {
				t.Fatalf("euid=0 on non-root parent dir err = %v, want owned by uid 0", err)
			}
		}
	})

	t.Run("existing regular file refused and preserved", func(t *testing.T) {
		p := filepath.Join(base, "regular.sock")
		const content = "do-not-delete"
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := bindTokenDropSocket(p, 10050, euid, tokenDropServeDeps{}); err == nil {
			t.Fatal("existing regular file was replaced")
		}
		raw, err := os.ReadFile(p)
		if err != nil || string(raw) != content {
			t.Fatalf("regular file modified or removed: content=%q err=%v", string(raw), err)
		}
	})

	t.Run("existing symlink to file refused and preserved", func(t *testing.T) {
		target := filepath.Join(base, "symlink-target.txt")
		if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(base, "link.sock")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, err := bindTokenDropSocket(link, 10050, euid, tokenDropServeDeps{}); err == nil {
			t.Fatal("existing symlink was replaced")
		}
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlink damaged: info=%v err=%v", info, err)
		}
		if raw, err := os.ReadFile(target); err != nil || string(raw) != "keep" {
			t.Fatalf("symlink target damaged: raw=%q err=%v", string(raw), err)
		}
	})

	t.Run("existing symlink to real socket refused and preserved", func(t *testing.T) {
		realSock := filepath.Join(base, "real-target.sock")
		otherLis, err := net.Listen("unix", realSock)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = otherLis.Close() }()

		link := filepath.Join(base, "link-to-sock.sock")
		if err := os.Symlink(realSock, link); err != nil {
			t.Fatal(err)
		}
		if _, err := bindTokenDropSocket(link, 10050, euid, tokenDropServeDeps{}); err == nil {
			t.Fatal("existing symlink to socket was replaced")
		}
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlink to socket removed: info=%v err=%v", info, err)
		}
	})

	t.Run("existing directory and fifo refused", func(t *testing.T) {
		dirPath := filepath.Join(base, "dir.sock")
		if err := os.Mkdir(dirPath, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := bindTokenDropSocket(dirPath, 10050, euid, tokenDropServeDeps{}); err == nil {
			t.Fatal("existing directory was replaced")
		}
		if info, err := os.Lstat(dirPath); err != nil || !info.IsDir() {
			t.Fatalf("directory damaged: info=%v err=%v", info, err)
		}

		fifoPath := filepath.Join(base, "fifo.sock")
		if err := unix.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := bindTokenDropSocket(fifoPath, 10050, euid, tokenDropServeDeps{}); err == nil {
			t.Fatal("existing fifo was replaced")
		}
		if info, err := os.Lstat(fifoPath); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			t.Fatalf("fifo damaged: info=%v err=%v", info, err)
		}
	})

	t.Run("stale socket in trusted 0700 and 0755 dirs replaced safely and mode 0660 verified", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			perm os.FileMode
		}{
			{"d700", 0o700},
			{"d755", 0o755},
		} {
			dir := filepath.Join(base, tc.name)
			if err := os.Mkdir(dir, tc.perm); err != nil { //nolint:gosec // G301: test fixture checks 0700 and 0755 trusted parent dirs
				t.Fatal(err)
			}
			if err := os.Chmod(dir, tc.perm); err != nil { //nolint:gosec // G302: test fixture sets explicit trusted parent mode
				t.Fatal(err)
			}
			stalePath := filepath.Join(dir, "s.sock")
			staleLis, err := net.Listen("unix", stalePath)
			if err != nil {
				t.Fatal(err)
			}
			if ul, ok := staleLis.(*net.UnixListener); ok {
				ul.SetUnlinkOnClose(false)
			}
			_ = staleLis.Close()
			staleInfo, err := os.Lstat(stalePath)
			if err != nil || staleInfo.Mode()&os.ModeSocket == 0 {
				t.Fatalf("expected stale socket to remain, info=%v err=%v", staleInfo, err)
			}

			bound, err := bindTokenDropSocket(stalePath, 10050, euid, tokenDropServeDeps{})
			if err != nil {
				t.Fatalf("bindTokenDropSocket over stale socket in %#o dir: %v", tc.perm, err)
			}
			info, err := os.Lstat(bound.path)
			if err != nil || info.Mode()&os.ModeSocket == 0 {
				bound.Close()
				t.Fatalf("bound socket missing: info=%v err=%v", info, err)
			}
			if info.Mode().Perm() != 0o660 {
				bound.Close()
				t.Fatalf("bound socket perm = %#o, want 0660", info.Mode().Perm())
			}
			if os.SameFile(staleInfo, info) {
				bound.Close()
				t.Fatal("stale socket inode was not replaced")
			}
			bound.Close()
		}
	})

	t.Run("root euid invokes directory-relative lchown to 0:peerGID and fails closed on swap or error", func(t *testing.T) {
		sockPath := filepath.Join(base, "root-lchown.sock")
		lis, err := listenUnixRestricted(sockPath)
		if err != nil {
			t.Fatal(err)
		}
		if ul, ok := lis.(*net.UnixListener); ok {
			ul.SetUnlinkOnClose(false)
		}
		parentRoot, err := os.OpenRoot(base)
		if err != nil {
			_ = lis.Close()
			t.Fatal(err)
		}
		boundInfo, err := parentRoot.Lstat("root-lchown.sock")
		if err != nil {
			_ = lis.Close()
			_ = parentRoot.Close()
			t.Fatal(err)
		}
		bound := &boundTokenDropSocket{
			lis:        lis,
			parentRoot: parentRoot,
			baseName:   "root-lchown.sock",
			path:       sockPath,
			boundInfo:  boundInfo,
		}
		defer bound.Close()

		var gotName string
		var gotUID, gotGID int
		var gotRoot *os.Root
		err = applyTokenDropSocketOwnershipAndMode(bound, 10077, 0, tokenDropServeDeps{
			lchown: func(root *os.Root, name string, uid, gid int) error {
				gotRoot, gotName, gotUID, gotGID = root, name, uid, gid
				return nil
			},
		})
		if err != nil {
			t.Fatalf("applyTokenDropSocketOwnershipAndMode: %v", err)
		}
		if gotRoot != parentRoot || gotName != "root-lchown.sock" || gotUID != 0 || gotGID != 10077 {
			t.Fatalf("lchown args = (%v, %q, %d, %d), want (%v, root-lchown.sock, 0, 10077)", gotRoot, gotName, gotUID, gotGID, parentRoot)
		}
		info, err := parentRoot.Lstat("root-lchown.sock")
		if err != nil || info.Mode().Perm() != 0o660 {
			t.Fatalf("post-chmod perm = %v, err = %v; want 0660", info, err)
		}

		if err := applyTokenDropSocketOwnershipAndMode(bound, 10077, 0, tokenDropServeDeps{
			lchown: func(*os.Root, string, int, int) error { return errors.New("eperm") },
		}); err == nil || !strings.Contains(err.Error(), "lchown") {
			t.Fatalf("expected lchown error, got %v", err)
		}
	})

	t.Run("graceful ctx cancel exits promptly and removes socket", func(t *testing.T) {
		runDir := newTrustedSocketTestDir(t, "ogtdrun-")
		stateDir := filepath.Join(runDir, "rt")
		if err := os.MkdirAll(filepath.Join(stateDir, "identity"), 0o700); err != nil {
			t.Fatal(err)
		}
		envPath := writeTestBootstrapEnvFile(t, runDir, "env.json", []byte(`{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1"}`), 0o600)
		sockPath := filepath.Join(runDir, "nested", "td.sock")

		ready := make(chan string, 1)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- runTokenDropServe(ctx, TokenDropServeConfig{
				SocketPath: sockPath,
				EnvFile:    envPath,
				PeerUser:   DefaultTokenDropPeerUser,
				StateDir:   stateDir,
			}, tokenDropServeDeps{
				lookupUser: func(string) (*user.User, error) { return &user.User{Uid: "10050", Gid: "10050"}, nil },
				onReady:    func(p string) { ready <- p },
			})
		}()

		resolved := <-ready
		info, err := os.Lstat(resolved)
		if err != nil || info.Mode().Perm() != 0o660 {
			t.Fatalf("ready socket info=%v err=%v, want 0660", info, err)
		}

		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("runTokenDropServe returned error on cancel: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("runTokenDropServe did not exit promptly after context cancel")
		}
		if _, err := os.Lstat(resolved); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("socket was not cleaned up on graceful exit: %v", err)
		}
	})

	t.Run("replaced socket with different inode is not removed on exit", func(t *testing.T) {
		runDir := newTrustedSocketTestDir(t, "ogtdino-")
		stateDir := filepath.Join(runDir, "rt")
		if err := os.MkdirAll(filepath.Join(stateDir, "identity"), 0o700); err != nil {
			t.Fatal(err)
		}
		envPath := writeTestBootstrapEnvFile(t, runDir, "env.json", []byte(`{"OPENGENT_INSTANCE_ID":"ins_1","OPENGENT_PLACEMENT_ID":"plm_1"}`), 0o600)
		sockPath := filepath.Join(runDir, "td.sock")

		ready := make(chan string, 1)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- runTokenDropServe(ctx, TokenDropServeConfig{
				SocketPath: sockPath,
				EnvFile:    envPath,
				PeerUser:   DefaultTokenDropPeerUser,
				StateDir:   stateDir,
			}, tokenDropServeDeps{
				lookupUser: func(string) (*user.User, error) { return &user.User{Uid: "10050", Gid: "10050"}, nil },
				onReady:    func(p string) { ready <- p },
			})
		}()

		resolved := <-ready
		if err := os.Remove(resolved); err != nil {
			t.Fatal(err)
		}
		replacementLis, err := net.Listen("unix", resolved)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = replacementLis.Close() }()
		replacementInfo, err := os.Lstat(resolved)
		if err != nil {
			t.Fatal(err)
		}

		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("runTokenDropServe returned error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("runTokenDropServe did not exit promptly")
		}

		afterInfo, err := os.Lstat(resolved)
		if err != nil {
			t.Fatalf("replacement socket was unexpectedly removed: %v", err)
		}
		if !os.SameFile(replacementInfo, afterInfo) {
			t.Fatal("replacement socket inode changed")
		}
	})
}

func TestRunTokenDropClientCLIMatrix(t *testing.T) {
	runDir := newTrustedSocketTestDir(t, "ogtdcli-")
	stateDir := filepath.Join(runDir, "rt")
	if err := os.MkdirAll(filepath.Join(stateDir, "identity"), 0o700); err != nil {
		t.Fatal(err)
	}
	envPath := writeTestBootstrapEnvFile(t, runDir, "env.json", []byte(`{"OPENGENT_INSTANCE_ID":"ins_cli_1","OPENGENT_PLACEMENT_ID":"plm_cli_1"}`), 0o600)
	sockPath := filepath.Join(runDir, "td.sock")

	ready := make(chan string, 1)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runTokenDropServe(ctx, TokenDropServeConfig{
			SocketPath: sockPath,
			EnvFile:    envPath,
			PeerUser:   DefaultTokenDropPeerUser,
			StateDir:   stateDir,
		}, tokenDropServeDeps{
			lookupUser:  func(string) (*user.User, error) { return &user.User{Uid: "10050", Gid: "10050"}, nil },
			peerCred:    func(net.Conn) (PeerCred, error) { return PeerCred{UID: 10050, GID: 10050, PID: 1234}, nil },
			verifyTmpfs: func(string, uint32, uint32) error { return nil },
			onReady:     func(p string) { ready <- p },
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	<-ready

	makeWire := func(instID, tok string) []byte {
		t.Helper()
		w, err := EncodeTokenDropFrame(TokenDropFrame{
			Version:     1,
			InstanceID:  instID,
			PlacementID: "plm_cli_1",
			RunID:       "op_cli.1",
			Token:       tok,
		})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}

	t.Run("OPENGENT_TOKENDROP_SOCKET env fallback succeeds", func(t *testing.T) {
		t.Setenv(EnvTokenDropSocket, sockPath)
		var stdout bytes.Buffer
		tok := "ogi_env_fallback_token_12345"
		if err := RunTokenDropClientCLI(ctx, nil, bytes.NewReader(makeWire("ins_cli_1", tok)), &stdout); err != nil {
			t.Fatalf("RunTokenDropClientCLI env fallback: %v (stdout=%q)", err, stdout.String())
		}
		var resp TokenDropResponse
		if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &resp); err != nil || !resp.OK {
			t.Fatalf("stdout = %q, err = %v", stdout.String(), err)
		}
		got, err := os.ReadFile(filepath.Join(stateDir, "identity", TokenDropTokenFile))
		if err != nil || string(got) != tok {
			t.Fatalf("bootstrap-token = %q, err = %v; want %q", string(got), err, tok)
		}
	})

	t.Run("socket flag overrides environment variable", func(t *testing.T) {
		t.Setenv(EnvTokenDropSocket, filepath.Join(runDir, "nonexistent.sock"))
		var stdout bytes.Buffer
		tok := "ogi_flag_override_token_67890"
		if err := RunTokenDropClientCLI(ctx, []string{"--socket", sockPath}, bytes.NewReader(makeWire("ins_cli_1", tok)), &stdout); err != nil {
			t.Fatalf("RunTokenDropClientCLI --socket override: %v (stdout=%q)", err, stdout.String())
		}
		var resp TokenDropResponse
		if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &resp); err != nil || !resp.OK {
			t.Fatalf("stdout = %q, err = %v", stdout.String(), err)
		}
		got, err := os.ReadFile(filepath.Join(stateDir, "identity", TokenDropTokenFile))
		if err != nil || string(got) != tok {
			t.Fatalf("bootstrap-token = %q, err = %v; want %q", string(got), err, tok)
		}
	})

	t.Run("server mismatch rejection returns structured JSON without leaking token", func(t *testing.T) {
		var stdout bytes.Buffer
		secretTok := "ogi_secret_mismatch_987654321"
		err := runTokenDropClientCLI(ctx, []string{"--socket", sockPath}, "", bytes.NewReader(makeWire("ins_wrong", secretTok)), &stdout)
		if err == nil {
			t.Fatal("expected rejection error")
		}
		var resp TokenDropResponse
		if uerr := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &resp); uerr != nil || resp.OK {
			t.Fatalf("stdout = %q, uerr = %v", stdout.String(), uerr)
		}
		if !strings.Contains(resp.Error, ErrCodeTokenDropInstanceMismatch) {
			t.Fatalf("expected %s in resp.Error, got %+v", ErrCodeTokenDropInstanceMismatch, resp)
		}
		if strings.Contains(stdout.String(), secretTok) || strings.Contains(err.Error(), secretTok) {
			t.Fatalf("leaked token in stdout=%q err=%v", stdout.String(), err)
		}
	})

	t.Run("rogue server echoing token is redacted by client", func(t *testing.T) {
		rogueSock := filepath.Join(runDir, "rogue.sock")
		rlis, err := net.Listen("unix", rogueSock)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rlis.Close() }()

		secretTok := "ogi_rogue_echo_secret_555555"
		go func() {
			conn, err := rlis.Accept()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = readBoundedTokenDropLine(conn)
			writeTokenDropResponse(conn, TokenDropResponse{
				OK:        false,
				ErrorCode: ErrCodeTokenDropWriteFailed,
				Error:     "rogue echoed " + secretTok,
			})
		}()

		var stdout bytes.Buffer
		err = runTokenDropClientCLI(ctx, []string{"--socket", rogueSock}, "", bytes.NewReader(makeWire("ins_cli_1", secretTok)), &stdout)
		if err == nil {
			t.Fatal("expected error from rogue server")
		}
		if strings.Contains(stdout.String(), secretTok) || strings.Contains(err.Error(), secretTok) {
			t.Fatalf("client failed to redact rogue echoed token: stdout=%q err=%v", stdout.String(), err)
		}
	})

	badClientCases := []struct {
		name      string
		args      []string
		envSocket string
	}{
		{"unknown flag", []string{"--unknown-flag"}, ""},
		{"unknown flag with token text", []string{"--ogi_flag_secret_12345"}, ""},
		{"help flag rejected", []string{"--help"}, ""},
		{"extra positional arg", []string{"--socket", sockPath, "extra"}, ""},
		{"explicit empty socket flag", []string{"--socket", ""}, sockPath},
		{"relative socket flag", []string{"--socket", "td.sock"}, ""},
		{"relative env socket", nil, "td.sock"},
		{"root socket path", []string{"--socket", "/"}, ""},
	}
	for _, tc := range badClientCases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout bytes.Buffer
			err := runTokenDropClientCLI(ctx, tc.args, tc.envSocket, bytes.NewReader(nil), &stdout)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			var resp TokenDropResponse
			if uerr := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &resp); uerr != nil {
				t.Fatalf("expected structured JSON error on stdout, got %q (%v)", stdout.String(), uerr)
			}
			if resp.OK || resp.ErrorCode != ErrCodeTokenDropInvalidFrame {
				t.Fatalf("resp = %+v, want OK=false ErrorCode=%s", resp, ErrCodeTokenDropInvalidFrame)
			}
			if strings.Contains(stdout.String(), "ogi_flag_secret_12345") {
				t.Fatalf("stdout echoed raw flag argument: %q", stdout.String())
			}
		})
	}
}

type nilSysFileInfo struct {
	os.FileInfo
}

func (nilSysFileInfo) Sys() any {
	return nil
}

func TestBindTokenDropSocketPostBindFailureCleanupMatrix(t *testing.T) {
	euid := testEffectiveUID()
	peerGID := testEffectiveGID()

	t.Run("transient lstat failure cleans up newly bound owned socket", func(t *testing.T) {
		dir := newTrustedSocketTestDir(t, "ogtd-pbf")
		sockPath := filepath.Join(dir, "td.sock")
		_, err := bindTokenDropSocket(sockPath, peerGID, euid, tokenDropServeDeps{
			postBindLstat: func(_ *os.Root, _ string) (os.FileInfo, error) {
				return nil, errors.New("transient lstat failure")
			},
		})
		if err == nil || !strings.Contains(err.Error(), "verify newly bound") {
			t.Fatalf("err = %v, want verify newly bound error", err)
		}
		if _, lerr := os.Lstat(sockPath); !errors.Is(lerr, os.ErrNotExist) {
			t.Fatalf("expected newly bound socket cleaned up, lstat err = %v", lerr)
		}
	})

	t.Run("regular file replacement preserved fail-closed", func(t *testing.T) {
		dir := newTrustedSocketTestDir(t, "ogtd-pbf")
		sockPath := filepath.Join(dir, "td.sock")
		_, err := bindTokenDropSocket(sockPath, peerGID, euid, tokenDropServeDeps{
			postBindLstat: func(root *os.Root, name string) (os.FileInfo, error) {
				if rerr := root.Remove(name); rerr != nil {
					return nil, rerr
				}
				if werr := os.WriteFile(sockPath, []byte("keep-regular"), 0o600); werr != nil {
					return nil, werr
				}
				return root.Lstat(name)
			},
		})
		if err == nil || !strings.Contains(err.Error(), "verify newly bound") {
			t.Fatalf("err = %v, want verify newly bound error", err)
		}
		got, rerr := os.ReadFile(sockPath)
		if rerr != nil || string(got) != "keep-regular" {
			t.Fatalf("regular file replacement must be preserved fail-closed, got %q err=%v", string(got), rerr)
		}
	})

	t.Run("symlink replacement preserved fail-closed", func(t *testing.T) {
		dir := newTrustedSocketTestDir(t, "ogtd-pbf")
		victim := filepath.Join(dir, "victim.txt")
		if err := os.WriteFile(victim, []byte("untouched"), 0o600); err != nil {
			t.Fatal(err)
		}
		sockPath := filepath.Join(dir, "td.sock")
		_, err := bindTokenDropSocket(sockPath, peerGID, euid, tokenDropServeDeps{
			postBindLstat: func(root *os.Root, name string) (os.FileInfo, error) {
				if rerr := root.Remove(name); rerr != nil {
					return nil, rerr
				}
				if serr := os.Symlink(victim, sockPath); serr != nil {
					return nil, serr
				}
				return nil, errors.New("lstat failed after symlink swap")
			},
		})
		if err == nil {
			t.Fatal("expected error after symlink replacement")
		}
		if info, lerr := os.Lstat(sockPath); lerr != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlink must be preserved fail-closed, info=%v err=%v", info, lerr)
		}
		if got, rerr := os.ReadFile(victim); rerr != nil || string(got) != "untouched" {
			t.Fatalf("victim must remain untouched, got %q err=%v", string(got), rerr)
		}
	})

	t.Run("missing stat metadata cleans up real newly bound socket", func(t *testing.T) {
		dir := newTrustedSocketTestDir(t, "ogtd-pbf")
		sockPath := filepath.Join(dir, "td.sock")
		_, err := bindTokenDropSocket(sockPath, peerGID, euid, tokenDropServeDeps{
			postBindLstat: func(root *os.Root, name string) (os.FileInfo, error) {
				info, lerr := root.Lstat(name)
				if lerr != nil {
					return nil, lerr
				}
				return nilSysFileInfo{FileInfo: info}, nil
			},
		})
		if err == nil || !strings.Contains(err.Error(), "inode metadata unavailable") {
			t.Fatalf("err = %v, want inode metadata unavailable", err)
		}
		if _, lerr := os.Lstat(sockPath); !errors.Is(lerr, os.ErrNotExist) {
			t.Fatalf("expected newly bound socket cleaned up, lstat err = %v", lerr)
		}
	})

	t.Run("mode-altered socket preserved fail-closed", func(t *testing.T) {
		dir := newTrustedSocketTestDir(t, "ogtd-pbf")
		sockPath := filepath.Join(dir, "td.sock")
		_, err := bindTokenDropSocket(sockPath, peerGID, euid, tokenDropServeDeps{
			postBindLstat: func(_ *os.Root, _ string) (os.FileInfo, error) {
				if cerr := os.Chmod(sockPath, 0o660); cerr != nil { //nolint:gosec // G302: intentionally alters socket mode in test to verify fail-closed cleanup
					return nil, cerr
				}
				return nil, errors.New("mode altered before verification")
			},
		})
		if err == nil {
			t.Fatal("expected error when mode altered")
		}
		if info, lerr := os.Lstat(sockPath); lerr != nil || info.Mode()&os.ModeSocket == 0 {
			t.Fatalf("mode-altered socket must be preserved fail-closed, info=%v err=%v", info, lerr)
		}
		_ = os.Remove(sockPath)
	})

	t.Run("swapped parent dir cleanup trusts only trusted dirs and fails closed on writable dir", func(t *testing.T) {
		base := newTrustedSocketTestDir(t, "ogtd-pbf")
		oldDir := filepath.Join(base, "old")
		trustedNewDir := filepath.Join(base, "new-trusted")
		untrustedNewDir := filepath.Join(base, "new-untrusted")
		for _, d := range []string{oldDir, trustedNewDir, untrustedNewDir} {
			if err := os.Mkdir(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		oldRoot, err := os.OpenRoot(oldDir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = oldRoot.Close() }()
		oldPinned, err := oldRoot.Stat(".")
		if err != nil {
			t.Fatal(err)
		}

		trustedSock := filepath.Join(trustedNewDir, "td.sock")
		lis1, err := listenUnixRestricted(trustedSock)
		if err != nil {
			t.Fatal(err)
		}
		if ul, ok := lis1.(*net.UnixListener); ok {
			ul.SetUnlinkOnClose(false)
		}
		_ = lis1.Close()
		cleanupNewlyBoundSocket(oldRoot, oldPinned, trustedNewDir, "td.sock", euid)
		if _, lerr := os.Lstat(trustedSock); !errors.Is(lerr, os.ErrNotExist) {
			t.Fatalf("expected newly bound socket in swapped trusted dir cleaned up, lstat err = %v", lerr)
		}

		untrustedSock := filepath.Join(untrustedNewDir, "td.sock")
		lis2, err := listenUnixRestricted(untrustedSock)
		if err != nil {
			t.Fatal(err)
		}
		if ul, ok := lis2.(*net.UnixListener); ok {
			ul.SetUnlinkOnClose(false)
		}
		_ = lis2.Close()
		if err := os.Chmod(untrustedNewDir, 0o777); err != nil { //nolint:gosec // G302: intentionally creates world-writable dir in test to verify fail-closed cleanup
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(untrustedNewDir, 0o700) }() //nolint:gosec // G302: restores directory mode for TempDir cleanup
		cleanupNewlyBoundSocket(oldRoot, oldPinned, untrustedNewDir, "td.sock", euid)
		if info, lerr := os.Lstat(untrustedSock); lerr != nil || info.Mode()&os.ModeSocket == 0 {
			t.Fatalf("expected untrusted swapped dir cleanup to fail closed, info=%v err=%v", info, lerr)
		}
		_ = os.Remove(untrustedSock)
	})
}
