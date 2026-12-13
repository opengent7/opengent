package telemetry

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestInvariantMetricsBoundedCardinality(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewInvariantMetrics()
	if err := m.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	m.Inc(InvariantReplayUnmatched)
	m.Inc(InvariantReplayUnmatched)
	m.Inc("ins_01secret_high_cardinality_attacker_input")

	if got := testutil.ToFloat64(m.violations.WithLabelValues(InvariantReplayUnmatched)); got != 2 {
		t.Fatalf("replay_unmatched = %v, want 2", got)
	}
	if got := testutil.ToFloat64(m.violations.WithLabelValues(InvariantOther)); got != 1 {
		t.Fatalf("other = %v, want 1", got)
	}
}
