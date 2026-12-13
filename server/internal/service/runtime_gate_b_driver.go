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

// GateBStepRunnerBinary is the runtime-bundled declarative Gate B step driver executed via
// og-init OpRunVerify inside ephemeral runtime verification instances (D-144 R2 / M2).
const GateBStepRunnerBinary = "/opt/opengent/bin/og-gate-b-step"

const (
	gateBStepTimeoutSeconds        = 30
	gateBRestartStepTimeoutSeconds = 60
)

// RuntimeGateBInstanceClient is the minimal mTLS ControlPort client satisfied by *lifecycle.Controller.
type RuntimeGateBInstanceClient interface {
	RunVerify(ctx context.Context, inst sqlc.AgentInstance, req oginit.VerifyRequest) (*oginit.VerifyResult, error)
	RuntimeStatus(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.StatusResponse, error)
}

// RuntimeAgentGateBDriver executes PRD §9.4 Gate B scenario steps on a live verification
// instance through runtime-agent POST /v1/run-verify and positively confirms T3 restart
// counters via GET /v1/status. Missing runtime support produces ErrGateBBlocked (never fake pass).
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
				return fmt.Errorf("%w: runtime agent /v1/status unavailable: %v", ErrGateBBlocked, err)
			}
			return fmt.Errorf("read runtime status before restart_t3: %w", err)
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
		if isUnsupportedRuntimeVerifyErr(err) {
			return fmt.Errorf("%w: runtime agent does not support /v1/run-verify: %v", ErrGateBBlocked, err)
		}
		return err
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
		return fmt.Errorf("gate_b step %s exited with code %d (failed=%d)", step, res.ExitCode, res.FailedCount)
	}

	if step == GateBStepRestartT3 {
		after, err := d.client.RuntimeStatus(ctx, inst)
		if err != nil {
			return fmt.Errorf("read runtime status after restart_t3: %w", err)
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
