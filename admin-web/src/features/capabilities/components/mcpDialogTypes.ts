import type { components } from "@opengent/sdk";

import type { AgentKind } from "~/features/capabilities/components/AgentPicker";
import type { ValueRef } from "~/features/capabilities/components/ValueRows";

export type Mcp = components["schemas"]["McpServer"];
export type Install = { type: "npm" | "pypi"; package: string; version: string };
export type ViewMode = "form" | "json" | "market";
export type RemoteMode = "standard" | "oauth" | "web_search";
export type WebSearchProvider = "tavily" | "brave" | "exa" | "searxng";
export type OAuthTokenScope = "shared" | "per_user";
export type SecretOption = { id: string; name: string };
export type CmdLineError = "unclosed_quote" | "shell_operator" | null;

export const NO_INSTALL = "__none__";
export const NO_SECRET = "__none__";

export function webSearchCanonicalUrl(provider: WebSearchProvider, baseUrl: string): string {
  const b = baseUrl.trim();
  if (b) return b;
  if (provider === "tavily") return "https://api.tavily.com/search";
  if (provider === "brave") return "https://api.search.brave.com/res/v1/web/search";
  if (provider === "exa") return "https://api.exa.ai/search";
  return "";
}

export function parseScopes(raw: string): string[] {
  return [
    ...new Set(
      raw
        .split(/[\s,]+/)
        .map((s) => s.trim())
        .filter(Boolean),
    ),
  ];
}

export function parseDisabledTools(raw: string): string[] {
  return [
    ...new Set(
      raw
        .split(/[\r\n,，]+/)
        .map((s) => s.trim())
        .filter(Boolean),
    ),
  ];
}

export function sameOriginUrl(a: string | undefined, b: string | undefined): boolean {
  if (!a || !b) return false;
  try {
    return new URL(a).origin === new URL(b).origin;
  } catch {
    return false;
  }
}

export type ResolvedDraft = {
  name: string;
  description: string;
  kind: "stdio" | "remote";
  command: string;
  argsText: string;
  env: ValueRef[];
  install: Install | null;
  url: string;
  transport: "streamable_http" | "sse";
  deliveryMode: "direct" | "gateway";
  remoteMode: RemoteMode;
  wsProvider: WebSearchProvider;
  wsSecretId: string;
  wsBaseUrl: string;
  wsMaxResults: number;
  oauthIssuerUrl: string;
  oauthAuthUrl: string;
  oauthTokenUrl: string;
  oauthClientId: string;
  oauthClientSecretId: string;
  oauthScopesText: string;
  oauthTokenScope: OAuthTokenScope;
  headers: ValueRef[];
  disabledToolsText: string;
  agents: AgentKind[];
  mode: "default" | "optional";
};
