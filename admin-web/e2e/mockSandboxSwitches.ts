import type { Page } from "@playwright/test";
import type { components } from "@opengent/sdk";

type Settings = components["schemas"]["SandboxInstanceSettings"];
type Reapply = components["schemas"]["EgressReapply"];

/**
 * 沙箱实例开关（D-084，确认事项 106、137）接口的模拟（叠加在 mockApi 之上，未处理的请求交回 mockApi）：平台的沙箱实例设置与
 * 沙箱目标的"重新下发出站规则"。
 */
export type SandboxSwitchesMockState = {
  settings: Settings;
  reapply: Omit<Reapply, "target_id">;
  writes: { key: string; body: unknown; tenant?: string }[];
};

export async function mockSandboxSwitches(page: Page): Promise<SandboxSwitchesMockState> {
  const state: SandboxSwitchesMockState = {
    settings: {
      session_restart_notify_tenant_admins: false,
      session_restart_warning_minutes: 0,
      egress_reapply_on_startup: false,
    },
    reapply: { driver: "e2b", supported: true, items: [] },
    writes: [],
  };
  await page.route("**/api/v1/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace(/^\/api\/v1/, "");
    const key = `${req.method()} ${path}`;
    const tenant = req.headers()["x-opengent-tenant"];
    const json = (status: number, payload: unknown) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(payload) });
    if (key === "GET /platform/sandbox-instance-settings") return json(200, state.settings);
    if (key === "PATCH /platform/sandbox-instance-settings") {
      const b = (req.postDataJSON() ?? {}) as Partial<Settings>;
      state.writes.push({ key, body: b });
      state.settings = { ...state.settings, ...b };
      return json(200, state.settings);
    }
    const reapply = /^POST \/targets\/([^/:]+):reapply-egress$/.exec(key);
    if (reapply) {
      state.writes.push({ key, body: undefined, tenant });
      return json(200, { target_id: reapply[1], ...state.reapply });
    }
    return route.fallback();
  });
  return state;
}
