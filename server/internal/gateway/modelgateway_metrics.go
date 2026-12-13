package gateway

import (
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/telemetry"
)

const (
	entryInstance   = "instance"
	entryVirtualKey = "virtual_key"
)

const blockedLogEvery = time.Minute

// 所有 Prometheus 标签须严格有界，严禁包含 ID、查询串、请求头或正文。
type ModelGatewayMetrics struct {
	blocked               *prometheus.CounterVec
	digestMismatch        *prometheus.GaugeVec
	policyEvals           *prometheus.CounterVec
	evalPayloadEvents     *prometheus.CounterVec
	evalPayloadQueueDepth prometheus.Gauge
	evalPayloadQueueBytes prometheus.Gauge
	invariants            *telemetry.InvariantMetrics

	mu   sync.Mutex
	last map[blockedKey]*blockedLog
	clk  clock.Clock
}

type blockedKey struct{ protocol, method, path, entry string }

type blockedLog struct {
	at         time.Time
	suppressed int
}

func NewModelGatewayMetrics(clk clock.Clock) *ModelGatewayMetrics {
	if clk == nil {
		clk = clock.Real{}
	}
	return &ModelGatewayMetrics{
		blocked: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "opengent_model_gateway_endpoint_blocked_total",
			Help: "Model gateway requests refused with 404 because the endpoint is not an allowed inference endpoint, before authentication and the ledger.",
		}, []string{"protocol", "method", "path", "entry"}),
		digestMismatch: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "opengent_model_gateway_plugin_digest_mismatch",
			Help: "1 for each model gateway plugin disabled at startup because its manifest digest does not match the build (model_gateway.plugin_digest_mismatch=disable_plugin).",
		}, []string{"plugin_key"}),
		policyEvals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "opengent_model_gateway_policy_evaluations_total",
			Help: "Model gateway declarative policy rule matches by mode and bounded action enum (D-127).",
		}, []string{"mode", "action"}),
		evalPayloadEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "opengent_model_gateway_eval_payload_events_total",
			Help: "Bounded async Eval trial payload queue events by bounded outcome enum (D-144 M4; metadata only).",
		}, []string{"outcome"}),
		evalPayloadQueueDepth: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "opengent_model_gateway_eval_payload_queue_depth",
			Help: "Current number of scrubbed Eval trial payload events buffered in the Gateway async queue.",
		}),
		evalPayloadQueueBytes: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "opengent_model_gateway_eval_payload_queue_bytes",
			Help: "Current total scrubbed body bytes buffered in the Gateway async Eval payload queue.",
		}),
		invariants: telemetry.NewInvariantMetrics(),
		last:       map[blockedKey]*blockedLog{},
		clk:        clk,
	}
}

func (m *ModelGatewayMetrics) Register(reg prometheus.Registerer) error {
	if err := reg.Register(m.blocked); err != nil {
		return err
	}
	if err := reg.Register(m.digestMismatch); err != nil {
		return err
	}
	if err := reg.Register(m.policyEvals); err != nil {
		return err
	}
	if err := reg.Register(m.evalPayloadEvents); err != nil {
		return err
	}
	if err := reg.Register(m.evalPayloadQueueDepth); err != nil {
		return err
	}
	if err := reg.Register(m.evalPayloadQueueBytes); err != nil {
		return err
	}
	return m.invariants.Register(reg)
}

// Invariants exposes the shared bounded InvariantMetrics collector for co-located services
// (such as eval.Service epoch-fencing counters).
func (m *ModelGatewayMetrics) Invariants() *telemetry.InvariantMetrics {
	if m == nil {
		return nil
	}
	return m.invariants
}

func (m *ModelGatewayMetrics) evalPayloadEvent(outcome string) {
	if m == nil {
		return
	}
	switch outcome {
	case evalPayloadOutcomeEnqueued,
		evalPayloadOutcomePersisted,
		evalPayloadOutcomeFenced,
		evalPayloadOutcomeDroppedFull,
		evalPayloadOutcomeDroppedClosed,
		evalPayloadOutcomeError:
	default:
		return
	}
	m.evalPayloadEvents.WithLabelValues(outcome).Inc()
}

func (m *ModelGatewayMetrics) evalPayloadQueueState(depth int, bytes int64) {
	if m == nil {
		return
	}
	m.evalPayloadQueueDepth.Set(float64(depth))
	m.evalPayloadQueueBytes.Set(float64(bytes))
}

// RecordInvariantViolation increments opengent_invariant_violation_total{name} with bounded cardinality (D-144 R5).
func (m *ModelGatewayMetrics) RecordInvariantViolation(name string) {
	if m == nil {
		return
	}
	m.invariants.Inc(name)
}

func (m *ModelGatewayMetrics) policyEvaluated(mode, action string) {
	if m == nil {
		return
	}
	switch mode {
	case "enforce", "audit_only":
	default:
		return
	}
	switch action {
	case "deny", "cap_max_tokens", "set_reasoning_effort", "prefer_provider", "require_pii_redaction":
	default:
		return
	}
	m.policyEvals.WithLabelValues(mode, action).Inc()
}

func (m *ModelGatewayMetrics) PluginDigestMismatch(pluginKeys []string) {
	if m == nil {
		return
	}
	for _, k := range pluginKeys {
		m.digestMismatch.WithLabelValues(k).Set(1)
	}
}

func (m *ModelGatewayMetrics) endpointBlocked(logger *slog.Logger, proto wire.Protocol, method, path, entry, instanceID string) {
	if m == nil {
		return
	}
	k := blockedKey{protocol: string(proto), method: methodLabel(method), path: endpointBucket(path), entry: entry}
	m.blocked.WithLabelValues(k.protocol, k.method, k.path, k.entry).Inc()
	suppressed, ok := m.throttle(k)
	if !ok || logger == nil {
		return
	}
	attrs := []any{"protocol", k.protocol, "method", k.method, "path_bucket", k.path, "entry", k.entry}
	if instanceID != "" {
		attrs = append(attrs, "instance_id", instanceID)
	}
	if suppressed > 0 {
		attrs = append(attrs, "suppressed", suppressed)
	}
	logger.Info("model gateway refused an endpoint outside the allowlist", attrs...)
}

func (m *ModelGatewayMetrics) throttle(k blockedKey) (int, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clk.Now()
	l := m.last[k]
	if l == nil {
		m.last[k] = &blockedLog{at: now}
		return 0, true
	}
	if now.Sub(l.at) < blockedLogEvery {
		l.suppressed++
		return 0, false
	}
	n := l.suppressed
	l.at, l.suppressed = now, 0
	return n, true
}

func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return method
	}
	return "other"
}

// 仅识别已知版本段与资源名，其余路径一律归为 other 以保证标签基数有界。
var (
	apiVersions  = map[string]bool{"v1": true, "v1beta": true}
	apiResources = map[string]bool{
		"messages": true, "chat": true, "completions": true, "responses": true, "embeddings": true, "models": true,
		"files": true, "batches": true, "fine_tuning": true, "fine-tunes": true, "images": true, "audio": true,
		"moderations": true, "assistants": true, "threads": true, "vector_stores": true, "uploads": true,
		"organization": true, "organizations": true, "realtime": true, "containers": true, "conversations": true,
		"evals": true, "skills": true, "complete": true, "experimental": true,
	}
)

func endpointBucket(path string) string {
	segs := strings.SplitN(path, "/", 3)
	if len(segs) < 2 || !apiVersions[segs[0]] || !apiResources[segs[1]] {
		return "other"
	}
	return segs[0] + "/" + segs[1]
}
