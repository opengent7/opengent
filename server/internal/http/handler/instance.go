package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func attachClientVersion(ctx context.Context) context.Context {
	if c, ok := ctx.(*gin.Context); ok {
		return service.WithClientVersion(requestContext(ctx), strings.Join(c.Request.Header.Values(service.ClientVersionHeader), ","))
	}
	if hg, ok := ctx.(interface{ GetHeader(string) string }); ok {
		if v := strings.TrimSpace(hg.GetHeader(service.ClientVersionHeader)); v != "" {
			return service.WithClientVersion(ctx, v)
		}
	}
	return ctx
}

type InstanceService interface {
	Upgrade(ctx context.Context, instanceID string, in service.UpgradeInput, idempotencyKey string) (*service.UpgradeResult, error)
	LifecycleTimes(ctx context.Context, insts []service.InstanceView) (map[string]service.InstanceTimes, error)
	EnvironmentGate(ctx context.Context) (service.EnvironmentGate, error)
	List(ctx context.Context, f service.InstanceFilter, pageSize int, pageToken string) (*service.InstancePage, error)
	Stats(ctx context.Context) (*service.InstanceStats, error)
	Get(ctx context.Context, instanceID string) (service.InstanceView, error)
	GetOperation(ctx context.Context, operationID string) (service.OperationView, error)
	CancelOperation(ctx context.Context, operationID string) (service.OperationView, error)
	Create(ctx context.Context, in service.CreateInstanceInput) (*service.InstanceOp, error)
	Act(ctx context.Context, instanceID string, action domain.InstanceAction, opts service.ActionOptions) (*service.InstanceOp, error)
	Snapshot(ctx context.Context, instanceID, idempotencyKey string) (*service.InstanceOp, error)
	Rebuild(ctx context.Context, instanceID string, in service.RebuildInput) (*service.InstanceOp, error)
	Restore(ctx context.Context, instanceID string, in service.RestoreInput) (*service.InstanceOp, error)
	Archive(ctx context.Context, instanceID, reason, idempotencyKey string) (*service.InstanceOp, error)
	Transfer(ctx context.Context, instanceID, ownerID string) (service.InstanceView, error)
	Connect(ctx context.Context, instanceID string, wake bool) (*service.ConnectResult, error)
	GetContentAccess(ctx context.Context, instanceID string, gate service.EnvironmentGate) (*service.InstanceContentAccess, error)
	IssueGatewayTicket(ctx context.Context, instanceID string) (*service.GatewayTicket, error)
	OpenPreview(ctx context.Context, instanceID string, port int) (*service.InstancePreview, error)
	OpenIDE(ctx context.Context, instanceID string) (*service.InstanceIDE, error)
	RevokeSessions(ctx context.Context, instanceID string) (service.SessionRevocation, error)
	ListEvents(ctx context.Context, instanceID string, types []string, pageSize int, pageToken string) (*service.InstanceEventPage, error)
	ListOperations(ctx context.Context, instanceID string, pageSize int, pageToken string) (*service.OperationPage, error)
	ListTenantOperations(ctx context.Context, f service.OperationFilter, pageSize int, pageToken string) (*service.OperationPage, error)
	Logs(ctx context.Context, instanceID string, tail *int) (*service.InstanceLogs, error)
	KeepAwake(ctx context.Context, instanceID string, d time.Duration, idempotencyKey string) (*service.InstanceOp, error)
	SetPinned(ctx context.Context, instanceID string, pinned bool) (service.InstanceView, error)
	SetAgentVersions(ctx context.Context, instanceID string, in, expected map[string]string) (service.InstanceView, error)
	UpgradeAgentVersions(ctx context.Context, instanceID string, agentKeys []string) (service.InstanceView, error)
	AgentVersionChoice(ctx context.Context, instanceID string) (service.AgentVersionChoice, error)
	Rename(ctx context.Context, instanceID, name string) (service.InstanceView, error)
	PreviewDelete(ctx context.Context, instanceIDs []string, force bool) (*service.InstanceDeletePreview, error)
}

func (a *API) confirmInstanceGate(ctx context.Context, before service.EnvironmentGate) service.EnvironmentGate {
	if !before.Complete() {
		return before
	}
	after, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		slog.WarnContext(ctx, "recheck environment id rollout after instance query", "error", err)
		return before.Pending()
	}
	if !before.Matches(after) {
		return before.Pending()
	}
	return before
}

func (a *API) gatedOp(ctx context.Context, fn func() (*service.InstanceOp, error)) (gen.InstanceOperation, error) {
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return gen.InstanceOperation{}, err
	}
	out, err := fn()
	if err != nil {
		return gen.InstanceOperation{}, err
	}
	return a.instanceOpDTO(ctx, out, gate), nil
}

func (a *API) actInstance(ctx context.Context, id string, action domain.InstanceAction, opts service.ActionOptions) (gen.InstanceOperationJSONResponse, error) {
	op, err := a.gatedOp(ctx, func() (*service.InstanceOp, error) { return a.Instances.Act(ctx, id, action, opts) })
	return gen.InstanceOperationJSONResponse(op), err
}

func (a *API) gatedInstance(ctx context.Context, fn func() (service.InstanceView, error)) (gen.Instance, error) {
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return gen.Instance{}, err
	}
	inst, err := fn()
	if err != nil {
		return gen.Instance{}, err
	}
	return a.singleInstanceDTO(ctx, inst, gate), nil
}

func (a *API) ConnectInstance(ctx context.Context, req gen.ConnectInstanceRequestObject) (gen.ConnectInstanceResponseObject, error) {
	wake := req.Params.Wake == nil || *req.Params.Wake
	out, err := a.Instances.Connect(attachClientVersion(ctx), req.Instance, wake)
	if err != nil {
		return nil, err
	}
	return gen.ConnectInstance200JSONResponse{
		EnvironmentUrl: out.EnvironmentURL, PairingUrl: out.PairingURL, PairingCredential: out.Credential, ExpiresAt: out.ExpiresAt,
	}, nil
}

func (a *API) CreateMcpConnection(ctx context.Context, req gen.CreateMcpConnectionRequestObject) (gen.CreateMcpConnectionResponseObject, error) {
	if a.MCP == nil {
		return nil, errs.New(errs.CodeUnavailable, "the MCP endpoint is not configured")
	}
	var in service.MCPConnectionInput
	if req.Body != nil {
		in.Access, in.Label = enumStr(req.Body.Access), deref(req.Body.Label)
	}
	out, err := a.MCP.CreateConnection(attachClientVersion(ctx), req.Instance, in)
	if err != nil {
		return nil, err
	}
	return gen.CreateMcpConnection200JSONResponse{
		McpUrl: out.MCPURL, ExchangeUrl: out.ExchangeURL, Assertion: out.Assertion, ExpiresAt: out.ExpiresAt,
		Access: out.Access, Label: out.Label,
	}, nil
}

func (a *API) GetInstanceContentAccess(ctx context.Context, req gen.GetInstanceContentAccessRequestObject) (gen.GetInstanceContentAccessResponseObject, error) {
	raw := ""
	if c, ok := ctx.(*gin.Context); ok {
		raw = c.Request.URL.RawQuery
	} else if req.Params.ExpectedAccess != nil {
		raw = url.Values{"expected_access": {*req.Params.ExpectedAccess}}.Encode()
	}
	ctx = service.WithExpectedContentAccessRaw(attachClientVersion(ctx), raw)
	before, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	out, err := a.Instances.GetContentAccess(ctx, req.Instance, before)
	if err != nil {
		return nil, err
	}
	confirmed := a.confirmInstanceGate(ctx, before)
	status, pending := out.Instance.EnvironmentIDStatus, out.Instance.EnvironmentIDPending
	if before.Complete() && !confirmed.Complete() {
		status = domain.EnvironmentIDConfirming
		pending = true
	}
	inst := gen.InstanceContentAccessInstance{
		State:                gen.InstanceContentAccessInstanceState(out.Instance.State),
		EnvironmentId:        out.Instance.EnvironmentID,
		EnvironmentUrl:       optStr(out.Instance.EnvironmentURL),
		EnvironmentIdStatus:  gen.InstanceContentAccessInstanceEnvironmentIdStatus(status),
		EnvironmentIdPending: pending,
	}
	var capability *bool
	if a.InstanceClientVersionHeader {
		enabled := true
		capability = &enabled
	}
	return gen.GetInstanceContentAccess200JSONResponse{
		Body: gen.InstanceContentAccess{
			InstanceClientVersionHeader: capability,
			Access:                      gen.InstanceContentAccessAccess(out.Access),
			Scopes:                      out.Scopes,
			ExpiresAt:                   out.ExpiresAt,
			GrantId:                     optStr(out.GrantID),
			Instance:                    inst,
		},
		Headers: gen.GetInstanceContentAccess200ResponseHeaders{
			XOpenGentContentAccess: "1",
			CacheControl:           "no-store",
		},
	}, nil
}

func (a *API) CreateGatewayTicket(ctx context.Context, req gen.CreateGatewayTicketRequestObject) (gen.CreateGatewayTicketResponseObject, error) {
	out, err := a.Instances.IssueGatewayTicket(attachClientVersion(ctx), req.Instance)
	if err != nil {
		return nil, err
	}
	return gen.CreateGatewayTicket201JSONResponse{Ticket: out.Ticket, ExpiresAt: out.ExpiresAt.UTC()}, nil
}

func (a *API) OpenInstancePreview(ctx context.Context, req gen.OpenInstancePreviewRequestObject) (gen.OpenInstancePreviewResponseObject, error) {
	out, err := requireBody(req.Body, func(b *gen.OpenInstancePreviewJSONRequestBody) (*service.InstancePreview, error) {
		return a.Instances.OpenPreview(attachClientVersion(ctx), req.Instance, b.Port)
	})
	if err != nil {
		return nil, err
	}
	return gen.OpenInstancePreview201JSONResponse{Url: out.URL, ExpiresAt: out.ExpiresAt.UTC()}, nil
}

func (a *API) OpenInstanceIde(ctx context.Context, req gen.OpenInstanceIdeRequestObject) (gen.OpenInstanceIdeResponseObject, error) {
	out, err := a.Instances.OpenIDE(attachClientVersion(ctx), req.Instance)
	if err != nil {
		return nil, err
	}
	return gen.OpenInstanceIde200JSONResponse{Url: out.URL, Port: out.Port, ExpiresAt: out.ExpiresAt.UTC()}, nil
}

type instanceSnapshotReader interface {
	ListSnapshot(ctx context.Context, f service.InstanceFilter, pageSize int, pageToken string) (*service.InstanceListSnapshot, error)
	GetSnapshot(ctx context.Context, instanceID string) (*service.InstanceGetSnapshot, error)
}

func (a *API) ListInstances(ctx context.Context, req gen.ListInstancesRequestObject) (gen.ListInstancesResponseObject, error) {
	f := service.InstanceFilter{
		Scope: enumStr(req.Params.Scope), ProjectID: deref(req.Params.ProjectId), OwnerID: deref(req.Params.OwnerId),
		TargetID: deref(req.Params.TargetId), CustomImageID: deref(req.Params.CustomImageId), Query: deref(req.Params.Q),
	}
	if req.Params.State != nil {
		f.States = strs(*req.Params.State)
	}
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	if sr, ok := a.Instances.(instanceSnapshotReader); ok {
		snap, err := sr.ListSnapshot(ctx, f, size, token)
		if err != nil {
			return nil, err
		}
		gate := snap.Gate
		if len(snap.Page.Items) > 0 {
			gate = a.confirmInstanceGate(ctx, gate)
		}
		return gen.ListInstances200JSONResponse{
			Items: mapSlice(snap.Page.Items, func(inst service.InstanceView) gen.Instance {
				return withLifecycleTimes(instanceDTO(inst, gate), snap.Times)
			}),
			NextPageToken: optStr(snap.Page.NextPageToken),
		}, nil
	}
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	page, err := a.Instances.List(ctx, f, size, token)
	if err != nil {
		return nil, err
	}
	gate = a.confirmInstanceGate(ctx, gate)
	times, err := a.Instances.LifecycleTimes(ctx, page.Items)
	if err != nil {
		return nil, err
	}
	return gen.ListInstances200JSONResponse{
		Items: mapSlice(page.Items, func(inst service.InstanceView) gen.Instance {
			return withLifecycleTimes(instanceDTO(inst, gate), times)
		}),
		NextPageToken: optStr(page.NextPageToken),
	}, nil
}

func (a *API) GetInstanceStats(ctx context.Context, _ gen.GetInstanceStatsRequestObject) (gen.GetInstanceStatsResponseObject, error) {
	st, err := a.Instances.Stats(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetInstanceStats200JSONResponse{Total: st.Total, ByState: st.ByState}, nil
}

func (a *API) CreateInstance(ctx context.Context, req gen.CreateInstanceRequestObject) (gen.CreateInstanceResponseObject, error) {
	op, err := a.gatedOp(ctx, func() (*service.InstanceOp, error) {
		return requireBody(req.Body, func(b *gen.CreateInstanceRequest) (*service.InstanceOp, error) {
			return a.Instances.Create(ctx, service.CreateInstanceInput{
				Name: b.Name, ProjectID: b.ProjectId, InstanceClass: deref(b.InstanceClass),
				TargetID: deref(b.TargetId), IdempotencyKey: deref(req.Params.IdempotencyKey),
				SecretIDs: deref(b.SecretIds), OwnerID: deref(b.OwnerId), CustomImageID: deref(b.CustomImageId),
				UseStandardImage: deref(b.UseStandardImage), AgentVersions: deref(b.AgentVersions),
				AllowTargetFallback: deref(b.AllowTargetFallback),
			})
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateInstance202JSONResponse(op), nil
}

func (a *API) GetInstance(ctx context.Context, req gen.GetInstanceRequestObject) (gen.GetInstanceResponseObject, error) {
	if sr, ok := a.Instances.(instanceSnapshotReader); ok {
		snap, err := sr.GetSnapshot(ctx, req.Instance)
		if err != nil {
			return nil, err
		}
		gate := a.confirmInstanceGate(ctx, snap.Gate)
		return gen.GetInstance200JSONResponse(withLifecycleTimes(instanceDTO(snap.Instance, gate), snap.Times)), nil
	}
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	inst, err := a.Instances.Get(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	gate = a.confirmInstanceGate(ctx, gate)
	times, err := a.Instances.LifecycleTimes(ctx, []service.InstanceView{inst})
	if err != nil {
		return nil, err
	}
	return gen.GetInstance200JSONResponse(withLifecycleTimes(instanceDTO(inst, gate), times)), nil
}

func (a *API) DeleteInstance(ctx context.Context, req gen.DeleteInstanceRequestObject) (gen.DeleteInstanceResponseObject, error) {
	op, err := a.actInstance(ctx, req.Instance, domain.ActionDelete, service.ActionOptions{Force: deref(req.Params.Force), IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	return gen.DeleteInstance202JSONResponse{InstanceOperationJSONResponse: op}, nil
}

func (a *API) PreviewDeleteInstances(ctx context.Context, req gen.PreviewDeleteInstancesRequestObject) (gen.PreviewDeleteInstancesResponseObject, error) {
	out, err := requireBody(req.Body, func(b *gen.PreviewDeleteInstancesRequest) (*service.InstanceDeletePreview, error) {
		return a.Instances.PreviewDelete(ctx, b.InstanceIds, deref(b.Force))
	})
	if err != nil {
		return nil, err
	}
	return gen.PreviewDeleteInstances200JSONResponse{
		ImmediatePurgeCount:    out.ImmediatePurgeCount,
		GracePeriodCount:       out.GracePeriodCount,
		RecoveryProtectedCount: out.RecoveryProtectedCount,
		RecoveryBlockedCount:   out.RecoveryBlockedCount,
		IneligibleCount:        out.IneligibleCount,
		Items: mapSlice(out.Items, func(it service.InstanceDeletePreviewItem) gen.InstanceDeletePreviewItem {
			return gen.InstanceDeletePreviewItem{
				InstanceId:         it.InstanceID,
				Name:               it.Name,
				State:              it.State,
				Outcome:            gen.InstanceDeletePreviewOutcome(it.Outcome),
				DeletionGraceHours: int(it.DeletionGraceHours),
			}
		}),
	}, nil
}

func (a *API) StartInstance(ctx context.Context, req gen.StartInstanceRequestObject) (gen.StartInstanceResponseObject, error) {
	op, err := a.actInstance(ctx, req.Instance, domain.ActionStart, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	return gen.StartInstance202JSONResponse{InstanceOperationJSONResponse: op}, nil
}

func (a *API) StopInstance(ctx context.Context, req gen.StopInstanceRequestObject) (gen.StopInstanceResponseObject, error) {
	op, err := a.actInstance(ctx, req.Instance, domain.ActionStop, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	return gen.StopInstance202JSONResponse{InstanceOperationJSONResponse: op}, nil
}

func (a *API) UndeleteInstance(ctx context.Context, req gen.UndeleteInstanceRequestObject) (gen.UndeleteInstanceResponseObject, error) {
	op, err := a.actInstance(ctx, req.Instance, domain.ActionUndelete, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	return gen.UndeleteInstance202JSONResponse{InstanceOperationJSONResponse: op}, nil
}

func (a *API) RetryInstance(ctx context.Context, req gen.RetryInstanceRequestObject) (gen.RetryInstanceResponseObject, error) {
	op, err := a.actInstance(ctx, req.Instance, domain.ActionRetry, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	return gen.RetryInstance202JSONResponse{InstanceOperationJSONResponse: op}, nil
}

func (a *API) GetOperation(ctx context.Context, req gen.GetOperationRequestObject) (gen.GetOperationResponseObject, error) {
	op, err := a.Instances.GetOperation(ctx, req.Operation)
	if err != nil {
		return nil, err
	}
	return gen.GetOperation200JSONResponse(operationDTO(op)), nil
}

func (a *API) CancelOperation(ctx context.Context, req gen.CancelOperationRequestObject) (gen.CancelOperationResponseObject, error) {
	op, err := a.Instances.CancelOperation(ctx, req.Operation)
	if err != nil {
		return nil, err
	}
	return gen.CancelOperation202JSONResponse(operationDTO(op)), nil
}

func withLifecycleTimes(out gen.Instance, times map[string]service.InstanceTimes) gen.Instance {
	t := times[out.Id]
	out.HibernateAt, out.ReclaimAt = optUTC(t.Hibernate), optUTC(t.Reclaim)
	if t.SessionDeadline != nil && t.PlannedRestart != nil && t.ForcedRestart != nil {
		out.SessionDeadline, out.PlannedRestartAt, out.ForcedRestartAt = optUTC(t.SessionDeadline), optUTC(t.PlannedRestart), optUTC(t.ForcedRestart)
	}
	out.WakeEstimateSeconds = t.WakeEstimateSeconds
	if t.SandboxWake != "" {
		out.Sandbox = &gen.InstanceSandbox{Wake: gen.InstanceSandboxWake(t.SandboxWake), UpgradeApply: gen.SandboxUpgradeApply(t.SandboxUpgradeApply)}
	}
	return withSandboxSwitches(out, t)
}

func (a *API) singleInstanceDTO(ctx context.Context, inst service.InstanceView, gate service.EnvironmentGate) gen.Instance {
	gate = a.confirmInstanceGate(ctx, gate)
	out := instanceDTO(inst, gate)
	times, err := a.Instances.LifecycleTimes(ctx, []service.InstanceView{inst})
	if err != nil {
		slog.WarnContext(ctx, "enrich instance lifecycle times after write", "instance_id", inst.ID, "error", err)
		return out
	}
	return withLifecycleTimes(out, times)
}

func (a *API) instanceOpDTO(ctx context.Context, o *service.InstanceOp, gate service.EnvironmentGate) gen.InstanceOperation {
	return gen.InstanceOperation{Instance: a.singleInstanceDTO(ctx, o.Instance, gate), Operation: operationDTO(o.Operation)}
}

func instanceDTO(i service.InstanceView, gate service.EnvironmentGate) gen.Instance {
	env := gate.For(i)
	out := gen.Instance{
		Id: i.ID, Revision: ptr(max(i.Revision, int64(1))), ProjectId: i.ProjectID, OwnerId: i.OwnerID, Name: i.Name,
		State: gen.InstanceState(i.State), DesiredState: gen.InstanceDesiredState(i.DesiredState),
		InstanceClass:    i.InstanceClass,
		Resources:        gen.InstanceResources{CpuMillis: i.CPUMillis, MemoryBytes: i.MemoryBytes, DiskBytes: i.DiskBytes},
		RuntimeVersionId: i.RuntimeVersionID, StatusReason: i.StatusReason, StatusMessage: i.StatusMessage,
		PendingRuntimeVersionId: optStr(i.PendingRuntimeVersionID),
		CustomImageId:           optStr(i.CustomImageID), CustomImageBuildId: optStr(i.CustomImageBuildID),
		TargetId: optStr(i.TargetID), NodeId: optStr(i.NodeID), Pinned: i.Pinned,
		ArchiveExpiresAt: i.ArchiveExpiresAt, DeleteAfter: i.DeleteAfter, KeepAwakeUntil: i.KeepAwakeUntil, LastActiveAt: i.LastActiveAt,
		CapabilityRestartRequiredAt:  i.CapabilityRestartRequiredAt,
		ModelRestartRequiredAt:       i.ModelRestartRequiredAt,
		PolicyRestartRequiredAt:      i.PolicyRestartRequiredAt(),
		DesiredManagedPolicyDigest:   optStr(i.DesiredManagedPolicyDigest()),
		AppliedManagedPolicyDigest:   optStr(i.AppliedManagedPolicyDigest()),
		PolicyApplication:            policyApplicationDTO(i.PolicyApplication()),
		CapabilitySyncRevision:       optPos(i.CapabilitySyncRevision),
		McpGatewayUnsupportedServers: optSliceClone(i.McpGatewayUnsupportedServers),
		CreatedAt:                    i.CreatedAt, UpdatedAt: i.UpdatedAt,
		EgressWarning: egressWarningDTO(i.EgressWarning), RebuildWarning: rebuildWarningDTO(i.RebuildWarning),
		EnvironmentId: &env.ID, EnvironmentUrl: optStr(env.URL),
		EnvironmentIdStatus: ptr(gen.InstanceEnvironmentIdStatus(env.Status)), EnvironmentIdPending: &env.Pending,
	}
	if len(i.AgentVersions) > 0 {
		out.AgentVersions = ptr(gen.InstanceAgentVersions(i.AgentVersions))
	}
	if len(i.ResolvedAgentVersions) > 0 {
		resolved := make(map[string]string, len(i.ResolvedAgentVersions))
		for k, v := range i.ResolvedAgentVersions {
			resolved[k] = v
		}
		out.ResolvedAgentVersions = &resolved
	}
	if p := i.PendingImage; p != nil {
		raw, _ := json.Marshal(p.CustomImageID)
		out.PendingImage = &gen.PendingInstanceImage{CustomImageId: raw, WhenIdle: optBool(p.WhenIdle)}
	}
	if w := i.ImageWarning; w != nil {
		out.ImageWarning = &gen.InstanceImageWarning{
			Code: gen.InstanceImageWarningCode(w.Code), CustomImageId: w.CustomImageID, Reason: w.Reason,
			OccurredAt: w.OccurredAt.UTC(), RuntimeVersionId: optStr(w.RuntimeVersionID),
		}
	}
	return out
}

func (a *API) HibernateInstance(ctx context.Context, req gen.HibernateInstanceRequestObject) (gen.HibernateInstanceResponseObject, error) {
	op, err := a.actInstance(ctx, req.Instance, domain.ActionHibernate, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	return gen.HibernateInstance202JSONResponse{InstanceOperationJSONResponse: op}, nil
}

func (a *API) WakeInstance(ctx context.Context, req gen.WakeInstanceRequestObject) (gen.WakeInstanceResponseObject, error) {
	op, err := a.actInstance(ctx, req.Instance, domain.ActionWake, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	return gen.WakeInstance202JSONResponse{InstanceOperationJSONResponse: op}, nil
}

func (a *API) SnapshotInstance(ctx context.Context, req gen.SnapshotInstanceRequestObject) (gen.SnapshotInstanceResponseObject, error) {
	op, err := a.gatedOp(ctx, func() (*service.InstanceOp, error) {
		return a.Instances.Snapshot(ctx, req.Instance, deref(req.Params.IdempotencyKey))
	})
	if err != nil {
		return nil, err
	}
	return gen.SnapshotInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(op)}, nil
}

func (a *API) RebuildInstance(ctx context.Context, req gen.RebuildInstanceRequestObject) (gen.RebuildInstanceResponseObject, error) {
	op, err := a.gatedOp(ctx, func() (*service.InstanceOp, error) {
		in := service.RebuildInput{IdempotencyKey: deref(req.Params.IdempotencyKey)}
		if b := req.Body; b != nil {
			in.SnapshotID, in.TargetID, in.SkipSnapshot = deref(b.SnapshotId), deref(b.TargetId), deref(b.SkipSnapshot)
			in.RuntimeVersionID, in.ConfirmSnapshotFallback = deref(b.RuntimeVersionId), deref(b.ConfirmSnapshotFallback)
			in.AbandonFailedMigrationActivation = deref(b.AbandonFailedMigrationActivation)
		}
		return a.Instances.Rebuild(ctx, req.Instance, in)
	})
	if err != nil {
		return nil, err
	}
	return gen.RebuildInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(op)}, nil
}

func (a *API) RestoreInstance(ctx context.Context, req gen.RestoreInstanceRequestObject) (gen.RestoreInstanceResponseObject, error) {
	op, err := a.gatedOp(ctx, func() (*service.InstanceOp, error) {
		in := service.RestoreInput{IdempotencyKey: deref(req.Params.IdempotencyKey)}
		if req.Body != nil {
			in.TargetID = deref(req.Body.TargetId)
		}
		return a.Instances.Restore(ctx, req.Instance, in)
	})
	if err != nil {
		return nil, err
	}
	return gen.RestoreInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(op)}, nil
}

func (a *API) ArchiveInstance(ctx context.Context, req gen.ArchiveInstanceRequestObject) (gen.ArchiveInstanceResponseObject, error) {
	op, err := a.gatedOp(ctx, func() (*service.InstanceOp, error) {
		return requireBody(req.Body, func(b *gen.ArchiveInstanceRequest) (*service.InstanceOp, error) {
			return a.Instances.Archive(ctx, req.Instance, b.Reason, deref(req.Params.IdempotencyKey))
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.ArchiveInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(op)}, nil
}

func (a *API) TransferInstance(ctx context.Context, req gen.TransferInstanceRequestObject) (gen.TransferInstanceResponseObject, error) {
	inst, err := a.gatedInstance(ctx, func() (service.InstanceView, error) {
		return requireBody(req.Body, func(b *gen.TransferInstanceRequest) (service.InstanceView, error) {
			return a.Instances.Transfer(ctx, req.Instance, b.OwnerId)
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.TransferInstance200JSONResponse(inst), nil
}

func (a *API) RestartInstance(ctx context.Context, req gen.RestartInstanceRequestObject) (gen.RestartInstanceResponseObject, error) {
	op, err := a.actInstance(ctx, req.Instance, domain.ActionRestart, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	return gen.RestartInstance202JSONResponse{InstanceOperationJSONResponse: op}, nil
}

func (a *API) KeepInstanceAwake(ctx context.Context, req gen.KeepInstanceAwakeRequestObject) (gen.KeepInstanceAwakeResponseObject, error) {
	op, err := a.gatedOp(ctx, func() (*service.InstanceOp, error) {
		return requireBody(req.Body, func(b *gen.KeepAwakeRequest) (*service.InstanceOp, error) {
			hours := min(max(b.Hours, -1), 1000)
			return a.Instances.KeepAwake(ctx, req.Instance, time.Duration(hours)*time.Hour, deref(req.Params.IdempotencyKey))
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.KeepInstanceAwake202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(op)}, nil
}

func (a *API) PinInstance(ctx context.Context, req gen.PinInstanceRequestObject) (gen.PinInstanceResponseObject, error) {
	inst, err := a.gatedInstance(ctx, func() (service.InstanceView, error) { return a.Instances.SetPinned(ctx, req.Instance, true) })
	if err != nil {
		return nil, err
	}
	return gen.PinInstance200JSONResponse(inst), nil
}

func (a *API) UpdateInstance(ctx context.Context, req gen.UpdateInstanceRequestObject) (gen.UpdateInstanceResponseObject, error) {
	inst, err := a.gatedInstance(ctx, func() (service.InstanceView, error) {
		return requireBody(req.Body, func(b *gen.UpdateInstanceRequest) (service.InstanceView, error) {
			return a.Instances.Rename(ctx, req.Instance, b.Name)
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateInstance200JSONResponse(inst), nil
}

func (a *API) SetInstanceAgentVersions(ctx context.Context, req gen.SetInstanceAgentVersionsRequestObject) (gen.SetInstanceAgentVersionsResponseObject, error) {
	inst, err := a.gatedInstance(ctx, func() (service.InstanceView, error) {
		return requireBody(req.Body, func(b *gen.SetInstanceAgentVersionsRequest) (service.InstanceView, error) {
			return a.Instances.SetAgentVersions(ctx, req.Instance, b.AgentVersions, deref(b.ExpectedAgentVersions))
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.SetInstanceAgentVersions200JSONResponse(inst), nil
}

func (a *API) UpgradeInstanceAgentVersions(ctx context.Context, req gen.UpgradeInstanceAgentVersionsRequestObject) (gen.UpgradeInstanceAgentVersionsResponseObject, error) {
	inst, err := a.gatedInstance(ctx, func() (service.InstanceView, error) {
		var keys []string
		if req.Body != nil && req.Body.AgentKeys != nil {
			keys = *req.Body.AgentKeys
		}
		return a.Instances.UpgradeAgentVersions(ctx, req.Instance, keys)
	})
	if err != nil {
		return nil, err
	}
	return gen.UpgradeInstanceAgentVersions200JSONResponse(inst), nil
}

func (a *API) GetInstanceAgentVersions(ctx context.Context, req gen.GetInstanceAgentVersionsRequestObject) (gen.GetInstanceAgentVersionsResponseObject, error) {
	c, err := a.Instances.AgentVersionChoice(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	return gen.GetInstanceAgentVersions200JSONResponse{
		MemberVersionChoice: c.MemberVersionChoice, Applies: c.NotApplied == "", RuntimeVersion: c.RuntimeVersion,
		NotAppliedReason: optEnum[gen.InstanceAgentVersionChoiceNotAppliedReason](c.NotApplied),
		Agents: mapSlice(c.Agents, func(ag service.AgentVersionChoiceAgent) gen.InstanceAgentVersionOptions {
			return gen.InstanceAgentVersionOptions{
				AgentKey: ag.Key, DisplayName: ag.DisplayName, SelectedVersion: ag.Selected, DefaultVersion: ag.Default,
				ResolvedVersion: optStr(ag.Resolved), LatestVersion: optStr(ag.Latest), UpgradeAvailable: &ag.UpgradeAvailable,
				DeliveredVersion: optStr(ag.Delivered), InstalledVersion: optStr(ag.Installed), SelectedVersionInvalidReason: optStr(ag.SelectedInvalidReason),
				Versions: mapSlice(ag.Versions, func(v service.AgentVersionChoiceOption) gen.InstanceAgentVersionOption {
					ch := v.Channel
					if ch == "" {
						ch = "stable"
					}
					return gen.InstanceAgentVersionOption{Version: v.Version, Channel: gen.InstanceAgentVersionOptionChannel(ch), Ready: v.Ready, ReleasedAt: v.ReleasedAt}
				}),
			}
		}),
	}, nil
}

func (a *API) UnpinInstance(ctx context.Context, req gen.UnpinInstanceRequestObject) (gen.UnpinInstanceResponseObject, error) {
	inst, err := a.gatedInstance(ctx, func() (service.InstanceView, error) { return a.Instances.SetPinned(ctx, req.Instance, false) })
	if err != nil {
		return nil, err
	}
	return gen.UnpinInstance200JSONResponse(inst), nil
}

func operationDTO(o service.OperationView) gen.Operation {
	out := gen.Operation{
		Id: o.ID, InstanceId: o.InstanceID, Type: gen.OperationType(o.Type), Status: gen.OperationStatus(o.Status),
		Phase:     optStr(o.Phase),
		ErrorCode: o.ErrorCode, ErrorMessage: o.ErrorMessage, CreatedAt: o.CreatedAt,
		StartedAt: o.StartedAt, FinishedAt: o.FinishedAt,
		ProjectId: optStr(o.ProjectID), InstanceName: optStr(o.InstanceName), InstancePurged: optBool(o.InstancePurged),
		SnapshotId: optStr(o.SnapshotID), RestoreSnapshotId: optStr(o.RestoreSnapshotID), RequestedBy: optStr(o.RequestedBy),
		ActorType: optEnum[gen.OperationActorType](o.ActorType), CancelRequestedAt: o.CancelRequestedAt, Cancellable: optBool(o.Cancellable),
	}
	if o.WaitingReason != "" {
		out.WaitingReason, out.WaitingMessage, out.WaitingSince = ptr(gen.OperationWaitingReason(o.WaitingReason)), optStr(o.WaitingMessage), o.WaitingSince
	}
	return out
}

func (a *API) UpgradeInstance(ctx context.Context, req gen.UpgradeInstanceRequestObject) (gen.UpgradeInstanceResponseObject, error) {
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	var in service.UpgradeInput
	if req.Body != nil {
		in.RuntimeVersionID = deref(req.Body.RuntimeVersionId)
		image, err := nullableID(req.Body.CustomImageId, "custom_image_id")
		if err != nil {
			return nil, err
		}
		if image != nil {
			in.SetImage, in.CustomImageID = true, *image
		}
	}
	out, err := a.Instances.Upgrade(ctx, req.Instance, in, deref(req.Params.IdempotencyKey))
	if err != nil {
		return nil, err
	}
	resp := gen.UpgradeInstanceResponse{Instance: a.singleInstanceDTO(ctx, out.Instance, gate), WaitingImage: optBool(out.WaitingImage)}
	if out.Operation == nil {
		return gen.UpgradeInstance200JSONResponse(resp), nil
	}
	resp.Operation = ptr(operationDTO(*out.Operation))
	return gen.UpgradeInstance202JSONResponse(resp), nil
}

func rebuildWarningDTO(w *domain.InstanceRebuildWarning) *gen.InstanceRebuildWarning {
	if w == nil {
		return nil
	}
	return &gen.InstanceRebuildWarning{
		Code: gen.InstanceRebuildWarningCode(w.Code), Reason: w.Reason, OccurredAt: w.OccurredAt.UTC(),
		SnapshotId: optStr(w.SnapshotID), SnapshotCompletedAt: optUTC(w.SnapshotCompletedAt), OperationId: optStr(w.OperationID),
	}
}
