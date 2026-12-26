package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/node"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type Provider interface {
	Ensure(ctx context.Context, r provider.EnsureRequest) error
	Stop(ctx context.Context, r provider.StopRequest) error
	Delete(ctx context.Context, r provider.DeleteRequest) error
	Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error)
	Capabilities() provider.Capabilities
}

type TargetCapabilities interface {
	CapabilitiesFor(ctx context.Context, inst provider.Instance) (provider.Capabilities, error)
}

type StopStateInspector interface {
	IsStopped(ctx context.Context, inst provider.Instance) (stopped, known bool, err error)
}

type RunInspector interface {
	CurrentRunID(ctx context.Context, inst provider.Instance) (runID string, supported, ok bool, err error)
}

type StopFenceCapability interface {
	StopGenerationFenced(ctx context.Context, inst provider.Instance) bool
}

var (
	_ Provider                          = (*node.Provider)(nil)
	_ Provider                          = (*sandbox.Router)(nil)
	_ TargetCapabilities                = (*sandbox.Router)(nil)
	_ StopStateInspector                = (*sandbox.Router)(nil)
	_ RunInspector                      = (*sandbox.Router)(nil)
	_ StopFenceCapability               = (*sandbox.Router)(nil)
	_ provider.EphemeralAbsenceVerifier = (*sandbox.Router)(nil)
)

type EphemeralCleanupProvider interface {
	Delete(ctx context.Context, r provider.DeleteRequest) error
	VerifyEphemeralAbsent(ctx context.Context, inst provider.Instance, providerHandle string) (bool, error)
}

type syncEphemeralDeleter interface {
	DeleteEphemeralSync(ctx context.Context, r provider.DeleteRequest) error
}

type ephemeralAbsenceSupportChecker interface {
	SupportsEphemeralAbsenceVerification(ctx context.Context, inst provider.Instance) bool
}

type unplacedEphemeralProvider struct{}

func (unplacedEphemeralProvider) Delete(context.Context, provider.DeleteRequest) error { return nil }

func (unplacedEphemeralProvider) VerifyEphemeralAbsent(context.Context, provider.Instance, string) (bool, error) {
	return true, nil
}

type sandboxEphemeralProvider struct {
	deleter  syncEphemeralDeleter
	verifier provider.EphemeralAbsenceVerifier
}

func (s sandboxEphemeralProvider) Delete(ctx context.Context, r provider.DeleteRequest) error {
	return s.deleter.DeleteEphemeralSync(ctx, r)
}

func (s sandboxEphemeralProvider) VerifyEphemeralAbsent(ctx context.Context, inst provider.Instance, providerHandle string) (bool, error) {
	return s.verifier.VerifyEphemeralAbsent(ctx, inst, providerHandle)
}

type nodeEphemeralProvider struct {
	c    *Controller
	prov Provider
}

func (n nodeEphemeralProvider) Delete(ctx context.Context, r provider.DeleteRequest) error {
	var (
		cur      sqlc.AgentInstance
		fenceSeq uint64
	)
	if n.c.o.Store != nil {
		if err := n.c.o.Store.WithScope(ctx, store.Scope{TenantID: r.Instance.TenantID}, func(q *sqlc.Queries) error {
			var qerr error
			cur, qerr = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{
				TenantID: r.Instance.TenantID, ID: r.Instance.ID,
			})
			if qerr != nil {
				return qerr
			}
			seq, serr := q.GetInstanceNodeFenceSeq(ctx, sqlc.GetInstanceNodeFenceSeqParams{
				TenantID: r.Instance.TenantID, ID: r.Instance.ID,
			})
			if serr != nil && !errors.Is(serr, pgx.ErrNoRows) {
				return serr
			}
			if serr == nil && seq > 0 {
				fenceSeq = uint64(seq)
			}
			return nil
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		if cur.ActualState == "missing" || (cur.State == string(domain.StatePurged) && cur.ActualState != "running" && cur.ActualState != "starting" && cur.ActualState != "deleting") {
			return nil
		}
	}
	if r.FenceSeq == 0 {
		r.FenceSeq = fenceSeq
	}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return n.prov.Delete(dctx, r)
}

type EphemeralPurgeCommitParams struct {
	TenantID       string
	InstanceID     string
	TargetID       string
	ProviderHandle string
	DataGeneration int32
	AttemptID      string
}

func CommitVerifiedEphemeralPurgeInTx(
	ctx context.Context,
	q *sqlc.Queries,
	p EphemeralPurgeCommitParams,
) (sqlc.EphemeralInstanceLease, bool, error) {
	curInst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: p.TenantID, ID: p.InstanceID})
	if err != nil {
		return sqlc.EphemeralInstanceLease{}, false, err
	}
	if curInst.TargetID.String != p.TargetID {
		return sqlc.EphemeralInstanceLease{}, false, fmt.Errorf("ephemeral purge target mismatch: proof target %q != locked instance target %q", p.TargetID, curInst.TargetID.String)
	}
	if p.DataGeneration != curInst.DataGeneration {
		return sqlc.EphemeralInstanceLease{}, false, fmt.Errorf("ephemeral purge generation mismatch: proof generation %d != locked instance generation %d", p.DataGeneration, curInst.DataGeneration)
	}
	lease, err := q.LockEphemeralLeaseByInstance(ctx, sqlc.LockEphemeralLeaseByInstanceParams{
		TenantID: p.TenantID, InstanceID: p.InstanceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if curInst.State == string(domain.StatePurged) {
			return sqlc.EphemeralInstanceLease{}, false, nil
		}
		if curInst.TargetID.Valid && curInst.TargetID.String != "" {
			return sqlc.EphemeralInstanceLease{}, false, fmt.Errorf("ephemeral lease missing for placed instance %s on target %q generation %d", curInst.ID, curInst.TargetID.String, curInst.DataGeneration)
		}
		if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: p.TenantID, ID: p.InstanceID, State: string(domain.StatePurged),
		}); err != nil {
			return sqlc.EphemeralInstanceLease{}, false, err
		}
		if err := q.NotifyModelGatewayCache(ctx, p.TenantID); err != nil {
			return sqlc.EphemeralInstanceLease{}, false, fmt.Errorf("notify model gateway cache: %w", err)
		}
		return sqlc.EphemeralInstanceLease{}, false, nil
	}
	if err != nil {
		return sqlc.EphemeralInstanceLease{}, false, err
	}
	if lease.TargetID != "" && lease.TargetID != curInst.TargetID.String {
		return lease, false, fmt.Errorf("ephemeral lease %s stale target %q != locked instance target %q", lease.ID, lease.TargetID, curInst.TargetID.String)
	}
	if lease.DataGeneration != curInst.DataGeneration {
		return lease, false, fmt.Errorf("ephemeral lease %s stale generation %d != locked instance generation %d", lease.ID, lease.DataGeneration, curInst.DataGeneration)
	}
	if p.ProviderHandle != "" && lease.ProviderHandle != "" && lease.ProviderHandle != p.ProviderHandle {
		return lease, false, fmt.Errorf("ephemeral lease %s provider handle mismatch", lease.ID)
	}
	if lease.State == domain.EphemeralLeaseCleanupRequired {
		return lease, false, fmt.Errorf("ephemeral lease %s requires manual cleanup before purge completion", lease.ID)
	}
	if lease.State == domain.EphemeralLeasePurged {
		if curInst.State != string(domain.StatePurged) {
			if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: p.TenantID, ID: p.InstanceID, State: string(domain.StatePurged),
			}); err != nil {
				return lease, false, err
			}
			if err := q.NotifyModelGatewayCache(ctx, p.TenantID); err != nil {
				return lease, false, fmt.Errorf("notify model gateway cache: %w", err)
			}
		}
		return lease, false, nil
	}
	targetID := curInst.TargetID.String
	handle := p.ProviderHandle
	if handle == "" {
		handle = lease.ProviderHandle
	}
	dataGen := curInst.DataGeneration
	purgedLease, err := q.MarkEphemeralLeasePurgedVerified(ctx, sqlc.MarkEphemeralLeasePurgedVerifiedParams{
		TenantID:       p.TenantID,
		InstanceID:     p.InstanceID,
		TargetID:       targetID,
		ProviderHandle: handle,
		DataGeneration: dataGen,
		AttemptID:      p.AttemptID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return lease, false, fmt.Errorf("ephemeral lease %s CAS verification mismatch", lease.ID)
	}
	if err != nil {
		return sqlc.EphemeralInstanceLease{}, false, err
	}
	if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
		TenantID: p.TenantID, ID: p.InstanceID, State: string(domain.StatePurged),
	}); err != nil {
		return sqlc.EphemeralInstanceLease{}, false, err
	}
	if err := q.NotifyModelGatewayCache(ctx, p.TenantID); err != nil {
		return sqlc.EphemeralInstanceLease{}, false, fmt.Errorf("notify model gateway cache: %w", err)
	}
	return purgedLease, true, nil
}

func (n nodeEphemeralProvider) VerifyEphemeralAbsent(ctx context.Context, inst provider.Instance, _ string) (bool, error) {
	if n.c.o.Store == nil {
		return false, errors.New("lifecycle store is not configured for node ephemeral absence verification")
	}
	var verified bool
	err := n.c.o.Store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		lease, qerr := q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{
			TenantID: inst.TenantID, InstanceID: inst.ID,
		})
		if errors.Is(qerr, pgx.ErrNoRows) {
			verified = true
			return nil
		}
		if qerr != nil {
			return qerr
		}
		verified = lease.State == domain.EphemeralLeasePurged ||
			(lease.CurrentDeleteAttemptID != "" && lease.VerifiedDeleteAttemptID == lease.CurrentDeleteAttemptID)
		return nil
	})
	if err != nil {
		return false, err
	}
	return verified, nil
}

func (c *Controller) EphemeralCleanupProvider(ctx context.Context, inst sqlc.AgentInstance) EphemeralCleanupProvider {
	if !c.placed(ctx, inst) {
		return unplacedEphemeralProvider{}
	}
	p := c.providerFor(ctx, inst)
	if p == nil {
		return nil
	}
	if sd, ok := p.(syncEphemeralDeleter); ok {
		if v, vok := p.(provider.EphemeralAbsenceVerifier); vok {
			return sandboxEphemeralProvider{deleter: sd, verifier: v}
		}
	}
	if v, ok := p.(provider.EphemeralAbsenceVerifier); ok {
		return struct {
			Provider
			provider.EphemeralAbsenceVerifier
		}{Provider: p, EphemeralAbsenceVerifier: v}
	}
	return nodeEphemeralProvider{c: c, prov: p}
}

func (c *Controller) purgeVerifiesEphemeralAbsence(ctx context.Context, inst sqlc.AgentInstance) bool {
	if !c.placed(ctx, inst) {
		return true
	}
	if inst.NodeID.Valid {
		return true
	}
	p := c.providerFor(ctx, inst)
	if sc, ok := p.(ephemeralAbsenceSupportChecker); ok {
		return sc.SupportsEphemeralAbsenceVerification(ctx, instanceRef(inst))
	}
	_, ok := p.(provider.EphemeralAbsenceVerifier)
	return ok
}

const stopStateInspectTimeout = 10 * time.Second

func (c *Controller) providerConfirmStopped(ctx context.Context, inst sqlc.AgentInstance) (stopped, known bool, err error) {
	p := c.providerFor(ctx, inst)
	insp, ok := p.(StopStateInspector)
	if !ok {
		return false, false, nil
	}
	ictx, cancel := context.WithTimeout(ctx, stopStateInspectTimeout)
	defer cancel()
	return insp.IsStopped(ictx, instanceRef(inst))
}

func (c *Controller) providerCurrentRunID(ctx context.Context, inst sqlc.AgentInstance) (runID string, supported, ok bool, err error) {
	p := c.providerFor(ctx, inst)
	insp, has := p.(RunInspector)
	if !has {
		return "", false, false, nil
	}
	ictx, cancel := context.WithTimeout(ctx, stopStateInspectTimeout)
	defer cancel()
	return insp.CurrentRunID(ictx, instanceRef(inst))
}

func (c *Controller) providerStopGenerationFenced(ctx context.Context, inst sqlc.AgentInstance) bool {
	if inst.NodeID.Valid {
		if !inst.LastEnsureOpID.Valid || inst.LastEnsureOpID.String == "" {
			return false
		}
		return c.nodeSupportsDurableStopAck(ctx, inst)
	}
	p := c.providerFor(ctx, inst)
	sf, ok := p.(StopFenceCapability)
	if !ok {
		return false
	}
	ictx, cancel := context.WithTimeout(ctx, stopStateInspectTimeout)
	defer cancel()
	return sf.StopGenerationFenced(ictx, instanceRef(inst))
}

func (c *Controller) nodeSupportsDurableStopAck(ctx context.Context, inst sqlc.AgentInstance) bool {
	if !inst.NodeID.Valid || c.o.Store == nil {
		return false
	}
	var supported bool
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		n, qerr := q.GetInstanceNode(ctx, sqlc.GetInstanceNodeParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if qerr != nil {
			return qerr
		}
		supported = n.DurableStopAck
		return nil
	})
	return err == nil && supported
}

func (c *Controller) capabilitiesFor(ctx context.Context, inst sqlc.AgentInstance) provider.Capabilities {
	p := c.providerFor(ctx, inst)
	tc, ok := p.(TargetCapabilities)
	if !ok || !inst.TargetID.Valid {
		return p.Capabilities()
	}
	caps, err := tc.CapabilitiesFor(ctx, instanceRef(inst))
	if err != nil {
		c.o.Logger.WarnContext(ctx, "load target capabilities; treating user isolation as unavailable", "instance_id", inst.ID,
			"target_id", inst.TargetID.String, "error", err)
		caps = p.Capabilities()
		caps.UserIsolation = false
	}
	return caps
}

func (c *Controller) wakeKindFor(ctx context.Context, inst sqlc.AgentInstance) string {
	if !inst.NodeID.Valid && inst.TargetID.Valid {
		if wk := c.sandboxWakeKindNoDecrypt(ctx, inst); wk != "" {
			return wk
		}
	}
	p := c.providerFor(ctx, inst)
	tc, ok := p.(TargetCapabilities)
	if !ok {
		return domain.WakeKind(p.Capabilities())
	}
	caps, err := tc.CapabilitiesFor(ctx, instanceRef(inst))
	if err != nil {
		return ""
	}
	return domain.WakeKind(caps)
}

func (c *Controller) providerFor(ctx context.Context, inst sqlc.AgentInstance) Provider {
	if c.o.ProviderFor != nil {
		return c.o.ProviderFor(ctx, inst)
	}
	return c.nodeProvider
}

func (c *Controller) placed(ctx context.Context, inst sqlc.AgentInstance) bool {
	if inst.NodeID.Valid {
		return true
	}
	return inst.TargetID.Valid && !c.providerFor(ctx, inst).Capabilities().Nodes
}

func instanceRef(inst sqlc.AgentInstance) provider.Instance {
	return provider.Instance{
		ID:        inst.ID,
		TenantID:  inst.TenantID,
		ProjectID: inst.ProjectID,
		NodeID:    inst.NodeID.String,
		TargetID:  inst.TargetID.String,
		DataClass: inst.DataClass,
	}
}

func (c *Controller) RecordProviderResult(ctx context.Context, attemptID string, err error) error {
	opID, attemptText, ok := strings.Cut(attemptID, ".")
	attempt, perr := strconv.ParseInt(attemptText, 10, 32)
	if !ok || perr != nil || !ids.Valid(ids.Operation, opID) {
		return fmt.Errorf("invalid attempt id %q", attemptID)
	}
	result, detail := "ok", ""
	if err != nil {
		result, detail = "error", err.Error()
		if r := []rune(detail); len(r) > 500 {
			detail = string(r[:500])
		}
	}
	if err := c.o.Store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.RecordOperationProviderResult(ctx, sqlc.RecordOperationProviderResultParams{
			ID: opID, Attempts: int32(attempt), NodeResult: result, NodeError: detail, //nolint:gosec // ParseInt 限定 32 位
		})
		return err
	}); err != nil {
		return err
	}
	if c.queue != nil {
		go c.queue.WakeOperation(context.WithoutCancel(ctx), opID)
	}
	return nil
}

func (c *Controller) IsStopAttemptActive(ctx context.Context, tenantID, attemptID string) (bool, error) {
	if c == nil || c.o.Store == nil || tenantID == "" || attemptID == "" {
		return true, nil
	}
	opID, attemptText, ok := strings.Cut(attemptID, ".")
	attempt, perr := strconv.ParseInt(attemptText, 10, 32)
	if !ok || perr != nil || !ids.Valid(ids.Operation, opID) {
		return false, nil
	}
	var active bool
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var qerr error
		active, qerr = q.IsOperationAwaitStopActive(ctx, sqlc.IsOperationAwaitStopActiveParams{
			TenantID: tenantID,
			ID:       opID,
			Attempts: int32(attempt), //nolint:gosec // ParseInt 限定 32 位
		})
		return qerr
	})
	return active, err
}
