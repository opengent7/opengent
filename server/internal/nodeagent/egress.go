package nodeagent

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"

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
	return w.RenderWith(ctx, p, nil)
}

// RenderWith 与 Render 相同，static 给出已知地址的客户端（自定义镜像构建容器在启动前就固定了地址，CI3）。
func (w *EgressWriter) RenderWith(ctx context.Context, p *tunnelv1.EgressPolicy, static map[string]netip.Addr) (int, error) {
	file, err := egress.BuildPolicyFile(p, func(in *tunnelv1.EgressInstance) (netip.Addr, bool, error) {
		if addr, ok := static[in.GetInstanceId()]; ok {
			return addr, true, nil
		}
		addr, err := w.Addr.InstanceAddr(ctx, in.GetInstanceId(), in.GetTenantId())
		if errors.Is(err, docker.ErrNotFound) {
			return netip.Addr{}, false, nil
		}
		return addr, err == nil, err
	})
	if err != nil {
		return 0, err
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
