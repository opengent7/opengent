//go:build integration

// 经 SSH 代为安装 Node Agent（M4 S4，需求文档 §8.5.2）：进程内的 SSH 服务端记录收到的脚本；预检与安装都经标准输入传入，
// 输出中的令牌被替换，凭据安装后删除，主机密钥首次信任后固定。
package test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeSSHServer struct {
	addr        string
	fingerprint string
	mu          sync.Mutex
	scripts     []string
}

func (f *fakeSSHServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.scripts...)
}

func startFakeSSH(t *testing.T) *fakeSSHServer {
	t.Helper()
	return startFakeSSHWithPassword(t, "pw")
}

// startFakeSSHWithPassword 与 startFakeSSH 相同，只接受用户 ubuntu 与给定的密码。
func startFakeSSHWithPassword(t *testing.T, password string) *fakeSSHServer {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
		if c.User() == "ubuntu" && string(pw) == password {
			return nil, nil
		}
		return nil, io.EOF
	}}
	cfg.AddHostKey(signer)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	f := &fakeSSHServer{addr: l.Addr().String(), fingerprint: ssh.FingerprintSHA256(signer.PublicKey())}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(conn, cfg)
		}
	}()
	return f
}

func (f *fakeSSHServer) serve(conn net.Conn, cfg *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer func() { _ = ch.Close() }()
			for r := range creqs {
				if r.Type != "exec" {
					_ = r.Reply(false, nil)
					continue
				}
				_ = r.Reply(true, nil)
				script, _ := io.ReadAll(ch)
				f.mu.Lock()
				f.scripts = append(f.scripts, string(script))
				f.mu.Unlock()
				// 回显脚本，验证输出中的令牌被替换。
				_, _ = ch.Write(script)
				status := make([]byte, 4)
				binary.BigEndian.PutUint32(status, 0)
				_, _ = ch.SendRequest("exit-status", false, status)
				return
			}
		}()
	}
}

func TestSSHInstall(t *testing.T) {
	c, _ := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	srv := startFakeSSH(t)
	host, portStr, _ := net.SplitHostPort(srv.addr)
	var port int
	for _, ch := range portStr {
		port = port*10 + int(ch-'0')
	}
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "vps", "type": "ssh"}, bearer(w.adminA), h).str("id")
	docker := c.do(http.MethodPost, "/targets", map[string]any{"name": "box", "type": "docker"}, bearer(w.adminA), h).str("id")
	body := map[string]any{"host": host, "port": port, "username": "ubuntu", "password": "pw"}
	install := func(token, tgt string, b map[string]any, hdr opt) response {
		return c.do(http.MethodPost, "/targets/"+tgt+"/ssh-installs", b, bearer(token), hdr)
	}
	expect(t, install(w.memberA, target, body, h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, install(w.memberB, target, body, h), http.StatusNotFound, "NOT_FOUND")
	expect(t, install(w.adminA, docker, body, h), http.StatusConflict, "INVALID_STATE")
	expect(t, install(w.adminA, target, map[string]any{"host": host, "username": "ubuntu"}, h), http.StatusBadRequest, "INVALID_ARGUMENT")
	// 非开发模式不做首次信任：主机密钥指纹必填（之前没有为该主机记录过指纹）。
	if r := install(w.adminA, target, body, h); r.status != http.StatusBadRequest ||
		r.body["error"].(map[string]any)["details"].(map[string]any)["field"] != "host_key_fingerprint" {
		t.Fatalf("install without a fingerprint in production mode: %d %v", r.status, r.body)
	}
	body["host_key_fingerprint"] = srv.fingerprint

	r := install(w.adminA, target, body, h)
	expect(t, r, http.StatusAccepted, "")
	id := r.str("id")
	var got response
	eventually(t, "ssh install finished", func() bool {
		got = c.do(http.MethodGet, "/targets/"+target+"/ssh-installs/"+id, nil, bearer(w.adminA), h)
		return got.str("status") == "succeeded" || got.str("status") == "failed"
	})
	if got.str("status") != "succeeded" || got.str("host_key_fingerprint") != srv.fingerprint {
		t.Fatalf("ssh install: %v", got.body)
	}
	scripts := srv.recorded()
	if len(scripts) != 2 || !strings.Contains(scripts[0], "os-release") || !strings.Contains(scripts[1], "--mode 'ssh'") ||
		!strings.Contains(scripts[1], "ogn_") {
		t.Fatalf("scripts: %q", scripts)
	}
	if out := got.str("output"); strings.Contains(out, "ogn_") || !strings.Contains(out, "[token]") {
		t.Fatalf("the token must be redacted from the output: %q", out)
	}
	// 凭据安装后删除；审计不含密码。
	var enc []byte
	if err := db.WithScope(context.Background(), store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rec, err := q.GetSSHInstall(context.Background(), sqlc.GetSSHInstallParams{TenantID: w.tenantA, TargetID: target, ID: id})
		enc = rec.CredentialEnc
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if enc != nil {
		t.Fatal("the credential must be deleted after the installation")
	}
	if auditCount(t, "createSSHInstall", target, "success") != 1 {
		t.Fatal("createSSHInstall must be audited")
	}

	// 主机密钥与给出的指纹不一致：失败，不执行任何脚本。
	r = install(w.adminA, target, map[string]any{
		"host": host, "port": port, "username": "ubuntu", "password": "pw",
		"host_key_fingerprint": "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	}, h)
	expect(t, r, http.StatusAccepted, "")
	id = r.str("id")
	eventually(t, "mismatched install finished", func() bool {
		got = c.do(http.MethodGet, "/targets/"+target+"/ssh-installs/"+id, nil, bearer(w.adminA), h)
		return got.str("status") == "failed"
	})
	if !strings.Contains(got.str("error"), "host key mismatch") || len(srv.recorded()) != 2 {
		t.Fatalf("mismatch: %v", got.body)
	}
}
