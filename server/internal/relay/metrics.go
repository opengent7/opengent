package relay

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	relayv1 "github.com/opengent7/opengent/server/proto/gen/relay/v1"
)

const (
	resultForwarded           = "forwarded"
	resultSNIMismatch         = "sni_mismatch"
	resultBadHello            = "bad_hello"
	resultNoConnector         = "no_connector"
	resultOpenTimeout         = "open_timeout"
	resultRejectedByConnector = "rejected_by_connector"
)

type metrics struct {
	reg        *prometheus.Registry
	sessions   *prometheus.GaugeVec
	conns      *prometheus.CounterVec
	active     *prometheus.GaugeVec
	bytes      *prometheus.CounterVec
	openTime   prometheus.Histogram
	certExpiry prometheus.GaugeFunc
}

func newMetrics(certExpirySeconds func() float64) *metrics {
	m := &metrics{
		reg: prometheus.NewRegistry(),
		sessions: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "opengent_relay_connector_sessions", Help: "Connected connector sessions by Gateway replica.",
		}, []string{"peer"}),
		conns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "opengent_relay_connections_total", Help: "Sandbox connections by service and result.",
		}, []string{"service", "result"}),
		active: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "opengent_relay_active_connections", Help: "Sandbox connections being forwarded.",
		}, []string{"service"}),
		bytes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "opengent_relay_bytes_total", Help: "Forwarded bytes; upstream is sandbox to platform.",
		}, []string{"service", "direction"}),
		openTime: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "opengent_relay_open_seconds", Help: "Time from Open to the connector's data stream.",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10},
		}),
		certExpiry: prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "opengent_relay_cert_expiry_seconds", Help: "Seconds until the relay certificate expires.",
		}, certExpirySeconds),
	}
	m.reg.MustRegister(m.sessions, m.conns, m.active, m.bytes, m.openTime, m.certExpiry,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	// 预初始化所有服务×结果序列，避免告警规则处理缺失序列。
	for _, svc := range publicServices {
		label := serviceLabel(svc)
		for _, r := range []string{
			resultForwarded, resultSNIMismatch, resultBadHello, resultRateLimited, resultCIDRDenied,
			resultNoConnector, resultOpenTimeout, resultRejectedByConnector,
		} {
			m.conns.WithLabelValues(label, r)
		}
		m.active.WithLabelValues(label)
		m.bytes.WithLabelValues(label, "upstream")
		m.bytes.WithLabelValues(label, "downstream")
	}
	return m
}

func (m *metrics) handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{Registry: m.reg})
}

var publicServices = []relayv1.Service{relayv1.Service_SERVICE_ENROLL, relayv1.Service_SERVICE_HUB, relayv1.Service_SERVICE_CREDENTIAL}

func serviceLabel(s relayv1.Service) string {
	switch s {
	case relayv1.Service_SERVICE_ENROLL:
		return "enroll"
	case relayv1.Service_SERVICE_HUB:
		return "hub"
	case relayv1.Service_SERVICE_CREDENTIAL:
		return "credential"
	default:
		return "unknown"
	}
}

func (s *Server) HTTPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", s.metrics.handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if !s.Healthy() {
			http.Error(w, "no connector session", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}
