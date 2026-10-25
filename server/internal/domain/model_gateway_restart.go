package domain

import (
	"errors"
	"fmt"
	"time"
)

// 网关专用模式下运行中实例的模型变更需要重启才能生效时的处理（`用户待确认下.md` 第 219、220、239 项，D-083 / D-084 规则：确认的
// 做法为默认）。从 pending 变为有模型（第一次发布路由组）与协议增减都要改 T3 的进程环境，Runtime Agent 返回 restart_required。
const (
	// ModelRestartOnNextStart：只记日志，下一次启动类操作生效，不通知成员（默认）。
	ModelRestartOnNextStart = "on_next_start"
	// ModelRestartWarn：给实例所有者发一次实例警告 model_restart_required。
	ModelRestartWarn = "warn"
	// ModelRestartIdleRestart：实例空闲时由平台重启（与 when_idle 发布相同的空闲判断）。
	ModelRestartIdleRestart = "idle_restart"
)

// ErrInvalidModelRestartSwitch 是 model_gateway_restart_changes 的校验错误。
var ErrInvalidModelRestartSwitch = errors.New("invalid model gateway restart setting")

// ModelRestartSwitches 是租户安全策略中模型变更需要重启时的可选行为。零值表示默认值（旧版本保存的策略没有这个键）。
type ModelRestartSwitches struct {
	// ModelGatewayRestartChanges 是 on_next_start（默认）、warn 或 idle_restart。
	ModelGatewayRestartChanges string `json:"model_gateway_restart_changes"`
}

// DefaultModelRestartSwitches 是未设置时的取值：与开关出现之前的行为相同。
func DefaultModelRestartSwitches() ModelRestartSwitches {
	return ModelRestartSwitches{ModelGatewayRestartChanges: ModelRestartOnNextStart}
}

// lenient 规范化已保存的取值：缺少或不认识的取值取默认值（只记日志，不打扰成员）。
func (m ModelRestartSwitches) lenient() ModelRestartSwitches {
	switch m.ModelGatewayRestartChanges {
	case ModelRestartWarn, ModelRestartIdleRestart:
	default:
		m.ModelGatewayRestartChanges = ModelRestartOnNextStart
	}
	return m
}

// Validate 校验 API 输入（空值表示默认值）。
func (m ModelRestartSwitches) Validate() error {
	switch m.ModelGatewayRestartChanges {
	case "", ModelRestartOnNextStart, ModelRestartWarn, ModelRestartIdleRestart:
		return nil
	}
	return fmt.Errorf("%w: model_gateway_restart_changes must be on_next_start, warn or idle_restart", ErrInvalidModelRestartSwitch)
}

// RestartChanges 返回规范化后的取值。
func (m ModelRestartSwitches) RestartChanges() string { return m.lenient().ModelGatewayRestartChanges }

// ApplyModelRemovals 报告运行中实例是否立即去掉被移除协议的模型（第 239 项）：只在取值不是默认值时。
func (m ModelRestartSwitches) ApplyModelRemovals() bool {
	return m.RestartChanges() != ModelRestartOnNextStart
}

// ModelPlatformRestartInterval 是 idle_restart 下平台为模型变更重启同一实例的最短间隔（第 327 项）：间隔内 Runtime Agent 仍报告
// 需要重启（例如较旧的 Runtime 的启动配置与推送的模型列表始终不一致）时不再重启，改为按 warn 提醒所有者一次。
const ModelPlatformRestartInterval = 24 * time.Hour

// ModelPlatformRestartAllowed 报告平台现在能否为模型变更重启实例：从未重启过，或上一次（last）距 now 已满
// ModelPlatformRestartInterval。
func ModelPlatformRestartAllowed(last *time.Time, now time.Time) bool {
	return last == nil || !now.Before(last.Add(ModelPlatformRestartInterval))
}
