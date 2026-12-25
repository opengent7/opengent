package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	RuntimeManifestSchema = 1
	RuntimeManifestPath   = "/opt/opengent/runtime.json"
	RuntimeCLIManifestDir = "/opt/opengent/runtime.d/cli"

	RuntimeVariantBase = "base"
	RuntimeVariantFull = "full"

	RuntimeLabelPrefix                  = "io.opengent.runtime."
	RuntimeLabelSchema                  = RuntimeLabelPrefix + "schema"
	RuntimeLabelVersion                 = RuntimeLabelPrefix + "version"
	RuntimeLabelT3Version               = RuntimeLabelPrefix + "t3_version"
	RuntimeLabelRuntimeAgentVersion     = RuntimeLabelPrefix + "runtime_agent_version"
	RuntimeLabelMinClientVersion        = RuntimeLabelPrefix + "min_client_version"
	RuntimeLabelFeatures                = RuntimeLabelPrefix + "features"
	RuntimeLabelCLIPrefix               = RuntimeLabelPrefix + "cli."
	RuntimeLabelVariant                 = RuntimeLabelPrefix + "variant"
	RuntimeLabelCLIOrder                = RuntimeLabelPrefix + "cli_order"
	RuntimeLabelSettingsDefaultsDigest  = RuntimeLabelPrefix + "settings_defaults_digest"
	RuntimeLabelT3V2Migrations          = RuntimeLabelPrefix + "t3_v2_migrations"
	RuntimeLabelControlledAccessV2      = RuntimeLabelPrefix + "controlled_access_v2"
	RuntimeLabelT3V2MigrationsKnown     = RuntimeLabelPrefix + "t3_v2_migrations_known"
	RuntimeLabelControlledAccessV2Known = RuntimeLabelPrefix + "controlled_access_v2_known"
	RuntimeLabelCLIsKnown               = RuntimeLabelPrefix + "clis_known"

	MaxRuntimeManifestBytes          = 64 << 10
	MaxRuntimeCLIFragmentBytes       = 4 << 10
	MaxRuntimeManifestFeatures       = 32
	MaxRuntimeManifestCLIs           = 64
	MaxRuntimeManifestMigrations     = 512
	MaxRuntimeSettingsDefaultsDigest = 128
	MaxRuntimeLabelValueBytes        = 4096
)

var (
	ErrUnsupportedRuntimeManifestSchema = errors.New("unsupported runtime manifest schema")
	ErrInvalidRuntimeManifest           = errors.New("invalid runtime manifest")
	ErrRuntimeManifestCLIIncomplete     = fmt.Errorf("%w: cli_order must match the installed CLIs", ErrInvalidRuntimeManifest)
	ErrInvalidRuntimeCLIKey             = errors.New("invalid runtime CLI key")
	ErrRuntimeManifestTooLarge          = errors.New("runtime manifest exceeds size limit")
)

var (
	runtimeCLIKeyPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	manifestFieldPattern     = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	runtimeVariantKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9+-]{0,127}$`)
	runtimeDigestPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:._+-]{0,127}$`)
)

func ValidateRuntimeSettingsDefaultsDigest(digest string) (string, error) {
	d := strings.TrimSpace(digest)
	if d == "" {
		return "", nil
	}
	if len(d) > MaxRuntimeSettingsDefaultsDigest || !runtimeDigestPattern.MatchString(d) {
		return "", fmt.Errorf("%w: invalid settings_defaults_digest %q", ErrInvalidRuntimeManifest, digest)
	}
	return d, nil
}

func NormalizeT3V2Migrations(in []int) ([]int, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) > MaxRuntimeManifestMigrations {
		return nil, fmt.Errorf("%w: too many t3_v2_migrations (%d)", ErrInvalidRuntimeManifest, len(in))
	}
	seen := make(map[int]struct{}, len(in))
	out := make([]int, 0, len(in))
	for _, id := range in {
		if id <= 0 {
			return nil, fmt.Errorf("%w: invalid t3_v2_migrations entry %d", ErrInvalidRuntimeManifest, id)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	slices.Sort(out)
	return out, nil
}

type RuntimeCLIFragment struct {
	Key     string `json:"key"`
	Version string `json:"version"`
	Order   int    `json:"order,omitempty"`
}

func ParseRuntimeCLIFragmentJSON(raw []byte) (RuntimeCLIFragment, error) {
	if len(raw) > MaxRuntimeCLIFragmentBytes {
		return RuntimeCLIFragment{}, ErrRuntimeManifestTooLarge
	}
	fields, ok := UniqueJSONObject(raw, manifestFieldPattern)
	if !ok || string(fields["order"]) == "null" {
		return RuntimeCLIFragment{}, ErrInvalidRuntimeManifest
	}
	var f RuntimeCLIFragment
	if err := json.Unmarshal(raw, &f); err != nil {
		return RuntimeCLIFragment{}, fmt.Errorf("%w: %w", ErrInvalidRuntimeManifest, err)
	}
	key := strings.TrimSpace(f.Key)
	if !runtimeCLIKeyPattern.MatchString(key) {
		return RuntimeCLIFragment{}, fmt.Errorf("%w: %q", ErrInvalidRuntimeCLIKey, f.Key)
	}
	ver := strings.TrimSpace(f.Version)
	if err := ValidateVersion(ver); err != nil {
		return RuntimeCLIFragment{}, fmt.Errorf("%w: cli %q version: %w", ErrInvalidRuntimeManifest, key, err)
	}
	if f.Order < 0 || f.Order > MaxRuntimeManifestCLIs {
		return RuntimeCLIFragment{}, fmt.Errorf("%w: cli %q order %d out of range", ErrInvalidRuntimeManifest, key, f.Order)
	}
	return RuntimeCLIFragment{Key: key, Version: ver, Order: f.Order}, nil
}

func MergeRuntimeCLIFragments(base RuntimeManifest, frags []RuntimeCLIFragment) (RuntimeManifest, error) {
	out := base.Clone()
	if len(frags) == 0 {
		return out.Normalize()
	}
	if out.CLIs == nil {
		out.CLIs = make(map[string]string, len(frags))
	}
	seenOrder := make(map[int]bool, len(frags))
	allOrdered := true
	for _, f := range frags {
		if _, dup := out.CLIs[f.Key]; dup {
			return RuntimeManifest{}, fmt.Errorf("%w: duplicate cli key %q", ErrInvalidRuntimeCLIKey, f.Key)
		}
		if len(out.CLIs) >= MaxRuntimeManifestCLIs {
			return RuntimeManifest{}, fmt.Errorf("%w: too many CLIs (>%d)", ErrInvalidRuntimeManifest, MaxRuntimeManifestCLIs)
		}
		out.CLIs[f.Key] = f.Version
		if f.Order <= 0 || seenOrder[f.Order] {
			allOrdered = false
		} else {
			seenOrder[f.Order] = true
		}
	}
	if !out.CLIOrderKnown && out.CLIOrder == nil && len(base.CLIs) == 0 && allOrdered {
		ordered := slices.Clone(frags)
		slices.SortFunc(ordered, func(a, b RuntimeCLIFragment) int { return a.Order - b.Order })
		out.CLIOrder = make([]string, 0, len(ordered))
		for _, f := range ordered {
			out.CLIOrder = append(out.CLIOrder, f.Key)
		}
	}
	return out.Normalize()
}

type RuntimeManifest struct {
	Schema                      int               `json:"schema"`
	Version                     string            `json:"version"`
	T3Version                   string            `json:"t3_version"`
	RuntimeAgentVersion         string            `json:"runtime_agent_version,omitempty"`
	RuntimeAgentVersionKnown    bool              `json:"-"`
	MinClientVersion            string            `json:"min_client_version,omitempty"`
	MinClientVersionKnown       bool              `json:"-"`
	SettingsDefaultsDigest      string            `json:"settings_defaults_digest,omitempty"`
	SettingsDefaultsDigestKnown bool              `json:"-"`
	T3V2Migrations              []int             `json:"t3_v2_migrations,omitempty"`
	T3V2MigrationsKnown         bool              `json:"-"`
	ControlledAccessV2          bool              `json:"controlled_access_v2,omitempty"`
	ControlledAccessV2Known     bool              `json:"-"`
	Variant                     string            `json:"variant,omitempty"`
	VariantKnown                bool              `json:"-"`
	CLIOrder                    []string          `json:"cli_order,omitempty"`
	CLIOrderKnown               bool              `json:"-"`
	Features                    []string          `json:"features"`
	FeaturesKnown               bool              `json:"-"`
	CLIs                        map[string]string `json:"clis,omitempty"`
	CLIsKnown                   bool              `json:"-"`
}

type runtimeManifestWire struct {
	Schema                 int                `json:"schema"`
	Version                string             `json:"version"`
	T3Version              string             `json:"t3_version"`
	RuntimeAgentVersion    *string            `json:"runtime_agent_version,omitempty"`
	MinClientVersion       *string            `json:"min_client_version,omitempty"`
	SettingsDefaultsDigest *string            `json:"settings_defaults_digest,omitempty"`
	T3V2Migrations         *[]int             `json:"t3_v2_migrations,omitempty"`
	ControlledAccessV2     *bool              `json:"controlled_access_v2,omitempty"`
	Variant                *string            `json:"variant,omitempty"`
	CLIOrder               *[]string          `json:"cli_order,omitempty"`
	Features               *[]string          `json:"features,omitempty"`
	CLIs                   *map[string]string `json:"clis,omitempty"`
}

func (m RuntimeManifest) MarshalJSON() ([]byte, error) {
	norm, err := m.Normalize()
	if err != nil {
		return nil, err
	}
	wire := runtimeManifestWire{
		Schema: norm.Schema, Version: norm.Version, T3Version: norm.T3Version,
	}
	if norm.FeaturesKnown {
		features := norm.Features
		wire.Features = &features
	}
	if norm.RuntimeAgentVersionKnown {
		wire.RuntimeAgentVersion = &norm.RuntimeAgentVersion
	}
	if norm.MinClientVersionKnown {
		wire.MinClientVersion = &norm.MinClientVersion
	}
	if norm.SettingsDefaultsDigestKnown {
		wire.SettingsDefaultsDigest = &norm.SettingsDefaultsDigest
	}
	if norm.VariantKnown {
		wire.Variant = &norm.Variant
	}
	if norm.CLIOrderKnown {
		order := norm.CLIOrder
		if order == nil {
			order = []string{}
		}
		wire.CLIOrder = &order
	}
	if norm.T3V2MigrationsKnown {
		migrations := norm.T3V2Migrations
		if migrations == nil {
			migrations = []int{}
		}
		wire.T3V2Migrations = &migrations
	}
	if norm.ControlledAccessV2Known {
		value := norm.ControlledAccessV2
		wire.ControlledAccessV2 = &value
	}
	if norm.CLIsKnown {
		clis := norm.CLIs
		if clis == nil {
			clis = map[string]string{}
		}
		wire.CLIs = &clis
	}
	return json.Marshal(wire)
}

func (m *RuntimeManifest) UnmarshalJSON(raw []byte) error {
	fields, ok := UniqueJSONObject(raw, manifestFieldPattern)
	if !ok {
		return ErrInvalidRuntimeManifest
	}
	if clis := fields["clis"]; clis != nil {
		if _, ok := UniqueJSONObject(clis, nil); !ok {
			return fmt.Errorf("%w: invalid clis object", ErrInvalidRuntimeManifest)
		}
	}
	var wire runtimeManifestWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	for _, field := range []string{"t3_v2_migrations", "controlled_access_v2", "clis"} {
		marker := fields[field+"_known"]
		if marker == nil {
			continue
		}
		var known bool
		if json.Unmarshal(marker, &known) != nil {
			return fmt.Errorf("%w: invalid %s_known", ErrInvalidRuntimeManifest, field)
		}
		if field == "clis" && known && wire.CLIs == nil {
			wire.CLIs = &map[string]string{}
			continue
		}
		baseInventory := field == "clis" && wire.Variant != nil && variantIsBase(*wire.Variant)
		if known != (fields[field] != nil || baseInventory) {
			return fmt.Errorf("%w: contradictory %s_known", ErrInvalidRuntimeManifest, field)
		}
	}
	*m = RuntimeManifest{
		Schema: wire.Schema, Version: wire.Version, T3Version: wire.T3Version,
		RuntimeAgentVersionKnown:    hasRuntimeManifestField(fields, "runtime_agent_version"),
		MinClientVersionKnown:       hasRuntimeManifestField(fields, "min_client_version"),
		SettingsDefaultsDigestKnown: hasRuntimeManifestField(fields, "settings_defaults_digest"),
		VariantKnown:                hasRuntimeManifestField(fields, "variant"),
		CLIOrderKnown:               hasRuntimeManifestField(fields, "cli_order"),
		FeaturesKnown:               hasRuntimeManifestField(fields, "features"),
		T3V2MigrationsKnown:         hasRuntimeManifestField(fields, "t3_v2_migrations"),
		ControlledAccessV2Known:     hasRuntimeManifestField(fields, "controlled_access_v2"),
		CLIsKnown:                   wire.CLIs != nil,
	}
	if wire.Features != nil {
		m.Features = *wire.Features
	}
	if wire.RuntimeAgentVersion != nil {
		m.RuntimeAgentVersion = *wire.RuntimeAgentVersion
	}
	if wire.MinClientVersion != nil {
		m.MinClientVersion = *wire.MinClientVersion
	}
	if wire.SettingsDefaultsDigest != nil {
		m.SettingsDefaultsDigest = *wire.SettingsDefaultsDigest
	}
	if wire.Variant != nil {
		m.Variant = *wire.Variant
	}
	if wire.CLIOrder != nil {
		m.CLIOrder = *wire.CLIOrder
	}
	if wire.T3V2Migrations != nil {
		m.T3V2Migrations = *wire.T3V2Migrations
	}
	for _, key := range []string{"schema", "version", "t3_version", "runtime_agent_version", "min_client_version", "settings_defaults_digest", "variant", "cli_order", "features", "t3_v2_migrations", "controlled_access_v2", "clis", "t3_v2_migrations_known", "controlled_access_v2_known", "clis_known"} {
		if value, ok := fields[key]; ok && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("%w: %s cannot be null", ErrInvalidRuntimeManifest, key)
		}
	}
	if wire.ControlledAccessV2 != nil {
		m.ControlledAccessV2 = *wire.ControlledAccessV2
	}
	if wire.CLIs != nil {
		m.CLIs = *wire.CLIs
	}
	return nil
}

func hasRuntimeManifestField(fields map[string]json.RawMessage, key string) bool {
	_, ok := fields[key]
	return ok
}

func (m *RuntimeManifest) ImageCLIInventory() map[string]string {
	if m == nil {
		return nil
	}
	if m.CLIs == nil && (m.CLIsKnown || m.Variant == RuntimeVariantBase) {
		return map[string]string{}
	}
	return m.CLIs
}

func RuntimeCLIOrderMatches(order []string, clis map[string]string) bool {
	if len(order) != len(clis) {
		return false
	}
	remaining := maps.Clone(clis)
	for _, key := range order {
		delete(remaining, key)
	}
	return len(remaining) == 0
}

func (m RuntimeManifest) Normalize() (RuntimeManifest, error) {
	if m.Schema != RuntimeManifestSchema {
		return RuntimeManifest{}, fmt.Errorf("%w: %d", ErrUnsupportedRuntimeManifestSchema, m.Schema)
	}
	version := strings.TrimSpace(m.Version)
	if strings.EqualFold(version, "latest") {
		return RuntimeManifest{}, fmt.Errorf("%w: version cannot be latest", ErrInvalidRuntimeManifest)
	}
	if err := ValidateVersion(version); err != nil {
		return RuntimeManifest{}, fmt.Errorf("%w: version: %w", ErrInvalidRuntimeManifest, err)
	}
	t3Version := strings.TrimSpace(m.T3Version)
	if err := ValidateVersion(t3Version); err != nil {
		return RuntimeManifest{}, fmt.Errorf("%w: t3_version: %w", ErrInvalidRuntimeManifest, err)
	}
	runtimeAgentVersion := strings.TrimSpace(m.RuntimeAgentVersion)
	if runtimeAgentVersion != "" {
		if err := ValidateVersion(runtimeAgentVersion); err != nil {
			return RuntimeManifest{}, fmt.Errorf("%w: runtime_agent_version: %w", ErrInvalidRuntimeManifest, err)
		}
	}
	minClient := strings.TrimSpace(m.MinClientVersion)
	if minClient != "" {
		if err := ValidateVersion(minClient); err != nil {
			return RuntimeManifest{}, fmt.Errorf("%w: min_client_version: %w", ErrInvalidRuntimeManifest, err)
		}
	}
	settingsDigest, err := ValidateRuntimeSettingsDefaultsDigest(m.SettingsDefaultsDigest)
	if err != nil {
		return RuntimeManifest{}, err
	}
	migrations, err := NormalizeT3V2Migrations(m.T3V2Migrations)
	if err != nil {
		return RuntimeManifest{}, err
	}
	migrationsKnown := m.T3V2MigrationsKnown || m.T3V2Migrations != nil
	if len(m.Features) > MaxRuntimeManifestFeatures {
		return RuntimeManifest{}, fmt.Errorf("%w: too many features (%d)", ErrInvalidRuntimeManifest, len(m.Features))
	}
	features, err := NormalizeRuntimeFeatures(m.Features)
	if err != nil {
		return RuntimeManifest{}, fmt.Errorf("%w: features: %w", ErrInvalidRuntimeManifest, err)
	}
	slices.Sort(features)
	featuresKnown := m.FeaturesKnown || m.Features != nil
	if !featuresKnown {
		features = nil
	}
	if len(m.CLIs) > MaxRuntimeManifestCLIs {
		return RuntimeManifest{}, fmt.Errorf("%w: too many CLIs (%d)", ErrInvalidRuntimeManifest, len(m.CLIs))
	}
	clisKnown := m.CLIsKnown || m.CLIs != nil || variantIsBase(m.Variant)
	runtimeAgentKnown := m.RuntimeAgentVersionKnown || runtimeAgentVersion != ""
	minClientKnown := m.MinClientVersionKnown || minClient != ""
	settingsDigestKnown := m.SettingsDefaultsDigestKnown || settingsDigest != ""
	variant := strings.TrimSpace(m.Variant)
	variantKnown := m.VariantKnown || variant != ""
	cliOrderKnown := m.CLIOrderKnown || m.CLIOrder != nil
	var clis map[string]string
	if len(m.CLIs) > 0 {
		clis = make(map[string]string, len(m.CLIs))
		for rawKey, rawVer := range m.CLIs {
			key := strings.TrimSpace(rawKey)
			if !runtimeCLIKeyPattern.MatchString(key) {
				return RuntimeManifest{}, fmt.Errorf("%w: %q", ErrInvalidRuntimeCLIKey, rawKey)
			}
			if _, dup := clis[key]; dup {
				return RuntimeManifest{}, fmt.Errorf("%w: duplicate cli key %q", ErrInvalidRuntimeCLIKey, key)
			}
			ver := strings.TrimSpace(rawVer)
			if err := ValidateVersion(ver); err != nil {
				return RuntimeManifest{}, fmt.Errorf("%w: cli %q version: %w", ErrInvalidRuntimeManifest, key, err)
			}
			clis[key] = ver
		}
	}
	if variant != "" && !runtimeVariantKeyPattern.MatchString(variant) {
		return RuntimeManifest{}, fmt.Errorf("%w: invalid variant %q", ErrInvalidRuntimeManifest, m.Variant)
	}
	if len(m.CLIOrder) > MaxRuntimeManifestCLIs {
		return RuntimeManifest{}, fmt.Errorf("%w: too many cli_order entries (%d)", ErrInvalidRuntimeManifest, len(m.CLIOrder))
	}
	var cliOrder []string
	if len(m.CLIOrder) > 0 {
		seenOrder := make(map[string]bool, len(m.CLIOrder))
		cliOrder = make([]string, 0, len(m.CLIOrder))
		for _, rawKey := range m.CLIOrder {
			key := strings.TrimSpace(rawKey)
			if !runtimeCLIKeyPattern.MatchString(key) {
				return RuntimeManifest{}, fmt.Errorf("%w: %q", ErrInvalidRuntimeCLIKey, rawKey)
			}
			if seenOrder[key] {
				return RuntimeManifest{}, fmt.Errorf("%w: duplicate cli_order key %q", ErrInvalidRuntimeCLIKey, key)
			}
			seenOrder[key] = true
			cliOrder = append(cliOrder, key)
		}
	}
	if cliOrderKnown && clisKnown && !RuntimeCLIOrderMatches(cliOrder, clis) {
		return RuntimeManifest{}, ErrRuntimeManifestCLIIncomplete
	}
	if variant == RuntimeVariantBase && (len(clis) > 0 || len(cliOrder) > 0) {
		return RuntimeManifest{}, ErrRuntimeManifestCLIIncomplete
	}
	return RuntimeManifest{
		Schema:                      RuntimeManifestSchema,
		Version:                     version,
		T3Version:                   t3Version,
		RuntimeAgentVersion:         runtimeAgentVersion,
		RuntimeAgentVersionKnown:    runtimeAgentKnown,
		MinClientVersion:            minClient,
		MinClientVersionKnown:       minClientKnown,
		SettingsDefaultsDigest:      settingsDigest,
		SettingsDefaultsDigestKnown: settingsDigestKnown,
		T3V2Migrations:              migrations,
		T3V2MigrationsKnown:         migrationsKnown,
		ControlledAccessV2:          m.ControlledAccessV2,
		ControlledAccessV2Known:     m.ControlledAccessV2Known || m.ControlledAccessV2,
		Variant:                     variant,
		VariantKnown:                variantKnown,
		CLIOrder:                    cliOrder,
		CLIOrderKnown:               cliOrderKnown,
		Features:                    features,
		FeaturesKnown:               featuresKnown,
		CLIs:                        clis,
		CLIsKnown:                   clisKnown,
	}, nil
}

func (m RuntimeManifest) Clone() RuntimeManifest {
	out := m
	if m.T3V2Migrations != nil {
		out.T3V2Migrations = slices.Clone(m.T3V2Migrations)
	}
	if m.CLIOrder != nil {
		out.CLIOrder = slices.Clone(m.CLIOrder)
	}
	if m.Features != nil {
		out.Features = slices.Clone(m.Features)
	}
	if m.CLIs != nil {
		out.CLIs = maps.Clone(m.CLIs)
	}
	return out
}

func ParseRuntimeManifestJSON(raw []byte) (RuntimeManifest, error) {
	m, err := DecodeRuntimeManifestBase(raw)
	if err != nil {
		return RuntimeManifest{}, err
	}
	return m.Normalize()
}

func DecodeRuntimeManifestBase(raw []byte) (RuntimeManifest, error) {
	if len(raw) > MaxRuntimeManifestBytes {
		return RuntimeManifest{}, ErrRuntimeManifestTooLarge
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var m RuntimeManifest
	if err := dec.Decode(&m); err != nil {
		return RuntimeManifest{}, fmt.Errorf("%w: %w", ErrInvalidRuntimeManifest, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return RuntimeManifest{}, fmt.Errorf("%w: unexpected trailing JSON data", ErrInvalidRuntimeManifest)
	}
	return m, nil
}

func ParseRuntimeManifestLabels(labels map[string]string) (RuntimeManifest, error) {
	for k, v := range labels {
		if strings.HasPrefix(k, RuntimeLabelPrefix) && len(v) > MaxRuntimeLabelValueBytes {
			return RuntimeManifest{}, fmt.Errorf("%w: label %q exceeds max length", ErrInvalidRuntimeManifest, k)
		}
	}
	rawSchema, ok := labels[RuntimeLabelSchema]
	if !ok || strings.TrimSpace(rawSchema) == "" {
		return RuntimeManifest{}, fmt.Errorf("%w: missing %s", ErrUnsupportedRuntimeManifestSchema, RuntimeLabelSchema)
	}
	schema, err := strconv.Atoi(strings.TrimSpace(rawSchema))
	if err != nil {
		return RuntimeManifest{}, fmt.Errorf("%w: %q", ErrUnsupportedRuntimeManifestSchema, rawSchema)
	}
	var features []string
	_, featuresKnown := labels[RuntimeLabelFeatures]
	if rawFeatures := strings.TrimSpace(labels[RuntimeLabelFeatures]); rawFeatures != "" {
		for part := range strings.SplitSeq(rawFeatures, ",") {
			if p := strings.TrimSpace(part); p != "" {
				features = append(features, p)
			}
		}
	}
	var clis map[string]string
	for k, v := range labels {
		if !strings.HasPrefix(k, RuntimeLabelCLIPrefix) {
			continue
		}
		if clis == nil {
			clis = map[string]string{}
		}
		clis[strings.TrimPrefix(k, RuntimeLabelCLIPrefix)] = v
	}
	var cliOrder []string
	rawOrder, cliOrderKnown := labels[RuntimeLabelCLIOrder]
	if rawOrder = strings.TrimSpace(rawOrder); rawOrder != "" {
		for part := range strings.SplitSeq(rawOrder, ",") {
			if p := strings.TrimSpace(part); p != "" {
				cliOrder = append(cliOrder, p)
			}
		}
	}
	var migrations []int
	rawMigrationLabel, migrationValuePresent := labels[RuntimeLabelT3V2Migrations]
	migrationsKnown := migrationValuePresent
	if rawKnown, ok := labels[RuntimeLabelT3V2MigrationsKnown]; ok {
		known, parseErr := strconv.ParseBool(strings.TrimSpace(rawKnown))
		if parseErr != nil {
			return RuntimeManifest{}, fmt.Errorf("%w: t3_v2_migrations_known %q: %w", ErrInvalidRuntimeManifest, rawKnown, parseErr)
		}
		if known != migrationValuePresent {
			return RuntimeManifest{}, fmt.Errorf("%w: t3_v2_migrations_known contradicts t3_v2_migrations", ErrInvalidRuntimeManifest)
		}
	}
	if rawMigs := strings.TrimSpace(rawMigrationLabel); rawMigs != "" {
		if strings.HasPrefix(rawMigs, "[") {
			if err := json.Unmarshal([]byte(rawMigs), &migrations); err != nil {
				return RuntimeManifest{}, fmt.Errorf("%w: t3_v2_migrations: %w", ErrInvalidRuntimeManifest, err)
			}
		} else {
			for part := range strings.SplitSeq(rawMigs, ",") {
				p := strings.TrimSpace(part)
				if p == "" {
					continue
				}
				id, convErr := strconv.Atoi(p)
				if convErr != nil {
					return RuntimeManifest{}, fmt.Errorf("%w: t3_v2_migrations %q: %w", ErrInvalidRuntimeManifest, p, convErr)
				}
				migrations = append(migrations, id)
			}
		}
	}
	var controlledAccessV2 bool
	rawCA2, controlledValuePresent := labels[RuntimeLabelControlledAccessV2]
	controlledKnown := controlledValuePresent
	if rawKnown, ok := labels[RuntimeLabelControlledAccessV2Known]; ok {
		known, parseErr := strconv.ParseBool(strings.TrimSpace(rawKnown))
		if parseErr != nil {
			return RuntimeManifest{}, fmt.Errorf("%w: controlled_access_v2_known %q: %w", ErrInvalidRuntimeManifest, rawKnown, parseErr)
		}
		if known != controlledValuePresent {
			return RuntimeManifest{}, fmt.Errorf("%w: controlled_access_v2_known contradicts controlled_access_v2", ErrInvalidRuntimeManifest)
		}
	}
	if controlledKnown {
		rawCA2 = strings.TrimSpace(rawCA2)
		b, parseErr := strconv.ParseBool(rawCA2)
		if parseErr != nil {
			return RuntimeManifest{}, fmt.Errorf("%w: controlled_access_v2 %q: %w", ErrInvalidRuntimeManifest, rawCA2, parseErr)
		}
		controlledAccessV2 = b
	}
	clisKnown := variantIsBase(labels[RuntimeLabelVariant]) || len(clis) > 0
	if rawKnown, ok := labels[RuntimeLabelCLIsKnown]; ok {
		known, parseErr := strconv.ParseBool(strings.TrimSpace(rawKnown))
		if parseErr != nil {
			return RuntimeManifest{}, fmt.Errorf("%w: clis_known %q: %w", ErrInvalidRuntimeManifest, rawKnown, parseErr)
		}
		if !known && clisKnown {
			return RuntimeManifest{}, fmt.Errorf("%w: clis_known contradicts CLI labels", ErrInvalidRuntimeManifest)
		}
		clisKnown = known
	}
	_, runtimeAgentKnown := labels[RuntimeLabelRuntimeAgentVersion]
	_, minClientKnown := labels[RuntimeLabelMinClientVersion]
	_, settingsDigestKnown := labels[RuntimeLabelSettingsDefaultsDigest]
	_, variantKnown := labels[RuntimeLabelVariant]
	return (RuntimeManifest{
		Schema:                      schema,
		Version:                     labels[RuntimeLabelVersion],
		T3Version:                   labels[RuntimeLabelT3Version],
		RuntimeAgentVersion:         labels[RuntimeLabelRuntimeAgentVersion],
		RuntimeAgentVersionKnown:    runtimeAgentKnown,
		MinClientVersion:            labels[RuntimeLabelMinClientVersion],
		MinClientVersionKnown:       minClientKnown,
		SettingsDefaultsDigest:      labels[RuntimeLabelSettingsDefaultsDigest],
		SettingsDefaultsDigestKnown: settingsDigestKnown,
		T3V2Migrations:              migrations,
		T3V2MigrationsKnown:         migrationsKnown,
		ControlledAccessV2:          controlledAccessV2,
		ControlledAccessV2Known:     controlledKnown,
		Variant:                     labels[RuntimeLabelVariant],
		VariantKnown:                variantKnown,
		CLIOrder:                    cliOrder,
		CLIOrderKnown:               cliOrderKnown,
		Features:                    features,
		FeaturesKnown:               featuresKnown,
		CLIs:                        clis,
		CLIsKnown:                   clisKnown,
	}).Normalize()
}

func variantIsBase(raw string) bool { return strings.TrimSpace(raw) == RuntimeVariantBase }

func (m RuntimeManifest) Labels() (map[string]string, error) {
	norm, err := m.Normalize()
	if err != nil {
		return nil, err
	}
	out := map[string]string{
		RuntimeLabelSchema:    strconv.Itoa(norm.Schema),
		RuntimeLabelVersion:   norm.Version,
		RuntimeLabelT3Version: norm.T3Version,
	}
	if norm.FeaturesKnown {
		out[RuntimeLabelFeatures] = strings.Join(norm.Features, ",")
	}
	if norm.RuntimeAgentVersionKnown {
		out[RuntimeLabelRuntimeAgentVersion] = norm.RuntimeAgentVersion
	}
	if norm.MinClientVersionKnown {
		out[RuntimeLabelMinClientVersion] = norm.MinClientVersion
	}
	if norm.SettingsDefaultsDigestKnown {
		out[RuntimeLabelSettingsDefaultsDigest] = norm.SettingsDefaultsDigest
	}
	if norm.T3V2MigrationsKnown {
		parts := make([]string, len(norm.T3V2Migrations))
		for i, id := range norm.T3V2Migrations {
			parts[i] = strconv.Itoa(id)
		}
		out[RuntimeLabelT3V2Migrations] = strings.Join(parts, ",")
	}
	out[RuntimeLabelT3V2MigrationsKnown] = strconv.FormatBool(norm.T3V2MigrationsKnown)
	if norm.ControlledAccessV2Known {
		out[RuntimeLabelControlledAccessV2] = strconv.FormatBool(norm.ControlledAccessV2)
	}
	out[RuntimeLabelControlledAccessV2Known] = strconv.FormatBool(norm.ControlledAccessV2Known)
	if norm.VariantKnown {
		out[RuntimeLabelVariant] = norm.Variant
	}
	if norm.CLIOrderKnown {
		out[RuntimeLabelCLIOrder] = strings.Join(norm.CLIOrder, ",")
	}
	if norm.CLIsKnown {
		out[RuntimeLabelCLIsKnown] = "true"
	}
	for k, v := range norm.CLIs {
		out[RuntimeLabelCLIPrefix+k] = v
	}
	return out, nil
}
