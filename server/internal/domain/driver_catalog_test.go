package domain

import (
	"errors"
	"testing"
)

func TestDriverCatalogArithmeticAndStageGates(t *testing.T) {
	all := AllDriverCatalogEntries()
	if len(all) != 31 {
		t.Fatalf("total registered drivers = %d, want 31", len(all))
	}
	counts := map[DriverFamily]int{}
	direct := map[string]bool{}
	seen := map[string]bool{}
	for _, e := range all {
		if !ValidSandboxDriverKey(e.Driver) {
			t.Fatalf("invalid driver key %q", e.Driver)
		}
		if seen[e.Driver] {
			t.Fatalf("duplicate driver key %q", e.Driver)
		}
		seen[e.Driver] = true
		counts[e.Family]++
		if e.Family != DriverFamilyAggregator {
			direct[e.Driver] = true
		}
	}
	if counts[DriverFamilyBuiltInSandbox] != 6 ||
		counts[DriverFamilyNativeSandbox] != 11 ||
		counts[DriverFamilyAggregator] != 1 ||
		counts[DriverFamilyCloudVM] != 11 ||
		counts[DriverFamilyGPUContainer] != 2 {
		t.Fatalf("unexpected family counts: %+v", counts)
	}
	if len(direct) != 30 {
		t.Fatalf("direct driver count = %d, want 30", len(direct))
	}

	sub := ComputeSDKSubProviderCatalog()
	candidates, troubled, aggOnly := 0, 0, 0
	for _, s := range sub {
		if s.Troubled {
			troubled++
		} else {
			candidates++
			if !direct[s.ID] {
				aggOnly++
			}
		}
	}
	if candidates != 19 || troubled != 12 || aggOnly != 11 {
		t.Fatalf("ComputeSDK sub-provider arithmetic: candidates=%d troubled=%d aggOnly=%d, want 19/12/11", candidates, troubled, aggOnly)
	}
	if len(direct)+aggOnly != 41 {
		t.Fatalf("deduplicated candidate pool = %d, want 41", len(direct)+aggOnly)
	}
}

func TestRequireProductionSchedulableAndComputeSDKValidation(t *testing.T) {
	if err := RequireProductionSchedulable(SandboxDriverDaytona, true, nil); err != nil {
		t.Fatalf("built-in Stage 3 driver rejected: %v", err)
	}
	if err := RequireProductionSchedulable(SandboxDriverDaytona, true, []string{SandboxDriverDaytona}); !errors.Is(err, ErrDriverQuarantined) {
		t.Fatalf("quarantined driver error = %v, want ErrDriverQuarantined", err)
	}
	if err := RequireProductionSchedulable(SandboxDriverModal, true, nil); !errors.Is(err, ErrDriverStageNotProductionReady) {
		t.Fatalf("Stage 1 driver in production error = %v, want ErrDriverStageNotProductionReady", err)
	}
	if err := RequireProductionSchedulable(SandboxDriverModal, false, nil); err != nil {
		t.Fatalf("Stage 1 driver in non-production rejected: %v", err)
	}
	if err := RequireProductionSchedulable("nonexistent", false, nil); !errors.Is(err, ErrDriverNotRegistered) {
		t.Fatalf("unknown driver error = %v, want ErrDriverNotRegistered", err)
	}

	if err := ValidateComputeSDKSubProvider("blaxel", false, nil); !errors.Is(err, ErrComputeSDKSubProviderTroubled) {
		t.Fatalf("troubled sub-provider error = %v, want ErrComputeSDKSubProviderTroubled", err)
	}
	if err := ValidateComputeSDKSubProvider("dynamic-market-unknown", false, nil); !errors.Is(err, ErrComputeSDKSubProviderUnknown) {
		t.Fatalf("dynamic unknown sub-provider error = %v, want ErrComputeSDKSubProviderUnknown", err)
	}
	if err := ValidateComputeSDKSubProvider("beam", true, nil); !errors.Is(err, ErrComputeSDKSubProviderNotProdReady) {
		t.Fatalf("Stage 1 sub-provider in production error = %v, want ErrComputeSDKSubProviderNotProdReady", err)
	}
	if err := ValidateComputeSDKSubProvider("beam", false, nil); err != nil {
		t.Fatalf("Stage 1 sub-provider in non-production rejected: %v", err)
	}
	if err := ValidateComputeSDKSubProvider("daytona", true, nil); err != nil {
		t.Fatalf("Stage 3 sub-provider in production rejected: %v", err)
	}
	if err := ValidateComputeSDKSubProvider("daytona", true, []string{SandboxDriverComputeSDK}); !errors.Is(err, ErrDriverQuarantined) {
		t.Fatalf("quarantined computesdk error = %v, want ErrDriverQuarantined", err)
	}
	if err := CheckTargetDriverAdmission("acme", false, []string{"acme"}, true); !errors.Is(err, ErrDriverQuarantined) {
		t.Fatalf("quarantined extension driver in dev error = %v, want ErrDriverQuarantined", err)
	}
	if err := CheckTargetDriverAdmission("acme", true, nil, false); !errors.Is(err, ErrDriverNotRegistered) {
		t.Fatalf("unregistered extension driver in production error = %v, want ErrDriverNotRegistered", err)
	}
	if err := CheckTargetDriverAdmission("acme", false, nil, true); err != nil {
		t.Fatalf("non-quarantined extension driver in dev rejected: %v", err)
	}
}

func TestPhase1CCloudVMAndGPUCatalogPromotionAndBillingSemantics(t *testing.T) {
	deallocVMs := []string{
		CloudVMDriverAliyunECS, CloudVMDriverTencentCVM, CloudVMDriverVolcengineECS,
		CloudVMDriverHuaweicloudECS, CloudVMDriverAWSEC2, CloudVMDriverGCPGCE, CloudVMDriverAzureVM,
	}
	fullRateVMs := []string{
		CloudVMDriverHetzner, CloudVMDriverDigitalOcean, CloudVMDriverVultr, CloudVMDriverLinode,
	}
	gpuDrivers := []string{GPUDriverVastAI, GPUDriverRunPod}

	for _, drv := range deallocVMs {
		e, ok := LookupDriverCatalogEntry(drv)
		if !ok {
			t.Fatalf("missing catalog entry %q", drv)
		}
		if e.Stage != Stage1FakeVerified || e.Family != DriverFamilyCloudVM || e.RuntimeTrack != RuntimeTrack2A ||
			!e.IsBYOCVM || !IsBYOCVMDriver(drv) || e.BillingStopMode != BillingStopDeallocatedStorageOnly || !e.IdleSleepSavesCompute {
			t.Fatalf("unexpected deallocate cloudvm catalog entry %q: %+v", drv, e)
		}
		if err := RequireProductionSchedulable(drv, true, nil); !errors.Is(err, ErrDriverStageNotProductionReady) {
			t.Fatalf("production Stage 1 %q err = %v, want ErrDriverStageNotProductionReady", drv, err)
		}
		if err := RequireProductionSchedulable(drv, false, nil); err != nil {
			t.Fatalf("dev Stage 1 %q rejected: %v", drv, err)
		}
	}

	for _, drv := range fullRateVMs {
		e, ok := LookupDriverCatalogEntry(drv)
		if !ok {
			t.Fatalf("missing catalog entry %q", drv)
		}
		if e.Stage != Stage1FakeVerified || e.Family != DriverFamilyCloudVM || e.RuntimeTrack != RuntimeTrack2A ||
			!e.IsBYOCVM || !IsBYOCVMDriver(drv) || e.BillingStopMode != BillingStopPoweredOffFullRate || e.IdleSleepSavesCompute {
			t.Fatalf("unexpected full-rate cloudvm catalog entry %q: %+v", drv, e)
		}
		if err := RequireProductionSchedulable(drv, true, nil); !errors.Is(err, ErrDriverStageNotProductionReady) {
			t.Fatalf("production Stage 1 %q err = %v, want ErrDriverStageNotProductionReady", drv, err)
		}
	}

	for _, drv := range gpuDrivers {
		e, ok := LookupDriverCatalogEntry(drv)
		if !ok {
			t.Fatalf("missing catalog entry %q", drv)
		}
		if e.Stage != Stage1FakeVerified || e.Family != DriverFamilyGPUContainer || e.RuntimeTrack != RuntimeTrack1 ||
			e.IsBYOCVM || IsBYOCVMDriver(drv) || e.BillingStopMode != BillingStopManagedSandbox || !e.IdleSleepSavesCompute {
			t.Fatalf("unexpected gpucontainer catalog entry %q: %+v", drv, e)
		}
		if err := RequireProductionSchedulable(drv, true, nil); !errors.Is(err, ErrDriverStageNotProductionReady) {
			t.Fatalf("production Stage 1 %q err = %v, want ErrDriverStageNotProductionReady", drv, err)
		}
	}
}
