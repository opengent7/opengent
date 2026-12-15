import type { components } from "@opengent/sdk";
import { describe, expect, it } from "vite-plus/test";

import {
  buildPackages,
  describePackages,
  pinnableVersions,
  type PackagesForm,
  tenantAgentHint,
} from "./packages";

type TenantAgent = components["schemas"]["TenantAgent"];
type AgentVersion = components["schemas"]["AgentVersion"];

const integrity = `sha512-${"A".repeat(86)}==`;
const sha = "ab".repeat(32);
const sha512 = "cd".repeat(64);
const pkg = "@qwen-code/qwen-code";

describe("buildPackages", () => {
  const cases: [string, PackagesForm, ReturnType<typeof buildPackages>][] = [
    [
      "npm ok",
      { kind: "npm", npm: ` ${pkg}@0.5.0 `, integrity },
      { ok: true, value: { npm: `${pkg}@0.5.0`, integrity } },
    ],
    [
      "npm other package",
      { kind: "npm", npm: "@evil/x@0.5.0", integrity },
      { ok: false, error: "npmSpec" },
    ],
    [
      "npm version mismatch",
      { kind: "npm", npm: `${pkg}@0.6.0`, integrity },
      { ok: false, error: "npmSpec" },
    ],
    [
      "npm range",
      { kind: "npm", npm: `${pkg}@^0.5.0`, integrity },
      { ok: false, error: "npmSpec" },
    ],
    ["npm no version", { kind: "npm", npm: pkg, integrity }, { ok: false, error: "npmSpec" }],
    [
      "npm bad integrity",
      { kind: "npm", npm: `${pkg}@0.5.0`, integrity: "sha1-abc" },
      { ok: false, error: "integrity" },
    ],
    ["binary empty", { kind: "binary", binary: {} }, { ok: false, error: "binaryEmpty" }],
    [
      "binary ok, blank row ignored",
      {
        kind: "binary",
        binary: {
          "linux-x64": { url: "https://example.com/a.tgz", sha256: sha, command: "bin/qwen" },
          "linux-arm64": { url: "", sha256: "", command: "" },
        },
      },
      {
        ok: true,
        value: {
          binary: {
            "linux-x64": { url: "https://example.com/a.tgz", sha256: sha, command: "bin/qwen" },
          },
        },
      },
    ],
    [
      "binary sha512 ok",
      {
        kind: "binary",
        binary: {
          "linux-x64": {
            url: "https://storage.googleapis.com/antigravity-public/antigravity-cli/0.5.0-1/linux-x64/cli_linux_x64.tar.gz",
            sha512,
            command: "antigravity",
          },
        },
      },
      {
        ok: true,
        value: {
          binary: {
            "linux-x64": {
              url: "https://storage.googleapis.com/antigravity-public/antigravity-cli/0.5.0-1/linux-x64/cli_linux_x64.tar.gz",
              sha512,
              command: "antigravity",
            },
          },
        },
      },
    ],
    [
      "binary checksum auto-routes sha256 and sha512",
      {
        kind: "binary",
        binary: {
          "linux-x64": { url: "https://example.com/x64.tgz", checksum: sha, command: "bin/a" },
          "linux-arm64": {
            url: "https://example.com/arm64.tgz",
            checksum: sha512,
            command: "antigravity",
          },
        },
      },
      {
        ok: true,
        value: {
          binary: {
            "linux-x64": { url: "https://example.com/x64.tgz", sha256: sha, command: "bin/a" },
            "linux-arm64": {
              url: "https://example.com/arm64.tgz",
              sha512,
              command: "antigravity",
            },
          },
        },
      },
    ],
    [
      "binary bad checksum",
      {
        kind: "binary",
        binary: { "linux-x64": { url: "https://e.com/a", checksum: "bad", command: "q" } },
      },
      { ok: false, error: "checksum" },
    ],
    [
      "binary bad sha512",
      {
        kind: "binary",
        binary: { "linux-x64": { url: "https://e.com/a", sha512: "bad", command: "q" } },
      },
      { ok: false, error: "sha512" },
    ],
    [
      "binary http",
      {
        kind: "binary",
        binary: { "linux-x64": { url: "http://e.com/a", sha256: sha, command: "q" } },
      },
      { ok: false, error: "binaryURL" },
    ],
    [
      "binary upper sha",
      {
        kind: "binary",
        binary: {
          "linux-x64": { url: "https://e.com/a", sha256: sha.toUpperCase(), command: "q" },
        },
      },
      { ok: false, error: "sha256" },
    ],
    [
      "binary escaping command",
      {
        kind: "binary",
        binary: { "linux-x64": { url: "https://e.com/a", sha256: sha, command: "../q" } },
      },
      { ok: false, error: "command" },
    ],
    [
      "binary absolute command",
      {
        kind: "binary",
        binary: { "linux-x64": { url: "https://e.com/a", sha256: sha, command: "/usr/bin/q" } },
      },
      { ok: false, error: "command" },
    ],
  ];
  it.each(cases)("%s", (_, form, want) => {
    expect(buildPackages(form, "0.5.0", pkg)).toEqual(want);
  });
});

describe("describePackages", () => {
  it("summarizes npm and binary packages", () => {
    expect(describePackages(undefined)).toBeUndefined();
    expect(describePackages({ npm: `${pkg}@1.0.0`, integrity })).toBe(`${pkg}@1.0.0`);
    expect(
      describePackages({
        binary: {
          "linux-x64": { url: "https://e.com/a", sha256: sha, command: "q" },
          "linux-arm64": { url: "https://e.com/b", sha256: sha, command: "q" },
        },
      }),
    ).toBe("linux-arm64, linux-x64");
  });
});

describe("pinnableVersions", () => {
  it("keeps only published versions", () => {
    const v = (version: string, status: AgentVersion["status"]): AgentVersion => ({
      id: version,
      agent_key: "qwen-code",
      version,
      status,
      compatible_runtime: "",
      blocked_reason: "",
      created_at: "2026-10-20T00:00:00Z",
    });
    expect(
      pinnableVersions([v("1", "published"), v("2", "verified"), v("3", "blocked")]).map(
        (x) => x.version,
      ),
    ).toEqual(["1"]);
    expect(pinnableVersions(undefined)).toEqual([]);
  });
});

describe("tenantAgentHint", () => {
  const base: TenantAgent = {
    agent_key: "qwen-code",
    kind: "acp",
    display_name: "Qwen Code",
    enabled: true,
    provider_available: true,
    effective_version: "0.5.0",
  };
  it.each([
    ["healthy", base, undefined],
    ["disabled", { ...base, enabled: false, provider_available: false }, undefined],
    ["builtin", { ...base, kind: "builtin" as const, effective_version: undefined }, undefined],
    ["no provider", { ...base, provider_available: false }, "noProvider"],
    ["no version", { ...base, effective_version: undefined }, "noVersion"],
    [
      "pinned blocked",
      { ...base, effective_version: undefined, pinned_version: "0.4.0" },
      "pinnedBlocked",
    ],
  ])("%s", (_, a, want) => {
    expect(tenantAgentHint(a)).toBe(want);
  });
});
