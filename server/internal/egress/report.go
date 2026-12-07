package egress

import (
	"log/slog"
	"net/netip"
)

const (
	ReasonUnknownClient   = "unknown_client"
	ReasonDNSNotAllowed   = "dns_not_allowed"
	ReasonNoTarget        = "no_target_host"
	ReasonDomainNotAllow  = "domain_not_allowed"
	ReasonAddressNotAllow = "address_not_allowed"
	ReasonResolveFailed   = "resolve_failed"
)

// 只记录被拦截的目标元数据，严禁记录请求内容。
type BlockEvent struct {
	Client   Client
	ClientIP netip.Addr
	Host     string
	Addr     netip.Addr
	Port     uint16
	Reason   string
}

type Reporter interface {
	Blocked(e BlockEvent)
}

type LogReporter struct{ Logger *slog.Logger }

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
