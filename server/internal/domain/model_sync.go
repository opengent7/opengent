package domain

import "errors"

// 模型目录的定期同步（产品决策 2026-10-23）：连接开启 model_sync 后，控制面按间隔经 Gateway 读取上游模型列表。同步不新增
// 目录条目（"从上游获取"保持手工确认），只计算"上游有、目录没有"的模型供管理员添加；连接开启 auto_disable_missing 时，把
// 上游列表中已没有的模型对应的目录条目自动停用。上游重新出现的模型不自动启用。读取失败时不改动任何条目。
//
// 产品负责人 2026-10-24（确认事项 47）：两处细节改为连接级开关，默认保持原行为——disable_on_empty_list（上游列表为空时也停用，
// 默认否）与 notify_email（自动停用时另发邮件，默认否；站内通知始终发送）。列表被截断时不停用，不可配置。

// 连接的定期同步开关。
const (
	// ModelSyncOff 表示模型目录自动同步已关闭。
	ModelSyncOff = "off"
	// ModelSyncOn 表示模型目录自动同步已开启。
	ModelSyncOn = "on"
)

// 同步结果：成功、Gateway 不可达，其余取连接测试的失败分类（GatewayTest*）。
const (
	// ModelSyncResultOK 表示本次模型目录同步正常完成。
	ModelSyncResultOK = "ok"
	// ModelSyncResultGatewayUnavailable 表示模型目录同步时 Gateway 不可用。
	ModelSyncResultGatewayUnavailable = "gateway_unavailable"
)

// CatalogDisabledUpstreamMissing 是目录条目因上游已没有该模型而被自动停用的原因。
const CatalogDisabledUpstreamMissing = "upstream_missing"

// 开启了自动停用、但本次没有停用的原因：上游列表被截断（不完整）或为空（更可能是后端配置问题，不应停用全部条目）。
const (
	// ModelSyncSkipTruncated 表示上游模型列表被截断，不能据此自动停用缺失模型。
	ModelSyncSkipTruncated = "truncated"
	// ModelSyncSkipEmpty 表示上游模型列表为空，不能据此自动停用缺失模型。
	ModelSyncSkipEmpty = "empty"
)

// ValidateModelSync 校验定期同步开关。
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

// ModelSyncResult 把一次读取的失败分类映射为同步结果：空为 ok，未知分类为 internal（数据库只接受已知取值）。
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

// ModelSyncEntry 是参与比对的目录条目。
type ModelSyncEntry struct {
	ID, BackendModel string
	Enabled          bool
	DisabledReason   string
}

// ModelSyncInput 是一次同步的输入：读取结果（失败时 ErrorClass 非空）、连接的自动停用开关与当前目录。
type ModelSyncInput struct {
	Upstream    []string
	Truncated   bool
	ErrorClass  string
	AutoDisable bool
	// DisableOnEmpty 是连接的 disable_on_empty_list：上游列表为空时也停用全部启用的条目。
	DisableOnEmpty bool
	Entries        []ModelSyncEntry
}

// ModelSyncPlan 是一次同步要做的事。
type ModelSyncPlan struct {
	Result string
	// Addable 是上游有、目录中没有对应 backend_model 的模型 ID（按上游顺序）。
	Addable []string
	// Disable 是要自动停用的条目 ID（仍启用、上游列表中已没有）。
	Disable []string
	// Reappeared 是此前因上游缺失被自动停用、现在上游重新出现的条目 ID：不自动启用，只提示管理员。
	Reappeared []string
	// Skipped 是开启了自动停用但本次没有停用的原因（ModelSyncSkip*）。
	Skipped string
}

// PlanModelSync 计算一次同步的结果。读取失败时什么都不改动（只有 Result）。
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

// AddableModels 返回 upstream 中不在 catalog 里的模型 ID（按上游顺序、去重）。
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

// ModelSyncOptions 是连接的两个模型同步细节开关（确认事项 47）。
type ModelSyncOptions struct {
	DisableOnEmptyList bool
	NotifyEmail        bool
}

// 模型同步细节开关的校验错误。
var (
	// ErrModelSyncNeedsAutoDisable 表示该同步选项需要先开启缺失模型自动停用。
	ErrModelSyncNeedsAutoDisable = errors.New("requires auto_disable_missing to be enabled")
	// ErrModelSyncMailDisabled 表示当前部署未配置同步通知所需的邮件服务。
	ErrModelSyncMailDisabled = errors.New("mail is not configured on this deployment")
)

// ResolveModelSyncOptions 合并请求与当前的开关并校验：两个开关只细化"上游下线自动停用"，自动停用关闭时一并关闭，此时显式
// 开启返回 ErrModelSyncNeedsAutoDisable；显式开启邮件而部署未配置邮件时返回 ErrModelSyncMailDisabled。返回出错的字段名。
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
