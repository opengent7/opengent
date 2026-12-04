import { describe, expect, it } from "vite-plus/test";

import { envDomainIsLocalOnPublicSite, sharesSite } from "~/features/platform/sameSite";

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

describe("envDomainIsLocalOnPublicSite", () => {
  it.each([
    ["https://opengent.example.com", "env.localhost", true],
    ["https://opengent.example.com", "localhost", true],
    ["https://opengent.example.com", "env.opengent.example.com", false],
    ["http://localhost:8080", "env.localhost", false],
    ["http://127.0.0.1:8080", "env.localhost", false],
    ["not a url", "env.localhost", false],
  ])("%s / %s", (url, env, want) => {
    expect(envDomainIsLocalOnPublicSite(url, env)).toBe(want);
  });
});
