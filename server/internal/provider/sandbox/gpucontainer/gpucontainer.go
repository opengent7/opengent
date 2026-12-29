package gpucontainer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const (
	callTimeout       = 45 * time.Second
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

var gpuBlockedCIDRs = []string{
	"169.254.0.0/16",
	"100.64.0.0/10",
	"100.100.100.200/32",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"0.0.0.0/8",
	"fd00:ec2::254/128",
	"fd20:ce::254/128",
	"fe80::/10",
	"fc00::/7",
}

var (
	defaultHTTPClient   = &http.Client{Timeout: callTimeout, CheckRedirect: noRedirect}
	gpuProfilesByDriver map[string]Profile
)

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

func NewDriverWithPolicy(
	p Profile,
	httpClient *http.Client,
	production bool,
	quarantine func(ctx context.Context) ([]string, error),
) *Driver {
	return NewDriverWithOptions(p, httpClient, Options{
		Production: production,
		Quarantine: quarantine,
	})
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

func RegistrationsWithPolicy(
	httpClient *http.Client,
	production bool,
	quarantine func(ctx context.Context) ([]string, error),
) []sandbox.Registration {
	return RegistrationsWithOptions(httpClient, Options{
		Production: production,
		Quarantine: quarantine,
	})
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

func noRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func (d *Driver) client() *http.Client {
	if d.HTTP != nil {
		cp := *d.HTTP
		cp.CheckRedirect = noRedirect
		return &cp
	}
	return defaultHTTPClient
}

func (d *Driver) endpoint(t sandbox.Target) string {
	ep := strings.TrimRight(strings.TrimSpace(t.Endpoint), "/")
	if ep != "" {
		return ep
	}
	return d.Profile.DefaultEndpoint
}

func (d *Driver) checkAdmission(ctx context.Context) error {
	var quarantined []string
	if d.Quarantine != nil {
		var err error
		quarantined, err = d.Quarantine(ctx)
		if err != nil {
			return fmt.Errorf("load quarantined drivers policy: %w", err)
		}
	}
	return domain.RequireProductionSchedulable(d.Profile.Descriptor.Driver, d.Production, quarantined)
}

func (d *Driver) validateTargetOptions(t sandbox.Target) error {
	if err := domain.ValidateSandboxOptionsWithDescriptor(d.Profile.Descriptor, t.Options); err != nil {
		return err
	}
	return domain.ValidateSandboxExtraOptionsWithDescriptor(d.Profile.Descriptor, t.ExtraOptions)
}

func redactSecretsError(err error, apiKey string, extraSecrets []string) error {
	if err == nil {
		return nil
	}
	if len(extraSecrets) == 0 {
		return sandbox.RedactError(err, apiKey)
	}
	secrets := make([]string, 0, 1+len(extraSecrets))
	secrets = append(secrets, apiKey)
	secrets = append(secrets, extraSecrets...)
	return sandbox.RedactError(err, secrets...)
}

func (d *Driver) doJSON(ctx context.Context, t sandbox.Target, method, path string, body any, out any, extraSecrets ...string) (int, error) {
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var reqBody io.Reader
	var marshaled []byte
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, redactSecretsError(err, t.APIKey, extraSecrets)
		}
		marshaled = raw
		defer clear(marshaled)
		reqBody = bytes.NewReader(marshaled)
	}
	req, err := http.NewRequestWithContext(cctx, method, d.endpoint(t)+path, reqBody)
	if err != nil {
		return 0, redactSecretsError(err, t.APIKey, extraSecrets)
	}
	if t.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+t.APIKey)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return 0, redactSecretsError(err, t.APIKey, extraSecrets)
	}
	defer func() { _ = resp.Body.Close() }()
	if out == nil {
		if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20)); err != nil {
			return resp.StatusCode, redactSecretsError(err, t.APIKey, extraSecrets)
		}
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			return resp.StatusCode, redactSecretsError(fmt.Errorf("%s %s %s: status %d",
				d.Profile.Descriptor.Driver, method, path, resp.StatusCode), t.APIKey, extraSecrets)
		}
		return resp.StatusCode, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, redactSecretsError(err, t.APIKey, extraSecrets)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return resp.StatusCode, redactSecretsError(fmt.Errorf("%s %s %s: status %d",
			d.Profile.Descriptor.Driver, method, path, resp.StatusCode), t.APIKey, extraSecrets)
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, redactSecretsError(err, t.APIKey, extraSecrets)
		}
	}
	return resp.StatusCode, nil
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	if err := d.checkAdmission(ctx); err != nil {
		return provider.SandboxCheck{Reachable: false, Authorized: false, Error: err.Error()}
	}
	if err := d.validateTargetOptions(t); err != nil {
		return provider.SandboxCheck{Reachable: false, Authorized: false, Error: err.Error()}
	}
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/health", nil, nil)
	if err != nil {
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return provider.SandboxCheck{Reachable: true, Authorized: false, Error: err.Error()}
		}
		return provider.SandboxCheck{Reachable: false, Authorized: false, Error: err.Error()}
	}
	return provider.SandboxCheck{Reachable: true, Authorized: true}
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

type containerWire struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

func (d *Driver) VerifyTmpfsMounts(ctx context.Context, t sandbox.Target, targetID string) error {
	var resp TmpfsVerificationResponse
	req := map[string]string{"script": VerifyTmpfsMountScript}
	if _, err := d.doJSON(ctx, t, http.MethodPost, "/v1/containers/"+url.PathEscape(targetID)+"/verify-tmpfs", req, &resp); err != nil {
		return fmt.Errorf("%s: %w: %w", d.Profile.Descriptor.Driver, ErrTmpfsMountVerificationFailed, err)
	}
	if err := ValidateTmpfsVerification(resp); err != nil {
		return fmt.Errorf("%s: %w", d.Profile.Descriptor.Driver, err)
	}
	return nil
}

func (d *Driver) ensureByHandle(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, expectedHandle string) (string, error) {
	var existing containerWire
	status, getErr := d.doJSON(ctx, t, http.MethodGet, "/v1/containers/"+url.PathEscape(expectedHandle), nil, &existing)
	if status == http.StatusNotFound {
		return "", fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrContainerMissing, expectedHandle)
	}
	if getErr != nil {
		return "", getErr
	}
	obsID := strings.TrimSpace(existing.ID)
	if obsID == "" || obsID != expectedHandle {
		return "", fmt.Errorf("%s: container handle mismatch: got %q, want %q", d.Profile.Descriptor.Driver, obsID, expectedHandle)
	}
	switch strings.ToLower(strings.TrimSpace(existing.State)) {
	case "running":
		if r.OnCreatedHandle != nil {
			r.OnCreatedHandle(obsID)
		}
		if err := d.VerifyTmpfsMounts(ctx, t, expectedHandle); err != nil {
			return "", err
		}
		return obsID, nil
	case "stopped", "paused", "suspended", "exited":
		if _, serr := d.doJSON(ctx, t, http.MethodPost, "/v1/containers/"+url.PathEscape(expectedHandle)+"/start", nil, nil); serr != nil {
			return "", serr
		}
		var after containerWire
		if _, gerr := d.doJSON(ctx, t, http.MethodGet, "/v1/containers/"+url.PathEscape(expectedHandle), nil, &after); gerr != nil {
			return "", gerr
		}
		afterID := strings.TrimSpace(after.ID)
		if afterID == "" || afterID != expectedHandle {
			return "", fmt.Errorf("%s: container handle changed on start: got %q, want %q", d.Profile.Descriptor.Driver, afterID, expectedHandle)
		}
		if strings.ToLower(strings.TrimSpace(after.State)) != "running" {
			return "", fmt.Errorf("%s: container %s is not running after start (state=%q)", d.Profile.Descriptor.Driver, expectedHandle, after.State)
		}
		if r.OnCreatedHandle != nil {
			r.OnCreatedHandle(afterID)
		}
		if err := d.VerifyTmpfsMounts(ctx, t, expectedHandle); err != nil {
			return "", err
		}
		return afterID, nil
	default:
		return "", fmt.Errorf("%s: container %s is not running (state=%q)", d.Profile.Descriptor.Driver, expectedHandle, existing.State)
	}
}

func (d *Driver) ensureHandle(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) (string, error) {
	if err := d.checkAdmission(ctx); err != nil {
		return "", err
	}
	if err := d.validateTargetOptions(t); err != nil {
		return "", err
	}
	if expectedHandle := strings.TrimSpace(r.ExpectedProviderHandle); expectedHandle != "" {
		return d.ensureByHandle(ctx, t, r, expectedHandle)
	}
	var existing containerWire
	status, getErr := d.doJSON(ctx, t, http.MethodGet, "/v1/containers/"+url.PathEscape(r.Instance.ID), nil, &existing)
	if getErr == nil {
		handle := strings.TrimSpace(existing.ID)
		if handle == "" {
			return "", errors.New(d.Profile.Descriptor.Driver + ": existing container response missing id")
		}
		state := strings.ToLower(strings.TrimSpace(existing.State))
		switch state {
		case "running":
			if r.OnCreatedHandle != nil {
				r.OnCreatedHandle(handle)
			}
			if err := d.VerifyTmpfsMounts(ctx, t, handle); err != nil {
				return "", err
			}
			return handle, nil
		case "stopped", "paused", "suspended", "exited":
			if _, serr := d.doJSON(ctx, t, http.MethodPost, "/v1/containers/"+url.PathEscape(handle)+"/start", nil, nil); serr != nil {
				return "", serr
			}
			var after containerWire
			if _, gerr := d.doJSON(ctx, t, http.MethodGet, "/v1/containers/"+url.PathEscape(handle), nil, &after); gerr != nil {
				return "", gerr
			}
			afterID := strings.TrimSpace(after.ID)
			if afterID == "" || afterID != handle {
				return "", fmt.Errorf("%s: container handle changed on start: got %q, want %q", d.Profile.Descriptor.Driver, afterID, handle)
			}
			if strings.ToLower(strings.TrimSpace(after.State)) != "running" {
				return "", fmt.Errorf("%s: container %s is not running after start (state=%q)", d.Profile.Descriptor.Driver, handle, after.State)
			}
			if r.OnCreatedHandle != nil {
				r.OnCreatedHandle(afterID)
			}
			if err := d.VerifyTmpfsMounts(ctx, t, afterID); err != nil {
				return "", err
			}
			return afterID, nil
		default:
			return "", fmt.Errorf("%s: container %s is in non-startable state %q", d.Profile.Descriptor.Driver, handle, existing.State)
		}
	}
	if status != http.StatusNotFound {
		return "", getErr
	}
	if !r.AllowCreateData || r.InPlaceIdentityRepair {
		return "", fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrContainerMissing, r.Instance.ID)
	}
	env := maps.Clone(r.Env)
	delete(env, sandbox.TokenEnv)
	payload := createContainerPayload{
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
			BlockedCIDRs:         slices.Clone(gpuBlockedCIDRs),
		},
		Env:       env,
		Options:   t.Options,
		ExtraOpts: t.ExtraOptions,
		Ephemeral: r.Instance.IsEphemeral(),
		AttemptID: r.AttemptID,
		FenceSeq:  r.FenceSeq,
	}
	var out containerWire
	if _, err := d.doJSON(ctx, t, http.MethodPost, "/v1/containers", payload, &out); err != nil {
		return "", err
	}
	handle := strings.TrimSpace(out.ID)
	if handle == "" {
		return "", errors.New(d.Profile.Descriptor.Driver + ": create response missing container id")
	}
	if r.OnCreatedHandle != nil {
		r.OnCreatedHandle(handle)
	}
	if err := d.VerifyTmpfsMounts(ctx, t, handle); err != nil {
		return "", err
	}
	return handle, nil
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	_, err := d.ensureHandle(ctx, t, r)
	return err
}

func (d *Driver) EnsureWithToken(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, token string) error {
	handle, err := d.ensureHandle(ctx, t, r)
	if err != nil {
		return sandbox.RedactError(err, token)
	}
	if token == "" {
		return nil
	}
	return d.deliverTokenToHandle(ctx, t, handle, token)
}

func (d *Driver) deliverTokenToHandle(ctx context.Context, t sandbox.Target, targetID, token string) error {
	if token == "" {
		return errors.New(d.Profile.Descriptor.Driver + ": bootstrap token is empty")
	}
	body := map[string]string{"path": sandbox.TokenFile, "content": token}
	_, err := d.doJSON(ctx, t, http.MethodPost, "/v1/containers/"+url.PathEscape(targetID)+"/bootstrap-token", body, nil, token)
	return err
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	if err := d.checkAdmission(ctx); err != nil {
		return sandbox.RedactError(err, token)
	}
	if err := d.validateTargetOptions(t); err != nil {
		return sandbox.RedactError(err, token)
	}
	if token == "" {
		return errors.New(d.Profile.Descriptor.Driver + ": bootstrap token is empty")
	}
	handle, found, err := d.DiscoverHandle(ctx, t, inst)
	if err != nil {
		return sandbox.RedactError(err, token)
	}
	handle = strings.TrimSpace(handle)
	if !found || handle == "" {
		return sandbox.RedactError(fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrContainerMissing, inst.ID), token)
	}
	if err := d.VerifyTmpfsMounts(ctx, t, handle); err != nil {
		return sandbox.RedactError(err, token)
	}
	return d.deliverTokenToHandle(ctx, t, handle, token)
}

func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	targetID := strings.TrimSpace(r.ProviderHandle)
	if targetID == "" {
		targetID = r.Instance.ID
	}
	key := ""
	if r.AttemptID != "" {
		key = fmt.Sprintf("stop\x00%s\x00%s\x00%s\x00%d", t.ID, targetID, r.AttemptID, r.FenceSeq)
	}
	return d.stopGate.DoRetryOnError(ctx, key, func() error {
		status, err := d.doJSON(ctx, t, http.MethodPost, "/v1/containers/"+url.PathEscape(targetID)+"/stop", nil, nil)
		if status == http.StatusNotFound {
			if !r.AllowAbsent && strings.TrimSpace(r.ProviderHandle) != "" {
				return fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrContainerMissing, targetID)
			}
			return nil
		}
		return err
	})
}

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	suffix := ""
	if r.KeepData {
		suffix = "?keep_data=1"
	}
	if handle := strings.TrimSpace(r.ProviderHandle); handle != "" {
		status, err := d.doJSON(ctx, t, http.MethodDelete, "/v1/containers/"+url.PathEscape(handle)+suffix, nil, nil)
		if status == http.StatusNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		if status == http.StatusAccepted {
			absent, verr := d.VerifyEphemeralAbsent(ctx, t, r.Instance, handle)
			if verr != nil {
				return verr
			}
			if !absent {
				return fmt.Errorf("%s: container %s still present after delete accepted", d.Profile.Descriptor.Driver, handle)
			}
		}
		return nil
	}
	var existing containerWire
	gstatus, gerr := d.doJSON(ctx, t, http.MethodGet, "/v1/containers/"+url.PathEscape(r.Instance.ID), nil, &existing)
	if gstatus == http.StatusNotFound {
		return nil
	}
	if gerr != nil {
		return gerr
	}
	if discovered := strings.TrimSpace(existing.ID); discovered != "" {
		if r.OnDiscoveredHandle != nil {
			r.OnDiscoveredHandle(discovered)
			return fmt.Errorf("%w: %s", provider.ErrDiscoveredHandleRequiresPersist, discovered)
		}
		status, derr := d.doJSON(ctx, t, http.MethodDelete, "/v1/containers/"+url.PathEscape(discovered)+suffix, nil, nil)
		if status == http.StatusNotFound {
			return nil
		}
		if derr != nil {
			return derr
		}
		if status == http.StatusAccepted {
			absent, verr := d.VerifyEphemeralAbsent(ctx, t, r.Instance, discovered)
			if verr != nil {
				return verr
			}
			if !absent {
				return fmt.Errorf("%s: container %s still present after delete accepted", d.Profile.Descriptor.Driver, discovered)
			}
		}
		return nil
	}
	if r.OnDiscoveredHandle != nil {
		return errors.New(d.Profile.Descriptor.Driver + ": discovered container missing provider handle; refusing alias delete")
	}
	status, err := d.doJSON(ctx, t, http.MethodDelete, "/v1/containers/"+url.PathEscape(r.Instance.ID)+suffix, nil, nil)
	if status == http.StatusNotFound {
		return nil
	}
	return err
}

func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	var out containerWire
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/containers/"+url.PathEscape(inst.ID), nil, &out)
	if status == http.StatusNotFound {
		return true, true, nil
	}
	if err != nil {
		return false, false, err
	}
	switch strings.ToLower(strings.TrimSpace(out.State)) {
	case "stopped", "paused", "suspended", "terminated", "exited", "deleted":
		return true, true, nil
	case "running":
		return false, true, nil
	default:
		return false, false, nil
	}
}

func (d *Driver) DiscoverHandle(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	var out containerWire
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/containers/"+url.PathEscape(inst.ID), nil, &out)
	if status == http.StatusNotFound {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	switch strings.ToLower(strings.TrimSpace(out.State)) {
	case "deleted", "terminated", "destroyed":
		return "", false, nil
	}
	id := strings.TrimSpace(out.ID)
	if id == "" {
		return "", false, errors.New(d.Profile.Descriptor.Driver + ": discovered container response missing id")
	}
	return id, true, nil
}

func (d *Driver) InspectHandleState(ctx context.Context, t sandbox.Target, _ provider.Instance, providerHandle string) (sandbox.HandleState, error) {
	handle := strings.TrimSpace(providerHandle)
	if handle == "" {
		return sandbox.HandleStateUnknown, errors.New(d.Profile.Descriptor.Driver + ": provider handle is required to inspect state")
	}
	var out containerWire
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/containers/"+url.PathEscape(handle), nil, &out)
	if status == http.StatusNotFound {
		return sandbox.HandleStateAbsent, nil
	}
	if err != nil {
		return sandbox.HandleStateUnknown, err
	}
	obsID := strings.TrimSpace(out.ID)
	if obsID == "" || obsID != handle {
		return sandbox.HandleStateUnknown, fmt.Errorf("%s: container handle mismatch: got %q, want %q", d.Profile.Descriptor.Driver, obsID, handle)
	}
	switch strings.ToLower(strings.TrimSpace(out.State)) {
	case "running":
		return sandbox.HandleStateRunning, nil
	case "stopped", "paused", "suspended", "exited":
		return sandbox.HandleStateStopped, nil
	case "deleted", "terminated", "destroyed":
		return sandbox.HandleStateAbsent, nil
	case "starting", "provisioning", "pending", "creating", "stopping", "deleting", "terminating":
		return sandbox.HandleStateTransitioning, nil
	case "failed", "error":
		return sandbox.HandleStateFailed, nil
	default:
		return sandbox.HandleStateUnknown, nil
	}
}

func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	handle := strings.TrimSpace(providerHandle)
	lookupID := handle
	if lookupID == "" {
		lookupID = inst.ID
	}
	var out containerWire
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/containers/"+url.PathEscape(lookupID), nil, &out)
	if status == http.StatusNotFound {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if handle != "" {
		if obsID := strings.TrimSpace(out.ID); obsID != "" && obsID != handle {
			return false, fmt.Errorf("%s: container handle mismatch during absence verification: got %q, want %q", d.Profile.Descriptor.Driver, obsID, handle)
		}
	}
	switch strings.ToLower(strings.TrimSpace(out.State)) {
	case "deleted", "terminated", "destroyed":
		return true, nil
	default:
		return false, nil
	}
}
