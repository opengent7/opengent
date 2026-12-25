import { describe, expect, it } from "vite-plus/test";

import {
  canEditAsSingleLine,
  detectPackageInstall,
  formatCommandLine,
  formatMcpJson,
  jsonWithoutTrailingCommas,
  parseMcpJson,
  recordToValueRefs,
  slugifyCapabilityName,
  splitCommandLine,
} from "~/features/capabilities/mcpPaste";

describe("mcpPaste", () => {
  it("strips trailing commas without touching commas inside string literals", () => {
    const input = `{"a": "hello, }", "b": [1, 2,],}`;
    expect(JSON.parse(jsonWithoutTrailingCommas(input))).toEqual({
      a: "hello, }",
      b: [1, 2],
    });
    const clean = `{"a":"no trailing","b":[1,2]}`;
    expect(jsonWithoutTrailingCommas(clean)).toBe(clean);
    const escaped = `{"a":"quote \\", }", "b": [1, 2, ], }`;
    expect(JSON.parse(jsonWithoutTrailingCommas(escaped))).toEqual({
      a: 'quote ", }',
      b: [1, 2],
    });
  });

  it("parses mcpServers, servers, mcp, context_servers, bare entries, and unwrapped fragments", () => {
    expect(
      parseMcpJson(`{
        "mcpServers": {
          "Linear_App": {
            "url": "https://mcp.linear.app/mcp",
            "headers": { "Authorization": "Bearer tok", },
          },
        },
      }`),
    ).toEqual([
      {
        name: "linear-app",
        kind: "remote",
        url: "https://mcp.linear.app/mcp",
        transport: "streamable_http",
        headers: { Authorization: "Bearer tok" },
      },
    ]);

    expect(
      parseMcpJson(`{
        "servers": {
          "fs": { "command": "npx", "args": ["-y", "@acme/fs@1.2.3"], "env": { "ROOT": "/tmp" } }
        }
      }`),
    ).toEqual([
      {
        name: "fs",
        kind: "stdio",
        command: "npx",
        args: ["-y", "@acme/fs@1.2.3"],
        env: { ROOT: "/tmp" },
      },
    ]);

    expect(
      parseMcpJson(`{
        "context_servers": {
          "zed_sse": { "serverUrl": "https://example.com/sse" }
        }
      }`),
    ).toEqual([
      {
        name: "zed-sse",
        kind: "remote",
        url: "https://example.com/sse",
        transport: "sse",
        headers: {},
      },
    ]);

    expect(parseMcpJson(`"github": { "command": ["uvx", "mcp-github==0.4.0"] },`)).toEqual([
      {
        name: "github",
        kind: "stdio",
        command: "uvx",
        args: ["mcp-github==0.4.0"],
        env: {},
      },
    ]);

    expect(parseMcpJson(`{"url": "https://mcp.notion.so/mcp"}`)).toEqual([
      {
        name: "",
        kind: "remote",
        url: "https://mcp.notion.so/mcp",
        transport: "streamable_http",
        headers: {},
      },
    ]);

    expect(parseMcpJson("not json at all")).toBeNull();
  });

  it("splits single-line commands with quotes and rejects shell operators", () => {
    expect(splitCommandLine(`npx -y "@acme/my pkg" --dir '/tmp/a b'`)).toEqual({
      ok: true,
      command: "npx",
      args: ["-y", "@acme/my pkg", "--dir", "/tmp/a b"],
    });
    expect(splitCommandLine(`npx -y "unclosed`)).toEqual({
      ok: false,
      reason: "unclosed_quote",
    });
    expect(splitCommandLine(`npx foo | cat`)).toEqual({
      ok: false,
      reason: "shell_operator",
    });
    expect(splitCommandLine(`npx $(whoami)`)).toEqual({
      ok: false,
      reason: "shell_operator",
    });
  });

  it("formats command lines including shell metacharacters and round-trips through splitCommandLine", () => {
    expect(formatCommandLine("npx", ["-y", "a b"])).toBe(`npx -y "a b"`);
    const specialArgs = [
      "-y",
      "https://example.com?a=1&b=2",
      "left|right",
      "$(echo hi)",
      "a;b",
      "x<y>z",
    ];
    const formatted = formatCommandLine("npx", specialArgs);
    expect(splitCommandLine(formatted)).toEqual({
      ok: true,
      command: "npx",
      args: specialArgs,
    });
    expect(canEditAsSingleLine(["-y", "@acme/mcp"])).toBe(true);
    expect(canEditAsSingleLine(["", "  keep  "])).toBe(false);
    expect(canEditAsSingleLine(["line1\nline2"])).toBe(false);
  });

  it("detects pinned npm and pypi packages from stdio commands", () => {
    expect(detectPackageInstall("npx", ["-y", "@acme/mcp@1.2.3"])).toEqual({
      type: "npm",
      package: "@acme/mcp",
      version: "1.2.3",
    });
    expect(detectPackageInstall("npx", ["-y", "@acme/mcp@latest"])).toBeNull();
    expect(detectPackageInstall("uvx", ["mcp-server-git==2025.1.1"])).toEqual({
      type: "pypi",
      package: "mcp-server-git",
      version: "2025.1.1",
    });
    expect(detectPackageInstall("python", ["-m", "server"])).toBeNull();
  });

  it("round-trips MCP JSON with ${secret:name} placeholders and flags unresolved/ambiguous refs", () => {
    const json = formatMcpJson({
      name: "linear",
      kind: "remote",
      command: "",
      args: [],
      env: [],
      url: "https://mcp.linear.app/mcp",
      transport: "streamable_http",
      headers: [{ name: "Authorization", secret_id: "sec_1", prefix: "Bearer " }],
      secretNamesById: new Map([["sec_1", "linear-token"]]),
    });
    const parsed = parseMcpJson(json);
    expect(parsed).toHaveLength(1);
    expect(parsed?.[0]?.headers).toEqual({ Authorization: "Bearer ${secret:linear-token}" });

    const resolved = recordToValueRefs(
      parsed?.[0]?.headers,
      new Map([["linear-token", ["sec_1"]]]),
    );
    expect(resolved).toEqual({
      rows: [{ name: "Authorization", secret_id: "sec_1", prefix: "Bearer " }],
      unresolvedSecretNames: [],
      ambiguousSecretNames: [],
    });

    const missing = recordToValueRefs(
      { Authorization: "Bearer ${secret:missing}", X: "${secret:dup}" },
      new Map([["dup", ["sec_a", "sec_b"]]]),
    );
    expect(missing.unresolvedSecretNames).toEqual(["missing"]);
    expect(missing.ambiguousSecretNames).toEqual(["dup"]);

    const dupJson = formatMcpJson({
      name: "linear",
      kind: "remote",
      command: "",
      args: [],
      env: [],
      url: "https://mcp.linear.app/mcp",
      transport: "streamable_http",
      headers: [{ name: "Authorization", secret_id: "sec_a", prefix: "Bearer " }],
      secretNamesById: new Map([
        ["sec_a", "dup"],
        ["sec_b", "dup"],
      ]),
      secretNameCounts: new Map([["dup", 2]]),
    });
    const dupParsed = parseMcpJson(dupJson);
    expect(dupParsed?.[0]?.headers).toEqual({ Authorization: "Bearer ${secret:sec_a}" });
    const dupResolved = recordToValueRefs(
      dupParsed?.[0]?.headers,
      new Map([["dup", ["sec_a", "sec_b"]]]),
      new Set(["sec_a", "sec_b"]),
    );
    expect(dupResolved).toEqual({
      rows: [{ name: "Authorization", secret_id: "sec_a", prefix: "Bearer " }],
      unresolvedSecretNames: [],
      ambiguousSecretNames: [],
    });
  });

  it("slugifies capability names cleanly", () => {
    expect(slugifyCapabilityName("My_Cool.MCP Server!")).toBe("my-cool-mcp-server");
  });

  it("preserves unknown advanced JSON fields losslessly across parse and format round-trips", () => {
    const raw = JSON.stringify({
      mcpServers: {
        linear: {
          type: "http",
          url: "https://mcp.linear.app/mcp",
          headers: { "X-Team": "core" },
          timeout: 30000,
          alwaysAllow: ["search_issues"],
          customMeta: { owner: "platform" },
        },
      },
    });
    const parsed = parseMcpJson(raw);
    expect(parsed).toHaveLength(1);
    expect(parsed?.[0]?.extraFields).toEqual({
      timeout: 30000,
      alwaysAllow: ["search_issues"],
      customMeta: { owner: "platform" },
    });

    const formatted = formatMcpJson({
      name: "linear",
      kind: "remote",
      command: "",
      args: [],
      env: [],
      url: "https://mcp.linear.app/v2/mcp",
      transport: "streamable_http",
      headers: [{ name: "X-Team", value: "core" }],
      secretNamesById: new Map(),
      extraFields: parsed?.[0]?.extraFields,
    });
    expect(JSON.parse(formatted)).toEqual({
      mcpServers: {
        linear: {
          type: "http",
          url: "https://mcp.linear.app/v2/mcp",
          headers: { "X-Team": "core" },
          timeout: 30000,
          alwaysAllow: ["search_issues"],
          customMeta: { owner: "platform" },
        },
      },
    });
  });
});
