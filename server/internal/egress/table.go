package egress

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

type Client struct {
	IP         netip.Addr `json:"ip"`
	InstanceID string     `json:"instance_id"`
	TenantID   string     `json:"tenant_id"`
	ProjectID  string     `json:"project_id"`
	Policy     string     `json:"policy"`
}

type PolicyFile struct {
	Instances []Client          `json:"instances"`
	Policies  map[string]Policy `json:"policies"`
}

type Table struct {
	clients  map[netip.Addr]Client
	policies map[string]Policy
	matchers map[string]*Matcher
}

func NewTable(f PolicyFile) (*Table, error) {
	t := &Table{
		clients:  make(map[netip.Addr]Client, len(f.Instances)),
		policies: f.Policies,
		matchers: make(map[string]*Matcher, len(f.Policies)),
	}
	for name, p := range f.Policies {
		if err := p.Validate(); err != nil {
			return nil, fmt.Errorf("policy %s: %w", name, err)
		}
		t.matchers[name] = p.Compile()
	}
	var ambiguous []netip.Addr
	for _, c := range f.Instances {
		if !c.IP.IsValid() {
			return nil, fmt.Errorf("instance %s: invalid ip", c.InstanceID)
		}
		if _, ok := f.Policies[c.Policy]; !ok {
			return nil, fmt.Errorf("instance %s: unknown policy %q", c.InstanceID, c.Policy)
		}
		ip := c.IP.Unmap()
		if existing, ok := t.clients[ip]; ok && existing != c {
			ambiguous = append(ambiguous, ip)
		}
		t.clients[ip] = c
	}
	for _, ip := range ambiguous {
		delete(t.clients, ip)
	}
	return t, nil
}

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

func (t *Table) lookupMatcher(ip netip.Addr) (Client, *Matcher, bool) {
	if t == nil {
		return Client{}, nil, false
	}
	c, ok := t.clients[ip.Unmap()]
	if !ok {
		return Client{}, nil, false
	}
	return c, t.matchers[c.Policy], true
}

type Tables struct {
	cur   atomic.Pointer[Table]
	mu    sync.RWMutex
	flows map[netip.Addr]*flowPolicy
}

func (ts *Tables) Current() *Table {
	if t := ts.cur.Load(); t != nil {
		return t
	}
	return &Table{}
}

func (ts *Tables) Set(t *Table) {
	ts.mu.Lock()
	var revoked []revokedFlow
	for ip, policy := range ts.flows {
		c, matcher, ok := t.lookupMatcher(ip)
		if !ok || !policy.matches(c) {
			revoked = append(revoked, policy.replaceCollect(nil, time.Time{})...)
			delete(ts.flows, ip)
			continue
		}
		revoked = append(revoked, policy.replaceCollect(matcher, time.Time{})...)
	}
	ts.cur.Store(t)
	ts.mu.Unlock()
	closeRevokedFlows(revoked)
}

func (ts *Tables) flowPolicy(c Client) *flowPolicy {
	ip := c.IP.Unmap()
	ts.mu.RLock()
	p := ts.flows[ip]
	ts.mu.RUnlock()
	if p != nil {
		if !p.matches(c) {
			return nil
		}
		return p
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	current, matcher, ok := ts.Current().lookupMatcher(ip)
	if !ok {
		return nil
	}
	p = ts.flows[ip]
	if p == nil {
		if ts.flows == nil {
			ts.flows = make(map[netip.Addr]*flowPolicy)
		}
		p = newFlowPolicy(current, matcher, time.Time{})
		ts.flows[ip] = p
	}
	if !p.matches(c) {
		return nil
	}
	return p
}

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

func (ts *Tables) Watch(ctx context.Context, path string, interval time.Duration, logger *slog.Logger) {
	var previous os.FileInfo
	check := func() {
		info, err := os.Stat(path)
		if err != nil {
			logger.WarnContext(ctx, "stat egress policy file", "error", err)
			return
		}
		if previous != nil && os.SameFile(previous, info) && info.ModTime().Equal(previous.ModTime()) && info.Size() == previous.Size() {
			return
		}
		t, err := LoadFile(path)
		if err != nil {
			logger.ErrorContext(ctx, "load egress policy file; keeping the previous rules", "error", err)
			return
		}
		previous = info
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

func LocalAddrFor(client netip.Addr, addrs []netip.Prefix) netip.Addr {
	client = client.Unmap()
	for _, p := range addrs {
		if p.Addr().Is4() && p.Contains(client) {
			return p.Addr()
		}
	}
	return netip.Addr{}
}
