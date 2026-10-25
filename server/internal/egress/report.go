package egress

import (
	"log/slog"
	"net/netip"
)

const (
	// ReasonUnknownClient 表示来源地址不属于已知实例。
	ReasonUnknownClient = "unknown_client"
	// ReasonDNSNotAllowed 表示查询的域名未通过 DNS 白名单。
	ReasonDNSNotAllowed = "dns_not_allowed"
	// ReasonNoTarget 表示连接未提供可识别的 TLS SNI 或 HTTP Host。
	ReasonNoTarget = "no_target_host"
	// ReasonDomainNotAllow 表示目标域名在请求端口上未被允许。
	ReasonDomainNotAllow = "domain_not_allowed"
	// ReasonAddressNotAllow 表示目标 IP 地址在请求端口上未被允许。
	ReasonAddressNotAllow = "address_not_allowed"
	// ReasonResolveFailed 表示目标域名解析失败或没有返回地址。
	ReasonResolveFailed = "resolve_failed"
)

// BlockEvent 是一次被拦截的出站访问（需求文档 §8.6.7"可观测"）。只记录目标，不记录内容。
type BlockEvent struct {
	Client Client
	// ClientIP 在来源未知时记录来源地址。
	ClientIP netip.Addr
	Host     string
	Addr     netip.Addr
	Port     uint16
	Reason   string
}

// Reporter 接收拦截记录（N5 保存 7 天并提供查询；当前实现写日志）。
type Reporter interface {
	Blocked(e BlockEvent)
}

// LogReporter 把拦截记录写入结构化日志。
type LogReporter struct{ Logger *slog.Logger }

// Blocked 实现 Reporter。
func (r LogReporter) Blocked(e BlockEvent) {
	attrs := []any{"reason", e.Reason, "instance_id", e.Client.InstanceID, "tenant_id", e.Client.TenantID, "host", e.Host, "port", e.Port}
	if e.Addr.IsValid() {
		attrs = append(attrs, "addr", e.Addr.String())
	}
	if e.ClientIP.IsValid() {
		attrs = append(attrs, "client_ip", e.ClientIP.String())
	}
	r.Logger.Info("egress blocked", attrs...)
}
