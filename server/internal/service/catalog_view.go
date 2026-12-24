package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type AgentView struct {
	ID                    string
	Key                   string
	Kind                  string
	DisplayName           string
	T3Provider            string
	Executable            string
	EnvRequirements       []string
	AuthMethods           []string
	EnabledByDefault      bool
	NPMPackage            string
	UpstreamSyncSupported bool
	VersionPolicy         domain.AgentVersionPolicy
	InvalidPolicyFields   []string
	ACP                   *domain.ACPSpec
}

func agentPolicyForDisplay(raw []byte) (domain.AgentVersionPolicy, []string) {
	if policy, err := domain.ParseAgentVersionPolicy(raw); err == nil {
		return policy, nil
	}
	fields := []string{"range", "auto_discover", "auto_publish", "cooldown_hours"}
	var stored map[string]json.RawMessage
	if json.Unmarshal(raw, &stored) != nil || stored == nil {
		return domain.DefaultAgentVersionPolicy(), fields
	}
	var invalid []string
	for _, key := range fields {
		value, ok := stored[key]
		if !ok {
			continue
		}
		single, _ := json.Marshal(map[string]json.RawMessage{key: value})
		if _, err := domain.ParseAgentVersionPolicy(single); err != nil {
			invalid = append(invalid, key)
			delete(stored, key)
		}
	}
	clean, _ := json.Marshal(stored)
	policy, err := domain.ParseAgentVersionPolicy(clean)
	if err != nil || len(invalid) == 0 {
		return domain.DefaultAgentVersionPolicy(), fields
	}
	return policy, invalid
}

func newAgentView(a sqlc.AgentDefinition) AgentView {
	v := AgentView{
		ID: a.ID, Key: a.Key, Kind: a.Kind, DisplayName: a.DisplayName, T3Provider: a.T3Provider,
		Executable: a.Executable, EnvRequirements: a.EnvRequirements, AuthMethods: a.AuthMethods, EnabledByDefault: a.EnabledByDefault,
		NPMPackage: agentNPMPackageOf(a), UpstreamSyncSupported: agentSupportsUpstreamSync(a),
	}
	v.VersionPolicy, v.InvalidPolicyFields = agentPolicyForDisplay(a.VersionPolicy)
	if spec, err := ACPSpecOf(a); err == nil {
		v.ACP = spec
	}
	return v
}

func newAgentViews(rows []sqlc.AgentDefinition) []AgentView {
	return mapRows(rows, newAgentView)
}

type AgentVersionView struct {
	ID                  string
	AgentKey            string
	Version             string
	Status              string
	Channel             string
	CompatibleRuntime   string
	BlockedReason       string
	Packages            domain.AgentPackages
	ReleasedAt          *time.Time
	UpstreamPublishedAt *time.Time
	SemverValid         bool
	CreatedAt           time.Time
	Artifacts           []AgentArtifactView
}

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

func newAgentVersionView(v sqlc.AgentVersion, agentKey string, artifacts []sqlc.AgentArtifact) (*AgentVersionView, error) {
	pkgs, err := PackagesOf(v)
	if err != nil {
		return nil, err
	}
	out := &AgentVersionView{
		ID: v.ID, AgentKey: agentKey, Version: v.Version, Status: v.Status, Channel: v.Channel.String,
		CompatibleRuntime: v.CompatibleRuntime, BlockedReason: v.BlockedReason, Packages: pkgs,
		ReleasedAt: utcTimePtr(v.ReleasedAt), UpstreamPublishedAt: utcTimePtr(v.UpstreamPublishedAt),
		SemverValid: domain.IsAgentSemver(v.Version), CreatedAt: v.CreatedAt.Time.UTC(),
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

type RuntimeVersionView struct {
	MetadataRevision        int64
	ManifestVersion         string
	ControlledAccessV2Known bool
	ID                      string
	Version                 string
	ImageRef                string
	T3Version               string
	RuntimeAgentVersion     string
	MinClientVersion        string
	SettingsDefaultsDigest  string
	T3V2Migrations          []int
	ControlledAccessV2      bool
	AgentConstraints        map[string]string
	Status                  string
	IsDefault               bool
	BlockedReason           string
	Features                []string
	InstalledCLIs           map[string]string
	ManifestSource          string
	CreatedAt               time.Time
	LatestVerification      *RuntimeVerificationSummary
}

type RuntimeVerificationSummary struct {
	ID         string
	Status     string
	FinishedAt *time.Time
}

func newRuntimeVersionView(rv sqlc.RuntimeVersion, latest *sqlc.RuntimeVerification) (RuntimeVersionView, error) {
	constraints := map[string]string{}
	if err := json.Unmarshal(rv.AgentConstraints, &constraints); err != nil {
		return RuntimeVersionView{}, fmt.Errorf("decode agent constraints of %s: %w", rv.ID, err)
	}
	installedCLIs := map[string]string{}
	if len(rv.InstalledClis) > 0 {
		if err := json.Unmarshal(rv.InstalledClis, &installedCLIs); err != nil {
			return RuntimeVersionView{}, fmt.Errorf("decode installed clis of %s: %w", rv.ID, err)
		}
	}
	var migrations []int
	if trimmed := bytes.TrimSpace(rv.T3V2Migrations); len(trimmed) > 0 && string(trimmed) != "null" {
		if err := json.Unmarshal(trimmed, &migrations); err != nil {
			return RuntimeVersionView{}, fmt.Errorf("decode t3_v2_migrations of %s: %w", rv.ID, err)
		}
	}
	manifestSource := rv.ManifestSource
	if manifestSource == "" {
		manifestSource = domain.RuntimeManifestSourceManual
	}
	out := RuntimeVersionView{
		MetadataRevision: rv.MetadataRevision, ManifestVersion: rv.ManifestVersion, ControlledAccessV2Known: rv.ControlledAccessV2Known || rv.ControlledAccessV2,
		ID: rv.ID, Version: rv.Version, ImageRef: rv.ImageRef, T3Version: rv.T3Version,
		RuntimeAgentVersion: rv.RuntimeAgentVersion, MinClientVersion: rv.MinClientVersion,
		SettingsDefaultsDigest: rv.SettingsDefaultsDigest, T3V2Migrations: migrations,
		ControlledAccessV2: rv.ControlledAccessV2, AgentConstraints: constraints,
		Status: rv.Status, IsDefault: rv.IsDefault, BlockedReason: rv.BlockedReason, Features: rv.Features,
		InstalledCLIs: installedCLIs, ManifestSource: manifestSource,
		CreatedAt: rv.CreatedAt.Time.UTC(),
	}
	if latest != nil {
		out.LatestVerification = &RuntimeVerificationSummary{ID: latest.ID, Status: latest.Status, FinishedAt: utcTimePtr(latest.FinishedAt)}
	}
	return out, nil
}

type RuntimeVerificationView struct {
	MetadataRevision int64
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

type RuntimeVerificationReportView struct {
	Checks     []runtimeagent.Check
	Coverage   *domain.RuntimeVerificationCoverage
	GateB      *GateBEvidence
	StartedAt  *time.Time
	DurationMS *int64
}

func newRuntimeVerificationView(v sqlc.RuntimeVerification) (RuntimeVerificationView, error) {
	var report struct {
		Checks     []runtimeagent.Check                `json:"checks"`
		Coverage   *domain.RuntimeVerificationCoverage `json:"coverage"`
		GateB      *GateBEvidence                      `json:"gate_b"`
		StartedAt  *time.Time                          `json:"started_at"`
		DurationMS *int64                              `json:"duration_ms"`
	}
	if err := json.Unmarshal(v.Report, &report); err != nil {
		return RuntimeVerificationView{}, fmt.Errorf("decode report of runtime verification %s: %w", v.ID, err)
	}
	return RuntimeVerificationView{
		MetadataRevision: v.MetadataRevision,
		ID:               v.ID, RuntimeVersionID: v.RuntimeVersionID, Status: v.Status, TenantID: v.TenantID,
		InstanceID: v.InstanceID.String, Error: v.Error, CreatedBy: v.CreatedBy,
		Report: RuntimeVerificationReportView{
			Checks: report.Checks, Coverage: report.Coverage, GateB: report.GateB,
			StartedAt: report.StartedAt, DurationMS: report.DurationMS,
		},
		CreatedAt: v.CreatedAt.Time.UTC(), UpdatedAt: v.UpdatedAt.Time.UTC(), FinishedAt: utcTimePtr(v.FinishedAt),
	}, nil
}

type RuntimeRolloutRollbackSummary struct {
	Pending             int64 `json:"pending"`
	RollingBack         int64 `json:"rolling_back"`
	RolledBack          int64 `json:"rolled_back"`
	Failed              int64 `json:"failed"`
	SkippedIncompatible int64 `json:"skipped_incompatible"`
	SkippedOverridden   int64 `json:"skipped_overridden"`
	SkippedNotApplied   int64 `json:"skipped_not_applied"`
	WaitingActiveOp     int64 `json:"waiting_active_op"`
}

type RuntimeRolloutView struct {
	ID                      string
	RuntimeVersionID        string
	Strategy                string
	CanaryPercent           int
	FailureThresholdPercent int
	Status                  string
	PauseReason             string
	RollbackStatus          string
	RolledBackAt            *time.Time
	RolledBackBy            string
	RollbackSummary         *RuntimeRolloutRollbackSummary
	CreatedBy               string
	CreatedAt               time.Time
	UpdatedAt               time.Time
	Progress                RuntimeRolloutProgress
	RemainingEligible       int64
}

type RuntimeRolloutProgress struct {
	Pending      int64
	WaitingImage int64
	Upgrading    int64
	Applied      int64
	Failed       int64
}

func newRuntimeRolloutView(r sqlc.RuntimeRollout, p sqlc.GetRuntimeRolloutProgressRow, remaining int64) RuntimeRolloutView {
	v := RuntimeRolloutView{
		ID: r.ID, RuntimeVersionID: r.RuntimeVersionID, Strategy: r.Strategy,
		CanaryPercent: int(r.CanaryPercent), FailureThresholdPercent: int(r.FailureThresholdPercent),
		Status: r.Status, PauseReason: r.PauseReason,
		RollbackStatus: r.RollbackStatus, RolledBackAt: utcTimePtr(r.RolledBackAt), RolledBackBy: r.RolledBackBy.String,
		CreatedBy: r.CreatedBy,
		CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
		Progress: RuntimeRolloutProgress{
			Pending: p.Pending, WaitingImage: p.WaitingImage, Upgrading: p.Upgrading, Applied: p.Applied, Failed: p.Failed,
		},
		RemainingEligible: remaining,
	}
	if r.RollbackStatus != "" && len(r.RollbackSummary) > 0 {
		var summary RuntimeRolloutRollbackSummary
		if err := json.Unmarshal(r.RollbackSummary, &summary); err == nil {
			v.RollbackSummary = &summary
		}
	}
	return v
}
