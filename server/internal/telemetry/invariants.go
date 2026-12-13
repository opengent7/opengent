package telemetry

import (
	"github.com/prometheus/client_golang/prometheus"
)

// Bounded runtime invariant violation names (D-144 R5).
// Strictly low-cardinality enum values — NEVER include tenant/instance/user IDs, prompts, or secrets.
const (
	InvariantStopFenceRegression    = "stop_fence_regression"
	InvariantDrainHolderLeak        = "drain_holder_leak"
	InvariantAttemptWithoutLedger   = "attempt_without_ledger"
	InvariantRetryAfterFirstByte    = "retry_after_first_byte"
	InvariantReplayUnmatched        = "replay_unmatched"
	InvariantReplayFallbackAttempt  = "replay_fallback_attempt"
	InvariantTrialHeaderSpoof       = "trial_header_spoof"
	InvariantVirtualKeyEvalSpoof    = "virtual_key_eval_spoof"
	InvariantEphemeralCleanupStuck  = "ephemeral_cleanup_stuck"
	InvariantBodyCaptureEpochFence  = "body_capture_epoch_fence"
	InvariantSubscriptionDriftBlock = "subscription_drift_block"
	InvariantOther                  = "other"
)

var allowedInvariantNames = map[string]struct{}{
	InvariantStopFenceRegression:    {},
	InvariantDrainHolderLeak:        {},
	InvariantAttemptWithoutLedger:   {},
	InvariantRetryAfterFirstByte:    {},
	InvariantReplayUnmatched:        {},
	InvariantReplayFallbackAttempt:  {},
	InvariantTrialHeaderSpoof:       {},
	InvariantVirtualKeyEvalSpoof:    {},
	InvariantEphemeralCleanupStuck:  {},
	InvariantBodyCaptureEpochFence:  {},
	InvariantSubscriptionDriftBlock: {},
	InvariantOther:                  {},
}

// NormalizeInvariantName clamps any unknown/high-cardinality name to "other".
func NormalizeInvariantName(name string) string {
	if _, ok := allowedInvariantNames[name]; ok {
		return name
	}
	return InvariantOther
}

// InvariantMetrics exposes the low-cardinality Prometheus counter opengent_invariant_violation_total{name}.
type InvariantMetrics struct {
	violations *prometheus.CounterVec
}

func NewInvariantMetrics() *InvariantMetrics {
	return &InvariantMetrics{
		violations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "opengent_invariant_violation_total",
			Help: "Total runtime invariant violations detected by bounded invariant name (D-144 R5; metadata only).",
		}, []string{"name"}),
	}
}

func (m *InvariantMetrics) Register(reg prometheus.Registerer) error {
	if m == nil {
		return nil
	}
	return reg.Register(m.violations)
}

func (m *InvariantMetrics) Inc(name string) {
	if m == nil {
		return
	}
	m.violations.WithLabelValues(NormalizeInvariantName(name)).Inc()
}

// Counter returns the bounded Prometheus counter for a normalized invariant name.
func (m *InvariantMetrics) Counter(name string) prometheus.Counter {
	return m.violations.WithLabelValues(NormalizeInvariantName(name))
}
