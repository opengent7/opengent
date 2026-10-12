package egress

import (
	"log/slog"
	"net/netip"
)

// 拦截原因。
const (
	ReasonUnknownClient   = "unknown_client"
	ReasonDNSNotAllowed   = "dns_not_allowed"
	ReasonNoTarget        = "no_target_host"
	ReasonDomainNotAllow  = "domain_not_allowed"
	ReasonAddressNotAllow = "address_not_allowed"
	ReasonResolveFailed   = "resolve_failed"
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
