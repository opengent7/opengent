//go:build integration

package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

var echoCmd = []string{"sh", "-c", "while true; do nc -l -p 7443 -e cat; done"}

func newProvider(t *testing.T) *Provider {
	t.Helper()
	p, err := New(Options{ReadOnlyRootfs: true, StopGrace: 2 * time.Second, SubnetPool: netip.MustParsePrefix("10.214.0.0/16")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func TestInstanceLifecycle(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t)
	spec := Spec{
		InstanceID: ids.New(ids.Instance), TenantID: ids.New(ids.Tenant), Image: "busybox:1.36",
		CPUMillis: 500, MemoryBytes: 128 << 20, Env: map[string]string{"OPENGENT_INSTANCE_ID": "x"}, Cmd: echoCmd,
	}
	t.Cleanup(func() {
		_ = p.Delete(ctx, spec.InstanceID, false)
		_, _ = p.cli.NetworkRemove(ctx, p.instanceNetwork(spec.InstanceID, spec.TenantID), client.NetworkRemoveOptions{})
	})

	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	insp, err := p.cli.ContainerInspect(ctx, containerName(spec.InstanceID), client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c := insp.Container
	if !c.State.Running || c.Config.Labels[LabelInstance] != spec.InstanceID || c.Config.Labels[LabelTenant] != spec.TenantID {
		t.Fatalf("container: running=%v labels=%v", c.State.Running, c.Config.Labels)
	}
	h := c.HostConfig
	if !h.ReadonlyRootfs || len(h.CapDrop) != 1 || h.CapDrop[0] != "ALL" || h.NanoCPUs != 500_000_000 || h.Memory != 128<<20 ||
		len(h.SecurityOpt) != 1 || h.RestartPolicy.Name != "unless-stopped" || len(h.PortBindings) != 0 {
		t.Fatalf("host config: %+v", h)
	}
	firstID := c.ID

	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	insp, _ = p.cli.ContainerInspect(ctx, containerName(spec.InstanceID), client.ContainerInspectOptions{})
	if insp.Container.ID != firstID {
		t.Fatal("unchanged spec must not recreate the container")
	}

	echo(t, p, spec.InstanceID)

	if err := p.Stop(ctx, spec.InstanceID, 0); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.Status(ctx, spec.InstanceID); st.State != StateStopped {
		t.Fatalf("after stop: %+v", st)
	}
	if _, err := p.Dial(ctx, spec.InstanceID, 7443); err == nil {
		t.Fatal("dialing a stopped instance must fail")
	}
	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.Status(ctx, spec.InstanceID); st.State != StateRunning {
		t.Fatalf("after ensure: %+v", st)
	}

	spec.CPUMillis = 1000
	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	insp, _ = p.cli.ContainerInspect(ctx, containerName(spec.InstanceID), client.ContainerInspectOptions{})
	if insp.Container.ID == firstID || insp.Container.HostConfig.NanoCPUs != 1_000_000_000 {
		t.Fatal("changed spec must recreate the container")
	}

	p2 := newProvider(t)
	list, err := p2.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range list {
		if s.InstanceID == spec.InstanceID {
			found = s.State == StateRunning
		}
	}
	if !found {
		t.Fatalf("reconcile must report the running instance: %+v", list)
	}
	echo(t, p2, spec.InstanceID)

	if err := p.Delete(ctx, spec.InstanceID, true); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.Status(ctx, spec.InstanceID); st.State != StateMissing {
		t.Fatalf("after delete: %+v", st)
	}
	if _, err := p.cli.VolumeInspect(ctx, homeVolume(spec.InstanceID), client.VolumeInspectOptions{}); err != nil {
		t.Fatalf("volume must be kept: %v", err)
	}
	if err := p.Delete(ctx, spec.InstanceID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := p.cli.VolumeInspect(ctx, homeVolume(spec.InstanceID), client.VolumeInspectOptions{}); !errdefs.IsNotFound(err) {
		t.Fatalf("volume must be removed: %v", err)
	}
	if err := p.Delete(ctx, spec.InstanceID, false); err != nil {
		t.Fatal(err)
	}
}

func echo(t *testing.T, p *Provider, instanceID string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, err := p.Dial(ctx, instanceID, 7443)
		cancel()
		if err == nil {
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			_, _ = conn.Write([]byte("ping\n"))
			buf := make([]byte, 5)
			_, err = io.ReadFull(conn, buf)
			_ = conn.Close()
			if err == nil && bytes.Equal(buf, []byte("ping\n")) {
				return
			}
		}
		lastErr = err
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("echo through instance port failed: %v", lastErr)
}

func TestInfo(t *testing.T) {
	c, err := newProvider(t).Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c.CPUMillis <= 0 || c.MemoryBytes <= 0 || len(c.SandboxRuntimes) == 0 {
		t.Fatalf("capacity: %+v", c)
	}
}

func TestManagedBridgeDisablesIPv6(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t)
	name := "og-ipv4-only-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	opts := managedBridgeNetworkOptions(map[string]string{LabelManaged: "true"})
	if _, err := p.cli.NetworkCreate(ctx, name, opts); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = p.cli.NetworkRemove(context.Background(), name, client.NetworkRemoveOptions{}) })
	insp, err := p.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if insp.Network.EnableIPv6 {
		t.Fatal("managed bridge unexpectedly enabled IPv6")
	}
	for _, cfg := range insp.Network.IPAM.Config {
		if cfg.Subnet.IsValid() && cfg.Subnet.Addr().Is6() {
			t.Fatalf("managed bridge has IPv6 subnet %s", cfg.Subnet)
		}
	}
	if err := p.ensureImage(ctx, "busybox:1.36", ""); err != nil {
		t.Fatal(err)
	}
	probeName := name + "-probe"
	created, err := p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: probeName,
		Config: &container.Config{
			Image: "busybox:1.36",
			Cmd: []string{"sh", "-c", `
				test "$(cat /proc/sys/net/ipv6/conf/all/disable_ipv6)" = 1 || exit 10
				if ip -6 route | grep -q '^default'; then exit 11; fi
				if nc -w 1 2606:4700:4700::1111 443 </dev/null; then exit 12; fi
				sleep 30
			`},
		},
		HostConfig: &container.HostConfig{
			NetworkMode: container.NetworkMode(name),
			Sysctls:     routedIPv6Sysctls(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = p.cli.ContainerRemove(context.Background(), created.ID, client.ContainerRemoveOptions{Force: true})
	})
	if _, err := p.cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	probe, err := p.cli.ContainerInspect(ctx, created.ID, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if probe.Container.State == nil || !probe.Container.State.Running {
		t.Fatalf("IPv6 isolation probe state = %+v", probe.Container.State)
	}
	ep := probe.Container.NetworkSettings.Networks[name]
	if ep == nil || ep.GlobalIPv6Address.IsValid() || ep.IPv6Gateway.IsValid() {
		t.Fatalf("probe IPv6 endpoint = %+v", ep)
	}
}

func TestRoutedBridgeWithoutMasqueradePreservesLocalConnectivity(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t)
	if err := p.ensureImage(ctx, "busybox:1.36", ""); err != nil {
		t.Fatal(err)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	name := "og-no-masq-" + suffix
	var subnet netip.Prefix
	for octet := 220; octet < 240; octet++ {
		subnet = netip.MustParsePrefix(fmt.Sprintf("10.252.%d.0/28", octet))
		opts := managedBridgeNetworkOptions(map[string]string{LabelManaged: "true"})
		disableBridgeMasquerade(&opts)
		opts.IPAM = &network.IPAM{Config: []network.IPAMConfig{{Subnet: subnet, Gateway: hostAddr(subnet, 1)}}}
		if _, err := p.cli.NetworkCreate(ctx, name, opts); err == nil {
			break
		} else if octet == 239 {
			t.Fatalf("create no-masquerade test network: %v", err)
		}
	}
	t.Cleanup(func() { _, _ = p.cli.NetworkRemove(context.Background(), name, client.NetworkRemoveOptions{}) })
	insp, err := p.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bridgeMasqueradeDisabled(insp.Network.Options) {
		t.Fatalf("bridge masquerade was not disabled: %v", insp.Network.Options)
	}

	proxyName, instanceName := name+"-proxy", name+"-instance"
	createProbe := func(containerName string, addr netip.Addr, cmd []string) string {
		created, err := p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
			Name:       containerName,
			Config:     &container.Config{Image: "busybox:1.36", Cmd: cmd},
			HostConfig: &container.HostConfig{NetworkMode: container.NetworkMode(name)},
			NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
				name: {IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: addr}},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = p.cli.ContainerRemove(context.Background(), created.ID, client.ContainerRemoveOptions{Force: true})
		})
		if _, err := p.cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	proxyAddr, instanceAddr := hostAddr(subnet, 14), hostAddr(subnet, 2)
	createProbe(proxyName, proxyAddr, []string{"sh", "-c", "while true; do nc -l -p 3128 -e cat; done"})
	createProbe(instanceName, instanceAddr, echoCmd)
	assertContainerCanConnect(t, p, instanceName, proxyAddr, 3128)
	dnsCtx, dnsCancel := context.WithTimeout(ctx, 5*time.Second)
	defer dnsCancel()
	var (
		dnsCode   int
		dnsStdout string
		dnsStderr string
		dnsErr    error
		dnsOK     bool
	)
	for {
		attemptCtx, attemptCancel := context.WithTimeout(dnsCtx, 2*time.Second)
		dnsCode, dnsStdout, dnsStderr, dnsErr = execOutput(attemptCtx, p, instanceName, []string{"nslookup", "-type=a", proxyName + ".", "127.0.0.11"})
		attemptCancel()
		if dnsErr == nil && dnsCode == 0 && busyboxNSLookupHasAddr(dnsStdout, proxyName, proxyAddr) {
			dnsOK = true
			break
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-dnsCtx.Done():
			timer.Stop()
		case <-timer.C:
			continue
		}
		break
	}
	if !dnsOK {
		t.Fatalf("Docker embedded DNS failed to resolve %s. -> %s (exit %d, err: %v, stdout: %q, stderr: %q)", proxyName, proxyAddr, dnsCode, dnsErr, dnsStdout, dnsStderr)
	}
	if code := execExitCode(t, p, instanceName, []string{"sh", "-c", "nc -w 2 1.1.1.1 443 </dev/null"}); code == 0 {
		t.Fatal("direct public connection succeeded without bridge masquerade")
	}
	deadline := time.Now().Add(30 * time.Second)
	var dialErr error
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", netip.AddrPortFrom(instanceAddr, 7443).String(), 2*time.Second)
		if err == nil {
			_ = conn.Close()
			return
		}
		dialErr = err
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("node-to-instance connection failed: %v", dialErr)
}

func TestEgressGatewayPriorityPreservesProxyInternetAccess(t *testing.T) {
	ctx := context.Background()
	cli, err := client.New(client.FromEnv, client.WithAPIVersion(gatewayPriorityAPIVersion))
	if err != nil {
		t.Fatal(err)
	}
	p := &Provider{cli: cli}
	t.Cleanup(func() { _ = p.Close() })
	if err := p.ensureImage(ctx, "busybox:1.36", ""); err != nil {
		t.Fatal(err)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	outName := "og-gw-out-" + suffix
	instanceNames := []string{"og-gw-a-" + suffix, "og-gw-b-" + suffix}
	proxyName := "og-gw-proxy-" + suffix

	if _, err := p.cli.NetworkCreate(ctx, outName, managedBridgeNetworkOptions(nil)); err != nil {
		t.Fatalf("create test egress-out network: %v", err)
	}
	t.Cleanup(func() { _, _ = p.cli.NetworkRemove(context.Background(), outName, client.NetworkRemoveOptions{}) })

	var subnets [2]netip.Prefix
	for octet := 200; octet < 220; octet += 2 {
		first := netip.MustParsePrefix(fmt.Sprintf("10.252.%d.0/28", octet))
		second := netip.MustParsePrefix(fmt.Sprintf("10.252.%d.0/28", octet+1))
		created := make([]string, 0, 2)
		ok := true
		for i, subnet := range []netip.Prefix{first, second} {
			opts := managedBridgeNetworkOptions(nil)
			disableBridgeMasquerade(&opts)
			opts.IPAM = &network.IPAM{Config: []network.IPAMConfig{{Subnet: subnet, Gateway: hostAddr(subnet, 1)}}}
			if _, err := p.cli.NetworkCreate(ctx, instanceNames[i], opts); err != nil {
				ok = false
				break
			}
			created = append(created, instanceNames[i])
		}
		if ok {
			subnets = [2]netip.Prefix{first, second}
			break
		}
		for _, name := range created {
			_, _ = p.cli.NetworkRemove(context.Background(), name, client.NetworkRemoveOptions{})
		}
	}
	if !subnets[0].IsValid() {
		t.Fatal("create two independent no-masquerade instance networks")
	}
	for _, name := range instanceNames {
		name := name
		t.Cleanup(func() { _, _ = p.cli.NetworkRemove(context.Background(), name, client.NetworkRemoveOptions{}) })
	}

	created, err := p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:       proxyName,
		Config:     &container.Config{Image: "busybox:1.36", Cmd: []string{"sleep", "300"}},
		HostConfig: &container.HostConfig{NetworkMode: container.NetworkMode(outName)},
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
			outName: {GwPriority: 1},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = p.cli.ContainerRemove(context.Background(), created.ID, client.ContainerRemoveOptions{Force: true})
	})
	for i, name := range instanceNames {
		if _, err := p.cli.NetworkConnect(ctx, name, client.NetworkConnectOptions{
			Container: created.ID,
			EndpointConfig: &network.EndpointSettings{
				IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: hostAddr(subnets[i], egressHost)},
				GwPriority: 0,
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		t.Fatal(err)
	}

	insp, err := p.cli.ContainerInspect(ctx, created.ID, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out := insp.Container.NetworkSettings.Networks[outName]
	if out == nil || !out.Gateway.IsValid() || out.GwPriority != 1 {
		t.Fatalf("egress-out endpoint = %+v", out)
	}
	for _, name := range instanceNames {
		endpoint := insp.Container.NetworkSettings.Networks[name]
		if endpoint == nil || endpoint.GwPriority != 0 {
			t.Fatalf("instance endpoint %s = %+v", name, endpoint)
		}
	}
	check := fmt.Sprintf(
		"ip route show default | grep -q 'default via %s ' && nslookup example.com >/dev/null && nc -w 5 1.1.1.1 443 </dev/null",
		out.Gateway,
	)
	if code := execExitCode(t, p, created.ID, []string{"sh", "-c", check}); code != 0 {
		t.Fatalf("multi-homed proxy did not retain egress-out default route or public access (exit %d)", code)
	}
}

func execOutput(ctx context.Context, p *Provider, containerName string, cmd []string) (int, string, string, error) {
	exec, err := p.cli.ExecCreate(ctx, containerName, client.ExecCreateOptions{
		Cmd:          cmd,
		AttachStdout: true,
		AttachStderr: true,
	})
	if err != nil {
		return -1, "", "", fmt.Errorf("exec create: %w", err)
	}
	att, err := p.cli.ExecAttach(ctx, exec.ID, client.ExecAttachOptions{})
	if err != nil {
		return -1, "", "", fmt.Errorf("exec attach: %w", err)
	}
	var closeOnce sync.Once
	closeAtt := func() { closeOnce.Do(att.Close) }
	defer closeAtt()
	if d, ok := ctx.Deadline(); ok && att.Conn != nil {
		_ = att.Conn.SetDeadline(d)
	}
	stop := context.AfterFunc(ctx, closeAtt)
	defer stop()

	var stdout, stderr bytes.Buffer
	_, copyErr := stdcopy.StdCopy(&stdout, &stderr, att.Reader)
	outStr := strings.TrimSpace(stdout.String())
	errStr := strings.TrimSpace(stderr.String())
	if copyErr != nil {
		if ctx.Err() != nil {
			return -1, outStr, errStr, fmt.Errorf("exec read: %w", ctx.Err())
		}
		return -1, outStr, errStr, fmt.Errorf("exec read: %w", copyErr)
	}

	for {
		result, err := p.cli.ExecInspect(ctx, exec.ID, client.ExecInspectOptions{})
		if err != nil {
			return -1, outStr, errStr, fmt.Errorf("exec inspect: %w", err)
		}
		if !result.Running {
			return result.ExitCode, outStr, errStr, nil
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return -1, outStr, errStr, fmt.Errorf("wait exec exit: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

func execExitCode(t *testing.T, p *Provider, containerName string, cmd []string) int {
	t.Helper()
	exec, err := p.cli.ExecCreate(context.Background(), containerName, client.ExecCreateOptions{Cmd: cmd})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.cli.ExecStart(context.Background(), exec.ID, client.ExecStartOptions{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		result, err := p.cli.ExecInspect(context.Background(), exec.ID, client.ExecInspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !result.Running {
			return result.ExitCode
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("timed out waiting for exec")
	return -1
}

func TestEgressImageUpgradeReconnectsAllInstanceNetworks(t *testing.T) {
	ctx := context.Background()
	probe, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := probe.cli.ContainerInspect(ctx, egressContainer, client.ContainerInspectOptions{}); err == nil {
		_ = probe.Close()
		t.Skipf("%s already exists; refusing to alter a non-test proxy", egressContainer)
	} else if !errdefs.IsNotFound(err) {
		_ = probe.Close()
		t.Fatal(err)
	}
	if _, err := probe.cli.NetworkInspect(ctx, egressOutNetwork, client.NetworkInspectOptions{}); err == nil {
		_ = probe.Close()
		t.Skipf("%s already exists; refusing to alter a non-test network", egressOutNetwork)
	} else if !errdefs.IsNotFound(err) {
		_ = probe.Close()
		t.Fatal(err)
	}
	_ = probe.Close()

	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	beforeImage := "opengent-test-egress:before-" + suffix
	afterImage := "opengent-test-egress:after-" + suffix
	p, err := New(Options{
		ReadOnlyRootfs: true,
		StopGrace:      2 * time.Second,
		SubnetPool:     netip.MustParsePrefix("10.215.0.0/16"),
		Egress: &EgressOptions{
			Image:     beforeImage,
			PolicyDir: t.TempDir(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	specs := []Spec{
		{InstanceID: ids.New(ids.Instance), TenantID: ids.New(ids.Tenant), Image: "busybox:1.36", Cmd: []string{"sleep", "300"}},
		{InstanceID: ids.New(ids.Instance), TenantID: ids.New(ids.Tenant), Image: "busybox:1.36", Cmd: []string{"sleep", "300"}},
	}
	t.Cleanup(func() {
		for _, spec := range specs {
			_ = p.Delete(context.Background(), spec.InstanceID, false)
		}
		_, _ = p.cli.ContainerRemove(context.Background(), egressContainer, client.ContainerRemoveOptions{Force: true})
		_, _ = p.cli.NetworkRemove(context.Background(), egressOutNetwork, client.NetworkRemoveOptions{})
		_, _ = p.cli.ImageRemove(context.Background(), afterImage, client.ImageRemoveOptions{Force: true})
		_, _ = p.cli.ImageRemove(context.Background(), beforeImage, client.ImageRemoveOptions{Force: true})
		_ = p.Close()
	})
	buildEgressFixtureImage(t, p, beforeImage, afterImage)
	for _, spec := range specs {
		if err := p.Ensure(ctx, spec); err != nil {
			t.Fatal(err)
		}
	}
	before, err := p.cli.ContainerInspect(ctx, egressContainer, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if before.Container.State == nil || !before.Container.State.Running {
		t.Fatalf("initial egress fixture is not running: %+v", before.Container.State)
	}

	p.opts.Egress.Image = afterImage
	if err := p.Ensure(ctx, specs[0]); err != nil {
		t.Fatal(err)
	}
	after, err := p.cli.ContainerInspect(ctx, egressContainer, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if after.Container.ID == before.Container.ID || after.Container.Config.Image != afterImage || after.Container.State == nil || !after.Container.State.Running {
		t.Fatalf("egress proxy was not upgraded: before=%s after=%s image=%s", before.Container.ID, after.Container.ID, after.Container.Config.Image)
	}
	for _, spec := range specs {
		name := p.instanceNetwork(spec.InstanceID, spec.TenantID)
		netInsp, err := p.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		want := hostAddr(netInsp.Network.IPAM.Config[0].Subnet, egressHost)
		ep := after.Container.NetworkSettings.Networks[name]
		if ep == nil || ep.IPAddress.Unmap() != want {
			t.Fatalf("proxy network %s address = %v, want %s", name, ep, want)
		}
		assertContainerCanConnect(t, p, containerName(spec.InstanceID), want, 3128)
	}
}

func buildFixtureImage(t *testing.T, p *Provider, tag, dockerfile string) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	content := []byte(dockerfile)
	if err := tw.WriteHeader(&tar.Header{Name: "Dockerfile", Mode: 0o644, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	resp, err := p.cli.ImageBuild(context.Background(), &buf, client.ImageBuildOptions{Tags: []string{tag}, Remove: true})
	if err != nil {
		t.Fatalf("build %s: %v", tag, err)
	}
	out, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(out, []byte(`"error"`)) {
		t.Fatalf("build %s: %s", tag, out)
	}
}

func buildEgressFixtureImage(t *testing.T, p *Provider, beforeImage, afterImage string) {
	t.Helper()
	buildFixtureImage(t, p, beforeImage, "FROM busybox:1.36\nENTRYPOINT [\"sh\",\"-c\",\"while true; do nc -l -p 3128 -e cat; done\",\"--\"]\n")
	if _, err := p.cli.ImageTag(context.Background(), client.ImageTagOptions{Source: beforeImage, Target: afterImage}); err != nil {
		t.Fatalf("tag upgraded egress fixture: %v", err)
	}
}

func assertContainerCanConnect(t *testing.T, p *Provider, containerName string, addr netip.Addr, port uint16) {
	t.Helper()
	cmd := []string{"sh", "-c", "test \"$(echo ping | nc -w 2 " + addr.String() + " " + strconv.Itoa(int(port)) + ")\" = ping"}
	deadline := time.Now().Add(10 * time.Second)
	var last client.ExecInspectResult
	for time.Now().Before(deadline) {
		exec, err := p.cli.ExecCreate(context.Background(), containerName, client.ExecCreateOptions{Cmd: cmd})
		if err != nil {
			t.Fatalf("create connectivity check in %s: %v", containerName, err)
		}
		if _, err := p.cli.ExecStart(context.Background(), exec.ID, client.ExecStartOptions{}); err != nil {
			t.Fatalf("run connectivity check in %s: %v", containerName, err)
		}
		for time.Now().Before(deadline) {
			last, err = p.cli.ExecInspect(context.Background(), exec.ID, client.ExecInspectOptions{})
			if err != nil {
				t.Fatalf("inspect connectivity check in %s: %v", containerName, err)
			}
			if !last.Running {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !last.Running && last.ExitCode == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s cannot connect to %s:%d: running=%v exit=%d", containerName, addr, port, last.Running, last.ExitCode)
}
