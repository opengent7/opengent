package domain

import (
	"errors"
	"testing"
)

func TestRuntimeRegistrationSettingsDefaultsAndParse(t *testing.T) {
	def := DefaultRuntimeRegistrationSettings()
	if !def.AutoVerifyOnRegister || def.AutoPromote != RuntimeAutoPromoteManual {
		t.Fatalf("unexpected defaults: %+v", def)
	}
	parsed, err := ParseRuntimeRegistrationSettings([]byte(`{}`))
	if err != nil {
		t.Fatalf("parse empty: %v", err)
	}
	if parsed != def {
		t.Fatalf("parsed empty = %+v, want %+v", parsed, def)
	}
	parsedFalse, err := ParseRuntimeRegistrationSettings([]byte(`{"auto_verify_on_register":false,"auto_promote":"on_verified"}`))
	if err != nil {
		t.Fatalf("parse explicit false: %v", err)
	}
	if parsedFalse.AutoVerifyOnRegister || parsedFalse.AutoPromote != RuntimeAutoPromoteOnVerified {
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
