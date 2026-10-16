//go:build integration

package nodeagent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// TestRoutedDockerDirectIPIsCollected 使用独立 Docker 网络与独立 nft 表验证真实内核路径：具有默认路由的实例
// 直连 1.1.1.1:443 时被宿主机规则丢弃，并经 BlockCollector 产生带地址和端口的上报。
func TestRoutedDockerDirectIPIsCollected(t *testing.T) {
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Skipf("Docker is unavailable: %v", err)
	}
	const nftImage = "opengent/node:local"
	if err := exec.Command("docker", "image", "inspect", nftImage).Run(); err != nil {
		t.Skipf("%s is unavailable; build the node image to run the kernel test", nftImage)
	}

	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	if len(suffix) > 12 {
		suffix = suffix[len(suffix)-12:]
	}
	table := "ogtest_" + suffix
	networkName := "og-direct-" + suffix
	containerName := "og-direct-" + suffix
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	runNft := func(ctx context.Context, script string) error {
		cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "--privileged", "--network", "host", "-i", "--entrypoint", "nft", nftImage, "-f", "-") //nolint:gosec // fixed integration-test command
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("run nft: %w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	readNft := func(ctx context.Context) ([]byte, error) {
		//nolint:gosec // generated table name is validated and passed as one argv element
		cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "--privileged", "--network", "host", "--entrypoint", "nft", nftImage,
			"-j", "list", "table", "inet", table)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("read nft: %w: %s", err, strings.TrimSpace(string(out)))
		}
		return out, nil
	}
	t.Cleanup(func() {
		//nolint:gosec // generated names contain only a fixed prefix and base-36 timestamp
		_ = exec.Command("docker", "rm", "-f", containerName).Run()
		//nolint:gosec // generated names contain only a fixed prefix and base-36 timestamp
		_ = exec.Command("docker", "network", "rm", networkName).Run()
		_ = runNft(context.Background(), "delete table inet "+table+"\n")
	})

	var (
		pool      netip.Prefix
		instance  netip.Addr
		proxy     netip.Addr
		createErr error
	)
	for i := 240; i < 255; i++ {
		pool = netip.MustParsePrefix(fmt.Sprintf("10.252.%d.0/28", i))
		instance = netip.MustParseAddr(fmt.Sprintf("10.252.%d.2", i))
		proxy = netip.MustParseAddr(fmt.Sprintf("10.252.%d.14", i))
		gateway := pool.Addr().Next().String()
		//nolint:gosec // generated addresses and network name are passed as separate argv elements
		out, err := exec.CommandContext(ctx, "docker", "network", "create", "--driver", "bridge", "--subnet", pool.String(),
			"--gateway", gateway, "--ip-range", netip.PrefixFrom(pool.Addr(), 29).String(), networkName).CombinedOutput()
		if err == nil {
			// 先取得一个确认无冲突、且尚无容器流量的测试网络，再安装只覆盖该子网的独立 nft 表。
			// 额外的 /32 落在同一测试 /28 内，验证多地址范围 nft 语法，同时不影响测试网络外的宿主流量。
			firewall := &HostFirewall{
				Pool: pool, Pools: []netip.Prefix{netip.PrefixFrom(pool.Addr().Next(), 32)},
				Table: table, Run: runNft, ReadCounters: readNft,
			}
			pair := Pair{Instance: instance, Proxy: proxy, InstanceID: "ins_kernel", TenantID: "tnt_kernel"}
			if err := firewall.Apply(ctx, []Pair{pair}); err != nil {
				t.Fatal(err)
			}
			if err := runDirectIPProbe(ctx, containerName, networkName, instance.String()); err != nil {
				t.Fatal(err)
			}
			assertCollectedDirectIP(ctx, t, firewall)
			// 模拟运行中 nft table 被外部 reload/flush 删除；Ensure 必须用最后一次成功策略重建，
			// 重建后的真实内核路径仍要拦截并产生新的动态目标记录。
			if err := runNft(ctx, "delete table inet "+table+"\n"); err != nil {
				t.Fatal(err)
			}
			if err := firewall.Ensure(ctx); err != nil {
				t.Fatalf("restore deleted nft table: %v", err)
			}
			//nolint:gosec // fixed probe command; generated container name is one argv element
			if _, err := exec.CommandContext(ctx, "docker", "exec", containerName, "sh", "-c",
				"nc -w 2 1.1.1.1 443 </dev/null").CombinedOutput(); err == nil {
				t.Fatal("direct connection unexpectedly succeeded after firewall recovery")
			}
			assertCollectedDirectIP(ctx, t, firewall)
			t.Log("restored deleted nft table and collected a new direct-IP block")
			return
		}
		createErr = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	t.Fatalf("create isolated routed Docker network: %v", createErr)
}

func runDirectIPProbe(ctx context.Context, containerName, networkName, instance string) error {
	//nolint:gosec // generated values are passed as separate argv elements
	out, err := exec.CommandContext(ctx, "docker", "run", "-d", "--name", containerName, "--network", networkName, "--ip", instance,
		"busybox:1.36", "sleep", "60").CombinedOutput()
	if err != nil {
		return fmt.Errorf("start probe container: %w: %s", err, strings.TrimSpace(string(out)))
	}
	//nolint:gosec // fixed probe command; generated container name is one argv element
	_, err = exec.CommandContext(ctx, "docker", "exec", containerName, "sh", "-c", "nc -w 2 1.1.1.1 443 </dev/null").CombinedOutput()
	if err == nil {
		return errors.New("direct 1.1.1.1:443 connection unexpectedly succeeded")
	}
	return nil
}

func assertCollectedDirectIP(ctx context.Context, t *testing.T, firewall *HostFirewall) {
	t.Helper()
	var sent []*tunnelv1.EgressBlock
	collector := &BlockCollector{
		Firewall: firewall,
		Logger:   slog.New(slog.DiscardHandler),
		Send: func(_ context.Context, msg *tunnelv1.AgentMessage) error {
			sent = append(sent, msg.GetEgressBlocks().GetBlocks()...)
			return nil
		},
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(sent) == 0 && time.Now().Before(deadline) {
		lines, err := firewall.blocked(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			collector.add(line)
		}
		collector.flush(ctx)
		if len(sent) == 0 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if len(sent) != 1 {
		t.Fatalf("collected blocks = %v", sent)
	}
	b := sent[0]
	if b.GetInstanceId() != "ins_kernel" || b.GetTenantId() != "tnt_kernel" || b.GetAddr() != "1.1.1.1" ||
		b.GetPort() != 443 || b.GetReason() != "address_not_allowed" || b.GetCount() == 0 {
		t.Fatalf("direct-IP block = %v", b)
	}
	t.Logf("collected direct-IP block: instance=%s tenant=%s addr=%s port=%d reason=%s count=%d",
		b.GetInstanceId(), b.GetTenantId(), b.GetAddr(), b.GetPort(), b.GetReason(), b.GetCount())
}
