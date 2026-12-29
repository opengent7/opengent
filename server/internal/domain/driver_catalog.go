package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

type DriverAdmissionStage int

const (
	Stage0Planned DriverAdmissionStage = iota
	Stage1FakeVerified
	Stage2LiveFunctionalAndEgressVerified
	Stage3LiveBillingAndCleanupVerified
)

func (s DriverAdmissionStage) String() string {
	switch s {
	case Stage0Planned:
		return "stage_0_planned"
	case Stage1FakeVerified:
		return "stage_1_fake_verified"
	case Stage2LiveFunctionalAndEgressVerified:
		return "stage_2_live_functional_and_egress_verified"
	case Stage3LiveBillingAndCleanupVerified:
		return "stage_3_live_billing_and_cleanup_verified"
	default:
		return "unknown"
	}
}

type DriverFamily string

const (
	DriverFamilyBuiltInSandbox DriverFamily = "built_in_sandbox"
	DriverFamilyNativeSandbox  DriverFamily = "native_sandbox"
	DriverFamilyAggregator     DriverFamily = "aggregator"
	DriverFamilyCloudVM        DriverFamily = "cloud_vm"
	DriverFamilyGPUContainer   DriverFamily = "gpu_container"
)

const (
	BillingStopDeallocatedStorageOnly = "deallocated_storage_only"
	BillingStopPoweredOffFullRate     = "powered_off_full_rate"
	BillingStopManagedSandbox         = "managed_sandbox"
)

const (
	SandboxDriverModal        = "modal"
	SandboxDriverCloudflare   = "cloudflare"
	SandboxDriverSprites      = "sprites"
	SandboxDriverRailway      = "railway"
	SandboxDriverInstabox     = "instabox"
	SandboxDriverAgent37      = "agent37"
	SandboxDriverMicrosandbox = "microsandbox"
	SandboxDriverFreestyle    = "freestyle"
	SandboxDriverBoat         = "boat"
	SandboxDriverBoxd         = "boxd"
	SandboxDriverCubicle      = "cubicle"
	SandboxDriverComputeSDK   = "computesdk"

	CloudVMDriverAliyunECS      = "aliyun-ecs"
	CloudVMDriverTencentCVM     = "tencent-cvm"
	CloudVMDriverVolcengineECS  = "volcengine-ecs"
	CloudVMDriverHuaweicloudECS = "huaweicloud-ecs"
	CloudVMDriverAWSEC2         = "aws-ec2"
	CloudVMDriverGCPGCE         = "gcp-gce"
	CloudVMDriverAzureVM        = "azure-vm"
	CloudVMDriverHetzner        = "hetzner"
	CloudVMDriverDigitalOcean   = "digitalocean"
	CloudVMDriverVultr          = "vultr"
	CloudVMDriverLinode         = "linode"

	GPUDriverVastAI = "vastai"
	GPUDriverRunPod = "runpod"
)

type DriverCatalogEntry struct {
	Driver                string
	DisplayName           string
	Family                DriverFamily
	Stage                 DriverAdmissionStage
	RuntimeTrack          RuntimeTrack
	BillingStopMode       string
	IdleSleepSavesCompute bool
	IsBYOCVM              bool
}

var registeredDriverCatalog = []DriverCatalogEntry{
	{Driver: SandboxDriverOpenSandbox, DisplayName: "OpenSandbox", Family: DriverFamilyBuiltInSandbox, Stage: Stage3LiveBillingAndCleanupVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverE2B, DisplayName: "E2B", Family: DriverFamilyBuiltInSandbox, Stage: Stage3LiveBillingAndCleanupVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverCubeSandbox, DisplayName: "CubeSandbox", Family: DriverFamilyBuiltInSandbox, Stage: Stage3LiveBillingAndCleanupVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverSpace, DisplayName: "Perplexity SPACE", Family: DriverFamilyBuiltInSandbox, Stage: Stage3LiveBillingAndCleanupVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverDaytona, DisplayName: "Daytona", Family: DriverFamilyBuiltInSandbox, Stage: Stage3LiveBillingAndCleanupVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverVercel, DisplayName: "Vercel", Family: DriverFamilyBuiltInSandbox, Stage: Stage3LiveBillingAndCleanupVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},

	{Driver: SandboxDriverModal, DisplayName: "Modal", Family: DriverFamilyNativeSandbox, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverCloudflare, DisplayName: "Cloudflare Sandbox", Family: DriverFamilyNativeSandbox, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverSprites, DisplayName: "Sprites", Family: DriverFamilyNativeSandbox, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverRailway, DisplayName: "Railway", Family: DriverFamilyNativeSandbox, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverInstabox, DisplayName: "Instabox", Family: DriverFamilyNativeSandbox, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverAgent37, DisplayName: "Agent37", Family: DriverFamilyNativeSandbox, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverMicrosandbox, DisplayName: "Microsandbox", Family: DriverFamilyNativeSandbox, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverFreestyle, DisplayName: "Freestyle", Family: DriverFamilyNativeSandbox, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverBoat, DisplayName: "Boat", Family: DriverFamilyNativeSandbox, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverBoxd, DisplayName: "Boxd", Family: DriverFamilyNativeSandbox, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: SandboxDriverCubicle, DisplayName: "Cubicle", Family: DriverFamilyNativeSandbox, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},

	{Driver: SandboxDriverComputeSDK, DisplayName: "ComputeSDK", Family: DriverFamilyAggregator, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},

	{Driver: CloudVMDriverAliyunECS, DisplayName: "Alibaba Cloud ECS", Family: DriverFamilyCloudVM, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack2A, BillingStopMode: BillingStopDeallocatedStorageOnly, IdleSleepSavesCompute: true, IsBYOCVM: true},
	{Driver: CloudVMDriverTencentCVM, DisplayName: "Tencent Cloud CVM", Family: DriverFamilyCloudVM, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack2A, BillingStopMode: BillingStopDeallocatedStorageOnly, IdleSleepSavesCompute: true, IsBYOCVM: true},
	{Driver: CloudVMDriverVolcengineECS, DisplayName: "Volcengine ECS", Family: DriverFamilyCloudVM, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack2A, BillingStopMode: BillingStopDeallocatedStorageOnly, IdleSleepSavesCompute: true, IsBYOCVM: true},
	{Driver: CloudVMDriverHuaweicloudECS, DisplayName: "Huawei Cloud ECS", Family: DriverFamilyCloudVM, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack2A, BillingStopMode: BillingStopDeallocatedStorageOnly, IdleSleepSavesCompute: true, IsBYOCVM: true},
	{Driver: CloudVMDriverAWSEC2, DisplayName: "AWS EC2", Family: DriverFamilyCloudVM, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack2A, BillingStopMode: BillingStopDeallocatedStorageOnly, IdleSleepSavesCompute: true, IsBYOCVM: true},
	{Driver: CloudVMDriverGCPGCE, DisplayName: "Google Compute Engine", Family: DriverFamilyCloudVM, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack2A, BillingStopMode: BillingStopDeallocatedStorageOnly, IdleSleepSavesCompute: true, IsBYOCVM: true},
	{Driver: CloudVMDriverAzureVM, DisplayName: "Azure Virtual Machines", Family: DriverFamilyCloudVM, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack2A, BillingStopMode: BillingStopDeallocatedStorageOnly, IdleSleepSavesCompute: true, IsBYOCVM: true},
	{Driver: CloudVMDriverHetzner, DisplayName: "Hetzner Cloud", Family: DriverFamilyCloudVM, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack2A, BillingStopMode: BillingStopPoweredOffFullRate, IdleSleepSavesCompute: false, IsBYOCVM: true},
	{Driver: CloudVMDriverDigitalOcean, DisplayName: "DigitalOcean Droplets", Family: DriverFamilyCloudVM, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack2A, BillingStopMode: BillingStopPoweredOffFullRate, IdleSleepSavesCompute: false, IsBYOCVM: true},
	{Driver: CloudVMDriverVultr, DisplayName: "Vultr Compute", Family: DriverFamilyCloudVM, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack2A, BillingStopMode: BillingStopPoweredOffFullRate, IdleSleepSavesCompute: false, IsBYOCVM: true},
	{Driver: CloudVMDriverLinode, DisplayName: "Akamai Linode", Family: DriverFamilyCloudVM, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack2A, BillingStopMode: BillingStopPoweredOffFullRate, IdleSleepSavesCompute: false, IsBYOCVM: true},

	{Driver: GPUDriverVastAI, DisplayName: "Vast.ai", Family: DriverFamilyGPUContainer, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
	{Driver: GPUDriverRunPod, DisplayName: "RunPod", Family: DriverFamilyGPUContainer, Stage: Stage1FakeVerified, RuntimeTrack: RuntimeTrack1, BillingStopMode: BillingStopManagedSandbox, IdleSleepSavesCompute: true},
}

var (
	driverCatalogByID         map[string]DriverCatalogEntry
	computeSDKSubProviderByID map[string]ComputeSDKSubProviderEntry
)

func init() {
	driverCatalogByID = make(map[string]DriverCatalogEntry, len(registeredDriverCatalog))
	for _, entry := range registeredDriverCatalog {
		driverCatalogByID[entry.Driver] = entry
	}
	computeSDKSubProviderByID = make(map[string]ComputeSDKSubProviderEntry, len(computeSDKSubProviderCatalog))
	for _, entry := range computeSDKSubProviderCatalog {
		computeSDKSubProviderByID[entry.ID] = entry
	}
}

func AllDriverCatalogEntries() []DriverCatalogEntry {
	out := make([]DriverCatalogEntry, len(registeredDriverCatalog))
	copy(out, registeredDriverCatalog)
	return out
}

func LookupDriverCatalogEntry(driver string) (DriverCatalogEntry, bool) {
	entry, ok := driverCatalogByID[strings.TrimSpace(driver)]
	return entry, ok
}

func IsBYOCVMDriver(driver string) bool {
	entry, ok := driverCatalogByID[strings.TrimSpace(driver)]
	return ok && entry.IsBYOCVM
}

type ComputeSDKSubProviderEntry struct {
	ID       string
	Stage    DriverAdmissionStage
	Troubled bool
}

var computeSDKSubProviderCatalog = []ComputeSDKSubProviderEntry{
	{ID: "agent37", Stage: Stage1FakeVerified},
	{ID: "archil", Stage: Stage1FakeVerified},
	{ID: "beam", Stage: Stage1FakeVerified},
	{ID: "boat", Stage: Stage1FakeVerified},
	{ID: "cloudflare", Stage: Stage1FakeVerified},
	{ID: "daytona", Stage: Stage3LiveBillingAndCleanupVerified},
	{ID: "e2b", Stage: Stage3LiveBillingAndCleanupVerified},
	{ID: "lithosbox", Stage: Stage1FakeVerified},
	{ID: "modal", Stage: Stage1FakeVerified},
	{ID: "novita", Stage: Stage1FakeVerified},
	{ID: "orble", Stage: Stage1FakeVerified},
	{ID: "promigence", Stage: Stage1FakeVerified},
	{ID: "sail", Stage: Stage1FakeVerified},
	{ID: "sprites", Stage: Stage1FakeVerified},
	{ID: "superserve", Stage: Stage1FakeVerified},
	{ID: "tensorlake", Stage: Stage1FakeVerified},
	{ID: "uno", Stage: Stage1FakeVerified},
	{ID: "upstash", Stage: Stage1FakeVerified},
	{ID: "vercel", Stage: Stage3LiveBillingAndCleanupVerified},

	{ID: "amber", Stage: Stage0Planned, Troubled: true},
	{ID: "blaxel", Stage: Stage0Planned, Troubled: true},
	{ID: "briq", Stage: Stage0Planned, Troubled: true},
	{ID: "codesandbox", Stage: Stage0Planned, Troubled: true},
	{ID: "groundbox", Stage: Stage0Planned, Troubled: true},
	{ID: "isorun", Stage: Stage0Planned, Troubled: true},
	{ID: "microsandbox", Stage: Stage0Planned, Troubled: true},
	{ID: "miosa", Stage: Stage0Planned, Troubled: true},
	{ID: "mosaic", Stage: Stage0Planned, Troubled: true},
	{ID: "railway", Stage: Stage0Planned, Troubled: true},
	{ID: "sandbox0", Stage: Stage0Planned, Troubled: true},
	{ID: "sfcompute", Stage: Stage0Planned, Troubled: true},
}

func ComputeSDKSubProviderCatalog() []ComputeSDKSubProviderEntry {
	out := make([]ComputeSDKSubProviderEntry, len(computeSDKSubProviderCatalog))
	copy(out, computeSDKSubProviderCatalog)
	return out
}

func LookupComputeSDKSubProvider(id string) (ComputeSDKSubProviderEntry, bool) {
	entry, ok := computeSDKSubProviderByID[strings.TrimSpace(id)]
	return entry, ok
}

var (
	ErrDriverNotRegistered               = errors.New("DRIVER_NOT_REGISTERED")
	ErrDriverQuarantined                 = errors.New("DRIVER_QUARANTINED")
	ErrDriverStageNotProductionReady     = errors.New("DRIVER_STAGE_NOT_PRODUCTION_READY")
	ErrComputeSDKSubProviderUnknown      = errors.New("COMPUTESDK_SUBPROVIDER_NOT_IN_STATIC_CATALOG")
	ErrComputeSDKSubProviderTroubled     = errors.New("COMPUTESDK_SUBPROVIDER_TROUBLED")
	ErrComputeSDKSubProviderNotProdReady = errors.New("COMPUTESDK_SUBPROVIDER_NOT_PRODUCTION_READY")
)

func RequireProductionSchedulable(driver string, production bool, quarantined []string) error {
	key := strings.TrimSpace(driver)
	if key == "" {
		return fmt.Errorf("%w: empty driver name", ErrDriverNotRegistered)
	}
	if slices.Contains(quarantined, key) {
		return fmt.Errorf("%w: %q is quarantined by platform policy", ErrDriverQuarantined, key)
	}
	entry, ok := driverCatalogByID[key]
	if !ok {
		return fmt.Errorf("%w: %q", ErrDriverNotRegistered, key)
	}
	if production && entry.Stage < Stage3LiveBillingAndCleanupVerified {
		return fmt.Errorf("%w: %q is at %s (requires %s)", ErrDriverStageNotProductionReady, key, entry.Stage, Stage3LiveBillingAndCleanupVerified)
	}
	return nil
}

func CheckTargetDriverAdmission(driver string, production bool, quarantined []string, allowUnregisteredInDev bool) error {
	key := strings.TrimSpace(driver)
	if key == "" {
		return fmt.Errorf("%w: empty driver name", ErrDriverNotRegistered)
	}
	if slices.Contains(quarantined, key) {
		return fmt.Errorf("%w: %q is quarantined by platform policy", ErrDriverQuarantined, key)
	}
	entry, ok := driverCatalogByID[key]
	if !ok {
		if !production && allowUnregisteredInDev {
			return nil
		}
		return fmt.Errorf("%w: %q", ErrDriverNotRegistered, key)
	}
	if production && entry.Stage < Stage3LiveBillingAndCleanupVerified {
		return fmt.Errorf("%w: %q is at %s (requires %s)", ErrDriverStageNotProductionReady, key, entry.Stage, Stage3LiveBillingAndCleanupVerified)
	}
	return nil
}

func ValidateComputeSDKSubProvider(subProvider string, production bool, quarantined []string) error {
	key := strings.TrimSpace(subProvider)
	if key == "" {
		return fmt.Errorf("%w: sub_provider is required", ErrComputeSDKSubProviderUnknown)
	}
	entry, ok := computeSDKSubProviderByID[key]
	if !ok {
		return fmt.Errorf("%w: %q is not in static ComputeSDK catalog", ErrComputeSDKSubProviderUnknown, key)
	}
	if entry.Troubled {
		return fmt.Errorf("%w: %q is hard-quarantined as troubled", ErrComputeSDKSubProviderTroubled, key)
	}
	if slices.Contains(quarantined, SandboxDriverComputeSDK) || slices.Contains(quarantined, key) {
		return fmt.Errorf("%w: %q is quarantined by platform policy", ErrDriverQuarantined, key)
	}
	if production && entry.Stage < Stage3LiveBillingAndCleanupVerified {
		return fmt.Errorf("%w: %q is at %s", ErrComputeSDKSubProviderNotProdReady, key, entry.Stage)
	}
	return nil
}
