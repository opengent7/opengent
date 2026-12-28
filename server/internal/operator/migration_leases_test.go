package operator

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type opCaptureSender struct {
	mu   sync.Mutex
	msgs []*tunnelv1.AgentMessage
}

func (s *opCaptureSender) Send(_ context.Context, msg *tunnelv1.AgentMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = append(s.msgs, msg)
	return nil
}

type fakeOpSealer struct {
	identityMismatch bool
}

func (f *fakeOpSealer) AcquireSeal(_ context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	return SourceVolumeSealReport{VolumeTreeDigest: "sha256:k8s", ReadOnlySealed: true, SealedCRUID: "cr-uid-1"}, nil
}

func (f *fakeOpSealer) VerifyDigest(_ context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	return SourceVolumeSealReport{IdentityMismatch: f.identityMismatch, ErrorMessage: "CR UID changed"}, nil
}

func (f *fakeOpSealer) ReleaseSeal(_ context.Context, _ *tunnelv1.VerifySourceVolumeSeal) error {
	return nil
}

func TestOperatorMigrationLeaseAndSealHandlers(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := &Agent{logger: logger}
	sender := &opCaptureSender{}
	a.SetSender(sender)
	a.SetMigrationHandlers(nil, &fakeOpSealer{identityMismatch: true})

	ctx := context.Background()
	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:          "kreq-1",
				InstanceId:         "ins_k1",
				MigrationId:        "mig_k1",
				MigrationLeaseId:   "nml_k1",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:  2,
			},
		},
	})
	if len(sender.msgs) != 1 || !sender.msgs[0].GetSyncMigrationLeaseResult().GetOk() {
		t.Fatalf("expected sync lease ok, got %+v", sender.msgs)
	}

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
			ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "probe-1",
				InstanceId: "ins_k1",
			},
		},
	})
	if len(sender.msgs) != 2 || !sender.msgs[1].GetProbeInstanceStorageSealResult().GetOk() {
		t.Fatalf("expected probe ok, got %+v", sender.msgs)
	}

	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
			VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
				OperationId:        "opr_k1.1",
				InstanceId:         "ins_k1",
				MigrationId:        "mig_k1",
				MigrationLeaseId:   "nml_k1",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:  2,
				Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST,
			},
		},
	})
	res := sender.msgs[2].GetResult()
	if res == nil || res.GetOk() || res.GetErrorCode() != "SOURCE_IDENTITY_MISMATCH" {
		t.Fatalf("expected SOURCE_IDENTITY_MISMATCH, got %+v", res)
	}
}
