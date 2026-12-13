package domain

import (
	"errors"
	"reflect"
	"testing"
)

func TestRuntimeRegistrationSettingsDefaultsAndParse(t *testing.T) {
	def := DefaultRuntimeRegistrationSettings()
	if !def.AutoVerifyOnRegister || def.AutoPromote != RuntimeAutoPromoteManual || !reflect.DeepEqual(def.PromotionRequires, []string{RuntimeGateSelfCheck, RuntimeGateB}) {
		t.Fatalf("unexpected defaults: %+v", def)
	}
	parsed, err := ParseRuntimeRegistrationSettings([]byte(`{}`))
	if err != nil {
		t.Fatalf("parse empty: %v", err)
	}
	if !reflect.DeepEqual(parsed, def) {
		t.Fatalf("parsed empty = %+v, want %+v", parsed, def)
	}
	parsedFalse, err := ParseRuntimeRegistrationSettings([]byte(`{"auto_verify_on_register":false,"auto_promote":"on_verified","promotion_requires":["selfcheck"]}`))
	if err != nil {
		t.Fatalf("parse explicit false: %v", err)
	}
	if parsedFalse.AutoVerifyOnRegister || parsedFalse.AutoPromote != RuntimeAutoPromoteOnVerified || !reflect.DeepEqual(parsedFalse.PromotionRequires, []string{RuntimeGateSelfCheck}) {
		t.Fatalf("unexpected parsed explicit: %+v", parsedFalse)
	}
	// Lenient read falls back to manual on unknown persisted enum.
	lenient, err := ParseRuntimeRegistrationSettings([]byte(`{"auto_promote":"future_mode"}`))
	if err != nil {
		t.Fatalf("parse lenient: %v", err)
	}
	if lenient.AutoPromote != RuntimeAutoPromoteManual {
		t.Fatalf("lenient auto_promote = %q, want manual", lenient.AutoPromote)
	}
}

func TestEvaluateRuntimePromotionGatesUnifiedMatrix(t *testing.T) {
	cases := []struct {
		name     string
		cov      *RuntimeVerificationCoverage
		legacy   string
		required []string
		wantOK   bool
	}{
		{"historical D-070 passed satisfies [selfcheck]", nil, "passed", []string{RuntimeGateSelfCheck}, true},
		{"historical D-070 passed fails [selfcheck, gate_b]", nil, "passed", []string{RuntimeGateSelfCheck, RuntimeGateB}, false},
		{"gate_b not_run satisfies [selfcheck]", &RuntimeVerificationCoverage{SelfCheck: GateCoveragePassed, GateB: GateCoverageNotRun}, "passed", []string{RuntimeGateSelfCheck}, true},
		{"gate_b not_run NEVER satisfies [selfcheck, gate_b]", &RuntimeVerificationCoverage{SelfCheck: GateCoveragePassed, GateB: GateCoverageNotRun}, "passed", []string{RuntimeGateSelfCheck, RuntimeGateB}, false},
		{"gate_b blocked NEVER satisfies [selfcheck, gate_b]", &RuntimeVerificationCoverage{SelfCheck: GateCoveragePassed, GateB: GateCoverageBlocked}, "passed", []string{RuntimeGateSelfCheck, RuntimeGateB}, false},
		{"gate_b failed keeps [selfcheck] compat while visible", &RuntimeVerificationCoverage{SelfCheck: GateCoveragePassed, GateB: GateCoverageFailed}, "passed", []string{RuntimeGateSelfCheck}, true},
		{"both passed satisfies [selfcheck, gate_b]", &RuntimeVerificationCoverage{SelfCheck: GateCoveragePassed, GateB: GateCoveragePassed}, "passed", []string{RuntimeGateSelfCheck, RuntimeGateB}, true},
		{"default required (nil) blocks gate_b=not_run", &RuntimeVerificationCoverage{SelfCheck: GateCoveragePassed, GateB: GateCoverageNotRun}, "passed", nil, false},
		{"default required (nil) blocks gate_b=blocked", &RuntimeVerificationCoverage{SelfCheck: GateCoveragePassed, GateB: GateCoverageBlocked}, "passed", nil, false},
		{"default required (nil) passes when selfcheck and gate_b both pass", &RuntimeVerificationCoverage{SelfCheck: GateCoveragePassed, GateB: GateCoveragePassed}, "passed", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, reason := EvaluateRuntimePromotionGates(tc.cov, tc.legacy, tc.required)
			if ok != tc.wantOK {
				t.Fatalf("EvaluateRuntimePromotionGates = (%v, %q), want %v", ok, reason, tc.wantOK)
			}
		})
	}
}

func TestRuntimeRegistrationSettingsUpdateValidate(t *testing.T) {
	cur := DefaultRuntimeRegistrationSettings()
	bad := "auto"
	next := (RuntimeRegistrationSettingsUpdate{AutoPromote: &bad}).Apply(cur)
	if err := next.Validate(); !errors.Is(err, ErrInvalidRuntimeAutoPromote) {
		t.Fatalf("Validate() = %v, want %v", err, ErrInvalidRuntimeAutoPromote)
	}
	okMode := RuntimeAutoPromoteOnVerified
	okVerify := false
	next = (RuntimeRegistrationSettingsUpdate{AutoVerifyOnRegister: &okVerify, AutoPromote: &okMode}).Apply(cur)
	if err := next.Validate(); err != nil {
		t.Fatalf("Validate() unexpected error: %v", err)
	}
	if next.AutoVerifyOnRegister || next.AutoPromote != RuntimeAutoPromoteOnVerified {
		t.Fatalf("unexpected next: %+v", next)
	}
}
