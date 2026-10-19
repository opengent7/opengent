import { OpenGentApiError } from "@opengent/sdk";
import { describe, expect, it } from "vite-plus/test";
import { signupErrorKey, signupSchema } from "~/features/auth/signup";

const schema = signupSchema({
  email: "email",
  required: "required",
  password: "password",
  slug: "slug",
});
const valid = {
  email: "alice@example.com",
  name: "Alice",
  password: "x".repeat(12),
  tenant_name: "Acme",
  tenant_slug: "acme-2",
};

describe("signup form", () => {
  it("trims names without changing passwords", () => {
    expect(schema.parse({ ...valid, name: " Alice ", password: " 1234567890 " })).toMatchObject({
      name: "Alice",
      password: " 1234567890 ",
    });
  });
  it.each(["a", "-ab", "Acme", "ac_me", "a".repeat(64), "aa bb"])(
    "rejects slug %s",
    (tenant_slug) => {
      expect(schema.safeParse({ ...valid, tenant_slug }).success).toBe(false);
    },
  );
  it.each([11, 257])("rejects password length %i", (length) => {
    expect(schema.safeParse({ ...valid, password: "x".repeat(length) }).success).toBe(false);
  });
  it.each([12, 256])("accepts password boundary %i", (length) => {
    expect(schema.safeParse({ ...valid, password: "x".repeat(length) }).success).toBe(true);
  });
  it.each([{ email: "invalid" }, { name: " " }, { tenant_name: "x".repeat(101) }])(
    "rejects invalid fields %j",
    (patch) => {
      expect(schema.safeParse({ ...valid, ...patch }).success).toBe(false);
    },
  );
  it.each([
    ["CONFLICT", "conflict"],
    ["RATE_LIMITED", "rateLimited"],
    ["PERMISSION_DENIED", "disabled"],
    ["INVALID_ARGUMENT", "invalid"],
  ])("maps %s by code only", (code, key) => {
    expect(signupErrorKey(new OpenGentApiError(400, code!, "untrusted message"))).toBe(
      `signup.errors.${key}`,
    );
  });
  it("delegates unknown errors to the common error UI", () => {
    expect(signupErrorKey(new Error("CONFLICT"))).toBeUndefined();
  });
});
