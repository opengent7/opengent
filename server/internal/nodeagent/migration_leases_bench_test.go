package nodeagent

import (
	"context"
	"fmt"
	"testing"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func BenchmarkMigrationLeaseSync(b *testing.B) {
	const numExisting = 500
	seedStore := func(b *testing.B, dir string) *MigrationLeaseStore {
		b.Helper()
		s := NewMigrationLeaseStore()
		for i := range numExisting {
			inst := fmt.Sprintf("ins_%04d", i)
			if err := s.Sync(&tunnelv1.SyncMigrationLease{
				InstanceId:             inst,
				MigrationId:            fmt.Sprintf("mig_%04d", i),
				MigrationLeaseId:       fmt.Sprintf("nml_%04d", i),
				MigrationLeaseRole:     tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:      10,
				ExpectedDataGeneration: 2,
				ExpectedDataOwnerOpId:  "op_owner",
			}); err != nil {
				b.Fatal(err)
			}
			if err := s.Sync(&tunnelv1.SyncMigrationLease{
				InstanceId:        inst,
				MigrationId:       fmt.Sprintf("mig_old_%04d", i),
				MigrationLeaseId:  fmt.Sprintf("nml_old_%04d", i),
				MigrationFenceSeq: 5,
				Revoke:            true,
			}); err != nil {
				b.Fatal(err)
			}
		}
		if dir != "" {
			if err := NewFileMigrationLeaseWALStore(dir).Save(context.Background(), buildBenchSnapshot(b, s, numExisting)); err != nil {
				b.Fatal(err)
			}
			reloaded := NewMigrationLeaseStore()
			if err := reloaded.LoadFromDir(dir); err != nil {
				b.Fatal(err)
			}
			return reloaded
		}
		return s
	}

	b.Run("Normal_NewUpdates_N500_InMemory", func(b *testing.B) {
		s := seedStore(b, "")
		fence := uint64(11)
		b.ResetTimer()
		for range b.N {
			fence++
			if err := s.Sync(&tunnelv1.SyncMigrationLease{
				InstanceId:             "ins_0000",
				MigrationId:            "mig_0000",
				MigrationLeaseId:       "nml_0000",
				MigrationLeaseRole:     tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:      fence,
				ExpectedDataGeneration: 2,
				ExpectedDataOwnerOpId:  "op_owner",
			}); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Normal_NoOpResync_N500_DiskWAL", func(b *testing.B) {
		s := seedStore(b, b.TempDir())
		req := &tunnelv1.SyncMigrationLease{
			InstanceId:             "ins_0000",
			MigrationId:            "mig_0000",
			MigrationLeaseId:       "nml_0000",
			MigrationLeaseRole:     tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
			MigrationFenceSeq:      11,
			ExpectedDataGeneration: 2,
			ExpectedDataOwnerOpId:  "op_owner",
		}
		if err := s.Sync(req); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for range b.N {
			if err := s.Sync(req); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Normal_NoOpRevoke_N500_DiskWAL", func(b *testing.B) {
		s := seedStore(b, b.TempDir())
		req := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_0000",
			MigrationId:       "mig_0000",
			MigrationLeaseId:  "nml_0000",
			MigrationFenceSeq: 12,
			Revoke:            true,
		}
		if err := s.Sync(req); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for range b.N {
			if err := s.Sync(req); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Bad_StaleFenceReject_N500", func(b *testing.B) {
		s := seedStore(b, "")
		req := &tunnelv1.SyncMigrationLease{
			InstanceId:         "ins_0000",
			MigrationId:        "mig_0000",
			MigrationLeaseId:   "nml_0000",
			MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
			MigrationFenceSeq:  3,
		}
		b.ResetTimer()
		for range b.N {
			if err := s.Sync(req); err == nil {
				b.Fatal("expected stale fence error")
			}
		}
	})
}

func buildBenchSnapshot(b *testing.B, s *MigrationLeaseStore, n int) MigrationLeaseWALSnapshot {
	b.Helper()
	leases := make(map[string]map[string]*MigrationLeaseRecord, n)
	revoked := make(map[string]map[string]uint64, n)
	for i := range n {
		inst := fmt.Sprintf("ins_%04d", i)
		leaseID := fmt.Sprintf("nml_%04d", i)
		rec, ok := s.Get(inst, leaseID)
		if !ok {
			b.Fatalf("missing seeded lease %s/%s", inst, leaseID)
		}
		cp := rec
		leases[inst] = map[string]*MigrationLeaseRecord{leaseID: &cp}
		revoked[inst] = map[string]uint64{fmt.Sprintf("nml_old_%04d", i): 5}
	}
	return MigrationLeaseWALSnapshot{
		Version:               1,
		ActiveMigrationLeases: leases,
		RevokedFences:         revoked,
	}
}
