package service

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 本文件是 Skill、MCP 与 Agent 插件返回给 HTTP 层的视图（AGENTS.md §3.2：handler 不依赖 store 的行类型）。
// 时间为 UTC；可空的文本以空字符串表示没有；JSON 列已解析。不包含包内容与密钥 ID 列表。

// SkillView 是 Skill 与其下发方式、当前版本号。
type SkillView struct {
	ID               string
	Scope            string
	ProjectID        string
	Name             string
	Description      string
	ApplicableAgents []string
	Status           string
	Mode             string
	CurrentVersion   int32
	CreatedBy        string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

func newSkillView(r sqlc.Skill, mode string, currentVersion int32) SkillView {
	return SkillView{
		ID: r.ID, Scope: r.Scope, ProjectID: r.ProjectID, Name: r.Name, Description: r.Description,
		ApplicableAgents: r.ApplicableAgents, Status: r.Status, Mode: mode, CurrentVersion: currentVersion,
		CreatedBy: r.CreatedBy.String, CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
	}
}

// PackageSourceView 是版本的来源（upload 或 git，不含令牌）；空字符串表示没有。
type PackageSourceView struct {
	Type   string `json:"type"`
	URL    string `json:"url"`
	Ref    string `json:"ref"`
	Commit string `json:"commit"`
	Path   string `json:"path"`
	Plugin string `json:"plugin"`
}

func parsePackageSource(raw []byte) (PackageSourceView, error) {
	var out PackageSourceView
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("decode package source: %w", err)
	}
	return out, nil
}

// SkillVersionView 是 Skill 的一个版本（不含包内容）。
type SkillVersionView struct {
	ID        string
	Version   int32
	Sha256    string
	SizeBytes int64
	Source    PackageSourceView
	GitCommit string
	CreatedBy string
	CreatedAt time.Time
}

// newSkillVersionView 解析 source 列；无法解析时返回错误（与接口此前的行为一致）。
func newSkillVersionView(r sqlc.ListSkillVersionsRow) (SkillVersionView, error) {
	src, err := parsePackageSource(r.Source)
	if err != nil {
		return SkillVersionView{}, err
	}
	return SkillVersionView{
		ID: r.ID, Version: r.Version, Sha256: r.Sha256, SizeBytes: r.SizeBytes, Source: src, GitCommit: r.GitCommit,
		CreatedBy: r.CreatedBy.String, CreatedAt: r.CreatedAt.Time.UTC(),
	}, nil
}

// McpView 是 MCP Server 与其配置、下发方式。Config 中只有环境变量引用与密钥 ID，没有明文。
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
	// UncoveredDomains 是远程 MCP 需要但尚未放行的域名（新建、修改与详情中计算，界面据此提示确认；S3）。
	UncoveredDomains []string
	CreatedBy        string
	CreatedAt        time.Time
	UpdatedAt        time.Time

	// row 是原始行，供 service 计算出站域名，不暴露给 handler。
	row sqlc.McpServer
}

// newMcpView 解析 config 列；无法解析时返回错误。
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
		CreatedBy: r.CreatedBy.String, CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
		row: r,
	}, nil
}

// PluginView 是 Agent 插件与其下发方式、已发布的版本号、密钥选择。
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

// newPluginView 解析 secret_refs 列；无法解析时返回错误。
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

// PluginVersionView 是插件版本与解析出的审查摘要（不含包内容）。ApprovedAt 为 nil 表示还没有确认发布。
type PluginVersionView struct {
	ID         string
	Version    int32
	Sha256     string
	SizeBytes  int64
	Source     PackageSourceView
	GitCommit  string
	Manifest   capability.Manifest
	ApprovedAt *time.Time
	ApprovedBy string
	CreatedBy  string
	CreatedAt  time.Time
	// UncoveredDomains 是该版本需要但尚未放行的域名（S3）。
	UncoveredDomains []string
}

// newPluginVersionView 解析 source 与 manifest 列；无法解析时返回错误。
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
