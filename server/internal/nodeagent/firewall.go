package nodeagent

import (
	"bytes"
	"context"
	"fmt"
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// HostFirewall 在宿主机上维护 nftables 表 inet opengent，作为出站隔离的补充防线（需求文档 §8.6.7；M1b N2）：
// 即使 Docker 的内部网络规则失效，实例也只能与本网络中的出站代理通信；实例不能主动连接宿主机上的任何端口
// （否则可经网关地址访问 SSH、数据库等宿主机服务）。宿主机发起的连接（Node Agent 访问实例）不受影响。
type HostFirewall struct {
	// Pool 是实例网络的地址池（Node Agent 的 --subnet-pool）。
	Pool netip.Prefix
	// Run 执行 nft 脚本；为空时运行 `nft -f -`。
	Run func(ctx context.Context, script string) error

	mu   sync.Mutex
	last string
}

// Pair 是允许互通的实例地址与其出站代理地址。
type Pair struct {
	Instance, Proxy netip.Addr
}

// Apply 原子地替换规则（同一个 nft 事务中删除并重建表）；内容未变化时不重复执行。
func (f *HostFirewall) Apply(ctx context.Context, pairs []Pair) error {
	script := RenderNftables(f.Pool, pairs)
	f.mu.Lock()
	defer f.mu.Unlock()
	if script == f.last {
		return nil
	}
	run := f.Run
	if run == nil {
		run = runNft
	}
	if err := run(ctx, script); err != nil {
		return err
	}
	f.last = script
	return nil
}

// RenderNftables 生成 inet opengent 表。forward 链只放行实例与其代理之间的流量（启用 br_netfilter 时同一网桥内的
// 流量也经过 forward），其余进出地址池的转发流量一律丢弃；input 链只接受地址池对宿主机已建立连接的回包。
// 链的优先级高于 Docker 的规则（filter - 10），丢弃不会被 Docker 的放行规则覆盖。
func RenderNftables(pool netip.Prefix, pairs []Pair) string {
	pool = pool.Masked()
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
	b.WriteString("table inet opengent\ndelete table inet opengent\ntable inet opengent {\n")
	b.WriteString("\tset instance_proxy {\n\t\ttype ipv4_addr . ipv4_addr\n")
	if len(elems) > 0 {
		fmt.Fprintf(&b, "\t\telements = { %s }\n", strings.Join(elems, ", "))
	}
	b.WriteString("\t}\n")
	fmt.Fprintf(&b, `	chain forward {
		type filter hook forward priority filter - 10; policy accept;
		ip saddr . ip daddr @instance_proxy accept
		ip daddr . ip saddr @instance_proxy accept
		ip saddr %[1]s counter drop
		ip daddr %[1]s counter drop
	}
	chain input {
		type filter hook input priority filter - 10; policy accept;
		ip saddr %[1]s ct state established,related accept
		ip saddr %[1]s counter drop
	}
}
`, pool)
	return b.String()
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
