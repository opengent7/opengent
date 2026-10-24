import type { Page } from "@playwright/test";
import type { components } from "@opengent/sdk";

type Key = components["schemas"]["ModelVirtualKey"];

/**
 * 模型网关虚拟 Key 接口的模拟（叠加在 mockApi 之上，未处理的请求交回 mockApi）。与服务端一致：令牌只在签发与轮换的响应中
 * 出现一次；列表只有末 4 位；吊销幂等。
 */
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
  await page.route("**/api/v1/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace(/^\/api\/v1/, "");
    const key = `${req.method()} ${path}`;
    const tenant = req.headers()["x-opengent-tenant"];
    const json = async (status: number, payload: unknown) => {
      const text = JSON.stringify(payload);
      state.responses.push(text);
      await route.fulfill({ status, contentType: "application/json", body: text });
    };
    const body = () => {
      const b = (req.postDataJSON() ?? {}) as Record<string, unknown>;
      state.writes.push({ key, body: b, tenant });
      return b;
    };
    if (key === "GET /me/model-keys") {
      return json(200, {
        items: state.keys.filter((k) => k.user_id === "usr_1"),
        policy: policy(),
      });
    }
    if (key === "GET /model-gateway/virtual-keys") {
      const project = url.searchParams.get("project_id");
      return json(200, {
        items: state.keys.filter((k) => !project || k.project_id === project),
        policy: policy(),
      });
    }
    if (key === "POST /me/model-keys") {
      const b = body();
      const n = ++seq;
      const k: Key = {
        id: `mvk_${n}`,
        name: (b.name as string | undefined) ?? "",
        project_id: b.project_id as string,
        project_name: "Web",
        user_id: "usr_1",
        user_email: "alice@example.com",
        user_name: "Alice Zhang",
        route_group_ids: [],
        model_patterns: (b.model_patterns as string[] | undefined) ?? [],
        last4: `k${String(n).padStart(3, "0")}`,
        status: "active",
        expires_at: "2026-11-23T08:00:00Z",
        created_at: NOW,
      };
      state.keys.unshift(k);
      return json(201, {
        ...k,
        token: `ogvk.mvk_${n}.only_shown_once_${k.last4}`,
        endpoints: ENDPOINTS,
      });
    }
    const action =
      /^\/(?:me\/model-keys|model-gateway\/virtual-keys)\/([^/:]+):(rotate|revoke)$/.exec(path);
    if (req.method() === "POST" && action) {
      body();
      const k = state.keys.find((x) => x.id === action[1]);
      if (!k) return json(404, { error: { code: "NOT_FOUND", message: "x" } });
      if (action[2] === "revoke") {
        if (k.status !== "revoked") {
          k.status = "revoked";
          k.revoked_at = NOW;
          k.revoked_reason = path.startsWith("/me/") ? "owner" : "tenant_admin";
        }
        return json(200, k);
      }
      k.last4 = `r${k.last4.slice(1)}`;
      k.rotated_at = NOW;
      return json(200, {
        ...k,
        token: `ogvk.${k.id}.only_shown_once_${k.last4}`,
        endpoints: ENDPOINTS,
      });
    }
    return route.fallback();
  });
  return state;
}

export function memberKey(over: Partial<Key> = {}): Key {
  return {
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
  };
}
