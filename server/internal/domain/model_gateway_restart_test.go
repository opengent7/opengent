package domain

import (
	"errors"
	"testing"
	"time"
)

func TestModelRestartSwitches(t *testing.T) {
	for _, tc := range []struct {
		raw          string
		want         string
		applyRemoval bool
	}{
		{`{}`, ModelRestartOnNextStart, false},
		{`{"model_gateway_restart_changes":"on_next_start"}`, ModelRestartOnNextStart, false},
		{`{"model_gateway_restart_changes":"warn"}`, ModelRestartWarn, true},
		{`{"model_gateway_restart_changes":"idle_restart"}`, ModelRestartIdleRestart, true},
		// an unknown stored value falls back to the default (log only)
		{`{"model_gateway_restart_changes":"bogus"}`, ModelRestartOnNextStart, false},
	} {
		p, err := ParseSecurityPolicy([]byte(tc.raw))
		if err != nil {
			t.Fatalf("parse %s: %v", tc.raw, err)
		}
		if got := p.RestartChanges(); got != tc.want {
			t.Errorf("%s: restart changes = %q, want %q", tc.raw, got, tc.want)
		}
		if got := p.ApplyModelRemovals(); got != tc.applyRemoval {
			t.Errorf("%s: apply removals = %v, want %v", tc.raw, got, tc.applyRemoval)
		}
	}
	for _, v := range []string{"", ModelRestartOnNextStart, ModelRestartWarn, ModelRestartIdleRestart} {
		if err := (ModelRestartSwitches{ModelGatewayRestartChanges: v}).Validate(); err != nil {
			t.Errorf("%q must be valid: %v", v, err)
		}
	}
	if err := (ModelRestartSwitches{ModelGatewayRestartChanges: "always"}).Validate(); !errors.Is(err, ErrInvalidModelRestartSwitch) {
		t.Errorf("unknown value: %v", err)
	}
	if DefaultSecurityPolicy().RestartChanges() != ModelRestartOnNextStart {
		t.Error("the default policy must keep on_next_start")
	}
}

func TestModelPlatformRestartAllowed(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	for _, tc := range []struct {
		name string
		last *time.Time
		want bool
	}{
		{"never restarted", nil, true},
		{"restarted a minute ago", at(time.Minute), false},
		{"restarted 23h59m ago", at(ModelPlatformRestartInterval - time.Minute), false},
		{"restarted exactly 24h ago", at(ModelPlatformRestartInterval), true},
		{"restarted two days ago", at(48 * time.Hour), true},
	} {
		if got := ModelPlatformRestartAllowed(tc.last, now); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
