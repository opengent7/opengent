package domain

import (
	"math/big"
	"strings"
)

const (
	ReconcileScopeBackendUser  = "backend_user"
	ReconcileScopeCurrentToken = "current_token"
)

const (
	ReconcileNoteQuotaPerUnitUnavailable = "quota_per_unit_unavailable"
	ReconcileNoteRotatedTokensMissing    = "rotated_tokens_missing"
)

type ConnectionManagementOptions struct {
	ReconcileQuotaPerUnit     bool
	ReconcileScope            string
	RotationDeleteOriginalKey bool
}

func DefaultConnectionManagementOptions() ConnectionManagementOptions {
	return ConnectionManagementOptions{ReconcileScope: ReconcileScopeBackendUser, RotationDeleteOriginalKey: true}
}

func ValidateConnectionManagementOptions(kind, pluginKey string, o ConnectionManagementOptions) error {
	def := DefaultConnectionManagementOptions()
	switch {
	case o.ReconcileScope != ReconcileScopeBackendUser && o.ReconcileScope != ReconcileScopeCurrentToken:
		return gatewayErr("reconcile_scope", "must be backend_user or current_token")
	case o.ReconcileScope != def.ReconcileScope && pluginKey != GatewayPluginNewAPI:
		return gatewayErr("reconcile_scope", "applies to New API connections only")
	case o.ReconcileQuotaPerUnit != def.ReconcileQuotaPerUnit && pluginKey != GatewayPluginNewAPI:
		return gatewayErr("reconcile_quota_per_unit", "applies to New API connections only")
	case o.RotationDeleteOriginalKey != def.RotationDeleteOriginalKey && kind != GatewayKindExternal:
		return gatewayErr("rotation_delete_original_key", "applies to external connections only")
	}
	return nil
}

func QuotaToUSD(quota, quotaPerUnit string) string {
	q, ok := new(big.Rat).SetString(strings.TrimSpace(quota))
	if quota == "" || !ok {
		return ""
	}
	u, ok := ValidQuotaPerUnit(quotaPerUnit)
	if !ok {
		return ""
	}
	return FormatDecimal(new(big.Rat).Quo(q, u), LLMCostScale)
}

func ValidQuotaPerUnit(v string) (*big.Rat, bool) {
	u, ok := new(big.Rat).SetString(strings.TrimSpace(v))
	if v == "" || !ok || u.Sign() <= 0 {
		return nil, false
	}
	return u, true
}
