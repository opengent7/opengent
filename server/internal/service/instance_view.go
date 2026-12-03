package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// InstanceView 是 InstanceService 返回给 HTTP 层的实例（AGENTS.md §3.2：handler 不依赖 store 的行类型）。时间为 UTC；
// 可空的 ID 以空字符串表示没有；JSON 列已解析为领域类型，无法解析时按没有处理（与响应中省略该字段一致）。
type InstanceView struct {
	ID            string
	Revision      int64
	ProjectID     string
	OwnerID       string
	Name          string
	State         string
	DesiredState  string
	InstanceClass string
	CPUMillis     int64
	MemoryBytes   int64
	DiskBytes     int64
	// RuntimeVersionID 是当前版本；PendingRuntimeVersionID 是下次启动时生效的版本（没有时为空）。
	RuntimeVersionID        string
	PendingRuntimeVersionID string
	// AgentVersions 是成员为各 Agent 选择的版本（没有选择时为空）。
	AgentVersions      map[string]string
	CustomImageID      string
	CustomImageBuildID string
	PendingImage       *domain.PendingImage
	ImageWarning       *domain.InstanceImageWarning
	EgressWarning      *domain.InstanceEgressWarning
	RebuildWarning     *domain.InstanceRebuildWarning
	TargetID           string
	NodeID             string
	Pinned             bool
	StatusReason       string
	StatusMessage      string
	// ArchiveExpiresAt、DeleteAfter 只在对应状态（archived、delete_pending）下给出。
	ArchiveExpiresAt *time.Time
	DeleteAfter      *time.Time
	KeepAwakeUntil   *time.Time
	LastActiveAt     *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time

	// row 是原始行，供 service 内部继续使用（例如 LifecycleTimes），不暴露给 handler。
	row sqlc.AgentInstance
}

// OperationView 是 InstanceService 返回给 HTTP 层的生命周期操作。可空字段以空字符串或 nil 表示没有。
type OperationView struct {
	ID                string
	InstanceID        string
	Type              string
	Status            string
	ErrorCode         string
	ErrorMessage      string
	SnapshotID        string
	RestoreSnapshotID string
	ActorType         string
	RequestedBy       string
	// WaitingReason 是操作等待容量的原因（lifecycle.WaitingNoCapacity / WaitingUnschedulable），不等待时为空（D-115）。
	WaitingReason     string
	WaitingMessage    string
	WaitingSince      *time.Time
	CancelRequestedAt *time.Time
	// Cancellable 表示现在可以取消（lifecycle.Cancellable 且尚未请求取消）。
	Cancellable bool
	CreatedAt   time.Time
	StartedAt   *time.Time
	FinishedAt  *time.Time
}

func newInstanceView(i sqlc.AgentInstance) InstanceView {
	v := InstanceView{
		ID: i.ID, Revision: i.Revision, ProjectID: i.ProjectID, OwnerID: i.OwnerID, Name: i.Name,
		State: i.State, DesiredState: i.DesiredState, InstanceClass: i.InstanceClass,
		CPUMillis: i.CpuMillis, MemoryBytes: i.MemoryBytes, DiskBytes: i.DiskBytes,
		RuntimeVersionID: i.RuntimeVersionID, PendingRuntimeVersionID: i.PendingRuntimeVersionID.String,
		AgentVersions: domain.ParseMemberAgentVersions(i.AgentVersions),
		CustomImageID: i.CustomImageID.String, CustomImageBuildID: i.CustomImageBuildID.String,
		TargetID: i.TargetID.String, NodeID: i.NodeID.String, Pinned: i.Pinned,
		StatusReason: i.StatusReason, StatusMessage: i.StatusMessage,
		KeepAwakeUntil: utcTimePtr(i.KeepAwakeUntil), LastActiveAt: utcTimePtr(i.LastActiveAt),
		CreatedAt: i.CreatedAt.Time.UTC(), UpdatedAt: i.UpdatedAt.Time.UTC(),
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

func newInstanceViews(rows []sqlc.AgentInstance) []InstanceView {
	out := make([]InstanceView, 0, len(rows))
	for _, r := range rows {
		out = append(out, newInstanceView(r))
	}
	return out
}

func newOperationViews(rows []sqlc.Operation) []OperationView {
	out := make([]OperationView, 0, len(rows))
	for _, r := range rows {
		out = append(out, newOperationView(r))
	}
	return out
}

func newOperationView(o sqlc.Operation) OperationView {
	return OperationView{
		ID: o.ID, InstanceID: o.InstanceID, Type: o.Type, Status: o.Status,
		ErrorCode: o.ErrorCode, ErrorMessage: o.ErrorMessage,
		SnapshotID: o.SnapshotID.String, RestoreSnapshotID: o.RestoreSnapshotID.String,
		ActorType: o.ActorType, RequestedBy: o.RequestedBy.String,
		WaitingReason: o.WaitingReason, WaitingMessage: o.WaitingMessage, WaitingSince: utcTimePtr(o.WaitingSince),
		CancelRequestedAt: utcTimePtr(o.CancelRequestedAt), Cancellable: !o.CancelRequestedAt.Valid && lifecycle.Cancellable(o),
		CreatedAt: o.CreatedAt.Time.UTC(), StartedAt: utcTimePtr(o.StartedAt), FinishedAt: utcTimePtr(o.FinishedAt),
	}
}

// utcTimePtr 把可空时间转为 UTC 指针；没有时为 nil。
func utcTimePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	u := t.Time.UTC()
	return &u
}
