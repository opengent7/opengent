import { describe, expect, it } from "vite-plus/test";

import { envDomainIsLocalOnPublicSite, sharesSite } from "~/features/platform/sameSite";

describe("sharesSite", () => {
  it.each([
    ["https://opengent.example.com", "opengent-env.example.net", false],
    ["https://opengent.example.com", "env.example.com", true],
    ["https://OPENGENT.EXAMPLE.COM.:8443", "ENV.EXAMPLE.COM.", true],
    ["https://app.company.co.uk", "env.company.co.uk", true],
    ["https://app.alpha.co.uk", "env.beta.co.uk", false],
    ["https://app.alpha.co.nz", "env.beta.co.nz", false],
    ["https://app.company.co.nz", "env.company.co.nz", true],
    ["https://opengent.example.com", "example.com", true],
    ["https://opengent.example.com", "env.opengent.example.com", true],
    ["https://opengent.example.com", "opengent.example.com", true],
    ["https://opengent.example.com", "*.example.com", true],
    ["http://a.localhost:8080", "b.localhost", false],
    ["http://localhost:8080", "env.localhost", true],
    ["http://127.0.0.1:8080", "127.0.0.2", false],
    ["http://[::1]:8080", "::1", false],
    ["opengent://example.com", "env.example.com", false],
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
