package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeArtifactObjects struct{}

func (fakeArtifactObjects) Put(context.Context, objectstore.Scope, string, io.Reader, int64, string) (objectstore.ObjectInfo, error) {
	return objectstore.ObjectInfo{}, nil
}

func (fakeArtifactObjects) Stat(context.Context, objectstore.Scope, string) (objectstore.ObjectInfo, error) {
	return objectstore.ObjectInfo{}, nil
}

func (fakeArtifactObjects) PresignGet(context.Context, objectstore.Scope, string) (*url.URL, error) {
	return &url.URL{}, nil
}

func (fakeArtifactObjects) PresignGetFor(context.Context, objectstore.Scope, string, time.Duration) (*url.URL, error) {
	return &url.URL{}, nil
}

func TestT3PolicyReconcileCacheBitExactParity(t *testing.T) {
	baseImage := "registry.example.com/opengent/runtime@sha256:" + strings.Repeat("1", 64)
	variantImage := "registry.example.com/opengent/runtime-slim@sha256:" + strings.Repeat("2", 64)
	otherImage := "registry.example.com/opengent/runtime-other@sha256:" + strings.Repeat("3", 64)
	customImgRefOK := "registry.example.com/opengent/custom-ok@sha256:" + strings.Repeat("4", 64)
	customImgRefProj := "registry.example.com/opengent/custom-proj@sha256:" + strings.Repeat("5", 64)
	customImgRefVerify := "registry.example.com/opengent/custom-verify@sha256:" + strings.Repeat("6", 64)
	customImgRefFailed := "registry.example.com/opengent/custom-failed@sha256:" + strings.Repeat("7", 64)
	retainedImgUnique := "registry.example.com/opengent/retained-u@sha256:" + strings.Repeat("8", 64)
	retainedImgAmbig := "registry.example.com/opengent/retained-a@sha256:" + strings.Repeat("9", 64)
	legacyImage := "registry.example.com/opengent/legacy@sha256:" + strings.Repeat("a", 64)
	blockedImage := "registry.example.com/opengent/blocked@sha256:" + strings.Repeat("b", 64)

	integrity := "sha512-" + strings.Repeat("A", 86) + "=="
	codexPkg := func(ver string) []byte {
		b, err := json.Marshal(domain.AgentPackages{NPM: "@openai/codex@" + ver, Integrity: integrity})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	claudePkg := func(ver string) []byte {
		b, err := json.Marshal(domain.AgentPackages{NPM: "@anthropic-ai/claude-code@" + ver, Integrity: integrity})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	buildMatrix := func(cliSource string, gatewayMode, managedOnly, blockHighRisk, memberChoice bool) (*t3PolicyBenchDB, *T3PolicyService, []sqlc.AgentInstance) {
		db := newT3PolicyBenchDB()
		db.packageSettings = []byte(fmt.Sprintf(`{"cli_source":%q}`, cliSource))
		db.tenantPolicies["tnt_1"] = []byte(`{}`)
		db.tenantSecPolicies["tnt_1"] = []byte(fmt.Sprintf(
			`{"instance_model_gateway":%v,"allow_member_capabilities":%v,"block_high_risk_stdio_mcp":%v}`,
			gatewayMode, !managedOnly, blockHighRisk,
		))
		db.tenantPkgPolicies["tnt_1"] = []byte(fmt.Sprintf(`{"member_version_choice":%v}`, memberChoice))
		db.platformProvider = []byte(`{"allow_personal_login_drivers":["codex"]}`)

		db.runtimeVersions["rv_pub"] = sqlc.RuntimeVersion{
			ID:                 "rv_pub",
			Version:            "1.5.0",
			ImageRef:           baseImage,
			Status:             domain.RuntimePublished,
			Features:           []string{domain.RuntimeFeatureProviderHotReload, domain.RuntimeFeatureAgentPackages},
			InstalledClis:      []byte(`{"codex":"1.2.0","claude-code":"2.2.0"}`),
			InstalledClisKnown: true,
			AgentConstraints:   []byte(`{"codex":">=1.0.0 <2.0.0","claude-code":">=2.0.0 <3.0.0"}`),
		}
		db.runtimeVersions["rv_legacy"] = sqlc.RuntimeVersion{
			ID:                 "rv_legacy",
			Version:            "1.0.0",
			ImageRef:           legacyImage,
			Status:             domain.RuntimePublished,
			Features:           []string{},
			InstalledClis:      []byte(`{"codex":"1.1.0"}`),
			InstalledClisKnown: true,
		}
		db.runtimeVersions["rv_blocked_hr"] = sqlc.RuntimeVersion{
			ID:       "rv_blocked_hr",
			Version:  "1.4.0",
			ImageRef: blockedImage,
			Status:   domain.RuntimeBlocked,
			Features: []string{domain.RuntimeFeatureProviderHotReload},
		}
		db.runtimeVersions["rv_blocked_plain"] = sqlc.RuntimeVersion{
			ID:       "rv_blocked_plain",
			Version:  "1.3.0",
			ImageRef: blockedImage,
			Status:   domain.RuntimeBlocked,
			Features: []string{},
		}
		db.variantsByRV["rv_pub"] = []sqlc.RuntimeVersionVariant{
			{
				RuntimeVersionID: "rv_pub",
				Platform:         domain.PlatformAMD64,
				ImageRef:         variantImage,
				InstalledClis:    []byte(`{"codex":"1.2.0"}`),
				Features:         []string{domain.RuntimeFeatureProviderHotReload},
			},
			{
				RuntimeVersionID: "rv_pub",
				Platform:         domain.PlatformARM64,
				ImageRef:         variantImage,
				InstalledClis:    []byte(`{"codex":"1.2.0"}`),
				Features:         []string{domain.RuntimeFeatureProviderHotReload},
			},
		}

		db.agents = []sqlc.AgentDefinition{
			{ID: "agt_codex", Key: "codex", Kind: domain.AgentKindBuiltin},
			{ID: "agt_claude", Key: "claude-code", Kind: domain.AgentKindBuiltin},
		}
		db.agentVersions = []sqlc.AgentVersion{
			{ID: "vc_1", AgentID: "agt_codex", Version: "1.1.0", Status: domain.AgentVersionPublished, CompatibleRuntime: ">=1.0.0", Packages: codexPkg("1.1.0")},
			{ID: "vc_2", AgentID: "agt_codex", Version: "1.2.0", Status: domain.AgentVersionPublished, CompatibleRuntime: ">=1.0.0", Packages: codexPkg("1.2.0")},
			{ID: "vc_3", AgentID: "agt_codex", Version: "1.3.0", Status: domain.AgentVersionPublished, CompatibleRuntime: ">=1.0.0", Packages: codexPkg("1.3.0")},
			{ID: "vcl_1", AgentID: "agt_claude", Version: "2.1.0", Status: domain.AgentVersionPublished, CompatibleRuntime: ">=1.0.0", Packages: claudePkg("2.1.0")},
			{ID: "vcl_2", AgentID: "agt_claude", Version: "2.2.0", Status: domain.AgentVersionPublished, CompatibleRuntime: ">=1.0.0", Packages: claudePkg("2.2.0")},
			{ID: "vcl_3", AgentID: "agt_claude", Version: "2.3.0", Status: domain.AgentVersionPublished, CompatibleRuntime: ">=1.0.0", Packages: claudePkg("2.3.0")},
		}
		db.readyArtifacts = []sqlc.AgentArtifact{
			{ID: "art_1", AgentVersionID: "vc_2", Platform: "linux-x64", Status: "ready", Sha256: strings.Repeat("a", 64), SizeBytes: 1024},
			{ID: "art_2", AgentVersionID: "vc_2", Platform: "linux-arm64", Status: "ready", Sha256: strings.Repeat("b", 64), SizeBytes: 1024},
			{ID: "art_3", AgentVersionID: "vc_3", Platform: "linux-x64", Status: "ready", Sha256: strings.Repeat("c", 64), SizeBytes: 1024},
			{ID: "art_4", AgentVersionID: "vcl_2", Platform: "linux-x64", Status: "ready", Sha256: strings.Repeat("d", 64), SizeBytes: 1024},
			{ID: "art_5", AgentVersionID: "vcl_2", Platform: "linux-arm64", Status: "ready", Sha256: strings.Repeat("e", 64), SizeBytes: 1024},
		}

		db.poolTargetIDs = []string{"tgt_pool"}
		db.targetTypeByID["tgt_docker"] = "docker"
		db.targetTypeByID["tgt_pool"] = "sandbox"
		db.targetTypeByID["tgt_k8s"] = "kubernetes"
		db.nodesByID["node_amd64"] = sqlc.ListNodeArchAndClusterByIDsRow{ID: "node_amd64", Arch: "amd64"}
		db.nodesByID["node_arm64"] = sqlc.ListNodeArchAndClusterByIDsRow{ID: "node_arm64", Arch: "arm64"}
		db.targetNodesByTarget["tgt_docker"] = []sqlc.ListTargetNodesArchAndClusterByTargetsRow{{TargetID: "tgt_docker", Arch: "amd64"}}
		db.targetNodesByTarget["tgt_k8s"] = []sqlc.ListTargetNodesArchAndClusterByTargetsRow{
			{TargetID: "tgt_k8s", Arch: "amd64"},
			{TargetID: "tgt_k8s", Arch: "arm64"},
		}

		db.customImagesByID["cimg_ok"] = sqlc.CustomImage{ID: "cimg_ok", TenantID: "tnt_1"}
		db.customImagesByID["cimg_proj"] = sqlc.CustomImage{ID: "cimg_proj", TenantID: "tnt_1", ProjectID: pgtype.Text{String: "prj_1", Valid: true}}
		db.customImagesByID["cimg_verify"] = sqlc.CustomImage{ID: "cimg_verify", TenantID: "tnt_1"}
		db.customImagesByID["cimg_failed"] = sqlc.CustomImage{ID: "cimg_failed", TenantID: "tnt_1"}

		db.ensureBuildsByID["cbld_ok"] = sqlc.CustomImageBuild{
			ID: "cbld_ok", TenantID: "tnt_1", CustomImageID: "cimg_ok", RuntimeVersionID: "rv_pub",
			BaseImageRef: baseImage, Platform: domain.PlatformAMD64, ImageRef: customImgRefOK, Status: domain.BuildSucceeded,
		}
		db.ensureBuildsByID["cbld_proj"] = sqlc.CustomImageBuild{
			ID: "cbld_proj", TenantID: "tnt_1", ProjectID: pgtype.Text{String: "prj_1", Valid: true}, CustomImageID: "cimg_proj", RuntimeVersionID: "rv_pub",
			BaseImageRef: variantImage, Platform: domain.PlatformAMD64, ImageRef: customImgRefProj, Status: domain.BuildSucceeded,
		}
		db.ensureBuildsByID["cbld_verify"] = sqlc.CustomImageBuild{
			ID: "cbld_verify", TenantID: "tnt_1", CustomImageID: "cimg_verify", RuntimeVersionID: "rv_pub",
			BaseImageRef: baseImage, Platform: domain.PlatformAMD64, ImageRef: customImgRefVerify, Status: domain.BuildVerifying,
		}
		db.verifyingBuildOwner["cbld_verify"] = "ins_verify_owner"
		db.ensureBuildsByID["cbld_failed"] = sqlc.CustomImageBuild{
			ID: "cbld_failed", TenantID: "tnt_1", CustomImageID: "cimg_failed", RuntimeVersionID: "rv_pub",
			BaseImageRef: baseImage, Platform: domain.PlatformAMD64, ImageRef: customImgRefFailed, Status: domain.BuildFailed,
		}

		db.retainedBases["prj_1\x00rv_pub\x00"+retainedImgUnique] = []sqlc.ListRetainedSandboxBasesRow{
			{BaseImageRef: variantImage, Platform: domain.PlatformAMD64},
		}
		db.retainedBases["prj_1\x00rv_pub\x00"+retainedImgAmbig] = []sqlc.ListRetainedSandboxBasesRow{
			{BaseImageRef: variantImage, Platform: domain.PlatformAMD64},
			{BaseImageRef: baseImage, Platform: domain.PlatformAMD64},
		}

		db.gwProvidersByTenant["tnt_1"] = []sqlc.ListModelRouteProvidersRow{
			{
				ID: "mgp_1", Name: "GW1", ProviderKind: domain.GatewayKindExternal, Status: domain.GatewayStatusActive,
				ResponsesBaseUrl: "https://api.openai.com/v1", AnthropicBaseUrl: "https://api.anthropic.com",
			},
		}
		db.gwCatalogByTenant["tnt_1"] = []sqlc.ListModelRouteCatalogEntriesRow{
			{ID: "cat_1", ProviderID: "mgp_1", BackendModel: "gpt-5", Protocols: []string{"responses"}},
			{ID: "cat_2", ProviderID: "mgp_1", BackendModel: "claude-sonnet-4", Protocols: []string{"anthropic"}},
		}
		en := true
		memOAI, _ := json.Marshal([]domain.RouteMember{{ProviderID: "mgp_1", BackendModel: "gpt-5", Protocol: "responses", Enabled: &en}})
		memAnth, _ := json.Marshal([]domain.RouteMember{{ProviderID: "mgp_1", BackendModel: "claude-sonnet-4", Protocol: "anthropic", Enabled: &en}})
		db.gwRoutesByTenant["tnt_1"] = []sqlc.ListInstanceModelRoutesRow{
			{RouteGroupID: "rg_oai", Name: "GPT-5", ModelSlug: "gpt-5", MembersSnapshot: memOAI},
			{RouteGroupID: "rg_anth", Name: "Claude", ModelSlug: "claude-sonnet-4", AllowedProjectIds: []string{"prj_1"}, MembersSnapshot: memAnth},
		}
		db.legacyProviders["tnt_1"] = []sqlc.ListModelProvidersWithKeysRow{
			{ID: "prov_oai", Type: "openai", CredentialMode: domain.CredentialSubstitute, Models: []byte(`[{"slug":"gpt-5"}]`)},
			{ID: "prov_anth", Type: "anthropic", CredentialMode: domain.CredentialSubstitute, AllowedProjectIds: []string{"prj_1"}, Models: []byte(`[{"slug":"claude-sonnet-4"}]`)},
		}

		db.mcpsByTenant["tnt_1"] = []sqlc.McpServer{
			{
				ID: "mcp_std", TenantID: "tnt_1", Scope: "tenant", Name: "docs", Kind: "stdio", Status: domain.CapabilityActive,
				Config: []byte(`{"stdio":{"command":"npx","args":["docs-mcp"],"env":[{"name":"LOG","value":"info"},{"name":"TOK","secret_id":"sec_1"}]}}`),
			},
			{
				ID: "mcp_std_proj_win", TenantID: "tnt_1", Scope: "project", ProjectID: "prj_2", Name: "docs", Kind: "stdio", Status: domain.CapabilityActive,
				Config: []byte(`{"stdio":{"command":"project-docs","args":["--v2"]}}`),
			},
			{
				ID: "mcp_gw", TenantID: "tnt_1", Scope: "tenant", Name: "gw-search", Kind: "remote", Status: domain.CapabilityActive,
				Config: []byte(`{"remote":{"transport":"http","url":"https://gw.example.com","delivery_mode":"gateway"}}`),
			},
			{
				ID: "mcp_scoped", TenantID: "tnt_1", Scope: "tenant", Name: "codex-only", Kind: "remote", Status: domain.CapabilityActive,
				ApplicableAgents: []string{"codex"},
				Config:           []byte(`{"remote":{"transport":"http","url":"https://direct.example.com","headers":[{"name":"X-Team","value":"core"}]},"disabled_tools":["drop_db"]}`),
			},
			{
				ID: "mcp_highrisk", TenantID: "tnt_1", Scope: "tenant", Name: "risky-shell", Kind: "stdio", Status: domain.CapabilityActive,
				ScanStatus: "high",
				Config:     []byte(`{"stdio":{"command":"sh","args":["-c","echo hi"]}}`),
			},
			{
				ID: "mcp_badname", TenantID: "tnt_1", Scope: "tenant", Name: "t3-code", Kind: "stdio", Status: domain.CapabilityActive,
				Config: []byte(`{"stdio":{"command":"echo"}}`),
			},
			{
				ID: "mcp_opt", TenantID: "tnt_1", Scope: "tenant", Name: "optional-tool", Kind: "stdio", Status: domain.CapabilityActive,
				Config: []byte(`{"stdio":{"command":"opt-bin"}}`),
			},
			{
				ID: "mcp_opt_unsafe", TenantID: "tnt_1", Scope: "tenant", Name: "unsafe-opt", Kind: "stdio", Status: domain.CapabilityActive,
				Config: []byte(`{"stdio":{"command":"unsafe-bin","env":[{"name":"OPENAI_API_KEY","value":"sk-1234567890abcdefghijklmnop"}]}}`),
			},
			{
				ID: "mcp_inactive_badjson", TenantID: "tnt_1", Scope: "tenant", Name: "broken-inactive", Kind: "stdio", Status: domain.CapabilityDisabled,
				Config: []byte(`{not-json`),
			},
		}
		db.mcpAssignsByTenant["tnt_1"] = []sqlc.CapabilityAssignment{
			{TenantID: "tnt_1", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_std", Mode: domain.ModeDefault},
			{TenantID: "tnt_1", ProjectID: "prj_2", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_std_proj_win", Mode: domain.ModeDefault},
			{TenantID: "tnt_1", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_gw", Mode: domain.ModeDefault},
			{TenantID: "tnt_1", ProjectID: "prj_3", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_gw", Mode: domain.ModeDisabled},
			{TenantID: "tnt_1", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_scoped", Mode: domain.ModeDefault},
			{TenantID: "tnt_1", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_highrisk", Mode: domain.ModeDefault},
			{TenantID: "tnt_1", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_badname", Mode: domain.ModeDefault},
			{TenantID: "tnt_1", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_opt", Mode: domain.ModeOptional},
			{TenantID: "tnt_1", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_opt_unsafe", Mode: domain.ModeOptional},
		}

		db.ephemeralLeases["ins_eval_oai"] = sqlc.EphemeralInstanceLease{
			ID: "el_1", TenantID: "tnt_1", InstanceID: "ins_eval_oai", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "tr_oai",
		}
		db.ephemeralLeases["ins_eval_anth"] = sqlc.EphemeralInstanceLease{
			ID: "el_2", TenantID: "tnt_1", InstanceID: "ins_eval_anth", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "tr_anth",
		}
		db.evalTrials["tr_oai"] = sqlc.EvalTrial{ID: "tr_oai", TenantID: "tnt_1", RouteGroupID: "rg_oai", RequestedModel: "gpt-5"}
		db.evalTrials["tr_anth"] = sqlc.EvalTrial{ID: "tr_anth", TenantID: "tnt_1", RouteGroupID: "rg_anth", RequestedModel: "claude-sonnet-4"}

		mk := func(id, proj, rvID, img string) sqlc.AgentInstance {
			return sqlc.AgentInstance{
				ID:                         id,
				TenantID:                   "tnt_1",
				ProjectID:                  proj,
				State:                      string(domain.StateRunning),
				DataClass:                  domain.DataClassDurable,
				RuntimeVersionID:           rvID,
				Image:                      img,
				TargetID:                   pgtype.Text{String: "tgt_docker", Valid: true},
				NodeID:                     pgtype.Text{String: "node_amd64", Valid: true},
				PolicyGeneration:           2,
				T3MigrationConfigSeq:       4,
				T3MigrationObservedRunOpID: "op_" + id,
				CapabilitySyncRevision:     3,
			}
		}

		instances := []sqlc.AgentInstance{
			mk("ins_std_1", "prj_1", "rv_pub", baseImage),
			func() sqlc.AgentInstance {
				i := mk("ins_std_2_same_cohort", "prj_1", "rv_pub", baseImage)
				i.PolicyGeneration = 17
				i.T3MigrationConfigSeq = 42
				i.CapabilitySyncRevision = 99
				return i
			}(),
			mk("ins_prj2", "prj_2", "rv_pub", baseImage),
			mk("ins_prj3", "prj_3", "rv_pub", baseImage),
			func() sqlc.AgentInstance {
				i := mk("ins_gen0", "prj_1", "rv_pub", baseImage)
				i.PolicyGeneration = 0
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_revocation_pending", "prj_1", "rv_pub", baseImage)
				i.CapabilityRevocationPending = true
				i.CapabilityDesiredRevision = 0
				i.PolicyReceiptSeq = 0
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_revocation_not_legacy", "prj_1", "rv_pub", baseImage)
				i.CapabilityRevocationPending = true
				i.CapabilityDesiredRevision = 2
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_gen_no_seq", "prj_1", "rv_pub", baseImage)
				i.T3MigrationConfigSeq = 0
				return i
			}(),
			mk("ins_legacy_rv", "prj_1", "rv_legacy", legacyImage),
			mk("ins_blocked_hr", "prj_1", "rv_blocked_hr", blockedImage),
			mk("ins_blocked_plain", "prj_1", "rv_blocked_plain", blockedImage),
			mk("ins_missing_rv", "prj_1", "rv_unknown", baseImage),
			func() sqlc.AgentInstance {
				i := mk("ins_no_target_no_node", "prj_1", "rv_pub", baseImage)
				i.TargetID = pgtype.Text{}
				i.NodeID = pgtype.Text{}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_pool", "prj_1", "rv_pub", baseImage)
				i.TargetID = pgtype.Text{String: "tgt_pool", Valid: true}
				i.NodeID = pgtype.Text{}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_arm64", "prj_1", "rv_pub", baseImage)
				i.NodeID = pgtype.Text{String: "node_arm64", Valid: true}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_k8s_multiarch", "prj_1", "rv_pub", baseImage)
				i.TargetID = pgtype.Text{String: "tgt_k8s", Valid: true}
				i.NodeID = pgtype.Text{}
				return i
			}(),
			mk("ins_variant", "prj_1", "rv_pub", variantImage),
			mk("ins_unknown_img", "prj_1", "rv_pub", otherImage),
			func() sqlc.AgentInstance {
				i := mk("ins_cimg_ok_1", "prj_1", "rv_pub", customImgRefOK)
				i.CustomImageID = pgtype.Text{String: "cimg_ok", Valid: true}
				i.CustomImageBuildID = pgtype.Text{String: "cbld_ok", Valid: true}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_cimg_ok_2", "prj_2", "rv_pub", customImgRefOK)
				i.CustomImageID = pgtype.Text{String: "cimg_ok", Valid: true}
				i.CustomImageBuildID = pgtype.Text{String: "cbld_ok", Valid: true}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_cimg_proj_match", "prj_1", "rv_pub", customImgRefProj)
				i.CustomImageID = pgtype.Text{String: "cimg_proj", Valid: true}
				i.CustomImageBuildID = pgtype.Text{String: "cbld_proj", Valid: true}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_cimg_proj_mismatch", "prj_2", "rv_pub", customImgRefProj)
				i.CustomImageID = pgtype.Text{String: "cimg_proj", Valid: true}
				i.CustomImageBuildID = pgtype.Text{String: "cbld_proj", Valid: true}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_cimg_failed_1", "prj_1", "rv_pub", customImgRefFailed)
				i.CustomImageID = pgtype.Text{String: "cimg_failed", Valid: true}
				i.CustomImageBuildID = pgtype.Text{String: "cbld_failed", Valid: true}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_cimg_failed_2", "prj_1", "rv_pub", customImgRefFailed)
				i.CustomImageID = pgtype.Text{String: "cimg_failed", Valid: true}
				i.CustomImageBuildID = pgtype.Text{String: "cbld_failed", Valid: true}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_verify_durable_before", "prj_1", "rv_pub", customImgRefVerify)
				i.CustomImageID = pgtype.Text{String: "cimg_verify", Valid: true}
				i.CustomImageBuildID = pgtype.Text{String: "cbld_verify", Valid: true}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_verify_owner", "prj_1", "rv_pub", customImgRefVerify)
				i.DataClass = domain.DataClassEphemeral
				i.CustomImageID = pgtype.Text{String: "cimg_verify", Valid: true}
				i.CustomImageBuildID = pgtype.Text{String: "cbld_verify", Valid: true}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_verify_durable_after", "prj_1", "rv_pub", customImgRefVerify)
				i.CustomImageID = pgtype.Text{String: "cimg_verify", Valid: true}
				i.CustomImageBuildID = pgtype.Text{String: "cbld_verify", Valid: true}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_verify_other_ephem", "prj_1", "rv_pub", customImgRefVerify)
				i.DataClass = domain.DataClassEphemeral
				i.CustomImageID = pgtype.Text{String: "cimg_verify", Valid: true}
				i.CustomImageBuildID = pgtype.Text{String: "cbld_verify", Valid: true}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_retained_unique", "prj_1", "rv_legacy", baseImage)
				i.SandboxRuntimeVersionID = pgtype.Text{String: "rv_pub", Valid: true}
				i.SandboxImage = pgtype.Text{String: retainedImgUnique, Valid: true}
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_retained_ambig", "prj_1", "rv_legacy", baseImage)
				i.SandboxRuntimeVersionID = pgtype.Text{String: "rv_pub", Valid: true}
				i.SandboxImage = pgtype.Text{String: retainedImgAmbig, Valid: true}
				return i
			}(),
			mk("ins_ov_disable_std", "prj_1", "rv_pub", baseImage),
			mk("ins_ov_enable_opt", "prj_1", "rv_pub", baseImage),
			mk("ins_ov_noop", "prj_1", "rv_pub", baseImage),
			func() sqlc.AgentInstance {
				i := mk("ins_eval_oai", "prj_1", "rv_pub", baseImage)
				i.DataClass = domain.DataClassEphemeral
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_eval_anth", "prj_1", "rv_pub", baseImage)
				i.DataClass = domain.DataClassEphemeral
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_ephem_plain", "prj_1", "rv_pub", baseImage)
				i.DataClass = domain.DataClassEphemeral
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_agent_ver_1", "prj_1", "rv_pub", baseImage)
				i.AgentVersions = []byte(`{"codex":"1.3.0"}`)
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_agent_ver_2", "prj_1", "rv_pub", baseImage)
				i.ResolvedAgentVersions = []byte(`{"codex":"1.1.0"}`)
				return i
			}(),
			func() sqlc.AgentInstance {
				i := mk("ins_pkg_unsupported_target", "prj_1", "rv_pub", baseImage)
				i.AgentVersions = []byte(`{"codex":"1.3.0"}`)
				return i
			}(),
		}

		db.mcpOverridesByInst["ins_ov_disable_std"] = []sqlc.InstanceCapability{
			{TenantID: "tnt_1", InstanceID: "ins_ov_disable_std", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_std", Enabled: false},
		}
		db.mcpOverridesByInst["ins_ov_enable_opt"] = []sqlc.InstanceCapability{
			{TenantID: "tnt_1", InstanceID: "ins_ov_enable_opt", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_opt", Enabled: true},
		}
		db.mcpOverridesByInst["ins_ov_noop"] = []sqlc.InstanceCapability{
			{TenantID: "tnt_1", InstanceID: "ins_ov_noop", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_std", Enabled: true},
			{TenantID: "tnt_1", InstanceID: "ins_ov_noop", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_inactive_badjson", Enabled: true},
		}

		db.instancesByTenant["tnt_1"] = instances
		svc := NewT3PolicyService(&t3PolicyBenchStore{db: db}, audit.NewRecorder(clock.Real{}))
		svc.SetPolicyRuntime(nil, true)
		svc.SetAgentPackageDelivery(NewAgentPackageDelivery(&t3PolicyBenchStore{db: db}, fakeArtifactObjects{}, func(_ context.Context, inst sqlc.AgentInstance) string {
			if inst.ID == "ins_pkg_unsupported_target" {
				return "unsupported-driver"
			}
			return "docker"
		}, slog.New(slog.DiscardHandler)))
		return db, svc, instances
	}

	eff := domain.ResolveEffectiveT3Policy(domain.DefaultPlatformT3Policy(), domain.DefaultTenantT3Policy())
	policyJSON, err := json.Marshal(eff)
	if err != nil {
		t.Fatal(err)
	}

	for _, cliSource := range []string{domain.AgentCLISourceImage, domain.AgentCLISourceManaged, domain.AgentCLISourcePackage} {
		for _, gatewayMode := range []bool{true, false} {
			for _, managedOnly := range []bool{false, true} {
				for _, blockHighRisk := range []bool{true, false} {
					for _, memberChoice := range []bool{false, true} {
						name := fmt.Sprintf("cli=%s/gw=%v/mo=%v/hr=%v/mc=%v", cliSource, gatewayMode, managedOnly, blockHighRisk, memberChoice)
						t.Run(name, func(t *testing.T) {
							db, svc, instances := buildMatrix(cliSource, gatewayMode, managedOnly, blockHighRisk, memberChoice)
							q := sqlc.New(db)
							ctx := context.Background()

							platCache := &t3PolicyPlatformCache{}
							tenantCache, err := newT3PolicyTenantCache(ctx, q, "tnt_1", instances, platCache)
							if err != nil {
								t.Fatalf("newT3PolicyTenantCache: %v", err)
							}

							distinctDigests := map[string]struct{}{}
							for _, inst := range instances {
								want, wantErr := svc.projectInstancePolicy(ctx, q, inst, eff, nil)
								got, gotErr := svc.projectInstancePolicyCached(ctx, q, inst, eff, policyJSON, tenantCache)
								if wantErr != nil || gotErr != nil {
									t.Fatalf("inst %s unexpected error: wantErr=%v gotErr=%v", inst.ID, wantErr, gotErr)
								}
								if string(want.ManagedPolicy) != string(got.ManagedPolicy) {
									t.Fatalf("inst %s ManagedPolicy mismatch:\nwant: %s\ngot:  %s", inst.ID, string(want.ManagedPolicy), string(got.ManagedPolicy))
								}
								if want.ManagedPolicyDigest() != got.ManagedPolicyDigest() {
									t.Fatalf("inst %s digest mismatch: want=%s got=%s", inst.ID, want.ManagedPolicyDigest(), got.ManagedPolicyDigest())
								}
								distinctDigests[got.ManagedPolicyDigest()] = struct{}{}
							}
							if len(distinctDigests) < 4 {
								t.Fatalf("expected diverse managed policy cohorts, got only %d distinct digests", len(distinctDigests))
							}
						})
					}
				}
			}
		}
	}

	t.Run("error_cases_never_falsely_hit_cohort", func(t *testing.T) {
		db, svc, instances := buildMatrix(domain.AgentCLISourceManaged, true, false, true, true)
		badUnsafe := instances[0]
		badUnsafe.ID = "ins_unsafe_mcp_override"
		db.mcpOverridesByInst[badUnsafe.ID] = []sqlc.InstanceCapability{
			{TenantID: "tnt_1", InstanceID: badUnsafe.ID, CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_opt_unsafe", Enabled: true},
		}
		badRunOp := instances[0]
		badRunOp.ID = "ins_untrimmed_runop"
		badRunOp.T3MigrationObservedRunOpID = " op_bad "

		badCapRev := instances[0]
		badCapRev.ID = "ins_neg_caprev"
		badCapRev.CapabilitySyncRevision = -1

		all := append([]sqlc.AgentInstance{instances[0], badUnsafe, badRunOp, badCapRev}, instances[1])
		db.instancesByTenant["tnt_1"] = all
		q := sqlc.New(db)
		ctx := context.Background()
		tenantCache, err := newT3PolicyTenantCache(ctx, q, "tnt_1", all, &t3PolicyPlatformCache{})
		if err != nil {
			t.Fatal(err)
		}

		if _, err := svc.projectInstancePolicyCached(ctx, q, instances[0], eff, policyJSON, tenantCache); err != nil {
			t.Fatalf("baseline instance failed: %v", err)
		}
		for _, bad := range []sqlc.AgentInstance{badUnsafe, badRunOp, badCapRev} {
			_, wantErr := svc.projectInstancePolicy(ctx, q, bad, eff, nil)
			_, gotErr := svc.projectInstancePolicyCached(ctx, q, bad, eff, policyJSON, tenantCache)
			if wantErr == nil || gotErr == nil {
				t.Fatalf("inst %s expected error: wantErr=%v gotErr=%v", bad.ID, wantErr, gotErr)
			}
			if wantErr.Error() != gotErr.Error() {
				t.Fatalf("inst %s error mismatch: want=%q got=%q", bad.ID, wantErr.Error(), gotErr.Error())
			}
		}
	})

	t.Run("cohort_cache_resets_on_policy_or_gateway_change", func(t *testing.T) {
		db, svc, instances := buildMatrix(domain.AgentCLISourceManaged, true, false, true, true)
		q := sqlc.New(db)
		ctx := context.Background()
		tenantCache, err := newT3PolicyTenantCache(ctx, q, "tnt_1", instances[:2], &t3PolicyPlatformCache{})
		if err != nil {
			t.Fatal(err)
		}
		ex1, err := svc.projectInstancePolicyCached(ctx, q, instances[0], eff, policyJSON, tenantCache)
		if err != nil {
			t.Fatal(err)
		}
		plat2 := domain.DefaultPlatformT3Policy()
		plat2.Organization = "Different Org"
		eff2 := domain.ResolveEffectiveT3Policy(plat2, domain.DefaultTenantT3Policy())
		policyJSON2, err := json.Marshal(eff2)
		if err != nil {
			t.Fatal(err)
		}
		ex2, err := svc.projectInstancePolicyCached(ctx, q, instances[1], eff2, policyJSON2, tenantCache)
		if err != nil {
			t.Fatal(err)
		}
		if ex1.ManagedPolicyDigest() == ex2.ManagedPolicyDigest() {
			t.Fatal("reused tenantCache returned stale digest after policyJSON change")
		}
		want2, err := svc.projectInstancePolicy(ctx, q, instances[1], eff2, nil)
		if err != nil || string(want2.ManagedPolicy) != string(ex2.ManagedPolicy) {
			t.Fatalf("mismatch after policyJSON change: err=%v", err)
		}

		svc.SetPolicyRuntime(nil, false)
		ex3, err := svc.projectInstancePolicyCached(ctx, q, instances[1], eff2, policyJSON2, tenantCache)
		if err != nil {
			t.Fatal(err)
		}
		want3, err := svc.projectInstancePolicy(ctx, q, instances[1], eff2, nil)
		if err != nil || string(want3.ManagedPolicy) != string(ex3.ManagedPolicy) {
			t.Fatalf("mismatch after gatewayEnabled toggle: err=%v", err)
		}
	})
}

func TestT3PolicyCustomImageBuildDedupAndVerifyingIsolation(t *testing.T) {
	baseImage := "registry.example.com/opengent/runtime@sha256:" + strings.Repeat("1", 64)
	variantImage := "registry.example.com/opengent/runtime-slim@sha256:" + strings.Repeat("2", 64)

	db, svc, prevEff, nextEff := buildT3PolicyBenchFixture(t, t3PolicyBenchOpts{
		numInstances:     200,
		numProjects:      5,
		numMCPs:          10,
		versionsPerAgent: 5,
		customBuilds:     4,
	})
	q := sqlc.New(db)
	ctx := context.Background()

	failedRef := "registry.example.com/opengent/custom-failed@sha256:" + strings.Repeat("f", 64)
	db.customImagesByID["cimg_failed"] = sqlc.CustomImage{ID: "cimg_failed", TenantID: "tnt_1"}
	db.ensureBuildsByID["cbld_failed"] = sqlc.CustomImageBuild{
		ID: "cbld_failed", TenantID: "tnt_1", CustomImageID: "cimg_failed", RuntimeVersionID: "rv_1",
		BaseImageRef: baseImage, Platform: domain.PlatformAMD64, ImageRef: failedRef, Status: domain.BuildFailed,
	}
	for i := 0; i < 50; i++ {
		db.instancesByTenant["tnt_1"] = append(db.instancesByTenant["tnt_1"], sqlc.AgentInstance{
			ID:                         fmt.Sprintf("ins_fail_%02d", i),
			TenantID:                   "tnt_1",
			ProjectID:                  "prj_1",
			State:                      string(domain.StateRunning),
			DataClass:                  domain.DataClassDurable,
			RuntimeVersionID:           "rv_1",
			Image:                      failedRef,
			TargetID:                   pgtype.Text{String: "tgt_1", Valid: true},
			NodeID:                     pgtype.Text{String: "node_1", Valid: true},
			CustomImageID:              pgtype.Text{String: "cimg_failed", Valid: true},
			CustomImageBuildID:         pgtype.Text{String: "cbld_failed", Valid: true},
			PolicyGeneration:           2,
			T3MigrationConfigSeq:       1,
			T3MigrationObservedRunOpID: fmt.Sprintf("op_fail_%02d", i),
		})
	}

	db.ensureBuildQueries.Store(0)
	if err := svc.reconcileTenantPolicyDigestsWithCache(ctx, q, nil, "tnt_1", prevEff, nextEff, nil); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	if got := db.ensureBuildQueries.Load(); got != 5 {
		t.Fatalf("GetEnsureImageBuild queries = %d, want 5 (4 usable + 1 failed)", got)
	}

	verifyRef := "registry.example.com/opengent/custom-verifying@sha256:" + strings.Repeat("e", 64)
	db.variantsByRV["rv_1"] = []sqlc.RuntimeVersionVariant{
		{
			RuntimeVersionID: "rv_1", Platform: domain.PlatformAMD64, ImageRef: variantImage,
			InstalledClis: []byte(`{"codex":"1.10.0"}`), Features: []string{domain.RuntimeFeatureProviderHotReload},
		},
	}
	db.customImagesByID["cimg_ver"] = sqlc.CustomImage{ID: "cimg_ver", TenantID: "tnt_1"}
	db.ensureBuildsByID["cbld_ver"] = sqlc.CustomImageBuild{
		ID: "cbld_ver", TenantID: "tnt_1", CustomImageID: "cimg_ver", RuntimeVersionID: "rv_1",
		BaseImageRef: variantImage, Platform: domain.PlatformAMD64, ImageRef: verifyRef, Status: domain.BuildVerifying,
	}
	db.verifyingBuildOwner["cbld_ver"] = "ins_ver_owner"

	mkVer := func(id, dataClass string) sqlc.AgentInstance {
		return sqlc.AgentInstance{
			ID:                         id,
			TenantID:                   "tnt_1",
			ProjectID:                  "prj_1",
			State:                      string(domain.StateRunning),
			DataClass:                  dataClass,
			RuntimeVersionID:           "rv_1",
			Image:                      verifyRef,
			TargetID:                   pgtype.Text{String: "tgt_1", Valid: true},
			NodeID:                     pgtype.Text{String: "node_1", Valid: true},
			CustomImageID:              pgtype.Text{String: "cimg_ver", Valid: true},
			CustomImageBuildID:         pgtype.Text{String: "cbld_ver", Valid: true},
			PolicyGeneration:           2,
			T3MigrationConfigSeq:       1,
			T3MigrationObservedRunOpID: "op_" + id,
		}
	}

	eff := nextEff
	policyJSON, _ := json.Marshal(eff)
	orders := [][]sqlc.AgentInstance{
		{mkVer("ins_ver_durable_1", domain.DataClassDurable), mkVer("ins_ver_owner", domain.DataClassEphemeral), mkVer("ins_ver_durable_2", domain.DataClassDurable), mkVer("ins_ver_other_ephem", domain.DataClassEphemeral)},
		{mkVer("ins_ver_owner", domain.DataClassEphemeral), mkVer("ins_ver_durable_1", domain.DataClassDurable), mkVer("ins_ver_other_ephem", domain.DataClassEphemeral), mkVer("ins_ver_durable_2", domain.DataClassDurable)},
	}
	for ordIdx, order := range orders {
		db.instancesByTenant["tnt_1"] = order
		tenantCache, err := newT3PolicyTenantCache(ctx, q, "tnt_1", order, &t3PolicyPlatformCache{})
		if err != nil {
			t.Fatal(err)
		}
		digests := map[string]string{}
		for _, inst := range order {
			want, err := svc.projectInstancePolicy(ctx, q, inst, eff, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := svc.projectInstancePolicyCached(ctx, q, inst, eff, policyJSON, tenantCache)
			if err != nil {
				t.Fatal(err)
			}
			if string(want.ManagedPolicy) != string(got.ManagedPolicy) {
				t.Fatalf("order %d inst %s policy mismatch:\nwant: %s\ngot:  %s", ordIdx, inst.ID, want.ManagedPolicy, got.ManagedPolicy)
			}
			digests[inst.ID] = got.ManagedPolicyDigest()
		}
		if digests["ins_ver_owner"] == digests["ins_ver_durable_1"] {
			t.Fatalf("order %d: verifying build leaked to durable instance", ordIdx)
		}
		if digests["ins_ver_owner"] == digests["ins_ver_other_ephem"] {
			t.Fatalf("order %d: verifying build leaked to non-owner ephemeral instance", ordIdx)
		}
		if digests["ins_ver_durable_1"] != digests["ins_ver_durable_2"] {
			t.Fatalf("order %d: durable instances disagreed", ordIdx)
		}
	}
}

func TestT3PolicyReconcileContextCancellation(t *testing.T) {
	t.Run("pre_cancelled_reconcile", func(t *testing.T) {
		db, svc, prevEff, nextEff := buildT3PolicyBenchFixture(t, t3PolicyBenchOpts{numInstances: 100})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := svc.reconcileTenantPolicyDigestsWithCache(ctx, sqlc.New(db), nil, "tnt_1", prevEff, nextEff, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if db.advanceGenCalls.Load() != 0 || db.batchMarkCalls.Load() != 0 || db.batchClearCalls.Load() != 0 {
			t.Fatalf("cancelled reconcile performed DB writes: advance=%d mark=%d clear=%d",
				db.advanceGenCalls.Load(), db.batchMarkCalls.Load(), db.batchClearCalls.Load())
		}
	})

	t.Run("mid_loop_cancelled_reconcile", func(t *testing.T) {
		db, svc, prevEff, nextEff := buildT3PolicyBenchFixture(t, t3PolicyBenchOpts{numInstances: 50})
		db.packageSettings = []byte(`{"cli_source":"package"}`)
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		svc.SetAgentPackageDelivery(NewAgentPackageDelivery(&t3PolicyBenchStore{db: db}, fakeArtifactObjects{}, func(_ context.Context, _ sqlc.AgentInstance) string {
			calls++
			if calls == 3 {
				cancel()
			}
			return "docker"
		}, slog.New(slog.DiscardHandler)))

		err := svc.reconcileTenantPolicyDigestsWithCache(ctx, sqlc.New(db), nil, "tnt_1", prevEff, nextEff, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled mid-loop, got %v", err)
		}
		if calls > 4 {
			t.Fatalf("loop failed to abort promptly after cancel: targetType calls=%d", calls)
		}
		if db.batchMarkCalls.Load() != 0 || db.batchClearCalls.Load() != 0 {
			t.Fatalf("mid-loop cancel wrote partial batch updates: mark=%d clear=%d",
				db.batchMarkCalls.Load(), db.batchClearCalls.Load())
		}
	})

	t.Run("cancelled_update_platform_policy", func(t *testing.T) {
		db, svc, _, _ := buildT3PolicyBenchFixture(t, t3PolicyBenchOpts{numTenants: 10, numInstances: 20})
		ctx, cancel := context.WithCancel(t3HumanCtx("usr_super", true, "", ""))
		cancel()
		org := "Cancelled Org"
		_, err := svc.UpdatePlatformPolicy(ctx, UpdatePlatformT3PolicyInput{Organization: &org})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if db.advanceGenCalls.Load() != 0 || db.batchMarkCalls.Load() != 0 {
			t.Fatalf("cancelled UpdatePlatformPolicy ran tenant reconciliation: advance=%d mark=%d",
				db.advanceGenCalls.Load(), db.batchMarkCalls.Load())
		}
	})

	t.Run("mid_tenant_loop_cancelled_update_platform_policy", func(t *testing.T) {
		db, svc, _, _ := buildT3PolicyBenchFixture(t, t3PolicyBenchOpts{numTenants: 10, numInstances: 10})
		db.packageSettings = []byte(`{"cli_source":"package"}`)
		ctx, cancel := context.WithCancel(t3HumanCtx("usr_super", true, "", ""))
		seenTenants := map[string]bool{}
		svc.SetAgentPackageDelivery(NewAgentPackageDelivery(&t3PolicyBenchStore{db: db}, fakeArtifactObjects{}, func(_ context.Context, inst sqlc.AgentInstance) string {
			seenTenants[inst.TenantID] = true
			if len(seenTenants) >= 2 {
				cancel()
			}
			return "docker"
		}, slog.New(slog.DiscardHandler)))
		org := "Mid Cancel Org"
		_, err := svc.UpdatePlatformPolicy(ctx, UpdatePlatformT3PolicyInput{Organization: &org})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled mid-tenant-loop, got %v", err)
		}
		if got := db.advanceGenCalls.Load(); got > 2 {
			t.Fatalf("UpdatePlatformPolicy did not stop tenant loop after cancel: advanceGenCalls=%d", got)
		}
	})
}

func TestT3PolicyMultiTenantCacheIsolationAndAudit(t *testing.T) {
	db, svc, _, _ := buildT3PolicyBenchFixture(t, t3PolicyBenchOpts{
		numTenants:       2,
		numInstances:     10,
		numProjects:      2,
		numMCPs:          4,
		versionsPerAgent: 5,
	})
	db.mcpsByTenant["tnt_1"] = []sqlc.McpServer{
		{ID: "mcp_t1", TenantID: "tnt_1", Scope: "tenant", Name: "tenant1-only-mcp", Kind: "stdio", Status: domain.CapabilityActive, Config: []byte(`{"stdio":{"command":"t1-bin"}}`)},
	}
	db.mcpAssignsByTenant["tnt_1"] = []sqlc.CapabilityAssignment{
		{TenantID: "tnt_1", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_t1", Mode: domain.ModeDefault},
	}
	db.mcpsByTenant["tnt_2"] = []sqlc.McpServer{
		{ID: "mcp_t2", TenantID: "tnt_2", Scope: "tenant", Name: "tenant2-only-mcp", Kind: "stdio", Status: domain.CapabilityActive, Config: []byte(`{"stdio":{"command":"t2-bin"}}`)},
	}
	db.mcpAssignsByTenant["tnt_2"] = []sqlc.CapabilityAssignment{
		{TenantID: "tnt_2", CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_t2", Mode: domain.ModeDefault},
	}
	db.tenantSecPolicies["tnt_1"] = []byte(`{"instance_model_gateway":true,"allow_member_capabilities":false}`)
	db.tenantSecPolicies["tnt_2"] = []byte(`{"instance_model_gateway":true,"allow_member_capabilities":true}`)

	q := sqlc.New(db)
	ctx := context.Background()
	plat := domain.DefaultPlatformT3Policy()
	plat.Organization = "Shared Platform"
	eff := domain.ResolveEffectiveT3Policy(plat, domain.DefaultTenantT3Policy())
	policyJSON, err := json.Marshal(eff)
	if err != nil {
		t.Fatal(err)
	}

	sharedPlat := &t3PolicyPlatformCache{}
	for _, tid := range []string{"tnt_1", "tnt_2"} {
		rows := db.instancesByTenant[tid]
		tc, err := newT3PolicyTenantCache(ctx, q, tid, rows, sharedPlat)
		if err != nil {
			t.Fatalf("newT3PolicyTenantCache(%s): %v", tid, err)
		}
		for _, inst := range rows {
			want, err := svc.projectInstancePolicy(ctx, q, inst, eff, nil)
			if err != nil {
				t.Fatalf("uncached %s/%s: %v", tid, inst.ID, err)
			}
			got, err := svc.projectInstancePolicyCached(ctx, q, inst, eff, policyJSON, tc)
			if err != nil {
				t.Fatalf("cached %s/%s: %v", tid, inst.ID, err)
			}
			if string(want.ManagedPolicy) != string(got.ManagedPolicy) {
				t.Fatalf("tenant %s inst %s policy mismatch", tid, inst.ID)
			}
			if tid == "tnt_1" && strings.Contains(string(got.ManagedPolicy), "tenant2-only-mcp") {
				t.Fatal("tenant 2 MCP leaked into tenant 1 policy")
			}
			if tid == "tnt_2" && strings.Contains(string(got.ManagedPolicy), "tenant1-only-mcp") {
				t.Fatal("tenant 1 MCP leaked into tenant 2 policy")
			}
		}
	}
}
