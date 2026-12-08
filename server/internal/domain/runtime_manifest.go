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

	RuntimeLabelPrefix           = "io.opengent.runtime."
	RuntimeLabelSchema           = RuntimeLabelPrefix + "schema"
	RuntimeLabelVersion          = RuntimeLabelPrefix + "version"
	RuntimeLabelT3Version        = RuntimeLabelPrefix + "t3_version"
	RuntimeLabelMinClientVersion = RuntimeLabelPrefix + "min_client_version"
	RuntimeLabelFeatures         = RuntimeLabelPrefix + "features"
	RuntimeLabelCLIPrefix        = RuntimeLabelPrefix + "cli."

	MaxRuntimeManifestBytes    = 64 << 10
	MaxRuntimeManifestFeatures = 32
	MaxRuntimeManifestCLIs     = 64
	MaxRuntimeLabelValueBytes  = 4096
)

var (
	ErrUnsupportedRuntimeManifestSchema = errors.New("unsupported runtime manifest schema")
	ErrInvalidRuntimeManifest           = errors.New("invalid runtime manifest")
	ErrInvalidRuntimeCLIKey             = errors.New("invalid runtime CLI key")
	ErrRuntimeManifestTooLarge          = errors.New("runtime manifest exceeds size limit")
)

var runtimeCLIKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// RuntimeManifest 描述 Runtime 镜像内置版本、支持的能力与预装 CLI（D-131）。
// 镜像中同时以 OCI Labels 与只读文件 /opt/opengent/runtime.json 携带，二者语义等价。
type RuntimeManifest struct {
	Schema           int               `json:"schema"`
	Version          string            `json:"version"`
	T3Version        string            `json:"t3_version"`
	MinClientVersion string            `json:"min_client_version,omitempty"`
	Features         []string          `json:"features"`
	CLIs             map[string]string `json:"clis,omitempty"`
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
	minClient := strings.TrimSpace(m.MinClientVersion)
	if minClient != "" {
		if err := ValidateVersion(minClient); err != nil {
			return RuntimeManifest{}, fmt.Errorf("%w: min_client_version: %w", ErrInvalidRuntimeManifest, err)
		}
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
	return RuntimeManifest{
		Schema:           RuntimeManifestSchema,
		Version:          version,
		T3Version:        t3Version,
		MinClientVersion: minClient,
		Features:         features,
		CLIs:             clis,
	}, nil
}

func (m RuntimeManifest) Clone() RuntimeManifest {
	out := m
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
	return (RuntimeManifest{
		Schema:           schema,
		Version:          labels[RuntimeLabelVersion],
		T3Version:        labels[RuntimeLabelT3Version],
		MinClientVersion: labels[RuntimeLabelMinClientVersion],
		Features:         features,
		CLIs:             clis,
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
	if norm.MinClientVersion != "" {
		out[RuntimeLabelMinClientVersion] = norm.MinClientVersion
	}
	for k, v := range norm.CLIs {
		out[RuntimeLabelCLIPrefix+k] = v
	}
	return out, nil
}
