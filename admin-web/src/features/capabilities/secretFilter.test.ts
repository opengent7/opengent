import type { components } from "@opengent/sdk";
import { describe, expect, it } from "vite-plus/test";

import {
  detectSensitiveCredential,
  filterGitTokenSecrets,
  filterMcpSecrets,
  gatewayMcpSecretIds,
  isCredentialMcpEnv,
  isForbiddenMcpHeader,
  isReservedEnvName,
  splitAuthPrefix,
  suggestSecretNames,
} from "~/features/capabilities/secretFilter";

type Secret = components["schemas"]["Secret"];
type McpServer = components["schemas"]["McpServer"];

function makeSecret(overrides: Partial<Secret> & Pick<Secret, "id" | "name">): Secret {
  return {
    scope: "tenant",
    type: "env",
    env_name: "MY_TOKEN",
    file_name: "",
    description: "",
    allowed_project_ids: [],
    last4: "1234",
    created_by: "usr_1",
    created_at: "2026-12-09T00:00:00Z",
    updated_at: "2026-12-09T00:00:00Z",
    ...overrides,
  };
}

describe("secretFilter", () => {
  const secrets: Secret[] = [
    makeSecret({ id: "sec_tenant_env", name: "tenant-env", scope: "tenant", type: "env" }),
    makeSecret({
      id: "sec_tenant_prj",
      name: "tenant-scoped-prj",
      scope: "tenant",
      type: "env",
      allowed_project_ids: ["prj_1"],
    }),
    makeSecret({
      id: "sec_prj1_env",
      name: "prj1-env",
      scope: "project",
      project_id: "prj_1",
      type: "env",
    }),
    makeSecret({
      id: "sec_prj2_env",
      name: "prj2-env",
      scope: "project",
      project_id: "prj_2",
      type: "env",
    }),
    makeSecret({ id: "sec_user_env", name: "user-git-pat", scope: "user", type: "env" }),
    makeSecret({ id: "sec_file", name: "ssh-or-token-file", scope: "tenant", type: "file" }),
    makeSecret({ id: "sec_apikey", name: "model-key", scope: "tenant", type: "api_key" }),
    makeSecret({
      id: "sec_reserved",
      name: "t3-var",
      scope: "tenant",
      type: "env",
      env_name: "T3CODE_SECRET",
    }),
    makeSecret({
      id: "sec_model_env",
      name: "anthropic-key",
      scope: "tenant",
      type: "env",
      env_name: "ANTHROPIC_API_KEY",
    }),
  ];

  it("filters MCP secrets to env-only, non-user, scope-compatible secrets and honors excludeIds", () => {
    expect(filterMcpSecrets(secrets, { scope: "tenant" }).map((s) => s.id)).toEqual([
      "sec_tenant_env",
      "sec_reserved",
      "sec_model_env",
    ]);
    expect(
      filterMcpSecrets(secrets, {
        scope: "tenant",
        excludeIds: new Set(["sec_tenant_env"]),
      }).map((s) => s.id),
    ).toEqual(["sec_reserved", "sec_model_env"]);
    expect(
      filterMcpSecrets(secrets, { scope: "project", projectId: "prj_1" }).map((s) => s.id),
    ).toEqual([
      "sec_tenant_env",
      "sec_tenant_prj",
      "sec_prj1_env",
      "sec_reserved",
      "sec_model_env",
    ]);
  });

  it("filters Git token secrets allowing user & file secrets while excluding api_key, reserved env, and gateway MCP secrets", () => {
    const gwMcps: McpServer[] = [
      {
        id: "mcp_1",
        scope: "tenant",
        name: "linear",
        description: "",
        kind: "remote",
        delivery_mode: "gateway",
        remote: {
          url: "https://mcp.linear.app/mcp",
          transport: "streamable_http",
          headers: [{ name: "Authorization", secret_id: "sec_tenant_env", prefix: "Bearer " }],
        },
        applicable_agents: [],
        status: "active",
        mode: "default",
        config_version: 1,
        created_by: "usr_1",
        created_at: "",
        updated_at: "",
      },
    ];
    const excludeIds = gatewayMcpSecretIds(gwMcps);
    expect(excludeIds.has("sec_tenant_env")).toBe(true);

    expect(
      filterGitTokenSecrets(secrets, { scope: "tenant", excludeIds }).map((s) => s.id),
    ).toEqual(["sec_tenant_prj", "sec_user_env", "sec_file"]);

    // Preserves legacy secret ID even if otherwise excluded.
    expect(
      filterGitTokenSecrets(secrets, {
        scope: "tenant",
        excludeIds,
        preserveId: "sec_tenant_env",
      }).map((s) => s.id),
    ).toContain("sec_tenant_env");
  });

  it("collects gateway MCP secret IDs from headers, builtin_web_search, and oauth", () => {
    const gwMcps: McpServer[] = [
      {
        id: "mcp_ws",
        scope: "tenant",
        name: "search",
        description: "",
        kind: "remote",
        delivery_mode: "gateway",
        remote: {
          url: "https://api.tavily.com/search",
          transport: "streamable_http",
          headers: [],
          builtin_web_search: { provider: "tavily", secret_id: "sec_ws", max_results: 5 },
        },
        applicable_agents: [],
        status: "active",
        mode: "default",
        config_version: 1,
        created_by: "usr_1",
        created_at: "",
        updated_at: "",
      },
      {
        id: "mcp_oauth",
        scope: "tenant",
        name: "oauth-srv",
        description: "",
        kind: "remote",
        delivery_mode: "gateway",
        remote: {
          url: "https://mcp.example.com",
          transport: "streamable_http",
          headers: [],
          oauth: {
            authorization_url: "https://auth.example.com/authorize",
            token_url: "https://auth.example.com/token",
            client_id: "cid",
            client_secret_id: "sec_oauth",
            token_scope: "shared",
          },
        },
        applicable_agents: [],
        status: "active",
        mode: "default",
        config_version: 1,
        created_by: "usr_1",
        created_at: "",
        updated_at: "",
      },
    ];
    const ids = gatewayMcpSecretIds(gwMcps);
    expect([...ids].sort()).toEqual(["sec_oauth", "sec_ws"]);
  });

  it("blocks credential headers, credential stdio env vars, and env placeholders", () => {
    expect(detectSensitiveCredential("Authorization", "Bearer abc", "header")).toBe("block");
    expect(detectSensitiveCredential("X-Auth-Token", "secret", "header")).toBe("block");
    expect(detectSensitiveCredential("Api-Key", "k123", "header")).toBe("block");
    expect(detectSensitiveCredential("Proxy-Authorization", "Basic xxx", "header")).toBe("block");
    expect(detectSensitiveCredential("X-Idempotency-Key", "req-123", "header")).toBe("warn");
    expect(detectSensitiveCredential("X-Custom", "${MY_TOKEN}", "header")).toBe("block");
    expect(detectSensitiveCredential("API_TOKEN", "ghp_12345", "env")).toBe("block");
    expect(detectSensitiveCredential("MY_VAR", "sk-live-12345", "env")).toBe("block");
    expect(detectSensitiveCredential("API_TOKEN", "${API_TOKEN}", "env")).toBe("block");
    expect(detectSensitiveCredential("LOG_LEVEL", "info", "env")).toBe("none");
    expect(isForbiddenMcpHeader("Host")).toBe(true);
    expect(isForbiddenMcpHeader("Transfer-Encoding")).toBe(true);
    expect(isForbiddenMcpHeader("X-Custom")).toBe(false);
    expect(isCredentialMcpEnv("DB_PASSWORD", "abc")).toBe(true);
    expect(isCredentialMcpEnv("LOG_LEVEL", "info")).toBe(false);
  });

  it("detects reserved and model env names and splits auth prefixes cleanly", () => {
    expect(isReservedEnvName("T3CODE_TOKEN")).toBe(true);
    expect(isReservedEnvName("OPENGENT_URL")).toBe(true);
    expect(isReservedEnvName("ANTHROPIC_API_KEY")).toBe(true);
    expect(isReservedEnvName("LINEAR_TOKEN")).toBe(false);

    expect(splitAuthPrefix("Bearer tok_123")).toEqual({ prefix: "Bearer ", rawSecret: "tok_123" });
    expect(splitAuthPrefix("plain_tok")).toEqual({ prefix: "", rawSecret: "plain_tok" });

    expect(suggestSecretNames("linear", "Authorization")).toEqual({
      secretName: "linear-authorization",
      envName: "LINEAR_AUTHORIZATION",
    });
    expect(suggestSecretNames("t3code", "token").envName.startsWith("MCP_")).toBe(true);
  });
});
