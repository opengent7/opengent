package nodeagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// AddrResolver 返回实例容器在租户网络中的地址（*docker.Provider 满足）。
type AddrResolver interface {
	InstanceAddr(ctx context.Context, instanceID, tenantID string) (netip.Addr, error)
}

// EgressWriter 把控制面下发的出站策略写成出站代理的策略文件（需求文档 §8.6.7；M1b N2）：实例 ID 换成容器地址。
// 代理每 5 秒检查文件变化，规则 60 秒内生效。
type EgressWriter struct {
	Dir  string
	Addr AddrResolver
	// Firewall 非空时随策略文件一起更新宿主机 nftables 规则（实例与其代理地址）。
	Firewall *HostFirewall
}

// policyFile 是策略文件的路径。
func (w *EgressWriter) policyFile() string { return filepath.Join(w.Dir, "policy.json") }

// Render 生成并原子地写入策略文件；还没有容器（或容器没有地址）的实例跳过，容器创建后再次生成时补上。
func (w *EgressWriter) Render(ctx context.Context, p *tunnelv1.EgressPolicy) (int, error) {
	file := egress.PolicyFile{Policies: map[string]egress.Policy{}}
	for key, rules := range p.GetPolicies() {
		pol, err := policyFromProto(rules)
		if err != nil {
			return 0, fmt.Errorf("policy %s: %w", key, err)
		}
		file.Policies[key] = pol
	}
	for _, in := range p.GetInstances() {
		addr, err := w.Addr.InstanceAddr(ctx, in.GetInstanceId(), in.GetTenantId())
		if errors.Is(err, docker.ErrNotFound) {
			continue
		}
		if err != nil {
			return 0, err
		}
		file.Instances = append(file.Instances, egress.Client{
			IP: addr, InstanceID: in.GetInstanceId(), TenantID: in.GetTenantId(), ProjectID: in.GetProjectId(), Policy: in.GetPolicy(),
		})
	}
	// 写入前用代理相同的规则校验，避免写出代理拒绝加载的文件。
	if _, err := egress.NewTable(file); err != nil {
		return 0, fmt.Errorf("invalid egress policy: %w", err)
	}
	raw, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(w.Dir, 0o755); err != nil { //nolint:gosec // 代理以非 root 读取，目录需要可读
		return 0, err
	}
	tmp, err := os.CreateTemp(w.Dir, ".policy-*.json")
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return 0, err
	}
	if err := tmp.Chmod(0o644); err != nil { //nolint:gosec // 策略文件不含密钥，代理以非 root 读取
		_ = tmp.Close()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := os.Rename(tmp.Name(), w.policyFile()); err != nil {
		return 0, err
	}
	if w.Firewall != nil {
		pairs := make([]Pair, 0, len(file.Instances))
		for _, c := range file.Instances {
			pairs = append(pairs, Pair{
				Instance: c.IP, Proxy: docker.ProxyAddr(c.IP), InstanceID: c.InstanceID, TenantID: c.TenantID,
			})
		}
		if err := w.Firewall.Apply(ctx, pairs); err != nil {
			return 0, err
		}
	}
	return len(file.Instances), nil
}

func policyFromProto(r *tunnelv1.EgressRules) (egress.Policy, error) {
	var out egress.Policy
	for _, pr := range r.GetRules() {
		rule := egress.Rule{Domain: pr.GetDomain(), Action: pr.GetAction()}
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
