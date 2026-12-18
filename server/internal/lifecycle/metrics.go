package lifecycle

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/opengent7/opengent/server/internal/domain"
)

const (
	labelUnknown = "unknown"
	labelNone    = "none"
)

var (
	phaseDurationBuckets = []float64{
		0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 60, 120, 300, 600,
	}
	configureStepDurationBuckets = []float64{
		0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 180,
	}
	startupDurationBuckets = []float64{
		0.5, 1, 2.5, 5, 10, 20, 30, 60, 120, 300, 600,
	}
)

var allowedPhases = map[string]struct{}{
	phaseSchedule:               {},
	phaseEnsure:                 {},
	phaseAwaitEnsure:            {},
	phaseConfigure:              {},
	phaseAwaitReady:             {},
	phaseDrainBeforeStop:        {},
	phaseRevokeBeforeStop:       {},
	phaseRevokeBeforeConfigure:  {},
	phaseStop:                   {},
	phaseAwaitStop:              {},
	phaseStopWithPendingRevoke:  {},
	phaseAwaitStopPendingRevoke: {},
	phaseDelete:                 {},
	phaseAwaitDelete:            {},
	phaseDrainBeforeSnapshot:    {},
	phaseSnapshotEnsure:         {},
	phaseAwaitSnapshotEnsure:    {},
	phaseSnapshotUpload:         {},
	phaseAwaitSnapshot:          {},
	phaseSnapshotResume:         {},
	phaseRebuildDelete:          {},
	phaseAwaitRebuildDelete:     {},
	phaseRebuildKeepDelete:      {},
	phaseAwaitRebuildKeepDelete: {},
	phaseRestore:                {},
	phaseAwaitRestore:           {},
	phaseReclaimDelete:          {},
	phaseAwaitReclaimDelete:     {},
}

var allowedOpTypes = map[string]struct{}{
	OpCreate:    {},
	OpStart:     {},
	OpStop:      {},
	OpDelete:    {},
	OpPurge:     {},
	OpUndelete:  {},
	OpRetry:     {},
	OpHibernate: {},
	OpWake:      {},
	OpRestart:   {},
	OpKeepAwake: {},
	OpSnapshot:  {},
	OpRebuild:   {},
	OpReclaim:   {},
	OpRestore:   {},
}

var allowedTargetTypes = map[string]struct{}{
	"docker":     {},
	"kubernetes": {},
	"ssh":        {},
	"sandbox":    {},
	"node":       {},
}

var allowedConfigureSteps = map[string]struct{}{
	"config_options":         {},
	"egress_sync":            {},
	"build_config":           {},
	"put_config":             {},
	"record_state":           {},
	"substitute":             {},
	"substitute_providers":   {},
	"substitute_mcp":         {},
	"managed_policy":         {},
	"install_acp":            {},
	"acp_install":            {},
	"expand":                 {},
	"agent_packages":         {},
	"drain_lock":             {},
	"cli_override":           {},
	"cli_overrides":          {},
	"sync_cli_overrides":     {},
	"resolve_installed_clis": {},
	"resolve_clis":           {},
	"scrub":                  {},
	"files_secrets":          {},
	"cap_sync":               {},
	"start_runtime":          {},
	"og_init":                {},
	"og_init_start":          {},
	"init_start":             {},
	"warm_undrain":           {},
	"warm_verify":            {},
	"capabilities":           {},
	"files":                  {},
	"secrets":                {},
	"total":                  {},
}

var allowedStartupOutcomes = map[string]struct{}{
	OpStatusSucceeded: {},
	OpStatusFailed:    {},
	"cancelled":       {},
}

// StartupMetrics exposes metadata-only, bounded-cardinality Prometheus histograms
// for lifecycle operation phase timing, configure sub-steps, and end-to-end startup latency.
// All label values are normalized against strict finite allowlists; instance, tenant, and
// operation IDs must never appear in Prometheus labels.
type StartupMetrics struct {
	phaseDuration         *prometheus.HistogramVec
	configureStepDuration *prometheus.HistogramVec
	startupDuration       *prometheus.HistogramVec
}

func NewStartupMetrics() *StartupMetrics {
	return &StartupMetrics{
		phaseDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "opengent_lifecycle_phase_duration_seconds",
			Help:    "Duration of individual lifecycle operation phases in seconds (metadata only).",
			Buckets: phaseDurationBuckets,
		}, []string{"phase", "op_type", "target_type", "wake_kind"}),
		configureStepDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "opengent_lifecycle_configure_step_duration_seconds",
			Help:    "Duration of runtime configure sub-steps in seconds (metadata only).",
			Buckets: configureStepDurationBuckets,
		}, []string{"step"}),
		startupDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "opengent_lifecycle_startup_duration_seconds",
			Help:    "End-to-end duration of lifecycle startup operations in seconds (metadata only).",
			Buckets: startupDurationBuckets,
		}, []string{"op_type", "target_type", "wake_kind", "outcome"}),
	}
}

func (m *StartupMetrics) Register(reg prometheus.Registerer) error {
	if m == nil || reg == nil {
		return nil
	}
	if err := reg.Register(m.phaseDuration); err != nil {
		return err
	}
	if err := reg.Register(m.configureStepDuration); err != nil {
		return err
	}
	return reg.Register(m.startupDuration)
}

func (m *StartupMetrics) ObservePhase(phase, opType, targetType, wakeKind string, d time.Duration) {
	if m == nil {
		return
	}
	if d < 0 {
		d = 0
	}
	m.phaseDuration.WithLabelValues(
		normalizePhase(phase),
		normalizeOpType(opType),
		normalizeTargetType(targetType),
		normalizeWakeKind(wakeKind),
	).Observe(d.Seconds())
}

func (m *StartupMetrics) ObserveConfigureStep(step string, d time.Duration) {
	if m == nil {
		return
	}
	if d < 0 {
		d = 0
	}
	m.configureStepDuration.WithLabelValues(normalizeConfigureStep(step)).Observe(d.Seconds())
}

func (m *StartupMetrics) ObserveStartup(opType, targetType, wakeKind, outcome string, d time.Duration) {
	if m == nil {
		return
	}
	if d < 0 {
		d = 0
	}
	m.startupDuration.WithLabelValues(
		normalizeOpType(opType),
		normalizeTargetType(targetType),
		normalizeWakeKind(wakeKind),
		normalizeStartupOutcome(outcome),
	).Observe(d.Seconds())
}

func normalizePhase(phase string) string {
	if _, ok := allowedPhases[phase]; ok {
		return phase
	}
	return labelUnknown
}

func normalizeOpType(opType string) string {
	if _, ok := allowedOpTypes[opType]; ok {
		return opType
	}
	return labelUnknown
}

func normalizeTargetType(targetType string) string {
	if _, ok := allowedTargetTypes[targetType]; ok {
		return targetType
	}
	return labelUnknown
}

func normalizeWakeKind(wakeKind string) string {
	switch wakeKind {
	case "", labelNone:
		return labelNone
	case domain.SandboxWakeWarm, domain.SandboxWakeCold:
		return wakeKind
	default:
		return labelUnknown
	}
}

func normalizeConfigureStep(step string) string {
	if _, ok := allowedConfigureSteps[step]; ok {
		return step
	}
	return labelUnknown
}

func normalizeStartupOutcome(outcome string) string {
	if _, ok := allowedStartupOutcomes[outcome]; ok {
		return outcome
	}
	return labelUnknown
}

func isStartupOp(opType string) bool {
	switch opType {
	case OpCreate, OpStart, OpWake, OpRestart, OpRetry, OpRebuild:
		return true
	default:
		return false
	}
}
