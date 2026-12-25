package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

const (
	ManagedPolicySchemaVersion       = 1
	DefaultManagedPolicyOrganization = "OpenGent"
	MaxManagedPolicyBytes            = 64 << 10
	ManagedPolicySystemPath          = "/etc/t3code/policy.json"
	ManagedPolicyRuntimePath         = "/run/opengent/t3code-policy.json"
)

var (
	ErrInvalidManagedPolicy   = errors.New("invalid managed policy document")
	managedPolicyEnvNameRegex = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
)

// external: Upstream T3Code validates policy.json with onExcessProperty: "error" and exits on unknown fields.
type ManagedPolicyDocument struct {
	SchemaVersion int                             `json:"schemaVersion"`
	Organization  string                          `json:"organization"`
	SupportURL    string                          `json:"supportUrl,omitempty"`
	Settings      map[string]ManagedPolicySetting `json:"settings,omitempty"`
	Limits        *ManagedPolicyLimits            `json:"limits,omitempty"`
}

type ManagedPolicySetting struct {
	Value  any  `json:"value"`
	Locked bool `json:"locked"`
}

type ManagedPolicyLimits struct {
	MaxRuntimeMode         string                 `json:"maxRuntimeMode,omitempty"`
	Clients                []string               `json:"clients,omitempty"`
	Connect                *bool                  `json:"connect,omitempty"`
	WebhookTasks           *bool                  `json:"webhookTasks,omitempty"`
	Telemetry              *bool                  `json:"telemetry,omitempty"`
	BrowserCookieImport    *bool                  `json:"browserCookieImport,omitempty"`
	PreviewTunnel          *bool                  `json:"previewTunnel,omitempty"`
	WorktreeLayoutCommands *bool                  `json:"worktreeLayoutCommands,omitempty"`
	LinkedEnvironments     *bool                  `json:"linkedEnvironments,omitempty"`
	Providers              *ManagedProviderLimits `json:"providers,omitempty"`
	Updates                *ManagedUpdatesPolicy  `json:"updates,omitempty"`
}

type ManagedProviderLimits struct {
	AllowedDrivers []string                           `json:"allowedDrivers,omitempty"`
	Instances      map[string]ManagedProviderInstance `json:"instances,omitempty"`
}

type ManagedProviderInstance struct {
	Locked      bool                    `json:"locked"`
	Environment []ManagedProviderEnvVar `json:"environment,omitempty"`
	BinaryPath  string                  `json:"binaryPath,omitempty"`
	LaunchArgs  string                  `json:"launchArgs,omitempty"`
}

type ManagedProviderEnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type ManagedUpdatesPolicy struct {
	Mode         string `json:"mode"`
	FeedURL      string `json:"feedUrl,omitempty"`
	AllowNightly *bool  `json:"allowNightly,omitempty"`
}

type ManagedPolicyInput struct {
	Organization   string
	EnabledDrivers []string
	HasACPAgents   bool
	DriverEnv      map[string][]ManagedProviderEnvVar
}

func driverSupportsManagedBinaryPath(driver string) bool {
	def, ok := LookupProviderDefinition(driver)
	if !ok {
		return false
	}
	return slices.Contains(def.LockFields, "config.binaryPath")
}

func driverSupportsManagedLaunchArgs(driver string) bool {
	def, ok := LookupProviderDefinition(driver)
	if !ok {
		return false
	}
	return slices.Contains(def.LockFields, "config.launchArgs")
}

func SafeManagedPolicyURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

func SafeManagedPolicyLoopbackURL(raw string) bool {
	if !SafeManagedPolicyURL(raw) {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "http" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

func BuildManagedPolicyDocument(in ManagedPolicyInput) ManagedPolicyDocument {
	org := strings.TrimSpace(in.Organization)
	if org == "" {
		org = DefaultManagedPolicyOrganization
	}
	falseVal := false
	doc := ManagedPolicyDocument{
		SchemaVersion: ManagedPolicySchemaVersion,
		Organization:  org,
		Settings: map[string]ManagedPolicySetting{
			"addProjectBaseDirectory":    {Value: "/workspace", Locked: false},
			"ghqCloneLayout":             {Value: false, Locked: false},
			"enableProviderUpdateChecks": {Value: false, Locked: true},
		},
		Limits: &ManagedPolicyLimits{
			Connect:             &falseVal,
			Telemetry:           &falseVal,
			BrowserCookieImport: &falseVal,
			Updates:             &ManagedUpdatesPolicy{Mode: "off"},
		},
	}

	driverSet := map[string]bool{}
	for _, d := range in.EnabledDrivers {
		if _, ok := LookupProviderDefinition(d); ok {
			driverSet[d] = true
		}
	}
	if in.HasACPAgents {
		driverSet[ProviderDriverACPRegistry] = true
	}
	if len(driverSet) == 0 {
		return doc
	}

	allowed := make([]string, 0, len(driverSet))
	for d := range driverSet {
		allowed = append(allowed, d)
	}
	sort.Strings(allowed)

	instances := map[string]ManagedProviderInstance{}
	for _, d := range allowed {
		def, ok := LookupProviderDefinition(d)
		if !ok || !driverSupportsManagedBinaryPath(d) || strings.TrimSpace(def.WrapperPath) == "" {
			continue
		}
		pin := ManagedProviderInstance{
			Locked:     true,
			BinaryPath: def.WrapperPath,
		}
		if rawEnv := in.DriverEnv[d]; len(rawEnv) > 0 {
			seen := map[string]bool{}
			envVars := make([]ManagedProviderEnvVar, 0, len(rawEnv))
			for _, kv := range rawEnv {
				name := strings.TrimSpace(kv.Name)
				if !managedPolicyEnvNameRegex.MatchString(name) || seen[name] {
					continue
				}
				seen[name] = true
				envVars = append(envVars, ManagedProviderEnvVar{Name: name, Value: kv.Value})
			}
			sort.Slice(envVars, func(i, j int) bool { return envVars[i].Name < envVars[j].Name })
			if len(envVars) > 0 {
				pin.Environment = envVars
			}
		}
		instances[d] = pin
	}

	providers := &ManagedProviderLimits{
		AllowedDrivers: allowed,
	}
	if len(instances) > 0 {
		providers.Instances = instances
	}
	doc.Limits.Providers = providers
	return doc
}

func ValidateManagedPolicyDocument(doc ManagedPolicyDocument) error {
	if doc.SchemaVersion != ManagedPolicySchemaVersion {
		return fmt.Errorf("%w: schemaVersion must be %d", ErrInvalidManagedPolicy, ManagedPolicySchemaVersion)
	}
	if strings.TrimSpace(doc.Organization) == "" {
		return fmt.Errorf("%w: organization must be non-empty", ErrInvalidManagedPolicy)
	}
	if doc.SupportURL != "" {
		if err := validateHTTPSPolicyURL(doc.SupportURL); err != nil {
			return fmt.Errorf("%w: supportUrl %v", ErrInvalidManagedPolicy, err)
		}
	}
	for key := range doc.Settings {
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("%w: settings key must be non-empty", ErrInvalidManagedPolicy)
		}
	}
	if doc.Limits == nil {
		return nil
	}
	if doc.Limits.MaxRuntimeMode != "" {
		switch doc.Limits.MaxRuntimeMode {
		case "approval-required", "auto-accept-edits", "auto", "full-access":
		default:
			return fmt.Errorf("%w: unsupported maxRuntimeMode %q", ErrInvalidManagedPolicy, doc.Limits.MaxRuntimeMode)
		}
	}
	if doc.Limits.Clients != nil {
		if len(doc.Limits.Clients) == 0 {
			return fmt.Errorf("%w: clients must be omitted or non-empty", ErrInvalidManagedPolicy)
		}
		seenClients := make(map[string]bool, len(doc.Limits.Clients))
		for _, c := range doc.Limits.Clients {
			switch c {
			case "desktop", "local-browser", "remote":
			default:
				return fmt.Errorf("%w: unsupported client %q", ErrInvalidManagedPolicy, c)
			}
			if seenClients[c] {
				return fmt.Errorf("%w: duplicate client %q", ErrInvalidManagedPolicy, c)
			}
			seenClients[c] = true
		}
	}
	if doc.Limits.Updates != nil {
		if doc.Limits.Updates.Mode != "auto" && doc.Limits.Updates.Mode != "off" {
			return fmt.Errorf("%w: unsupported updates.mode %q", ErrInvalidManagedPolicy, doc.Limits.Updates.Mode)
		}
		if doc.Limits.Updates.FeedURL != "" {
			u, err := url.Parse(strings.TrimSpace(doc.Limits.Updates.FeedURL))
			if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
				return fmt.Errorf("%w: updates.feedUrl must be an https URL", ErrInvalidManagedPolicy)
			}
		}
	}
	if doc.Limits.Providers == nil {
		return nil
	}
	p := doc.Limits.Providers
	if p.AllowedDrivers != nil {
		if len(p.AllowedDrivers) == 0 {
			return fmt.Errorf("%w: allowedDrivers must be omitted or non-empty", ErrInvalidManagedPolicy)
		}
		for _, d := range p.AllowedDrivers {
			if _, ok := LookupProviderDefinition(d); !ok {
				return fmt.Errorf("%w: unknown driver %q in allowedDrivers", ErrInvalidManagedPolicy, d)
			}
		}
	}
	for driver, inst := range p.Instances {
		if _, ok := LookupProviderDefinition(driver); !ok {
			return fmt.Errorf("%w: unknown driver %q in instances", ErrInvalidManagedPolicy, driver)
		}
		if inst.BinaryPath != "" {
			if strings.TrimSpace(inst.BinaryPath) == "" {
				return fmt.Errorf("%w: instances.%s.binaryPath must be non-empty", ErrInvalidManagedPolicy, driver)
			}
			if !driverSupportsManagedBinaryPath(driver) {
				return fmt.Errorf("%w: driver %q does not support binaryPath", ErrInvalidManagedPolicy, driver)
			}
		}
		if inst.LaunchArgs != "" {
			if strings.TrimSpace(inst.LaunchArgs) == "" {
				return fmt.Errorf("%w: instances.%s.launchArgs must be non-blank", ErrInvalidManagedPolicy, driver)
			}
			if !driverSupportsManagedLaunchArgs(driver) {
				return fmt.Errorf("%w: driver %q does not support launchArgs", ErrInvalidManagedPolicy, driver)
			}
		}
		seenEnv := map[string]bool{}
		for _, kv := range inst.Environment {
			if !managedPolicyEnvNameRegex.MatchString(kv.Name) {
				return fmt.Errorf("%w: invalid environment variable name %q on %s", ErrInvalidManagedPolicy, kv.Name, driver)
			}
			if seenEnv[kv.Name] {
				return fmt.Errorf("%w: duplicate environment variable %q on %s", ErrInvalidManagedPolicy, kv.Name, driver)
			}
			seenEnv[kv.Name] = true
		}
	}
	return nil
}

func MarshalManagedPolicy(doc ManagedPolicyDocument) ([]byte, error) {
	if err := ValidateManagedPolicyDocument(doc); err != nil {
		return nil, err
	}
	return json.Marshal(doc)
}

func ValidateManagedPolicyJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return fmt.Errorf("%w: empty document", ErrInvalidManagedPolicy)
	}
	if len(trimmed) > MaxManagedPolicyBytes {
		return fmt.Errorf("%w: exceeds %d bytes", ErrInvalidManagedPolicy, MaxManagedPolicyBytes)
	}
	var doc ManagedPolicyDocument
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidManagedPolicy, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("%w: trailing content after JSON document", ErrInvalidManagedPolicy)
	}
	return ValidateManagedPolicyDocument(doc)
}

func ManagedPolicyDigest(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	sum := sha256.Sum256(trimmed)
	return hex.EncodeToString(sum[:])
}

func ManagedPolicyDocumentDigest(doc ManagedPolicyDocument) (string, error) {
	raw, err := MarshalManagedPolicy(doc)
	if err != nil {
		return "", err
	}
	return ManagedPolicyDigest(raw), nil
}

func ManagedPolicyLockedSettings(doc ManagedPolicyDocument) []string {
	out := make([]string, 0, len(doc.Settings))
	for k, v := range doc.Settings {
		if v.Locked {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func trimSupportURL(raw string) string {
	return strings.TrimFunc(raw, func(r rune) bool { return unicode.Is(unicode.Z, r) })
}

func validateHTTPSPolicyURL(raw string) error {
	trimmed := trimSupportURL(raw)
	if trimmed == "" || len(trimmed) > 512 || !utf8.ValidString(raw) || strings.ContainsFunc(raw, unicode.IsControl) {
		return errors.New("must be an https URL up to 512 bytes without control characters")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "https" || u.User != nil || !validSupportHost(u) {
		return errors.New("must be a valid https URL without credentials")
	}
	if _, err := url.QueryUnescape(u.RawQuery); err != nil {
		return errors.New("invalid query escape")
	}
	return nil
}

var supportIDNA = idna.New(
	idna.MapForLookup(),
	idna.StrictDomainName(false),
	idna.CheckHyphens(false),
	idna.BidiRule(),
)

func validSupportHost(u *url.URL) bool {
	host := u.Hostname()
	if host == "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return false
		}
	}
	if strings.HasPrefix(u.Host, "[") {
		addr, err := netip.ParseAddr(host)
		return err == nil && addr.Is6() && addr.Zone() == ""
	}
	ascii, err := supportIDNA.ToASCII(host)
	if err != nil || strings.ContainsAny(ascii, " #%/:<>?@[\\]^|") {
		return false
	}
	labels := strings.Split(strings.TrimSuffix(ascii, "."), ".")
	if slices.Contains(labels, "") {
		return false
	}
	if !supportNumericLabel.MatchString(labels[len(labels)-1]) {
		return true
	}
	if len(labels) > 4 {
		return false
	}
	for i, label := range labels {
		bits := 8
		if i == len(labels)-1 {
			bits = 8 * (4 - i)
		}
		if !supportNumericLabel.MatchString(label) {
			return false
		}
		if label == "0x" {
			continue
		}
		if _, err := strconv.ParseUint(label, 0, bits); err != nil {
			return false
		}
	}
	return true
}

var supportNumericLabel = regexp.MustCompile(`^(?:[0-9]+|0x[0-9a-f]*)$`)
