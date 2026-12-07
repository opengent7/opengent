import type { Page } from "@playwright/test";
import type { components } from "@opengent/sdk";

import { mountRoutes, withItem } from "./mockRoute";

type Key = components["schemas"]["ModelVirtualKey"];

export type ModelKeysMockState = {
  enabled: boolean;
  gatewayAvailable: boolean;
  keys: Key[];
  writes: { key: string; body: Record<string, unknown>; tenant?: string }[];
  responses: string[];
};

const NOW = "2026-10-24T08:00:00Z";
const ENDPOINTS = {
  anthropic: "https://models.example.test/m/anthropic",
  chat: "https://models.example.test/m/chat/v1",
  responses: "https://models.example.test/m/responses/v1",
};

const makeKey = (over: Partial<Key>): Key => ({
  id: "mvk_other",
  name: "ci",
  project_id: "prj_web",
  project_name: "Web",
  user_id: "usr_2",
  user_email: "bob@example.com",
  user_name: "Bob",
  route_group_ids: [],
  model_patterns: ["claude-*"],
  last4: "b0b0",
  status: "active",
  expires_at: "2026-11-23T08:00:00Z",
  created_at: NOW,
  ...over,
});

const withToken = (k: Key) => ({
  ...k,
  token: `ogvk.${k.id}.only_shown_once_${k.last4}`,
  endpoints: ENDPOINTS,
});

export async function mockModelKeys(
  page: Page,
  init: Partial<Pick<ModelKeysMockState, "enabled" | "gatewayAvailable" | "keys">> = {},
): Promise<ModelKeysMockState> {
  const state: ModelKeysMockState = {
    enabled: init.enabled ?? true,
    gatewayAvailable: init.gatewayAvailable ?? true,
    keys: init.keys ?? [],
    writes: [],
    responses: [],
  };
  let seq = 0;
  const policy = () => ({
    enabled: state.enabled,
    max_ttl_days: 60,
    default_ttl_days: 30,
    gateway_available: state.gatewayAvailable,
    ...(state.gatewayAvailable ? { endpoints: ENDPOINTS } : {}),
  });

  await mountRoutes(
    page,
    [
      {
        "GET /me/model-keys": (c) =>
          c.list(
            state.keys.filter((k) => k.user_id === "usr_1"),
            { policy: policy() },
          ),
        "GET /model-gateway/virtual-keys": (c) =>
          c.list(
            state.keys.filter((k) => !c.q("project_id") || k.project_id === c.q("project_id")),
            { policy: policy() },
          ),
        "POST /me/model-keys": (c) => {
          const b = c.body();
          const n = ++seq;
          const k = makeKey({
            id: `mvk_${n}`,
            name: (b.name as string | undefined) ?? "",
            project_id: b.project_id as string,
            user_id: "usr_1",
            user_email: "alice@example.com",
            user_name: "Alice Zhang",
            model_patterns: (b.model_patterns as string[] | undefined) ?? [],
            last4: `k${String(n).padStart(3, "0")}`,
          });
          state.keys.unshift(k);
          return c.created(withToken(k));
        },
        "POST /(?:me/model-keys|model-gateway/virtual-keys)/{id}:(rotate|revoke)": (c) => {
          c.body();
          return withItem(c, state.keys, c.params[0]!, (k) => {
            if (c.params[1] === "revoke") {
              if (k.status !== "revoked") {
                k.status = "revoked";
                k.revoked_at = NOW;
                k.revoked_reason = c.path.startsWith("/me/") ? "owner" : "tenant_admin";
              }
              return c.ok(k);
            }
            k.last4 = `r${k.last4.slice(1)}`;
            k.rotated_at = NOW;
            return c.ok(withToken(k));
          });
        },
      },
    ],
    { writes: state.writes, responses: state.responses, recordTenant: true, fallback: true },
  );
  return state;
}

export const memberKey = (over: Partial<Key> = {}): Key => makeKey(over);
