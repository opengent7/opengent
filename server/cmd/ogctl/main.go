// Command ogctl 是 OpenGent 平台的命令行工具（M1a 任务 E2）。
//
//	ogctl login --email EMAIL                  从标准输入读取密码，打印 Access Token
//	ogctl api METHOD PATH [JSON]               调用平台 API（令牌取自 OPENGENT_API_KEY，租户取自 OPENGENT_TENANT）
//	ogctl e2e-m1a prepare --state FILE --runtime-image REF --mailpit URL   （超级管理员初始密码从标准输入读取）
//	ogctl e2e-m1a verify --state FILE
//	ogctl e2e-m1a accept --state FILE   （测试主机验收：真实 Runtime 镜像中的出站检查）
//	ogctl e2e-m1a m2 --state FILE --exec k8s|docker   （M2 E1：出站负向、快照 / 重建往返、休眠唤醒）
//
// 平台地址取自 OPENGENT_BASE_URL（默认 http://localhost:8080，即 Gateway）。
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/opengent7/opengent/server/internal/config"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	env := config.LoadOGCTLEnv()
	c := newClient(env.BaseURL)
	var err error
	switch os.Args[1] {
	case "platform":
		err = runPlaneCommand(c, env, planePlatform, os.Args[2:])
	case "tenant":
		err = runPlaneCommand(c, env, planeTenant, os.Args[2:])
	case "login":
		err = login(c, os.Args[2:])
	case "api":
		err = api(c, env, os.Args[2:])
	case "e2e-m1a":
		err = e2e(c, os.Args[2:])
	case "bench-wake":
		err = benchWake(c, env.Tenant, os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ogctl:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  ogctl platform <doctor|health|domains|ops|describe|call> ...    (uses OPENGENT_PLATFORM_TOKEN)
  ogctl tenant <doctor|summary|domains|ops|describe|call|wait> ... (uses OPENGENT_TENANT_TOKEN + OPENGENT_TENANT)
  ogctl login --email EMAIL            (password from stdin)
  ogctl api METHOD PATH [JSON]
  ogctl e2e-m1a prepare --state FILE --runtime-image REF --mailpit URL   (super admin initial password from stdin)
  ogctl e2e-m1a verify --state FILE [--check-egress] [--m1b]
  ogctl e2e-m1a accept --state FILE
  ogctl e2e-m1a m2 --state FILE [--exec k8s|docker] [--kube-context CTX] [--target ID] [--skip-rebuild]
  ogctl e2e-m1a k8s-api-target --state FILE --rbac-out FILE          (prints the target ID)
  ogctl e2e-m1a k8s-api-credential --state FILE --target ID --api-server URL --token-file FILE --ca-file FILE
  ogctl e2e-m1a target-ready --state FILE [--target ID] [--within 2m]
  ogctl e2e-m1a k8s-tunnel-outage --state FILE --kube-context CTX [--target ID] [--deployment opengent-operator] [--outage 3m]
  ogctl e2e-m1a k8s-api-revoke --state FILE --target ID --kube-context CTX --rbac-out FILE --api-server URL
  ogctl e2e-m1a pool-builder --state FILE          (prints opengent-node register arguments; token in FILE.builder-token)
  ogctl e2e-m1a builder-ready --state FILE [--within 2m]
  ogctl e2e-m1a bench --state FILE [--samples 20] [--trigger both] [--path /api/ping] [--json FILE]
  ogctl bench-wake --email EMAIL --tenant TENANT --instance ID [--samples 20] [--trigger both|access|api] [--path /] [--json FILE]
                                       (owner password from stdin; hibernate / wake P95, M1b L5)`)
	os.Exit(2)
}

func readSecret() (string, error) {
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func login(c *client, args []string) error {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	email := fs.String("email", "", "account email")
	_ = fs.Parse(args)
	pw, err := readSecret()
	if err != nil {
		return err
	}
	tok, err := c.login(*email, pw)
	if err != nil {
		return err
	}
	fmt.Println(tok)
	return nil
}

func api(c *client, env config.OGCTLEntrypoint, args []string) error {
	if len(args) < 2 {
		usage()
	}
	var body any
	if len(args) > 2 {
		if err := json.Unmarshal([]byte(args[2]), &body); err != nil {
			return fmt.Errorf("invalid JSON body: %w", err)
		}
	}
	r := c.call(args[0], args[1], body, as(env.APIKey, env.Tenant))
	if r.err != nil {
		return r.err
	}
	out, _ := json.MarshalIndent(r.body, "", "  ")
	fmt.Println(string(out))
	if r.status >= 400 {
		return fmt.Errorf("HTTP %d", r.status)
	}
	return nil
}
