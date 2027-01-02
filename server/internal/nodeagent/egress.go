package nodeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"syscall"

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

	mu      sync.Mutex
	readBuf []byte
}

const maxPolicyCheckBytes = 32 << 20

func (w *EgressWriter) policyFile() string { return filepath.Join(w.Dir, "policy.json") }

func (w *EgressWriter) Render(ctx context.Context, p *tunnelv1.EgressPolicy) (int, error) {
	return w.RenderWith(ctx, p, nil)
}

func (w *EgressWriter) policyMatchesOnDiskLocked(dir, name string, raw []byte) bool {
	if len(raw) > maxPolicyCheckBytes {
		return false
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	entry, err := root.Lstat(name)
	if err != nil || entry.Mode() != 0o644 || entry.Size() != int64(len(raw)) {
		return false
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !os.SameFile(entry, info) || info.Mode() != 0o644 || info.Size() != int64(len(raw)) {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink != 1 || int(st.Uid) != os.Geteuid() {
		return false
	}
	readSize := len(raw) + 1
	if cap(w.readBuf) < readSize {
		w.readBuf = make([]byte, readSize)
	} else {
		w.readBuf = w.readBuf[:readSize]
	}
	n, err := io.ReadFull(f, w.readBuf)
	if err != io.EOF && err != io.ErrUnexpectedEOF {
		return false
	}
	return n == len(raw) && bytes.Equal(w.readBuf[:n], raw)
}

func writePolicyFile(dir, path string, raw []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // 代理以非 root 读取，目录需要可读
		return err
	}
	tmp, err := os.CreateTemp(dir, ".policy-*.json")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil { //nolint:gosec // 策略文件不含密钥，代理以非 root 读取
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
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
	path := w.policyFile()
	w.mu.Lock()
	if !w.policyMatchesOnDiskLocked(w.Dir, filepath.Base(path), raw) {
		if err := writePolicyFile(w.Dir, path, raw); err != nil {
			w.mu.Unlock()
			return 0, err
		}
	}
	w.mu.Unlock()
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
