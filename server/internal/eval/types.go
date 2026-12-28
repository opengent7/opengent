package eval

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/telemetry"
)

const (
	SeedKindGitRef         = "git_ref"
	SeedKindForkSnapshotRO = "fork_snapshot_ro"

	RunKindAgentEval           = "agent_eval"
	RunKindRuntimeVerification = "runtime_verification"

	VerdictModeAdvisory = "advisory"
	VerdictModeEnforced = "enforced"

	RunStatusQueued    = "queued"
	RunStatusRunning   = "running"
	RunStatusCompleted = "completed"
	RunStatusFailed    = "failed"
	RunStatusBlocked   = "blocked"
	RunStatusCancelled = "cancelled"

	TrialStatusQueued     = "queued"
	TrialStatusRunning    = "running"
	TrialStatusPassed     = "passed"
	TrialStatusFailed     = "failed"
	TrialStatusInfraError = "infra_error"
	TrialStatusBlocked    = "blocked"
	TrialStatusCancelled  = "cancelled"

	DriveStateNone           = ""
	DriveStateQueued         = "queued"
	DriveStateWaitingSandbox = "waiting_sandbox"
	DriveStateRunning        = "running"
	DriveStateCompleted      = "completed"
	DriveStateFailed         = "failed"

	AgentDriverGatewayPrompt   = "gateway_prompt"
	AgentDriverCodingAgentLoop = "coding_agent_loop"
	AgentDriverClaudeCode      = "claude-code"
	AgentDriverCodex           = "codex"
	AgentDriverOpenCode        = "opencode"
	AgentDriverPi              = "pi"

	DefaultAgentMaxTurns = 8
	MaxAgentMaxTurns     = 25
)

type Store interface {
	WithScope(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error
	WithScopeTx(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error
}

type scopeReadBatcher interface {
	WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error
}

func withScopeReadBatch(ctx context.Context, st Store, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	scope.ReadOnly = true
	if b, ok := st.(scopeReadBatcher); ok && b != nil {
		return b.WithScopeReadBatch(ctx, scope, steps...)
	}
	return st.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		for _, step := range steps {
			if err := step(q); err != nil {
				return err
			}
		}
		return nil
	})
}

type TenantTarget struct {
	ID         string
	TenantID   string
	ProjectIDs []string
	Ready      bool
}

type TargetLookup interface {
	LookupTenantTarget(ctx context.Context, tenantID, projectID, targetID string) (TenantTarget, error)
}

type QuotaChecker interface {
	CheckTenantQuota(ctx context.Context, tenantID, projectID string, requestedTrials int) error
}

type VerifyExecutor interface {
	RunVerify(ctx context.Context, tenantID, instanceID string, req oginit.VerifyRequest) (*oginit.VerifyResult, error)
}

type TelemetryRecorder interface {
	Emit(ev telemetry.LLMSpanEvent) bool
}

type TrialDriveEnqueuer interface {
	EnqueueEvalTrialDriveTx(ctx context.Context, tx pgx.Tx, tenantID, trialID string) error
	EnqueueEvalTrialDrive(ctx context.Context, tenantID, trialID string) error
}

type TrialTaskSpec struct {
	AgentDriver  string                `json:"agent_driver,omitempty"`
	MaxTurns     int                   `json:"max_turns,omitempty"`
	TaskPrompt   string                `json:"task_prompt,omitempty"`
	TaskRecipe   *oginit.VerifyRequest `json:"task_recipe,omitempty"`
	AutoComplete *bool                 `json:"auto_complete,omitempty"`
	RequestedBy  string                `json:"requested_by,omitempty"`
}

type Suite struct {
	ID             string               `json:"id"`
	TenantID       string               `json:"tenant_id"`
	ProjectID      string               `json:"project_id"`
	Name           string               `json:"name"`
	Description    string               `json:"description"`
	SeedKind       string               `json:"seed_kind"`
	SeedRef        string               `json:"seed_ref"`
	SeedDigest     string               `json:"seed_digest"`
	VerifyRecipe   oginit.VerifyRequest `json:"verify_recipe"`
	CaptureEnabled bool                 `json:"capture_enabled"`
	CaptureEpoch   int64                `json:"capture_epoch"`
	CreatedBy      string               `json:"created_by"`
	CreatedAt      time.Time            `json:"created_at"`
	UpdatedAt      time.Time            `json:"updated_at"`
}

type ArmSpec struct {
	ArmKey          string            `json:"arm_key"`
	RouteGroupID    string            `json:"route_group_id"`
	RequestedModel  string            `json:"requested_model,omitempty"`
	AgentVersion    string            `json:"agent_version,omitempty"`
	AgentVersions   map[string]string `json:"agent_versions,omitempty"`
	PluginID        string            `json:"plugin_id,omitempty"`
	EvalApprovalID  string            `json:"eval_approval_id,omitempty"`
	MaxConcurrency  int32             `json:"max_concurrency,omitempty"`
	ShadowDuplicate bool              `json:"shadow_duplicate,omitempty"`
}

type Run struct {
	ID          string     `json:"id"`
	TenantID    string     `json:"tenant_id"`
	SuiteID     string     `json:"suite_id"`
	RunKind     string     `json:"run_kind"`
	VerdictMode string     `json:"verdict_mode"`
	Status      string     `json:"status"`
	Arms        []ArmSpec  `json:"arms"`
	Summary     RunSummary `json:"summary"`
	CreatedBy   string     `json:"created_by"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type Trial struct {
	ID                 string        `json:"id"`
	TenantID           string        `json:"tenant_id"`
	RunID              string        `json:"run_id"`
	SuiteID            string        `json:"suite_id"`
	RunKind            string        `json:"run_kind"`
	ArmKey             string        `json:"arm_key"`
	TargetID           string        `json:"target_id"`
	RouteGroupID       string        `json:"route_group_id"`
	RequestedModel     string        `json:"requested_model,omitempty"`
	AgentVersion       string        `json:"agent_version"`
	InstanceID         string        `json:"instance_id,omitempty"`
	InstanceState      string        `json:"instance_state,omitempty"`
	SeedStatus         string        `json:"seed_status,omitempty"`
	SeedDigestObserved string        `json:"seed_digest_observed,omitempty"`
	DriveState         string        `json:"drive_state,omitempty"`
	DriveAttempts      int32         `json:"drive_attempts,omitempty"`
	DriveLastError     string        `json:"drive_last_error,omitempty"`
	EvalApprovalID     string        `json:"eval_approval_id,omitempty"`
	EvalApprovalDigest string        `json:"eval_approval_digest,omitempty"`
	MaxConcurrency     int32         `json:"max_concurrency"`
	Status             string        `json:"status"`
	BlockReason        string        `json:"block_reason,omitempty"`
	GraderResults      GraderResults `json:"grader_results"`
	LedgerSummary      LedgerSummary `json:"ledger_summary"`
	StartedAt          *time.Time    `json:"started_at,omitempty"`
	FinishedAt         *time.Time    `json:"finished_at,omitempty"`
	CreatedAt          time.Time     `json:"created_at"`
	UpdatedAt          time.Time     `json:"updated_at"`
}

type MutationSummary struct {
	MutantsTotal  int  `json:"mutants_total"`
	MutantsKilled int  `json:"mutants_killed"`
	Skipped       bool `json:"skipped,omitempty"`
}

type ContractCheckSummary struct {
	ChecksTotal  int `json:"checks_total"`
	ChecksPassed int `json:"checks_passed"`
	ChecksFailed int `json:"checks_failed"`
}

type GraderResults struct {
	Passed        bool                  `json:"passed"`
	Verify        *oginit.VerifyResult  `json:"verify,omitempty"`
	Mutation      *MutationSummary      `json:"mutation,omitempty"`
	Contract      *ContractCheckSummary `json:"contract,omitempty"`
	FailureReason string                `json:"failure_reason,omitempty"`
}

type LedgerSummary struct {
	RequestCount    int64  `json:"request_count"`
	AttemptCount    int64  `json:"attempt_count"`
	FailoverCount   int64  `json:"failover_count"`
	ErrorCount      int64  `json:"error_count"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	CacheWriteToken int64  `json:"cache_write_tokens"`
	ReasoningTokens int64  `json:"reasoning_tokens"`
	TotalLatencyMS  int64  `json:"total_latency_ms"`
	TotalCostAmount string `json:"total_cost_amount"`
}

type ArmComparison struct {
	ArmKey          string  `json:"arm_key"`
	RouteGroupID    string  `json:"route_group_id"`
	AgentVersion    string  `json:"agent_version,omitempty"`
	TrialsTotal     int     `json:"trials_total"`
	TrialsPassed    int     `json:"trials_passed"`
	TrialsFailed    int     `json:"trials_failed"`
	TrialsBlocked   int     `json:"trials_blocked"`
	TrialsInfraErr  int     `json:"trials_infra_error"`
	PassRate        float64 `json:"pass_rate"`
	TotalTokens     int64   `json:"total_tokens"`
	TotalFailovers  int64   `json:"total_failovers"`
	AvgLatencyMS    int64   `json:"avg_latency_ms"`
	TotalCostAmount string  `json:"total_cost_amount"`
}

type RunSummary struct {
	VerdictMode         string          `json:"verdict_mode"`
	ShadowTrafficDenied bool            `json:"shadow_traffic_denied"`
	FleetScalingStatus  string          `json:"fleet_scaling_status"`
	Arms                []ArmComparison `json:"arms"`
}
