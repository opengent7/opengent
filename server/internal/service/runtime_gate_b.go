package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/replay"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ErrGateBBlocked indicates that Gate B prerequisites (e.g., /v1/run-verify or the
// runtime-bundled Gate B step runner) are unavailable on the target instance, producing
// an honest coverage="blocked" verdict rather than a false pass or misclassification.
var ErrGateBBlocked = errors.New("gate_b prerequisites unavailable")

// PRD §9.4 mandatory deterministic Gate B scenario steps (D-144 M2).
const (
	GateBStepThreadCreate         = "thread_create"
	GateBStepStreamOutput         = "stream_output"
	GateBStepFileReadWrite        = "file_read_write"
	GateBStepPermissionConfirm    = "permission_confirm"
	GateBStepPermissionModeSwitch = "permission_mode_switch"
	GateBStepTurnCancel           = "turn_cancel"
	GateBStepRestartT3            = "restart_t3"
	GateBStepCheckpointRollback   = "checkpoint_rollback"
)

var MandatoryGateBSteps = []string{
	GateBStepThreadCreate,
	GateBStepStreamOutput,
	GateBStepFileReadWrite,
	GateBStepPermissionConfirm,
	GateBStepPermissionModeSwitch,
	GateBStepTurnCancel,
	GateBStepRestartT3,
	GateBStepCheckpointRollback,
}

type GateBScenarioResult struct {
	CLI    string   `json:"cli"`
	Status string   `json:"status"` // passed | failed | blocked
	Steps  []string `json:"steps_passed,omitempty"`
	Error  string   `json:"error,omitempty"`
}

// GateBEvidence binds a deterministic Gate B verdict to exact Runtime image digest,
// D-143 variant, per-CLI versions, T3 version, fixture digest, execution environment,
// replay counter assertions, and zero body-payload persistence assertions (D-144).
type GateBEvidence struct {
	RuntimeDigest      string                `json:"runtime_digest"`
	RuntimeVariant     string                `json:"runtime_variant"`
	T3Version          string                `json:"t3_version"`
	CLIVersions        map[string]string     `json:"cli_versions,omitempty"`
	FixtureID          string                `json:"fixture_id"`
	FixtureDigest      string                `json:"fixture_digest"`
	Environment        string                `json:"environment"`
	ExpectedSteps      int                   `json:"expected_steps"`
	ConsumedSteps      int                   `json:"consumed_steps"`
	DuplicateHits      int                   `json:"duplicate_hits"`
	UnmatchedHits      int                   `json:"unmatched_hits"`
	FallbackAttempts   int                   `json:"fallback_attempts"`
	T3RestartsObserved int                   `json:"t3_restarts_observed"`
	RequiredT3Restarts int                   `json:"required_t3_restarts"`
	BodyPayloadRows    int64                 `json:"body_payload_rows"`
	EvalPayloadRows    int64                 `json:"eval_payload_rows"`
	Scenarios          []GateBScenarioResult `json:"scenarios,omitempty"`
}

// RuntimeGateBRunner executes deterministic Gate B scenarios against a live verification instance.
type RuntimeGateBRunner interface {
	RunGateB(ctx context.Context, v sqlc.RuntimeVerification, rv sqlc.RuntimeVersion, inst sqlc.AgentInstance) (GateBEvidence, string, error)
}

// GateBDriver abstracts the T3 RPC client driving a single CLI through all 8 PRD §9.4 steps
// (including explicit T3 restart and thread resumption).
type GateBDriver interface {
	ExecuteStep(ctx context.Context, inst sqlc.AgentInstance, cli, step string) error
}

// ScriptedGateBRunner executes all 8 PRD §9.4 Gate B steps for every CLI declared by the
// RuntimeVersion variant, validates full replay consumption across scripted T3 restart,
// and verifies zero body capture rows were written during the verification run.
type ScriptedGateBRunner struct {
	Driver         GateBDriver
	Sessions       replay.SessionStore
	Fixture        replay.Fixture
	FixtureForCLIs func(clis []string) replay.Fixture
	Environment    string
	CountBodies    func(ctx context.Context, tenantID, instanceID string) (llmRows, evalRows int64, err error)
}

// NewPGGateBBodyCounter returns a PostgreSQL RLS-scoped verifier asserting zero persisted
// request/response payload rows across both llm_request_payloads and eval_trial_payloads
// for the given verification instance (D-144).
func NewPGGateBBodyCounter(st Store) func(ctx context.Context, tenantID, instanceID string) (int64, int64, error) {
	return func(ctx context.Context, tenantID, instanceID string) (int64, int64, error) {
		var llmRows, evalRows int64
		err := st.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			if llmRows, qerr = q.CountLLMRequestPayloadsByInstance(ctx, sqlc.CountLLMRequestPayloadsByInstanceParams{
				TenantID:   tenantID,
				InstanceID: instanceID,
			}); qerr != nil {
				return qerr
			}
			evalRows, qerr = q.CountEvalTrialPayloadsByInstance(ctx, sqlc.CountEvalTrialPayloadsByInstanceParams{
				TenantID:   tenantID,
				InstanceID: text(instanceID),
			})
			return qerr
		})
		return llmRows, evalRows, err
	}
}

func (r *ScriptedGateBRunner) RunGateB(
	ctx context.Context,
	v sqlc.RuntimeVerification,
	rv sqlc.RuntimeVersion,
	inst sqlc.AgentInstance,
) (GateBEvidence, string, error) {
	if r.Driver == nil || r.Sessions == nil {
		return GateBEvidence{}, domain.GateCoverageBlocked, errors.New("gate_b runner is missing driver or replay session store")
	}
	clis, cliVersions := extractDeclaredCLIs(rv)
	variant := "full"
	if len(clis) == 0 {
		variant = "base"
		clis = []string{"t3"}
	}
	fixture := r.Fixture
	if r.FixtureForCLIs != nil {
		fixture = r.FixtureForCLIs(clis)
	}
	fixtureDigest, err := fixture.Digest()
	if err != nil {
		return GateBEvidence{}, domain.GateCoverageBlocked, err
	}
	certID := inst.TunnelCertSerial
	if certID == "" {
		certID = inst.ID
	}
	key := replay.SessionKey{
		TenantID:          inst.TenantID,
		VerificationRunID: v.ID,
		InstanceCertID:    certID,
	}
	if _, err := r.Sessions.EnsureSession(ctx, key, fixtureDigest, len(fixture.Steps)); err != nil {
		return GateBEvidence{}, domain.GateCoverageBlocked, fmt.Errorf("ensure replay session: %w", err)
	}

	ev := GateBEvidence{
		RuntimeDigest:      rv.ImageRef,
		RuntimeVariant:     variant,
		T3Version:          rv.T3Version,
		CLIVersions:        cliVersions,
		FixtureID:          fixture.FixtureID,
		FixtureDigest:      fixtureDigest,
		Environment:        r.Environment,
		ExpectedSteps:      len(fixture.Steps),
		RequiredT3Restarts: fixture.RequiredT3Restarts,
	}

	var (
		anyFailed  bool
		anyBlocked bool
		firstErr   error
	)
	for _, cli := range clis {
		sc := GateBScenarioResult{CLI: cli, Status: domain.GateCoveragePassed}
		for _, step := range MandatoryGateBSteps {
			if err := r.Driver.ExecuteStep(ctx, inst, cli, step); err != nil {
				if errors.Is(err, ErrGateBBlocked) {
					sc.Status = domain.GateCoverageBlocked
					anyBlocked = true
				} else {
					sc.Status = domain.GateCoverageFailed
					anyFailed = true
				}
				sc.Error = fmt.Sprintf("step %s failed: %v", step, err)
				if firstErr == nil {
					firstErr = err
				}
				break
			}
			sc.Steps = append(sc.Steps, step)
			if step == GateBStepRestartT3 {
				if _, rerr := r.Sessions.RecordT3Restart(ctx, key); rerr != nil {
					sc.Status = domain.GateCoverageBlocked
					sc.Error = fmt.Sprintf("record t3 restart: %v", rerr)
					anyBlocked = true
					if firstErr == nil {
						firstErr = rerr
					}
					break
				}
			}
		}
		ev.Scenarios = append(ev.Scenarios, sc)
	}

	st, err := r.Sessions.GetSession(ctx, key)
	if err != nil {
		return ev, domain.GateCoverageBlocked, fmt.Errorf("read replay session counters: %w", err)
	}
	ev.ConsumedSteps = st.ConsumedSteps
	ev.DuplicateHits = st.DuplicateHits
	ev.UnmatchedHits = st.UnmatchedHits
	ev.FallbackAttempts = st.FallbackAttempts
	ev.T3RestartsObserved = st.T3RestartsObserved

	if r.CountBodies != nil {
		llmRows, evalRows, cerr := r.CountBodies(ctx, inst.TenantID, inst.ID)
		if cerr != nil {
			return ev, domain.GateCoverageBlocked, fmt.Errorf("verify zero body payload rows: %w", cerr)
		}
		ev.BodyPayloadRows = llmRows
		ev.EvalPayloadRows = evalRows
		if llmRows != 0 || evalRows != 0 {
			return ev, domain.GateCoverageFailed, fmt.Errorf("gate_b violated zero body persistence: llm_rows=%d eval_rows=%d", llmRows, evalRows)
		}
	}

	if anyFailed {
		return ev, domain.GateCoverageFailed, errors.New("one or more gate_b CLI scenarios failed")
	}
	if anyBlocked {
		return ev, domain.GateCoverageBlocked, firstErr
	}
	if err := replay.ValidateCompletion(st, fixture); err != nil {
		return ev, domain.GateCoverageFailed, err
	}
	return ev, domain.GateCoveragePassed, nil
}

func extractDeclaredCLIs(rv sqlc.RuntimeVersion) ([]string, map[string]string) {
	versions := map[string]string{}
	if len(rv.InstalledClis) > 0 {
		var raw map[string]any
		if json.Unmarshal(rv.InstalledClis, &raw) == nil {
			for k, v := range raw {
				switch tv := v.(type) {
				case string:
					versions[k] = tv
				case map[string]any:
					if ver, ok := tv["version"].(string); ok {
						versions[k] = ver
					}
				}
			}
		}
	}
	clis := slices.Clone(rv.CliOrder)
	for k := range versions {
		if !slices.Contains(clis, k) {
			clis = append(clis, k)
		}
	}
	slices.Sort(clis)
	return clis, versions
}
