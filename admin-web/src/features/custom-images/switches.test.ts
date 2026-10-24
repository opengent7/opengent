import { describe, expect, it } from "vite-plus/test";

import {
  clampSwitchesToFloor,
  graceHoursValid,
  type ImagePolicySwitchFloor,
  type TenantImageSwitches,
  type VerificationMode,
  verificationAllowed,
} from "~/features/custom-images/switches";

const SWITCHES: TenantImageSwitches = {
  build_before_approval: true,
  secret_scan_scope: "files_env_run",
  verification_mode: "first_build_per_revision",
  require_tenant_image_verification: false,
  blocked_runtime_action: "fallback",
  blocked_runtime_grace_hours: 24,
  upgrade_when_image_not_ready: "error",
  revision_rollout: "on_next_start",
};

const FLOOR: ImagePolicySwitchFloor = {
  verification_min_mode: "first_build_per_revision",
  allow_blocked_runtime_stay: false,
  blocked_runtime_max_grace_hours: 24,
};

describe("verificationAllowed", () => {
  const cases: [VerificationMode, VerificationMode, boolean][] = [
    ["never", "never", true],
    ["first_build_per_revision", "never", true],
    ["every_build", "never", true],
    ["never", "first_build_per_revision", false],
    ["first_build_per_revision", "first_build_per_revision", true],
    ["every_build", "first_build_per_revision", true],
    ["never", "every_build", false],
    ["first_build_per_revision", "every_build", false],
    ["every_build", "every_build", true],
  ];
  it.each(cases)("%s with floor %s → %s", (mode, floor, want) => {
    expect(verificationAllowed(mode, floor)).toBe(want);
  });
});

describe("graceHoursValid", () => {
  it.each([
    [1, true],
    [24, true],
    [25, false],
    [0, false],
    [1.5, false],
    [Number.NaN, false],
  ])("%s hours with a 24-hour limit → %s", (hours, want) => {
    expect(graceHoursValid(hours, FLOOR)).toBe(want);
  });

  it("never allows more than 720 hours", () => {
    expect(graceHoursValid(721, { ...FLOOR, blocked_runtime_max_grace_hours: 1000 })).toBe(false);
  });
});

describe("clampSwitchesToFloor", () => {
  it("keeps switches within the limits", () => {
    expect(clampSwitchesToFloor(SWITCHES, FLOOR)).toEqual(SWITCHES);
  });

  it("tightens switches looser than limits raised later", () => {
    expect(
      clampSwitchesToFloor(
        {
          ...SWITCHES,
          verification_mode: "never",
          blocked_runtime_action: "stay",
          blocked_runtime_grace_hours: 72,
        },
        { ...FLOOR, verification_min_mode: "every_build" },
      ),
    ).toEqual({
      ...SWITCHES,
      verification_mode: "every_build",
      blocked_runtime_action: "fallback",
      blocked_runtime_grace_hours: 24,
    });
  });

  it("keeps stay when the platform allows it", () => {
    const s = { ...SWITCHES, blocked_runtime_action: "stay" as const };
    expect(
      clampSwitchesToFloor(s, { ...FLOOR, allow_blocked_runtime_stay: true })
        .blocked_runtime_action,
    ).toBe("stay");
  });
});
