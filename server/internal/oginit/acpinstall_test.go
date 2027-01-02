package oginit

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const testPkg = "@qwen-code/qwen-code"

func TestACPRunDoesNotExposeStderr(t *testing.T) {
	installer := &ACPInstaller{}
	err := installer.run(t.Context(), t.TempDir(), "/bin/sh", "-c", "printf 'sensitive-credential' >&2; exit 1")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "sensitive-credential")
	require.Contains(t, err.Error(), "exit status 1")
}

func TestACPRunBoundsNPMNetworkRetriesAndTimeouts(t *testing.T) {
	dir := t.TempDir()
	installer := &ACPInstaller{}
	require.NoError(t, installer.run(t.Context(), dir, "/bin/sh", "-c", "env > env.txt"))
	data, err := os.ReadFile(filepath.Join(dir, "env.txt")) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	lines := strings.Split(string(data), "\n")
	for _, want := range []string{
		"npm_config_progress=false",
		"npm_config_prefer_offline=true",
		"npm_config_fetch_retries=1",
		"npm_config_fetch_retry_mintimeout=1000",
		"npm_config_fetch_retry_maxtimeout=3000",
		"npm_config_fetch_timeout=20000",
	} {
		require.True(t, slices.Contains(lines, want), "missing %q in env", want)
	}
}

func TestACPClientConfiguresBoundedTransportTimeouts(t *testing.T) {
	c := (&ACPInstaller{}).client()
	dt, ok := c.Transport.(acpDownloadTransport)
	require.True(t, ok)
	require.NotNil(t, dt.baseTransport)
	require.NotNil(t, c.CheckRedirect)
	require.Equal(t, 10*time.Second, dt.baseTransport.TLSHandshakeTimeout)
	require.Equal(t, 15*time.Second, dt.baseTransport.ResponseHeaderTimeout)

	for _, bad := range []string{
		"http://127.0.0.1:7447/p/foo",
		"https://127.0.0.1:7444/v1/health",
		"https://localhost:8443/x",
		"https://169.254.169.254/latest/meta-data/",
		"http://example.com/downgrade.tar.gz",
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, bad, nil)
		require.NoError(t, err)
		require.Error(t, c.CheckRedirect(req, []*http.Request{req}), "redirect to %s must be blocked", bad)
		_, rerr := c.Transport.RoundTrip(req)
		require.Error(t, rerr, "initial request to %s must be blocked", bad)
	}
	goodReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://objects.githubusercontent.com/release.tar.gz", nil)
	require.NoError(t, err)
	require.NoError(t, c.CheckRedirect(goodReq, []*http.Request{goodReq}))

	proxyHit := make(chan string, 1)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case proxyHit <- r.Host:
		default:
		}
		http.Error(w, "proxy reached", http.StatusBadGateway)
	}))
	defer proxySrv.Close()
	t.Setenv("HTTPS_PROXY", proxySrv.URL)
	t.Setenv("NO_PROXY", "")
	proxied := newDefaultACPHTTPClient()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://93.184.216.34/release.tar.gz", nil)
	require.NoError(t, err)
	_, _ = proxied.Do(req)
	select {
	case gotHost := <-proxyHit:
		require.Equal(t, "93.184.216.34:443", gotHost)
	case <-time.After(2 * time.Second):
		t.Fatal("default ACP client failed to dial loopback HTTPS_PROXY")
	}
}

type failingArtifactTransport struct{ err error }

func (rt failingArtifactTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, rt.err
}

func TestBinaryDownloadErrorDoesNotExposeURLCredentials(t *testing.T) {
	cause := errors.New("network unavailable")
	installer := &ACPInstaller{HTTP: &http.Client{Transport: failingArtifactTransport{err: cause}}}
	_, err := installer.installBinary(t.Context(), t.TempDir(), t.TempDir(), ACPBinary{
		URL: "https://example.com/agent?token=sensitive-credential",
	})
	require.ErrorIs(t, err, cause)
	var urlErr *url.Error
	require.ErrorAs(t, err, &urlErr)
	require.NotContains(t, err.Error(), "sensitive-credential")
	require.NotContains(t, shortError(err), "example.com")
}

type fakeNPM struct {
	served []byte
	calls  []string
	bins   string
}

func argAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func (f *fakeNPM) run(_ context.Context, _ string, name string, args ...string) error {
	if name != "npm" {
		return errors.New("unexpected command " + name)
	}
	f.calls = append(f.calls, args[0])
	if !slices.Contains(args, "--ignore-scripts") {
		return errors.New("npm must run with --ignore-scripts")
	}
	switch args[0] {
	case "pack":
		return os.WriteFile(filepath.Join(argAfter(args, "--pack-destination"), "qwen-code-qwen-code-1.0.0.tgz"), f.served, 0o600)
	case "install":
		prefix := argAfter(args, "--prefix")
		pkgDir := filepath.Join(prefix, "node_modules", "@qwen-code", "qwen-code")
		if err := os.MkdirAll(pkgDir, 0o700); err != nil {
			return err
		}
		bins := f.bins
		if bins == "" {
			bins = `{"qwen":"cli-entry.js"}`
		}
		if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), []byte(`{"name":"`+testPkg+`","bin":`+bins+`}`), 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(pkgDir, "cli-entry.js"), []byte("#!/usr/bin/env node\n"), 0o700); err != nil { //nolint:gosec // 可执行
			return err
		}
		if err := os.MkdirAll(filepath.Join(prefix, "node_modules", ".bin"), 0o700); err != nil {
			return err
		}
		return os.Symlink("../@qwen-code/qwen-code/cli-entry.js", filepath.Join(prefix, "node_modules", ".bin", "qwen"))
	}
	return errors.New("unexpected npm " + args[0])
}

func integrityOf(b []byte) string {
	sum := sha512.Sum512(b)
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

func npmInstall(version string, tarball []byte) ACPInstall {
	return ACPInstall{
		Key: "qwen-code", Version: version, Bin: "qwen", NPM: testPkg + "@" + version, Integrity: integrityOf(tarball),
		Registry: "https://registry.npmjs.org/",
	}
}

func TestInstallNPM(t *testing.T) {
	tarball := []byte("pretend tarball")
	cases := []struct {
		name    string
		served  []byte
		bins    string
		wantErr string
	}{
		{name: "verified", served: tarball},
		{name: "integrity mismatch", served: []byte("tampered tarball"), wantErr: "integrity mismatch"},
		{name: "several commands", served: tarball, bins: `{"qwen":"cli-entry.js","other":"x.js"}`},
		{name: "unknown commands", served: tarball, bins: `{"a":"cli-entry.js","b":"x.js"}`, wantErr: "several commands"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			npm := &fakeNPM{served: tc.served, bins: tc.bins}
			i := &ACPInstaller{Root: root, Run: npm.run}
			cached, err := i.Install(context.Background(), npmInstall("1.0.0", tarball))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				if slices.Contains(npm.calls, "install") && tc.wantErr == "integrity mismatch" {
					t.Fatal("npm install must not run after an integrity mismatch")
				}
				entries, _ := os.ReadDir(filepath.Join(root, "qwen-code"))
				if len(entries) != 0 {
					t.Fatalf("failed install left %v", entries)
				}
				return
			}
			if err != nil || cached {
				t.Fatalf("install: cached=%v err=%v", cached, err)
			}
			entry := filepath.Join(root, "qwen-code", "current", acpEntry)
			if st, err := os.Stat(entry); err != nil || !st.Mode().IsRegular() {
				t.Fatalf("entry %s: %v", entry, err)
			}
			if target, _ := os.Readlink(entry); target != "node_modules/.bin/qwen" {
				t.Fatalf("entry target %q", target)
			}
		})
	}
}

func TestInstallIsIdempotentAndKeepsTwoVersions(t *testing.T) {
	root := t.TempDir()
	tarball := []byte("v")
	npm := &fakeNPM{served: tarball}
	i := &ACPInstaller{Root: root, Run: npm.run}
	ctx := context.Background()
	for _, v := range []string{"1.0.0", "1.1.0", "1.2.0"} {
		if _, err := i.Install(ctx, npmInstall(v, tarball)); err != nil {
			t.Fatal(err)
		}
	}
	calls := len(npm.calls)
	cached, err := i.Install(ctx, npmInstall("1.2.0", tarball))
	if err != nil || !cached || len(npm.calls) != calls {
		t.Fatalf("same receipt must skip the download: cached=%v err=%v calls=%v", cached, err, npm.calls[calls:])
	}
	other := npmInstall("1.2.0", []byte("w"))
	npm.served = []byte("w")
	if cached, err := i.Install(ctx, other); err != nil || cached {
		t.Fatalf("changed integrity must reinstall: cached=%v err=%v", cached, err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "qwen-code"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"1.1.0", "1.2.0", "current", "previous"}; !slices.Equal(names, want) {
		t.Fatalf("install dir = %v, want %v", names, want)
	}
	if cur, _ := os.Readlink(filepath.Join(root, "qwen-code", "current")); cur != "1.2.0" {
		t.Fatalf("current -> %q", cur)
	}
	npm.served = tarball
	if cached, err := i.Install(ctx, npmInstall("1.1.0", tarball)); err != nil || !cached {
		t.Fatalf("previous version must be reused: cached=%v err=%v", cached, err)
	}
}

func tarGz(t *testing.T, entries map[string]string, links map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range links {
		if err := tw.WriteHeader(&tar.Header{Name: name, Linkname: target, Typeflag: tar.TypeSymlink}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func sha512Hex(b []byte) string {
	sum := sha512.Sum512(b)
	return hex.EncodeToString(sum[:])
}

func TestUntarRejectsSymlinkChainEscape(t *testing.T) {
	dir := t.TempDir()
	stage := filepath.Join(dir, "stage")
	outside := filepath.Join(dir, "outside")
	require.NoError(t, os.MkdirAll(stage, 0o700))
	require.NoError(t, os.MkdirAll(outside, 0o700))
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	for _, header := range []tar.Header{
		{Name: "a", Typeflag: tar.TypeDir, Mode: 0o700},
		{Name: "c", Typeflag: tar.TypeDir, Mode: 0o700},
		{Name: "a/b", Typeflag: tar.TypeSymlink, Linkname: "../c"},
		{Name: "a/b/d", Typeflag: tar.TypeSymlink, Linkname: "../../outside"},
		{Name: "a/b/d/escaped", Typeflag: tar.TypeReg, Mode: 0o600, Size: 1},
	} {
		require.NoError(t, tw.WriteHeader(&header))
		if header.Typeflag == tar.TypeReg {
			_, err := tw.Write([]byte("x"))
			require.NoError(t, err)
		}
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	src := filepath.Join(dir, "archive.tgz")
	require.NoError(t, os.WriteFile(src, archive.Bytes(), 0o600))
	require.Error(t, untarGz(src, stage))
	_, err := os.Stat(filepath.Join(outside, "escaped"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestUntarRejectsEscapingSymlinksMatrix(t *testing.T) {
	cases := []struct {
		name     string
		linkPath string
		target   string
		wantOK   bool
	}{
		{name: "trailing slash single level escape", linkPath: "link/", target: "../outside"},
		{name: "dot slash and trailing slash escape", linkPath: "./link/", target: "../outside"},
		{name: "nested trailing slash escape", linkPath: "a/b/", target: "../../outside"},
		{name: "nested non-trailing escape", linkPath: "a/b", target: "../../outside"},
		{name: "escape to stage root dot", linkPath: "a/link", target: ".."},
		{name: "absolute target", linkPath: "link", target: "/etc/passwd"},
		{name: "empty target", linkPath: "link", target: ""},
		{name: "backslash traversal", linkPath: "link", target: `a\..\..\outside`},
		{name: "dot slash nested trailing slash escape", linkPath: "./a/b/", target: "../../outside"},
		{name: "valid intra-stage relative symlink", linkPath: "a/link", target: "../target", wantOK: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stage := filepath.Join(dir, "stage")
			require.NoError(t, os.MkdirAll(stage, 0o700))
			src := filepath.Join(dir, "archive.tgz")
			archive := tarGz(t, map[string]string{"target": "ok"}, map[string]string{tc.linkPath: tc.target})
			require.NoError(t, os.WriteFile(src, archive, 0o600))
			err := untarGz(src, stage)
			if tc.wantOK {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}

func TestInstallBinary(t *testing.T) {
	good := tarGz(t, map[string]string{"dist/agent": "#!/bin/sh\n"}, nil)
	traversal := tarGz(t, map[string]string{"../escape": "x"}, nil)
	badLink := tarGz(t, map[string]string{"dist/agent": "x"}, map[string]string{"dist/link": "../../etc/passwd"})
	files := map[string][]byte{"/good.tar.gz": good, "/traversal.tgz": traversal, "/link.tar.gz": badLink, "/agent": []byte("ELF")}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	defer srv.Close()
	cases := []struct {
		name    string
		path    string
		sum     string
		sum512  string
		command string
		wantErr string
	}{
		{name: "archive", path: "/good.tar.gz", sum: sha256Hex(good), command: "dist/agent"},
		{name: "archive sha512", path: "/good.tar.gz", sum512: sha512Hex(good), command: "dist/agent"},
		{name: "archive both digests", path: "/good.tar.gz", sum: sha256Hex(good), sum512: sha512Hex(good), command: "dist/agent"},
		{name: "single file", path: "/agent", sum: sha256Hex([]byte("ELF")), command: "bin/agent"},
		{name: "sha256 mismatch", path: "/good.tar.gz", sum: strings.Repeat("0", 64), command: "dist/agent", wantErr: "sha256 mismatch"},
		{name: "sha512 mismatch", path: "/good.tar.gz", sum512: strings.Repeat("0", 128), command: "dist/agent", wantErr: "sha512 mismatch"},
		{name: "path traversal", path: "/traversal.tgz", sum: sha256Hex(traversal), command: "dist/agent", wantErr: "escapes"},
		{name: "escaping link", path: "/link.tar.gz", sum: sha256Hex(badLink), command: "dist/agent", wantErr: "escapes"},
		{name: "missing command", path: "/good.tar.gz", sum: sha256Hex(good), command: "dist/other", wantErr: "not a file"},
		{name: "not found", path: "/missing", sum: strings.Repeat("0", 64), command: "x", wantErr: "HTTP 404"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			i := &ACPInstaller{Root: root, HTTP: srv.Client()}
			in := ACPInstall{Key: "agent-x", Version: "2.0.0", Binary: &ACPBinary{URL: srv.URL + tc.path, SHA256: tc.sum, SHA512: tc.sum512, Command: tc.command}}
			cached, err := i.Install(context.Background(), in)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				if _, err := os.Lstat(filepath.Join(root, "agent-x", "current")); err == nil {
					t.Fatal("a failed install must not switch current")
				}
				return
			}
			if err != nil || cached {
				t.Fatalf("install: cached=%v err=%v", cached, err)
			}
			st, err := os.Stat(filepath.Join(root, "agent-x", "current", acpEntry))
			if err != nil || st.Mode()&0o100 == 0 {
				t.Fatalf("entry must be executable: %v %v", st, err)
			}
			cached, err = i.Install(context.Background(), in)
			if err != nil || !cached {
				t.Fatalf("second install must hit cache: cached=%v err=%v", cached, err)
			}
		})
	}
}

func TestValidateACPInstalls(t *testing.T) {
	ok := npmInstall("1.0.0", []byte("x"))
	bin := ACPInstall{Key: "agent-x", Version: "1.0.0", Binary: &ACPBinary{URL: "https://dl.example.com/a.tgz", SHA256: strings.Repeat("a", 64), Command: "bin/a"}}
	bin512 := ACPInstall{Key: "antigravity", Version: "1.5.27", Binary: &ACPBinary{URL: "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.27-1/linux-x64/cli_linux_x64.tar.gz", SHA512: strings.Repeat("b", 128), Command: "antigravity"}}
	mutate := func(base ACPInstall, f func(*ACPInstall)) ACPInstall {
		c := base
		if base.Binary != nil {
			b := *base.Binary
			c.Binary = &b
		}
		f(&c)
		return c
	}
	cases := []struct {
		name string
		in   []ACPInstall
		ok   bool
	}{
		{name: "npm", in: []ACPInstall{ok}, ok: true},
		{name: "binary", in: []ACPInstall{bin}, ok: true},
		{name: "binary sha512", in: []ACPInstall{bin512}, ok: true},
		{name: "binary missing digest", in: []ACPInstall{mutate(bin, func(a *ACPInstall) { a.Binary.SHA256 = "" })}},
		{name: "binary bad sha512", in: []ACPInstall{mutate(bin512, func(a *ACPInstall) { a.Binary.SHA512 = "abc" })}},
		{name: "duplicate key", in: []ACPInstall{ok, ok}},
		{name: "key with path", in: []ACPInstall{mutate(ok, func(a *ACPInstall) { a.Key = "../x" })}},
		{name: "version with path", in: []ACPInstall{mutate(ok, func(a *ACPInstall) { a.Version = "../1"; a.NPM = testPkg + "@../1" })}},
		{name: "npm range", in: []ACPInstall{mutate(ok, func(a *ACPInstall) { a.NPM = testPkg + "@^1.0.0" })}},
		{name: "npm other version", in: []ACPInstall{mutate(ok, func(a *ACPInstall) { a.NPM = testPkg + "@2.0.0" })}},
		{name: "missing integrity", in: []ACPInstall{mutate(ok, func(a *ACPInstall) { a.Integrity = "" })}},
		{name: "http registry", in: []ACPInstall{mutate(ok, func(a *ACPInstall) { a.Registry = "http://registry.example.com/" })}},
		{name: "both", in: []ACPInstall{mutate(ok, func(a *ACPInstall) { a.Binary = bin.Binary })}},
		{name: "http binary", in: []ACPInstall{mutate(bin, func(a *ACPInstall) { a.Binary.URL = "http://dl.example.com/a" })}},
		{name: "absolute command", in: []ACPInstall{mutate(bin, func(a *ACPInstall) { a.Binary.Command = "/bin/sh" })}},
		{name: "bad sha", in: []ACPInstall{mutate(bin, func(a *ACPInstall) { a.Binary.SHA256 = "abc" })}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateACPInstalls(tc.in); (err == nil) != tc.ok {
				t.Fatalf("err = %v, ok = %v", err, tc.ok)
			}
		})
	}
}

func TestInstallACPOperation(t *testing.T) {
	ag := &fakeAgent{}
	s := &Server{Agent: ag, Runtime: &fakeRuntime{}, Logger: quiet}
	resp := s.Handle(context.Background(), Request{Op: OpInstallACP, ACP: []ACPInstall{npmInstall("1.0.0", []byte("x"))}})
	if !resp.OK || len(resp.ACP) != 1 || !resp.ACP[0].OK {
		t.Fatalf("install_acp: %+v", resp)
	}
	bad := npmInstall("1.0.0", []byte("x"))
	bad.Registry = "http://evil.example.com/"
	if resp := s.Handle(context.Background(), Request{Op: OpInstallACP, ACP: []ACPInstall{bad}}); resp.OK {
		t.Fatal("invalid install requests must be rejected before reaching the agent")
	}
}

func TestNPMErrorCode(t *testing.T) {
	tests := []struct {
		name, stderr, want string
	}{
		{name: "npm 10+", stderr: "npm error code ETIMEDOUT\nnpm error network request to https://registry.npmjs.org/x failed\n", want: "ETIMEDOUT"},
		{name: "npm 9", stderr: "npm ERR! code E404\nnpm ERR! 404 Not Found - GET https://registry.npmjs.org/x\n", want: "E404"},
		{name: "last code wins", stderr: "npm error code ECONNRESET\nnpm error code EINTEGRITY\n", want: "EINTEGRITY"},
		{name: "no code line", stderr: "npm error Exit handler never called!\n", want: ""},
		{name: "code inside free text is ignored", stderr: "npm error request failed: code ETIMEDOUT at https://u:tok@r.example/\n", want: ""}, //nolint:gosec // 虚构的凭据，验证不会被取出
		{name: "lowercase is not a code", stderr: "npm error code secret-token\n", want: ""},
		{name: "empty", stderr: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, npmErrorCode([]byte(tt.stderr)))
		})
	}
}

func TestTailBufferKeepsTheEnd(t *testing.T) {
	b := &tailBuffer{max: 8}
	for _, s := range []string{"0123", "4567", "89ab"} {
		n, err := b.Write([]byte(s))
		require.NoError(t, err)
		require.Equal(t, len(s), n)
	}
	require.Equal(t, "456789ab", string(b.buf))
}

func TestACPInstallRunReportsNPMErrorCodeOnly(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\necho 'npm error code ETIMEDOUT' >&2\necho 'npm error request to https://user:s3cret@registry.example/x failed' >&2\nexit 1\n" //nolint:gosec // 虚构的凭据，验证不会出现在错误中
	require.NoError(t, os.WriteFile(filepath.Join(bin, "npm"), []byte(script), 0o700))                                                                  //nolint:gosec // 测试用可执行脚本
	t.Setenv("PATH", bin)
	err := (&ACPInstaller{}).run(context.Background(), t.TempDir(), "npm", "pack", testPkg+"@1.0.0")
	require.Error(t, err)
	require.Equal(t, "npm pack: exit status 1 (npm error code ETIMEDOUT)", err.Error())
	require.NotContains(t, err.Error(), "s3cret")
}

func TestACPInstallVerifiesPlatformPackagesSHA512(t *testing.T) {
	mainBytes := []byte("main-tarball-payload")
	platBytes := []byte("platform-binary-payload")
	mainSum := sha512.Sum512(mainBytes)
	platSum := sha512.Sum512(platBytes)
	mainIntegrity := "sha512-" + base64.StdEncoding.EncodeToString(mainSum[:])
	platIntegrity := "sha512-" + base64.StdEncoding.EncodeToString(platSum[:])

	var capturedInstallArgs []string
	run := func(_ context.Context, _ string, name string, args ...string) error {
		if name != "npm" {
			return errors.New("unexpected command " + name)
		}
		switch args[0] {
		case "pack":
			spec := args[1]
			dest := argAfter(args, "--pack-destination")
			if strings.Contains(spec, "linux-x64") {
				return os.WriteFile(filepath.Join(dest, "plat.tgz"), platBytes, 0o600)
			}
			return os.WriteFile(filepath.Join(dest, "main.tgz"), mainBytes, 0o600)
		case "install":
			capturedInstallArgs = append([]string{}, args...)
			prefix := argAfter(args, "--prefix")
			pkgDir := filepath.Join(prefix, "node_modules", "@anthropic-ai", "claude-code")
			if err := os.MkdirAll(pkgDir, 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), []byte(`{"bin":{"claude":"cli.js"}}`), 0o600); err != nil {
				return err
			}
			binDir := filepath.Join(prefix, "node_modules", ".bin")
			if err := os.MkdirAll(binDir, 0o700); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\n"), 0o700) //nolint:gosec // 测试脚本
		}
		return nil
	}

	root := t.TempDir()
	installer := &ACPInstaller{Root: root, Run: run}
	in := ACPInstall{
		Key:       "claude-code",
		Version:   "2.1.340",
		Bin:       "claude",
		NPM:       "@anthropic-ai/claude-code@2.1.340",
		Integrity: mainIntegrity,
		Registry:  "https://registry.npmjs.org/",
		PlatformPackages: []ACPPlatformNPM{
			{NPM: "@anthropic-ai/claude-code-linux-x64@2.1.340", Integrity: platIntegrity},
		},
	}
	cached, err := installer.Install(context.Background(), in)
	require.NoError(t, err)
	require.False(t, cached)
	require.Contains(t, capturedInstallArgs, "--omit=optional")
	require.True(t, strings.HasSuffix(capturedInstallArgs[len(capturedInstallArgs)-1], "plat.tgz"))

	cached, err = installer.Install(context.Background(), in)
	require.NoError(t, err)
	require.True(t, cached)

	capturedInstallArgs = nil
	badIn := in
	badSum := sha512.Sum512([]byte("wrong-bytes"))
	badIn.PlatformPackages = []ACPPlatformNPM{
		{NPM: "@anthropic-ai/claude-code-linux-x64@2.1.340", Integrity: "sha512-" + base64.StdEncoding.EncodeToString(badSum[:])},
	}
	_, err = installer.Install(context.Background(), badIn)
	require.Error(t, err)
	require.Contains(t, err.Error(), "integrity mismatch")
	require.Empty(t, capturedInstallArgs, "npm install must not execute when platform package sha512 mismatches")
}

func TestInstallAllParallelBoundedConcurrencyAndDeterministicOrder(t *testing.T) {
	payload := tarGz(t, map[string]string{"bin/agent": "#!/bin/sh\necho ok\n"}, nil)
	sum := sha256Hex(payload)

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	twoConcurrent := make(chan struct{})
	var signaled atomic.Bool

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if cur >= 2 && signaled.CompareAndSwap(false, true) {
			close(twoConcurrent)
		}
		defer inFlight.Add(-1)

		switch r.URL.Path {
		case "/agent-0.tgz":
			select {
			case <-twoConcurrent:
			case <-time.After(time.Second):
			}
			time.Sleep(40 * time.Millisecond)
		case "/agent-1.tgz":
			select {
			case <-twoConcurrent:
			case <-time.After(time.Second):
			}
			time.Sleep(25 * time.Millisecond)
		default:
			time.Sleep(15 * time.Millisecond)
		}
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	in := make([]ACPInstall, 6)
	for idx := range in {
		key := fmt.Sprintf("agent-%d", idx)
		in[idx] = ACPInstall{
			Key:     key,
			Version: fmt.Sprintf("1.0.%d", idx),
			Binary:  &ACPBinary{URL: fmt.Sprintf("%s/%s.tgz", srv.URL, key), SHA256: sum, Command: "bin/agent"},
		}
	}

	installer := &ACPInstaller{Root: t.TempDir(), HTTP: srv.Client()}
	out := installer.InstallAll(context.Background(), in)
	require.Len(t, out, len(in))
	for idx, r := range out {
		require.Equal(t, fmt.Sprintf("agent-%d", idx), r.Key, "output slice must preserve input order")
		require.Equal(t, fmt.Sprintf("1.0.%d", idx), r.Version)
		require.True(t, r.OK, "install %d failed: %s", idx, r.Error)
		require.False(t, r.Cached)
	}
	require.GreaterOrEqual(t, maxInFlight.Load(), int32(2), "InstallAll must execute installs concurrently")
	require.LessOrEqual(t, maxInFlight.Load(), int32(maxConcurrentACPInstalls), "InstallAll must cap concurrency")
}
