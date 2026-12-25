package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const GateBStepRunnerBinary = "/opt/opengent/bin/og-gate-b-step"

const (
	gateBStepTimeoutSeconds        = 30
	gateBRestartStepTimeoutSeconds = 60
)

var gateBFailureStages = map[int]string{
	20: "cli_version",
	21: "cli_version_timeout",
	22: "t3_environment",
	23: "t3_environment_timeout",
	24: "t3_protocol",
	25: "t3_session",
	26: "t3_session_timeout",
	27: "t3_session_output",
	28: "t3_shell",
	29: "t3_shell_timeout",
	30: "t3_shell_401",
	31: "t3_shell_403",
	32: "t3_shell_payload",
	33: "t3_anonymous_access",
	34: "t3_anonymous_denial",
	35: "git_init",
	36: "git_add",
	37: "git_commit",
	38: "git_rev_parse",
	39: "git_timeout",
	40: "state",
	41: "replay",
	42: "replay_timeout",
	43: "replay_502",
	44: "replay_protocol",
	45: "internal",
	46: "git",
	47: "replay_config",
}

func gateBAgentError(operation string, err error) error {
	var se *runtimeagent.StatusError
	if errors.As(err, &se) {
		return fmt.Errorf("%s: HTTP %d", operation, se.Code)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w", operation, context.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: %w", operation, context.Canceled)
	}
	return fmt.Errorf("%s failed", operation)
}

type RuntimeGateBInstanceClient interface {
	RunVerify(ctx context.Context, inst sqlc.AgentInstance, req oginit.VerifyRequest) (*oginit.VerifyResult, error)
	RuntimeStatus(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.StatusResponse, error)
}

type RuntimeAgentGateBDriver struct {
	client RuntimeGateBInstanceClient
}

var _ GateBDriver = (*RuntimeAgentGateBDriver)(nil)

func NewRuntimeAgentGateBDriver(client RuntimeGateBInstanceClient) *RuntimeAgentGateBDriver {
	return &RuntimeAgentGateBDriver{client: client}
}

func (d *RuntimeAgentGateBDriver) ExecuteStep(ctx context.Context, inst sqlc.AgentInstance, cli, step string) error {
	if d == nil || d.client == nil {
		return fmt.Errorf("%w: runtime gate_b instance client is not configured", ErrGateBBlocked)
	}
	var beforeRestarts int
	if step == GateBStepRestartT3 {
		st, err := d.client.RuntimeStatus(ctx, inst)
		if err != nil {
			if isUnsupportedRuntimeStatusErr(err) {
				return fmt.Errorf("%w: %v", ErrGateBBlocked, gateBAgentError("runtime agent /v1/status", err))
			}
			return gateBAgentError("read runtime status before restart_t3", err)
		}
		beforeRestarts = st.Restarts
	}

	timeoutSeconds := gateBStepTimeoutSeconds
	if step == GateBStepRestartT3 {
		timeoutSeconds = gateBRestartStepTimeoutSeconds
	}
	req := oginit.VerifyRequest{
		RecipeID:       gateBRecipeID(cli, step),
		Command:        []string{GateBStepRunnerBinary, "--cli", cli, "--step", step},
		TimeoutSeconds: timeoutSeconds,
		EgressProfile:  oginit.EgressProfileDefault,
	}
	res, err := d.client.RunVerify(ctx, inst, req)
	if err != nil {
		safe := gateBAgentError("runtime agent /v1/run-verify", err)
		if isUnsupportedRuntimeVerifyErr(err) {
			return fmt.Errorf("%w: %v", ErrGateBBlocked, safe)
		}
		return safe
	}
	if res == nil {
		return fmt.Errorf("%w: runtime agent returned empty /v1/run-verify result", ErrGateBBlocked)
	}
	if res.ExitCode == 127 {
		return fmt.Errorf("%w: runtime image does not bundle %s", ErrGateBBlocked, GateBStepRunnerBinary)
	}
	if res.TimedOut {
		return fmt.Errorf("gate_b step %s timed out after %dms", step, res.DurationMS)
	}
	if res.ExitCode != 0 || res.FailedCount > 0 {
		stage := gateBFailureStages[res.ExitCode]
		if stage == "" {
			stage = "unknown"
		}
		return fmt.Errorf("gate_b step %s exited with code %d (failed=%d stage=%s duration_ms=%d)",
			step, res.ExitCode, res.FailedCount, stage, res.DurationMS)
	}

	if step == GateBStepRestartT3 {
		after, err := d.client.RuntimeStatus(ctx, inst)
		if err != nil {
			return gateBAgentError("read runtime status after restart_t3", err)
		}
		if !after.RuntimeRunning || after.Restarts <= beforeRestarts {
			return fmt.Errorf("restart_t3 did not produce a verified live restart (running=%t restarts=%d->%d)",
				after.RuntimeRunning, beforeRestarts, after.Restarts)
		}
	}
	return nil
}

func gateBRecipeID(cli, step string) string {
	clean := func(s string) string {
		var b strings.Builder
		for _, r := range s {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
				b.WriteRune(r)
			default:
				b.WriteByte('-')
			}
		}
		if b.Len() == 0 {
			return "step"
		}
		return b.String()
	}
	id := "gate-b-" + clean(cli) + "-" + clean(step)
	if len(id) > 64 {
		id = id[:64]
	}
	return id
}

func isUnsupportedRuntimeVerifyErr(err error) bool {
	var se *runtimeagent.StatusError
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented, http.StatusBadGateway:
		return true
	default:
		return false
	}
}

func isUnsupportedRuntimeStatusErr(err error) bool {
	var se *runtimeagent.StatusError
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return true
	default:
		return false
	}
}
