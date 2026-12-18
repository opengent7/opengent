package domain

import (
	"errors"
	"fmt"
	"time"
)

const (
	ModelRestartOnNextStart = "on_next_start"
	ModelRestartWarn        = "warn"
	ModelRestartIdleRestart = "idle_restart"
)

var ErrInvalidModelRestartSwitch = errors.New("invalid model gateway restart setting")

type ModelRestartSwitches struct {
	ModelGatewayRestartChanges string `json:"model_gateway_restart_changes"`
}

func DefaultModelRestartSwitches() ModelRestartSwitches {
	return ModelRestartSwitches{ModelGatewayRestartChanges: ModelRestartOnNextStart}
}

func (m ModelRestartSwitches) lenient() ModelRestartSwitches {
	switch m.ModelGatewayRestartChanges {
	case ModelRestartWarn, ModelRestartIdleRestart:
	default:
		m.ModelGatewayRestartChanges = ModelRestartOnNextStart
	}
	return m
}

func (m ModelRestartSwitches) Validate() error {
	switch m.ModelGatewayRestartChanges {
	case "", ModelRestartOnNextStart, ModelRestartWarn, ModelRestartIdleRestart:
		return nil
	}
	return fmt.Errorf("%w: model_gateway_restart_changes must be on_next_start, warn or idle_restart", ErrInvalidModelRestartSwitch)
}

func (m ModelRestartSwitches) RestartChanges() string { return m.lenient().ModelGatewayRestartChanges }

func (m ModelRestartSwitches) ApplyModelRemovals() bool {
	return m.RestartChanges() != ModelRestartOnNextStart
}

const ModelPlatformRestartInterval = 24 * time.Hour

func ModelPlatformRestartAllowed(last *time.Time, now time.Time) bool {
	return last == nil || !now.Before(last.Add(ModelPlatformRestartInterval))
}
