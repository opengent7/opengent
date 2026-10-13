import { describe, expect, it } from "vite-plus/test";

import { sharesSite } from "~/features/platform/sameSite";

describe("sharesSite", () => {
  it.each([
    ["https://opengent.example.com", "opengent-env.example.net", false],
    ["https://opengent.example.com", "example.com", true],
    ["https://opengent.example.com", "env.opengent.example.com", true],
    ["https://opengent.example.com", "opengent.example.com", true],
    ["https://opengent.example.com", "*.example.com", true],
    ["not a url", "example.com", false],
  ])("%s / %s", (url, env, want) => {
    expect(sharesSite(url, env)).toBe(want);
  });
});
