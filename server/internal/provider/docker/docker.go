package docker

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
	"github.com/moby/moby/client/pkg/versions"
	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/provider"
)

const (
	LabelManaged     = "opengent.managed"
	LabelInstance    = "opengent.instance_id"
	LabelTenant      = "opengent.tenant_id"
	LabelSpecHash    = "opengent.spec_hash"
	LabelScope       = "opengent.scope"
	LabelCPUMillis   = "opengent.cpu_millis"
	LabelMemoryBytes = "opengent.memory_bytes"
)

const (
	dockerBatchConcurrency = 16
	externalUsageCacheTTL  = 60 * time.Second

	defaultIdentityValidTTL       = 2 * time.Minute
	defaultIdentityValidTTLJitter = 2 * time.Minute
	maxIdentityValidCacheEntries  = 4096
	identityUptimeSafetyMargin    = 2 * time.Second
)

type cachedContainerUsage struct {
	cpuMillis    int64
	memoryBytes  int64
	fetchedAt    time.Time
	expiresAt    time.Time
	phaseAligned bool
}

const (
	StateRunning = "running"
	StateStopped = "stopped"
	StateMissing = "missing"

	DetailIdentityMissing = "identity_missing"

	envTunnelToken          = "OPENGENT_TUNNEL_TOKEN"          //nolint:gosec // env var name
	envTunnelTokenDelivery  = "OPENGENT_TUNNEL_TOKEN_DELIVERY" //nolint:gosec // env var name
	tunnelTokenDeliveryFile = "file"

	runtimeIdentityDir    = "/var/lib/opengent-runtime/identity"
	runtimeIdentityHelper = "/opt/opengent/runtime/og-identity"

	defaultIdentityWaitTimeout = 5 * time.Second
	defaultIdentityWaitInitial = 50 * time.Millisecond
	defaultIdentityWaitMax     = 500 * time.Millisecond
)

var ErrNotFound = errors.New("instance not found")

var errRoutedIPv6 = errors.New("routed instance network has IPv6 enabled")

const bridgeMasqueradeOption = "com.docker.network.bridge.enable_ip_masquerade"

// external: Docker Engine version that added EndpointSettings.GwPriority; older daemons can pick the instance network as default gateway.
const gatewayPriorityAPIVersion = "1.48"

type Spec struct {
	InstanceID            string
	TenantID              string
	Image                 string
	CPUMillis             int64
	MemoryBytes           int64
	SandboxRuntime        string
	Env                   map[string]string
	Cmd                   []string
	DNS                   []netip.Addr
	RegistryToken         string
	BootstrapToken        string `json:"-"`
	InPlaceIdentityRepair bool   `json:"-"`
	data                  *dataGrant
	AgentPackages         []AgentPackageMount `json:",omitempty"`
	AgentPackagesStrict   bool                `json:"-"`
}

func withEgress(spec Spec, proxy netip.Addr) Spec {
	env := make(map[string]string, len(spec.Env)+1)
	for k, v := range spec.Env {
		env[k] = v
	}
	env["OPENGENT_EGRESS_PROXY"] = "http://" + proxy.String() + ":3128"
	spec.Env = env
	spec.DNS = []netip.Addr{proxy}
	return spec
}

// external: gVisor cannot see Docker embedded DNS (127.0.0.11) forwarding rules, so mount resolv.conf pointing to the egress proxy.
func resolvPath(policyDir, instanceID string) string {
	return filepath.Join(policyDir, "resolv", instanceID+".conf")
}

func needsOwnResolvConf(spec Spec) bool { return spec.SandboxRuntime == "runsc" }

func (p *Provider) writeResolvConf(spec Spec, proxy netip.Addr) error {
	if !needsOwnResolvConf(spec) || p.opts.Egress == nil || p.opts.Egress.PolicyDir == "" {
		return nil
	}
	path := resolvPath(p.opts.Egress.PolicyDir, spec.InstanceID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // 代理与实例需要读取
		return fmt.Errorf("create resolv.conf dir: %w", err)
	}
	content := "nameserver " + proxy.String() + "\noptions ndots:0\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil { //nolint:gosec // 实例内的非 root 用户需要读取
		return fmt.Errorf("write resolv.conf of %s: %w", spec.InstanceID, err)
	}
	return nil
}

func (p *Provider) resolvMounts(spec Spec) []mount.Mount {
	if !needsOwnResolvConf(spec) || p.opts.Egress == nil || p.opts.Egress.PolicyDir == "" || len(spec.DNS) == 0 {
		return nil
	}
	if v := p.opts.Egress.PolicyVolume; v != "" {
		return []mount.Mount{{
			Type: mount.TypeVolume, Source: v, Target: "/etc/resolv.conf", ReadOnly: true,
			VolumeOptions: &mount.VolumeOptions{Subpath: "resolv/" + spec.InstanceID + ".conf", NoCopy: true},
		}}
	}
	return []mount.Mount{{Type: mount.TypeBind, Source: resolvPath(p.opts.Egress.PolicyDir, spec.InstanceID), Target: "/etc/resolv.conf", ReadOnly: true}}
}

type Status struct {
	InstanceID   string
	State        string
	Detail       string
	RuntimeToken string
}

type Options struct {
	PidsLimit          int64
	ReadOnlyRootfs     bool
	StopGrace          time.Duration
	SubnetPool         netip.Prefix
	Egress             *EgressOptions
	Scope              string
	AgentPackageDir    string
	AgentPackageVolume string
}

type EgressOptions struct {
	Image        string
	PolicyDir    string
	PolicyVolume string
	Routed       bool
}

const (
	egressContainer    = "opengent-egress"
	egressOutNetwork   = "opengent-egress-out"
	instanceSubnetBits = 28
	egressHost         = 14
	tenantSubnetBits   = 24
	LabelEgress        = "opengent.egress"
)

var DefaultEgressSubnetPool = netip.MustParsePrefix("10.213.0.0/16")

type Provider struct {
	cli              *client.Client
	opts             Options
	egressMu         sync.Mutex
	egressReconciled bool
	startBarrier     func(context.Context, func() error) error
	// external: Skip net.ipv6.* sysctls when the host kernel disables IPv6 (ipv6.disable=1), otherwise container creation fails.
	kernelWithoutIPv6      bool
	imageUse               imageUse
	imagePulls             singleflight.Group
	imagePolicy            atomic.Pointer[ImageCachePolicy]
	imageFilter            func(refs []string) bool
	identityWaitTimeout    time.Duration
	identityWaitInitial    time.Duration
	identityWaitMax        time.Duration
	extUsageMu             sync.Mutex
	extUsageCache          map[string]cachedContainerUsage
	runUsageMu             sync.Mutex
	runUsageCache          map[string]cachedContainerUsage
	usageCacheTTL          time.Duration
	identityValidMu        sync.Mutex
	identityValidCache     map[string]identityValidEntry
	identityInvalidated    map[string]uint64
	identityEpoch          uint64
	identityFloorGen       uint64
	identityValidTTL       time.Duration
	identityValidTTLJitter time.Duration
	now                    func() time.Time
}

func (p *Provider) clockNow() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

func (p *Provider) usageTTL() time.Duration {
	if p.usageCacheTTL > 0 {
		return p.usageCacheTTL
	}
	return externalUsageCacheTTL
}

func jitteredTTL(base, maxJitter time.Duration, key string) time.Duration {
	if base <= 0 || maxJitter <= 0 {
		return base
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))
	return base + time.Duration(h.Sum64()%uint64(maxJitter)) //nolint:gosec // maxJitter > 0 bounds remainder within int64
}

func usagePhase(ttl time.Duration, cid string) time.Duration {
	if ttl <= 0 {
		return 0
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(cid))
	return time.Duration(h.Sum64() % uint64(ttl)) //nolint:gosec // ttl > 0 bounds remainder within int64
}

func nextUsageExpiry(now time.Time, ttl time.Duration, cid string, prev cachedContainerUsage, hadPrev bool) (time.Time, bool) {
	if !hadPrev {
		return now.Add(ttl - usagePhase(ttl, cid)/2), false
	}
	if prev.phaseAligned {
		return now.Add(ttl), true
	}
	target := prev.fetchedAt.Add(2*ttl - usagePhase(ttl, cid))
	nextTTL := target.Sub(now)
	minTTL := ttl / 4
	if minTTL <= 0 {
		minTTL = ttl
	}
	if nextTTL < minTTL {
		nextTTL = minTTL
	}
	if nextTTL > ttl {
		nextTTL = ttl
	}
	return now.Add(nextTTL), true
}

func New(opts Options) (*Provider, error) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return nil, fmt.Errorf("docker client: %w", err)
	}
	if opts.PidsLimit <= 0 {
		opts.PidsLimit = 4096
	}
	if opts.StopGrace <= 0 {
		opts.StopGrace = 30 * time.Second
	}
	if opts.Egress != nil {
		if opts.Egress.Image == "" || (opts.Egress.PolicyDir == "" && opts.Egress.PolicyVolume == "") {
			return nil, errors.New("egress image and policy directory (or volume) are required")
		}
		if !opts.SubnetPool.IsValid() {
			opts.SubnetPool = DefaultEgressSubnetPool
		}
	}
	return &Provider{cli: cli, opts: opts, kernelWithoutIPv6: kernelWithoutIPv6(ipv6ProcDir), imageUse: imageUse{started: time.Now()}}, nil
}

const ipv6ProcDir = "/proc/sys/net/ipv6"

func kernelWithoutIPv6(procDir string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	_, err := os.Stat(procDir)
	return errors.Is(err, fs.ErrNotExist)
}

func (p *Provider) Close() error { return p.cli.Close() }

func (p *Provider) SetStartBarrier(barrier func(context.Context, func() error) error) {
	p.startBarrier = barrier
}

func containerName(id string) string { return "og-" + id }
func homeVolume(id string) string    { return "og-" + id + "-home" }
func workVolume(id string) string    { return "og-" + id + "-workspace" }

// external: Docker icc=false blocks traffic between the instance and its egress proxy on the same per-instance bridge.
func (p *Provider) instanceNetwork(instanceID, tenantID string) string {
	if p.opts.Egress != nil {
		return "og-" + instanceID + "-net"
	}
	return "og-" + tenantID
}

func managedBridgeNetworkOptions(labels map[string]string) client.NetworkCreateOptions {
	enableIPv4, enableIPv6 := true, false
	return client.NetworkCreateOptions{
		Driver: "bridge", Labels: labels, EnableIPv4: &enableIPv4, EnableIPv6: &enableIPv6,
	}
}

func disableBridgeMasquerade(opts *client.NetworkCreateOptions) {
	if opts.Options == nil {
		opts.Options = map[string]string{}
	}
	opts.Options[bridgeMasqueradeOption] = "false"
}

func bridgeMasqueradeDisabled(options map[string]string) bool {
	return strings.EqualFold(strings.TrimSpace(options[bridgeMasqueradeOption]), "false")
}

func routedIPv6Sysctls() map[string]string {
	return map[string]string{
		"net.ipv6.conf.all.disable_ipv6":     "1",
		"net.ipv6.conf.default.disable_ipv6": "1",
	}
}

func (p *Provider) Ensure(ctx context.Context, spec Spec) error {
	_, err := p.EnsureWithID(ctx, spec)
	return err
}

func extractBootstrapToken(spec Spec) string {
	if t := strings.TrimSpace(spec.BootstrapToken); t != "" {
		return t
	}
	if spec.Env != nil {
		return strings.TrimSpace(spec.Env[envTunnelToken])
	}
	return ""
}

func sanitizeContainerEnv(env map[string]string) map[string]string {
	out := make(map[string]string, len(env)+1)
	for k, v := range env {
		if k == envTunnelToken {
			continue
		}
		out[k] = v
	}
	out[envTunnelTokenDelivery] = tunnelTokenDeliveryFile
	return out
}

func (p *Provider) EnsureWithID(ctx context.Context, spec Spec) (string, error) {
	if spec.InstanceID == "" || spec.TenantID == "" || spec.Image == "" {
		return "", errors.New("instance id, tenant id and image are required")
	}
	token := extractBootstrapToken(spec)
	if spec.InPlaceIdentityRepair && token == "" {
		return "", errors.New("bootstrap token is required for in-place identity repair")
	}
	p.invalidateIdentity("", spec.InstanceID)
	var ensuredID string
	defer func() {
		p.invalidateIdentity(ensuredID, spec.InstanceID)
	}()
	spec.BootstrapToken = ""
	spec.Env = sanitizeContainerEnv(spec.Env)
	name := containerName(spec.InstanceID)
	existing, err := p.inspectManaged(ctx, spec)
	if err != nil {
		return "", err
	}
	if existing != nil {
		ensuredID = existing.ID
	}
	if spec.InPlaceIdentityRepair && existing == nil {
		return "", ErrNotFound
	}
	if err := p.ensureDataVolumes(ctx, spec, existing); err != nil {
		return "", err
	}
	if spec.InPlaceIdentityRepair {
		return p.finishEnsure(ctx, spec, existing.ID, token)
	}
	egressIP, err := p.ensureNetwork(ctx, spec.InstanceID, spec.TenantID)
	if err != nil {
		return "", err
	}
	if err := p.ensureImage(ctx, spec.Image, spec.RegistryToken); err != nil {
		return "", err
	}
	if egressIP.IsValid() {
		spec = withEgress(spec, egressIP)
		if err := p.writeResolvConf(spec, egressIP); err != nil {
			return "", err
		}
	}
	hash := specHash(spec)
	if existing != nil {
		current, err := p.inspectManaged(ctx, spec)
		if err != nil {
			return "", err
		}
		if current != nil && current.ID != existing.ID {
			return "", dataError("container changed during ensure")
		}
		existing = current
	}
	if existing != nil && existing.Config.Labels[LabelSpecHash] != hash {
		p.invalidateIdentity(existing.ID, spec.InstanceID)
		if _, err := p.cli.ContainerRemove(ctx, existing.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
			return "", fmt.Errorf("remove outdated %s: %w", name, err)
		}
		existing = nil
	}
	var id string
	if existing == nil {
		id, err = p.create(ctx, spec, hash)
		if err != nil {
			return "", err
		}
	} else {
		id = existing.ID
		if existing.State != nil && existing.State.Running {
			ensuredID = id
			return p.finishEnsure(ctx, spec, id, token)
		}
	}
	if id == "" {
		return "", errors.New("empty container ID returned by Docker")
	}
	ensuredID = id
	if err := p.verifyData(ctx, spec, id); err != nil {
		return "", err
	}
	if err := p.startContainer(ctx, id); err != nil {
		return "", fmt.Errorf("start %s: %w", name, err)
	}
	return p.finishEnsure(ctx, spec, id, token)
}

func (p *Provider) inspectManaged(ctx context.Context, spec Spec) (*container.InspectResponse, error) {
	res, err := p.cli.ContainerInspect(ctx, containerName(spec.InstanceID), client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect managed container: %w", err)
	}
	c := res.Container
	if c.ID == "" || c.Config == nil || !p.managed(c.Config.Labels, spec) || (spec.data == nil && hasDataLabels(c.Config.Labels)) {
		return nil, dataError("container ownership mismatch")
	}
	return &c, nil
}

func (p *Provider) finishEnsure(ctx context.Context, spec Spec, id, token string) (string, error) {
	if token != "" {
		if err := p.deliverBootstrapTokenIfNeeded(ctx, spec, id, token); err != nil {
			return "", err
		}
	}
	if err := p.verifyData(ctx, spec, id); err != nil {
		return "", err
	}
	return id, nil
}

func (p *Provider) create(ctx context.Context, spec Spec, hash string) (string, error) {
	sanitizedEnv := sanitizeContainerEnv(spec.Env)
	env := make([]string, 0, len(sanitizedEnv))
	for k, v := range sanitizedEnv {
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	labels := p.scoped(map[string]string{
		LabelManaged:     "true",
		LabelInstance:    spec.InstanceID,
		LabelTenant:      spec.TenantID,
		LabelSpecHash:    hash,
		LabelCPUMillis:   strconv.FormatInt(spec.CPUMillis, 10),
		LabelMemoryBytes: strconv.FormatInt(spec.MemoryBytes, 10),
	})
	if spec.data != nil {
		spec.data.label(labels)
	}
	if l := agentPackagesLabel(spec); l != "" {
		labels[LabelAgentPackages] = l
	}
	pids := p.opts.PidsLimit
	restartPolicy := container.RestartPolicy{Name: container.RestartPolicyUnlessStopped}
	var sysctls map[string]string
	if p.opts.Egress != nil && p.opts.Egress.Routed {
		restartPolicy = container.RestartPolicy{Name: container.RestartPolicyDisabled}
		if !p.kernelWithoutIPv6 {
			sysctls = routedIPv6Sysctls()
		}
	}
	home, workspace := homeVolume(spec.InstanceID), workVolume(spec.InstanceID)
	host := &container.HostConfig{
		RestartPolicy:  restartPolicy,
		CapDrop:        []string{"ALL"},
		CapAdd:         []string{"SETUID", "SETGID"},
		SecurityOpt:    []string{"no-new-privileges"},
		Sysctls:        sysctls,
		ReadonlyRootfs: p.opts.ReadOnlyRootfs,
		Tmpfs: map[string]string{ //nolint:gosec // 挂载点路径，不是凭据
			"/tmp": "rw,nosuid,nodev,size=1g", "/run": "rw,nosuid,nodev,size=64m,mode=0755",
			"/var/lib/opengent-runtime":  "rw,nosuid,nodev,noexec,size=16m,uid=10002,gid=10002,mode=0700",
			"/run/opengent/secrets":      "rw,nosuid,nodev,noexec,size=4m,uid=10001,gid=10001,mode=0700",
			"/run/opengent/t3-ephemeral": "rw,nosuid,nodev,noexec,size=16m,uid=10001,gid=10001,mode=0700",
		},
		Mounts: append(append([]mount.Mount{
			{Type: mount.TypeVolume, Source: home, Target: "/home/agent"},
			{Type: mount.TypeVolume, Source: workspace, Target: "/workspace"},
		}, p.resolvMounts(spec)...), p.agentPackageMounts(spec)...),
		Resources: container.Resources{
			NanoCPUs: spec.CPUMillis * 1_000_000, Memory: spec.MemoryBytes, PidsLimit: &pids,
		},
		Runtime:     spec.SandboxRuntime,
		NetworkMode: container.NetworkMode(p.instanceNetwork(spec.InstanceID, spec.TenantID)),
		DNS:         spec.DNS,
	}
	res, err := p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:       containerName(spec.InstanceID),
		Config:     &container.Config{Image: spec.Image, Cmd: spec.Cmd, Env: env, Labels: labels, Hostname: spec.InstanceID},
		HostConfig: host,
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
			p.instanceNetwork(spec.InstanceID, spec.TenantID): {},
		}},
	})
	if err != nil {
		return "", fmt.Errorf("create %s: %w", containerName(spec.InstanceID), err)
	}
	return res.ID, nil
}

func (p *Provider) ensureNetwork(ctx context.Context, instanceID, tenantID string) (netip.Addr, error) {
	name := p.instanceNetwork(instanceID, tenantID)
	if insp, err := p.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{}); err == nil {
		if err := p.requireRoutedGatewayPriority(); err != nil {
			return netip.Addr{}, err
		}
		migrated, err := p.ensureNetworkMode(ctx, instanceID, tenantID, insp.Network.Internal, insp.Network.Labels, insp.Network.Options)
		if err != nil {
			return netip.Addr{}, err
		}
		if !migrated {
			return p.ensureEgressOn(ctx, name, insp.Network.IPAM.Config)
		}
	} else if !errdefs.IsNotFound(err) {
		return netip.Addr{}, fmt.Errorf("inspect network %s: %w", name, err)
	}
	if err := p.requireRoutedGatewayPriority(); err != nil {
		return netip.Addr{}, err
	}
	labels := p.scoped(map[string]string{LabelManaged: "true", LabelTenant: tenantID})
	opts := managedBridgeNetworkOptions(labels)
	key, bits := tenantID, tenantSubnetBits
	if p.opts.Egress != nil {
		opts.Internal = !p.opts.Egress.Routed
		if p.opts.Egress.Routed {
			disableBridgeMasquerade(&opts)
		}
		labels[LabelInstance] = instanceID
		key, bits = instanceID, instanceSubnetBits
	} else {
		opts.Options = map[string]string{"com.docker.network.bridge.enable_icc": "false"}
	}
	candidates := subnetCandidates(p.opts.SubnetPool, key, bits)
	if len(candidates) == 0 {
		_, err := p.cli.NetworkCreate(ctx, name, opts)
		if err != nil && !errdefs.IsConflict(err) {
			return netip.Addr{}, fmt.Errorf("create network %s: %w", name, err)
		}
		return netip.Addr{}, nil
	}
	var lastErr error
	for _, subnet := range candidates {
		cfg := network.IPAMConfig{Subnet: subnet}
		if p.opts.Egress != nil {
			cfg.IPRange = netip.PrefixFrom(subnet.Addr(), bits+1)
			cfg.Gateway = hostAddr(subnet, 1)
		}
		opts.IPAM = &network.IPAM{Config: []network.IPAMConfig{cfg}}
		_, err := p.cli.NetworkCreate(ctx, name, opts)
		created := err == nil
		if err == nil || errdefs.IsConflict(err) {
			insp, ierr := p.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
			if ierr != nil {
				return netip.Addr{}, fmt.Errorf("inspect network %s: %w", name, ierr)
			}
			migrated, ierr := p.ensureNetworkMode(ctx, instanceID, tenantID, insp.Network.Internal, insp.Network.Labels, insp.Network.Options)
			if ierr != nil {
				return netip.Addr{}, ierr
			}
			if migrated {
				if _, err := p.cli.NetworkCreate(ctx, name, opts); err != nil {
					return netip.Addr{}, fmt.Errorf("create migrated network %s: %w", name, err)
				}
				created = true
				insp, ierr = p.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
				if ierr != nil {
					return netip.Addr{}, fmt.Errorf("inspect migrated network %s: %w", name, ierr)
				}
				if migratedAgain, err := p.ensureNetworkMode(ctx, instanceID, tenantID, insp.Network.Internal, insp.Network.Labels, insp.Network.Options); err != nil {
					return netip.Addr{}, err
				} else if migratedAgain {
					return netip.Addr{}, fmt.Errorf("network %s changed mode while it was being created", name)
				}
			}
			addr, ensureErr := p.ensureEgressOn(ctx, name, insp.Network.IPAM.Config)
			if created && errors.Is(ensureErr, errRoutedIPv6) {
				if _, removeErr := p.cli.NetworkRemove(ctx, name, client.NetworkRemoveOptions{}); removeErr != nil && !errdefs.IsNotFound(removeErr) {
					return netip.Addr{}, fmt.Errorf("%w; remove unsafe network %s: %w", ensureErr, name, removeErr)
				}
			}
			return addr, ensureErr
		}
		if !strings.Contains(strings.ToLower(err.Error()), "overlap") {
			return netip.Addr{}, fmt.Errorf("create network %s: %w", name, err)
		}
		lastErr = err
	}
	return netip.Addr{}, fmt.Errorf("create network %s: no free /%d in %s: %w", name, bits, p.opts.SubnetPool, lastErr)
}

func (p *Provider) ensureNetworkMode(
	ctx context.Context,
	instanceID, tenantID string,
	internal bool,
	labels, options map[string]string,
) (bool, error) {
	if p.opts.Egress == nil {
		return false, nil
	}
	name := p.instanceNetwork(instanceID, tenantID)
	if labels[LabelManaged] != "true" || labels[LabelInstance] != instanceID || labels[LabelTenant] != tenantID {
		return false, fmt.Errorf("network %s exists but is not the managed network for instance %s", name, instanceID)
	}
	wantInternal := !p.opts.Egress.Routed
	wantNoMasquerade := p.opts.Egress.Routed
	if internal == wantInternal && (!wantNoMasquerade || bridgeMasqueradeDisabled(options)) {
		return false, nil
	}
	if wantInternal {
		return false, fmt.Errorf("managed instance network %s has an external route; enable the nftables host firewall before starting the node", name)
	}

	nameOfContainer := containerName(instanceID)
	insp, err := p.cli.ContainerInspect(ctx, nameOfContainer, client.ContainerInspectOptions{})
	if err == nil {
		if insp.Container.Config.Labels[LabelManaged] != "true" || insp.Container.Config.Labels[LabelInstance] != instanceID ||
			insp.Container.Config.Labels[LabelTenant] != tenantID {
			return false, fmt.Errorf("container %s exists but is not the managed container for instance %s", nameOfContainer, instanceID)
		}
		if insp.Container.State != nil && insp.Container.State.Running {
			return false, fmt.Errorf("instance %s must be stopped before its egress network can be migrated", instanceID)
		}
		p.invalidateIdentity(insp.Container.ID, instanceID)
		if _, err := p.cli.ContainerRemove(ctx, nameOfContainer, client.ContainerRemoveOptions{}); err != nil && !errdefs.IsNotFound(err) {
			return false, fmt.Errorf("remove stopped %s for network migration: %w", nameOfContainer, err)
		}
	} else if !errdefs.IsNotFound(err) {
		return false, fmt.Errorf("inspect %s for network migration: %w", nameOfContainer, err)
	}
	if err := p.removeInstanceNetwork(ctx, instanceID); err != nil {
		return false, err
	}
	p.egressMu.Lock()
	p.egressReconciled = false
	p.egressMu.Unlock()
	return true, nil
}

func ProxyAddr(instance netip.Addr) netip.Addr {
	return hostAddr(netip.PrefixFrom(instance.Unmap(), instanceSubnetBits).Masked(), egressHost)
}

func hostAddr(subnet netip.Prefix, host byte) netip.Addr {
	b := subnet.Masked().Addr().As4()
	b[3] += host
	return netip.AddrFrom4(b)
}

func connectedNetworkSet(c container.InspectResponse) map[string]struct{} {
	if c.NetworkSettings == nil || len(c.NetworkSettings.Networks) == 0 {
		return map[string]struct{}{}
	}
	out := make(map[string]struct{}, len(c.NetworkSettings.Networks))
	for name := range c.NetworkSettings.Networks {
		out[name] = struct{}{}
	}
	return out
}

func filterDisconnectedEgressNetworks(networks []egressNetwork, connected map[string]struct{}) []egressNetwork {
	if len(connected) == 0 {
		return networks
	}
	var missing []egressNetwork
	for _, net := range networks {
		if _, ok := connected[net.name]; !ok {
			missing = append(missing, net)
		}
	}
	return missing
}

func (p *Provider) ensureEgressOn(ctx context.Context, netName string, ipam []network.IPAMConfig) (netip.Addr, error) {
	if p.opts.Egress == nil {
		return netip.Addr{}, nil
	}
	subnet, hasIPv6, err := instanceIPv4Subnet(ipam)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("network %s must have a /%d subnet for the egress proxy", netName, instanceSubnetBits)
	}
	if p.opts.Egress.Routed && hasIPv6 {
		return netip.Addr{}, fmt.Errorf("%w: %s", errRoutedIPv6, netName)
	}
	addr := hostAddr(subnet, egressHost)
	p.egressMu.Lock()
	defer p.egressMu.Unlock()
	connected, err := p.ensureEgressContainerState(ctx)
	if err != nil {
		return netip.Addr{}, err
	}
	if _, ok := connected[netName]; ok {
		return addr, nil
	}
	if err := p.connectEgressNetwork(ctx, egressNetwork{name: netName, addr: addr}); err != nil {
		return netip.Addr{}, err
	}
	return addr, nil
}

func (p *Provider) ensureEgressContainer(ctx context.Context) error {
	_, err := p.ensureEgressContainerState(ctx)
	return err
}

func (p *Provider) ensureEgressContainerState(ctx context.Context) (map[string]struct{}, error) {
	if err := p.requireRoutedGatewayPriority(); err != nil {
		return nil, err
	}
	e := p.opts.Egress
	insp, err := p.cli.ContainerInspect(ctx, egressContainer, client.ContainerInspectOptions{})
	containerExists := err == nil
	if err == nil && (insp.Container.Config == nil || insp.Container.Config.Labels[LabelManaged] != "true" || insp.Container.Config.Labels[LabelEgress] != "true") {
		return nil, fmt.Errorf("container %s exists but is not managed by OpenGent; remove or rename it", egressContainer)
	}
	gatewayPriorityReady := true
	if err == nil && e.Routed {
		var nets map[string]*network.EndpointSettings
		if insp.Container.NetworkSettings != nil {
			nets = insp.Container.NetworkSettings.Networks
		}
		gatewayPriorityReady = egressGatewayPriorityReady(nets)
	}
	switch {
	case err == nil && insp.Container.Config.Image == e.Image && gatewayPriorityReady && p.egressContainerCurrent(insp.Container):
		connected := connectedNetworkSet(insp.Container)
		if !p.egressReconciled {
			networks, err := p.managedEgressNetworks(ctx)
			if err != nil {
				return nil, err
			}
			missing := filterDisconnectedEgressNetworks(networks, connected)
			if err := p.connectEgressNetworks(ctx, missing); err != nil {
				return nil, err
			}
			for _, n := range missing {
				connected[n.name] = struct{}{}
			}
			p.egressReconciled = true
		}
		if insp.Container.State != nil && insp.Container.State.Running {
			return connected, nil
		}
		if _, err := p.cli.ContainerStart(ctx, egressContainer, client.ContainerStartOptions{}); err != nil {
			return nil, fmt.Errorf("start %s: %w", egressContainer, err)
		}
		return connected, nil
	case err == nil:
	case !errdefs.IsNotFound(err):
		return nil, fmt.Errorf("inspect %s: %w", egressContainer, err)
	}
	p.egressReconciled = false
	networks, err := p.managedEgressNetworks(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.ensureEgressOutNetwork(ctx); err != nil {
		return nil, err
	}
	if err := p.ensureImage(ctx, e.Image, ""); err != nil {
		return nil, err
	}
	if containerExists {
		if _, err := p.cli.ContainerRemove(ctx, egressContainer, client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
			return nil, fmt.Errorf("remove outdated %s: %w", egressContainer, err)
		}
	}
	policyMount := mount.Mount{Type: mount.TypeBind, Source: e.PolicyDir, Target: egressPolicyTarget, ReadOnly: true}
	if e.PolicyVolume != "" {
		policyMount = mount.Mount{Type: mount.TypeVolume, Source: e.PolicyVolume, Target: egressPolicyTarget, ReadOnly: true}
	}
	connected := map[string]struct{}{}
	_, err = p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: egressContainer,
		Config: &container.Config{
			Image:  e.Image,
			Cmd:    []string{"run", "--proxy-ip", "auto", "--policy-file", "/etc/opengent-egress/policy.json"},
			Labels: p.scoped(map[string]string{LabelManaged: "true", LabelEgress: "true"}),
		},
		HostConfig: &container.HostConfig{
			RestartPolicy:  container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
			CapDrop:        []string{"ALL"},
			CapAdd:         []string{"NET_BIND_SERVICE"},
			SecurityOpt:    []string{"no-new-privileges"},
			ReadonlyRootfs: true,
			Mounts:         []mount.Mount{policyMount},
			NetworkMode:    container.NetworkMode(egressOutNetwork),
		},
		NetworkingConfig: egressNetworkingConfig(e),
	})
	if err != nil {
		if !errdefs.IsConflict(err) {
			return nil, fmt.Errorf("create %s: %w", egressContainer, err)
		}
		conflict, inspectErr := p.cli.ContainerInspect(ctx, egressContainer, client.ContainerInspectOptions{})
		if inspectErr != nil {
			return nil, fmt.Errorf("inspect conflicting %s: %w", egressContainer, inspectErr)
		}
		if conflict.Container.Config == nil || conflict.Container.Config.Labels[LabelManaged] != "true" || conflict.Container.Config.Labels[LabelEgress] != "true" ||
			conflict.Container.Config.Image != e.Image || !p.egressContainerCurrent(conflict.Container) {
			return nil, fmt.Errorf("container %s was replaced by an unexpected container", egressContainer)
		}
		connected = connectedNetworkSet(conflict.Container)
	}
	missing := filterDisconnectedEgressNetworks(networks, connected)
	if err := p.connectEgressNetworks(ctx, missing); err != nil {
		return nil, err
	}
	for _, n := range missing {
		connected[n.name] = struct{}{}
	}
	p.egressReconciled = true
	if _, err := p.cli.ContainerStart(ctx, egressContainer, client.ContainerStartOptions{}); err != nil {
		return nil, fmt.Errorf("start %s: %w", egressContainer, err)
	}
	return connected, nil
}

const egressPolicyTarget = "/etc/opengent-egress"

func (p *Provider) egressContainerCurrent(c container.InspectResponse) bool {
	if c.Config == nil || !p.inScope(c.Config.Labels) || p.opts.Egress == nil {
		return false
	}
	e := p.opts.Egress
	want := mount.Mount{Type: mount.TypeBind, Source: e.PolicyDir}
	if e.PolicyVolume != "" {
		want = mount.Mount{Type: mount.TypeVolume, Source: e.PolicyVolume}
	}
	// external: Docker Desktop rewrites runtime Mounts paths, so compare creation-time HostConfig first.
	if c.HostConfig != nil {
		for _, m := range c.HostConfig.Mounts {
			if m.Target == egressPolicyTarget {
				return m.Type == want.Type && m.Source == want.Source
			}
		}
	}
	for _, m := range c.Mounts {
		if m.Destination != egressPolicyTarget {
			continue
		}
		if want.Type == mount.TypeVolume {
			return m.Type == mount.TypeVolume && m.Name == want.Source
		}
		return m.Type == mount.TypeBind && m.Source == want.Source
	}
	return false
}

type egressNetwork struct {
	name string
	addr netip.Addr
}

type managedInstanceNetwork struct {
	name       string
	instanceID string
	tenantID   string
	subnet     netip.Prefix
	internal   bool
	hasIPv6    bool
	scope      string
}

func instanceIPv4Subnet(configs []network.IPAMConfig) (netip.Prefix, bool, error) {
	var ipv4 netip.Prefix
	hasIPv6 := false
	for _, cfg := range configs {
		subnet := cfg.Subnet
		if !subnet.IsValid() || subnet != subnet.Masked() {
			return netip.Prefix{}, false, errors.New("invalid IPAM subnet")
		}
		if subnet.Addr().Is6() {
			if subnet.Bits() != 64 || hasIPv6 {
				return netip.Prefix{}, false, errors.New("expected at most one IPv6 /64 subnet")
			}
			hasIPv6 = true
			continue
		}
		if !subnet.Addr().Is4() || subnet.Bits() != instanceSubnetBits || ipv4.IsValid() {
			return netip.Prefix{}, false, fmt.Errorf("expected exactly one IPv4 /%d subnet", instanceSubnetBits)
		}
		ipv4 = subnet
	}
	if !ipv4.IsValid() {
		return netip.Prefix{}, false, fmt.Errorf("expected exactly one IPv4 /%d subnet", instanceSubnetBits)
	}
	return ipv4, hasIPv6, nil
}

func (p *Provider) managedInstanceNetworks(ctx context.Context) ([]managedInstanceNetwork, error) {
	res, err := p.cli.NetworkList(ctx, client.NetworkListOptions{
		Filters: client.Filters{}.Add("label", LabelManaged+"=true"),
	})
	if err != nil {
		return nil, fmt.Errorf("list managed networks: %w", err)
	}
	networks := make([]managedInstanceNetwork, 0, len(res.Items))
	type pendingInspect struct {
		item       network.Summary
		instanceID string
		tenantID   string
	}
	var needInspect []pendingInspect
	for _, item := range res.Items {
		instanceID := item.Labels[LabelInstance]
		if instanceID == "" {
			continue
		}
		tenantID := item.Labels[LabelTenant]
		if tenantID == "" || item.Name != "og-"+instanceID+"-net" {
			return nil, fmt.Errorf("managed instance network %s has invalid labels or name", item.Name)
		}
		if len(item.IPAM.Config) > 0 {
			subnet, hasIPv6, err := instanceIPv4Subnet(item.IPAM.Config)
			if err != nil {
				return nil, fmt.Errorf("managed instance network %s has invalid labels or IPAM", item.Name)
			}
			networks = append(networks, managedInstanceNetwork{
				name: item.Name, instanceID: instanceID, tenantID: tenantID, subnet: subnet, internal: item.Internal, hasIPv6: hasIPv6,
				scope: item.Labels[LabelScope],
			})
			continue
		}
		needInspect = append(needInspect, pendingInspect{item: item, instanceID: instanceID, tenantID: tenantID})
	}
	if len(needInspect) > 0 {
		inspected := make([]managedInstanceNetwork, len(needInspect))
		errs := make([]error, len(needInspect))
		concurrency := dockerBatchConcurrency
		if len(needInspect) <= 4 {
			concurrency = 1
		}
		if err := runBounded(ctx, len(needInspect), concurrency, func(idx int) {
			pi := needInspect[idx]
			insp, err := p.cli.NetworkInspect(ctx, pi.item.ID, client.NetworkInspectOptions{})
			if err != nil {
				errs[idx] = fmt.Errorf("inspect managed network %s: %w", pi.item.Name, err)
				return
			}
			if insp.Network.Name != pi.item.Name || insp.Network.Labels[LabelManaged] != "true" ||
				insp.Network.Labels[LabelInstance] != pi.instanceID || insp.Network.Labels[LabelTenant] != pi.tenantID ||
				len(insp.Network.IPAM.Config) == 0 {
				errs[idx] = fmt.Errorf("managed instance network %s has invalid labels or IPAM", pi.item.Name)
				return
			}
			subnet, hasIPv6, err := instanceIPv4Subnet(insp.Network.IPAM.Config)
			if err != nil {
				errs[idx] = fmt.Errorf("managed instance network %s has invalid labels or IPAM", pi.item.Name)
				return
			}
			inspected[idx] = managedInstanceNetwork{
				name: pi.item.Name, instanceID: pi.instanceID, tenantID: pi.tenantID, subnet: subnet, internal: insp.Network.Internal, hasIPv6: hasIPv6,
				scope: insp.Network.Labels[LabelScope],
			}
		}); err != nil {
			return nil, err
		}
		for _, ierr := range errs {
			if ierr != nil {
				return nil, ierr
			}
		}
		networks = append(networks, inspected...)
	}
	sort.Slice(networks, func(i, j int) bool { return networks[i].name < networks[j].name })
	return networks, nil
}

func (p *Provider) RoutedEgressSubnets(ctx context.Context) ([]netip.Prefix, error) {
	networks, err := p.managedInstanceNetworks(ctx)
	if err != nil {
		return nil, err
	}
	subnets := make([]netip.Prefix, 0, len(networks))
	for _, network := range networks {
		if !network.internal {
			if network.hasIPv6 {
				return nil, fmt.Errorf("managed routed instance network %s has IPv6 enabled; stop the instance and recreate its network", network.name)
			}
			subnets = append(subnets, network.subnet)
		}
	}
	sort.Slice(subnets, func(i, j int) bool {
		if cmp := subnets[i].Addr().Compare(subnets[j].Addr()); cmp != 0 {
			return cmp < 0
		}
		return subnets[i].Bits() < subnets[j].Bits()
	})
	return slices.Compact(subnets), nil
}

func (p *Provider) inScope(labels map[string]string) bool {
	return labels[LabelScope] == p.opts.Scope
}

func (p *Provider) scoped(labels map[string]string) map[string]string {
	if p.opts.Scope != "" {
		labels[LabelScope] = p.opts.Scope
	}
	return labels
}

func (p *Provider) managedEgressNetworks(ctx context.Context) ([]egressNetwork, error) {
	managed, err := p.managedInstanceNetworks(ctx)
	if err != nil {
		return nil, err
	}
	networks := make([]egressNetwork, 0, len(managed))
	for _, network := range managed {
		if (p.opts.Egress == nil || !p.opts.Egress.Routed) && !network.internal {
			return nil, fmt.Errorf("managed instance network %s has an external route; enable the nftables host firewall before starting the node", network.name)
		}
		if !network.internal && network.hasIPv6 {
			return nil, fmt.Errorf("managed routed instance network %s has IPv6 enabled; stop the instance and recreate its network", network.name)
		}
		if network.scope != p.opts.Scope {
			continue
		}
		networks = append(networks, egressNetwork{
			name: network.name,
			addr: hostAddr(network.subnet, egressHost),
		})
	}
	return networks, nil
}

func (p *Provider) ValidateEgressNetworkMode(ctx context.Context) error {
	if p.opts.Egress == nil {
		return nil
	}
	if _, err := p.managedEgressNetworks(ctx); err != nil {
		return err
	}
	return p.requireRoutedGatewayPriority()
}

func (p *Provider) requireRoutedGatewayPriority() error {
	if p.opts.Egress == nil || !p.opts.Egress.Routed {
		return nil
	}
	return p.CheckRoutedEgressSupport()
}

func (p *Provider) CheckRoutedEgressSupport() error {
	if version := p.cli.ClientVersion(); versions.LessThan(version, gatewayPriorityAPIVersion) {
		return fmt.Errorf(
			"routed egress requires Docker API %s or newer for stable proxy gateway selection (negotiated %s); upgrade Docker or use host-firewall=off with internal instance networks",
			gatewayPriorityAPIVersion,
			version,
		)
	}
	return nil
}

func egressNetworkingConfig(e *EgressOptions) *network.NetworkingConfig {
	endpoint := &network.EndpointSettings{}
	if e.Routed {
		endpoint.GwPriority = 1
	}
	return &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{egressOutNetwork: endpoint}}
}

func egressGatewayPriorityReady(networks map[string]*network.EndpointSettings) bool {
	out := networks[egressOutNetwork]
	if out == nil || out.GwPriority != 1 {
		return false
	}
	for name, endpoint := range networks {
		if name != egressOutNetwork && endpoint != nil && endpoint.GwPriority >= out.GwPriority {
			return false
		}
	}
	return true
}

func (p *Provider) ensureEgressOutNetwork(ctx context.Context) error {
	insp, err := p.cli.NetworkInspect(ctx, egressOutNetwork, client.NetworkInspectOptions{})
	if errdefs.IsNotFound(err) {
		opts := managedBridgeNetworkOptions(map[string]string{LabelManaged: "true", LabelEgress: "true"})
		if _, err := p.cli.NetworkCreate(ctx, egressOutNetwork, opts); err != nil && !errdefs.IsConflict(err) {
			return fmt.Errorf("create network %s: %w", egressOutNetwork, err)
		}
		insp, err = p.cli.NetworkInspect(ctx, egressOutNetwork, client.NetworkInspectOptions{})
	}
	if err != nil {
		return fmt.Errorf("inspect network %s: %w", egressOutNetwork, err)
	}
	if insp.Network.Labels[LabelManaged] != "true" || insp.Network.Labels[LabelEgress] != "true" {
		return fmt.Errorf("network %s exists but is not managed by OpenGent; remove or rename it", egressOutNetwork)
	}
	return nil
}

func (p *Provider) connectEgressNetwork(ctx context.Context, net egressNetwork) error {
	_, err := p.cli.NetworkConnect(ctx, net.name, client.NetworkConnectOptions{
		Container: egressContainer,
		EndpointConfig: &network.EndpointSettings{
			IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: net.addr},
			GwPriority: 0,
		},
	})
	if err == nil {
		return nil
	}
	if !errdefs.IsConflict(err) && !strings.Contains(err.Error(), "already exists") {
		return fmt.Errorf("connect %s to %s: %w", egressContainer, net.name, err)
	}
	insp, inspectErr := p.cli.ContainerInspect(ctx, egressContainer, client.ContainerInspectOptions{})
	if inspectErr != nil {
		return fmt.Errorf("connect %s to %s after conflict: inspect %s: %w", egressContainer, net.name, egressContainer, inspectErr)
	}
	if _, ok := connectedNetworkSet(insp.Container)[net.name]; ok {
		return nil
	}
	return fmt.Errorf("connect %s to %s: %w", egressContainer, net.name, err)
}

func (p *Provider) connectEgressNetworks(ctx context.Context, networks []egressNetwork) error {
	for _, net := range networks {
		if err := p.connectEgressNetwork(ctx, net); err != nil {
			return err
		}
	}
	return nil
}

func (p *Provider) InstanceAddr(ctx context.Context, instanceID, tenantID string) (netip.Addr, error) {
	insp, err := p.cli.ContainerInspect(ctx, containerName(instanceID), client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return netip.Addr{}, ErrNotFound
	}
	if err != nil {
		return netip.Addr{}, fmt.Errorf("inspect %s: %w", containerName(instanceID), err)
	}
	ep := p.endpoint(insp.Container.NetworkSettings.Networks, instanceID, tenantID)
	if ep == nil || !ep.IPAddress.IsValid() {
		return netip.Addr{}, ErrNotFound
	}
	return ep.IPAddress.Unmap(), nil
}

type InstanceAddrTarget struct {
	InstanceID string
	TenantID   string
}

func hasCanonicalContainerName(names []string, instanceID string) bool {
	want := containerName(instanceID)
	wantSlash := "/" + want
	for _, n := range names {
		if n == wantSlash || n == want {
			return true
		}
	}
	return false
}

func (p *Provider) InstanceAddrs(ctx context.Context, targets []InstanceAddrTarget) (map[string]netip.Addr, error) {
	if len(targets) == 0 {
		return map[string]netip.Addr{}, nil
	}
	want := make(map[string]string, len(targets))
	conflictTarget := map[string]bool{}
	for _, t := range targets {
		if t.InstanceID == "" || t.TenantID == "" {
			continue
		}
		if conflictTarget[t.InstanceID] {
			continue
		}
		if prev, exists := want[t.InstanceID]; exists && prev != t.TenantID {
			delete(want, t.InstanceID)
			conflictTarget[t.InstanceID] = true
			continue
		}
		want[t.InstanceID] = t.TenantID
	}
	if len(want) == 0 {
		return map[string]netip.Addr{}, nil
	}
	res, err := p.cli.ContainerList(ctx, client.ContainerListOptions{
		Filters: client.Filters{}.
			Add("label", LabelManaged+"=true").
			Add("label", LabelInstance),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers for addresses: %w", err)
	}
	out := make(map[string]netip.Addr, min(len(want), len(res.Items)))
	seen := make(map[string]bool, len(want))
	for _, c := range res.Items {
		id := c.Labels[LabelInstance]
		if c.Labels[LabelManaged] != "true" || id == "" || !p.inScope(c.Labels) {
			continue
		}
		expectedTenant, ok := want[id]
		if !ok {
			continue
		}
		if seen[id] {
			delete(out, id)
			continue
		}
		seen[id] = true
		if c.Labels[LabelTenant] != expectedTenant || !hasCanonicalContainerName(c.Names, id) {
			continue
		}
		if c.NetworkSettings == nil {
			continue
		}
		ep := p.endpoint(c.NetworkSettings.Networks, id, expectedTenant)
		if ep == nil || !ep.IPAddress.IsValid() {
			continue
		}
		out[id] = ep.IPAddress.Unmap()
	}
	return out, nil
}

func (p *Provider) endpoint(nets map[string]*network.EndpointSettings, instanceID, tenantID string) *network.EndpointSettings {
	for _, name := range []string{p.instanceNetwork(instanceID, tenantID), "og-" + tenantID, "og-" + instanceID + "-net"} {
		if ep := nets[name]; ep != nil {
			return ep
		}
	}
	return nil
}

func subnetCandidates(pool netip.Prefix, key string, bits int) []netip.Prefix {
	if !pool.IsValid() || !pool.Addr().Is4() || pool.Bits() > bits || bits > 30 {
		return nil
	}
	count := 1 << (bits - pool.Bits())
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	start := int(h.Sum32() % uint32(count)) //nolint:gosec // count <= 2^30
	base := binary.BigEndian.Uint32(pool.Masked().Addr().AsSlice())
	out := make([]netip.Prefix, 0, min(count, 256))
	for i := 0; i < min(count, 256); i++ {
		n := base + uint32((start+i)%count)<<(32-bits) //nolint:gosec // 同上
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], n)
		out = append(out, netip.PrefixFrom(netip.AddrFrom4(b), bits))
	}
	return out
}

const maxImagePullTimeout = 15 * time.Minute

func dockerImageFlightKey(ref, registryToken string) string {
	if registryToken == "" {
		return ref
	}
	sum := sha256.Sum256([]byte(registryToken))
	return ref + "\x00" + hex.EncodeToString(sum[:])
}

func (p *Provider) ensureImage(ctx context.Context, ref, registryToken string) error {
	if IsTenantImageRef(ref) {
		p.imageUse.touch(ref, time.Now())
	}
	ch := p.imagePulls.DoChan(dockerImageFlightKey(ref, registryToken), func() (any, error) {
		pullCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), maxImagePullTimeout)
		defer cancel()
		if _, err := p.cli.ImageInspect(pullCtx, ref); err == nil {
			return nil, nil
		} else if !errdefs.IsNotFound(err) {
			return nil, fmt.Errorf("inspect image: %w", err)
		}
		opts := client.ImagePullOptions{}
		if registryToken != "" {
			auth, err := RegistryAuthHeader(registryToken)
			if err != nil {
				return nil, err
			}
			opts.RegistryAuth = auth
		}
		resp, err := p.cli.ImagePull(pullCtx, ref, opts)
		if err != nil {
			return nil, fmt.Errorf("pull %s: %w", ref, err)
		}
		defer func() { _ = resp.Close() }()
		if err := resp.Wait(pullCtx); err != nil {
			return nil, fmt.Errorf("pull %s: %w", ref, err)
		}
		return nil, nil
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case res := <-ch:
		return res.Err
	}
}

func (p *Provider) Start(ctx context.Context, instanceID string) error {
	p.invalidateIdentity("", instanceID)
	defer p.invalidateIdentity("", instanceID)
	if err := p.startContainer(ctx, containerName(instanceID)); err != nil {
		if errdefs.IsNotFound(err) {
			return ErrNotFound
		}
		return fmt.Errorf("start %s: %w", instanceID, err)
	}
	return nil
}

func (p *Provider) startContainer(ctx context.Context, name string) error {
	start := func() error {
		_, err := p.cli.ContainerStart(ctx, name, client.ContainerStartOptions{})
		return err
	}
	if p.startBarrier != nil {
		return p.startBarrier(ctx, start)
	}
	return start()
}

func (p *Provider) Stop(ctx context.Context, instanceID string, grace time.Duration) error {
	return p.StopContainer(ctx, instanceID, "", grace)
}

func (p *Provider) StopContainer(ctx context.Context, instanceID, expectedContainerID string, grace time.Duration) error {
	p.invalidateIdentity(expectedContainerID, instanceID)
	defer p.invalidateIdentity(expectedContainerID, instanceID)
	if grace <= 0 {
		grace = p.opts.StopGrace
	}
	secs := int(grace.Seconds())
	target := containerName(instanceID)
	if expectedContainerID != "" {
		target = expectedContainerID
	}
	if _, err := p.cli.ContainerStop(ctx, target, client.ContainerStopOptions{Timeout: &secs}); err != nil {
		if errdefs.IsNotFound(err) {
			if expectedContainerID == "" {
				return nil
			}
			insp, ierr := p.cli.ContainerInspect(ctx, containerName(instanceID), client.ContainerInspectOptions{})
			if errdefs.IsNotFound(ierr) {
				return nil
			}
			if ierr != nil {
				return fmt.Errorf("inspect %s after missing container %s: %w", instanceID, expectedContainerID, ierr)
			}
			if insp.Container.ID != "" && insp.Container.ID != expectedContainerID {
				return fmt.Errorf("%w: container %s replaced by %s", provider.ErrStaleStop, expectedContainerID, insp.Container.ID)
			}
			return nil
		}
		return fmt.Errorf("stop %s: %w", instanceID, err)
	}
	return nil
}

func (p *Provider) StopRoutedInstances(ctx context.Context) (int, error) {
	networks, err := p.managedInstanceNetworks(ctx)
	if err != nil {
		return 0, err
	}
	routed := make([]managedInstanceNetwork, 0, len(networks))
	for _, network := range networks {
		if !network.internal {
			routed = append(routed, network)
		}
	}
	if len(routed) == 0 {
		return 0, nil
	}
	type stopResult struct {
		stopped bool
		err     error
	}
	results := make([]stopResult, len(routed))
	boundErr := runBounded(ctx, len(routed), dockerBatchConcurrency, func(i int) {
		net := routed[i]
		name := containerName(net.instanceID)
		insp, err := p.cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
		if errdefs.IsNotFound(err) {
			return
		}
		if err != nil {
			results[i].err = fmt.Errorf("inspect %s: %w", name, err)
			return
		}
		if insp.Container.Config == nil {
			results[i].err = fmt.Errorf("container %s does not match its managed routed network", name)
			return
		}
		labels := insp.Container.Config.Labels
		if labels[LabelManaged] != "true" || labels[LabelInstance] != net.instanceID || labels[LabelTenant] != net.tenantID {
			results[i].err = fmt.Errorf("container %s does not match its managed routed network", name)
			return
		}
		if insp.Container.State == nil || !insp.Container.State.Running {
			return
		}
		p.invalidateIdentity(insp.Container.ID, net.instanceID)
		zero := 0
		if _, err := p.cli.ContainerStop(ctx, name, client.ContainerStopOptions{Timeout: &zero}); err != nil {
			p.invalidateIdentity(insp.Container.ID, net.instanceID)
			results[i].err = fmt.Errorf("emergency stop %s: %w", net.instanceID, err)
			return
		}
		p.invalidateIdentity(insp.Container.ID, net.instanceID)
		results[i].stopped = true
	})
	stopped := 0
	var errs []error
	for _, r := range results {
		if r.stopped {
			stopped++
		}
		if r.err != nil {
			errs = append(errs, r.err)
		}
	}
	if boundErr != nil {
		errs = append(errs, boundErr)
	}
	return stopped, errors.Join(errs...)
}

func (p *Provider) Delete(ctx context.Context, instanceID string, keepVolume bool) error {
	if !dataID.MatchString(instanceID) {
		return provider.ErrDataAuthorization
	}
	p.invalidateIdentity("", instanceID)
	var deletedID string
	defer func() {
		p.invalidateIdentity(deletedID, instanceID)
	}()
	tenant := ""
	res, err := p.cli.ContainerInspect(ctx, containerName(instanceID), client.ContainerInspectOptions{})
	if err == nil {
		c := res.Container
		if c.ID == "" || c.Config == nil {
			return dataError("cannot verify Docker container for deletion")
		}
		deletedID = c.ID
		tenant = c.Config.Labels[LabelTenant]
		if tenant == "" || !p.managed(c.Config.Labels, Spec{InstanceID: instanceID, TenantID: tenant}) {
			return dataError("foreign Docker container")
		}
		p.invalidateIdentity(c.ID, instanceID)
		if _, err := p.cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
			return fmt.Errorf("remove %s: %w", instanceID, err)
		}
	} else if !errdefs.IsNotFound(err) {
		return fmt.Errorf("inspect before delete: %w", err)
	}
	if p.opts.Egress != nil && p.opts.Egress.PolicyDir != "" {
		if err := os.Remove(resolvPath(p.opts.Egress.PolicyDir, instanceID)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove resolv.conf of %s: %w", instanceID, err)
		}
	}
	if err := p.removeInstanceNetwork(ctx, instanceID); err != nil {
		return err
	}
	if keepVolume {
		return nil
	}
	var names []string
	for _, name := range []string{homeVolume(instanceID), workVolume(instanceID)} {
		v, err := p.cli.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
		if errdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if tenant == "" {
			tenant = v.Volume.Labels[LabelTenant]
		}
		if tenant == "" || v.Volume.Name != name || !p.managed(v.Volume.Labels, Spec{InstanceID: instanceID, TenantID: tenant}) {
			return dataError("foreign Docker volume")
		}
		names = append(names, name)
	}
	for _, name := range names {
		if _, err := p.cli.VolumeRemove(ctx, name, client.VolumeRemoveOptions{}); err != nil && !errdefs.IsNotFound(err) {
			return fmt.Errorf("remove volume %s: %w", name, err)
		}
	}
	absent, err := p.VerifyStorageAbsent(ctx, instanceID)
	if err != nil {
		return err
	}
	if !absent {
		return fmt.Errorf("container or volumes for %s still exist after deletion", instanceID)
	}
	return nil
}

func (p *Provider) VerifyStorageAbsent(ctx context.Context, instanceID string) (bool, error) {
	if _, err := p.cli.ContainerInspect(ctx, containerName(instanceID), client.ContainerInspectOptions{}); err == nil {
		return false, nil
	} else if !errdefs.IsNotFound(err) {
		return false, fmt.Errorf("verify container %s absent: %w", instanceID, err)
	}
	for _, v := range []string{homeVolume(instanceID), workVolume(instanceID)} {
		if _, err := p.cli.VolumeInspect(ctx, v, client.VolumeInspectOptions{}); err == nil {
			return false, nil
		} else if !errdefs.IsNotFound(err) {
			return false, fmt.Errorf("verify volume %s absent: %w", v, err)
		}
	}
	return true, nil
}

func (p *Provider) removeInstanceNetwork(ctx context.Context, instanceID string) error {
	if p.opts.Egress == nil {
		return nil
	}
	p.egressMu.Lock()
	defer p.egressMu.Unlock()
	name := p.instanceNetwork(instanceID, "")
	_, err := p.cli.NetworkDisconnect(ctx, name, client.NetworkDisconnectOptions{Container: egressContainer, Force: true})
	if err != nil && !errdefs.IsNotFound(err) && !strings.Contains(err.Error(), "is not connected") {
		return fmt.Errorf("disconnect %s from %s: %w", egressContainer, name, err)
	}
	if _, err := p.cli.NetworkRemove(ctx, name, client.NetworkRemoveOptions{}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove network %s: %w", name, err)
	}
	return nil
}

type VolumeUsage struct {
	InstanceID, TenantID string
	Bytes                int64
}

func (p *Provider) VolumeUsage(ctx context.Context) ([]VolumeUsage, error) {
	res, err := p.cli.DiskUsage(ctx, client.DiskUsageOptions{Volumes: true, Verbose: true})
	if err != nil {
		return nil, fmt.Errorf("docker disk usage: %w", err)
	}
	byInstance := map[string]*VolumeUsage{}
	for _, v := range res.Volumes.Items {
		id, tenant := v.Labels[LabelInstance], v.Labels[LabelTenant]
		if v.Labels[LabelManaged] != "true" || !p.inScope(v.Labels) || id == "" || tenant == "" || v.UsageData == nil || v.UsageData.Size < 0 {
			continue
		}
		u := byInstance[id]
		if u == nil {
			u = &VolumeUsage{InstanceID: id, TenantID: tenant}
			byInstance[id] = u
		}
		u.Bytes += v.UsageData.Size
	}
	out := make([]VolumeUsage, 0, len(byInstance))
	for _, u := range byInstance {
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].InstanceID < out[j].InstanceID })
	return out, nil
}

func (p *Provider) Status(ctx context.Context, instanceID string) (Status, error) {
	probeGen := p.currentIdentityEpoch()
	verifiedAt := p.clockNow()
	insp, err := p.cli.ContainerInspect(ctx, containerName(instanceID), client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		p.invalidateIdentity("", instanceID)
		return Status{InstanceID: instanceID, State: StateMissing}, nil
	}
	if err != nil {
		return Status{}, fmt.Errorf("inspect %s: %w", instanceID, err)
	}
	st := statusOf(instanceID, insp.Container.State)
	if insp.Container.ID != "" {
		st.RuntimeToken = insp.Container.ID
	}
	if st.State != StateRunning {
		p.invalidateIdentity(insp.Container.ID, instanceID)
		return st, nil
	}
	if insp.Container.Config != nil {
		st.Detail = p.resolveRunningIdentityDetailFromInspect(ctx, insp.Container, instanceID, insp.Container.Config.Labels[LabelTenant], st.Detail, verifiedAt, probeGen)
	}
	return st, nil
}

func runBounded(ctx context.Context, total, concurrency int, fn func(idx int)) error {
	if total <= 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if concurrency <= 1 || total == 1 {
		for i := range total {
			if err := ctx.Err(); err != nil {
				return err
			}
			fn(i)
		}
		return ctx.Err()
	}
	workers := min(concurrency, total)
	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				if ctx.Err() != nil {
					return
				}
				idx := int(next.Add(1) - 1)
				if idx >= total {
					return
				}
				fn(idx)
			}
		}()
	}
	wg.Wait()
	return ctx.Err()
}

func (p *Provider) List(ctx context.Context) ([]Status, error) {
	res, err := p.cli.ContainerList(ctx, client.ContainerListOptions{
		All: true, Filters: client.Filters{}.Add("label", LabelManaged+"=true"),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	now := p.clockNow()
	type probeTarget struct {
		outIdx int
		cid    string
		id     string
		tenant string
		detail string
	}
	out := make([]Status, 0, len(res.Items))
	liveRunning := make(map[string]struct{}, len(res.Items))
	var toProbe []probeTarget
	p.identityValidMu.Lock()
	for _, c := range res.Items {
		id := c.Labels[LabelInstance]
		if id == "" || !p.inScope(c.Labels) {
			continue
		}
		st := StateStopped
		switch c.State {
		case container.StateRunning, container.StatePaused, container.StateRestarting:
			st = StateRunning
		}
		detail := string(c.State)
		if detail == "" {
			detail = "unknown"
		}
		outIdx := len(out)
		out = append(out, Status{InstanceID: id, State: st, Detail: detail, RuntimeToken: c.ID})
		if st == StateRunning && c.ID != "" && c.Labels[LabelTenant] != "" {
			tenant := c.Labels[LabelTenant]
			if c.State == container.StateRunning {
				liveRunning[c.ID] = struct{}{}
				nameOK := len(c.Names) == 0 || hasCanonicalContainerName(c.Names, id)
				if !nameOK {
					p.invalidateIdentityLocked(c.ID, "")
				} else if p.isIdentityValidCachedForListLocked(c.ID, id, tenant, c.ImageID, c.Status, now) {
					continue
				}
			} else {
				p.invalidateIdentityLocked(c.ID, "")
			}
			toProbe = append(toProbe, probeTarget{
				outIdx: outIdx,
				cid:    c.ID,
				id:     id,
				tenant: tenant,
				detail: detail,
			})
		}
	}
	for cid := range p.identityValidCache {
		if _, ok := liveRunning[cid]; !ok {
			delete(p.identityValidCache, cid)
		}
	}
	p.identityValidMu.Unlock()
	if len(toProbe) > 0 {
		if err := runBounded(ctx, len(toProbe), dockerBatchConcurrency, func(i int) {
			pt := toProbe[i]
			out[pt.outIdx].Detail = p.resolveRunningIdentityDetail(ctx, pt.cid, pt.id, pt.tenant, pt.detail)
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (p *Provider) Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
	if port > 65535 {
		return nil, fmt.Errorf("instance port %d exceeds 65535", port)
	}
	insp, err := p.cli.ContainerInspect(ctx, containerName(instanceID), client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", instanceID, err)
	}
	if insp.Container.State == nil || !insp.Container.State.Running {
		return nil, fmt.Errorf("instance %s is not running", instanceID)
	}
	ep := p.endpoint(insp.Container.NetworkSettings.Networks, instanceID, insp.Container.Config.Labels[LabelTenant])
	if ep == nil || !ep.IPAddress.IsValid() {
		return nil, fmt.Errorf("instance %s has no address on its network", instanceID)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", netip.AddrPortFrom(ep.IPAddress, uint16(port)).String()) //nolint:gosec // 转换前已校验端口范围
}

type Capacity struct {
	CPUMillis       int64
	MemoryBytes     int64
	SandboxRuntimes []string
	CgroupVersion   string
	Kernel          string
	OS              string
	Arch            string
	ServerVersion   string
	DockerRootDir   string
}

func (p *Provider) Info(ctx context.Context) (Capacity, error) {
	res, err := p.cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return Capacity{}, fmt.Errorf("docker info: %w", err)
	}
	i := res.Info
	runtimes := make([]string, 0, len(i.Runtimes))
	for name := range i.Runtimes {
		runtimes = append(runtimes, name)
	}
	sort.Strings(runtimes)
	return Capacity{
		CPUMillis: int64(i.NCPU) * 1000, MemoryBytes: i.MemTotal, SandboxRuntimes: runtimes,
		CgroupVersion: i.CgroupVersion, Kernel: i.KernelVersion, OS: i.OSType, Arch: i.Architecture, ServerVersion: i.ServerVersion,
		DockerRootDir: i.DockerRootDir,
	}, nil
}

func (p *Provider) ExternalUsage(ctx context.Context) (cpuMillis, memoryBytes int64, err error) {
	res, err := p.cli.ContainerList(ctx, client.ContainerListOptions{})
	if err != nil {
		return 0, 0, fmt.Errorf("list containers: %w", err)
	}
	now := p.clockNow()
	ttl := p.usageTTL()
	live := make(map[string]struct{}, len(res.Items))
	var needInspect []string

	p.extUsageMu.Lock()
	for _, c := range res.Items {
		if c.Labels[LabelManaged] == "true" {
			continue
		}
		live[c.ID] = struct{}{}
		if cached, ok := p.extUsageCache[c.ID]; ok && !now.Before(cached.fetchedAt) && now.Before(cached.expiresAt) {
			cpuMillis += cached.cpuMillis
			memoryBytes += cached.memoryBytes
			continue
		}
		needInspect = append(needInspect, c.ID)
	}
	for id := range p.extUsageCache {
		if _, ok := live[id]; !ok {
			delete(p.extUsageCache, id)
		}
	}
	p.extUsageMu.Unlock()

	if len(needInspect) == 0 {
		return cpuMillis, memoryBytes, nil
	}
	type inspectResult struct {
		cpu   int64
		mem   int64
		found bool
		err   error
	}
	results := make([]inspectResult, len(needInspect))
	if err := runBounded(ctx, len(needInspect), dockerBatchConcurrency, func(i int) {
		cid := needInspect[i]
		insp, ierr := p.cli.ContainerInspect(ctx, cid, client.ContainerInspectOptions{})
		if errdefs.IsNotFound(ierr) {
			return
		}
		if ierr != nil {
			results[i].err = fmt.Errorf("inspect container %s: %w", cid, ierr)
			return
		}
		results[i].found = true
		if hc := insp.Container.HostConfig; hc != nil {
			results[i].cpu = containerCPUMillis(hc)
			results[i].mem = hc.Memory
		}
	}); err != nil {
		return 0, 0, err
	}
	p.extUsageMu.Lock()
	if p.extUsageCache == nil {
		p.extUsageCache = make(map[string]cachedContainerUsage, len(needInspect))
	}
	for i, r := range results {
		if r.err != nil {
			p.extUsageMu.Unlock()
			return 0, 0, r.err
		}
		cid := needInspect[i]
		if !r.found {
			delete(p.extUsageCache, cid)
			continue
		}
		cpuMillis += r.cpu
		memoryBytes += r.mem
		prev, hadPrev := p.extUsageCache[cid]
		expiresAt, aligned := nextUsageExpiry(now, ttl, cid, prev, hadPrev)
		p.extUsageCache[cid] = cachedContainerUsage{
			cpuMillis:    r.cpu,
			memoryBytes:  r.mem,
			fetchedAt:    now,
			expiresAt:    expiresAt,
			phaseAligned: aligned,
		}
	}
	p.extUsageMu.Unlock()
	return cpuMillis, memoryBytes, nil
}

const defaultCFSPeriodUs = 100_000

func containerCPUMillis(hc *container.HostConfig) int64 {
	if hc == nil {
		return 0
	}
	if cpu := hc.NanoCPUs / 1_000_000; cpu > 0 {
		return cpu
	}
	if hc.CPUQuota > 0 {
		period := hc.CPUPeriod
		if period <= 0 {
			period = defaultCFSPeriodUs
		}
		return hc.CPUQuota * 1000 / period
	}
	return 0
}

func parseUsageLabels(labels map[string]string) (cpuMillis, memoryBytes int64, ok bool) {
	cpuRaw, hasCPU := labels[LabelCPUMillis]
	memRaw, hasMem := labels[LabelMemoryBytes]
	if !hasCPU || !hasMem {
		return 0, 0, false
	}
	cpu, err1 := strconv.ParseInt(cpuRaw, 10, 64)
	mem, err2 := strconv.ParseInt(memRaw, 10, 64)
	if err1 != nil || err2 != nil || cpu < 0 || mem < 0 {
		return 0, 0, false
	}
	return cpu, mem, true
}

func (p *Provider) RunningUsage(ctx context.Context) (cpuMillis, memoryBytes int64, running int, err error) {
	filters := client.Filters{}.
		Add("label", LabelManaged+"=true").
		Add("label", LabelInstance)
	res, err := p.cli.ContainerList(ctx, client.ContainerListOptions{
		Filters: filters,
	})
	if err != nil {
		return 0, 0, 0, fmt.Errorf("list containers: %w", err)
	}
	now := p.clockNow()
	ttl := p.usageTTL()
	live := make(map[string]struct{}, len(res.Items))
	var needInspect []string

	p.runUsageMu.Lock()
	if p.runUsageCache == nil {
		p.runUsageCache = make(map[string]cachedContainerUsage, len(res.Items))
	}
	for _, c := range res.Items {
		if c.Labels[LabelManaged] != "true" || c.Labels[LabelInstance] == "" || !p.inScope(c.Labels) {
			continue
		}
		live[c.ID] = struct{}{}
		if cached, ok := p.runUsageCache[c.ID]; ok {
			if !now.Before(cached.fetchedAt) && now.Before(cached.expiresAt) {
				cpuMillis += cached.cpuMillis
				memoryBytes += cached.memoryBytes
				running++
				continue
			}
			needInspect = append(needInspect, c.ID)
			continue
		}
		if cpu, mem, ok := parseUsageLabels(c.Labels); ok {
			expiresAt, aligned := nextUsageExpiry(now, ttl, c.ID, cachedContainerUsage{}, false)
			p.runUsageCache[c.ID] = cachedContainerUsage{
				cpuMillis:    cpu,
				memoryBytes:  mem,
				fetchedAt:    now,
				expiresAt:    expiresAt,
				phaseAligned: aligned,
			}
			cpuMillis += cpu
			memoryBytes += mem
			running++
			continue
		}
		needInspect = append(needInspect, c.ID)
	}
	for id := range p.runUsageCache {
		if _, ok := live[id]; !ok {
			delete(p.runUsageCache, id)
		}
	}
	p.runUsageMu.Unlock()

	if len(needInspect) == 0 {
		return cpuMillis, memoryBytes, running, nil
	}
	type inspectResult struct {
		cpu   int64
		mem   int64
		found bool
		err   error
	}
	results := make([]inspectResult, len(needInspect))
	if err := runBounded(ctx, len(needInspect), dockerBatchConcurrency, func(i int) {
		cid := needInspect[i]
		insp, ierr := p.cli.ContainerInspect(ctx, cid, client.ContainerInspectOptions{})
		if errdefs.IsNotFound(ierr) {
			return
		}
		if ierr != nil {
			results[i].err = fmt.Errorf("inspect container %s: %w", cid, ierr)
			return
		}
		results[i].found = true
		if hc := insp.Container.HostConfig; hc != nil {
			results[i].cpu = hc.NanoCPUs / 1_000_000
			results[i].mem = hc.Memory
		}
	}); err != nil {
		return 0, 0, 0, err
	}
	p.runUsageMu.Lock()
	for i, r := range results {
		if r.err != nil {
			p.runUsageMu.Unlock()
			return 0, 0, 0, r.err
		}
		cid := needInspect[i]
		if !r.found {
			delete(p.runUsageCache, cid)
			continue
		}
		cpuMillis += r.cpu
		memoryBytes += r.mem
		running++
		prev, hadPrev := p.runUsageCache[cid]
		expiresAt, aligned := nextUsageExpiry(now, ttl, cid, prev, hadPrev)
		p.runUsageCache[cid] = cachedContainerUsage{
			cpuMillis:    r.cpu,
			memoryBytes:  r.mem,
			fetchedAt:    now,
			expiresAt:    expiresAt,
			phaseAligned: aligned,
		}
	}
	p.runUsageMu.Unlock()
	return cpuMillis, memoryBytes, running, nil
}

func statusOf(instanceID string, st *container.State) Status {
	if st == nil {
		return Status{InstanceID: instanceID, State: StateStopped, Detail: "unknown"}
	}
	if st.Running || st.Paused || st.Restarting ||
		st.Status == container.StateRunning || st.Status == container.StatePaused || st.Status == container.StateRestarting {
		return Status{InstanceID: instanceID, State: StateRunning, Detail: string(st.Status)}
	}
	detail := string(st.Status)
	if detail == "" {
		detail = "unknown"
	}
	if st.ExitCode != 0 {
		detail += " (exit " + strconv.Itoa(st.ExitCode) + ")"
	}
	return Status{InstanceID: instanceID, State: StateStopped, Detail: detail}
}

func specHash(s Spec) string {
	s.RegistryToken = ""
	s.BootstrapToken = ""
	s.InPlaceIdentityRepair = false
	s.Env = sanitizeContainerEnv(s.Env)
	var pair string
	if s.data != nil {
		pair = s.data.pair
	}
	b, _ := json.Marshal(struct {
		Spec
		Pair string `json:"data_pair,omitempty"`
	}{s, pair})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (p *Provider) EgressLogs(ctx context.Context, since time.Time) (io.ReadCloser, error) {
	rc, err := p.cli.ContainerLogs(ctx, egressContainer, client.ContainerLogsOptions{
		ShowStdout: true, ShowStderr: true, Follow: true, Since: strconv.FormatInt(since.Unix(), 10),
	})
	if errdefs.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("follow %s logs: %w", egressContainer, err)
	}
	pr, pw := io.Pipe()
	go func() {
		_, err := stdcopy.StdCopy(pw, pw, rc)
		_ = rc.Close()
		_ = pw.CloseWithError(err)
	}()
	return &egressLogReader{PipeReader: pr, source: rc}, nil
}

type egressLogReader struct {
	*io.PipeReader
	source io.Closer
}

func (r *egressLogReader) Close() error {
	return errors.Join(r.PipeReader.Close(), r.source.Close())
}

func RegistryAuthHeader(token string) (string, error) {
	b, err := json.Marshal(registry.AuthConfig{RegistryToken: token}) //nolint:gosec // X-Registry-Auth 本身就是要发给 Docker 的凭据
	if err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(b), nil
}
