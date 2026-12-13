package service

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/replay"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeGateBInstanceClient struct {
	runVerify func(ctx context.Context, inst sqlc.AgentInstance, req oginit.VerifyRequest) (*oginit.VerifyResult, error)
	status    func(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.StatusResponse, error)
}

func (f *fakeGateBInstanceClient) RunVerify(ctx context.Context, inst sqlc.AgentInstance, req oginit.VerifyRequest) (*oginit.VerifyResult, error) {
	return f.runVerify(ctx, inst, req)
}

func (f *fakeGateBInstanceClient) RuntimeStatus(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
	return f.status(ctx, inst)
}

func TestRuntimeAgentGateBDriverHonestBlockedAndRestartProof(t *testing.T) {
	ctx := context.Background()
	inst := sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1"}

	t.Run("404 from legacy runtime agent maps to ErrGateBBlocked", func(t *testing.T) {
		drv := NewRuntimeAgentGateBDriver(&fakeGateBInstanceClient{
			runVerify: func(context.Context, sqlc.AgentInstance, oginit.VerifyRequest) (*oginit.VerifyResult, error) {
				return nil, &runtimeagent.StatusError{Method: http.MethodPost, Path: "/v1/run-verify", Code: http.StatusNotFound, Body: "not found"}
			},
			status: func(context.Context, sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
				return runtimeagent.StatusResponse{RuntimeRunning: true}, nil
			},
		})
		err := drv.ExecuteStep(ctx, inst, "claude", GateBStepThreadCreate)
		if !errors.Is(err, ErrGateBBlocked) {
			t.Fatalf("expected ErrGateBBlocked, got %v", err)
		}
	})

	t.Run("exit 127 missing gate-b binary maps to ErrGateBBlocked", func(t *testing.T) {
		drv := NewRuntimeAgentGateBDriver(&fakeGateBInstanceClient{
			runVerify: func(context.Context, sqlc.AgentInstance, oginit.VerifyRequest) (*oginit.VerifyResult, error) {
				return &oginit.VerifyResult{RecipeID: "gate-b-claude-thread_create", ExitCode: 127}, nil
			},
			status: func(context.Context, sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
				return runtimeagent.StatusResponse{RuntimeRunning: true}, nil
			},
		})
		err := drv.ExecuteStep(ctx, inst, "claude", GateBStepThreadCreate)
		if !errors.Is(err, ErrGateBBlocked) {
			t.Fatalf("expected ErrGateBBlocked on exit 127, got %v", err)
		}
	})

	t.Run("restart_t3 fails unless runtime-agent restarts counter strictly increases", func(t *testing.T) {
		restarts := 1
		drv := NewRuntimeAgentGateBDriver(&fakeGateBInstanceClient{
			runVerify: func(context.Context, sqlc.AgentInstance, oginit.VerifyRequest) (*oginit.VerifyResult, error) {
				return &oginit.VerifyResult{RecipeID: "gate-b-claude-restart_t3", ExitCode: 0}, nil
			},
			status: func(context.Context, sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
				return runtimeagent.StatusResponse{RuntimeRunning: true, Restarts: restarts}, nil
			},
		})
		err := drv.ExecuteStep(ctx, inst, "claude", GateBStepRestartT3)
		if err == nil || errors.Is(err, ErrGateBBlocked) {
			t.Fatalf("expected hard failure when restart counter did not increase, got %v", err)
		}

		// Now simulate a genuine restart increment during run_verify.
		drv2 := NewRuntimeAgentGateBDriver(&fakeGateBInstanceClient{
			runVerify: func(context.Context, sqlc.AgentInstance, oginit.VerifyRequest) (*oginit.VerifyResult, error) {
				restarts++
				return &oginit.VerifyResult{RecipeID: "gate-b-claude-restart_t3", ExitCode: 0}, nil
			},
			status: func(context.Context, sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
				return runtimeagent.StatusResponse{RuntimeRunning: true, Restarts: restarts}, nil
			},
		})
		if err := drv2.ExecuteStep(ctx, inst, "claude", GateBStepRestartT3); err != nil {
			t.Fatalf("expected restart_t3 pass when restarts incremented, got %v", err)
		}
	})

	t.Run("ScriptedGateBRunner reports blocked on ErrGateBBlocked and failed on non-zero bodies", func(t *testing.T) {
		sessions := replay.NewMemorySessionStore()
		rv := sqlc.RuntimeVersion{
			ID: "rtv_1", ImageRef: "ghcr.io/opengent/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			T3Version: "1.9.0", CliOrder: []string{"claude"},
		}
		v := sqlc.RuntimeVerification{ID: "ver_1", RuntimeVersionID: "rtv_1", TenantID: "tnt_1"}

		blockedRunner := &ScriptedGateBRunner{
			Driver: NewRuntimeAgentGateBDriver(&fakeGateBInstanceClient{
				runVerify: func(context.Context, sqlc.AgentInstance, oginit.VerifyRequest) (*oginit.VerifyResult, error) {
					return &oginit.VerifyResult{ExitCode: 127}, nil
				},
				status: func(context.Context, sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
					return runtimeagent.StatusResponse{RuntimeRunning: true}, nil
				},
			}),
			Sessions:       sessions,
			FixtureForCLIs: replay.DefaultGateBFixtureForCLIs,
			Environment:    "test",
			CountBodies:    func(context.Context, string, string) (int64, int64, error) { return 0, 0, nil },
		}
		ev, cov, err := blockedRunner.RunGateB(ctx, v, rv, inst)
		if cov != domain.GateCoverageBlocked || err == nil {
			t.Fatalf("expected GateCoverageBlocked, got cov=%s err=%v ev=%+v", cov, err, ev)
		}
		if len(ev.Scenarios) != 1 || ev.Scenarios[0].Status != domain.GateCoverageBlocked {
			t.Fatalf("expected scenario status blocked, got %+v", ev.Scenarios)
		}

		// Privacy violation (non-zero payload rows) must ALWAYS produce GateCoverageFailed even when blocked.
		blockedRunner.CountBodies = func(context.Context, string, string) (int64, int64, error) { return 1, 0, nil }
		_, cov, err = blockedRunner.RunGateB(ctx, v, rv, inst)
		if cov != domain.GateCoverageFailed || err == nil {
			t.Fatalf("expected GateCoverageFailed on non-zero body rows, got cov=%s err=%v", cov, err)
		}
	})
}
