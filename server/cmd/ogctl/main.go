// Command ogctl 是 OpenGent 平台的命令行工具（M1a 任务 E2）。
//
//	ogctl login --email EMAIL                  从标准输入读取密码，打印 Access Token
//	ogctl api METHOD PATH [JSON]               调用平台 API（令牌取自 OPENGENT_API_KEY，租户取自 OPENGENT_TENANT）
//	ogctl e2e-m1a prepare --state FILE --runtime-image REF --mailpit URL   （超级管理员初始密码从标准输入读取）
//	ogctl e2e-m1a verify --state FILE
//	ogctl e2e-m1a accept --state FILE   （测试主机验收：真实 Runtime 镜像中的出站检查）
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
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	c := newClient(envOr("OPENGENT_BASE_URL", "http://localhost:8080"))
	var err error
	switch os.Args[1] {
	case "login":
		err = login(c, os.Args[2:])
	case "api":
		err = api(c, os.Args[2:])
	case "e2e-m1a":
		err = e2e(c, os.Args[2:])
	case "bench-wake":
		err = benchWake(c, os.Args[2:])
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
  ogctl login --email EMAIL            (password from stdin)
  ogctl api METHOD PATH [JSON]
  ogctl e2e-m1a prepare --state FILE --runtime-image REF --mailpit URL   (super admin initial password from stdin)
  ogctl e2e-m1a verify --state FILE [--check-egress] [--m1b]
  ogctl e2e-m1a accept --state FILE
  ogctl e2e-m1a bench --state FILE [--samples 20] [--trigger both] [--path /api/ping] [--json FILE]
  ogctl bench-wake --email EMAIL --tenant TENANT --instance ID [--samples 20] [--trigger both|access|api] [--path /] [--json FILE]
                                       (owner password from stdin; hibernate / wake P95, M1b L5)`)
	os.Exit(2)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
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

func api(c *client, args []string) error {
	if len(args) < 2 {
		usage()
	}
	var body any
	if len(args) > 2 {
		if err := json.Unmarshal([]byte(args[2]), &body); err != nil {
			return fmt.Errorf("invalid JSON body: %w", err)
		}
	}
	r := c.call(args[0], args[1], body, as(os.Getenv("OPENGENT_API_KEY"), os.Getenv("OPENGENT_TENANT")))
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
