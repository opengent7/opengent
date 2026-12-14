package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	RouteGroupManagedManual = "manual"
	RouteGroupManagedAuto   = "auto"

	DefaultAutoGroupMinProviders = 2
	MaxAutoGroupMinProviders     = 20
)

var (
	ErrInvalidDefaultModels     = errors.New("invalid model_gateway_default_models")
	ErrInvalidAutoGroupMinProvs = errors.New("model_gateway_auto_group_min_providers must be between 1 and 20")
	ErrInvalidAutoGroupStrategy = errors.New("model_gateway_auto_group_strategy must be a non-manual route strategy")
	ErrInvalidRouteManagedMode  = errors.New("managed_mode must be manual or auto")
	autoGroupAllowedStrategies  = []string{
		RouteStrategyOrder,
		RouteStrategySmart,
		RouteStrategyWeighted,
		RouteStrategyRotate,
		RouteStrategyLeastUsed,
		RouteStrategyPace,
		RouteStrategyPaceDrain,
		RouteStrategyFastest,
		RouteStrategyCheapest,
		RouteStrategyFreeFirst,
		RouteStrategyFreeExpiring,
		RouteStrategyFreeCheapest,
		RouteStrategySmallContextFirst,
		RouteStrategyDrain,
	}
)

// ModelGatewayDefaultModels maps agent protocol lanes to preferred model slugs.
// Anthropic -> ClaudeCode, Responses -> Codex, Chat -> ACP.
type ModelGatewayDefaultModels struct {
	ClaudeCode string `json:"claude_code,omitempty"`
	Codex      string `json:"codex,omitempty"`
	ACP        string `json:"acp,omitempty"`
}

func ParseModelGatewayDefaultModels(raw []byte) (ModelGatewayDefaultModels, error) {
	var out ModelGatewayDefaultModels
	if len(raw) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("parse model_gateway_defaults: %w", err)
	}
	return out, nil
}

func (m ModelGatewayDefaultModels) IsEmpty() bool {
	return m.ClaudeCode == "" && m.Codex == "" && m.ACP == ""
}

func (m ModelGatewayDefaultModels) NormalizeAndValidate() (ModelGatewayDefaultModels, error) {
	norm := func(field, v string) (string, error) {
		v = strings.TrimSpace(v)
		if v == "" {
			return "", nil
		}
		slug, err := NormalizeModelSlug(v)
		if err != nil {
			return "", gatewayErr(field, err.Error())
		}
		return slug, nil
	}
	var err error
	if m.ClaudeCode, err = norm("claude_code", m.ClaudeCode); err != nil {
		return m, err
	}
	if m.Codex, err = norm("codex", m.Codex); err != nil {
		return m, err
	}
	if m.ACP, err = norm("acp", m.ACP); err != nil {
		return m, err
	}
	return m, nil
}

func (m ModelGatewayDefaultModels) JSON() []byte {
	raw, _ := json.Marshal(m)
	return raw
}

// ForProtocol returns the preferred model slug for an instance gateway protocol lane.
func (m ModelGatewayDefaultModels) ForProtocol(protocol string) string {
	switch protocol {
	case GatewayProtocolAnthropic:
		return m.ClaudeCode
	case GatewayProtocolResponses:
		return m.Codex
	case GatewayProtocolChat:
		return m.ACP
	default:
		return ""
	}
}

// Merge overlays non-empty values from override on top of base (project > tenant).
func (m ModelGatewayDefaultModels) Overlay(override ModelGatewayDefaultModels) ModelGatewayDefaultModels {
	out := m
	if override.ClaudeCode != "" {
		out.ClaudeCode = override.ClaudeCode
	}
	if override.Codex != "" {
		out.Codex = override.Codex
	}
	if override.ACP != "" {
		out.ACP = override.ACP
	}
	return out
}

type ModelGatewayRoutingDefaults struct {
	ModelGatewayAutoGroups            bool                      `json:"model_gateway_auto_groups"`
	ModelGatewayAutoGroupMinProviders int                       `json:"model_gateway_auto_group_min_providers,omitempty"`
	ModelGatewayAutoGroupStrategy     string                    `json:"model_gateway_auto_group_strategy,omitempty"`
	ModelGatewayDefaultModels         ModelGatewayDefaultModels `json:"model_gateway_default_models,omitzero"`
}

func DefaultModelGatewayRoutingDefaults() ModelGatewayRoutingDefaults {
	return ModelGatewayRoutingDefaults{
		ModelGatewayAutoGroups:            false,
		ModelGatewayAutoGroupMinProviders: DefaultAutoGroupMinProviders,
		ModelGatewayAutoGroupStrategy:     RouteStrategyOrder,
	}
}

func (d ModelGatewayRoutingDefaults) lenient() ModelGatewayRoutingDefaults {
	if d.ModelGatewayAutoGroupMinProviders < 1 || d.ModelGatewayAutoGroupMinProviders > MaxAutoGroupMinProviders {
		d.ModelGatewayAutoGroupMinProviders = DefaultAutoGroupMinProviders
	}
	if !slices.Contains(autoGroupAllowedStrategies, d.ModelGatewayAutoGroupStrategy) {
		d.ModelGatewayAutoGroupStrategy = RouteStrategyOrder
	}
	return d
}

func (d ModelGatewayRoutingDefaults) Validate() error {
	if d.ModelGatewayAutoGroupMinProviders != 0 &&
		(d.ModelGatewayAutoGroupMinProviders < 1 || d.ModelGatewayAutoGroupMinProviders > MaxAutoGroupMinProviders) {
		return ErrInvalidAutoGroupMinProvs
	}
	if d.ModelGatewayAutoGroupStrategy != "" && !slices.Contains(autoGroupAllowedStrategies, d.ModelGatewayAutoGroupStrategy) {
		return ErrInvalidAutoGroupStrategy
	}
	if _, err := d.ModelGatewayDefaultModels.NormalizeAndValidate(); err != nil {
		return err
	}
	return nil
}

func ValidRouteManagedMode(mode string) bool {
	return mode == RouteGroupManagedManual || mode == RouteGroupManagedAuto
}
