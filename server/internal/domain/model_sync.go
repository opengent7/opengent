package domain

import "errors"

// 定期同步红线：不自动新增、不自动重启用，读取失败或列表截断时不做任何变更。

const (
	ModelSyncOff = "off"
	ModelSyncOn  = "on"
)

const (
	ModelSyncResultOK                 = "ok"
	ModelSyncResultGatewayUnavailable = "gateway_unavailable"
)

const CatalogDisabledUpstreamMissing = "upstream_missing"

const (
	ModelSyncSkipTruncated = "truncated"
	ModelSyncSkipEmpty     = "empty"
)

func ValidateModelSync(v string) error {
	if v != ModelSyncOff && v != ModelSyncOn {
		return gatewayErr("model_sync", "must be off or on")
	}
	return nil
}

var modelSyncFailures = map[string]bool{
	GatewayTestAuth: true, GatewayTestRateLimited: true, GatewayTestUpstreamHTTP: true, GatewayTestUpstreamUnreachable: true,
	GatewayTestTimeout: true, GatewayTestBadRequest: true, GatewayTestUnsupported: true, GatewayTestUnhealthy: true,
	GatewayTestDisabled: true, GatewayTestNoCredential: true, GatewayTestNoAddress: true, GatewayTestPluginUnavailable: true,
	GatewayTestInternal: true, ModelSyncResultGatewayUnavailable: true,
}

// 未知分类归为 internal 以满足数据库枚举约束。
func ModelSyncResult(errorClass string) string {
	switch {
	case errorClass == "":
		return ModelSyncResultOK
	case modelSyncFailures[errorClass]:
		return errorClass
	default:
		return GatewayTestInternal
	}
}

type ModelSyncEntry struct {
	ID, BackendModel string
	Enabled          bool
	DisabledReason   string
}

type ModelSyncInput struct {
	Upstream       []string
	Truncated      bool
	ErrorClass     string
	AutoDisable    bool
	DisableOnEmpty bool
	Entries        []ModelSyncEntry
}

type ModelSyncPlan struct {
	Result     string
	Addable    []string
	Disable    []string
	Reappeared []string
	Skipped    string
}

func PlanModelSync(in ModelSyncInput) ModelSyncPlan {
	plan := ModelSyncPlan{Result: ModelSyncResult(in.ErrorClass)}
	if plan.Result != ModelSyncResultOK {
		return plan
	}
	plan.Addable = AddableModels(in.Upstream, entryModels(in.Entries))
	upstream := make(map[string]bool, len(in.Upstream))
	for _, id := range in.Upstream {
		upstream[id] = true
	}
	for _, e := range in.Entries {
		if !e.Enabled && e.DisabledReason == CatalogDisabledUpstreamMissing && upstream[e.BackendModel] {
			plan.Reappeared = append(plan.Reappeared, e.ID)
		}
	}
	if !in.AutoDisable {
		return plan
	}
	switch {
	case in.Truncated:
		plan.Skipped = ModelSyncSkipTruncated
		return plan
	case len(in.Upstream) == 0 && !in.DisableOnEmpty:
		plan.Skipped = ModelSyncSkipEmpty
		return plan
	}
	for _, e := range in.Entries {
		if e.Enabled && !upstream[e.BackendModel] {
			plan.Disable = append(plan.Disable, e.ID)
		}
	}
	return plan
}

func entryModels(entries []ModelSyncEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.BackendModel)
	}
	return out
}

func AddableModels(upstream, catalog []string) []string {
	have := make(map[string]bool, len(catalog))
	for _, m := range catalog {
		have[m] = true
	}
	var out []string
	for _, id := range upstream {
		if !have[id] {
			have[id] = true
			out = append(out, id)
		}
	}
	return out
}

type ModelSyncOptions struct {
	DisableOnEmptyList bool
	NotifyEmail        bool
}

var (
	ErrModelSyncNeedsAutoDisable = errors.New("requires auto_disable_missing to be enabled")
	ErrModelSyncMailDisabled     = errors.New("mail is not configured on this deployment")
)

func ResolveModelSyncOptions(autoDisable bool, cur ModelSyncOptions, disableOnEmpty, notifyEmail *bool, mailEnabled bool) (ModelSyncOptions, string, error) {
	out := cur
	if disableOnEmpty != nil {
		out.DisableOnEmptyList = *disableOnEmpty
	}
	if notifyEmail != nil {
		out.NotifyEmail = *notifyEmail
	}
	if !autoDisable {
		switch {
		case disableOnEmpty != nil && *disableOnEmpty:
			return cur, "disable_on_empty_list", ErrModelSyncNeedsAutoDisable
		case notifyEmail != nil && *notifyEmail:
			return cur, "notify_email", ErrModelSyncNeedsAutoDisable
		}
		return ModelSyncOptions{}, "", nil
	}
	if notifyEmail != nil && *notifyEmail && !mailEnabled {
		return cur, "notify_email", ErrModelSyncMailDisabled
	}
	return out, "", nil
}
