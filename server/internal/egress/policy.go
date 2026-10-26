// Package egress 是出站代理 opengent-egress 的实现（需求文档 §8.6.7）：DNS 引流、TLS SNI / HTTP Host 判定、
// 白名单规则匹配与拦截记录。规则的维护与下发在控制面（N3），代理从策略文件读取并热加载。
package egress

import (
	"net/netip"

	"github.com/opengent7/opengent/server/internal/egress/policy"
)

const (
	// ActionAllow 放行匹配的目标，但不能覆盖拒绝规则或云元数据红线。
	ActionAllow = policy.ActionAllow
	// ActionDeny 拒绝匹配的目标，优先于允许规则。
	ActionDeny = policy.ActionDeny
)

// DefaultPorts 是规则未指定端口时的默认端口。
var DefaultPorts = policy.DefaultPorts

// Rule 是一条出站规则，规则校验与匹配由纯规则包实现。
type Rule = policy.Rule

// Policy 是一个实例适用的规则集合。
type Policy = policy.Policy

// NormalizeHost 把主机名规范化为小写、去掉结尾的点与端口；非法主机名返回空字符串。
func NormalizeHost(h string) string { return policy.NormalizeHost(h) }

// IsMetadataHost 报告主机名是否是云元数据主机名或其子域名。
func IsMetadataHost(host string) bool { return policy.IsMetadataHost(host) }

// IsMetadata 报告地址是否是云元数据地址。
func IsMetadata(a netip.Addr) bool { return policy.IsMetadata(a) }

// IsPrivate 报告地址是否属于私有或特殊地址段。
func IsPrivate(a netip.Addr) bool { return policy.IsPrivate(a) }

// WildcardMatchesMetadataHost 报告通配域名是否可能匹配云元数据主机名。
func WildcardMatchesMetadataHost(suffix string, includeApex bool) bool {
	return policy.WildcardMatchesMetadataHost(suffix, includeApex)
}

// OverlapsPrivate 报告网段是否与私有或特殊地址段（含云元数据地址）有交集。
func OverlapsPrivate(p netip.Prefix) bool { return policy.OverlapsPrivate(p) }

// WithinPrivate 报告网段是否完全落在某个私有或特殊地址段（或云元数据地址）内。
func WithinPrivate(p netip.Prefix) bool { return policy.WithinPrivate(p) }

// MetadataPrefixes 返回云元数据地址的副本。
func MetadataPrefixes() []netip.Prefix { return policy.MetadataPrefixes() }
