package domain

import "testing"

func BenchmarkDriverCatalogAdmission(b *testing.B) {
	quarantined := []string{"blaxel", "amber", "hetzner", "vultr"}
	drivers := []string{
		SandboxDriverOpenSandbox,
		SandboxDriverE2B,
		SandboxDriverDaytona,
		SandboxDriverModal,
		SandboxDriverMicrosandbox,
		SandboxDriverComputeSDK,
		CloudVMDriverAWSEC2,
		CloudVMDriverLinode,
		GPUDriverRunPod,
	}
	subProviders := []string{"daytona", "e2b", "vercel", "beam", "modal", "sprites", "upstash", "blaxel", "sfcompute"}

	b.Run("CheckTargetDriverAdmission_500Targets", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			for i := range 500 {
				_ = CheckTargetDriverAdmission(drivers[i%len(drivers)], true, quarantined, false)
			}
		}
	})

	b.Run("LookupDriverCatalogEntry_TailDriver", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if _, ok := LookupDriverCatalogEntry(GPUDriverRunPod); !ok {
				b.Fatal("expected runpod")
			}
		}
	})

	b.Run("ValidateComputeSDKSubProvider_500Targets", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			for i := range 500 {
				_ = ValidateComputeSDKSubProvider(subProviders[i%len(subProviders)], true, quarantined)
			}
		}
	})
}
