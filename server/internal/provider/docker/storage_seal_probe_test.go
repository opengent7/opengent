package docker

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/volume"
)

func TestInspectInstanceStorageReadOnly(t *testing.T) {
	ctx := context.Background()

	type fixture struct {
		container    *container.InspectResponse
		containerErr int
		homeVol      *volume.Volume
		homeErr      int
		workVol      *volume.Volume
		workErr      int
		scope        string
	}

	validFixture := func() fixture {
		labels := map[string]string{
			LabelManaged:        "true",
			LabelInstance:       "ins_probe1",
			LabelTenant:         "tnt_probe1",
			LabelDataProtected:  "true",
			LabelDataGeneration: "4",
			LabelDataOwnerOpID:  "opr_probe_4",
			LabelDataPair:       "pair-1",
		}
		homeLabels := map[string]string{
			LabelManaged:        "true",
			LabelInstance:       "ins_probe1",
			LabelTenant:         "tnt_probe1",
			LabelDataProtected:  "true",
			LabelDataGeneration: "4",
			LabelDataOwnerOpID:  "opr_probe_4",
			LabelDataPair:       "pair-1",
			LabelDataKind:       "home",
		}
		workLabels := map[string]string{
			LabelManaged:        "true",
			LabelInstance:       "ins_probe1",
			LabelTenant:         "tnt_probe1",
			LabelDataProtected:  "true",
			LabelDataGeneration: "4",
			LabelDataOwnerOpID:  "opr_probe_4",
			LabelDataPair:       "pair-1",
			LabelDataKind:       "workspace",
		}
		return fixture{
			container: &container.InspectResponse{
				ID:     "cid-probe-1",
				Config: &container.Config{Labels: labels},
				State:  &container.State{Running: true, Status: container.StateRunning},
				Mounts: []container.MountPoint{
					{Type: mount.TypeVolume, Name: homeVolume("ins_probe1"), Destination: "/home/agent", RW: true},
					{Type: mount.TypeVolume, Name: workVolume("ins_probe1"), Destination: "/workspace", RW: true},
				},
			},
			homeVol: &volume.Volume{
				Name:   homeVolume("ins_probe1"),
				Driver: "local",
				Scope:  "local",
				Labels: homeLabels,
			},
			workVol: &volume.Volume{
				Name:   workVolume("ins_probe1"),
				Driver: "local",
				Scope:  "local",
				Labels: workLabels,
			},
		}
	}

	makeProvider := func(t *testing.T, f fixture) *Provider {
		t.Helper()
		return testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Errorf("non-GET request %s %s forbidden in read-only probe", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1.52/containers/" + containerName("ins_probe1") + "/json":
				if f.containerErr != 0 {
					w.WriteHeader(f.containerErr)
					_, _ = w.Write([]byte(`{"message":"container error"}`))
					return
				}
				if f.container == nil {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message":"not found"}`))
					return
				}
				_ = json.NewEncoder(w).Encode(f.container)
			case "/v1.52/volumes/" + homeVolume("ins_probe1"):
				if f.homeErr != 0 {
					w.WriteHeader(f.homeErr)
					_, _ = w.Write([]byte(`{"message":"volume error"}`))
					return
				}
				if f.homeVol == nil {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message":"not found"}`))
					return
				}
				_ = json.NewEncoder(w).Encode(f.homeVol)
			case "/v1.52/volumes/" + workVolume("ins_probe1"):
				if f.workErr != 0 {
					w.WriteHeader(f.workErr)
					_, _ = w.Write([]byte(`{"message":"volume error"}`))
					return
				}
				if f.workVol == nil {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message":"not found"}`))
					return
				}
				_ = json.NewEncoder(w).Encode(f.workVol)
			default:
				t.Errorf("unexpected docker API path %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		}), Options{Scope: f.scope})
	}

	t.Run("container_and_volumes_present_verified", func(t *testing.T) {
		p := makeProvider(t, validFixture())
		got, err := p.InspectInstanceStorageReadOnly(ctx, StorageSealProbeRequest{
			TenantID:               "tnt_probe1",
			InstanceID:             "ins_probe1",
			ExpectedDataGeneration: 4,
			ExpectedDataOwnerOpID:  "opr_probe_4",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !got.ContainerExists || !got.ContainerRunning || got.ContainerID != "cid-probe-1" ||
			!got.StorageExists || got.AllObjectsAbsent || !got.OwnershipVerified ||
			got.DataGeneration != 4 || got.DataOwnerOpID != "opr_probe_4" {
			t.Fatalf("unexpected probe result: %+v", got)
		}
	})

	t.Run("volume_only_stopped_verified", func(t *testing.T) {
		f := validFixture()
		f.container = nil
		p := makeProvider(t, f)
		got, err := p.InspectInstanceStorageReadOnly(ctx, StorageSealProbeRequest{
			TenantID:               "tnt_probe1",
			InstanceID:             "ins_probe1",
			ExpectedDataGeneration: 4,
			ExpectedDataOwnerOpID:  "opr_probe_4",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.ContainerExists || got.ContainerID != "" || !got.StorageExists || got.AllObjectsAbsent || !got.OwnershipVerified {
			t.Fatalf("unexpected volume-only result: %+v", got)
		}
	})

	t.Run("all_objects_absent", func(t *testing.T) {
		p := makeProvider(t, fixture{})
		got, err := p.InspectInstanceStorageReadOnly(ctx, StorageSealProbeRequest{
			TenantID:   "tnt_probe1",
			InstanceID: "ins_probe1",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.ContainerExists || got.ContainerID != "" || got.StorageExists || !got.AllObjectsAbsent || got.OwnershipVerified {
			t.Fatalf("unexpected absent result: %+v", got)
		}
	})

	t.Run("ownership_mismatch_matrix", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*fixture, *StorageSealProbeRequest)
		}{
			{
				name: "cross_tenant_request",
				mutate: func(_ *fixture, req *StorageSealProbeRequest) {
					req.TenantID = "tnt_other"
				},
			},
			{
				name: "wrong_expected_generation",
				mutate: func(_ *fixture, req *StorageSealProbeRequest) {
					req.ExpectedDataGeneration = 5
				},
			},
			{
				name: "wrong_expected_owner",
				mutate: func(_ *fixture, req *StorageSealProbeRequest) {
					req.ExpectedDataOwnerOpID = "opr_other"
				},
			},
			{
				name: "incomplete_volume_pair",
				mutate: func(f *fixture, _ *StorageSealProbeRequest) {
					f.workVol = nil
				},
			},
			{
				name: "container_without_volumes",
				mutate: func(f *fixture, _ *StorageSealProbeRequest) {
					f.homeVol = nil
					f.workVol = nil
				},
			},
			{
				name: "non_local_volume_driver",
				mutate: func(f *fixture, _ *StorageSealProbeRequest) {
					f.homeVol.Driver = "nfs"
				},
			},
			{
				name: "container_pair_mismatch",
				mutate: func(f *fixture, _ *StorageSealProbeRequest) {
					f.container.Config.Labels[LabelDataPair] = "pair-other"
				},
			},
			{
				name: "readonly_mount_mismatch",
				mutate: func(f *fixture, _ *StorageSealProbeRequest) {
					f.container.Mounts[0].RW = false
				},
			},
			{
				name: "wrong_scope",
				mutate: func(f *fixture, _ *StorageSealProbeRequest) {
					f.scope = "node-b"
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := validFixture()
				req := StorageSealProbeRequest{
					TenantID:               "tnt_probe1",
					InstanceID:             "ins_probe1",
					ExpectedDataGeneration: 4,
					ExpectedDataOwnerOpID:  "opr_probe_4",
				}
				tc.mutate(&f, &req)
				p := makeProvider(t, f)
				got, err := p.InspectInstanceStorageReadOnly(ctx, req)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if got.OwnershipVerified {
					t.Fatalf("expected ownership_verified=false for %s, got %+v", tc.name, got)
				}
			})
		}
	})

	t.Run("daemon_errors_and_invalid_inputs_fail_closed", func(t *testing.T) {
		fContainerErr := validFixture()
		fContainerErr.containerErr = http.StatusInternalServerError
		if _, err := makeProvider(t, fContainerErr).InspectInstanceStorageReadOnly(ctx, StorageSealProbeRequest{InstanceID: "ins_probe1"}); err == nil {
			t.Fatal("expected error on container inspect 500")
		}

		fVolErr := validFixture()
		fVolErr.homeErr = http.StatusInternalServerError
		if _, err := makeProvider(t, fVolErr).InspectInstanceStorageReadOnly(ctx, StorageSealProbeRequest{InstanceID: "ins_probe1"}); err == nil {
			t.Fatal("expected error on volume inspect 500")
		}

		p := makeProvider(t, fixture{})
		for _, badReq := range []StorageSealProbeRequest{
			{InstanceID: ""},
			{InstanceID: "  ins_probe1  "},
			{InstanceID: "../escape"},
			{InstanceID: "ins_probe1", TenantID: "../bad"},
			{InstanceID: "ins_probe1", ExpectedDataGeneration: -1},
		} {
			if _, err := p.InspectInstanceStorageReadOnly(ctx, badReq); err == nil {
				t.Fatalf("expected validation error for %+v", badReq)
			}
		}

		var nilProv *Provider
		if _, err := nilProv.InspectInstanceStorageReadOnly(ctx, StorageSealProbeRequest{InstanceID: "ins_probe1"}); err == nil {
			t.Fatal("expected error on nil provider")
		}
	})
}
