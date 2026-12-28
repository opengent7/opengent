package tunnel

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestMigrationStreamTargetValidationAndOwnerKey(t *testing.T) {
	sbCandidate := MigrationStreamTarget{
		Purpose:     tunnelv1.MigrationStreamPurpose_MIGRATION_STREAM_PURPOSE_SANDBOX_CANDIDATE_RESTORE,
		MigrationID: "mig_1",
		PlacementID: "plm_1",
	}
	if err := sbCandidate.Validate(MigrationManagementPort); err != nil {
		t.Fatalf("valid sandbox candidate rejected: %v", err)
	}
	if err := sbCandidate.Validate(7443); !errors.Is(err, ErrInvalidMigrationTarget) {
		t.Fatalf("non-7444 port must be rejected, got %v", err)
	}
	if got := sbCandidate.OwnerKey("nod_1", "ins_1"); got != "plm_1" {
		t.Fatalf("sandbox candidate owner key = %q, want plm_1", got)
	}

	sbSource := MigrationStreamTarget{
		Purpose:     tunnelv1.MigrationStreamPurpose_MIGRATION_STREAM_PURPOSE_SANDBOX_PRE_CUTOVER_SOURCE_MANAGE,
		MigrationID: "mig_1",
		PlacementID: "plm_src",
	}
	if got := sbSource.OwnerKey("nod_1", "ins_1"); got != "ins_1" {
		t.Fatalf("sandbox source owner key = %q, want ins_1", got)
	}

	nodeDigest := MigrationStreamTarget{
		Purpose:           tunnelv1.MigrationStreamPurpose_MIGRATION_STREAM_PURPOSE_RETIRED_SOURCE_DIGEST_VERIFY,
		MigrationID:       "mig_1",
		LeaseID:           "nml_1",
		LeaseRole:         tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
		MigrationFenceSeq: 4,
	}
	if err := nodeDigest.Validate(MigrationManagementPort); err != nil {
		t.Fatalf("valid node digest target rejected: %v", err)
	}
	if got := nodeDigest.OwnerKey("nod_1", "ins_1"); got != "nod_1" {
		t.Fatalf("node digest owner key = %q, want nod_1", got)
	}
}

func TestDialErrorCodeRoundTripClassification(t *testing.T) {
	cases := []struct {
		name         string
		in           error
		wantCode     string
		checkDecoded func(error) bool
	}{
		{"stale session", errInstanceSessionStale, dialErrCodeStaleSession, func(e error) bool { return errors.Is(e, errInstanceSessionStale) }},
		{"offline before send", errors.Join(ErrExplicitRejection, ErrNodeOffline), dialErrCodeOfflineBeforeSend, IsOfflineBeforeSend},
		{"auth denied", ErrNotPermitted, dialErrCodeAuthDenied, func(e error) bool { return errors.Is(e, ErrNotPermitted) }},
		{"invalid target", ErrInvalidMigrationTarget, dialErrCodeInvalidTarget, func(e error) bool { return errors.Is(e, ErrInvalidMigrationTarget) }},
		{"post delivery offline", ErrNodeOffline, dialErrCodeDialFailed, func(e error) bool { return errors.Is(e, ErrNodeOffline) && !IsOfflineBeforeSend(e) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg, code := classifyDialErrorCode(tc.in)
			if code != tc.wantCode {
				t.Fatalf("code = %q, want %q", code, tc.wantCode)
			}
			decoded := decodeDialFrameError("nod_1", "ins_1", &tunnelv1.DataFrame{Error: msg, ErrorCode: code})
			if !tc.checkDecoded(decoded) {
				t.Fatalf("decoded error %v failed predicate", decoded)
			}
		})
	}
}

type fakeMigrationPeer struct {
	calls int
	fn    func(attempt int) (net.Conn, error)
}

func (f *fakeMigrationPeer) Send(context.Context, string, *tunnelv1.ControlMessage) error { return nil }

func (f *fakeMigrationPeer) OpenStream(context.Context, string, string, uint32) (net.Conn, error) {
	return nil, ErrNodeOffline
}

func (f *fakeMigrationPeer) OpenMigrationStream(_ context.Context, _, _ string, _ uint32, _ MigrationStreamTarget) (net.Conn, error) {
	f.calls++
	return f.fn(f.calls)
}

type staticOwners struct {
	owner string
}

func (s staticOwners) Get(context.Context, string) (string, bool, error)        { return s.owner, true, nil }
func (s staticOwners) Set(context.Context, string, string, time.Duration) error { return nil }
func (s staticOwners) CompareAndExpire(context.Context, string, string, time.Duration) (bool, error) {
	return true, nil
}

func (s staticOwners) CompareAndDelete(context.Context, string, string) (bool, error) {
	return true, nil
}

func TestRouterOpenMigrationStreamBoundedRetryAndNoPostDeliveryRetry(t *testing.T) {
	hub := NewHub(HubConfig{Owners: staticOwners{owner: "peer-1"}, Self: "self-1"})
	target := MigrationStreamTarget{
		Purpose:     tunnelv1.MigrationStreamPurpose_MIGRATION_STREAM_PURPOSE_SANDBOX_CANDIDATE_RESTORE,
		MigrationID: "mig_1",
		PlacementID: "plm_1",
	}

	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close() }()
	defer func() { _ = c2.Close() }()
	peer := &fakeMigrationPeer{fn: func(attempt int) (net.Conn, error) {
		if attempt == 1 {
			return nil, errInstanceSessionStale
		}
		if attempt == 2 {
			return nil, errors.Join(ErrExplicitRejection, ErrNodeOffline)
		}
		return c1, nil
	}}
	r := &Router{Hub: hub, Self: "self-1", Peers: func(string) (NodeControl, error) { return peer, nil }}
	got, err := r.OpenMigrationStream(context.Background(), "nod_1", "ins_1", MigrationManagementPort, target)
	if err != nil || got != c1 || peer.calls != 3 {
		t.Fatalf("expected success on 3rd attempt: conn=%v err=%v calls=%d", got, err, peer.calls)
	}

	peerNoRetry := &fakeMigrationPeer{fn: func(int) (net.Conn, error) { return nil, ErrNodeOffline }}
	r2 := &Router{Hub: hub, Self: "self-1", Peers: func(string) (NodeControl, error) { return peerNoRetry, nil }}
	if _, err := r2.OpenMigrationStream(context.Background(), "nod_1", "ins_1", MigrationManagementPort, target); !errors.Is(err, ErrNodeOffline) || peerNoRetry.calls != 1 {
		t.Fatalf("expected 1 attempt without retry on post-delivery error, got calls=%d err=%v", peerNoRetry.calls, err)
	}
}

func TestFenceLeaseTrackerTenSecondExpiry(t *testing.T) {
	t0 := time.Now()
	tr := NewFenceLeaseTracker(t0, 0)
	if tr.Expired(t0.Add(9 * time.Second)) {
		t.Fatal("lease expired before 10s")
	}
	if !tr.Expired(t0.Add(10 * time.Second)) {
		t.Fatal("lease did not expire at 10s")
	}
	tr.Refresh(t0.Add(8 * time.Second))
	if tr.Expired(t0.Add(17 * time.Second)) {
		t.Fatal("refreshed lease expired early")
	}
	if !tr.Expired(t0.Add(18 * time.Second)) {
		t.Fatal("refreshed lease did not expire after 10s")
	}
}
