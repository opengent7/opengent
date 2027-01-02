package systemd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/docker"
)

func TestInspectInstanceStorageReadOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("active_and_stopped_protected_instance_verified", func(t *testing.T) {
		p, s := newDataTestProvider(t, nil)
		if err := protectedEnsure(p, s, 2, "op_create_2", true); err != nil {
			t.Fatal(err)
		}
		got, err := p.InspectInstanceStorageReadOnly(ctx, docker.StorageSealProbeRequest{
			TenantID:               s.TenantID,
			InstanceID:             s.InstanceID,
			ExpectedDataGeneration: 2,
			ExpectedDataOwnerOpID:  "op_create_2",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !got.ContainerExists || !got.ContainerRunning || got.ContainerID != "stable" ||
			!got.StorageExists || got.AllObjectsAbsent || !got.OwnershipVerified ||
			got.DataGeneration != 2 || got.DataOwnerOpID != "op_create_2" {
			t.Fatalf("unexpected active systemd probe result: %+v", got)
		}

		if err := p.Stop(ctx, s.InstanceID, 0); err != nil {
			t.Fatal(err)
		}
		gotStopped, err := p.InspectInstanceStorageReadOnly(ctx, docker.StorageSealProbeRequest{
			TenantID:               s.TenantID,
			InstanceID:             s.InstanceID,
			ExpectedDataGeneration: 2,
			ExpectedDataOwnerOpID:  "op_create_2",
		})
		if err != nil {
			t.Fatalf("unexpected error on stopped probe: %v", err)
		}
		if gotStopped.ContainerRunning || gotStopped.ContainerID != "" ||
			!gotStopped.StorageExists || gotStopped.AllObjectsAbsent || !gotStopped.OwnershipVerified {
			t.Fatalf("unexpected stopped systemd probe result: %+v", gotStopped)
		}
	})

	t.Run("all_absent_is_strictly_readonly_and_does_not_create_dirs", func(t *testing.T) {
		base := t.TempDir()
		dataDir := filepath.Join(base, "nonexistent-data")
		unitDir := filepath.Join(base, "nonexistent-units")
		var cmds []string
		host := &fakeHost{active: map[string]bool{}}
		p, err := New(Options{
			DataDir: dataDir,
			UnitDir: unitDir,
			RunDir:  filepath.Join(base, "nonexistent-run"),
			Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
				cmds = append(cmds, name+" "+strings.Join(args, " "))
				return host.run(ctx, name, args...)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		got, err := p.InspectInstanceStorageReadOnly(ctx, docker.StorageSealProbeRequest{
			TenantID:   "tnt_clean",
			InstanceID: "ins_clean",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.ContainerExists || got.ContainerID != "" || got.StorageExists || !got.AllObjectsAbsent || got.OwnershipVerified {
			t.Fatalf("unexpected absent result: %+v", got)
		}
		if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read-only probe created DataDir: err=%v", err)
		}
		for _, cmd := range cmds {
			if !strings.HasPrefix(cmd, "systemctl show ") {
				t.Fatalf("unexpected mutating command during read-only probe: %q", cmd)
			}
		}
	})

	t.Run("ownership_mismatch_and_untracked_dir", func(t *testing.T) {
		p, s := newDataTestProvider(t, nil)
		if err := protectedEnsure(p, s, 2, "op_create_2", true); err != nil {
			t.Fatal(err)
		}

		for _, tc := range []struct {
			name string
			req  docker.StorageSealProbeRequest
		}{
			{
				name: "cross_tenant",
				req:  docker.StorageSealProbeRequest{TenantID: "tnt_other", InstanceID: s.InstanceID, ExpectedDataGeneration: 2, ExpectedDataOwnerOpID: "op_create_2"},
			},
			{
				name: "wrong_generation",
				req:  docker.StorageSealProbeRequest{TenantID: s.TenantID, InstanceID: s.InstanceID, ExpectedDataGeneration: 3, ExpectedDataOwnerOpID: "op_create_2"},
			},
			{
				name: "wrong_owner",
				req:  docker.StorageSealProbeRequest{TenantID: s.TenantID, InstanceID: s.InstanceID, ExpectedDataGeneration: 2, ExpectedDataOwnerOpID: "op_other"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, err := p.InspectInstanceStorageReadOnly(ctx, tc.req)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if got.OwnershipVerified {
					t.Fatalf("expected ownership_verified=false for %s, got %+v", tc.name, got)
				}
			})
		}

		untrackedDir := p.instanceDir("ins_untracked")
		if err := os.MkdirAll(untrackedDir, 0o700); err != nil {
			t.Fatal(err)
		}
		gotUntracked, err := p.InspectInstanceStorageReadOnly(ctx, docker.StorageSealProbeRequest{
			TenantID:   s.TenantID,
			InstanceID: "ins_untracked",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !gotUntracked.StorageExists || gotUntracked.AllObjectsAbsent || gotUntracked.OwnershipVerified {
			t.Fatalf("untracked dir must report storage_exists=true, all_objects_absent=false, ownership_verified=false: %+v", gotUntracked)
		}
	})

	t.Run("systemctl_error_and_invalid_inputs_fail_closed", func(t *testing.T) {
		base := t.TempDir()
		p, err := New(Options{
			DataDir: filepath.Join(base, "data"),
			UnitDir: filepath.Join(base, "units"),
			Run: func(context.Context, string, ...string) ([]byte, error) {
				return nil, errors.New("dbus unavailable")
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.InspectInstanceStorageReadOnly(ctx, docker.StorageSealProbeRequest{InstanceID: "ins_err"}); err == nil {
			t.Fatal("expected error when systemctl fails")
		}
		for _, badReq := range []docker.StorageSealProbeRequest{
			{InstanceID: ""},
			{InstanceID: " ins_err "},
			{InstanceID: "../bad"},
			{InstanceID: "ins_err", TenantID: "../bad"},
			{InstanceID: "ins_err", ExpectedDataGeneration: -1},
		} {
			if _, err := p.InspectInstanceStorageReadOnly(ctx, badReq); err == nil {
				t.Fatalf("expected validation error for %+v", badReq)
			}
		}
		var nilProv *Provider
		if _, err := nilProv.InspectInstanceStorageReadOnly(ctx, docker.StorageSealProbeRequest{InstanceID: "ins_err"}); err == nil {
			t.Fatal("expected error on nil systemd provider")
		}
	})
}
