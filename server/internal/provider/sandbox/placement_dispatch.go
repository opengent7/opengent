package sandbox

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
)

type PlacementAction string

const (
	PlacementActionCreateHop               PlacementAction = "P0"
	PlacementActionCandidateProvision      PlacementAction = "P1"
	PlacementActionComputeResetRetainVols  PlacementAction = "P2"
	PlacementActionOfflineTempCapture      PlacementAction = "P3"
	PlacementActionActivateOrWake          PlacementAction = "P4"
	PlacementActionStopOrDeallocate        PlacementAction = "P5"
	PlacementActionDeleteOrPurge           PlacementAction = "P6"
	PlacementActionDrainReleaseCleanFreeze PlacementAction = "P7"
)

var (
	ErrPlacementDispatchUnauthorized = errors.New("placement dispatch unauthorized")
	ErrUnsupportedPlacementAction    = errors.New("unsupported placement action")
)

type PlacementDispatch struct {
	Action              PlacementAction
	TenantID            string
	TargetID            string
	InstanceID          string
	PlacementID         string
	IntentID            string
	OrphanCleanupID     string
	OperationID         string
	MigrationID         string
	AttemptID           string
	FenceSeq            int64
	CredentialVersionID string
	AllowAbsent         bool
	Timeout             time.Duration
}

type PlacementActionRequest struct {
	Ensure *provider.EnsureRequest
	Stop   *provider.StopRequest
	Delete *provider.DeleteRequest
}

type PlacementDispatchVerifier func(ctx context.Context, disp PlacementDispatch) error

func (r *Router) ExecutePlacementAction(
	ctx context.Context,
	disp PlacementDispatch,
	req PlacementActionRequest,
	verify PlacementDispatchVerifier,
) error {
	if disp.TenantID == "" || disp.TargetID == "" || disp.InstanceID == "" {
		return fmt.Errorf("%w: tenant_id, target_id, and instance_id are required", ErrPlacementDispatchUnauthorized)
	}
	if disp.FenceSeq < 1 {
		return fmt.Errorf("%w: fence_seq must be >= 1", ErrPlacementDispatchUnauthorized)
	}
	if verify == nil {
		return fmt.Errorf("%w: placement dispatch verifier is required", ErrPlacementDispatchUnauthorized)
	}
	if err := verify(ctx, disp); err != nil {
		return fmt.Errorf("%w: %w", ErrPlacementDispatchUnauthorized, err)
	}

	t, err := r.Lookup(ctx, disp.TenantID, disp.TargetID)
	if err != nil {
		return fmt.Errorf("load sandbox target %s: %w", disp.TargetID, err)
	}
	d, ok := r.driver(t.Driver)
	if !ok {
		return fmt.Errorf("sandbox driver %s is not available", t.Driver)
	}

	timeout := disp.Timeout
	if timeout <= 0 {
		timeout = r.Timeout
	}
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	key := ""
	if disp.AttemptID != "" {
		key = fmt.Sprintf("placement\x00%s\x00%s\x00%s\x00%s\x00%d",
			disp.Action, disp.TargetID, disp.InstanceID, disp.AttemptID, disp.FenceSeq)
	}

	return r.stopGate.DoRetryOnError(cctx, key, func() error {
		switch disp.Action {
		case PlacementActionCreateHop, PlacementActionCandidateProvision,
			PlacementActionOfflineTempCapture, PlacementActionActivateOrWake,
			PlacementActionDrainReleaseCleanFreeze:
			if req.Ensure == nil {
				return fmt.Errorf("%w: ensure request required for %s", ErrUnsupportedPlacementAction, disp.Action)
			}
			return RedactError(ensureAndDeliver(cctx, d, t, *req.Ensure), t.APIKey)

		case PlacementActionStopOrDeallocate:
			if req.Stop == nil {
				return fmt.Errorf("%w: stop request required for %s", ErrUnsupportedPlacementAction, disp.Action)
			}
			return RedactError(d.Stop(cctx, t, *req.Stop), t.APIKey)

		case PlacementActionComputeResetRetainVols:
			if req.Delete == nil {
				return fmt.Errorf("%w: delete request required for %s", ErrUnsupportedPlacementAction, disp.Action)
			}
			delReq := *req.Delete
			delReq.KeepData = true
			if k, has := d.(DataKeeper); !has || !k.KeepsData() {
				return provider.ErrDataNotProtected
			}
			return RedactError(d.Delete(cctx, t, delReq), t.APIKey)

		case PlacementActionDeleteOrPurge:
			if req.Delete == nil {
				return fmt.Errorf("%w: delete request required for %s", ErrUnsupportedPlacementAction, disp.Action)
			}
			if k, has := d.(DataKeeper); req.Delete.KeepData && (!has || !k.KeepsData()) {
				return provider.ErrDataNotProtected
			}
			return RedactError(d.Delete(cctx, t, *req.Delete), t.APIKey)

		default:
			return fmt.Errorf("%w: %s", ErrUnsupportedPlacementAction, disp.Action)
		}
	})
}
