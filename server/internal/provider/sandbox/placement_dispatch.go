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
	Action                      PlacementAction
	TenantID                    string
	TargetID                    string
	InstanceID                  string
	PlacementID                 string
	IntentID                    string
	OrphanCleanupID             string
	OperationID                 string
	MigrationID                 string
	AttemptID                   string
	FenceSeq                    int64
	CredentialVersionID         string
	ExpectedDriver              string
	ExpectedConfigRevision      int64
	ResolvedDriver              string
	ResolvedConfigRevision      int64
	ResolvedCredentialVersionID string
	AllowAbsent                 bool
	Timeout                     time.Duration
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
	if err := validatePlacementActionRequest(disp, req); err != nil {
		return err
	}
	if verify == nil {
		return fmt.Errorf("%w: placement dispatch verifier is required", ErrPlacementDispatchUnauthorized)
	}
	if r.Lookup == nil {
		return fmt.Errorf("%w: sandbox target lookup is not configured", ErrPlacementDispatchUnauthorized)
	}

	t, err := r.Lookup(ctx, disp.TenantID, disp.TargetID)
	if err != nil {
		return fmt.Errorf("load sandbox target %s: %w", disp.TargetID, err)
	}
	if disp.ExpectedDriver != "" && t.Driver != disp.ExpectedDriver {
		return fmt.Errorf("%w: resolved target driver %q does not match expected %q", ErrPlacementDispatchUnauthorized, t.Driver, disp.ExpectedDriver)
	}
	if disp.ExpectedConfigRevision > 0 && t.ConfigurationRevision != disp.ExpectedConfigRevision {
		return fmt.Errorf("%w: resolved target configuration_revision %d does not match expected %d", ErrPlacementDispatchUnauthorized, t.ConfigurationRevision, disp.ExpectedConfigRevision)
	}
	if disp.CredentialVersionID != "" && t.CredentialVersionID != disp.CredentialVersionID {
		return fmt.Errorf("%w: resolved target credential_version_id %q does not match expected %q", ErrPlacementDispatchUnauthorized, t.CredentialVersionID, disp.CredentialVersionID)
	}
	disp.ResolvedDriver = t.Driver
	disp.ResolvedConfigRevision = t.ConfigurationRevision
	disp.ResolvedCredentialVersionID = t.CredentialVersionID
	if err := verify(ctx, disp); err != nil {
		return fmt.Errorf("%w: %w", ErrPlacementDispatchUnauthorized, err)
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

	fenceSeq := uint64(disp.FenceSeq) //nolint:gosec // FenceSeq validated >= 1
	switch disp.Action {
	case PlacementActionCreateHop, PlacementActionCandidateProvision,
		PlacementActionOfflineTempCapture, PlacementActionActivateOrWake,
		PlacementActionDrainReleaseCleanFreeze:
		if req.Ensure == nil {
			return fmt.Errorf("%w: ensure request required for %s", ErrUnsupportedPlacementAction, disp.Action)
		}
		ensureReq := *req.Ensure
		if err := validatePlacementRequestBinding(disp, ensureReq.Instance, ensureReq.AttemptID, ensureReq.FenceSeq); err != nil {
			return err
		}
		ensureReq.Instance.ID = disp.InstanceID
		ensureReq.Instance.TenantID = disp.TenantID
		ensureReq.Instance.TargetID = disp.TargetID
		ensureReq.AttemptID = disp.AttemptID
		ensureReq.FenceSeq = fenceSeq
		if disp.Action == PlacementActionActivateOrWake && ensureReq.ExpectedProviderHandle != "" {
			ensureReq.AllowCreateData = false
		}
		origCallback := ensureReq.OnCreatedHandle
		handle, err := r.stopGate.DoWithHandleRetryOnError(cctx, key, func() (string, error) {
			var captured string
			innerReq := ensureReq
			if origCallback != nil {
				innerReq.OnCreatedHandle = func(h string) { captured = h }
			}
			if eerr := ensureAndDeliver(cctx, d, t, innerReq); eerr != nil {
				return "", RedactError(eerr, t.APIKey)
			}
			return captured, nil
		})
		if err != nil {
			return err
		}
		if origCallback != nil && handle != "" {
			origCallback(handle)
		}
		return nil
	}

	return r.stopGate.DoRetryOnError(cctx, key, func() error {
		switch disp.Action {
		case PlacementActionStopOrDeallocate:
			if req.Stop == nil {
				return fmt.Errorf("%w: stop request required for %s", ErrUnsupportedPlacementAction, disp.Action)
			}
			stopReq := *req.Stop
			if err := validatePlacementRequestBinding(disp, stopReq.Instance, stopReq.AttemptID, stopReq.FenceSeq); err != nil {
				return err
			}
			stopReq.Instance.ID = disp.InstanceID
			stopReq.Instance.TenantID = disp.TenantID
			stopReq.Instance.TargetID = disp.TargetID
			stopReq.AttemptID = disp.AttemptID
			stopReq.FenceSeq = fenceSeq
			return RedactError(d.Stop(cctx, t, stopReq), t.APIKey)

		case PlacementActionComputeResetRetainVols:
			if req.Delete == nil {
				return fmt.Errorf("%w: delete request required for %s", ErrUnsupportedPlacementAction, disp.Action)
			}
			delReq := *req.Delete
			if err := validatePlacementRequestBinding(disp, delReq.Instance, delReq.AttemptID, delReq.FenceSeq); err != nil {
				return err
			}
			delReq.Instance.ID = disp.InstanceID
			delReq.Instance.TenantID = disp.TenantID
			delReq.Instance.TargetID = disp.TargetID
			delReq.AttemptID = disp.AttemptID
			delReq.FenceSeq = fenceSeq
			delReq.KeepData = true
			if k, has := d.(DataKeeper); !has || !k.KeepsData() {
				return provider.ErrDataNotProtected
			}
			return RedactError(d.Delete(cctx, t, delReq), t.APIKey)

		case PlacementActionDeleteOrPurge:
			if req.Delete == nil {
				return fmt.Errorf("%w: delete request required for %s", ErrUnsupportedPlacementAction, disp.Action)
			}
			delReq := *req.Delete
			if err := validatePlacementRequestBinding(disp, delReq.Instance, delReq.AttemptID, delReq.FenceSeq); err != nil {
				return err
			}
			delReq.Instance.ID = disp.InstanceID
			delReq.Instance.TenantID = disp.TenantID
			delReq.Instance.TargetID = disp.TargetID
			delReq.AttemptID = disp.AttemptID
			delReq.FenceSeq = fenceSeq
			if k, has := d.(DataKeeper); delReq.KeepData && (!has || !k.KeepsData()) {
				return provider.ErrDataNotProtected
			}
			return RedactError(d.Delete(cctx, t, delReq), t.APIKey)

		default:
			return fmt.Errorf("%w: %s", ErrUnsupportedPlacementAction, disp.Action)
		}
	})
}

func validatePlacementActionRequest(disp PlacementDispatch, req PlacementActionRequest) error {
	switch disp.Action {
	case PlacementActionCreateHop, PlacementActionCandidateProvision,
		PlacementActionOfflineTempCapture, PlacementActionActivateOrWake,
		PlacementActionDrainReleaseCleanFreeze:
		if req.Ensure == nil {
			return fmt.Errorf("%w: ensure request required for %s", ErrUnsupportedPlacementAction, disp.Action)
		}
		return validatePlacementRequestBinding(disp, req.Ensure.Instance, req.Ensure.AttemptID, req.Ensure.FenceSeq)
	case PlacementActionStopOrDeallocate:
		if req.Stop == nil {
			return fmt.Errorf("%w: stop request required for %s", ErrUnsupportedPlacementAction, disp.Action)
		}
		return validatePlacementRequestBinding(disp, req.Stop.Instance, req.Stop.AttemptID, req.Stop.FenceSeq)
	case PlacementActionComputeResetRetainVols, PlacementActionDeleteOrPurge:
		if req.Delete == nil {
			return fmt.Errorf("%w: delete request required for %s", ErrUnsupportedPlacementAction, disp.Action)
		}
		return validatePlacementRequestBinding(disp, req.Delete.Instance, req.Delete.AttemptID, req.Delete.FenceSeq)
	default:
		return fmt.Errorf("%w: %s", ErrUnsupportedPlacementAction, disp.Action)
	}
}

func validatePlacementRequestBinding(disp PlacementDispatch, ref provider.Instance, attemptID string, fenceSeq uint64) error {
	if ref.ID != "" && ref.ID != disp.InstanceID {
		return fmt.Errorf("%w: request instance_id %q does not match dispatch %q", ErrPlacementDispatchUnauthorized, ref.ID, disp.InstanceID)
	}
	if ref.TenantID != "" && ref.TenantID != disp.TenantID {
		return fmt.Errorf("%w: request tenant_id %q does not match dispatch %q", ErrPlacementDispatchUnauthorized, ref.TenantID, disp.TenantID)
	}
	if ref.TargetID != "" && ref.TargetID != disp.TargetID {
		return fmt.Errorf("%w: request target_id %q does not match dispatch %q", ErrPlacementDispatchUnauthorized, ref.TargetID, disp.TargetID)
	}
	if attemptID != "" && attemptID != disp.AttemptID {
		return fmt.Errorf("%w: request attempt_id %q does not match dispatch %q", ErrPlacementDispatchUnauthorized, attemptID, disp.AttemptID)
	}
	if fenceSeq != 0 && fenceSeq != uint64(disp.FenceSeq) { //nolint:gosec // FenceSeq validated >= 1
		return fmt.Errorf("%w: request fence_seq %d does not match dispatch %d", ErrPlacementDispatchUnauthorized, fenceSeq, disp.FenceSeq)
	}
	return nil
}

func (r *Router) VerifyPlacementActionAbsent(
	ctx context.Context,
	disp PlacementDispatch,
	inst provider.Instance,
	providerHandle string,
	verify PlacementDispatchVerifier,
) (bool, error) {
	if disp.TenantID == "" || disp.TargetID == "" || disp.InstanceID == "" {
		return false, fmt.Errorf("%w: tenant_id, target_id, and instance_id are required", ErrPlacementDispatchUnauthorized)
	}
	if disp.FenceSeq < 1 {
		return false, fmt.Errorf("%w: fence_seq must be >= 1", ErrPlacementDispatchUnauthorized)
	}
	if err := validatePlacementRequestBinding(disp, inst, "", 0); err != nil {
		return false, err
	}
	if verify == nil {
		return false, fmt.Errorf("%w: placement dispatch verifier is required", ErrPlacementDispatchUnauthorized)
	}
	if r.Lookup == nil {
		return false, fmt.Errorf("%w: sandbox target lookup is not configured", ErrPlacementDispatchUnauthorized)
	}

	t, err := r.Lookup(ctx, disp.TenantID, disp.TargetID)
	if err != nil {
		return false, fmt.Errorf("load sandbox target %s: %w", disp.TargetID, err)
	}
	if disp.ExpectedDriver != "" && t.Driver != disp.ExpectedDriver {
		return false, fmt.Errorf("%w: resolved target driver %q does not match expected %q", ErrPlacementDispatchUnauthorized, t.Driver, disp.ExpectedDriver)
	}
	if disp.ExpectedConfigRevision > 0 && t.ConfigurationRevision != disp.ExpectedConfigRevision {
		return false, fmt.Errorf("%w: resolved target configuration_revision %d does not match expected %d", ErrPlacementDispatchUnauthorized, t.ConfigurationRevision, disp.ExpectedConfigRevision)
	}
	if disp.CredentialVersionID != "" && t.CredentialVersionID != disp.CredentialVersionID {
		return false, fmt.Errorf("%w: resolved target credential_version_id %q does not match expected %q", ErrPlacementDispatchUnauthorized, t.CredentialVersionID, disp.CredentialVersionID)
	}
	disp.ResolvedDriver = t.Driver
	disp.ResolvedConfigRevision = t.ConfigurationRevision
	disp.ResolvedCredentialVersionID = t.CredentialVersionID
	if err := verify(ctx, disp); err != nil {
		return false, fmt.Errorf("%w: %w", ErrPlacementDispatchUnauthorized, err)
	}
	d, ok := r.driver(t.Driver)
	if !ok {
		return false, fmt.Errorf("sandbox driver %s is not available", t.Driver)
	}
	v, ok := d.(EphemeralAbsenceVerifier)
	if !ok {
		return false, fmt.Errorf("sandbox driver %s does not implement positive ephemeral absence verification", t.Driver)
	}

	timeout := disp.Timeout
	if timeout <= 0 {
		timeout = r.EphemeralVerifyTimeout
	}
	if timeout <= 0 {
		timeout = defaultEphemeralVerifyTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	inst.ID = disp.InstanceID
	inst.TenantID = disp.TenantID
	inst.TargetID = disp.TargetID
	absent, err := v.VerifyEphemeralAbsent(cctx, t, inst, providerHandle)
	return absent, RedactError(err, t.APIKey)
}

func (r *Router) resolveAndVerifyPlacementTarget(
	ctx context.Context,
	disp PlacementDispatch,
	inst provider.Instance,
	verify PlacementDispatchVerifier,
) (Target, Driver, error) {
	if disp.TenantID == "" || disp.TargetID == "" || disp.InstanceID == "" {
		return Target{}, nil, fmt.Errorf("%w: tenant_id, target_id, and instance_id are required", ErrPlacementDispatchUnauthorized)
	}
	if disp.FenceSeq < 1 {
		return Target{}, nil, fmt.Errorf("%w: fence_seq must be >= 1", ErrPlacementDispatchUnauthorized)
	}
	if err := validatePlacementRequestBinding(disp, inst, "", 0); err != nil {
		return Target{}, nil, err
	}
	if verify == nil {
		return Target{}, nil, fmt.Errorf("%w: placement dispatch verifier is required", ErrPlacementDispatchUnauthorized)
	}
	if r.Lookup == nil {
		return Target{}, nil, fmt.Errorf("%w: sandbox target lookup is not configured", ErrPlacementDispatchUnauthorized)
	}
	t, err := r.Lookup(ctx, disp.TenantID, disp.TargetID)
	if err != nil {
		return Target{}, nil, fmt.Errorf("load sandbox target %s: %w", disp.TargetID, err)
	}
	if disp.ExpectedDriver != "" && t.Driver != disp.ExpectedDriver {
		return Target{}, nil, fmt.Errorf("%w: resolved target driver %q does not match expected %q", ErrPlacementDispatchUnauthorized, t.Driver, disp.ExpectedDriver)
	}
	if disp.ExpectedConfigRevision > 0 && t.ConfigurationRevision != disp.ExpectedConfigRevision {
		return Target{}, nil, fmt.Errorf("%w: resolved target configuration_revision %d does not match expected %d", ErrPlacementDispatchUnauthorized, t.ConfigurationRevision, disp.ExpectedConfigRevision)
	}
	if disp.CredentialVersionID != "" && t.CredentialVersionID != disp.CredentialVersionID {
		return Target{}, nil, fmt.Errorf("%w: resolved target credential_version_id %q does not match expected %q", ErrPlacementDispatchUnauthorized, t.CredentialVersionID, disp.CredentialVersionID)
	}
	disp.ResolvedDriver = t.Driver
	disp.ResolvedConfigRevision = t.ConfigurationRevision
	disp.ResolvedCredentialVersionID = t.CredentialVersionID
	if err := verify(ctx, disp); err != nil {
		return Target{}, nil, fmt.Errorf("%w: %w", ErrPlacementDispatchUnauthorized, err)
	}
	d, ok := r.driver(t.Driver)
	if !ok {
		return Target{}, nil, fmt.Errorf("sandbox driver %s is not available", t.Driver)
	}
	return t, d, nil
}

func (r *Router) DiscoverPlacementActionHandle(
	ctx context.Context,
	disp PlacementDispatch,
	inst provider.Instance,
	verify PlacementDispatchVerifier,
) (string, bool, error) {
	t, d, err := r.resolveAndVerifyPlacementTarget(ctx, disp, inst, verify)
	if err != nil {
		return "", false, err
	}
	disc, ok := d.(PlacementHandleDiscoverer)
	if !ok {
		return "", false, nil
	}
	timeout := disp.Timeout
	if timeout <= 0 {
		timeout = r.EphemeralVerifyTimeout
	}
	if timeout <= 0 {
		timeout = defaultEphemeralVerifyTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	inst.ID = disp.InstanceID
	inst.TenantID = disp.TenantID
	inst.TargetID = disp.TargetID
	handle, found, err := disc.DiscoverHandle(cctx, t, inst)
	return handle, found, RedactError(err, t.APIKey)
}

func (r *Router) InspectPlacementHandleState(
	ctx context.Context,
	disp PlacementDispatch,
	inst provider.Instance,
	providerHandle string,
	verify PlacementDispatchVerifier,
) (HandleState, error) {
	t, d, err := r.resolveAndVerifyPlacementTarget(ctx, disp, inst, verify)
	if err != nil {
		return HandleStateUnknown, err
	}
	insp, ok := d.(HandleStateInspector)
	if !ok {
		return HandleStateUnknown, fmt.Errorf("sandbox driver %s does not implement handle state inspection", t.Driver)
	}
	timeout := disp.Timeout
	if timeout <= 0 {
		timeout = r.EphemeralVerifyTimeout
	}
	if timeout <= 0 {
		timeout = defaultEphemeralVerifyTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	inst.ID = disp.InstanceID
	inst.TenantID = disp.TenantID
	inst.TargetID = disp.TargetID
	st, err := insp.InspectHandleState(cctx, t, inst, providerHandle)
	return st, RedactError(err, t.APIKey)
}
