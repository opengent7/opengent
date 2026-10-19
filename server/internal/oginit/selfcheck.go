package oginit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"time"
)

// Check is a bounded, credential-free diagnostic result.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// SelfCheck runs the fixed checks in an agent-user subprocess; root cannot write the agent home.
func (a *AgentExec) SelfCheck(ctx context.Context) ([]Check, error) {
	out, err := a.runFor(ctx, 45*time.Second, nil, a.Self, "selfcheck", a.T3Bin)
	if err != nil {
		return nil, errors.New("agent selfcheck subprocess failed")
	}
	var checks []Check
	err = json.Unmarshal(out, &checks)
	return checks, err
}

// RunSelfCheck is the internal og-init subcommand, already running as the agent user.
func RunSelfCheck(ctx context.Context, home, t3 string) []Check {
	return selfCheck(ctx, home, t3, func(ctx context.Context, bin string) ([]byte, error) {
		path, err := exec.LookPath(bin)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, path, "--version").Output() //nolint:gosec // fixed executable names from the Runtime image
	})
}

var cliVersion = regexp.MustCompile(`\b[0-9]{1,12}\.[0-9]{1,12}\.[0-9]{1,12}(?:[-+][A-Za-z0-9.-]{1,80})?\b`)

func selfCheck(ctx context.Context, home, t3 string, run func(context.Context, string) ([]byte, error)) []Check {
	checks := make([]Check, 0, 4)
	for _, cli := range []struct {
		name, bin string
		optional  bool
	}{{"t3", t3, false}, {"codex", "codex", true}, {"claude", "claude", true}} {
		out, err := run(ctx, cli.bin)
		c := Check{Name: cli.name, Status: "pass", Detail: "version command succeeded"}
		switch {
		case cli.optional && errors.Is(err, exec.ErrNotFound):
			c.Status, c.Detail = "skip", "not installed"
		case err != nil:
			c.Status, c.Detail = "fail", "version command failed"
		default:
			if version := cliVersion.Find(out); len(version) > 0 {
				c.Detail = string(version)
			}
		}
		checks = append(checks, c)
	}
	c := Check{Name: "home_writable", Status: "pass", Detail: "temporary file created and removed"}
	f, err := os.CreateTemp(home, ".opengent-selfcheck-*")
	if err == nil {
		err = f.Close()
		err = errors.Join(err, os.Remove(f.Name()))
	}
	if err != nil {
		c.Status, c.Detail = "fail", "home temporary file check failed"
	}
	return append(checks, c)
}
