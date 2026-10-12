package egress

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"sync/atomic"
	"time"
)

// Client 是代理识别出的实例：按来源地址查得，决定适用的策略并标注拦截记录。
type Client struct {
	IP         netip.Addr `json:"ip"`
	InstanceID string     `json:"instance_id"`
	TenantID   string     `json:"tenant_id"`
	ProjectID  string     `json:"project_id"`
	// Policy 是 Policies 中的键（同一项目的实例共用一份策略）。
	Policy string `json:"policy"`
}

// PolicyFile 是代理读取的策略文件（由 Node Agent 根据控制面下发的规则写入，N3）。
type PolicyFile struct {
	Instances []Client          `json:"instances"`
	Policies  map[string]Policy `json:"policies"`
}

// Table 是某一时刻的"来源地址 → 实例与策略"映射，只读。
type Table struct {
	clients  map[netip.Addr]Client
	policies map[string]Policy
}

// NewTable 校验策略文件并建立映射。
func NewTable(f PolicyFile) (*Table, error) {
	t := &Table{clients: make(map[netip.Addr]Client, len(f.Instances)), policies: f.Policies}
	for name, p := range f.Policies {
		if err := p.Validate(); err != nil {
			return nil, fmt.Errorf("policy %s: %w", name, err)
		}
	}
	for _, c := range f.Instances {
		if !c.IP.IsValid() {
			return nil, fmt.Errorf("instance %s: invalid ip", c.InstanceID)
		}
		if _, ok := f.Policies[c.Policy]; !ok {
			return nil, fmt.Errorf("instance %s: unknown policy %q", c.InstanceID, c.Policy)
		}
		t.clients[c.IP.Unmap()] = c
	}
	return t, nil
}

// Lookup 返回来源地址对应的实例与策略；未知来源一律拒绝。
func (t *Table) Lookup(ip netip.Addr) (Client, Policy, bool) {
	if t == nil {
		return Client{}, Policy{}, false
	}
	c, ok := t.clients[ip.Unmap()]
	if !ok {
		return Client{}, Policy{}, false
	}
	return c, t.policies[c.Policy], true
}

// Tables 持有当前生效的 Table，并在策略文件变化时热加载（需求文档 §8.6.7：60 秒内生效，不重启实例）。
type Tables struct {
	cur atomic.Pointer[Table]
}

// Current 返回当前的 Table（尚未加载时为空表，拒绝一切）。
func (ts *Tables) Current() *Table {
	if t := ts.cur.Load(); t != nil {
		return t
	}
	return &Table{}
}

// Set 替换当前的 Table。
func (ts *Tables) Set(t *Table) { ts.cur.Store(t) }

// LoadFile 读取并校验策略文件。
func LoadFile(path string) (*Table, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // 路径来自本进程配置
	if err != nil {
		return nil, fmt.Errorf("read policy file: %w", err)
	}
	var f PolicyFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("parse policy file: %w", err)
	}
	return NewTable(f)
}

// Watch 每隔 interval 检查策略文件，修改时间或大小变化时重新加载；加载失败时保留原有规则并记录。
func (ts *Tables) Watch(ctx context.Context, path string, interval time.Duration, logger *slog.Logger) {
	var lastMod time.Time
	var lastSize int64 = -1
	check := func() {
		info, err := os.Stat(path)
		if err != nil {
			logger.WarnContext(ctx, "stat egress policy file", "error", err)
			return
		}
		if info.ModTime().Equal(lastMod) && info.Size() == lastSize {
			return
		}
		t, err := LoadFile(path)
		if err != nil {
			logger.ErrorContext(ctx, "load egress policy file; keeping the previous rules", "error", err)
			return
		}
		lastMod, lastSize = info.ModTime(), info.Size()
		ts.Set(t)
		logger.InfoContext(ctx, "egress policy loaded", "instances", len(t.clients), "policies", len(t.policies))
	}
	check()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check()
		}
	}
}

// LocalAddrFor 返回与 client 同一网段的本机 IPv4 地址（代理接入多个租户网络时用于 DNS 应答）；找不到时返回无效地址。
// addrs 为本机接口地址（net.InterfaceAddrs 的结果）。
func LocalAddrFor(client netip.Addr, addrs []netip.Prefix) netip.Addr {
	client = client.Unmap()
	for _, p := range addrs {
		if p.Addr().Is4() && p.Contains(client) {
			return p.Addr()
		}
	}
	return netip.Addr{}
}
