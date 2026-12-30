package cloudvm

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/restclient"
)

const (
	OptionRegion                = "region"
	OptionProjectID             = "project_id"
	OptionZone                  = "zone"
	OptionSubscriptionID        = "subscription_id"
	OptionResourceGroup         = "resource_group"
	OptionInstanceType          = "instance_type"
	OptionTemplateImageID       = "template_image_id"
	OptionVPCID                 = "vpc_id"
	OptionSubnetID              = "subnet_id"
	OptionAllowAutoProvisionVMs = "allow_auto_provision_vms"
)

var (
	ErrVMMissing                        = errors.New("cloudvm instance missing")
	ErrEphemeralBYOCForbidden           = errors.New("EPHEMERAL_BYOC_VM_FORBIDDEN")
	ErrBYOCAutoProvisionBlocked         = errors.New("BYOC_AUTO_PROVISION_DISABLED")
	ErrAzureDeallocateRequired          = errors.New("AZURE_VM_DEALLOCATE_REQUIRED")
	ErrResidualBYOCResources            = errors.New("BYOC_RESIDUAL_RESOURCES_PRESENT")
	ErrInvalidAutoProvisionFlag         = errors.New("INVALID_ALLOW_AUTO_PROVISION_VMS")
	ErrHostKeyBindingMissing            = errors.New("HOST_KEY_BINDING_MISSING")
	ErrHostKeyBindingMismatch           = errors.New("HOST_KEY_BINDING_MISMATCH")
	ErrPlacementCreateReconcileRequired = errors.New("PLACEMENT_CREATE_RECONCILE_REQUIRED")
)

type Profile struct {
	Descriptor            domain.SandboxDriverDescriptor
	DefaultEndpoint       string
	StopAction            string
	RequireDeallocate     bool
	IdleSleepSavesCompute bool
}

func commonCloudVMOptions(extra ...domain.SandboxDriverOptionSpec) []domain.SandboxDriverOptionSpec {
	base := []domain.SandboxDriverOptionSpec{
		{
			Key:        OptionRegion,
			Label:      "Region",
			Storage:    domain.SandboxOptionStorageOptions,
			Required:   true,
			Addressing: true,
			Format:     "identifier",
			MaxLength:  64,
		},
		{
			Key:           OptionInstanceType,
			Label:         "Instance Type",
			Storage:       domain.SandboxOptionStorageExtraOptions,
			NonAddressing: true,
			Format:        "identifier",
			MaxLength:     64,
		},
		{
			Key:           OptionTemplateImageID,
			Label:         "Template Image ID",
			Storage:       domain.SandboxOptionStorageExtraOptions,
			NonAddressing: true,
			Format:        "identifier",
			MaxLength:     100,
		},
		{
			Key:        OptionVPCID,
			Label:      "VPC ID",
			Storage:    domain.SandboxOptionStorageExtraOptions,
			Addressing: true,
			Format:     "identifier",
			MaxLength:  64,
		},
		{
			Key:        OptionSubnetID,
			Label:      "Subnet ID",
			Storage:    domain.SandboxOptionStorageExtraOptions,
			Addressing: true,
			Format:     "identifier",
			MaxLength:  64,
		},
		{
			Key:           OptionAllowAutoProvisionVMs,
			Label:         "Allow Auto Provision VMs",
			Storage:       domain.SandboxOptionStorageExtraOptions,
			NonAddressing: true,
			Format:        "identifier",
			MaxLength:     8,
		},
	}
	return append(base, extra...)
}

func cloudVMDescriptor(driver, displayName, billingStopMode string, opts []domain.SandboxDriverOptionSpec) domain.SandboxDriverDescriptor {
	return domain.SandboxDriverDescriptor{
		Driver:                              driver,
		DisplayName:                         displayName,
		Hostings:                            []string{domain.SandboxSaaS},
		DefaultEgressModes:                  []string{provider.EgressTunnel},
		RequiresPublicEntry:                 true,
		SaaSRequiresHTTPS:                   true,
		SupportsEphemeral:                   false,
		DefaultCustomImage:                  false,
		Persistence:                         provider.PersistenceDisk,
		Hibernate:                           provider.HibernateStop,
		UserIsolation:                       true,
		RuntimeTrack:                        domain.RuntimeTrack2A,
		IsBYOCVM:                            true,
		SupportsVerifiedCleanProof:          false,
		SupportsTrustedExternalWriteFreeze:  false,
		SupportsOfflineTempCapture:          true,
		ExternalOfflineExport:               false,
		HasRetainedBackendVolumes:           true,
		SupportsAutomatedVolumePurge:        true,
		SupportsAtomicConditionalBYOCDelete: false,
		BillingStopMode:                     billingStopMode,
		OptionSpecs:                         opts,
	}
}

var cloudVMProfiles = []Profile{
	{
		Descriptor:            cloudVMDescriptor(domain.CloudVMDriverAliyunECS, "Alibaba Cloud ECS", domain.BillingStopDeallocatedStorageOnly, commonCloudVMOptions()),
		DefaultEndpoint:       "https://ecs.aliyuncs.com",
		StopAction:            "deallocate",
		IdleSleepSavesCompute: true,
	},
	{
		Descriptor:            cloudVMDescriptor(domain.CloudVMDriverTencentCVM, "Tencent Cloud CVM", domain.BillingStopDeallocatedStorageOnly, commonCloudVMOptions()),
		DefaultEndpoint:       "https://cvm.tencentcloudapi.com",
		StopAction:            "deallocate",
		IdleSleepSavesCompute: true,
	},
	{
		Descriptor:            cloudVMDescriptor(domain.CloudVMDriverVolcengineECS, "Volcengine ECS", domain.BillingStopDeallocatedStorageOnly, commonCloudVMOptions()),
		DefaultEndpoint:       "https://ecs.volcengineapi.com",
		StopAction:            "deallocate",
		IdleSleepSavesCompute: true,
	},
	{
		Descriptor: cloudVMDescriptor(domain.CloudVMDriverHuaweicloudECS, "Huawei Cloud ECS", domain.BillingStopDeallocatedStorageOnly, commonCloudVMOptions(
			domain.SandboxDriverOptionSpec{
				Key:        OptionProjectID,
				Label:      "Project ID",
				Storage:    domain.SandboxOptionStorageOptions,
				Addressing: true,
				Format:     "identifier",
				MaxLength:  64,
			},
		)),
		DefaultEndpoint:       "https://ecs.myhuaweicloud.com",
		StopAction:            "deallocate",
		IdleSleepSavesCompute: true,
	},
	{
		Descriptor:            cloudVMDescriptor(domain.CloudVMDriverAWSEC2, "AWS EC2", domain.BillingStopDeallocatedStorageOnly, commonCloudVMOptions()),
		DefaultEndpoint:       "https://ec2.amazonaws.com",
		StopAction:            "deallocate",
		IdleSleepSavesCompute: true,
	},
	{
		Descriptor: cloudVMDescriptor(domain.CloudVMDriverGCPGCE, "Google Compute Engine", domain.BillingStopDeallocatedStorageOnly, commonCloudVMOptions(
			domain.SandboxDriverOptionSpec{
				Key:        OptionProjectID,
				Label:      "Project ID",
				Storage:    domain.SandboxOptionStorageOptions,
				Required:   true,
				Addressing: true,
				Format:     "identifier",
				MaxLength:  64,
			},
			domain.SandboxDriverOptionSpec{
				Key:        OptionZone,
				Label:      "Zone",
				Storage:    domain.SandboxOptionStorageExtraOptions,
				Required:   true,
				Addressing: true,
				Format:     "identifier",
				MaxLength:  64,
			},
		)),
		DefaultEndpoint:       "https://compute.googleapis.com",
		StopAction:            "deallocate",
		IdleSleepSavesCompute: true,
	},
	{
		Descriptor: cloudVMDescriptor(domain.CloudVMDriverAzureVM, "Azure Virtual Machines", domain.BillingStopDeallocatedStorageOnly, commonCloudVMOptions(
			domain.SandboxDriverOptionSpec{
				Key:        OptionSubscriptionID,
				Label:      "Subscription ID",
				Storage:    domain.SandboxOptionStorageExtraOptions,
				Required:   true,
				Addressing: true,
				Format:     "identifier",
				MaxLength:  64,
			},
			domain.SandboxDriverOptionSpec{
				Key:        OptionResourceGroup,
				Label:      "Resource Group",
				Storage:    domain.SandboxOptionStorageExtraOptions,
				Required:   true,
				Addressing: true,
				Format:     "identifier",
				MaxLength:  64,
			},
		)),
		DefaultEndpoint:       "https://management.azure.com",
		StopAction:            "deallocate",
		RequireDeallocate:     true,
		IdleSleepSavesCompute: true,
	},
	{
		Descriptor:            cloudVMDescriptor(domain.CloudVMDriverHetzner, "Hetzner Cloud", domain.BillingStopPoweredOffFullRate, commonCloudVMOptions()),
		DefaultEndpoint:       "https://api.hetzner.cloud",
		StopAction:            "poweroff",
		IdleSleepSavesCompute: false,
	},
	{
		Descriptor:            cloudVMDescriptor(domain.CloudVMDriverDigitalOcean, "DigitalOcean Droplets", domain.BillingStopPoweredOffFullRate, commonCloudVMOptions()),
		DefaultEndpoint:       "https://api.digitalocean.com",
		StopAction:            "poweroff",
		IdleSleepSavesCompute: false,
	},
	{
		Descriptor:            cloudVMDescriptor(domain.CloudVMDriverVultr, "Vultr Compute", domain.BillingStopPoweredOffFullRate, commonCloudVMOptions()),
		DefaultEndpoint:       "https://api.vultr.com",
		StopAction:            "poweroff",
		IdleSleepSavesCompute: false,
	},
	{
		Descriptor:            cloudVMDescriptor(domain.CloudVMDriverLinode, "Akamai Linode", domain.BillingStopPoweredOffFullRate, commonCloudVMOptions()),
		DefaultEndpoint:       "https://api.linode.com",
		StopAction:            "poweroff",
		IdleSleepSavesCompute: false,
	},
}

var cloudVMProfilesByDriver map[string]Profile

func init() {
	cloudVMProfilesByDriver = make(map[string]Profile, len(cloudVMProfiles))
	for _, p := range cloudVMProfiles {
		cloudVMProfilesByDriver[p.Descriptor.Driver] = p
	}
}

func Profiles() []Profile {
	out := make([]Profile, len(cloudVMProfiles))
	for i, p := range cloudVMProfiles {
		p.Descriptor = p.Descriptor.Clone()
		out[i] = p
	}
	return out
}

func LookupProfile(driver string) (Profile, bool) {
	p, ok := cloudVMProfilesByDriver[driver]
	if !ok {
		return Profile{}, false
	}
	p.Descriptor = p.Descriptor.Clone()
	return p, true
}

type HostKeyBinding struct {
	PlacementID    string
	ProviderHandle string
	HostPubKey     string
	SSHAddr        string
	RunID          string
	Repair         bool
}

type HostKeyStore interface {
	SaveHostKeyBinding(ctx context.Context, t sandbox.Target, inst provider.Instance, binding HostKeyBinding) error
	LookupHostKeyBinding(ctx context.Context, t sandbox.Target, inst provider.Instance) (HostKeyBinding, bool, error)
	DeleteHostKeyBinding(ctx context.Context, t sandbox.Target, inst provider.Instance) error
}

type Driver struct {
	Profile               Profile
	HTTP                  *http.Client
	Production            bool
	Quarantine            func(ctx context.Context) ([]string, error)
	HostKeys              HostKeyStore
	TokenDropClientSigner ssh.Signer
	SSHDialContext        func(ctx context.Context, network, addr string) (net.Conn, error)
	Allow                 []string
	TokenDropAllowedCIDRs []string

	stopGate       sandbox.AttemptGate
	signerOnce     sync.Once
	fallbackSigner ssh.Signer
	signerErr      error
	localMu        sync.Mutex
	localKeys      map[string]HostKeyBinding
}

var (
	_ sandbox.Driver                    = (*Driver)(nil)
	_ sandbox.DescriptorProvider        = (*Driver)(nil)
	_ sandbox.StopStateInspector        = (*Driver)(nil)
	_ sandbox.TokenDeliverer            = (*Driver)(nil)
	_ sandbox.EphemeralAbsenceVerifier  = (*Driver)(nil)
	_ sandbox.DataKeeper                = (*Driver)(nil)
	_ sandbox.MigrationHandleDriver     = (*Driver)(nil)
	_ sandbox.HandleStateInspector      = (*Driver)(nil)
	_ sandbox.PlacementHandleDiscoverer = (*Driver)(nil)
)

type Options struct {
	Production            bool
	Quarantine            func(ctx context.Context) ([]string, error)
	HostKeys              HostKeyStore
	TokenDropClientSigner ssh.Signer
	Allow                 []string
	TokenDropAllowedCIDRs []string
}

func DeriveTokenDropClientSigner(seed []byte) (ssh.Signer, error) {
	if len(seed) < 16 {
		return nil, errors.New("tokendrop client signer seed must be at least 16 bytes")
	}
	mac := hmac.New(sha256.New, seed)
	_, _ = mac.Write([]byte("opengent/cloudvm/tokendrop-ssh-client/v1"))
	derived := mac.Sum(nil)
	defer clear(derived)
	priv := ed25519.NewKeyFromSeed(derived)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		clear(priv)
		return nil, fmt.Errorf("derive tokendrop client ssh signer: %w", err)
	}
	return signer, nil
}

func NewDriver(p Profile, httpClient *http.Client) *Driver {
	return NewDriverWithOptions(p, httpClient, Options{})
}

func NewDriverWithOptions(p Profile, httpClient *http.Client, opts Options) *Driver {
	p.Descriptor = p.Descriptor.Clone()
	return &Driver{
		Profile:               p,
		HTTP:                  httpClient,
		Production:            opts.Production,
		Quarantine:            opts.Quarantine,
		HostKeys:              opts.HostKeys,
		TokenDropClientSigner: opts.TokenDropClientSigner,
		Allow:                 append([]string(nil), opts.Allow...),
		TokenDropAllowedCIDRs: append([]string(nil), opts.TokenDropAllowedCIDRs...),
	}
}

func Registrations(httpClient *http.Client) []sandbox.Registration {
	return RegistrationsWithOptions(httpClient, Options{})
}

func RegistrationsWithOptions(httpClient *http.Client, opts Options) []sandbox.Registration {
	out := make([]sandbox.Registration, 0, len(cloudVMProfiles))
	for _, p := range cloudVMProfiles {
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
		Persistence:                         desc.Persistence,
		Hibernate:                           desc.Hibernate,
		Access:                              provider.AccessInstanceTunnel,
		Egress:                              provider.EgressTunnel,
		Isolation:                           provider.IsolationProviderManaged,
		Hosting:                             domain.SandboxSaaS,
		UserIsolation:                       true,
		RuntimeTrack:                        string(desc.RuntimeTrack),
		IsBYOCVM:                            desc.IsBYOCVM,
		SupportsVerifiedCleanProof:          false,
		SupportsTrustedExternalWriteFreeze:  false,
		SupportsOfflineTempCapture:          desc.SupportsOfflineTempCapture,
		ExternalOfflineExport:               false,
		HasRetainedBackendVolumes:           desc.HasRetainedBackendVolumes,
		SupportsAutomatedVolumePurge:        desc.SupportsAutomatedVolumePurge,
		SupportsAtomicConditionalBYOCDelete: desc.SupportsAtomicConditionalBYOCDelete,
		BillingStopMode:                     desc.BillingStopMode,
		CustomImage:                         false,
		Ephemeral:                           false,
		EgressProfiles:                      []string{"default", "hermetic"},
	}
}

func (d *Driver) rest() restclient.Client {
	return restclient.Client{
		Driver:           d.Profile.Descriptor.Driver,
		DefaultEndpoint:  d.Profile.DefaultEndpoint,
		ResourcePath:     "/v1/vms",
		ResourceNoun:     "vm",
		ErrMissing:       ErrVMMissing,
		HTTP:             d.HTTP,
		Production:       d.Production,
		Quarantine:       d.Quarantine,
		SupportsKeepData: true,
		IsStoppedState: func(state string) (bool, bool) {
			return isStoppedVMState(state, d.Profile.RequireDeallocate)
		},
		MapHandleState: func(state string) sandbox.HandleState {
			return mapVMHandleState(state, d.Profile.RequireDeallocate)
		},
	}
}

func (d *Driver) tokenDropClientSigner() (ssh.Signer, error) {
	if d.TokenDropClientSigner != nil {
		return d.TokenDropClientSigner, nil
	}
	d.signerOnce.Do(func() {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			d.signerErr = err
			return
		}
		signer, serr := ssh.NewSignerFromKey(priv)
		if serr != nil {
			clear(priv)
			d.signerErr = serr
			return
		}
		d.fallbackSigner = signer
	})
	return d.fallbackSigner, d.signerErr
}

func (d *Driver) validateTargetOptions(t sandbox.Target) error {
	if err := restclient.ValidateTargetOptions(d.Profile.Descriptor, t); err != nil {
		return err
	}
	if raw, ok := t.ExtraOptions[OptionAllowAutoProvisionVMs]; ok && raw != "true" && raw != "false" {
		return fmt.Errorf("%w: %q must be true or false", ErrInvalidAutoProvisionFlag, raw)
	}
	return nil
}

func (d *Driver) preCheck(ctx context.Context, t sandbox.Target) error {
	if err := d.rest().CheckAdmission(ctx); err != nil {
		return err
	}
	return d.validateTargetOptions(t)
}

func (d *Driver) bindingKey(t sandbox.Target, inst provider.Instance) string {
	return t.TenantID + "\x00" + t.ID + "\x00" + inst.ID
}

func (d *Driver) saveBinding(ctx context.Context, t sandbox.Target, inst provider.Instance, b HostKeyBinding) error {
	if d.HostKeys != nil {
		return d.HostKeys.SaveHostKeyBinding(ctx, t, inst, b)
	}
	placementID := strings.TrimSpace(b.PlacementID)
	if placementID == "" {
		return fmt.Errorf("%s: %w (placement_id is required to persist cloudvm host key binding)", d.Profile.Descriptor.Driver, ErrHostKeyBindingMissing)
	}
	b.PlacementID = placementID
	d.localMu.Lock()
	defer d.localMu.Unlock()
	if d.localKeys == nil {
		d.localKeys = map[string]HostKeyBinding{}
	}
	key := d.bindingKey(t, inst)
	if prev, ok := d.localKeys[key]; ok {
		if prev.PlacementID != "" && prev.PlacementID != placementID {
			return fmt.Errorf("%s: %w: expected placement %q, got %q", d.Profile.Descriptor.Driver, ErrHostKeyBindingMismatch, prev.PlacementID, placementID)
		}
		if prev.HostPubKey != "" && b.HostPubKey != "" && prev.HostPubKey != b.HostPubKey {
			return fmt.Errorf("%s: %w: host pubkey already bound on placement %q", d.Profile.Descriptor.Driver, ErrHostKeyBindingMismatch, placementID)
		}
		if prev.ProviderHandle != "" && b.ProviderHandle != "" && prev.ProviderHandle != b.ProviderHandle {
			return fmt.Errorf("%s: %w: provider handle already bound on placement %q", d.Profile.Descriptor.Driver, ErrHostKeyBindingMismatch, placementID)
		}
		if b.HostPubKey == "" {
			b.HostPubKey = prev.HostPubKey
		}
		if b.ProviderHandle == "" {
			b.ProviderHandle = prev.ProviderHandle
		}
	}
	d.localKeys[key] = b
	return nil
}

func (d *Driver) lookupBinding(ctx context.Context, t sandbox.Target, inst provider.Instance) (HostKeyBinding, bool, error) {
	if d.HostKeys != nil {
		return d.HostKeys.LookupHostKeyBinding(ctx, t, inst)
	}
	d.localMu.Lock()
	defer d.localMu.Unlock()
	b, ok := d.localKeys[d.bindingKey(t, inst)]
	return b, ok, nil
}

func (d *Driver) deleteBinding(ctx context.Context, t sandbox.Target, inst provider.Instance) error {
	if d.HostKeys != nil {
		return d.HostKeys.DeleteHostKeyBinding(ctx, t, inst)
	}
	d.localMu.Lock()
	defer d.localMu.Unlock()
	delete(d.localKeys, d.bindingKey(t, inst))
	return nil
}

func (d *Driver) requireBoundHostKey(ctx context.Context, t sandbox.Target, inst provider.Instance) (HostKeyBinding, error) {
	b, ok, err := d.lookupBinding(ctx, t, inst)
	if err != nil {
		return HostKeyBinding{}, fmt.Errorf("%s: lookup host key binding: %w", d.Profile.Descriptor.Driver, err)
	}
	if !ok || strings.TrimSpace(b.PlacementID) == "" {
		return HostKeyBinding{}, fmt.Errorf("%s: %w (existing vm requires pre-bound placement)", d.Profile.Descriptor.Driver, ErrHostKeyBindingMissing)
	}
	if strings.TrimSpace(b.HostPubKey) == "" {
		return HostKeyBinding{}, fmt.Errorf("%s: %w (placement %q has empty expected ssh host pubkey)", d.Profile.Descriptor.Driver, ErrSSHHostKeyMissing, b.PlacementID)
	}
	if _, perr := ParseExpectedSSHHostPubKey(b.HostPubKey); perr != nil {
		return HostKeyBinding{}, fmt.Errorf("%s: %w (placement %q invalid expected ssh host pubkey: %w)", d.Profile.Descriptor.Driver, ErrSSHHostKeyMissing, b.PlacementID, perr)
	}
	return b, nil
}

func (d *Driver) updateBindingAddrAndRun(ctx context.Context, t sandbox.Target, inst provider.Instance, expectedPlacementID, providerHandle, sshAddr, runID string, repair bool) error {
	expectedPlacementID = strings.TrimSpace(expectedPlacementID)
	if expectedPlacementID == "" {
		return fmt.Errorf("%s: %w (expected placement id is required for lifecycle update)", d.Profile.Descriptor.Driver, ErrHostKeyBindingMissing)
	}
	b, ok, err := d.lookupBinding(ctx, t, inst)
	if err != nil {
		return fmt.Errorf("%s: lookup host key binding for update: %w", d.Profile.Descriptor.Driver, err)
	}
	if !ok || strings.TrimSpace(b.PlacementID) == "" {
		return fmt.Errorf("%s: %w (binding absent during lifecycle update)", d.Profile.Descriptor.Driver, ErrHostKeyBindingMissing)
	}
	if b.PlacementID != expectedPlacementID {
		return fmt.Errorf("%s: %w: expected placement %q, got %q", d.Profile.Descriptor.Driver, ErrHostKeyBindingMismatch, expectedPlacementID, b.PlacementID)
	}
	if strings.TrimSpace(b.HostPubKey) == "" {
		return fmt.Errorf("%s: %w (placement %q missing expected ssh host pubkey)", d.Profile.Descriptor.Driver, ErrSSHHostKeyMissing, b.PlacementID)
	}
	if _, perr := ParseExpectedSSHHostPubKey(b.HostPubKey); perr != nil {
		return fmt.Errorf("%s: %w (placement %q invalid expected ssh host pubkey: %w)", d.Profile.Descriptor.Driver, ErrSSHHostKeyMissing, b.PlacementID, perr)
	}
	changed := false
	if h := strings.TrimSpace(providerHandle); h != "" {
		if b.ProviderHandle != "" && b.ProviderHandle != h {
			return fmt.Errorf("%s: %w: expected provider handle %q, got %q", d.Profile.Descriptor.Driver, ErrHostKeyBindingMismatch, b.ProviderHandle, h)
		}
		if b.ProviderHandle != h {
			b.ProviderHandle = h
			changed = true
		}
	}
	if addr := strings.TrimSpace(sshAddr); addr != "" && b.SSHAddr != addr {
		b.SSHAddr = addr
		changed = true
	}
	if r := strings.TrimSpace(runID); r != "" && b.RunID != r {
		b.RunID = r
		changed = true
	}
	if b.Repair != repair {
		b.Repair = repair
		changed = true
	}
	if !changed {
		return nil
	}
	if err := d.saveBinding(ctx, t, inst, b); err != nil {
		return fmt.Errorf("%s: persist host key binding update: %w", d.Profile.Descriptor.Driver, err)
	}
	return nil
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	return d.rest().Check(ctx, t, d.preCheck)
}

type vmEgressPolicy struct {
	DefaultDeny          bool     `json:"default_deny"`
	AllowedPlatformAddrs []string `json:"allowed_platform_addrs,omitempty"`
	BlockedCIDRs         []string `json:"blocked_cidrs"`
}

type createVMPayload struct {
	Name                   string            `json:"name"`
	Driver                 string            `json:"driver"`
	Region                 string            `json:"region"`
	BillingStopMode        string            `json:"billing_stop_mode"`
	IMDSDisabled           bool              `json:"imds_disabled"`
	ControlDir             string            `json:"control_dir"`
	ExpectedSSHHostPubKey  string            `json:"expected_ssh_host_pubkey"`
	NoCloudMetaDataBase64  string            `json:"nocloud_meta_data_b64"`
	NoCloudUserDataBase64  string            `json:"nocloud_user_data_b64"`
	EgressPolicy           vmEgressPolicy    `json:"egress_policy"`
	TokenDropAllowedCIDRs  []string          `json:"tokendrop_allowed_cidrs,omitempty"`
	Options                map[string]string `json:"options,omitempty"`
	ExtraOpts              map[string]string `json:"extra_options,omitempty"`
	AttemptID              string            `json:"attempt_id,omitempty"`
	FenceSeq               uint64            `json:"fence_seq,omitempty"`
	CPUMillis              int64             `json:"cpu_millis,omitempty"`
	MemoryBytes            int64             `json:"memory_bytes,omitempty"`
	DiskBytes              int64             `json:"disk_bytes,omitempty"`
	PersistentControlMount bool              `json:"persistent_control_mount"`
}

type vmWire struct {
	ID            string   `json:"id"`
	State         string   `json:"state"`
	SSHAddr       string   `json:"ssh_addr,omitempty"`
	AttachedDisks []string `json:"attached_disks,omitempty"`
}

type diskWire struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

func isStoppedVMState(state string, requireDeallocate bool) (stopped, known bool) {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "deallocated", "stopped_deallocated", "terminated", "deleted", "destroyed":
		return true, true
	case "stopped", "powered_off", "off", "halted":
		if requireDeallocate {
			return false, true
		}
		return true, true
	case "running":
		return false, true
	default:
		return false, false
	}
}

func isStartableVMState(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "stopped", "deallocated", "stopped_deallocated", "powered_off", "off", "halted":
		return true
	default:
		return false
	}
}

func mapVMHandleState(state string, requireDeallocate bool) sandbox.HandleState {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "running":
		return sandbox.HandleStateRunning
	case "deallocated", "stopped_deallocated":
		return sandbox.HandleStateStopped
	case "stopped", "powered_off", "off", "halted":
		if requireDeallocate {
			return sandbox.HandleStateTransitioning
		}
		return sandbox.HandleStateStopped
	case "deleted", "terminated", "destroyed":
		return sandbox.HandleStateAbsent
	case "starting", "provisioning", "pending", "creating", "stopping", "deallocating", "deleting", "terminating":
		return sandbox.HandleStateTransitioning
	case "failed", "error":
		return sandbox.HandleStateFailed
	default:
		return sandbox.HandleStateUnknown
	}
}

func (d *Driver) activateExistingVM(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, handle string, existing vmWire, initialBinding HostKeyBinding) error {
	c := d.rest()
	state := strings.ToLower(strings.TrimSpace(existing.State))
	switch {
	case state == "running":
		if err := d.updateBindingAddrAndRun(ctx, t, r.Instance, initialBinding.PlacementID, handle, existing.SSHAddr, r.AttemptID, r.InPlaceIdentityRepair); err != nil {
			return err
		}
		if r.OnCreatedHandle != nil {
			r.OnCreatedHandle(handle)
		}
		return nil
	case isStartableVMState(state):
		if _, serr := c.DoJSON(ctx, t, http.MethodPost, c.ItemPath(handle)+"/start", nil, nil); serr != nil {
			return serr
		}
		var after vmWire
		if _, gerr := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(handle), nil, &after); gerr != nil {
			return gerr
		}
		afterID := strings.TrimSpace(after.ID)
		if afterID == "" || afterID != handle {
			return fmt.Errorf("%s: vm handle changed on start: got %q, want %q", d.Profile.Descriptor.Driver, afterID, handle)
		}
		if strings.ToLower(strings.TrimSpace(after.State)) != "running" {
			return fmt.Errorf("%s: vm %s is not running after start (state=%q)", d.Profile.Descriptor.Driver, handle, after.State)
		}
		if err := d.updateBindingAddrAndRun(ctx, t, r.Instance, initialBinding.PlacementID, afterID, after.SSHAddr, r.AttemptID, r.InPlaceIdentityRepair); err != nil {
			return err
		}
		if r.OnCreatedHandle != nil {
			r.OnCreatedHandle(afterID)
		}
		return nil
	default:
		return fmt.Errorf("%s: vm %s is in non-startable state %q", d.Profile.Descriptor.Driver, handle, existing.State)
	}
}

func (d *Driver) ensureByHandle(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, expectedHandle string) error {
	initialBinding, err := d.requireBoundHostKey(ctx, t, r.Instance)
	if err != nil {
		return err
	}
	if initialBinding.ProviderHandle != "" && initialBinding.ProviderHandle != expectedHandle {
		return fmt.Errorf("%s: %w: expected provider handle %q, got %q", d.Profile.Descriptor.Driver, ErrHostKeyBindingMismatch, initialBinding.ProviderHandle, expectedHandle)
	}
	var existing vmWire
	c := d.rest()
	status, getErr := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(expectedHandle), nil, &existing)
	if status == http.StatusNotFound {
		return fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrVMMissing, expectedHandle)
	}
	if getErr != nil {
		return getErr
	}
	obsID := strings.TrimSpace(existing.ID)
	if obsID == "" || obsID != expectedHandle {
		return fmt.Errorf("%s: vm handle mismatch: got %q, want %q", d.Profile.Descriptor.Driver, obsID, expectedHandle)
	}
	return d.activateExistingVM(ctx, t, r, obsID, existing, initialBinding)
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	if err := d.preCheck(ctx, t); err != nil {
		return err
	}
	if r.Instance.IsEphemeral() {
		return fmt.Errorf("%s: %w", d.Profile.Descriptor.Driver, ErrEphemeralBYOCForbidden)
	}
	if expectedHandle := strings.TrimSpace(r.ExpectedProviderHandle); expectedHandle != "" {
		return d.ensureByHandle(ctx, t, r, expectedHandle)
	}

	var existing vmWire
	c := d.rest()
	status, getErr := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(r.Instance.ID), nil, &existing)
	if getErr == nil {
		handle := strings.TrimSpace(existing.ID)
		if handle == "" {
			return errors.New(d.Profile.Descriptor.Driver + ": existing vm response missing id")
		}
		initialBinding, err := d.requireBoundHostKey(ctx, t, r.Instance)
		if err != nil {
			return err
		}
		if initialBinding.ProviderHandle != "" && initialBinding.ProviderHandle != handle {
			return fmt.Errorf("%s: %w: expected provider handle %q, got %q", d.Profile.Descriptor.Driver, ErrHostKeyBindingMismatch, initialBinding.ProviderHandle, handle)
		}
		return d.activateExistingVM(ctx, t, r, handle, existing, initialBinding)
	}
	if status != http.StatusNotFound {
		return getErr
	}
	if !r.AllowCreateData || r.InPlaceIdentityRepair {
		return fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrVMMissing, r.Instance.ID)
	}
	if t.ExtraOptions[OptionAllowAutoProvisionVMs] != "true" {
		return fmt.Errorf("%s: %w: set extra_options.%s=true to authorize BYOC VM provisioning (D-149)",
			d.Profile.Descriptor.Driver, ErrBYOCAutoProvisionBlocked, OptionAllowAutoProvisionVMs)
	}

	placementID := ""
	if existingBinding, found, berr := d.lookupBinding(ctx, t, r.Instance); berr != nil {
		return fmt.Errorf("%s: lookup placement host key binding: %w", d.Profile.Descriptor.Driver, berr)
	} else if found {
		if strings.TrimSpace(existingBinding.HostPubKey) != "" || strings.TrimSpace(existingBinding.ProviderHandle) != "" {
			return fmt.Errorf("%s: %w (placement %q already bound host key or handle without running vm; reconcile physical absence and allocate a new placement before retrying create)",
				d.Profile.Descriptor.Driver, ErrPlacementCreateReconcileRequired, existingBinding.PlacementID)
		}
		placementID = strings.TrimSpace(existingBinding.PlacementID)
	}
	if placementID == "" {
		placementID = "plm_" + r.Instance.ID
		if r.AttemptID != "" {
			cleanAttempt := strings.NewReplacer(":", "_", "/", "_", " ", "_").Replace(r.AttemptID)
			placementID = "plm_" + cleanAttempt
		}
	}

	hostKey, err := GeneratePlacementHostKey()
	if err != nil {
		return err
	}
	defer hostKey.Zero()

	clientSigner, err := d.tokenDropClientSigner()
	if err != nil {
		return fmt.Errorf("%s: prepare tokendrop client signer: %w", d.Profile.Descriptor.Driver, err)
	}
	clientAuthKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(clientSigner.PublicKey())))

	env := maps.Clone(r.Env)
	delete(env, sandbox.TokenEnv)

	platformAllow := sandbox.PlatformAddrs(env, d.Allow)
	seed, err := BuildNoCloudSeed(NoCloudSeedConfig{
		InstanceID:            r.Instance.ID,
		PlacementID:           placementID,
		HostKey:               hostKey,
		ClientAuthorizedKey:   clientAuthKey,
		PlatformAllowAddrs:    platformAllow,
		TokenDropAllowedCIDRs: d.TokenDropAllowedCIDRs,
		Env:                   env,
	})
	if err != nil {
		return fmt.Errorf("%s: build nocloud seed: %w", d.Profile.Descriptor.Driver, err)
	}
	defer seed.Zero()

	runID := r.AttemptID
	if runID == "" {
		runID = "boot-" + r.Instance.ID
	}
	if err := d.saveBinding(ctx, t, r.Instance, HostKeyBinding{
		PlacementID: placementID,
		HostPubKey:  hostKey.PublicKeyAuthorized,
		RunID:       runID,
	}); err != nil {
		return fmt.Errorf("%s: persist expected ssh host pubkey: %w", d.Profile.Descriptor.Driver, err)
	}

	payload := createVMPayload{
		Name:                  r.Instance.ID,
		Driver:                d.Profile.Descriptor.Driver,
		Region:                t.Options[OptionRegion],
		BillingStopMode:       d.Profile.Descriptor.BillingStopMode,
		IMDSDisabled:          true,
		ControlDir:            oginit.DefaultControlDir,
		ExpectedSSHHostPubKey: hostKey.PublicKeyAuthorized,
		NoCloudMetaDataBase64: base64.StdEncoding.EncodeToString(seed.MetaData),
		NoCloudUserDataBase64: base64.StdEncoding.EncodeToString(seed.UserData),
		EgressPolicy: vmEgressPolicy{
			DefaultDeny:          true,
			AllowedPlatformAddrs: platformAllow,
			BlockedCIDRs:         NetguardBlockedCIDRs(),
		},
		TokenDropAllowedCIDRs:  append([]string(nil), d.TokenDropAllowedCIDRs...),
		Options:                t.Options,
		ExtraOpts:              t.ExtraOptions,
		AttemptID:              r.AttemptID,
		FenceSeq:               r.FenceSeq,
		CPUMillis:              r.Resources.CPUMillis,
		MemoryBytes:            r.Resources.MemoryBytes,
		DiskBytes:              r.Resources.DiskBytes,
		PersistentControlMount: true,
	}
	var out vmWire
	privB64 := base64.StdEncoding.EncodeToString(hostKey.PrivateKeyPEM())
	if _, err := c.DoJSON(ctx, t, http.MethodPost, c.ResourcePath, payload, &out, string(hostKey.PrivateKeyPEM()), privB64, payload.NoCloudUserDataBase64); err != nil {
		return err
	}
	handle := strings.TrimSpace(out.ID)
	if handle == "" {
		return errors.New(d.Profile.Descriptor.Driver + ": create response missing vm id")
	}
	if err := d.updateBindingAddrAndRun(ctx, t, r.Instance, placementID, handle, out.SSHAddr, runID, false); err != nil {
		return err
	}
	if r.OnCreatedHandle != nil {
		r.OnCreatedHandle(handle)
	}
	return nil
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) (retErr error) {
	if err := d.preCheck(ctx, t); err != nil {
		return restclient.RedactSecretsError(err, t.APIKey, token)
	}
	if token == "" {
		return errors.New(d.Profile.Descriptor.Driver + ": bootstrap token is empty")
	}
	for _, cidr := range d.TokenDropAllowedCIDRs {
		if err := ValidateTokenDropAllowedCIDR(cidr); err != nil {
			return restclient.RedactSecretsError(err, t.APIKey, token)
		}
	}
	binding, ok, err := d.lookupBinding(ctx, t, inst)
	if err != nil {
		return restclient.RedactSecretsError(fmt.Errorf("%s: lookup ssh host key binding: %w", d.Profile.Descriptor.Driver, err), t.APIKey, token)
	}
	if !ok || strings.TrimSpace(binding.HostPubKey) == "" {
		return fmt.Errorf("%s: %w (zero-TOFU policy forbids dialing without pre-bound placement key)", d.Profile.Descriptor.Driver, ErrSSHHostKeyMissing)
	}
	if _, perr := ParseExpectedSSHHostPubKey(binding.HostPubKey); perr != nil {
		return fmt.Errorf("%s: %w (invalid pre-bound placement key: %w)", d.Profile.Descriptor.Driver, ErrSSHHostKeyMissing, perr)
	}
	placementID := strings.TrimSpace(binding.PlacementID)
	if placementID == "" {
		return fmt.Errorf("%s: %w (placement_id missing on host key binding)", d.Profile.Descriptor.Driver, ErrHostKeyBindingMissing)
	}
	targetID := strings.TrimSpace(binding.ProviderHandle)
	if targetID == "" {
		targetID = inst.ID
	}
	c := d.rest()
	sshAddr := strings.TrimSpace(binding.SSHAddr)
	if sshAddr == "" {
		var cur vmWire
		if _, gerr := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(targetID), nil, &cur, token); gerr != nil {
			return gerr
		}
		sshAddr = strings.TrimSpace(cur.SSHAddr)
		if sshAddr != "" {
			if uerr := d.updateBindingAddrAndRun(ctx, t, inst, placementID, strings.TrimSpace(cur.ID), sshAddr, binding.RunID, binding.Repair); uerr != nil {
				return restclient.RedactSecretsError(uerr, t.APIKey, token)
			}
			if curID := strings.TrimSpace(cur.ID); curID != "" {
				targetID = curID
			}
		}
	}
	if sshAddr == "" {
		return fmt.Errorf("%s: vm %s has no ssh address for tokendrop delivery", d.Profile.Descriptor.Driver, inst.ID)
	}
	signer, err := d.tokenDropClientSigner()
	if err != nil {
		return restclient.RedactSecretsError(fmt.Errorf("%s: tokendrop client signer: %w", d.Profile.Descriptor.Driver, err), t.APIKey, token)
	}
	runID := binding.RunID
	if runID == "" {
		runID = "boot-" + inst.ID
	}
	if len(d.TokenDropAllowedCIDRs) > 0 {
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if _, cerr := c.DoJSON(closeCtx, t, http.MethodPost, c.ItemPath(targetID)+"/tokendrop-window/close", nil, nil, token); cerr != nil {
				closeErr := fmt.Errorf("%s: close tokendrop security window: %w", d.Profile.Descriptor.Driver, cerr)
				if retErr == nil {
					retErr = closeErr
				} else {
					retErr = errors.Join(retErr, closeErr)
				}
			}
		}()
		openBody := map[string]any{"allowed_cidrs": d.TokenDropAllowedCIDRs}
		if _, oerr := c.DoJSON(ctx, t, http.MethodPost, c.ItemPath(targetID)+"/tokendrop-window/open", openBody, nil, token); oerr != nil {
			return fmt.Errorf("%s: open tokendrop security window: %w", d.Profile.Descriptor.Driver, oerr)
		}
	}
	return DeliverTokenOverSSH(ctx, TokenDropSSHRequest{
		Address:            sshAddr,
		ExpectedHostPubKey: binding.HostPubKey,
		ClientSigner:       signer,
		Frame: oginit.TokenDropFrame{
			Version:     oginit.TokenDropProtocolVersion,
			InstanceID:  inst.ID,
			PlacementID: placementID,
			RunID:       runID,
			Repair:      binding.Repair,
			Token:       token,
		},
		DialContext: d.SSHDialContext,
	})
}

func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	action := d.Profile.StopAction
	if action == "" {
		action = "deallocate"
	}
	c := d.rest()
	opts := restclient.StopOptions{Actions: []string{action}}
	if d.Profile.RequireDeallocate {
		opts.AfterStop = func(ctx context.Context, t sandbox.Target, targetID string) error {
			var after vmWire
			gstatus, gerr := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(targetID), nil, &after)
			if gstatus == http.StatusNotFound {
				return nil
			}
			if gerr != nil {
				return gerr
			}
			if stopped, known := isStoppedVMState(after.State, true); !known || !stopped {
				return fmt.Errorf("%s: %w: observed state %q after %s", d.Profile.Descriptor.Driver, ErrAzureDeallocateRequired, after.State, action)
			}
			return nil
		}
	}
	return c.Stop(ctx, t, r, &d.stopGate, opts)
}

func (d *Driver) deleteByHandle(ctx context.Context, t sandbox.Target, r provider.DeleteRequest, handle, suffix string) error {
	c := d.rest()
	status, err := c.DoJSON(ctx, t, http.MethodDelete, c.ItemPath(handle)+suffix, nil, nil)
	if status != http.StatusNotFound && err != nil {
		return err
	}
	if !r.KeepData {
		absent, verr := d.VerifyEphemeralAbsent(ctx, t, r.Instance, handle)
		if verr != nil {
			return verr
		}
		if !absent {
			return fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrResidualBYOCResources, handle)
		}
		_ = d.deleteBinding(ctx, t, r.Instance)
	}
	return nil
}

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	suffix := "?delete_disks=1"
	if r.KeepData {
		suffix = "?keep_data=1"
	}
	if handle := strings.TrimSpace(r.ProviderHandle); handle != "" {
		return d.deleteByHandle(ctx, t, r, handle, suffix)
	}

	b, hasBinding, berr := d.lookupBinding(ctx, t, r.Instance)
	if berr != nil {
		return fmt.Errorf("%s: lookup host key binding for delete: %w", d.Profile.Descriptor.Driver, berr)
	}
	boundHandle := ""
	if hasBinding {
		boundHandle = strings.TrimSpace(b.ProviderHandle)
	}
	c := d.rest()
	if boundHandle != "" {
		if r.OnDiscoveredHandle != nil {
			var boundVM vmWire
			bstatus, bgerr := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(boundHandle), nil, &boundVM)
			if bstatus == http.StatusNotFound {
				if !r.KeepData {
					absent, verr := d.VerifyEphemeralAbsent(ctx, t, r.Instance, boundHandle)
					if verr != nil {
						return verr
					}
					if !absent {
						return fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrResidualBYOCResources, boundHandle)
					}
					_ = d.deleteBinding(ctx, t, r.Instance)
				}
				return nil
			}
			if bgerr != nil {
				return bgerr
			}
			r.OnDiscoveredHandle(boundHandle)
			return fmt.Errorf("%w: %s", provider.ErrDiscoveredHandleRequiresPersist, boundHandle)
		}
		return d.deleteByHandle(ctx, t, r, boundHandle, suffix)
	}

	var existing vmWire
	gstatus, gerr := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(r.Instance.ID), nil, &existing)
	if gstatus == http.StatusNotFound {
		if !r.KeepData {
			absent, verr := d.VerifyEphemeralAbsent(ctx, t, r.Instance, "")
			if verr != nil {
				return verr
			}
			if !absent {
				return fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrResidualBYOCResources, r.Instance.ID)
			}
			_ = d.deleteBinding(ctx, t, r.Instance)
		}
		return nil
	}
	if gerr != nil {
		return gerr
	}
	discovered := strings.TrimSpace(existing.ID)
	if discovered == "" {
		return errors.New(d.Profile.Descriptor.Driver + ": discovered vm missing provider handle; refusing alias delete")
	}
	if r.OnDiscoveredHandle != nil {
		r.OnDiscoveredHandle(discovered)
		return fmt.Errorf("%w: %s", provider.ErrDiscoveredHandleRequiresPersist, discovered)
	}
	return d.deleteByHandle(ctx, t, r, discovered, suffix)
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

func (d *Driver) verifyDisksAbsent(ctx context.Context, t sandbox.Target, lookupID string) (bool, error) {
	c := d.rest()
	status, raw, err := c.DoJSONRaw(ctx, t, http.MethodGet, c.ItemPath(lookupID)+"/disks", nil)
	if err != nil {
		return false, fmt.Errorf("%s: verify disks absent for %s: %w", d.Profile.Descriptor.Driver, lookupID, err)
	}
	defer clear(raw)
	if status != http.StatusOK {
		return false, fmt.Errorf("%s: verify disks absent for %s: expected status 200, got %d", d.Profile.Descriptor.Driver, lookupID, status)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false, fmt.Errorf("%s: verify disks absent for %s: empty response body", d.Profile.Descriptor.Driver, lookupID)
	}
	var resp struct {
		Disks *[]diskWire `json:"disks"`
	}
	if err := json.Unmarshal(trimmed, &resp); err != nil {
		return false, restclient.RedactSecretsError(fmt.Errorf("%s: verify disks absent for %s: decode response: %w", d.Profile.Descriptor.Driver, lookupID, err), t.APIKey)
	}
	if resp.Disks == nil {
		return false, fmt.Errorf("%s: verify disks absent for %s: response missing explicit disks array", d.Profile.Descriptor.Driver, lookupID)
	}
	for _, disk := range *resp.Disks {
		if restclient.IsAbsentState(disk.State) {
			continue
		}
		return false, nil
	}
	return true, nil
}

func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	handle := strings.TrimSpace(providerHandle)
	lookupID := handle
	if lookupID == "" {
		lookupID = inst.ID
	}
	var out vmWire
	c := d.rest()
	status, err := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(lookupID), nil, &out)
	if status == http.StatusNotFound {
		return d.verifyDisksAbsent(ctx, t, lookupID)
	}
	if err != nil {
		return false, err
	}
	if handle != "" {
		if obsID := strings.TrimSpace(out.ID); obsID == "" || obsID != handle {
			return false, fmt.Errorf("%s: vm handle mismatch during absence verification: got %q, want %q", d.Profile.Descriptor.Driver, obsID, handle)
		}
	}
	if len(out.AttachedDisks) > 0 {
		return false, nil
	}
	if restclient.IsAbsentState(out.State) {
		return d.verifyDisksAbsent(ctx, t, lookupID)
	}
	return false, nil
}
