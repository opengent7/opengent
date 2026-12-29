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
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const (
	callTimeout                 = 45 * time.Second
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

var (
	defaultHTTPClient       = &http.Client{Timeout: callTimeout, CheckRedirect: noRedirect}
	cloudVMProfilesByDriver map[string]Profile
)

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
func (d *Driver) IsBYOCVM() bool               { return d.Profile.Descriptor.IsBYOCVM }
func (d *Driver) BillingStopMode() string      { return d.Profile.Descriptor.BillingStopMode }
func (d *Driver) IdleSleepSavesCompute() bool  { return d.Profile.IdleSleepSavesCompute }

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
	if err := domain.ValidateSandboxExtraOptionsWithDescriptor(d.Profile.Descriptor, t.ExtraOptions); err != nil {
		return err
	}
	if raw, ok := t.ExtraOptions[OptionAllowAutoProvisionVMs]; ok && raw != "true" && raw != "false" {
		return fmt.Errorf("%w: %q must be true or false", ErrInvalidAutoProvisionFlag, raw)
	}
	return nil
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

func (d *Driver) doJSONRaw(ctx context.Context, t sandbox.Target, method, path string, body any, extraSecrets ...string) (int, []byte, error) {
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var reqBody io.Reader
	var marshaled []byte
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, redactSecretsError(err, t.APIKey, extraSecrets)
		}
		marshaled = raw
		defer clear(marshaled)
		reqBody = bytes.NewReader(marshaled)
	}
	req, err := http.NewRequestWithContext(cctx, method, d.endpoint(t)+path, reqBody)
	if err != nil {
		return 0, nil, redactSecretsError(err, t.APIKey, extraSecrets)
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
		return 0, nil, redactSecretsError(err, t.APIKey, extraSecrets)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, redactSecretsError(err, t.APIKey, extraSecrets)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return resp.StatusCode, nil, redactSecretsError(fmt.Errorf("%s %s %s: status %d",
			d.Profile.Descriptor.Driver, method, path, resp.StatusCode), t.APIKey, extraSecrets)
	}
	return resp.StatusCode, raw, nil
}

func (d *Driver) doJSON(ctx context.Context, t sandbox.Target, method, path string, body any, out any, extraSecrets ...string) (int, error) {
	status, raw, err := d.doJSONRaw(ctx, t, method, path, body, extraSecrets...)
	if err != nil {
		return status, err
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return status, redactSecretsError(err, t.APIKey, extraSecrets)
		}
	}
	return status, nil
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

type disksResponse struct {
	Disks []diskWire `json:"disks"`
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

func (d *Driver) ensureByHandle(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, expectedHandle string) error {
	initialBinding, err := d.requireBoundHostKey(ctx, t, r.Instance)
	if err != nil {
		return err
	}
	if initialBinding.ProviderHandle != "" && initialBinding.ProviderHandle != expectedHandle {
		return fmt.Errorf("%s: %w: expected provider handle %q, got %q", d.Profile.Descriptor.Driver, ErrHostKeyBindingMismatch, initialBinding.ProviderHandle, expectedHandle)
	}
	var existing vmWire
	status, getErr := d.doJSON(ctx, t, http.MethodGet, "/v1/vms/"+url.PathEscape(expectedHandle), nil, &existing)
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
	state := strings.ToLower(strings.TrimSpace(existing.State))
	switch {
	case state == "running":
		if err := d.updateBindingAddrAndRun(ctx, t, r.Instance, initialBinding.PlacementID, obsID, existing.SSHAddr, r.AttemptID, r.InPlaceIdentityRepair); err != nil {
			return err
		}
		if r.OnCreatedHandle != nil {
			r.OnCreatedHandle(obsID)
		}
		return nil
	case isStartableVMState(state):
		if _, serr := d.doJSON(ctx, t, http.MethodPost, "/v1/vms/"+url.PathEscape(expectedHandle)+"/start", nil, nil); serr != nil {
			return serr
		}
		var after vmWire
		if _, gerr := d.doJSON(ctx, t, http.MethodGet, "/v1/vms/"+url.PathEscape(expectedHandle), nil, &after); gerr != nil {
			return gerr
		}
		afterID := strings.TrimSpace(after.ID)
		if afterID == "" || afterID != expectedHandle {
			return fmt.Errorf("%s: vm handle changed on start: got %q, want %q", d.Profile.Descriptor.Driver, afterID, expectedHandle)
		}
		if strings.ToLower(strings.TrimSpace(after.State)) != "running" {
			return fmt.Errorf("%s: vm %s is not running after start (state=%q)", d.Profile.Descriptor.Driver, expectedHandle, after.State)
		}
		if err := d.updateBindingAddrAndRun(ctx, t, r.Instance, initialBinding.PlacementID, afterID, after.SSHAddr, r.AttemptID, r.InPlaceIdentityRepair); err != nil {
			return err
		}
		if r.OnCreatedHandle != nil {
			r.OnCreatedHandle(afterID)
		}
		return nil
	default:
		return fmt.Errorf("%s: vm %s is not running (state=%q)", d.Profile.Descriptor.Driver, expectedHandle, existing.State)
	}
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	if err := d.checkAdmission(ctx); err != nil {
		return err
	}
	if err := d.validateTargetOptions(t); err != nil {
		return err
	}
	if r.Instance.IsEphemeral() {
		return fmt.Errorf("%s: %w", d.Profile.Descriptor.Driver, ErrEphemeralBYOCForbidden)
	}
	if expectedHandle := strings.TrimSpace(r.ExpectedProviderHandle); expectedHandle != "" {
		return d.ensureByHandle(ctx, t, r, expectedHandle)
	}

	var existing vmWire
	status, getErr := d.doJSON(ctx, t, http.MethodGet, "/v1/vms/"+url.PathEscape(r.Instance.ID), nil, &existing)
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
			if _, serr := d.doJSON(ctx, t, http.MethodPost, "/v1/vms/"+url.PathEscape(handle)+"/start", nil, nil); serr != nil {
				return serr
			}
			var after vmWire
			if _, gerr := d.doJSON(ctx, t, http.MethodGet, "/v1/vms/"+url.PathEscape(handle), nil, &after); gerr != nil {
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
	if _, err := d.doJSON(ctx, t, http.MethodPost, "/v1/vms", payload, &out, string(hostKey.PrivateKeyPEM()), privB64, payload.NoCloudUserDataBase64); err != nil {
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
	if err := d.checkAdmission(ctx); err != nil {
		return sandbox.RedactError(err, token)
	}
	if err := d.validateTargetOptions(t); err != nil {
		return sandbox.RedactError(err, token)
	}
	if token == "" {
		return errors.New(d.Profile.Descriptor.Driver + ": bootstrap token is empty")
	}
	for _, cidr := range d.TokenDropAllowedCIDRs {
		if err := ValidateTokenDropAllowedCIDR(cidr); err != nil {
			return sandbox.RedactError(err, token)
		}
	}
	binding, ok, err := d.lookupBinding(ctx, t, inst)
	if err != nil {
		return sandbox.RedactError(fmt.Errorf("%s: lookup ssh host key binding: %w", d.Profile.Descriptor.Driver, err), token)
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
	sshAddr := strings.TrimSpace(binding.SSHAddr)
	if sshAddr == "" {
		var cur vmWire
		if _, gerr := d.doJSON(ctx, t, http.MethodGet, "/v1/vms/"+url.PathEscape(targetID), nil, &cur, token); gerr != nil {
			return gerr
		}
		sshAddr = strings.TrimSpace(cur.SSHAddr)
		if sshAddr != "" {
			if uerr := d.updateBindingAddrAndRun(ctx, t, inst, placementID, strings.TrimSpace(cur.ID), sshAddr, binding.RunID, binding.Repair); uerr != nil {
				return sandbox.RedactError(uerr, token)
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
		return sandbox.RedactError(fmt.Errorf("%s: tokendrop client signer: %w", d.Profile.Descriptor.Driver, err), token)
	}
	runID := binding.RunID
	if runID == "" {
		runID = "boot-" + inst.ID
	}
	if len(d.TokenDropAllowedCIDRs) > 0 {
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if _, cerr := d.doJSON(closeCtx, t, http.MethodPost, "/v1/vms/"+url.PathEscape(targetID)+"/tokendrop-window/close", nil, nil, token); cerr != nil {
				closeErr := fmt.Errorf("%s: close tokendrop security window: %w", d.Profile.Descriptor.Driver, cerr)
				if retErr == nil {
					retErr = closeErr
				} else {
					retErr = errors.Join(retErr, closeErr)
				}
			}
		}()
		openBody := map[string]any{"allowed_cidrs": d.TokenDropAllowedCIDRs}
		if _, oerr := d.doJSON(ctx, t, http.MethodPost, "/v1/vms/"+url.PathEscape(targetID)+"/tokendrop-window/open", openBody, nil, token); oerr != nil {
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
	targetID := strings.TrimSpace(r.ProviderHandle)
	if targetID == "" {
		targetID = r.Instance.ID
	}
	key := ""
	if r.AttemptID != "" {
		key = fmt.Sprintf("stop\x00%s\x00%s\x00%s\x00%d", t.ID, targetID, r.AttemptID, r.FenceSeq)
	}
	return d.stopGate.DoRetryOnError(ctx, key, func() error {
		escaped := url.PathEscape(targetID)
		action := d.Profile.StopAction
		if action == "" {
			action = "deallocate"
		}
		status, err := d.doJSON(ctx, t, http.MethodPost, "/v1/vms/"+escaped+"/"+action, nil, nil)
		if status == http.StatusNotFound {
			if !r.AllowAbsent && strings.TrimSpace(r.ProviderHandle) != "" {
				return fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrVMMissing, targetID)
			}
			return nil
		}
		if err != nil {
			return err
		}
		if d.Profile.RequireDeallocate {
			var after vmWire
			gstatus, gerr := d.doJSON(ctx, t, http.MethodGet, "/v1/vms/"+escaped, nil, &after)
			if gstatus == http.StatusNotFound {
				return nil
			}
			if gerr != nil {
				return gerr
			}
			if stopped, known := isStoppedVMState(after.State, true); !known || !stopped {
				return fmt.Errorf("%s: %w: observed state %q after %s", d.Profile.Descriptor.Driver, ErrAzureDeallocateRequired, after.State, action)
			}
		}
		return nil
	})
}

func (d *Driver) deleteByHandle(ctx context.Context, t sandbox.Target, r provider.DeleteRequest, handle, suffix string) error {
	status, err := d.doJSON(ctx, t, http.MethodDelete, "/v1/vms/"+url.PathEscape(handle)+suffix, nil, nil)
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
	if boundHandle != "" {
		if r.OnDiscoveredHandle != nil {
			var boundVM vmWire
			bstatus, bgerr := d.doJSON(ctx, t, http.MethodGet, "/v1/vms/"+url.PathEscape(boundHandle), nil, &boundVM)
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
	gstatus, gerr := d.doJSON(ctx, t, http.MethodGet, "/v1/vms/"+url.PathEscape(r.Instance.ID), nil, &existing)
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
	var out vmWire
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/vms/"+url.PathEscape(inst.ID), nil, &out)
	if status == http.StatusNotFound {
		return true, true, nil
	}
	if err != nil {
		return false, false, err
	}
	stopped, known = isStoppedVMState(out.State, d.Profile.RequireDeallocate)
	return stopped, known, nil
}

func (d *Driver) DiscoverHandle(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	var out vmWire
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/vms/"+url.PathEscape(inst.ID), nil, &out)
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
		return "", false, errors.New(d.Profile.Descriptor.Driver + ": discovered vm response missing id")
	}
	return id, true, nil
}

func (d *Driver) InspectHandleState(ctx context.Context, t sandbox.Target, _ provider.Instance, providerHandle string) (sandbox.HandleState, error) {
	handle := strings.TrimSpace(providerHandle)
	if handle == "" {
		return sandbox.HandleStateUnknown, errors.New(d.Profile.Descriptor.Driver + ": provider handle is required to inspect state")
	}
	var out vmWire
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/vms/"+url.PathEscape(handle), nil, &out)
	if status == http.StatusNotFound {
		return sandbox.HandleStateAbsent, nil
	}
	if err != nil {
		return sandbox.HandleStateUnknown, err
	}
	obsID := strings.TrimSpace(out.ID)
	if obsID == "" || obsID != handle {
		return sandbox.HandleStateUnknown, fmt.Errorf("%s: vm handle mismatch: got %q, want %q", d.Profile.Descriptor.Driver, obsID, handle)
	}
	switch strings.ToLower(strings.TrimSpace(out.State)) {
	case "running":
		return sandbox.HandleStateRunning, nil
	case "deallocated", "stopped_deallocated":
		return sandbox.HandleStateStopped, nil
	case "stopped", "powered_off", "off", "halted":
		if d.Profile.RequireDeallocate {
			return sandbox.HandleStateTransitioning, nil
		}
		return sandbox.HandleStateStopped, nil
	case "deleted", "terminated", "destroyed":
		return sandbox.HandleStateAbsent, nil
	case "starting", "provisioning", "pending", "creating", "stopping", "deallocating", "deleting", "terminating":
		return sandbox.HandleStateTransitioning, nil
	case "failed", "error":
		return sandbox.HandleStateFailed, nil
	default:
		return sandbox.HandleStateUnknown, nil
	}
}

func (d *Driver) verifyDisksAbsent(ctx context.Context, t sandbox.Target, lookupID string) (bool, error) {
	status, raw, err := d.doJSONRaw(ctx, t, http.MethodGet, "/v1/vms/"+url.PathEscape(lookupID)+"/disks", nil)
	if err != nil {
		return false, fmt.Errorf("%s: verify disks absent for %s: %w", d.Profile.Descriptor.Driver, lookupID, err)
	}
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
		return false, fmt.Errorf("%s: verify disks absent for %s: decode response: %w", d.Profile.Descriptor.Driver, lookupID, err)
	}
	if resp.Disks == nil {
		return false, fmt.Errorf("%s: verify disks absent for %s: response missing explicit disks array", d.Profile.Descriptor.Driver, lookupID)
	}
	for _, disk := range *resp.Disks {
		switch strings.ToLower(strings.TrimSpace(disk.State)) {
		case "deleted", "terminated", "destroyed":
			continue
		default:
			return false, nil
		}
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
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/vms/"+url.PathEscape(lookupID), nil, &out)
	if status == http.StatusNotFound {
		return d.verifyDisksAbsent(ctx, t, lookupID)
	}
	if err != nil {
		return false, err
	}
	if handle != "" {
		if obsID := strings.TrimSpace(out.ID); obsID != "" && obsID != handle {
			return false, fmt.Errorf("%s: vm handle mismatch during absence verification: got %q, want %q", d.Profile.Descriptor.Driver, obsID, handle)
		}
	}
	if len(out.AttachedDisks) > 0 {
		return false, nil
	}
	switch strings.ToLower(strings.TrimSpace(out.State)) {
	case "deleted", "terminated", "destroyed":
		return d.verifyDisksAbsent(ctx, t, lookupID)
	default:
		return false, nil
	}
}
