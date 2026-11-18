package service

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 本文件是 Agent 目录、Runtime 版本、Runtime 验证与发布计划返回给 HTTP 层的视图（AGENTS.md §3.2：handler 不依赖 store 的行类型）。
// 时间为 UTC；可空的文本以空字符串表示没有；JSON 列已解析为领域类型。

// AgentView 是 Agent 定义。ACP 是 acp 列的解析结果，只在 kind=acp 时给出；acp 列由迁移预置，解析失败时按没有处理
// （只影响展示，不让整个目录接口失败）。
type AgentView struct {
	ID               string
	Key              string
	Kind             string
	DisplayName      string
	T3Provider       string
	Executable       string
	EnvRequirements  []string
	AuthMethods      []string
	EnabledByDefault bool
	ACP              *domain.ACPSpec
}

func newAgentView(a sqlc.AgentDefinition) AgentView {
	v := AgentView{
		ID: a.ID, Key: a.Key, Kind: a.Kind, DisplayName: a.DisplayName, T3Provider: a.T3Provider,
		Executable: a.Executable, EnvRequirements: a.EnvRequirements, AuthMethods: a.AuthMethods, EnabledByDefault: a.EnabledByDefault,
	}
	if spec, err := ACPSpecOf(a); err == nil {
		v.ACP = spec
	}
	return v
}

func newAgentViews(rows []sqlc.AgentDefinition) []AgentView {
	out := make([]AgentView, 0, len(rows))
	for _, r := range rows {
		out = append(out, newAgentView(r))
	}
	return out
}

// AgentVersionView 是 Agent 版本及其所属 Agent 的 key 与制品（PRD §9.3）。Channel 为空表示还没有发布到通道。
type AgentVersionView struct {
	ID                string
	AgentKey          string
	Version           string
	Status            string
	Channel           string
	CompatibleRuntime string
	BlockedReason     string
	Packages          domain.AgentPackages
	ReleasedAt        *time.Time
	CreatedAt         time.Time
	Artifacts         []AgentArtifactView
}

// AgentArtifactView 是某个平台的制品。不包含对象存储中的入口路径与拉取租约。
type AgentArtifactView struct {
	Platform  string
	Status    string
	Source    string
	Sha256    string
	SizeBytes int64
	Error     string
	ReadyAt   *time.Time
	UpdatedAt time.Time
}

// newAgentVersionView 解析 packages 列；无法解析时返回错误（与接口此前的行为一致）。
func newAgentVersionView(v sqlc.AgentVersion, agentKey string, artifacts []sqlc.AgentArtifact) (*AgentVersionView, error) {
	pkgs, err := PackagesOf(v)
	if err != nil {
		return nil, err
	}
	out := &AgentVersionView{
		ID: v.ID, AgentKey: agentKey, Version: v.Version, Status: v.Status, Channel: v.Channel.String,
		CompatibleRuntime: v.CompatibleRuntime, BlockedReason: v.BlockedReason, Packages: pkgs,
		ReleasedAt: utcTimePtr(v.ReleasedAt), CreatedAt: v.CreatedAt.Time.UTC(),
	}
	if len(artifacts) > 0 {
		out.Artifacts = make([]AgentArtifactView, 0, len(artifacts))
		for _, a := range artifacts {
			out.Artifacts = append(out.Artifacts, newAgentArtifactView(a))
		}
	}
	return out, nil
}

func newAgentArtifactView(a sqlc.AgentArtifact) AgentArtifactView {
	return AgentArtifactView{
		Platform: a.Platform, Status: a.Status, Source: a.Source, Sha256: a.Sha256, SizeBytes: a.SizeBytes, Error: a.Error,
		ReadyAt: utcTimePtr(a.ReadyAt), UpdatedAt: a.UpdatedAt.Time.UTC(),
	}
}

// RuntimeVersionView 是 Runtime 版本及其最近一次自动验证。
type RuntimeVersionView struct {
	ID                  string
	Version             string
	ImageRef            string
	T3Version           string
	RuntimeAgentVersion string
	MinClientVersion    string
	AgentConstraints    map[string]string
	Status              string
	IsDefault           bool
	BlockedReason       string
	Features            []string
	CreatedAt           time.Time
	// LatestVerification 为 nil 表示还没有验证。
	LatestVerification *RuntimeVerificationSummary
}

// RuntimeVerificationSummary 是 Runtime 版本列表中的最近一次验证。
type RuntimeVerificationSummary struct {
	ID         string
	Status     string
	FinishedAt *time.Time
}

// newRuntimeVersionView 解析 agent_constraints 列；无法解析时返回错误（与接口此前的行为一致）。
func newRuntimeVersionView(rv sqlc.RuntimeVersion, latest *sqlc.RuntimeVerification) (RuntimeVersionView, error) {
	constraints := map[string]string{}
	if err := json.Unmarshal(rv.AgentConstraints, &constraints); err != nil {
		return RuntimeVersionView{}, fmt.Errorf("decode agent constraints of %s: %w", rv.ID, err)
	}
	out := RuntimeVersionView{
		ID: rv.ID, Version: rv.Version, ImageRef: rv.ImageRef, T3Version: rv.T3Version,
		RuntimeAgentVersion: rv.RuntimeAgentVersion, MinClientVersion: rv.MinClientVersion, AgentConstraints: constraints,
		Status: rv.Status, IsDefault: rv.IsDefault, BlockedReason: rv.BlockedReason, Features: rv.Features,
		CreatedAt: rv.CreatedAt.Time.UTC(),
	}
	if latest != nil {
		out.LatestVerification = &RuntimeVerificationSummary{ID: latest.ID, Status: latest.Status, FinishedAt: utcTimePtr(latest.FinishedAt)}
	}
	return out, nil
}

// RuntimeVerificationView 是一次 Runtime 自动验证。Report 不包含创建时快照的验证设置。
type RuntimeVerificationView struct {
	ID               string
	RuntimeVersionID string
	Status           string
	TenantID         string
	InstanceID       string
	Error            string
	CreatedBy        string
	Report           RuntimeVerificationReportView
	CreatedAt        time.Time
	UpdatedAt        time.Time
	FinishedAt       *time.Time
}

// RuntimeVerificationReportView 是验证报告中对外的部分。DurationMS 为 nil 表示报告中没有该字段。
type RuntimeVerificationReportView struct {
	Checks     []runtimeagent.Check
	StartedAt  *time.Time
	DurationMS *int64
}

// newRuntimeVerificationView 解析 report 列；无法解析时返回错误（与接口此前的行为一致）。
func newRuntimeVerificationView(v sqlc.RuntimeVerification) (RuntimeVerificationView, error) {
	var report struct {
		Checks     []runtimeagent.Check `json:"checks"`
		StartedAt  *time.Time           `json:"started_at"`
		DurationMS *int64               `json:"duration_ms"`
	}
	if err := json.Unmarshal(v.Report, &report); err != nil {
		return RuntimeVerificationView{}, fmt.Errorf("decode report of runtime verification %s: %w", v.ID, err)
	}
	return RuntimeVerificationView{
		ID: v.ID, RuntimeVersionID: v.RuntimeVersionID, Status: v.Status, TenantID: v.TenantID,
		InstanceID: v.InstanceID.String, Error: v.Error, CreatedBy: v.CreatedBy,
		Report:    RuntimeVerificationReportView{Checks: report.Checks, StartedAt: report.StartedAt, DurationMS: report.DurationMS},
		CreatedAt: v.CreatedAt.Time.UTC(), UpdatedAt: v.UpdatedAt.Time.UTC(), FinishedAt: utcTimePtr(v.FinishedAt),
	}, nil
}

// RuntimeRolloutView 是平台发布计划及其进度与当前符合条件的实例数。
type RuntimeRolloutView struct {
	ID                      string
	RuntimeVersionID        string
	Strategy                string
	CanaryPercent           int
	FailureThresholdPercent int
	Status                  string
	PauseReason             string
	CreatedBy               string
	CreatedAt               time.Time
	UpdatedAt               time.Time
	Progress                RuntimeRolloutProgress
	RemainingEligible       int64
}

// RuntimeRolloutProgress 是发布计划各状态的实例数。
type RuntimeRolloutProgress struct {
	Pending      int64
	WaitingImage int64
	Upgrading    int64
	Applied      int64
	Failed       int64
}

func newRuntimeRolloutView(r sqlc.RuntimeRollout, p sqlc.GetRuntimeRolloutProgressRow, remaining int64) RuntimeRolloutView {
	return RuntimeRolloutView{
		ID: r.ID, RuntimeVersionID: r.RuntimeVersionID, Strategy: r.Strategy,
		CanaryPercent: int(r.CanaryPercent), FailureThresholdPercent: int(r.FailureThresholdPercent),
		Status: r.Status, PauseReason: r.PauseReason, CreatedBy: r.CreatedBy,
		CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
		Progress: RuntimeRolloutProgress{
			Pending: p.Pending, WaitingImage: p.WaitingImage, Upgrading: p.Upgrading, Applied: p.Applied, Failed: p.Failed,
		},
		RemainingEligible: remaining,
	}
}
