package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"time"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
)

// rolloutCommand 实现 opengent-server rollout environment-id complete|pending（plan-client-instance-environment §6.2）。
// 返回进程退出码。
func rolloutCommand(args []string, stdout, stderr io.Writer) int {
	usage := "usage: opengent-server rollout environment-id complete|pending [--config FILE]"
	if len(args) < 2 || args[0] != "environment-id" || (args[1] != "complete" && args[1] != "pending") {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("rollout environment-id", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configFile := fs.String("config", "", "optional YAML config file; environment variables take precedence")
	if err := fs.Parse(args[2:]); err != nil {
		return 2
	}
	cfg, err := config.LoadServer(*configFile)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "invalid configuration:", err)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := app.RolloutEnvironmentID(ctx, cfg, args[1], commandSource())
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "rollout environment-id:", err)
		return 1
	}
	outcome := "changed"
	if !res.Changed {
		outcome = "noop"
	}
	_, _ = fmt.Fprintf(stdout, "environment-id rollout: %s -> %s (%s), %d instances reset\n", res.Before, res.After, outcome, res.Affected)
	return 0
}

// commandSource 是写入审计的执行来源：操作系统用户与主机名。
func commandSource() string {
	name := "unknown"
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	host, err := os.Hostname()
	if err != nil {
		host = "unknown"
	}
	return "cli:" + name + "@" + host
}
