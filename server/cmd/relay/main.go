// Command relay：公网中继 opengent-relay（D-080）。运行在平台集群之外的公网主机上，只透传沙箱到平台三个服务的 TCP。
//
//	opengent-relay init --name hk-1      生成私钥（不离开本机）与 CSR；CSR 交给控制面签发证书
//	opengent-relay serve [--config FILE] 运行中继（配置也可用环境变量 OPENGENT_RELAY_* 提供）
//	opengent-relay health [--addr ADDR]  请求本机 /healthz（容器健康检查用），有连接器会话时退出码 0
//	opengent-relay version
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ExitOnError)
		configFile := fs.String("config", "", "optional YAML config file; OPENGENT_RELAY_* environment variables take precedence")
		_ = fs.Parse(os.Args[2:])
		cfg, err := config.LoadRelay(*configFile)
		if err != nil {
			slog.Error("invalid configuration", "error", err)
			os.Exit(2)
		}
		logger := logx.New(os.Stdout, cfg.Log.Format, cfg.Log.Level)
		logger.Info("starting", "component", "relay", "version", version.Version, "commit", version.Commit)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := app.RunRelay(ctx, cfg, logger); err != nil {
			logger.Error("relay exited", "error", err)
			os.Exit(1)
		}
	case "init":
		fs := flag.NewFlagSet("init", flag.ExitOnError)
		name := fs.String("name", "", "relay name (lowercase letters, digits and '-'), e.g. hk-1")
		keyFile := fs.String("key-file", "/var/lib/opengent-relay/relay-key.pem", "private key file; reused when it already exists")
		csrFile := fs.String("csr-file", "-", "where to write the CSR (PEM); - for stdout")
		_ = fs.Parse(os.Args[2:])
		if err := runInit(*name, *keyFile, *csrFile, os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "init:", err)
			os.Exit(1)
		}
	case "health":
		fs := flag.NewFlagSet("health", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:9464", "listen.metrics address reachable from this host")
		timeout := fs.Duration("timeout", 3*time.Second, "request timeout")
		_ = fs.Parse(os.Args[2:])
		if err := runHealth(context.Background(), *addr, *timeout); err != nil {
			fmt.Fprintln(os.Stderr, "health:", err)
			os.Exit(1)
		}
	case "version":
		fmt.Println(version.Version, version.Commit)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: opengent-relay serve [--config FILE] | init --name NAME [--key-file FILE] [--csr-file FILE|-] | health [--addr ADDR] | version")
	os.Exit(2)
}

// runInit 生成（或复用）私钥并输出 CSR。已有私钥时复用它：换证书不换私钥，连接器固定的 SPKI 指纹不变。
// 指纹写到 stderr，管理员签发后可与 opengent-server relay sign 输出的指纹核对。
func runInit(name, keyFile, csrFile string, stdout, stderr io.Writer) error {
	res, err := initRelay(name, keyFile)
	if err != nil {
		return err
	}
	if csrFile == "-" {
		if _, err := stdout.Write(res.csrPEM); err != nil {
			return err
		}
	} else if err := os.WriteFile(csrFile, res.csrPEM, 0o644); err != nil { //nolint:gosec // CSR 是公开内容
		return fmt.Errorf("write CSR: %w", err)
	}
	state := "generated"
	if res.reused {
		state = "reused"
	}
	_, err = fmt.Fprintf(stderr, "relay %s: private key %s (%s); spki_sha256=%s\n", name, keyFile, state, res.spki)
	return err
}
