package nodeagent

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// HostFirewall 在宿主机上维护 nftables 表 inet opengent，是路由实例网络的主隔离边界（需求文档 §8.6.7；M1b N2）：
// 路由实例网络只允许实例与本网络中的出站代理通信；实例不能主动连接宿主机上的任何端口
// （否则可经网关地址访问 SSH、数据库等宿主机服务）。宿主机发起的连接（Node Agent 访问实例）不受影响。
type HostFirewall struct {
	// Pool 是实例网络的地址池（Node Agent 的 --subnet-pool）。
	Pool netip.Prefix
	// Pools 是启动时发现的既有路由实例子网。修改 --subnet-pool 后，旧子网会继续保持默认拒绝，
	// 直到相应 Docker 网络被删除。
	Pools []netip.Prefix
	// Table 是 nftables 表名；为空时使用 opengent。它主要用于独立内核集成测试。
	Table string
	// Run 执行 nft 脚本；为空时运行 `nft -f -`。
	Run func(ctx context.Context, script string) error
	// ReadCounters 读取 nft JSON 表；为空时运行 `nft -j list table inet opengent`。
	ReadCounters func(ctx context.Context) ([]byte, error)
	// Check 覆盖规则健康检查；只用于不运行真实 nft 的单元测试。
	Check func(ctx context.Context) error

	mu         sync.Mutex
	last       string
	lastOwners string
	counters   map[string]Pair
	lastCounts map[string]uint64
	pending    []blockLine
}

// Pair 是允许互通的实例地址与其出站代理地址；实例与租户 ID 用于把拦截计数归入 egress_blocks。
type Pair struct {
	Instance, Proxy      netip.Addr
	InstanceID, TenantID string
}

// Apply 原子地替换规则（同一个 nft 事务中删除并重建表）；内容未变化时不重复执行。
func (f *HostFirewall) Apply(ctx context.Context, pairs []Pair) error {
	table, err := f.tableName()
	if err != nil {
		return err
	}
	pools, err := firewallPools(f.Pool, f.Pools)
	if err != nil {
		return err
	}
	script := renderNftablesPools(pools, pairs, table)
	owners := pairOwners(pairs)
	f.mu.Lock()
	defer f.mu.Unlock()
	if script == f.last && owners == f.lastOwners {
		return f.ensureHealthyLocked(ctx)
	}
	if f.last != "" {
		if err := f.healthLocked(ctx); err == nil {
			lines, err := f.blockedLocked(ctx)
			if err == nil {
				f.pending = append(f.pending, lines...)
			}
		}
	}
	run := f.Run
	if run == nil {
		run = runNft
	}
	if err := run(ctx, script); err != nil {
		return err
	}
	f.last = script
	f.lastOwners = owners
	f.counters = counterPairs(pairs)
	f.lastCounts = map[string]uint64{}
	return nil
}

// Ensure 验证当前规则仍在内核中，并在表或关键规则丢失时原子重放最近一次成功应用的规则。
// 实例启动路径必须在调用 Provider.Ensure 前调用它。
func (f *HostFirewall) Ensure(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.last == "" {
		return errors.New("host firewall has not been initialized")
	}
	return f.ensureHealthyLocked(ctx)
}

// Remove 删除 nftables 表（不存在时什么也不做）。host-firewall=off 且没有路由实例网络时，Node Agent 用它清理
// 之前 nftables 模式或应急保护留下的表：表中对整个地址池的默认拒绝会挡住 internal 网络中实例与出站代理的通信。
func (f *HostFirewall) Remove(ctx context.Context) error {
	table, err := f.tableName()
	if err != nil {
		return err
	}
	run := f.Run
	if run == nil {
		run = runNft
	}
	// 先声明再删除：表不存在时 add 创建空表，delete 随即删除，整个事务总能成功。
	if err := run(ctx, fmt.Sprintf("add table inet %s\ndelete table inet %s\n", table, table)); err != nil {
		return err
	}
	f.mu.Lock()
	f.last, f.lastOwners, f.counters, f.lastCounts = "", "", nil, nil
	f.mu.Unlock()
	return nil
}

func pairOwners(pairs []Pair) string {
	owners := make([]string, 0, len(pairs))
	for _, p := range pairs {
		if p.Instance.Is4() && p.Proxy.Is4() {
			owners = append(owners, p.Instance.String()+"\x00"+p.Proxy.String()+"\x00"+p.InstanceID+"\x00"+p.TenantID)
		}
	}
	slices.Sort(owners)
	return strings.Join(owners, "\x01")
}

func (f *HostFirewall) tableName() (string, error) {
	if f.Table == "" {
		return "opengent", nil
	}
	for _, r := range f.Table {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' {
			return "", fmt.Errorf("invalid nftables table name %q", f.Table)
		}
	}
	if len(f.Table) > 64 {
		return "", fmt.Errorf("invalid nftables table name %q", f.Table)
	}
	return f.Table, nil
}

func counterName(addr netip.Addr) string {
	a := addr.As4()
	return "blocked_" + hex.EncodeToString(a[:])
}

func counterPairs(pairs []Pair) map[string]Pair {
	out := map[string]Pair{}
	for _, p := range pairs {
		if p.Instance.Is4() && p.Proxy.Is4() && p.InstanceID != "" {
			out[counterName(p.Instance)] = p
		}
	}
	return out
}

// RenderNftables 生成 inet opengent 表。forward 链只放行实例与其代理之间的流量（启用 br_netfilter 时同一网桥内的
// 流量也经过 forward），其余进出地址池的转发流量一律丢弃；input 链只接受地址池对宿主机已建立连接的回包。
// 链的优先级高于 Docker 的规则（filter - 10），丢弃不会被 Docker 的放行规则覆盖。
func RenderNftables(pool netip.Prefix, pairs []Pair) string {
	return renderNftables(pool, pairs, "opengent")
}

func renderNftables(pool netip.Prefix, pairs []Pair, table string) string {
	return renderNftablesPools([]netip.Prefix{pool.Masked()}, pairs, table)
}

func firewallPools(primary netip.Prefix, existing []netip.Prefix) ([]netip.Prefix, error) {
	pools := make([]netip.Prefix, 0, len(existing)+1)
	if primary.IsValid() {
		pools = append(pools, primary)
	}
	pools = append(pools, existing...)
	for i, pool := range pools {
		if !pool.IsValid() || !pool.Addr().Is4() {
			return nil, fmt.Errorf("invalid IPv4 firewall pool %q", pool)
		}
		pools[i] = pool.Masked()
	}
	if len(pools) == 0 {
		return nil, errors.New("at least one IPv4 firewall pool is required")
	}
	// 同一起始地址时较大的前缀排在前面。CIDR 前缀之间只有包含或不相交两种关系，按此排序后被包含的前缀
	// 一定紧跟在包含它的前缀（或同样被它包含的前缀）之后，只需与上一个保留的前缀比较。nft 也会自行合并
	// 匿名集合中的重叠区间，这里先合并，让渲染出的规则与内核中实际生效的规则一致，不依赖 nft 版本行为。
	slices.SortFunc(pools, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	collapsed := pools[:1]
	for _, pool := range pools[1:] {
		if last := collapsed[len(collapsed)-1]; last.Bits() <= pool.Bits() && last.Contains(pool.Addr()) {
			continue
		}
		collapsed = append(collapsed, pool)
	}
	return collapsed, nil
}

func renderNftablesPools(pools []netip.Prefix, pairs []Pair, table string) string {
	elems := make([]string, 0, len(pairs))
	for _, p := range pairs {
		if p.Instance.Is4() && p.Proxy.Is4() {
			elems = append(elems, p.Instance.String()+" . "+p.Proxy.String())
		}
	}
	slices.Sort(elems)
	elems = slices.Compact(elems)
	var b strings.Builder
	// 先声明再删除：表不存在时 delete 也不会失败，整个脚本在一个事务中生效。
	fmt.Fprintf(&b, "table inet %[1]s\ndelete table inet %[1]s\ntable inet %[1]s {\n", table)
	b.WriteString("\tset instance_proxy {\n\t\ttype ipv4_addr . ipv4_addr\n")
	if len(elems) > 0 {
		fmt.Fprintf(&b, "\t\telements = { %s }\n", strings.Join(elems, ", "))
	}
	b.WriteString("\t}\n")
	counters := counterPairs(pairs)
	names := make([]string, 0, len(counters))
	for name := range counters {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fmt.Fprintf(&b, `	set %s {
		type ipv4_addr . inet_service
		flags dynamic,timeout
		timeout 1h
		gc-interval 1m
		size 4096
		counter
	}
`, name)
	}
	b.WriteString(`	chain forward {
		type filter hook forward priority filter - 10; policy accept;
		ip saddr . ip daddr @instance_proxy accept
		ip daddr . ip saddr @instance_proxy accept
`)
	for _, name := range names {
		p := counters[name]
		writeBlockRules(&b, p.Instance, name)
	}
	poolMatch := pools[0].String()
	if len(pools) > 1 {
		parts := make([]string, len(pools))
		for i, pool := range pools {
			parts[i] = pool.String()
		}
		poolMatch = "{ " + strings.Join(parts, ", ") + " }"
	}
	fmt.Fprintf(&b, `		ip saddr %[1]s counter drop
		ip daddr %[1]s counter drop
	}
	chain input {
		type filter hook input priority filter - 10; policy accept;
		ip saddr %[1]s ct state established,related accept
	`, poolMatch)
	for _, name := range names {
		p := counters[name]
		writeBlockRules(&b, p.Instance, name)
	}
	fmt.Fprintf(&b, `
		ip saddr %[1]s counter drop
	}
}
`, poolMatch)
	return b.String()
}

func writeBlockRules(b *strings.Builder, instance netip.Addr, set string) {
	fmt.Fprintf(b, "\t\tmeta l4proto { tcp, udp } ip saddr %s update @%s { ip daddr . th dport timeout 1h counter } drop\n", instance, set)
	fmt.Fprintf(b, "\t\tip saddr %s update @%s { ip daddr . 0 timeout 1h counter } drop\n", instance, set)
}

// blocked 返回自上次读取以来由宿主机防火墙拦截的实例直连次数。
func (f *HostFirewall) blocked(ctx context.Context) ([]blockLine, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.pending
	f.pending = nil
	raw, err := f.readCounters(ctx)
	if err == nil {
		if f.Check != nil {
			err = f.Check(ctx)
		} else {
			err = validateNftHealth(raw, f.counters)
		}
	}
	if err != nil {
		restoreErr := f.restoreLocked(ctx)
		if restoreErr == nil {
			return out, nil
		}
		f.pending = out
		return nil, restoreErr
	}
	lines, err := f.blockedRawLocked(raw)
	if err != nil {
		f.pending = out
		return nil, err
	}
	return append(out, lines...), nil
}

// ensureHealthyLocked 检测 nft reload/flush 导致的规则丢失，并按最后一次成功 Apply 的期望状态恢复。
func (f *HostFirewall) ensureHealthyLocked(ctx context.Context) error {
	if f.last == "" {
		return nil
	}
	if err := f.healthLocked(ctx); err == nil {
		return nil
	}
	return f.restoreLocked(ctx)
}

func (f *HostFirewall) restoreLocked(ctx context.Context) error {
	run := f.Run
	if run == nil {
		run = runNft
	}
	if err := run(ctx, f.last); err != nil {
		return fmt.Errorf("restore nftables rules: %w", err)
	}
	f.lastCounts = map[string]uint64{}
	return nil
}

func (f *HostFirewall) healthLocked(ctx context.Context) error {
	if f.Check != nil {
		return f.Check(ctx)
	}
	raw, err := f.readCounters(ctx)
	if err != nil {
		return err
	}
	return validateNftHealth(raw, f.counters)
}

func validateNftHealth(raw []byte, counters map[string]Pair) error {
	var doc struct {
		Nftables []struct {
			Set *struct {
				Name string `json:"name"`
			} `json:"set"`
			Chain *struct {
				Name string `json:"name"`
			} `json:"chain"`
			Rule *struct {
				Chain string `json:"chain"`
			} `json:"rule"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("decode nftables health: %w", err)
	}
	sets := map[string]bool{}
	chains := map[string]bool{}
	rules := map[string]int{}
	for _, item := range doc.Nftables {
		if item.Set != nil {
			sets[item.Set.Name] = true
		}
		if item.Chain != nil {
			chains[item.Chain.Name] = true
		}
		if item.Rule != nil {
			rules[item.Rule.Chain]++
		}
	}
	if !sets["instance_proxy"] || !chains["forward"] || !chains["input"] ||
		rules["forward"] != 4+2*len(counters) || rules["input"] != 2+2*len(counters) {
		return errors.New("nftables host firewall is missing chains, sets, or rules")
	}
	for name := range counters {
		if !sets[name] {
			return fmt.Errorf("nftables host firewall is missing set %s", name)
		}
	}
	return nil
}

func (f *HostFirewall) blockedLocked(ctx context.Context) ([]blockLine, error) {
	if len(f.counters) == 0 {
		return nil, nil
	}
	raw, err := f.readCounters(ctx)
	if err != nil {
		return nil, err
	}
	return f.blockedRawLocked(raw)
}

func (f *HostFirewall) blockedRawLocked(raw []byte) ([]blockLine, error) {
	if len(f.counters) == 0 {
		return nil, nil
	}
	type nftCounter struct {
		Packets uint64 `json:"packets"`
	}
	type nftElement struct {
		Elem struct {
			Val struct {
				Concat []json.RawMessage `json:"concat"`
			} `json:"val"`
			Counter *nftCounter `json:"counter"`
		} `json:"elem"`
	}
	var doc struct {
		Nftables []struct {
			Set *struct {
				Name string       `json:"name"`
				Elem []nftElement `json:"elem"`
			} `json:"set"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("decode nftables counters: %w", err)
	}
	var out []blockLine
	now := time.Now().UTC()
	seen := make(map[string]bool)
	for _, item := range doc.Nftables {
		if item.Set == nil {
			continue
		}
		p, ok := f.counters[item.Set.Name]
		if !ok {
			continue
		}
		for _, element := range item.Set.Elem {
			if len(element.Elem.Val.Concat) != 2 || element.Elem.Counter == nil {
				continue
			}
			var addr string
			var port uint32
			if json.Unmarshal(element.Elem.Val.Concat[0], &addr) != nil || json.Unmarshal(element.Elem.Val.Concat[1], &port) != nil {
				continue
			}
			if _, err := netip.ParseAddr(addr); err != nil || port > 65535 {
				continue
			}
			key := item.Set.Name + "\x00" + addr + "\x00" + fmt.Sprint(port)
			seen[key] = true
			previous := f.lastCounts[key]
			current := element.Elem.Counter.Packets
			f.lastCounts[key] = current
			var delta uint64
			switch {
			case current > previous:
				delta = current - previous
			case current < previous:
				delta = current // 元素超时后重建，从新一代计数重新开始。
			default:
				continue
			}
			out = append(out, blockLine{
				Time: now, Msg: "egress blocked", Reason: "address_not_allowed", InstanceID: p.InstanceID, TenantID: p.TenantID,
				Addr: addr, Port: port, Count: uint32(min(delta, uint64(^uint32(0)))),
			})
		}
	}
	for key := range f.lastCounts {
		if !seen[key] {
			delete(f.lastCounts, key)
		}
	}
	return out, nil
}

func (f *HostFirewall) readCounters(ctx context.Context) ([]byte, error) {
	if f.ReadCounters != nil {
		return f.ReadCounters(ctx)
	}
	table, err := f.tableName()
	if err != nil {
		return nil, err
	}
	return readNftCounters(ctx, table)
}

func readNftCounters(ctx context.Context, table string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nft", "-j", "list", "table", "inet", table).CombinedOutput() //nolint:gosec // table is validated identifier-only
	if err != nil {
		return nil, fmt.Errorf("read nftables counters: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func runNft(ctx context.Context, script string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nft", "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("apply nftables rules: %w: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}
