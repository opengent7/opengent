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

type AddrResolver interface {
	InstanceAddr(ctx context.Context, instanceID, tenantID string) (netip.Addr, error)
}

type BatchAddrResolver interface {
	InstanceAddrs(ctx context.Context, targets []docker.InstanceAddrTarget) (map[string]netip.Addr, error)
}

type EgressWriter struct {
	Dir      string
	Addr     AddrResolver
	Firewall *HostFirewall
}

func (w *EgressWriter) policyFile() string { return filepath.Join(w.Dir, "policy.json") }

func (w *EgressWriter) Render(ctx context.Context, p *tunnelv1.EgressPolicy) (int, error) {
	return w.RenderWith(ctx, p, nil)
}

func (w *EgressWriter) RenderWith(ctx context.Context, p *tunnelv1.EgressPolicy, static map[string]netip.Addr) (int, error) {
	var (
		batchAddrs map[string]netip.Addr
		usedBatch  bool
	)
	if batch, ok := w.Addr.(BatchAddrResolver); ok {
		seen := make(map[docker.InstanceAddrTarget]struct{}, len(p.GetInstances()))
		missing := make([]docker.InstanceAddrTarget, 0, len(p.GetInstances()))
		for _, in := range p.GetInstances() {
			id := in.GetInstanceId()
			if id == "" {
				continue
			}
			if _, ok := static[id]; ok {
				continue
			}
			target := docker.InstanceAddrTarget{InstanceID: id, TenantID: in.GetTenantId()}
			if _, dup := seen[target]; dup {
				continue
			}
			seen[target] = struct{}{}
			missing = append(missing, target)
		}
		if len(missing) > 0 {
			var err error
			batchAddrs, err = batch.InstanceAddrs(ctx, missing)
			if err != nil {
				return 0, err
			}
		}
		usedBatch = true
	}
	file, err := egress.BuildPolicyFile(p, func(in *tunnelv1.EgressInstance) (netip.Addr, bool, error) {
		if addr, ok := static[in.GetInstanceId()]; ok {
			return addr, true, nil
		}
		if usedBatch {
			addr, ok := batchAddrs[in.GetInstanceId()]
			return addr, ok, nil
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
