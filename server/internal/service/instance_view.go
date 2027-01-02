package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type InstanceView struct {
	ID                           string
	Revision                     int64
	ProjectID                    string
	OwnerID                      string
	Name                         string
	State                        string
	DesiredState                 string
	InstanceClass                string
	CPUMillis                    int64
	MemoryBytes                  int64
	DiskBytes                    int64
	RuntimeVersionID             string
	PendingRuntimeVersionID      string
	AgentVersions                map[string]string
	ResolvedAgentVersions        map[string]string
	CustomImageID                string
	CustomImageBuildID           string
	PendingImage                 *domain.PendingImage
	ImageWarning                 *domain.InstanceImageWarning
	EgressWarning                *domain.InstanceEgressWarning
	RebuildWarning               *domain.InstanceRebuildWarning
	TargetID                     string
	NodeID                       string
	Pinned                       bool
	StatusReason                 string
	StatusMessage                string
	ArchiveExpiresAt             *time.Time
	DeleteAfter                  *time.Time
	KeepAwakeUntil               *time.Time
	LastActiveAt                 *time.Time
	CapabilityRestartRequiredAt  *time.Time
	ModelRestartRequiredAt       *time.Time
	CapabilitySyncRevision       int64
	McpGatewayUnsupportedServers []string
	CreatedAt                    time.Time
	UpdatedAt                    time.Time

	row sqlc.GetInstanceViewRow
}

type OperationView struct {
	ID                string
	ProjectID         string
	InstanceID        string
	InstanceName      string
	InstancePurged    bool
	Type              string
	Status            string
	Phase             string
	ErrorCode         string
	ErrorMessage      string
	SnapshotID        string
	RestoreSnapshotID string
	ActorType         string
	RequestedBy       string
	WaitingReason     string
	WaitingMessage    string
	WaitingSince      *time.Time
	CancelRequestedAt *time.Time
	Cancellable       bool
	CreatedAt         time.Time
	StartedAt         *time.Time
	FinishedAt        *time.Time
}

func instanceViewRowFromAgentInstance(i sqlc.AgentInstance) sqlc.GetInstanceViewRow {
	return sqlc.GetInstanceViewRow{
		ID:                           i.ID,
		TenantID:                     i.TenantID,
		ProjectID:                    i.ProjectID,
		OwnerID:                      i.OwnerID,
		Name:                         i.Name,
		State:                        i.State,
		DesiredState:                 i.DesiredState,
		TargetID:                     i.TargetID,
		NodeID:                       i.NodeID,
		InstanceClass:                i.InstanceClass,
		CpuMillis:                    i.CpuMillis,
		MemoryBytes:                  i.MemoryBytes,
		DiskBytes:                    i.DiskBytes,
		RuntimeVersionID:             i.RuntimeVersionID,
		Image:                        i.Image,
		StatusReason:                 i.StatusReason,
		StatusMessage:                i.StatusMessage,
		DeleteAfter:                  i.DeleteAfter,
		Pinned:                       i.Pinned,
		LastActiveAt:                 i.LastActiveAt,
		StateChangedAt:               i.StateChangedAt,
		CreatedAt:                    i.CreatedAt,
		UpdatedAt:                    i.UpdatedAt,
		KeepAwakeUntil:               i.KeepAwakeUntil,
		ArchiveExpiresAt:             i.ArchiveExpiresAt,
		PendingRuntimeVersionID:      i.PendingRuntimeVersionID,
		CustomImageID:                i.CustomImageID,
		CustomImageBuildID:           i.CustomImageBuildID,
		PendingImage:                 i.PendingImage,
		ImageWarning:                 i.ImageWarning,
		SessionDeadline:              i.SessionDeadline,
		SessionCheckedAt:             i.SessionCheckedAt,
		SandboxImage:                 i.SandboxImage,
		SandboxRuntimeVersionID:      i.SandboxRuntimeVersionID,
		EgressWarning:                i.EgressWarning,
		RebuildWarning:               i.RebuildWarning,
		ModelRestartRequiredAt:       i.ModelRestartRequiredAt,
		AgentVersions:                i.AgentVersions,
		EnvironmentIDStatus:          i.EnvironmentIDStatus,
		Revision:                     i.Revision,
		CapabilityRestartRequiredAt:  i.CapabilityRestartRequiredAt,
		McpGatewayUnsupportedServers: i.McpGatewayUnsupportedServers,
		CapabilitySyncRevision:       i.CapabilitySyncRevision,
		RuntimeRunOpID:               i.RuntimeRunOpID,
		ResolvedAgentVersions:        i.ResolvedAgentVersions,
		DesiredManagedPolicyDigest:   i.DesiredManagedPolicyDigest,
		AppliedManagedPolicyDigest:   i.AppliedManagedPolicyDigest,
		PolicyRestartRequiredAt:      i.PolicyRestartRequiredAt,
		T3MigrationConfigSeq:         i.T3MigrationConfigSeq,
		T3MigrationObservedRunOpID:   i.T3MigrationObservedRunOpID,
		T3MigrationBootEpoch:         i.T3MigrationBootEpoch,
		PolicyGeneration:             i.PolicyGeneration,
		PolicyRemotePending:          i.PolicyRemotePending,
		PolicyReceipt:                i.PolicyReceipt,
		PolicyReceiptSeq:             i.PolicyReceiptSeq,
		CapabilityDesiredRevision:    i.CapabilityDesiredRevision,
	}
}

func newInstanceViewFromRow(i sqlc.GetInstanceViewRow) InstanceView {
	v := InstanceView{
		ID: i.ID, Revision: i.Revision, ProjectID: i.ProjectID, OwnerID: i.OwnerID, Name: i.Name,
		State: i.State, DesiredState: i.DesiredState, InstanceClass: i.InstanceClass,
		CPUMillis: i.CpuMillis, MemoryBytes: i.MemoryBytes, DiskBytes: i.DiskBytes,
		RuntimeVersionID: i.RuntimeVersionID, PendingRuntimeVersionID: i.PendingRuntimeVersionID.String,
		AgentVersions:         domain.ParseMemberAgentVersions(i.AgentVersions),
		ResolvedAgentVersions: domain.ParseMemberAgentVersions(i.ResolvedAgentVersions),
		CustomImageID:         i.CustomImageID.String, CustomImageBuildID: i.CustomImageBuildID.String,
		TargetID: i.TargetID.String, NodeID: i.NodeID.String, Pinned: i.Pinned,
		StatusReason: i.StatusReason, StatusMessage: i.StatusMessage,
		KeepAwakeUntil: utcTimePtr(i.KeepAwakeUntil), LastActiveAt: utcTimePtr(i.LastActiveAt),
		CapabilityRestartRequiredAt:  utcTimePtr(i.CapabilityRestartRequiredAt),
		ModelRestartRequiredAt:       utcTimePtr(i.ModelRestartRequiredAt),
		CapabilitySyncRevision:       i.CapabilitySyncRevision,
		McpGatewayUnsupportedServers: i.McpGatewayUnsupportedServers,
		CreatedAt:                    i.CreatedAt.Time.UTC(), UpdatedAt: i.UpdatedAt.Time.UTC(),
		row: i,
	}
	if p, err := domain.ParsePendingImage(i.PendingImage); err == nil {
		v.PendingImage = p
	}
	if w, err := domain.ParseImageWarning(i.ImageWarning); err == nil {
		v.ImageWarning = w
	}
	if w, err := domain.ParseEgressWarning(i.EgressWarning); err == nil {
		v.EgressWarning = w
	}
	if w, err := domain.ParseRebuildWarning(i.RebuildWarning); err == nil {
		v.RebuildWarning = w
	}
	if i.State == string(domain.StateArchived) {
		v.ArchiveExpiresAt = utcTimePtr(i.ArchiveExpiresAt)
	}
	if i.State == string(domain.StateDeletePending) {
		v.DeleteAfter = utcTimePtr(i.DeleteAfter)
	}
	return v
}

func newInstanceView(i sqlc.AgentInstance) InstanceView {
	return newInstanceViewFromRow(instanceViewRowFromAgentInstance(i))
}

func newInstanceViews(rows []sqlc.AgentInstance) []InstanceView {
	return mapRows(rows, newInstanceView)
}

func newOperationViews(rows []sqlc.Operation) []OperationView {
	return mapRows(rows, newOperationView)
}

func newOperationView(o sqlc.Operation) OperationView {
	return OperationView{
		ID: o.ID, ProjectID: o.ProjectID, InstanceID: o.InstanceID, Type: o.Type, Status: o.Status, Phase: o.Phase,
		ErrorCode: o.ErrorCode, ErrorMessage: o.ErrorMessage,
		SnapshotID: o.SnapshotID.String, RestoreSnapshotID: o.RestoreSnapshotID.String,
		ActorType: o.ActorType, RequestedBy: o.RequestedBy.String,
		WaitingReason: o.WaitingReason, WaitingMessage: o.WaitingMessage, WaitingSince: utcTimePtr(o.WaitingSince),
		CancelRequestedAt: utcTimePtr(o.CancelRequestedAt), Cancellable: !o.CancelRequestedAt.Valid && lifecycle.Cancellable(o),
		CreatedAt: o.CreatedAt.Time.UTC(), StartedAt: utcTimePtr(o.StartedAt), FinishedAt: utcTimePtr(o.FinishedAt),
	}
}

func newTenantOperationViews(rows []sqlc.ListTenantOperationsPageRow) []OperationView {
	out := make([]OperationView, 0, len(rows))
	for _, r := range rows {
		v := newOperationView(sqlc.Operation{
			ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID, InstanceID: r.InstanceID,
			Type: r.Type, Status: r.Status, Phase: r.Phase, PhaseStartedAt: r.PhaseStartedAt,
			ActorType: r.ActorType, RequestedBy: r.RequestedBy, IdempotencyKey: r.IdempotencyKey,
			Attempts: r.Attempts, NodeResult: r.NodeResult, NodeError: r.NodeError,
			ErrorCode: r.ErrorCode, ErrorMessage: r.ErrorMessage,
			CreatedAt: r.CreatedAt, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, UpdatedAt: r.UpdatedAt,
			StopGraceSeconds: r.StopGraceSeconds, IdempotencyFingerprint: r.IdempotencyFingerprint,
			SnapshotID: r.SnapshotID, RestoreSnapshotID: r.RestoreSnapshotID, ResumeState: r.ResumeState,
			RebuildTargetID: r.RebuildTargetID, RebuildFallbackAllowed: r.RebuildFallbackAllowed,
			WaitingReason: r.WaitingReason, WaitingMessage: r.WaitingMessage, WaitingSince: r.WaitingSince,
			CancelRequestedAt: r.CancelRequestedAt,
		})
		v.InstanceName = r.InstanceName
		v.InstancePurged = r.InstanceState == string(domain.StatePurged)
		out = append(out, v)
	}
	return out
}

func utcTimePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	u := t.Time.UTC()
	return &u
}
