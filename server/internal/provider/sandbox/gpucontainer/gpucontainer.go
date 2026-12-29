package gpucontainer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/restclient"
)

const (
	MaxTmpfsSizeBytes = 16 << 20
	OptionRegion      = "region"
	OptionGPUType     = "gpu_type"
	OptionVolumeID    = "volume_id"
)

var (
	ErrContainerMissing             = errors.New("gpucontainer sandbox missing")
	ErrTmpfsMountVerificationFailed = errors.New("TMPFS_MOUNT_VERIFICATION_FAILED")
)

const VerifyTmpfsMountScript = `set -eu
for spec in \
  "/var/lib/opengent-runtime:10002:10002:tmpfs" \
  "/run/opengent/secrets:10001:10001:tmpfs" \
  "/run/opengent/t3-ephemeral:10001:10001:tmpfs" \
  "/var/lib/opengent-control:0:0:persistent"
do
  IFS=: read -r dir uid gid kind <<EOF
$spec
EOF
  [ ! -L "$dir" ] && [ -d "$dir" ] || exit 2
  [ "$(stat -c '%a:%u:%g' "$dir")" = "700:$uid:$gid" ] || exit 4
  if [ "$kind" = "tmpfs" ]; then
    awk -v dir="$dir" '
      $2 == dir { fs=$3; opts=$4; found++ }
      index($2, dir "/") == 1 { has_sub=1 }
      END {
        if (found != 1 || fs != "tmpfs" || has_sub) exit 3
        n = split(opts, a, ",")
        rw=0; nosuid=0; nodev=0; noexec=0
        for (i=1; i<=n; i++) {
          if (a[i]=="rw") rw=1
          else if (a[i]=="nosuid") nosuid=1
          else if (a[i]=="nodev") nodev=1
          else if (a[i]=="noexec") noexec=1
        }
        if (!rw || !nosuid || !nodev || !noexec) exit 3
      }
    ' /proc/self/mounts || exit 3
    fs=$(stat -f -c '%T %S %b' "$dir") || exit 3
    echo "$fs" | awk '$1 == "tmpfs" && $2 > 0 && $3 > 0 && $2*$3 <= 16777216 { ok=1 } END { exit !ok }' || exit 3
  else
    awk -v dir="$dir" '
      index($2, dir "/") == 1 { has_sub=1 }
      END { if (has_sub) exit 3 }
    ' /proc/self/mounts || exit 3
    fs=$(stat -f -c '%T' "$dir") || exit 3
    [ "$fs" != "tmpfs" ] && [ "$fs" != "ramfs" ] || exit 3
  fi
done
`

type Profile struct {
	Descriptor      domain.SandboxDriverDescriptor
	DefaultEndpoint string
}

func gpuOptionSpecs() []domain.SandboxDriverOptionSpec {
	return []domain.SandboxDriverOptionSpec{
		{
			Key:        OptionRegion,
			Label:      "Region",
			Storage:    domain.SandboxOptionStorageOptions,
			Addressing: true,
			Format:     "identifier",
			MaxLength:  64,
		},
		{
			Key:        OptionGPUType,
			Label:      "GPU Type",
			Storage:    domain.SandboxOptionStorageExtraOptions,
			Required:   true,
			Addressing: true,
			Format:     "identifier",
			MaxLength:  64,
		},
		{
			Key:        OptionVolumeID,
			Label:      "Persistent Volume ID",
			Storage:    domain.SandboxOptionStorageExtraOptions,
			Addressing: true,
			Format:     "identifier",
			MaxLength:  64,
		},
	}
}

func gpuDescriptor(driver, displayName string) domain.SandboxDriverDescriptor {
	return domain.SandboxDriverDescriptor{
		Driver:                             driver,
		DisplayName:                        displayName,
		Hostings:                           []string{domain.SandboxSaaS},
		DefaultEgressModes:                 []string{provider.EgressTunnel},
		RequiresPublicEntry:                true,
		SaaSRequiresHTTPS:                  true,
		SupportsEphemeral:                  true,
		DefaultCustomImage:                 true,
		Persistence:                        provider.PersistenceDisk,
		Hibernate:                          provider.HibernateStop,
		UserIsolation:                      true,
		RuntimeTrack:                       domain.RuntimeTrack1,
		IsBYOCVM:                           false,
		SupportsVerifiedCleanProof:         false,
		SupportsTrustedExternalWriteFreeze: false,
		SupportsOfflineTempCapture:         true,
		ExternalOfflineExport:              false,
		HasRetainedBackendVolumes:          true,
		SupportsAutomatedVolumePurge:       true,
		BillingStopMode:                    domain.BillingStopManagedSandbox,
		OptionSpecs:                        gpuOptionSpecs(),
	}
}

var gpuProfiles = []Profile{
	{
		Descriptor:      gpuDescriptor(domain.GPUDriverVastAI, "Vast.ai"),
		DefaultEndpoint: "https://console.vast.ai",
	},
	{
		Descriptor:      gpuDescriptor(domain.GPUDriverRunPod, "RunPod"),
		DefaultEndpoint: "https://rest.runpod.io",
	},
}

var gpuProfilesByDriver map[string]Profile

func init() {
	gpuProfilesByDriver = make(map[string]Profile, len(gpuProfiles))
	for _, p := range gpuProfiles {
		gpuProfilesByDriver[p.Descriptor.Driver] = p
	}
}

func Profiles() []Profile {
	out := make([]Profile, len(gpuProfiles))
	for i, p := range gpuProfiles {
		p.Descriptor = p.Descriptor.Clone()
		out[i] = p
	}
	return out
}

func LookupProfile(driver string) (Profile, bool) {
	p, ok := gpuProfilesByDriver[driver]
	if !ok {
		return Profile{}, false
	}
	p.Descriptor = p.Descriptor.Clone()
	return p, true
}

type MountSpec struct {
	Path      string   `json:"path"`
	UID       uint32   `json:"uid"`
	GID       uint32   `json:"gid"`
	Mode      uint32   `json:"mode"`
	SizeBytes uint64   `json:"size_bytes,omitempty"`
	Flags     []string `json:"flags,omitempty"`
}

type MountAttestation struct {
	Path        string   `json:"path"`
	FSType      string   `json:"fs_type"`
	UID         uint32   `json:"uid"`
	GID         uint32   `json:"gid"`
	Mode        uint32   `json:"mode"`
	SizeBytes   uint64   `json:"size_bytes"`
	Flags       []string `json:"flags"`
	Symlink     bool     `json:"symlink"`
	HasSubmount bool     `json:"has_submount"`
}

type TmpfsVerificationResponse struct {
	Mounts []MountAttestation `json:"mounts"`
}

type requiredMountRule struct {
	path        string
	uid         uint32
	gid         uint32
	mode        uint32
	expectTmpfs bool
}

var requiredContainerMounts = []requiredMountRule{
	{path: oginit.RuntimeStateDir, uid: 10002, gid: 10002, mode: 0o700, expectTmpfs: true},
	{path: oginit.SecretsDir, uid: 10001, gid: 10001, mode: 0o700, expectTmpfs: true},
	{path: oginit.T3EphemeralDir, uid: 10001, gid: 10001, mode: 0o700, expectTmpfs: true},
	{path: oginit.DefaultControlDir, uid: 0, gid: 0, mode: 0o700, expectTmpfs: false},
}

func RequiredTmpfsSpecs() []MountSpec {
	return []MountSpec{
		{Path: oginit.RuntimeStateDir, UID: 10002, GID: 10002, Mode: 0o700, SizeBytes: MaxTmpfsSizeBytes, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
		{Path: oginit.SecretsDir, UID: 10001, GID: 10001, Mode: 0o700, SizeBytes: MaxTmpfsSizeBytes, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
		{Path: oginit.T3EphemeralDir, UID: 10001, GID: 10001, Mode: 0o700, SizeBytes: MaxTmpfsSizeBytes, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
	}
}

func ValidateTmpfsVerification(resp TmpfsVerificationResponse) error {
	byPath := make(map[string]MountAttestation, len(resp.Mounts))
	for _, m := range resp.Mounts {
		if m.Path == "" {
			return fmt.Errorf("%w: empty mount path", ErrTmpfsMountVerificationFailed)
		}
		if _, dup := byPath[m.Path]; dup {
			return fmt.Errorf("%w: duplicate mount path %q", ErrTmpfsMountVerificationFailed, m.Path)
		}
		byPath[m.Path] = m
	}
	for _, rule := range requiredContainerMounts {
		att, ok := byPath[rule.path]
		if !ok {
			return fmt.Errorf("%w: missing mount attestation for %s", ErrTmpfsMountVerificationFailed, rule.path)
		}
		if att.Symlink {
			return fmt.Errorf("%w: %s must not be a symlink", ErrTmpfsMountVerificationFailed, rule.path)
		}
		if att.HasSubmount {
			return fmt.Errorf("%w: %s must not contain submounts", ErrTmpfsMountVerificationFailed, rule.path)
		}
		if att.UID != rule.uid || att.GID != rule.gid {
			return fmt.Errorf("%w: %s owner %d:%d does not match %d:%d",
				ErrTmpfsMountVerificationFailed, rule.path, att.UID, att.GID, rule.uid, rule.gid)
		}
		if att.Mode&0o7777 != rule.mode {
			return fmt.Errorf("%w: %s mode %#o does not match %#o",
				ErrTmpfsMountVerificationFailed, rule.path, att.Mode&0o7777, rule.mode)
		}
		fsType := strings.ToLower(strings.TrimSpace(att.FSType))
		if rule.expectTmpfs {
			if fsType != "tmpfs" {
				return fmt.Errorf("%w: %s must be tmpfs, got %q", ErrTmpfsMountVerificationFailed, rule.path, att.FSType)
			}
			if att.SizeBytes == 0 || att.SizeBytes > MaxTmpfsSizeBytes {
				return fmt.Errorf("%w: %s tmpfs size %d exceeds bounded limit %d",
					ErrTmpfsMountVerificationFailed, rule.path, att.SizeBytes, MaxTmpfsSizeBytes)
			}
			for _, reqFlag := range []string{"rw", "nosuid", "nodev", "noexec"} {
				if !slices.Contains(att.Flags, reqFlag) {
					return fmt.Errorf("%w: %s tmpfs missing flag %q", ErrTmpfsMountVerificationFailed, rule.path, reqFlag)
				}
			}
			for _, badFlag := range []string{"ro", "suid", "dev", "exec"} {
				if slices.Contains(att.Flags, badFlag) {
					return fmt.Errorf("%w: %s tmpfs contains forbidden flag %q", ErrTmpfsMountVerificationFailed, rule.path, badFlag)
				}
			}
		} else {
			if fsType == "" || fsType == "tmpfs" || fsType == "ramfs" {
				return fmt.Errorf("%w: %s control dir must be persistent non-tmpfs, got %q",
					ErrTmpfsMountVerificationFailed, rule.path, att.FSType)
			}
		}
	}
	return nil
}

type Driver struct {
	Profile    Profile
	HTTP       *http.Client
	Production bool
	Quarantine func(ctx context.Context) ([]string, error)
	Allow      []string
	stopGate   sandbox.AttemptGate
}

type Options struct {
	Production bool
	Quarantine func(ctx context.Context) ([]string, error)
	Allow      []string
}

var (
	_ sandbox.Driver                    = (*Driver)(nil)
	_ sandbox.DescriptorProvider        = (*Driver)(nil)
	_ sandbox.StopStateInspector        = (*Driver)(nil)
	_ sandbox.TokenDeliverer            = (*Driver)(nil)
	_ sandbox.EnsureTokenDriver         = (*Driver)(nil)
	_ sandbox.EphemeralAbsenceVerifier  = (*Driver)(nil)
	_ sandbox.DataKeeper                = (*Driver)(nil)
	_ sandbox.MigrationHandleDriver     = (*Driver)(nil)
	_ sandbox.HandleStateInspector      = (*Driver)(nil)
	_ sandbox.PlacementHandleDiscoverer = (*Driver)(nil)
)

func NewDriver(p Profile, httpClient *http.Client) *Driver {
	return NewDriverWithOptions(p, httpClient, Options{})
}

func NewDriverWithOptions(p Profile, httpClient *http.Client, opts Options) *Driver {
	p.Descriptor = p.Descriptor.Clone()
	return &Driver{
		Profile:    p,
		HTTP:       httpClient,
		Production: opts.Production,
		Quarantine: opts.Quarantine,
		Allow:      append([]string(nil), opts.Allow...),
	}
}

func Registrations(httpClient *http.Client) []sandbox.Registration {
	return RegistrationsWithOptions(httpClient, Options{})
}

func RegistrationsWithOptions(httpClient *http.Client, opts Options) []sandbox.Registration {
	out := make([]sandbox.Registration, 0, len(gpuProfiles))
	for _, p := range gpuProfiles {
		p.Descriptor = p.Descriptor.Clone()
		out = append(out, sandbox.Registration{
			Descriptor: p.Descriptor,
			Driver:     NewDriverWithOptions(p, httpClient, opts),
		})
	}
	return out
}

func (*Driver) SupportsMigrationHandles() bool { return true }
func (*Driver) KeepsData() bool                { return true }

func (d *Driver) Descriptor() domain.SandboxDriverDescriptor {
	return d.Profile.Descriptor.Clone()
}

func (d *Driver) Capabilities() provider.Capabilities {
	desc := d.Profile.Descriptor
	return provider.Capabilities{
		Persistence:                        desc.Persistence,
		Hibernate:                          desc.Hibernate,
		Access:                             provider.AccessInstanceTunnel,
		Egress:                             provider.EgressTunnel,
		Isolation:                          provider.IsolationProviderManaged,
		Hosting:                            domain.SandboxSaaS,
		UserIsolation:                      true,
		RuntimeTrack:                       string(desc.RuntimeTrack),
		IsBYOCVM:                           false,
		SupportsVerifiedCleanProof:         false,
		SupportsTrustedExternalWriteFreeze: false,
		SupportsOfflineTempCapture:         desc.SupportsOfflineTempCapture,
		ExternalOfflineExport:              false,
		HasRetainedBackendVolumes:          desc.HasRetainedBackendVolumes,
		SupportsAutomatedVolumePurge:       desc.SupportsAutomatedVolumePurge,
		BillingStopMode:                    desc.BillingStopMode,
		CustomImage:                        desc.DefaultCustomImage,
		Ephemeral:                          desc.SupportsEphemeral,
		EgressProfiles:                     []string{"default", "hermetic"},
	}
}

func (d *Driver) rest() restclient.Client {
	return restclient.Client{
		Driver:           d.Profile.Descriptor.Driver,
		DefaultEndpoint:  d.Profile.DefaultEndpoint,
		ResourcePath:     "/v1/containers",
		ResourceNoun:     "container",
		ErrMissing:       ErrContainerMissing,
		HTTP:             d.HTTP,
		Production:       d.Production,
		Quarantine:       d.Quarantine,
		SupportsKeepData: true,
	}
}

func (d *Driver) preCheck(ctx context.Context, t sandbox.Target) error {
	if err := d.rest().CheckAdmission(ctx); err != nil {
		return err
	}
	return restclient.ValidateTargetOptions(d.Profile.Descriptor, t)
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	return d.rest().Check(ctx, t, d.preCheck)
}

type NetworkPolicySpec struct {
	DefaultDeny          bool     `json:"default_deny"`
	AllowedPlatformAddrs []string `json:"allowed_platform_addrs,omitempty"`
	BlockedCIDRs         []string `json:"blocked_cidrs"`
}

type createContainerPayload struct {
	Name              string            `json:"name"`
	Driver            string            `json:"driver"`
	Image             string            `json:"image,omitempty"`
	GPUType           string            `json:"gpu_type"`
	VolumeID          string            `json:"volume_id,omitempty"`
	PersistentVolumes []string          `json:"persistent_volumes"`
	TmpfsMounts       []MountSpec       `json:"tmpfs_mounts"`
	NetworkPolicy     NetworkPolicySpec `json:"network_policy"`
	Env               map[string]string `json:"env,omitempty"`
	Options           map[string]string `json:"options,omitempty"`
	ExtraOpts         map[string]string `json:"extra_options,omitempty"`
	Ephemeral         bool              `json:"ephemeral,omitempty"`
	AttemptID         string            `json:"attempt_id,omitempty"`
	FenceSeq          uint64            `json:"fence_seq,omitempty"`
}

func (d *Driver) VerifyTmpfsMounts(ctx context.Context, t sandbox.Target, targetID string) error {
	var resp TmpfsVerificationResponse
	req := map[string]string{"script": VerifyTmpfsMountScript}
	c := d.rest()
	if _, err := c.DoJSON(ctx, t, http.MethodPost, c.ItemPath(targetID)+"/verify-tmpfs", req, &resp); err != nil {
		return fmt.Errorf("%s: %w: %w", d.Profile.Descriptor.Driver, ErrTmpfsMountVerificationFailed, err)
	}
	if err := ValidateTmpfsVerification(resp); err != nil {
		return fmt.Errorf("%s: %w", d.Profile.Descriptor.Driver, err)
	}
	return nil
}

func (d *Driver) ensureHandle(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) (string, error) {
	if err := d.preCheck(ctx, t); err != nil {
		return "", err
	}
	return d.rest().EnsureHandle(ctx, t, r, restclient.EnsureOptions{
		StrictExisting: true,
		CreatePayload: func(_ context.Context, t sandbox.Target, r provider.EnsureRequest) (any, []string, error) {
			env := maps.Clone(r.Env)
			delete(env, sandbox.TokenEnv)
			return createContainerPayload{
				Name:              r.Instance.ID,
				Driver:            d.Profile.Descriptor.Driver,
				Image:             r.Image,
				GPUType:           t.ExtraOptions[OptionGPUType],
				VolumeID:          t.ExtraOptions[OptionVolumeID],
				PersistentVolumes: []string{"/home/agent", "/workspace", oginit.DefaultControlDir},
				TmpfsMounts:       RequiredTmpfsSpecs(),
				NetworkPolicy: NetworkPolicySpec{
					DefaultDeny:          true,
					AllowedPlatformAddrs: sandbox.PlatformAddrs(env, d.Allow),
					BlockedCIDRs:         restclient.NetguardBlockedCIDRs(),
				},
				Env:       env,
				Options:   t.Options,
				ExtraOpts: t.ExtraOptions,
				Ephemeral: r.Instance.IsEphemeral(),
				AttemptID: r.AttemptID,
				FenceSeq:  r.FenceSeq,
			}, nil, nil
		},
		AfterEnsure: d.VerifyTmpfsMounts,
	})
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	_, err := d.ensureHandle(ctx, t, r)
	return err
}

func (d *Driver) EnsureWithToken(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, token string) error {
	handle, err := d.ensureHandle(ctx, t, r)
	if err != nil {
		return restclient.RedactSecretsError(err, t.APIKey, token)
	}
	if token == "" {
		return nil
	}
	return d.rest().DeliverBootstrapToken(ctx, t, handle, token)
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	if err := d.preCheck(ctx, t); err != nil {
		return restclient.RedactSecretsError(err, t.APIKey, token)
	}
	if token == "" {
		return errors.New(d.Profile.Descriptor.Driver + ": bootstrap token is empty")
	}
	handle, found, err := d.DiscoverHandle(ctx, t, inst)
	if err != nil {
		return restclient.RedactSecretsError(err, t.APIKey, token)
	}
	handle = strings.TrimSpace(handle)
	if !found || handle == "" {
		return restclient.RedactSecretsError(fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrContainerMissing, inst.ID), t.APIKey, token)
	}
	if err := d.VerifyTmpfsMounts(ctx, t, handle); err != nil {
		return restclient.RedactSecretsError(err, t.APIKey, token)
	}
	return d.rest().DeliverBootstrapToken(ctx, t, handle, token)
}

func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	return d.rest().Stop(ctx, t, r, &d.stopGate, restclient.StopOptions{})
}

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	return d.rest().Delete(ctx, t, r)
}

func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	return d.rest().IsStopped(ctx, t, inst)
}

func (d *Driver) DiscoverHandle(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	return d.rest().DiscoverHandle(ctx, t, inst)
}

func (d *Driver) InspectHandleState(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (sandbox.HandleState, error) {
	return d.rest().InspectHandleState(ctx, t, inst, providerHandle)
}

func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	return d.rest().VerifyEphemeralAbsent(ctx, t, inst, providerHandle)
}
