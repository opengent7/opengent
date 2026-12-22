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

	RuntimeLabelPrefix                 = "io.opengent.runtime."
	RuntimeLabelSchema                 = RuntimeLabelPrefix + "schema"
	RuntimeLabelVersion                = RuntimeLabelPrefix + "version"
	RuntimeLabelT3Version              = RuntimeLabelPrefix + "t3_version"
	RuntimeLabelRuntimeAgentVersion    = RuntimeLabelPrefix + "runtime_agent_version"
	RuntimeLabelMinClientVersion       = RuntimeLabelPrefix + "min_client_version"
	RuntimeLabelFeatures               = RuntimeLabelPrefix + "features"
	RuntimeLabelCLIPrefix              = RuntimeLabelPrefix + "cli."
	RuntimeLabelVariant                = RuntimeLabelPrefix + "variant"
	RuntimeLabelCLIOrder               = RuntimeLabelPrefix + "cli_order"
	RuntimeLabelSettingsDefaultsDigest = RuntimeLabelPrefix + "settings_defaults_digest"
	RuntimeLabelT3V2Migrations         = RuntimeLabelPrefix + "t3_v2_migrations"
	RuntimeLabelControlledAccessV2     = RuntimeLabelPrefix + "controlled_access_v2"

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
	ErrInvalidRuntimeCLIKey             = errors.New("invalid runtime CLI key")
	ErrRuntimeManifestTooLarge          = errors.New("runtime manifest exceeds size limit")
)

var (
	runtimeCLIKeyPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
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
	dec := json.NewDecoder(bytes.NewReader(raw))
	var f RuntimeCLIFragment
	if err := dec.Decode(&f); err != nil {
		return RuntimeCLIFragment{}, fmt.Errorf("%w: %w", ErrInvalidRuntimeManifest, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return RuntimeCLIFragment{}, fmt.Errorf("%w: unexpected trailing JSON data", ErrInvalidRuntimeManifest)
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
	if len(out.CLIOrder) == 0 && allOrdered {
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
	Schema                 int               `json:"schema"`
	Version                string            `json:"version"`
	T3Version              string            `json:"t3_version"`
	RuntimeAgentVersion    string            `json:"runtime_agent_version,omitempty"`
	MinClientVersion       string            `json:"min_client_version,omitempty"`
	SettingsDefaultsDigest string            `json:"settings_defaults_digest,omitempty"`
	T3V2Migrations         []int             `json:"t3_v2_migrations,omitempty"`
	ControlledAccessV2     bool              `json:"controlled_access_v2,omitempty"`
	Variant                string            `json:"variant,omitempty"`
	CLIOrder               []string          `json:"cli_order,omitempty"`
	Features               []string          `json:"features"`
	CLIs                   map[string]string `json:"clis,omitempty"`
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
	if len(m.Features) > MaxRuntimeManifestFeatures {
		return RuntimeManifest{}, fmt.Errorf("%w: too many features (%d)", ErrInvalidRuntimeManifest, len(m.Features))
	}
	features, err := NormalizeRuntimeFeatures(m.Features)
	if err != nil {
		return RuntimeManifest{}, fmt.Errorf("%w: features: %w", ErrInvalidRuntimeManifest, err)
	}
	slices.Sort(features)
	if features == nil {
		features = []string{}
	}
	if len(m.CLIs) > MaxRuntimeManifestCLIs {
		return RuntimeManifest{}, fmt.Errorf("%w: too many CLIs (%d)", ErrInvalidRuntimeManifest, len(m.CLIs))
	}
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
	variant := strings.TrimSpace(m.Variant)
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
	return RuntimeManifest{
		Schema:                 RuntimeManifestSchema,
		Version:                version,
		T3Version:              t3Version,
		RuntimeAgentVersion:    runtimeAgentVersion,
		MinClientVersion:       minClient,
		SettingsDefaultsDigest: settingsDigest,
		T3V2Migrations:         migrations,
		ControlledAccessV2:     m.ControlledAccessV2,
		Variant:                variant,
		CLIOrder:               cliOrder,
		Features:               features,
		CLIs:                   clis,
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
	return m.Normalize()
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
	if rawOrder := strings.TrimSpace(labels[RuntimeLabelCLIOrder]); rawOrder != "" {
		for part := range strings.SplitSeq(rawOrder, ",") {
			if p := strings.TrimSpace(part); p != "" {
				cliOrder = append(cliOrder, p)
			}
		}
	}
	var migrations []int
	if rawMigs := strings.TrimSpace(labels[RuntimeLabelT3V2Migrations]); rawMigs != "" {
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
	if rawCA2 := strings.TrimSpace(labels[RuntimeLabelControlledAccessV2]); rawCA2 != "" {
		b, parseErr := strconv.ParseBool(rawCA2)
		if parseErr != nil {
			return RuntimeManifest{}, fmt.Errorf("%w: controlled_access_v2 %q: %w", ErrInvalidRuntimeManifest, rawCA2, parseErr)
		}
		controlledAccessV2 = b
	}
	return (RuntimeManifest{
		Schema:                 schema,
		Version:                labels[RuntimeLabelVersion],
		T3Version:              labels[RuntimeLabelT3Version],
		RuntimeAgentVersion:    labels[RuntimeLabelRuntimeAgentVersion],
		MinClientVersion:       labels[RuntimeLabelMinClientVersion],
		SettingsDefaultsDigest: labels[RuntimeLabelSettingsDefaultsDigest],
		T3V2Migrations:         migrations,
		ControlledAccessV2:     controlledAccessV2,
		Variant:                labels[RuntimeLabelVariant],
		CLIOrder:               cliOrder,
		Features:               features,
		CLIs:                   clis,
	}).Normalize()
}

func (m RuntimeManifest) Labels() (map[string]string, error) {
	norm, err := m.Normalize()
	if err != nil {
		return nil, err
	}
	out := map[string]string{
		RuntimeLabelSchema:    strconv.Itoa(norm.Schema),
		RuntimeLabelVersion:   norm.Version,
		RuntimeLabelT3Version: norm.T3Version,
		RuntimeLabelFeatures:  strings.Join(norm.Features, ","),
	}
	if norm.RuntimeAgentVersion != "" {
		out[RuntimeLabelRuntimeAgentVersion] = norm.RuntimeAgentVersion
	}
	if norm.MinClientVersion != "" {
		out[RuntimeLabelMinClientVersion] = norm.MinClientVersion
	}
	if norm.SettingsDefaultsDigest != "" {
		out[RuntimeLabelSettingsDefaultsDigest] = norm.SettingsDefaultsDigest
	}
	if len(norm.T3V2Migrations) > 0 {
		parts := make([]string, len(norm.T3V2Migrations))
		for i, id := range norm.T3V2Migrations {
			parts[i] = strconv.Itoa(id)
		}
		out[RuntimeLabelT3V2Migrations] = strings.Join(parts, ",")
	}
	if norm.ControlledAccessV2 {
		out[RuntimeLabelControlledAccessV2] = "true"
	}
	if norm.Variant != "" {
		out[RuntimeLabelVariant] = norm.Variant
	}
	if len(norm.CLIOrder) > 0 {
		out[RuntimeLabelCLIOrder] = strings.Join(norm.CLIOrder, ",")
	}
	for k, v := range norm.CLIs {
		out[RuntimeLabelCLIPrefix+k] = v
	}
	return out, nil
}
