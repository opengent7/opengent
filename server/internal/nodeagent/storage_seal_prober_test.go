package nodeagent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type inspectableFakeProvider struct {
	*fakeProvider
	result  docker.StorageSealProbeResult
	err     error
	lastReq docker.StorageSealProbeRequest
	calls   int
}

func (p *inspectableFakeProvider) InspectInstanceStorageReadOnly(_ context.Context, req docker.StorageSealProbeRequest) (docker.StorageSealProbeResult, error) {
	p.calls++
	p.lastReq = req
	if p.err != nil {
		return docker.StorageSealProbeResult{}, p.err
	}
	return p.result, nil
}

func TestProviderStorageSealProberMatrix(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, tc := range []struct {
		name              string
		prov              Provider
		wireProber        bool
		req               *tunnelv1.ProbeInstanceStorageSealRequest
		wantOK            bool
		wantErrPrefix     string
		wantMode          string
		wantPvcExists     bool
		wantAllAbsent     bool
		wantOwnership     bool
		wantCurrentPodUID string
		wantDataGen       int32
		wantDataOwner     string
	}{
		{
			name: "container_and_volume_present",
			prov: &inspectableFakeProvider{
				fakeProvider: newFake(),
				result: docker.StorageSealProbeResult{
					ContainerExists:   true,
					ContainerRunning:  true,
					ContainerID:       "cid-running-1",
					StorageExists:     true,
					AllObjectsAbsent:  false,
					DataGeneration:    3,
					DataOwnerOpID:     "opr_3",
					OwnershipVerified: true,
				},
			},
			wireProber: true,
			req: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:              "req-1",
				TenantId:               "tnt_1",
				ProjectId:              "prj_1",
				InstanceId:             "ins_1",
				ExpectedDataGeneration: 3,
				ExpectedDataOwnerOpId:  "opr_3",
			},
			wantOK:            true,
			wantMode:          "local_digest_readonly",
			wantPvcExists:     true,
			wantAllAbsent:     false,
			wantOwnership:     true,
			wantCurrentPodUID: "cid-running-1",
			wantDataGen:       3,
			wantDataOwner:     "opr_3",
		},
		{
			name: "volume_only_stopped",
			prov: &inspectableFakeProvider{
				fakeProvider: newFake(),
				result: docker.StorageSealProbeResult{
					ContainerExists:   false,
					ContainerID:       "",
					StorageExists:     true,
					AllObjectsAbsent:  false,
					DataGeneration:    2,
					DataOwnerOpID:     "opr_2",
					OwnershipVerified: true,
				},
			},
			wireProber: true,
			req: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "req-2",
				TenantId:   "tnt_1",
				InstanceId: "ins_2",
			},
			wantOK:            true,
			wantMode:          "local_digest_readonly",
			wantPvcExists:     true,
			wantAllAbsent:     false,
			wantOwnership:     true,
			wantCurrentPodUID: "",
			wantDataGen:       2,
			wantDataOwner:     "opr_2",
		},
		{
			name: "all_absent",
			prov: &inspectableFakeProvider{
				fakeProvider: newFake(),
				result: docker.StorageSealProbeResult{
					AllObjectsAbsent: true,
				},
			},
			wireProber: true,
			req: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "req-3",
				TenantId:   "tnt_1",
				InstanceId: "ins_3",
			},
			wantOK:            true,
			wantMode:          "local_digest_readonly",
			wantPvcExists:     false,
			wantAllAbsent:     true,
			wantOwnership:     false,
			wantCurrentPodUID: "",
		},
		{
			name: "ownership_mismatch",
			prov: &inspectableFakeProvider{
				fakeProvider: newFake(),
				result: docker.StorageSealProbeResult{
					ContainerExists:   true,
					ContainerID:       "cid-foreign",
					StorageExists:     true,
					AllObjectsAbsent:  false,
					OwnershipVerified: false,
				},
			},
			wireProber: true,
			req: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "req-4",
				TenantId:   "tnt_wrong",
				InstanceId: "ins_4",
			},
			wantOK:            true,
			wantMode:          "local_digest_readonly",
			wantPvcExists:     true,
			wantAllAbsent:     false,
			wantOwnership:     false,
			wantCurrentPodUID: "cid-foreign",
		},
		{
			name: "provider_error_fails_closed",
			prov: &inspectableFakeProvider{
				fakeProvider: newFake(),
				err:          errors.New("docker socket unavailable"),
			},
			wireProber: true,
			req: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "req-5",
				InstanceId: "ins_5",
			},
			wantOK:        false,
			wantErrPrefix: "PROBE_FAILED:",
		},
		{
			name:       "unsupported_provider_fails_closed",
			prov:       newFake(),
			wireProber: true,
			req: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "req-6",
				InstanceId: "ins_6",
			},
			wantOK:        false,
			wantErrPrefix: "PROBE_FAILED:",
		},
		{
			name:       "nil_provider_fails_closed",
			prov:       nil,
			wireProber: true,
			req: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "req-7",
				InstanceId: "ins_7",
			},
			wantOK:        false,
			wantErrPrefix: "PROBE_FAILED:",
		},
		{
			name:       "empty_instance_id_fails_closed",
			prov:       &inspectableFakeProvider{fakeProvider: newFake()},
			wireProber: true,
			req: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "req-8",
				InstanceId: "   ",
			},
			wantOK:        false,
			wantErrPrefix: "PROBE_FAILED: instance_id is required",
		},
		{
			name:       "nil_prober_on_agent_fails_closed",
			prov:       newFake(),
			wireProber: false,
			req: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "req-9",
				InstanceId: "ins_9",
			},
			wantOK:        false,
			wantErrPrefix: "STORAGE_SEAL_PROBER_UNSUPPORTED",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := New(tc.prov, "", logger)
			sender := &captureSender{}
			a.SetSender(sender)
			if tc.wireProber {
				a.SetMigrationHandlers(NewProviderStorageSealProber(tc.prov), nil)
			}

			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: tc.req,
				},
			})
			a.Wait()
			if len(sender.msgs) != 1 {
				t.Fatalf("expected 1 message, got %d", len(sender.msgs))
			}
			res := sender.msgs[0].GetProbeInstanceStorageSealResult()
			if res == nil {
				t.Fatalf("expected ProbeInstanceStorageSealResult, got %+v", sender.msgs[0])
			}
			if res.GetRequestId() != tc.req.GetRequestId() {
				t.Fatalf("request_id = %q, want %q", res.GetRequestId(), tc.req.GetRequestId())
			}
			if res.GetOk() != tc.wantOK {
				t.Fatalf("ok = %v, want %v (resp=%+v)", res.GetOk(), tc.wantOK, res)
			}
			if !tc.wantOK {
				if !strings.HasPrefix(res.GetErrorCode(), tc.wantErrPrefix) {
					t.Fatalf("error_code = %q, want prefix %q", res.GetErrorCode(), tc.wantErrPrefix)
				}
				return
			}
			if res.GetStorageSealMode() != tc.wantMode ||
				res.GetPvcExists() != tc.wantPvcExists ||
				res.GetAllObjectsAbsent() != tc.wantAllAbsent ||
				res.GetOwnershipVerified() != tc.wantOwnership ||
				res.GetCurrentPodUid() != tc.wantCurrentPodUID ||
				res.GetCrDataGeneration() != tc.wantDataGen ||
				res.GetCrDataOwnerOpId() != tc.wantDataOwner {
				t.Fatalf("unexpected probe response: %+v", res)
			}
		})
	}
}
