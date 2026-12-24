package handler

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/service"
)

func TestK8sCredentialWarnings(t *testing.T) {
	a := &API{}
	view := &service.K8sCredentialView{Kind: "token", Check: k8s.CheckResult{
		Reachable: true, CheckedAt: time.Now(),
		Warnings: []k8s.CheckWarning{
			{Code: k8s.WarningCustomImagePullSecret, Message: "the in-cluster tunnel component may not create og-registry"},
			{Code: k8s.WarningEphemeralPodCreate, Message: "the platform service account may not create pods"},
			{Code: "future_warning", Message: "something else"},
		},
	}}
	for _, tc := range []struct {
		lang, want string
	}{
		{"en-US,en;q=0.9", "Re-apply"},
		{"zh-CN", "重新获取并执行"},
		{"", "重新获取并执行"},
	} {
		ctx := clientinfo.With(context.Background(), clientinfo.Info{AcceptLanguage: tc.lang})
		got := a.k8sCredentialDTO(ctx, view).Check.Warnings
		if len(got) != 3 {
			t.Fatalf("%q: warnings %+v", tc.lang, got)
		}
		w := got[0]
		if w.Code != k8s.WarningCustomImagePullSecret || !strings.Contains(strings.ToLower(w.Message), strings.ToLower(tc.want)) ||
			w.Detail == nil || *w.Detail != "the in-cluster tunnel component may not create og-registry" {
			t.Fatalf("%q: %+v", tc.lang, w)
		}
		w2 := got[1]
		if w2.Code != k8s.WarningEphemeralPodCreate || !strings.Contains(strings.ToLower(w2.Message), strings.ToLower(tc.want)) ||
			w2.Detail == nil || *w2.Detail != "the platform service account may not create pods" {
			t.Fatalf("%q ephemeral warning: %+v", tc.lang, w2)
		}
		if got[2].Code != "future_warning" || got[2].Message != "something else" || got[2].Detail != nil {
			t.Fatalf("unknown code: %+v", got[2])
		}
	}
	empty := a.k8sCredentialDTO(context.Background(), &service.K8sCredentialView{Check: k8s.CheckResult{Reachable: true}})
	if empty.Check.Warnings == nil || len(empty.Check.Warnings) != 0 || !empty.Check.Ok {
		t.Fatalf("no warnings: %+v", empty.Check)
	}
}

func TestMapTargetCheckErrorUsesFixedSafeMessage(t *testing.T) {
	a := &API{}

	const sbSecret = "sk-secret-sb-token-999"
	for _, tc := range []struct {
		name       string
		check      provider.SandboxCheck
		wantPrefix string
	}{
		{
			name: "raw upstream credential in unreachable check.error",
			check: provider.SandboxCheck{
				Reachable: false,
				Error:     "dial failed: Authorization: Bearer " + sbSecret,
			},
			wantPrefix: "cannot reach the sandbox endpoint",
		},
		{
			name: "known diagnostic code keeps safe code but strips provider suffix credential",
			check: provider.SandboxCheck{
				Reachable:  true,
				Authorized: true,
				Error:      "daytona_organization_suspended: org suspended due to " + sbSecret,
			},
			wantPrefix: "daytona_organization_suspended:",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mapped := errs.From(a.mapTargetCheckError(context.Background(), &service.SandboxCheckFailedError{
				Field:   "sandbox_credential",
				Message: "raw upstream auth error bearer=" + sbSecret,
				Check:   tc.check,
			}))
			if mapped.Code != errs.CodeInvalidArgument || mapped.Message != "sandbox connection check failed" {
				t.Fatalf("sandbox mapped: %+v", mapped)
			}
			raw, err := json.Marshal(mapped.ToBody("req_sb"))
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			serialized := string(raw)
			if strings.Contains(serialized, sbSecret) {
				t.Fatalf("serialized response leaked credential: %s", serialized)
			}
			if !strings.Contains(serialized, `"field":"sandbox_credential"`) || !strings.Contains(serialized, tc.wantPrefix) {
				t.Fatalf("serialized response missing expected safe diagnostic %q: %s", tc.wantPrefix, serialized)
			}
		})
	}

	const k8sSecret = "eyJhbGciOiJSUzI1NiJ9.secret-k8s-token-888"
	for _, tc := range []struct {
		name      string
		check     k8s.CheckResult
		wantError string
	}{
		{
			name: "raw credential in k8s check.error is stripped",
			check: k8s.CheckResult{
				Reachable: false,
				Error:     "unauthorized token=" + k8sSecret,
			},
			wantError: "cannot reach the API server",
		},
		{
			name: "known safe k8s diagnostic is preserved",
			check: k8s.CheckResult{
				Reachable: false,
				Error:     "cannot reach the API server: authentication failed",
			},
			wantError: "cannot reach the API server: authentication failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mapped := errs.From(a.mapTargetCheckError(context.Background(), &service.K8sCheckFailedError{
				Field:   "k8s_credential",
				Message: "raw kubeconfig token=" + k8sSecret,
				Check:   tc.check,
			}))
			if mapped.Code != errs.CodeInvalidArgument || mapped.Message != "kubernetes credential check failed" {
				t.Fatalf("k8s mapped: %+v", mapped)
			}
			raw, err := json.Marshal(mapped.ToBody("req_k8s"))
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			serialized := string(raw)
			if strings.Contains(serialized, k8sSecret) {
				t.Fatalf("serialized response leaked credential: %s", serialized)
			}
			if !strings.Contains(serialized, `"field":"k8s_credential"`) || !strings.Contains(serialized, tc.wantError) {
				t.Fatalf("serialized response missing expected safe diagnostic %q: %s", tc.wantError, serialized)
			}
		})
	}
}

func TestSandboxCapabilitiesDTOPopulatesDescriptorFields(t *testing.T) {
	dto := sandboxCapabilitiesDTO(provider.Capabilities{
		Persistence:    provider.PersistencePause,
		Hibernate:      provider.HibernatePause,
		Egress:         provider.EgressTunnel,
		Hosting:        domain.SandboxSelfHosted,
		UserIsolation:  true,
		CustomImage:    true,
		MaxRun:         24 * time.Hour,
		Ephemeral:      true,
		Fork:           false,
		WarmPool:       true,
		EgressProfiles: []string{provider.EgressTunnel, provider.EgressPlatform},
		Exec:           true,
		PortPreview:    true,
	})
	if dto.Ephemeral == nil || !*dto.Ephemeral {
		t.Fatalf("Ephemeral = %v, want true", dto.Ephemeral)
	}
	if dto.Fork == nil || *dto.Fork {
		t.Fatalf("Fork = %v, want false", dto.Fork)
	}
	if dto.WarmPool == nil || !*dto.WarmPool {
		t.Fatalf("WarmPool = %v, want true", dto.WarmPool)
	}
	if dto.EgressProfiles == nil || !*dto.EgressProfiles {
		t.Fatalf("EgressProfiles = %v, want true", dto.EgressProfiles)
	}
	if dto.Exec == nil || !*dto.Exec {
		t.Fatalf("Exec = %v, want true", dto.Exec)
	}
	if dto.PortPreview == nil || !*dto.PortPreview {
		t.Fatalf("PortPreview = %v, want true", dto.PortPreview)
	}
	drv := gen.SandboxDriver{
		Driver:       gen.SandboxDriverDriver(domain.SandboxDriverE2B),
		DisplayName:  optStr("E2B"),
		Capabilities: dto,
	}
	if drv.DisplayName == nil || *drv.DisplayName != "E2B" {
		t.Fatalf("DisplayName = %v, want E2B", drv.DisplayName)
	}
}

func TestSandboxCheckWarningsClosedEnum(t *testing.T) {
	unknown := "extension_diagnostic"
	if out := sandboxCheckDTO(provider.SandboxCheck{Warnings: []string{unknown}}); out.Warnings != nil {
		t.Fatal("unknown adapter warnings must be omitted")
	}
	out := sandboxCheckDTO(provider.SandboxCheck{Warnings: []string{unknown, "platform_entry_private", unknown, "vercel_plan_unknown"}})
	if out.Warnings == nil || len(*out.Warnings) != 2 || (*out.Warnings)[0] != gen.PlatformEntryPrivate || (*out.Warnings)[1] != gen.VercelPlanUnknown {
		t.Fatal("expected only legacy warning values in their original order")
	}
}

func TestTargetDTOClosedEnumCompatibility(t *testing.T) {
	for _, driver := range []string{"e2b", "vercel", "space", "cubesandbox", "opensandbox", "daytona", "acme-v2"} {
		t.Run(driver, func(t *testing.T) {
			v := &service.TargetView{ID: "original", Type: "sandbox", Sandbox: &service.SandboxTargetView{Driver: driver, ConfigurationRevision: 4, ExtraOptions: map[string]string{"workspace": "team"}}}
			dto, err := targetDTO(v)
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(dto)
			if err != nil {
				t.Fatal(err)
			}
			var legacy struct {
				ID      string                   `json:"id"`
				Sandbox *struct{ Driver string } `json:"sandbox"`
			}
			if err := json.Unmarshal(body, &legacy); err != nil || legacy.ID != "original" {
				t.Fatalf("legacy decode: %v", err)
			}
			if driver == "acme-v2" {
				if legacy.Sandbox != nil || dto.ExtensionSandbox == nil || string(dto.ExtensionSandbox.Driver) != driver || *dto.ExtensionSandbox.ConfigurationRevision != 4 || (*dto.ExtensionSandbox.ExtraOptions)["workspace"] != "team" {
					t.Fatal("extension config must be complete and outside the closed enum")
				}
			} else if legacy.Sandbox == nil || legacy.Sandbox.Driver != driver || dto.ExtensionSandbox != nil {
				t.Fatal("legacy sandbox field changed")
			}
		})
	}
}

func TestSandboxDriverListLegacyView(t *testing.T) {
	drivers := []service.SandboxDriverView{{Driver: "acme-v2", ConfigurationSchema: &domain.SandboxConfigurationSchema{SupportsResourceShape: true}}}
	for _, d := range domain.AllSandboxDriverDescriptors() {
		drivers = append(drivers, service.SandboxDriverView{Driver: d.Driver})
	}
	for _, count := range []int{0, 1, len(drivers)} {
		dto := sandboxDriverListDTO(drivers[:count], true, false)
		raw, err := json.Marshal(dto)
		if err != nil {
			t.Fatal(err)
		}
		var legacy struct {
			Items []struct{ Driver string } `json:"items"`
		}
		if err := json.Unmarshal(raw, &legacy); err != nil || legacy.Items == nil || len(legacy.Items) != max(count-1, 0) {
			t.Fatalf("legacy catalog size %d: %v", count, err)
		}
		for _, driver := range legacy.Items {
			if _, ok := domain.LookupSandboxDriverDescriptor(driver.Driver); !ok {
				t.Fatal("legacy catalog leaked an extension")
			}
		}
		if count > 0 && (dto.ExtensionItems == nil || len(*dto.ExtensionItems) != 1 || (*dto.ExtensionItems)[0].Driver != "acme-v2" || !(*dto.ExtensionItems)[0].ConfigurationSchema.SupportsResourceShape) {
			t.Fatal("extension catalog missing schema")
		}
	}
}

type sandboxSettingsStub struct {
	PlatformService
	input domain.SandboxDriverSettings
}

func (s *sandboxSettingsStub) UpdateSandboxDriverSettings(_ context.Context, in domain.SandboxDriverSettings) (service.SandboxDriverSettingsView, error) {
	s.input = in
	return service.SandboxDriverSettingsView{SandboxDriverSettings: in, Registered: []string{"e2b"}, Revision: 8, ExtensionDrivers: []service.SandboxExtensionDriver{{Key: "acme-v2", Registered: true, Hidden: true}}}, nil
}

func TestSandboxDriverSettingsAPIReadOnlyEcho(t *testing.T) {
	for _, modern := range []bool{false, true} {
		stub := &sandboxSettingsStub{}
		api := &API{Platform: stub}
		body := gen.SandboxDriverSettings{HiddenDrivers: []gen.SandboxDriverSettingsHiddenDrivers{"e2b"}, Revision: ptr(int64(1)), ExtensionDrivers: ptr([]gen.SandboxExtensionDriver{{Key: "ignored", Hidden: true}})}
		if modern {
			body.IfRevision = ptr(int64(7))
			body.ExtensionChanges = ptr(map[string]bool{"acme-v2": true})
		}
		response, err := api.UpdateSandboxDriverSettings(context.Background(), gen.UpdateSandboxDriverSettingsRequestObject{Body: &body})
		if err != nil {
			t.Fatal(err)
		}
		if modern {
			if stub.input.IfRevision == nil || *stub.input.IfRevision != 7 || !stub.input.ExtensionChanges["acme-v2"] {
				t.Fatal("write conditions or extension patch lost")
			}
		} else if stub.input.IfRevision != nil || stub.input.ExtensionChanges != nil {
			t.Fatal("read-only fields used as a write condition")
		}
		out := response.(gen.UpdateSandboxDriverSettings200JSONResponse)
		if out.IfRevision != nil || out.ExtensionChanges != nil || out.Revision == nil || *out.Revision != 8 || len(out.HiddenDrivers) != 1 || out.HiddenDrivers[0] != "e2b" || (*out.ExtensionDrivers)[0].Key != "acme-v2" {
			t.Fatal("incorrect settings response")
		}
	}
}
