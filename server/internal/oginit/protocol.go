package oginit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

const (
	OpStartRuntime       = "start_runtime"
	OpIssuePairing       = "issue_pairing"
	OpRevokeSessions     = "revoke_sessions"
	OpStatus             = "status"
	OpSelfCheck          = "selfcheck"
	OpIssueReaderSession = "issue_reader_session"
	OpNextScheduledRun   = "next_scheduled_run"
	OpSyncCapabilities   = "sync_capabilities"
	OpRevokeCapabilities = "revoke_capabilities"
	OpIssueDrainSession  = "issue_drain_session"
	OpIssueAdminSession  = "issue_admin_session"
	OpDrainState         = "drain_state"
	OpCapabilityBaseline = "capability_baseline"

	DrainAcquire                   = "acquire"
	DrainRollback                  = "rollback"
	DrainPrepareRelease            = "prepare_release"
	DrainCommitRelease             = "commit_release"
	OpStopRuntime                  = "stop_runtime"
	OpPackVolumes                  = "pack_volumes"
	OpUnpackVolumes                = "unpack_volumes"
	OpSanitizeCrossInstanceSecrets = "sanitize_cross_instance_secrets"
	OpInstallACP                   = "install_acp"
	OpInstallCLI                   = "install_cli"
	OpListCLIOverrides             = "list_cli_overrides"
	OpStartIDE                     = "start_ide"
	OpSyncModels                   = "sync_models"
	OpSyncPersonalLogin            = "sync_personal_login"
	OpLogs                         = "logs"
	OpRunVerify                    = "run_verify"
	OpVerifyInstalls               = "verify_installs"
	OpReleaseColdStart             = "release_cold_start"
	OpAbortPairing                 = "abort_pairing"
	MaxRequestBytes                = 256 << 20
)

const ProviderReloadFile = "opengent/provider-config-reload"

var ReaderScopes = []string{"orchestration:read"}

var DrainScopes = []string{"environment:maintain"}

var AdminScopes = []string{"access:write"}

var BreakGlassAllowedScopes = []string{"orchestration:read", "filesystem:read"}

var breakGlassLabel = regexp.MustCompile(`^opengent-(?:break-glass|share)-bkg_[a-z0-9]{26}$`)

func ValidGrantLabel(label string) bool {
	return breakGlassLabel.MatchString(label)
}

func ValidBreakGlassPairing(scopes []string, label string) error {
	if !ValidGrantLabel(label) {
		return errors.New("invalid break-glass label")
	}
	if len(scopes) == 0 {
		return errors.New("break-glass pairing needs at least one scope")
	}
	for _, s := range scopes {
		ok := false
		for _, a := range BreakGlassAllowedScopes {
			ok = ok || s == a
		}
		if !ok {
			return fmt.Errorf("scope %q is not allowed for break-glass access", s)
		}
	}
	return nil
}

var MemberScopes = []string{
	"orchestration:read", "orchestration:operate", "settings:write", "providers:manage",
	"environment:maintain", "preview:operate", "diagnostics:read", "terminal:read",
	"terminal:operate", "source-control:write", "filesystem:read", "filesystem:write",
}

const (
	RuntimeStateDir = "/var/lib/opengent-runtime"
	SecretsDir      = "/run/opengent/secrets" //nolint:gosec // 目录路径，不是凭据
)

const (
	T3EphemeralDir                = "/run/opengent/t3-ephemeral"
	T3SecretStoreKeyFile          = "secret-store.key"                        //nolint:gosec // 文件名，不是凭据
	EnvT3EphemeralSecretsDir      = "T3CODE_OPENGENT_EPHEMERAL_SECRETS_DIR"   //nolint:gosec // 环境变量名，不是凭据
	EnvT3EphemeralSecretsReady    = "T3CODE_OPENGENT_EPHEMERAL_SECRETS_READY" //nolint:gosec // 环境变量名，不是凭据
	EnvT3SecretStoreKeyFile       = "T3CODE_OPENGENT_SECRET_STORE_KEY_FILE"   //nolint:gosec // 环境变量名，不是凭据
	EnvT3EgressProxy              = "T3CODE_OPENGENT_EGRESS_PROXY"            //nolint:gosec // 环境变量名，不是凭据
	EnvEphemeralTmpfsMode         = "OPENGENT_EPHEMERAL_TMPFS_MODE"           //nolint:gosec // 挂载校验模式环境变量名，不是凭据
	EnvT3ReservedPorts            = "T3CODE_OPENGENT_RESERVED_PORTS"
	EphemeralTmpfsModeK8sEmptyDir = "k8s-emptydir"
)

type Request struct {
	CapabilityRevocation *domain.CapabilityRevocation `json:"capability_revocation,omitempty"`

	ReservedPorts          []int                     `json:"reserved_ports,omitempty"`
	PolicyGeneration       int64                     `json:"policy_generation,omitempty"`
	ManagedProjection      *domain.ManagedProjection `json:"managed_projection,omitempty"`
	Op                     string                    `json:"op"`
	Env                    map[string]string         `json:"env,omitempty"`
	Files                  []File                    `json:"files,omitempty"`
	Secrets                []SecretFile              `json:"secrets,omitempty"`
	T3SecretStoreKey       string                    `json:"t3_secret_store_key,omitempty"`
	Capabilities           json.RawMessage           `json:"capabilities,omitempty"`
	Format                 int                       `json:"format,omitempty"`
	Scopes                 []string                  `json:"scopes,omitempty"`
	Label                  string                    `json:"label,omitempty"`
	ACP                    []ACPInstall              `json:"acp,omitempty"`
	CLI                    []ACPInstall              `json:"cli,omitempty"`
	SyncCLI                bool                      `json:"sync_cli,omitempty"`
	IDE                    *IDEOptions               `json:"ide,omitempty"`
	Tail                   int                       `json:"tail,omitempty"`
	RunOpID                string                    `json:"run_op_id,omitempty"`
	Drain                  *DrainCommand             `json:"drain,omitempty"`
	CapabilityBaseline     json.RawMessage           `json:"capability_baseline,omitempty"`
	ManagedPolicy          json.RawMessage           `json:"managed_policy,omitempty"`
	PersonalLoginDrivers   []string                  `json:"personal_login_drivers,omitempty"`
	AllowWarm              bool                      `json:"allow_warm,omitempty"`
	Verify                 *VerifyRequest            `json:"verify,omitempty"`
	ConfigSeq              int64                     `json:"config_seq,omitempty"`
	InPlaceIdentityRepair  bool                      `json:"in_place_identity_repair,omitempty"`
	WarmOrReserveOnly      bool                      `json:"warm_or_reserve_only,omitempty"`
	ReserveOnly            bool                      `json:"reserve_only,omitempty"`
	ColdStartReservationID string                    `json:"cold_start_reservation_id,omitempty"`
	AbortPairingID         string                    `json:"abort_pairing_id,omitempty"`
}

type DrainCommand struct {
	Action  string `json:"action"`
	Holder  string `json:"holder,omitempty"`
	RunOpID string `json:"run_op_id,omitempty"`
}

type DrainState struct {
	RuntimeRunning bool   `json:"runtime_running"`
	StillHeld      bool   `json:"still_held,omitempty"`
	RunOpID        string `json:"run_op_id,omitempty"`
	AlreadyHeld    bool   `json:"already_held,omitempty"`
}

const snapshotFormatRaw = 2

type SecretFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

var secretFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

func ValidateSecrets(files []SecretFile) error {
	if len(files) > 50 {
		return errors.New("too many secrets")
	}
	seen := map[string]bool{}
	for _, f := range files {
		if !secretFileName.MatchString(f.Name) || seen[f.Name] {
			return fmt.Errorf("invalid or duplicate secret file name %q", f.Name)
		}
		seen[f.Name] = true
		if len(f.Content) > 64<<10 {
			return fmt.Errorf("secret %q is too large", f.Name)
		}
	}
	return nil
}

const EnvironmentIDFilePath = ".t3/userdata/environment-id"

type File struct {
	Path       string              `json:"path"`
	Content    string              `json:"content"`
	Mode       uint32              `json:"mode,omitempty"`
	Delete     bool                `json:"delete,omitempty"`
	MergeJSON  bool                `json:"merge_json,omitempty"`
	ModelLists map[string][]string `json:"model_lists,omitempty"`
}

type ConfigureTimings struct {
	ACPInstallMS   *int64 `json:"acp_install_ms,omitempty"`
	CLIOverrideMS  *int64 `json:"cli_override_ms,omitempty"`
	ScrubMS        *int64 `json:"scrub_ms,omitempty"`
	FilesSecretsMS *int64 `json:"files_secrets_ms,omitempty"`
	CapSyncMS      *int64 `json:"cap_sync_ms,omitempty"`
	StartRuntimeMS *int64 `json:"start_runtime_ms,omitempty"`
	TotalMS        *int64 `json:"total_ms,omitempty"`
}

func MSPtr(d time.Duration) *int64 {
	v := max(d.Milliseconds(), 0)
	return &v
}

type Response struct {
	CapabilityRevocation *domain.CapabilityRevocation `json:"capability_revocation,omitempty"`

	PolicyReceipt          *domain.PolicyReceipt `json:"policy_receipt,omitempty"`
	OK                     bool                  `json:"ok"`
	Error                  string                `json:"error,omitempty"`
	Stale                  bool                  `json:"stale,omitempty"`
	Pairing                *Pairing              `json:"pairing,omitempty"`
	Revoked                int                   `json:"revoked,omitempty"`
	Warnings               []string              `json:"warnings,omitempty"`
	Removed                []string              `json:"removed,omitempty"`
	ScrubbedSubscriptions  []string              `json:"scrubbed_subscriptions,omitempty"`
	Status                 *Status               `json:"status,omitempty"`
	Checks                 []Check               `json:"checks,omitempty"`
	Token                  string                `json:"token,omitempty"`
	NextScheduledRun       *time.Time            `json:"next_scheduled_run,omitempty"`
	ACP                    []ACPInstallResult    `json:"acp,omitempty"`
	CLI                    []ACPInstallResult    `json:"cli,omitempty"`
	InstalledCLIOverrides  []string              `json:"installed_cli_overrides,omitempty"`
	IDE                    *IDEStatus            `json:"ide,omitempty"`
	Logs                   *LogTail              `json:"logs,omitempty"`
	Drain                  *DrainState           `json:"drain,omitempty"`
	CapabilityBaseline     json.RawMessage       `json:"capability_baseline,omitempty"`
	Warm                   bool                  `json:"warm,omitempty"`
	Verify                 *VerifyResult         `json:"verify,omitempty"`
	Timings                *ConfigureTimings     `json:"timings,omitempty"`
	InstallsMatched        bool                  `json:"installs_matched,omitempty"`
	EffectiveRunOpID       string                `json:"effective_run_op_id,omitempty"`
	ColdStartReservationID string                `json:"cold_start_reservation_id,omitempty"`
	AppliedPolicyRunOpID   string                `json:"applied_policy_run_op_id,omitempty"`
	OgInitBootEpoch        string                `json:"og_init_boot_epoch,omitempty"`
	ObservedConfigSeq      int64                 `json:"observed_config_seq,omitempty"`
	CurrentProcessBootID   int64                 `json:"current_process_boot_id,omitempty"`
}

type LogTail struct {
	Lines     []string `json:"lines"`
	Truncated bool     `json:"truncated"`
}

type CapabilityReport struct {
	Warnings []string `json:"warnings,omitempty"`
	Removed  []string `json:"removed,omitempty"`
}

func AccessFields(data []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("invalid access object")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || fields[key] != nil {
			return nil, errors.New("invalid or duplicate access field")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, errors.New("invalid access value")
		}
		fields[key] = raw
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return nil, errors.New("incomplete access object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing access data")
	}
	return fields, nil
}

func ValidPairingID(id string) bool {
	return id != "" && len(id) <= 256 && strings.TrimSpace(id) == id && !strings.ContainsAny(id, "\r\n\x00")
}

func ValidAbortReceipt(data []byte) bool {
	fields, err := AccessFields(data)
	return err == nil && string(fields["aborted"]) == "true" && (fields["ok"] == nil || string(fields["ok"]) == "true")
}

type Pairing struct {
	ID         string   `json:"id"`
	Credential string   `json:"credential"`
	Scopes     []string `json:"scopes"`
	ExpiresAt  string   `json:"expiresAt"`
}

func (p *Pairing) Valid() bool {
	return p != nil && ValidPairingID(p.ID) && p.Credential != "" && p.Credential != p.ID &&
		strings.TrimSpace(p.Credential) == p.Credential
}

func (p *Pairing) UnmarshalJSON(data []byte) error {
	fields, err := AccessFields(data)
	if err != nil {
		return err
	}
	var out Pairing
	for key, raw := range fields {
		var dst any
		switch key {
		case "id":
			dst = &out.ID
		case "credential":
			dst = &out.Credential
		case "scopes":
			dst = &out.Scopes
		case "expiresAt", "expires_at":
			if fields["expiresAt"] != nil && fields["expires_at"] != nil {
				return errors.New("ambiguous pairing expiry")
			}
			dst = &out.ExpiresAt
		default:
			switch strings.ToLower(key) {
			case "id", "credential", "scopes", "expiresat", "expires_at":
				return errors.New("invalid pairing field")
			}
			continue
		}
		if json.Unmarshal(raw, dst) != nil {
			return errors.New("invalid pairing receipt")
		}
	}
	if !out.Valid() {
		return errors.New("incomplete pairing receipt")
	}
	*p = out
	return nil
}

const RestoreProtocolStagedV1 = "staged-v1"

type T3MigrationEntry struct {
	ID   int    `json:"id"`
	Name string `json:"name,omitempty"`
}

type Status struct {
	ManagedProjectionVersion int                   `json:"managed_projection_version,omitempty"`
	PolicyReceipt            *domain.PolicyReceipt `json:"policy_receipt,omitempty"`
	RestoreProtocol          string                `json:"restore_protocol,omitempty"`
	CrossInstanceSanitize    bool                  `json:"cross_instance_sanitize,omitempty"`
	RuntimeRunning           bool                  `json:"runtime_running"`
	RuntimeReady             *bool                 `json:"runtime_ready,omitempty"`
	Restarts                 int                   `json:"restarts"`
	RunRestarts              int                   `json:"run_restarts,omitempty"`
	LastExitCode             *int                  `json:"last_exit_code,omitempty"`
	RunOpID                  string                `json:"run_op_id,omitempty"`
	ManagedPolicy            bool                  `json:"managed_policy,omitempty"`
	RuntimeIdentityReady     bool                  `json:"runtime_identity_ready,omitempty"`
	SecretInjectionReady     bool                  `json:"secret_injection_ready,omitempty"`
	T3EphemeralReady         bool                  `json:"t3_ephemeral_ready,omitempty"`
	AppliedPolicyRunOpID     string                `json:"applied_policy_run_op_id,omitempty"`
	OgInitBootEpoch          string                `json:"og_init_boot_epoch,omitempty"`
	ObservedConfigSeq        int64                 `json:"observed_config_seq,omitempty"`
	CurrentProcessBootID     int64                 `json:"current_process_boot_id,omitempty"`
	ObservedProcessBootID    int64                 `json:"observed_process_boot_id,omitempty"`
	ObservedRunOpID          string                `json:"observed_run_op_id,omitempty"`
	VerifiedMigrationState   string                `json:"verified_migration_state,omitempty"`
	RecordedMigrations       []T3MigrationEntry    `json:"recorded_migrations,omitempty"`
	WorkspaceDiskBytes       int64                 `json:"workspace_disk_bytes,omitempty"`
	AgentHomeDiskBytes       int64                 `json:"agent_home_disk_bytes,omitempty"`
}

var envKey = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)

var deniedEnv = map[string]bool{
	"HOME": true, "USER": true, "PATH": true, "SHELL": true, "T3CODE_HOME": true,
	"NODE_OPTIONS": true, "NODE_PATH": true, "PYTHONPATH": true, "PYTHONSTARTUP": true, "BASH_ENV": true, "ENV": true,
}

func ValidateEnv(env map[string]string) error {
	if len(env) > 256 {
		return errors.New("too many environment variables")
	}
	for k, v := range env {
		if !envKey.MatchString(k) || deniedEnv[k] || strings.HasPrefix(k, "LD_") || strings.HasPrefix(k, "DYLD_") {
			return fmt.Errorf("environment variable %q is not allowed", k)
		}
		if strings.ContainsRune(v, 0) || len(v) > 64*1024 {
			return fmt.Errorf("environment variable %q has an invalid value", k)
		}
	}
	return nil
}

const (
	T3SettingsFile = t3StateDir + "/settings.json"
	PiModelsFile   = ".pi/agent/models.json"
)

func ValidModelSettingsFiles(files []File) error {
	return validateModelFiles(files, false)
}

func validateModelSyncFiles(req Request) error {
	return validateModelFiles(req.Files, req.ManagedProjection != nil)
}

func validateModelFiles(files []File, projected bool) error {
	if err := ValidateFiles(files); err != nil {
		return err
	}
	if (len(files) == 0 && !projected) || len(files) > 2 {
		return errors.New("sync_models accepts one merged T3 settings file and an optional Pi models file")
	}
	var seenSettings, seenPi bool
	for _, f := range files {
		clean := path.Clean(f.Path)
		switch clean {
		case T3SettingsFile:
			if projected {
				return errors.New("projected model sync cannot write personal settings")
			}
			if seenSettings || !f.MergeJSON || f.Delete {
				return errors.New("sync_models requires a single merged T3 settings file")
			}
			seenSettings = true
			var patch map[string]json.RawMessage
			if err := json.Unmarshal([]byte(f.Content), &patch); err != nil || patch == nil {
				return errors.New("sync_models settings patch is not a JSON object")
			}
			for key := range patch {
				if key != "providerInstances" {
					return fmt.Errorf("sync_models cannot change the T3 setting %q", key)
				}
			}
		case PiModelsFile:
			if seenPi || f.MergeJSON || f.Delete {
				return errors.New("sync_models accepts at most one non-merged Pi models file")
			}
			seenPi = true
			var doc map[string]json.RawMessage
			if err := json.Unmarshal([]byte(f.Content), &doc); err != nil || doc == nil {
				return errors.New("sync_models Pi models file is not a JSON object")
			}
			for key := range doc {
				if key != "providers" {
					return fmt.Errorf("sync_models cannot change the Pi models key %q", key)
				}
			}
		default:
			return fmt.Errorf("sync_models cannot modify %q", f.Path)
		}
	}
	if !seenSettings && !projected {
		return errors.New("sync_models requires a merged T3 settings file")
	}
	return nil
}

func ValidateFiles(files []File) error {
	if len(files) > 64 {
		return errors.New("too many files")
	}
	for _, f := range files {
		p := path.Clean(f.Path)
		if f.Path == "" || path.IsAbs(f.Path) || p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.ContainsRune(f.Path, 0) {
			return fmt.Errorf("file path %q must stay inside the home directory", f.Path)
		}
		if len(f.Content) > 1<<20 {
			return fmt.Errorf("file %q is too large", f.Path)
		}
		if f.Delete && f.MergeJSON {
			return fmt.Errorf("file %q cannot be deleted and merged", f.Path)
		}
		if len(f.ModelLists) > 0 && (!f.MergeJSON || f.Delete) {
			return fmt.Errorf("file %q model lists require a merged JSON file", f.Path)
		}
		if f.Delete && f.Content != "" {
			return fmt.Errorf("file %q delete request cannot include content", f.Path)
		}
		if f.Mode&^0o777 != 0 {
			return fmt.Errorf("file %q has an invalid mode", f.Path)
		}
	}
	return nil
}
