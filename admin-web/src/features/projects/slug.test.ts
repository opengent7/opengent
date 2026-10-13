import { describe, expect, it } from "vite-plus/test";

import { SLUG_PATTERN, suggestSlug } from "~/features/projects/slug";

describe("suggestSlug", () => {
  it.each([
    ["Web App", "web-app"],
    ["  API v2!! ", "api-v2"],
    ["前端项目", ""],
    ["Café Ops", "cafe-ops"],
  ])("%s", (name, want) => {
    expect(suggestSlug(name)).toBe(want);
  });
});

describe("SLUG_PATTERN", () => {
  it.each([
    ["web", true],
    ["web-app-2", true],
    ["-web", false],
    ["web-", true],
    ["Web", false],
    ["w", true],
  ])("%s", (slug, ok) => {
    expect(SLUG_PATTERN.test(slug)).toBe(ok);
  });
});
