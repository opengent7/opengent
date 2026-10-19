import { OpenGentApiError } from "@opengent/sdk";
import { describe, expect, it } from "vite-plus/test";
import {
  forceReasonSchema,
  isVerificationGateError,
  signupRequestsSearch,
  verificationSettingsSchema,
} from "~/features/platform/verification";

describe("runtime release verification", () => {
  it.each(["", "  ", "x".repeat(501)])("rejects invalid force reason %s", (reason) => {
    expect(forceReasonSchema.safeParse(reason).success).toBe(false);
  });
  it("trims the reason and accepts the server limit", () => {
    expect(forceReasonSchema.parse(" emergency ")).toBe("emergency");
    expect(forceReasonSchema.safeParse("x".repeat(500)).success).toBe(true);
  });
  it("recognizes the actual gate code without parsing messages", () => {
    expect(isVerificationGateError(new OpenGentApiError(409, "INVALID_STATE", "localized"))).toBe(
      true,
    );
    expect(
      isVerificationGateError(new OpenGentApiError(409, "CONFLICT", "verification required")),
    ).toBe(false);
    expect(isVerificationGateError(new Error("INVALID_STATE"))).toBe(false);
  });
  it("requires all selections and validates the optional instance class", () => {
    const valid = {
      tenant_id: `tnt_${"0".repeat(26)}`,
      project_id: `prj_${"0".repeat(26)}`,
      owner_id: `usr_${"0".repeat(26)}`,
      instance_class: "",
    };
    expect(verificationSettingsSchema.safeParse(valid).success).toBe(true);
    expect(verificationSettingsSchema.safeParse({ ...valid, owner_id: "" }).success).toBe(false);
    expect(
      verificationSettingsSchema.safeParse({ ...valid, instance_class: "has space" }).success,
    ).toBe(false);
  });
});

it("defaults signup filtering to pending approval and accepts all", () => {
  expect(signupRequestsSearch.parse({})).toEqual({ status: "pending_approval" });
  expect(signupRequestsSearch.parse({ status: "bad" }).status).toBe("pending_approval");
  expect(signupRequestsSearch.parse({ status: "all", cursor: "next" })).toEqual({
    status: "all",
    cursor: "next",
  });
});
