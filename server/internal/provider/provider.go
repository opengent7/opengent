package provider

import (
	"context"
	"errors"
	"strings"
	"time"
)

const CodeRegistrySecretForbidden = "REGISTRY_SECRET_FORBIDDEN"

const CodeImagePrepareFailed = "IMAGE_PREPARE_FAILED"

const CodeUnschedulable = "UNSCHEDULABLE"

const CodeUnschedulableWithdrawFailed = "UNSCHEDULABLE_WITHDRAW_FAILED"

const DetailUnschedulableWithdrawn = "[withdrawn] "

func UnschedulableWithdrawn(detail string) (clean string, ok bool) {
	code, rest, hasSep := strings.Cut(detail, ":")
	if strings.TrimSpace(code) != CodeUnschedulable || !hasSep {
		return "", false
	}
	before, after, found := strings.Cut(rest, DetailUnschedulableWithdrawn)
	if !found || len(before) > 80 {
		return "", false
	}
	combined := strings.TrimSpace(before + after)
	if combined == "" {
		return CodeUnschedulable, true
	}
	return CodeUnschedulable + ": " + combined, true
}

const DetailWaitingForScheduling = "waiting for scheduling: "

func WaitingForScheduling(detail string) (reason string, ok bool) {
	_, reason, ok = strings.Cut(detail, DetailWaitingForScheduling)
	return reason, ok
}

const DetailUnschedulableFailed = "unschedulable: "

func UnschedulableAttemptFailed(detail string) (attemptID, reason string, ok bool) {
	const prefix = "Failed: [attempt="
	if !strings.HasPrefix(detail, prefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(detail, prefix)
	id, after, hasClose := strings.Cut(rest, "] ")
	if !hasClose || id == "" {
		return "", "", false
	}
	why, isUnsched := strings.CutPrefix(after, DetailUnschedulableFailed)
	if !isUnsched {
		return "", "", false
	}
	return id, strings.TrimSpace(why), true
}

func LegacyUnschedulableFailed(detail string) (reason string, ok bool) {
	why, ok := strings.CutPrefix(detail, "Failed: "+DetailUnschedulableFailed)
	if !ok {
		return "", false
	}
	return strings.TrimSpace(why), true
}

func UnschedulableAttemptWithdrawn(detail string) (attemptID string, ok bool) {
	const prefix = "Stopped: [withdrawn_attempt="
	rest, hasPrefix := strings.CutPrefix(detail, prefix)
	if !hasPrefix {
		return "", false
	}
	id, _, hasClose := strings.Cut(rest, "]")
	if !hasClose || id == "" {
		return "", false
	}
	return id, true
}

func UnschedulableAttemptWithdrawing(detail string) (attemptID, reason string, ok bool) {
	_, rest, found := strings.Cut(detail, ": [withdrawing_attempt=")
	if !found {
		return "", "", false
	}
	id, after, hasClose := strings.Cut(rest, "]")
	if !hasClose || id == "" {
		return "", "", false
	}
	return id, strings.TrimSpace(after), true
}

const CodeDataNotProtected = "DATA_NOT_PROTECTED"

var ErrDataNotProtected = errors.New(CodeDataNotProtected + ": deleting this sandbox would delete its uncaptured persistent data")

const CodeStopNotDispatched = "STOP_NOT_DISPATCHED"

var ErrStopNotDispatched = errors.New(CodeStopNotDispatched + ": stop command was not dispatched")

const CodeStaleStop = "STALE_STOP"

var ErrStaleStop = errors.New(CodeStaleStop + ": stop command superseded by newer run or operation state")

const CodeDataAuthorization = "DATA_AUTHORIZATION"

var ErrDataAuthorization = errors.New(CodeDataAuthorization + ": data generation and owner authorization are invalid or unavailable")

const CodeDataProtectionUnsupported = "DATA_PROTECTION_UNSUPPORTED"

var ErrDataProtectionUnsupported = errors.New(CodeDataProtectionUnsupported + ": the selected node does not implement the explicit data protection protocol")

var ErrDiscoveredHandleRequiresPersist = errors.New("DISCOVERED_HANDLE_REQUIRES_PERSIST: discovered sandbox handle must be persisted before deletion")

func FormatStopAttemptDetail(attemptID, detail string) string {
	if attemptID == "" {
		return detail
	}
	tag := "Stopped: [stopped_attempt=" + attemptID + "]"
	if detail == "" {
		return tag
	}
	return tag + " " + detail
}

func StopAttemptConfirmed(detail string) (attemptID string, ok bool) {
	const prefix = "Stopped: [stopped_attempt="
	rest, hasPrefix := strings.CutPrefix(detail, prefix)
	if !hasPrefix {
		return "", false
	}
	id, _, hasClose := strings.Cut(rest, "]")
	if !hasClose || id == "" {
		return "", false
	}
	return id, true
}

type Instance struct {
	ID        string
	TenantID  string
	ProjectID string
	NodeID    string
	TargetID  string
	DataClass string
}

func (i Instance) IsEphemeral() bool { return i.DataClass == "ephemeral" }

type Resources struct {
	CPUMillis   int64
	MemoryBytes int64
	DiskBytes   int64
}

type EnsureRequest struct {
	AttemptID              string
	Instance               Instance
	Image                  string
	Resources              Resources
	SandboxRuntime         string
	AllowCreateData        bool
	DataGeneration         int32
	DataOwnerOpID          string
	DataProtection         bool
	Env                    map[string]string
	RegistryAuth           *RegistryAuth
	Arch                   string
	Egress                 *NativeEgress
	AgentPackages          []AgentPackage
	AgentPackageOptions    AgentPackageOptions
	FenceSeq               uint64
	InPlaceIdentityRepair  bool
	ExpectedProviderHandle string
	OnCreatedHandle        func(handle string)
}

type AgentPackageOptions struct {
	Wait        string
	WaitSeconds int32
	StrictImage bool
}

type AgentPackage struct {
	Agent   string
	Version string
	Files   []AgentPackageFile
}

type AgentPackageFile struct {
	Platform string
	SHA256   string
	Size     int64
	URL      string
}

func (f AgentPackageFile) String() string {
	return f.Platform + ":" + f.SHA256
}

type RegistryAuth struct {
	Server   string
	Token    string
	Username string
	Password string
	Scope    string
}

func (a *RegistryAuth) Robot() bool { return a != nil && a.Username != "" && a.Password != "" }

func (a *RegistryAuth) String() string {
	if a == nil {
		return "<none>"
	}
	kind := "token"
	if a.Token == "" {
		kind = "robot:" + a.Username
	}
	return a.Server + " (" + kind + ")"
}

type StopRequest struct {
	AttemptID             string
	Instance              Instance
	Grace                 time.Duration
	AllowAbsent           bool
	ExpectedRunID         string
	AllowStop             func(ctx context.Context) (bool, error)
	Timeout               time.Duration
	RequireDurableStopAck bool
	FenceSeq              uint64
	ProviderHandle        string
}

type DeleteRequest struct {
	AttemptID          string
	Instance           Instance
	Rebuild            bool
	KeepData           bool
	FenceSeq           uint64
	ProviderHandle     string
	OnDiscoveredHandle func(handle string)
}

const (
	PersistenceDisk     = "disk"
	PersistencePause    = "pause"
	PersistenceSnapshot = "snapshot"

	HibernatePause = "pause"
	HibernateStop  = "stop"

	AccessNodeTunnel     = "node-tunnel"
	AccessInstanceTunnel = "instance-tunnel"

	EgressProxy    = "proxy"
	EgressTunnel   = "tunnel"
	EgressPlatform = "platform"
	EgressNone     = "none"

	IsolationL1              = "l1"
	IsolationL2              = "l2"
	IsolationL3              = "l3"
	IsolationProviderManaged = "provider-managed"

	HostingSelfHosted = "self-hosted"
	HostingSaaS       = "saas"
)

type Capabilities struct {
	Persistence                         string
	Hibernate                           string
	Access                              string
	Egress                              string
	Isolation                           string
	Hosting                             string
	UserIsolation                       bool
	RuntimeTrack                        string
	IsBYOCVM                            bool
	SupportsVerifiedCleanProof          bool
	SupportsTrustedExternalWriteFreeze  bool
	SupportsOfflineTempCapture          bool
	ExternalOfflineExport               bool
	HasRetainedBackendVolumes           bool
	SupportsAutomatedVolumePurge        bool
	SupportsAtomicConditionalBYOCDelete bool
	BillingStopMode                     string
	Nodes                               bool
	MaxRun                              time.Duration
	Exec                                bool
	PortPreview                         bool
	CustomImage                         bool
	Ephemeral                           bool
	Fork                                bool
	WarmPool                            bool
	EgressProfiles                      []string
}

type EphemeralAbsenceVerifier interface {
	VerifyEphemeralAbsent(ctx context.Context, inst Instance, providerHandle string) (bool, error)
}

type ResourceLimits struct {
	MaxCPUMillis   int64 `json:"max_cpu_millis,omitempty"`
	MaxMemoryBytes int64 `json:"max_memory_bytes,omitempty"`
	MaxDiskBytes   int64 `json:"max_disk_bytes,omitempty"`
}

func (l ResourceLimits) Tighter(o ResourceLimits) ResourceLimits {
	pick := func(a, b int64) int64 {
		switch {
		case a <= 0:
			return max(b, 0)
		case b <= 0:
			return a
		}
		return min(a, b)
	}
	return ResourceLimits{
		MaxCPUMillis: pick(l.MaxCPUMillis, o.MaxCPUMillis), MaxMemoryBytes: pick(l.MaxMemoryBytes, o.MaxMemoryBytes),
		MaxDiskBytes: pick(l.MaxDiskBytes, o.MaxDiskBytes),
	}
}

type SandboxCheck struct {
	Reachable  bool            `json:"reachable"`
	Authorized bool            `json:"authorized"`
	Error      string          `json:"error,omitempty"`
	CheckedAt  time.Time       `json:"checked_at"`
	Warnings   []string        `json:"warnings,omitempty"`
	Limits     *ResourceLimits `json:"limits,omitempty"`
}

func (c SandboxCheck) OK() bool { return c.Reachable && c.Authorized && c.Error == "" }
