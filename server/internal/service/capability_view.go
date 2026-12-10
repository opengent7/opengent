package service

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/capability/skillscan"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type SkillView struct {
	ID                string
	Scope             string
	ProjectID         string
	Name              string
	Description       string
	ApplicableAgents  []string
	Status            string
	Mode              string
	CurrentVersion    int32
	ScanStatus        string
	ScanFindingsCount int
	CreatedBy         string
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

func newSkillView(r sqlc.Skill, mode string, currentVersion int32, scanStatus string, scanFindings int) SkillView {
	return SkillView{
		ID: r.ID, Scope: r.Scope, ProjectID: r.ProjectID, Name: r.Name, Description: r.Description,
		ApplicableAgents: r.ApplicableAgents, Status: r.Status, Mode: mode, CurrentVersion: currentVersion,
		ScanStatus: scanStatus, ScanFindingsCount: scanFindings,
		CreatedBy: r.CreatedBy.String, CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
	}
}

type PackageSourceView struct {
	Type         string `json:"type"`
	URL          string `json:"url"`
	Ref          string `json:"ref"`
	Commit       string `json:"commit"`
	Path         string `json:"path"`
	Plugin       string `json:"plugin"`
	SkillID      string `json:"skill_id"`
	NameOverride string `json:"name_override"`
}

func parsePackageSource(raw []byte) (PackageSourceView, error) {
	var out PackageSourceView
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("decode package source: %w", err)
	}
	return out, nil
}

type SkillVersionView struct {
	ID         string
	Version    int32
	Sha256     string
	SizeBytes  int64
	Source     PackageSourceView
	GitCommit  string
	ScanStatus string
	ScanReport *skillscan.Report
	CreatedBy  string
	CreatedAt  time.Time
}

func parseSkillScanReport(raw []byte) *skillscan.Report {
	if len(raw) == 0 {
		return nil
	}
	var rep skillscan.Report
	if err := json.Unmarshal(raw, &rep); err != nil || rep.Status == "" {
		return nil
	}
	if rep.Findings == nil {
		rep.Findings = []skillscan.Finding{}
	}
	return &rep
}

func newSkillVersionView(r sqlc.ListSkillVersionsRow) (SkillVersionView, error) {
	src, err := parsePackageSource(r.Source)
	if err != nil {
		return SkillVersionView{}, err
	}
	return SkillVersionView{
		ID: r.ID, Version: r.Version, Sha256: r.Sha256, SizeBytes: r.SizeBytes, Source: src, GitCommit: r.GitCommit,
		ScanStatus: r.ScanStatus, ScanReport: parseSkillScanReport(r.ScanReport),
		CreatedBy: r.CreatedBy.String, CreatedAt: r.CreatedAt.Time.UTC(),
	}, nil
}

type McpView struct {
	ID               string
	Scope            string
	ProjectID        string
	Name             string
	Description      string
	Kind             string
	ApplicableAgents []string
	Status           string
	ConfigVersion    int32
	Config           domain.MCPConfig
	Mode             string
	UncoveredDomains []string
	ScanStatus       string
	ScanReport       *skillscan.Report
	CreatedBy        string
	CreatedAt        time.Time
	UpdatedAt        time.Time

	row sqlc.McpServer
}

func newMcpView(r sqlc.McpServer, mode string) (McpView, error) {
	var cfg domain.MCPConfig
	if err := json.Unmarshal(r.Config, &cfg); err != nil {
		return McpView{}, fmt.Errorf("decode config of %s: %w", r.ID, err)
	}
	if cfg.Remote != nil && cfg.Remote.DeliveryMode == "" {
		cfg.Remote.DeliveryMode = domain.MCPDeliveryDirect
	}
	return McpView{
		ID: r.ID, Scope: r.Scope, ProjectID: r.ProjectID, Name: r.Name, Description: r.Description, Kind: r.Kind,
		ApplicableAgents: r.ApplicableAgents, Status: r.Status, ConfigVersion: r.ConfigVersion, Config: cfg, Mode: mode,
		ScanStatus: r.ScanStatus, ScanReport: parseSkillScanReport(r.ScanReport),
		CreatedBy: r.CreatedBy.String, CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
		row: r,
	}, nil
}

type PluginView struct {
	ID             string
	Name           string
	Description    string
	Agent          string
	Status         string
	Mode           string
	CurrentVersion int32
	SecretRefs     []PluginSecretRef
	CreatedBy      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func newPluginView(r sqlc.AgentPlugin, mode string, currentVersion int32) (PluginView, error) {
	refs := []PluginSecretRef{}
	if err := json.Unmarshal(r.SecretRefs, &refs); err != nil {
		return PluginView{}, fmt.Errorf("decode secret refs of %s: %w", r.ID, err)
	}
	return PluginView{
		ID: r.ID, Name: r.Name, Description: r.Description, Agent: r.Agent, Status: r.Status, Mode: mode,
		CurrentVersion: currentVersion, SecretRefs: refs,
		CreatedBy: r.CreatedBy.String, CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
	}, nil
}

type PluginVersionView struct {
	ID               string
	Version          int32
	Sha256           string
	SizeBytes        int64
	Source           PackageSourceView
	GitCommit        string
	Manifest         capability.Manifest
	ApprovedAt       *time.Time
	ApprovedBy       string
	CreatedBy        string
	CreatedAt        time.Time
	UncoveredDomains []string
}

func newPluginVersionView(r sqlc.ListAgentPluginVersionsRow) (PluginVersionView, error) {
	v := PluginVersionView{
		ID: r.ID, Version: r.Version, Sha256: r.Sha256, SizeBytes: r.SizeBytes, GitCommit: r.GitCommit,
		ApprovedAt: utcTimePtr(r.ApprovedAt), ApprovedBy: r.ApprovedBy.String,
		CreatedBy: r.CreatedBy.String, CreatedAt: r.CreatedAt.Time.UTC(),
	}
	var err error
	if v.Manifest, err = parsePluginManifest(r.ID, r.Manifest); err != nil {
		return PluginVersionView{}, err
	}
	if v.Source, err = parsePackageSource(r.Source); err != nil {
		return PluginVersionView{}, err
	}
	return v, nil
}

func parsePluginManifest(versionID string, raw []byte) (capability.Manifest, error) {
	var m capability.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, fmt.Errorf("decode manifest of %s: %w", versionID, err)
	}
	return m, nil
}
