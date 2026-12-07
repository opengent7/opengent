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

// 维护宿主机 inet opengent 表：路由实例仅可与同网出站代理互通，禁主动访问宿主机，宿主机发起连接不受限。
type HostFirewall struct {
	Pool netip.Prefix
	// 启动时发现的既有子网；改 --subnet-pool 后旧子网仍默认拒绝直至网络删除。
	Pools        []netip.Prefix
	Table        string
	Run          func(ctx context.Context, script string) error
	ReadCounters func(ctx context.Context) ([]byte, error)
	Check        func(ctx context.Context) error

	mu         sync.Mutex
	last       string
	lastOwners string
	counters   map[string]Pair
	lastCounts map[string]uint64
	pending    []blockLine
}

type Pair struct {
	Instance, Proxy      netip.Addr
	InstanceID, TenantID string
}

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

// 核验内核规则并在丢失时原子重放；实例启动路径必须在 Provider.Ensure 前调用。
func (f *HostFirewall) Ensure(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.last == "" {
		return errors.New("host firewall has not been initialized")
	}
	return f.ensureHealthyLocked(ctx)
}

// 切回 host-firewall=off 时清理残留表，否则其默认拒绝会阻断 internal 网络中实例与出站代理通信。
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

// 优先级 filter - 10 高于 Docker，防止放行规则覆盖丢弃；启 br_netfilter 时同桥流量也经 forward。
// forward 仅放行实例与代理互通，input 仅接受地址池对宿主机已建连接的回包。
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
	// 同起始地址大前缀在前，一次线性扫描合并重叠 CIDR，不依赖不同 nft 版本对匿名集合的合并行为。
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
	// 先声明空表再删除，确保表不存在时原子替换事务不报错。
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
