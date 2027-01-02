import { describe, expect, it } from "vite-plus/test";

import {
  deleteTenantSchema,
  deletionRemainingDays,
  exportRangeSchema,
  isValidAlertEmail,
  isValidEmailDomain,
  maintenanceWindowSchema,
} from "~/features/settings/schema";

const window = { days: [0, 6], start: "23:30", duration_minutes: 720 };

describe("maintenance windows", () => {
  it("accepts Sunday, cross-midnight windows, and both duration boundaries", () => {
    expect(maintenanceWindowSchema.parse(window)).toEqual(window);
    expect(maintenanceWindowSchema.safeParse({ ...window, duration_minutes: 30 }).success).toBe(
      true,
    );
  });
  it.each([
    { days: [] },
    { days: [1, 1] },
    { days: [-1] },
    { days: [7] },
    { days: [1.5] },
    { start: "24:00" },
    { start: "2:30" },
    { start: "23:60" },
    { start: "02:30:00" },
    { duration_minutes: 29 },
    { duration_minutes: 721 },
    { duration_minutes: 60.5 },
    { duration_minutes: NaN },
  ])("rejects invalid window %j", (patch) => {
    expect(maintenanceWindowSchema.safeParse({ ...window, ...patch }).success).toBe(false);
  });
});

describe("tenant deletion confirmation", () => {
  const schema = deleteTenantSchema("acme");
  it.each(["", "Acme", "acme ", " acme", "globex"])(
    "rejects a non-exact slug %j",
    (confirm_slug) => {
      expect(schema.safeParse({ confirm_slug, reason: "Offboarding" }).success).toBe(false);
    },
  );
  it("caps the reason at 500 characters like the server", () => {
    expect(schema.safeParse({ confirm_slug: "acme", reason: "x".repeat(500) }).success).toBe(true);
    expect(schema.safeParse({ confirm_slug: "acme", reason: "x".repeat(501) }).success).toBe(false);
  });
  it("requires a reason and preserves the exact slug", () => {
    expect(schema.safeParse({ confirm_slug: "acme", reason: "  " }).success).toBe(false);
    expect(schema.parse({ confirm_slug: "acme", reason: " Done " })).toEqual({
      confirm_slug: "acme",
      reason: "Done",
    });
  });
});

describe("tenant deletion grace period", () => {
  it("rounds up remaining days and clamps expired deadlines", () => {
    const now = new Date("2026-10-22T00:00:00Z");
    expect(deletionRemainingDays("2026-10-23T00:00:00Z", now)).toBe(1);
    expect(deletionRemainingDays("2026-10-21T00:00:00Z", now)).toBe(0);
  });
});

describe("audit export date range", () => {
  it("accepts server defaults, single-day inclusive ranges, and up to 366 inclusive days", () => {
    expect(exportRangeSchema.safeParse({ from: "", to: "" }).success).toBe(true);
    expect(exportRangeSchema.safeParse({ from: "2024-01-01", to: "2024-01-01" }).success).toBe(
      true,
    );
    expect(exportRangeSchema.safeParse({ from: "2024-01-01", to: "2024-12-31" }).success).toBe(
      true,
    );
  });
  it.each([
    { from: "2024-01-01", to: "2025-01-01" },
    { from: "2024-01-01", to: "2025-01-02" },
    { from: "2024-01-02", to: "2024-01-01" },
    { from: "2024-01-01", to: "" },
    { from: "", to: "2024-01-01" },
  ])("rejects invalid range %j", (range) => {
    expect(exportRangeSchema.safeParse(range).success).toBe(false);
  });
});

describe("alert email and email domain validation", () => {
  it.each(["ops@example.com", "a.b+tag@sub-1.example.co", "u@x.io", "first_last@a-b-c.org"])(
    "accepts valid alert email %j",
    (email) => {
      expect(isValidAlertEmail(email)).toBe(true);
    },
  );

  it.each([
    "",
    "not-an-email",
    "a@foo-.com",
    "a@-foo.com",
    "a@sub.-foo.com",
    "a@sub.foo-.com",
    ".a@example.com",
    "a..b@example.com",
    "a@example",
    "a@example.c",
    "a@example..com",
    "a@foo.com ",
  ])("rejects malformed alert email %j", (email) => {
    expect(isValidAlertEmail(email)).toBe(false);
  });

  it.each(["example.com", "sub-1.example.co.uk"])("accepts valid email domain %j", (domain) => {
    expect(isValidEmailDomain(domain)).toBe(true);
  });

  it.each(["localhost", "foo-.com", "-foo.com", "a..b.com", ""])(
    "rejects invalid email domain %j",
    (domain) => {
      expect(isValidEmailDomain(domain)).toBe(false);
    },
  );
});
