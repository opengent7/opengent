// Command faket3 是测试用的 T3 CLI 替身（只在 B4 的容器集成测试中使用）：
//
//	t3 serve --host 127.0.0.1 --port 3773 --no-browser   在回环端口回显；启动时打印一行假凭据（用于验证日志过滤）
//	t3 auth session issue --json ...                       使用当次启动的标准输入签发本机管理会话
//	t3 auth pairing create --json --scope ...              输出 JSON 凭据，并把调用参数与 uid 记录到 $T3CODE_HOME/pairing.log
//	t3 auth session list --json                             输出两个会话
//	t3 auth session revoke <id>                             记录被吊销的会话
//	t3 probe-init                                           以当前用户连接 init.sock 尝试签发，打印响应
//	t3 whoami                                               打印 uid 与环境中是否有 OPENAI_API_KEY
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
)

func main() {
	args := os.Args[1:]
	home := os.Getenv("T3CODE_HOME")
	logf := func(name, line string) {
		f, err := os.OpenFile(filepath.Join(home, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintln(f, line)
			_ = f.Close()
		}
	}
	switch {
	case len(args) == 1 && args[0] == "--version":
		logf("selfcheck.log", fmt.Sprintf("uid=%d", os.Getuid()))
		fmt.Println("t3 1.2.3")
	case len(args) > 0 && args[0] == "serve":
		var adminToken string
		if os.Getenv("T3CODE_OPENGENT_SESSION_KEY_STDIN") == "serve" {
			adminToken = sessionToken()
		}
		lis, err := net.Listen("tcp", "127.0.0.1:3773")
		if err != nil {
			fmt.Println("listen:", err)
			os.Exit(1)
		}
		logf("serve.log", fmt.Sprintf("uid=%d key=%t args=%s", os.Getuid(), os.Getenv("OPENAI_API_KEY") != "", strings.Join(args, " ")))
		fmt.Println("Token: fake-startup-secret-token")
		fmt.Println("Listening on http://127.0.0.1:3773")
		for {
			c, err := lis.Accept()
			if err != nil {
				return
			}
			go serveConn(c, adminToken, logf)
		}
	case slices.Equal(args, []string{"auth", "session", "issue", "--json", "--ttl", "10m", "--label", "opengent-admin", "--scope", "access:write"}) &&
		os.Getenv("T3CODE_OPENGENT_SESSION_KEY_STDIN") == "helper":
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"sessionId": "test-admin", "token": sessionToken(), "expiresAt": time.Now().UTC().Add(5 * time.Minute),
		})
	case len(args) >= 3 && args[0] == "auth" && args[1] == "pairing" && args[2] == "create":
		var scopes []string
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "--scope" {
				scopes = append(scopes, args[i+1])
			}
		}
		logf("pairing.log", fmt.Sprintf("uid=%d scopes=%d", os.Getuid(), len(scopes)))
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"id": "pair-1", "credential": "fake-pairing-credential", "scopes": scopes, "expiresAt": "2026-10-11T00:05:00Z",
		})
	case len(args) >= 3 && args[0] == "auth" && args[1] == "session" && args[2] == "list":
		fmt.Println(`[{"sessionId":"s-1"},{"sessionId":"s-2"}]`)
	case len(args) >= 4 && args[0] == "auth" && args[1] == "session" && args[2] == "revoke":
		logf("revoke.log", args[3])
	case len(args) > 0 && args[0] == "probe-init":
		c, err := net.Dial("unix", "/run/opengent/init.sock")
		if err != nil {
			fmt.Println("dial:", err)
			return
		}
		_, _ = c.Write([]byte(`{"op":"issue_pairing"}` + "\n"))
		line, _ := bufio.NewReader(c).ReadString('\n')
		fmt.Print(line)
	case len(args) > 0 && args[0] == "whoami":
		fmt.Printf("uid=%d\n", os.Getuid())
	default:
		fmt.Println("unsupported invocation")
		os.Exit(2)
	}
}

func sessionToken() string {
	input, err := io.ReadAll(io.LimitReader(os.Stdin, 33))
	if err != nil || len(input) != 32 {
		os.Exit(1)
	}
	defer clear(input)
	return fmt.Sprintf("%x", sha256.Sum256(input))
}

// serveConn 对 HTTP 请求返回 JSON（收到的路径、Host 与是否带有平台层凭据），其他字节原样回显。
func serveConn(c net.Conn, adminToken string, logf func(string, string)) {
	defer func() { _ = c.Close() }()
	br := bufio.NewReader(c)
	head, err := br.Peek(4)
	if err != nil || !isHTTPMethod(string(head)) {
		_, _ = io.Copy(c, br)
		return
	}
	for {
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, req.Body)
		status := http.StatusOK
		result := map[string]any{
			"t3": true, "path": req.URL.Path, "host": req.Host,
			"platform_auth": req.Header.Get("X-OpenGent-Authorization") != "",
		}
		if req.URL.Path == "/api/opengent/pairing" || req.URL.Path == "/api/opengent/sessions/revoke" {
			switch {
			case req.Method != http.MethodPost || adminToken == "" || req.Header.Get("Authorization") != "Bearer "+adminToken:
				status = http.StatusUnauthorized
			case req.URL.Path == "/api/opengent/pairing":
				logf("pairing.log", fmt.Sprintf("uid=%d scopes=%d loopback=true", os.Getuid(), len(oginit.MemberScopes)))
				result = map[string]any{
					"id": "pair-1", "credential": "fake-pairing-credential", "scopes": oginit.MemberScopes,
					"expiresAt": time.Now().UTC().Add(5 * time.Minute),
				}
			default:
				result = map[string]any{"revoked": 2}
			}
		}
		body, _ := json.Marshal(result)
		resp := &http.Response{
			StatusCode: status, ProtoMajor: 1, ProtoMinor: 1, Request: req,
			Header:        http.Header{"Content-Type": {"application/json"}},
			ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body)),
		}
		if err := resp.Write(c); err != nil {
			return
		}
	}
}

func isHTTPMethod(s string) bool {
	for _, m := range []string{"GET ", "POST", "PUT ", "HEAD", "DELE", "PATC", "OPTI"} {
		if s == m {
			return true
		}
	}
	return false
}
