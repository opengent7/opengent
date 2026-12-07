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
)

// 模型网关入口（endpoint_blocked 的 entry 标签）。
const (
	entryInstance   = "instance"    // 实例证书经代换端点
	entryVirtualKey = "virtual_key" // 推理入口的虚拟 Key
)

// blockedLogEvery 是同一类被拒端点（协议、方法、路径分桶、入口）两条日志之间的最短间隔；其间的次数只计数，在下一条日志中给出。
const blockedLogEvery = time.Minute

// ModelGatewayMetrics 是模型网关的 Prometheus 指标。目前只有允许列表之外的端点被拒次数：这类请求在鉴权与记账之前就以 404
// 结束，不进入账本与请求日志，运维只能从这里看到（例如新版本 Agent 开始调用一个未开放的端点）。
//
// 标签都有界：协议取已开放的三种，方法只取标准方法（其余为 other），路径只取前两段且只认已知的 API 资源名（其余为 other），
// 不含 ID、查询串、请求头或正文。
type ModelGatewayMetrics struct {
	blocked *prometheus.CounterVec
	// digestMismatch 是启动时摘要不一致而停用的插件（model_gateway.plugin_digest_mismatch=disable_plugin，D-084 第 92 项），
	// 每个插件一个取值 1 的序列；标签只取已注册插件的 plugin_key。
	digestMismatch *prometheus.GaugeVec
	// policyEvals 统计租户级模型网关声明式策略规则命中次数（D-127）；标签有界：mode（enforce/audit_only）与 action 固定枚举。
	policyEvals *prometheus.CounterVec

	mu   sync.Mutex
	last map[blockedKey]*blockedLog
	clk  clock.Clock
}

type blockedKey struct{ protocol, method, path, entry string }

type blockedLog struct {
	at         time.Time
	suppressed int
}

// NewModelGatewayMetrics 返回模型网关的指标（计数在内存中，Register 之后才导出）；clk 是日志节流的时钟，nil 时用系统时钟。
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
		last: map[blockedKey]*blockedLog{},
		clk:  clk,
	}
}

// Register 在 reg 上注册指标（Gateway 的 model_gateway.metrics_listen_addr）。
func (m *ModelGatewayMetrics) Register(reg prometheus.Registerer) error {
	if err := reg.Register(m.blocked); err != nil {
		return err
	}
	if err := reg.Register(m.digestMismatch); err != nil {
		return err
	}
	return reg.Register(m.policyEvals)
}

// policyEvaluated 记录一次策略规则命中（标签严格校验为固定枚举，绝不含租户 ID、策略名或正文）。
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

// PluginDigestMismatch 记录启动时因摘要不一致而停用的插件（m 为 nil 时什么都不做）。
func (m *ModelGatewayMetrics) PluginDigestMismatch(pluginKeys []string) {
	if m == nil {
		return
	}
	for _, k := range pluginKeys {
		m.digestMismatch.WithLabelValues(k).Set(1)
	}
}

// endpointBlocked 计数一次被拒的端点，并按 blockedLogEvery 节流写一条 Info 日志（只有协议、方法、路径分桶、入口与实例 ID，
// 不含请求头、正文、查询串与凭据）。m 为 nil 时什么都不做（只在测试中；应用组装时总是注入）。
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

// throttle 报告这一次是否该写日志，以及上一条日志之后被省略的次数。键的数量有界（标签有界），map 不会无限增长。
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

// methodLabel 是 method 标签：标准方法原样，其他（任意字符串）为 other。
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return method
	}
	return "other"
}

// apiVersions 与 apiResources 是路径分桶认得的前两段：OpenAI 与 Anthropic API 的版本段与资源名。其他路径（含 ID、
// 拼写变化或任意字符串）一律为 other，标签取值有界。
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

// endpointBucket 是 path（协议段之后、不含查询串）的分桶：已知版本段 + 已知资源名时为 "v1/files" 这样的前两段，否则为 other。
func endpointBucket(path string) string {
	segs := strings.SplitN(path, "/", 3)
	if len(segs) < 2 || !apiVersions[segs[0]] || !apiResources[segs[1]] {
		return "other"
	}
	return segs[0] + "/" + segs[1]
}
