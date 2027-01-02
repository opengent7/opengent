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
	"strconv"
	"strings"
	"sync"
	"time"
)

type counterState struct {
	packets uint64
	gen     uint64
}

type HostFirewall struct {
	Pool         netip.Prefix
	Pools        []netip.Prefix
	Table        string
	Run          func(ctx context.Context, script string) error
	ReadCounters func(ctx context.Context) ([]byte, error)
	ReadHealth   func(ctx context.Context) ([]byte, error)
	Check        func(ctx context.Context) error
	readNftTable func(ctx context.Context, table string, terse bool) ([]byte, error)

	mu         sync.Mutex
	last       string
	lastTable  string
	lastPools  []netip.Prefix
	lastPairs  []Pair
	counters   map[string]Pair
	lastCounts map[string]*counterState
	countGen   uint64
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
	valid := canonicalPairs(pairs)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.last != "" && table == f.lastTable && slices.Equal(pools, f.lastPools) && slices.Equal(valid, f.lastPairs) {
		return f.ensureHealthyLocked(ctx)
	}
	if f.last != "" && len(f.counters) > 0 {
		if lines, err := f.collectBeforeApplyLocked(ctx, f.lastTable); err == nil {
			f.pending = append(f.pending, lines...)
		}
	}
	script := renderNftablesPools(pools, valid, table)
	applyScript := script
	if f.lastTable != "" && f.lastTable != table {
		applyScript = fmt.Sprintf("add table inet %[1]s\ndelete table inet %[1]s\n", f.lastTable) + script
	}
	run := f.Run
	if run == nil {
		run = runNft
	}
	if err := run(ctx, applyScript); err != nil {
		return err
	}
	f.last = script
	f.lastTable = table
	f.lastPools = pools
	f.lastPairs = valid
	f.counters = counterPairs(valid)
	f.lastCounts = nil
	f.countGen = 0
	return nil
}

func (f *HostFirewall) collectBeforeApplyLocked(ctx context.Context, table string) ([]blockLine, error) {
	if f.Check != nil {
		if err := f.Check(ctx); err != nil {
			return nil, err
		}
		raw, err := f.readCountersLocked(ctx, table)
		if err != nil {
			return nil, err
		}
		var doc nftTableDump
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		return f.extractBlockedLocked(&doc), nil
	}
	raw, err := f.readCountersLocked(ctx, table)
	if err != nil {
		return nil, err
	}
	var doc nftTableDump
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if err := validateNftTableDump(&doc, f.counters); err != nil {
		return nil, err
	}
	return f.extractBlockedLocked(&doc), nil
}

func (f *HostFirewall) Ensure(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.last == "" {
		return errors.New("host firewall has not been initialized")
	}
	return f.ensureHealthyLocked(ctx)
}

func (f *HostFirewall) Remove(ctx context.Context) error {
	table, err := f.tableName()
	if err != nil {
		return err
	}
	f.mu.Lock()
	prevTable := f.lastTable
	f.mu.Unlock()
	var script strings.Builder
	if prevTable != "" && prevTable != table {
		fmt.Fprintf(&script, "add table inet %[1]s\ndelete table inet %[1]s\n", prevTable)
	}
	fmt.Fprintf(&script, "add table inet %[1]s\ndelete table inet %[1]s\n", table)
	run := f.Run
	if run == nil {
		run = runNft
	}
	if err := run(ctx, script.String()); err != nil {
		return err
	}
	f.mu.Lock()
	f.last, f.lastTable, f.lastPools, f.lastPairs, f.counters, f.lastCounts, f.countGen = "", "", nil, nil, nil, nil, 0
	f.mu.Unlock()
	return nil
}

func canonicalPairs(pairs []Pair) []Pair {
	out := make([]Pair, 0, len(pairs))
	for _, p := range pairs {
		if p.Instance.Is4() && p.Proxy.Is4() {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b Pair) int {
		if c := a.Instance.Compare(b.Instance); c != 0 {
			return c
		}
		if c := a.Proxy.Compare(b.Proxy); c != 0 {
			return c
		}
		if c := strings.Compare(a.InstanceID, b.InstanceID); c != 0 {
			return c
		}
		return strings.Compare(a.TenantID, b.TenantID)
	})
	return out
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
	out := make(map[string]Pair, len(pairs))
	for _, p := range pairs {
		if p.Instance.Is4() && p.Proxy.Is4() && p.InstanceID != "" {
			out[counterName(p.Instance)] = p
		}
	}
	return out
}

func firewallPools(primary netip.Prefix, existing []netip.Prefix) ([]netip.Prefix, error) {
	capHint := len(existing)
	if primary.IsValid() {
		capHint++
	}
	pools := make([]netip.Prefix, 0, capHint)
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

// external: Priority filter - 10 runs before Docker rules; with br_netfilter enabled, same-bridge traffic also traverses forward.
// forward 仅放行实例与代理互通，input 仅接受地址池对宿主机已建连接的回包。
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
	raw, err := f.readCountersLocked(ctx, "")
	var doc nftTableDump
	if err == nil {
		if f.Check != nil {
			err = f.Check(ctx)
			if err == nil && len(f.counters) > 0 {
				if decodeErr := json.Unmarshal(raw, &doc); decodeErr != nil {
					f.pending = out
					return nil, fmt.Errorf("decode nftables counters: %w", decodeErr)
				}
			}
		} else if len(f.counters) == 0 {
			err = validateNftHealth(raw, f.counters)
		} else {
			if decodeErr := json.Unmarshal(raw, &doc); decodeErr != nil {
				if healthErr := validateNftHealth(raw, f.counters); healthErr != nil {
					err = healthErr
				} else {
					f.pending = out
					return nil, fmt.Errorf("decode nftables counters: %w", decodeErr)
				}
			} else {
				err = validateNftTableDump(&doc, f.counters)
			}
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
	lines := f.extractBlockedLocked(&doc)
	if len(out) == 0 {
		return lines, nil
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
	f.lastCounts = nil
	f.countGen = 0
	return nil
}

func (f *HostFirewall) healthLocked(ctx context.Context) error {
	if f.Check != nil {
		return f.Check(ctx)
	}
	raw, err := f.readHealthLocked(ctx)
	if err != nil {
		return err
	}
	return validateNftHealth(raw, f.counters)
}

type nftHealthDump struct {
	Nftables []nftHealthItem `json:"nftables"`
}

type nftHealthItem struct {
	Set   *nftNamed `json:"set"`
	Chain *nftNamed `json:"chain"`
	Rule  *nftRule  `json:"rule"`
}

type nftNamed struct {
	Name string `json:"name"`
}

type nftRule struct {
	Chain string `json:"chain"`
}

type nftTableDump struct {
	Nftables []nftTableItem `json:"nftables"`
}

type nftTableItem struct {
	Set   *nftTableSet `json:"set"`
	Chain *nftNamed    `json:"chain"`
	Rule  *nftRule     `json:"rule"`
}

type nftTableSet struct {
	Name string           `json:"name"`
	Elem []nftSetElemItem `json:"elem"`
}

type nftSetElemItem struct {
	Elem nftElemDetail `json:"elem"`
}

type nftElemDetail struct {
	Val     nftElemVal    `json:"val"`
	Counter nftCounterVal `json:"counter"`
}

type nftElemVal struct {
	Concat nftConcatAddrPort `json:"concat"`
}

type nftConcatAddrPort struct {
	addr  netip.Addr
	port  uint16
	valid bool
}

type nftCounterVal struct {
	packets uint64
	present bool
}

func trimJSONSpace(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t' || b[start] == '\r' || b[start] == '\n') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\r' || b[end-1] == '\n') {
		end--
	}
	return b[start:end]
}

func parseIPv4Bytes(b []byte) (netip.Addr, bool) {
	if len(b) < 7 || len(b) > 15 {
		return netip.Addr{}, false
	}
	var octets [4]byte
	i := 0
	for part := range 4 {
		if part > 0 {
			if i >= len(b) || b[i] != '.' {
				return netip.Addr{}, false
			}
			i++
		}
		if i >= len(b) || b[i] < '0' || b[i] > '9' {
			return netip.Addr{}, false
		}
		start := i
		var val int
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			val = val*10 + int(b[i]-'0')
			if val > 255 {
				return netip.Addr{}, false
			}
			i++
		}
		if i-start > 1 && b[start] == '0' {
			return netip.Addr{}, false
		}
		octets[part] = byte(val)
	}
	if i != len(b) {
		return netip.Addr{}, false
	}
	return netip.AddrFrom4(octets), true
}

func (c *nftConcatAddrPort) UnmarshalJSON(data []byte) error {
	*c = nftConcatAddrPort{}
	b := trimJSONSpace(data)
	if len(b) < 2 || b[0] != '[' || b[len(b)-1] != ']' {
		return nil
	}
	b = trimJSONSpace(b[1 : len(b)-1])
	if len(b) == 0 || b[0] != '"' {
		return nil
	}
	i := 1
	escaped := false
	for i < len(b) {
		ch := b[i]
		if ch == '\\' {
			escaped = true
			i += 2
			continue
		}
		if ch == '"' {
			break
		}
		i++
	}
	if i >= len(b) {
		return nil
	}
	var addr netip.Addr
	if escaped {
		var addrStr string
		if json.Unmarshal(b[:i+1], &addrStr) != nil {
			return nil
		}
		parsed, err := netip.ParseAddr(addrStr)
		if err != nil {
			return nil
		}
		addr = parsed
	} else if parsed4, ok := parseIPv4Bytes(b[1:i]); ok {
		addr = parsed4
	} else {
		parsed, err := netip.ParseAddr(string(b[1:i]))
		if err != nil {
			return nil
		}
		addr = parsed
	}
	b = trimJSONSpace(b[i+1:])
	if len(b) == 0 || b[0] != ',' {
		return nil
	}
	b = trimJSONSpace(b[1:])
	if len(b) == 0 || b[0] < '0' || b[0] > '9' {
		return nil
	}
	var port uint32
	j := 0
	for j < len(b) && b[j] >= '0' && b[j] <= '9' {
		port = port*10 + uint32(b[j]-'0')
		if port > 65535 {
			return nil
		}
		j++
	}
	if j > 1 && b[0] == '0' {
		return nil
	}
	if len(trimJSONSpace(b[j:])) != 0 {
		return nil
	}
	c.addr = addr
	c.port = uint16(port)
	c.valid = true
	return nil
}

func parseUint64Bytes(b []byte) (uint64, bool) {
	if len(b) == 0 || (len(b) > 1 && b[0] == '0') {
		return 0, false
	}
	var val uint64
	for _, ch := range b {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		d := uint64(ch - '0')
		if val > (^uint64(0)-d)/10 {
			return 0, false
		}
		val = val*10 + d
	}
	return val, true
}

func parseCounterPacketsFast(b []byte) (uint64, bool) {
	if len(b) < 2 || b[0] != '{' || b[len(b)-1] != '}' {
		return 0, false
	}
	cur := trimJSONSpace(b[1 : len(b)-1])
	var packets uint64
	for len(cur) > 0 {
		if cur[0] != '"' {
			return 0, false
		}
		endKey := bytes.IndexByte(cur[1:], '"')
		if endKey < 0 {
			return 0, false
		}
		key := cur[1 : 1+endKey]
		if bytes.IndexByte(key, '\\') >= 0 {
			return 0, false
		}
		cur = trimJSONSpace(cur[2+endKey:])
		if len(cur) == 0 || cur[0] != ':' {
			return 0, false
		}
		cur = trimJSONSpace(cur[1:])
		if len(cur) == 0 {
			return 0, false
		}
		if bytes.Equal(key, []byte("packets")) {
			if cur[0] < '0' || cur[0] > '9' {
				return 0, false
			}
			j := 0
			for j < len(cur) && cur[j] >= '0' && cur[j] <= '9' {
				j++
			}
			if j < len(cur) && (cur[j] == '.' || cur[j] == 'e' || cur[j] == 'E') {
				return 0, false
			}
			val, ok := parseUint64Bytes(cur[:j])
			if !ok {
				return 0, false
			}
			packets = val
			cur = trimJSONSpace(cur[j:])
		} else if bytes.EqualFold(key, []byte("packets")) {
			return 0, false
		} else {
			if cur[0] == '{' || cur[0] == '[' || cur[0] == '"' {
				return 0, false
			}
			j := 0
			for j < len(cur) && cur[j] != ',' && cur[j] != ' ' && cur[j] != '\t' && cur[j] != '\r' && cur[j] != '\n' {
				j++
			}
			cur = trimJSONSpace(cur[j:])
		}
		if len(cur) == 0 {
			return packets, true
		}
		if cur[0] != ',' {
			return 0, false
		}
		cur = trimJSONSpace(cur[1:])
		if len(cur) == 0 {
			return 0, false
		}
	}
	return packets, true
}

func (c *nftCounterVal) UnmarshalJSON(data []byte) error {
	*c = nftCounterVal{}
	b := trimJSONSpace(data)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return nil
	}
	if packets, ok := parseCounterPacketsFast(b); ok {
		c.packets = packets
		c.present = true
		return nil
	}
	var raw struct {
		Packets uint64 `json:"packets"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	c.packets = raw.Packets
	c.present = true
	return nil
}

type healthValidator struct {
	counters         map[string]Pair
	seenCounters     map[string]struct{}
	matchedCounters  int
	hasInstanceProxy bool
	hasForwardChain  bool
	hasInputChain    bool
	forwardRules     int
	inputRules       int
}

func newHealthValidator(counters map[string]Pair) healthValidator {
	v := healthValidator{counters: counters}
	if len(counters) > 0 {
		v.seenCounters = make(map[string]struct{}, len(counters))
	}
	return v
}

func (v *healthValidator) addSet(name string) {
	if name == "instance_proxy" {
		v.hasInstanceProxy = true
		return
	}
	if _, ok := v.counters[name]; ok {
		if _, dup := v.seenCounters[name]; !dup {
			v.seenCounters[name] = struct{}{}
			v.matchedCounters++
		}
	}
}

func (v *healthValidator) addChain(name string) {
	switch name {
	case "forward":
		v.hasForwardChain = true
	case "input":
		v.hasInputChain = true
	}
}

func (v *healthValidator) addRule(chain string) {
	switch chain {
	case "forward":
		v.forwardRules++
	case "input":
		v.inputRules++
	}
}

func (v *healthValidator) validate() error {
	if !v.hasInstanceProxy || !v.hasForwardChain || !v.hasInputChain ||
		v.forwardRules != 4+2*len(v.counters) || v.inputRules != 2+2*len(v.counters) {
		return errors.New("nftables host firewall is missing chains, sets, or rules")
	}
	if v.matchedCounters != len(v.counters) {
		for name := range v.counters {
			if _, ok := v.seenCounters[name]; !ok {
				return fmt.Errorf("nftables host firewall is missing set %s", name)
			}
		}
	}
	return nil
}

func validateNftHealth(raw []byte, counters map[string]Pair) error {
	var doc nftHealthDump
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("decode nftables health: %w", err)
	}
	v := newHealthValidator(counters)
	for i := range doc.Nftables {
		item := &doc.Nftables[i]
		if item.Set != nil {
			v.addSet(item.Set.Name)
		}
		if item.Chain != nil {
			v.addChain(item.Chain.Name)
		}
		if item.Rule != nil {
			v.addRule(item.Rule.Chain)
		}
	}
	return v.validate()
}

func validateNftTableDump(doc *nftTableDump, counters map[string]Pair) error {
	v := newHealthValidator(counters)
	for i := range doc.Nftables {
		item := &doc.Nftables[i]
		if item.Set != nil {
			v.addSet(item.Set.Name)
		}
		if item.Chain != nil {
			v.addChain(item.Chain.Name)
		}
		if item.Rule != nil {
			v.addRule(item.Rule.Chain)
		}
	}
	return v.validate()
}

func (f *HostFirewall) extractBlockedLocked(doc *nftTableDump) []blockLine {
	if len(f.counters) == 0 {
		return nil
	}
	if f.lastCounts == nil {
		f.lastCounts = map[string]*counterState{}
	}
	f.countGen++
	gen := f.countGen
	var (
		out    []blockLine
		now    time.Time
		keyBuf = make([]byte, 0, 80)
	)
	for i := range doc.Nftables {
		set := doc.Nftables[i].Set
		if set == nil {
			continue
		}
		p, ok := f.counters[set.Name]
		if !ok {
			continue
		}
		for j := range set.Elem {
			detail := &set.Elem[j].Elem
			if !detail.Val.Concat.valid || !detail.Counter.present {
				continue
			}
			keyBuf = keyBuf[:0]
			keyBuf = append(keyBuf, set.Name...)
			keyBuf = append(keyBuf, 0)
			keyBuf = detail.Val.Concat.addr.AppendTo(keyBuf)
			keyBuf = append(keyBuf, 0)
			keyBuf = strconv.AppendUint(keyBuf, uint64(detail.Val.Concat.port), 10)
			current := detail.Counter.packets
			var previous uint64
			if entry := f.lastCounts[string(keyBuf)]; entry != nil {
				entry.gen = gen
				previous = entry.packets
				entry.packets = current
			} else {
				f.lastCounts[string(keyBuf)] = &counterState{packets: current, gen: gen}
			}
			var delta uint64
			switch {
			case current > previous:
				delta = current - previous
			case current < previous:
				delta = current
			default:
				continue
			}
			if now.IsZero() {
				now = time.Now().UTC()
			}
			out = append(out, blockLine{
				Time: now, Msg: "egress blocked", Reason: "address_not_allowed", InstanceID: p.InstanceID, TenantID: p.TenantID,
				Addr: detail.Val.Concat.addr.String(), Port: uint32(detail.Val.Concat.port), Count: uint32(min(delta, uint64(^uint32(0)))),
			})
		}
	}
	for key, entry := range f.lastCounts {
		if entry.gen != gen {
			delete(f.lastCounts, key)
		}
	}
	return out
}

func (f *HostFirewall) activeTableLocked() (string, error) {
	if f.lastTable != "" {
		return f.lastTable, nil
	}
	return f.tableName()
}

func (f *HostFirewall) readHealthLocked(ctx context.Context) ([]byte, error) {
	if f.ReadHealth != nil {
		return f.ReadHealth(ctx)
	}
	if f.ReadCounters != nil {
		return f.ReadCounters(ctx)
	}
	table, err := f.activeTableLocked()
	if err != nil {
		return nil, err
	}
	if f.readNftTable != nil {
		return f.readNftTable(ctx, table, true)
	}
	return readNftHealth(ctx, table)
}

func (f *HostFirewall) readCountersLocked(ctx context.Context, table string) ([]byte, error) {
	if f.ReadCounters != nil {
		return f.ReadCounters(ctx)
	}
	if table == "" {
		var err error
		table, err = f.activeTableLocked()
		if err != nil {
			return nil, err
		}
	}
	if f.readNftTable != nil {
		return f.readNftTable(ctx, table, false)
	}
	return readNftCounters(ctx, table)
}

func readNftHealth(ctx context.Context, table string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nft", "-t", "-j", "list", "table", "inet", table).CombinedOutput() //nolint:gosec // table is validated identifier-only
	if err != nil {
		return nil, fmt.Errorf("read nftables health: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return out, nil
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
