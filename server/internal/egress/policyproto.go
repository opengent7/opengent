package egress

import (
	"fmt"
	"net/netip"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// PolicyFromProto 把控制面下发的规则转换为代理的策略。
func PolicyFromProto(r *tunnelv1.EgressRules) (Policy, error) {
	var out Policy
	for _, pr := range r.GetRules() {
		rule := Rule{Domain: pr.GetDomain(), Action: pr.GetAction(), Platform: pr.GetPlatform()}
		if c := pr.GetCidr(); c != "" {
			p, err := netip.ParsePrefix(c)
			if err != nil {
				return out, fmt.Errorf("cidr %q: %w", c, err)
			}
			rule.CIDR = p
		}
		for _, port := range pr.GetPorts() {
			if port == 0 || port > 65535 {
				return out, fmt.Errorf("port %d", port)
			}
			rule.Ports = append(rule.Ports, uint16(port))
		}
		if at := pr.GetExpiresAtUnix(); at > 0 {
			rule.ExpiresAt = time.Unix(at, 0).UTC()
		}
		out.Rules = append(out.Rules, rule)
	}
	return out, nil
}

// BuildPolicyFile 把控制面下发的出站策略写成代理的策略文件：实例 ID 换成实例在代理看来的来源地址。addr 返回实例的
// 地址；ok 为 false 表示实例当前没有地址（尚未创建或已停止），跳过，地址出现后重新生成时补上。结果已按代理加载时的
// 规则校验。
func BuildPolicyFile(p *tunnelv1.EgressPolicy, addr func(*tunnelv1.EgressInstance) (netip.Addr, bool, error)) (PolicyFile, error) {
	file := PolicyFile{Policies: map[string]Policy{}}
	for key, rules := range p.GetPolicies() {
		pol, err := PolicyFromProto(rules)
		if err != nil {
			return PolicyFile{}, fmt.Errorf("policy %s: %w", key, err)
		}
		file.Policies[key] = pol
	}
	for _, in := range p.GetInstances() {
		ip, ok, err := addr(in)
		if err != nil {
			return PolicyFile{}, fmt.Errorf("resolve instance %s address: %w", in.GetInstanceId(), err)
		}
		if !ok {
			continue
		}
		file.Instances = append(file.Instances, Client{
			IP: ip, InstanceID: in.GetInstanceId(), TenantID: in.GetTenantId(), ProjectID: in.GetProjectId(), Policy: in.GetPolicy(),
		})
	}
	if _, err := NewTable(file); err != nil {
		return PolicyFile{}, fmt.Errorf("invalid egress policy: %w", err)
	}
	return file, nil
}
