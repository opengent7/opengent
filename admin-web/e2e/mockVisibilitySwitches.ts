import type { Page } from "@playwright/test";
import type { components } from "@opengent/sdk";

type ProviderSettings = components["schemas"]["ModelProviderSettings"];
type LogSettings = components["schemas"]["InstanceLogSettings"];

export type VisibilitySwitchesMockState = {
  providerSettings: ProviderSettings;
  logSettings: LogSettings;
  writes: { key: string; body: unknown }[];
};

export async function mockVisibilitySwitches(
  page: Page,
  providers: Record<string, unknown>[] = [],
): Promise<VisibilitySwitchesMockState> {
  const state: VisibilitySwitchesMockState = {
    providerSettings: { auto_test: false, auto_test_interval_minutes: 360 },
    logSettings: { redact_secrets: false },
    writes: [],
  };
  await page.route("**/api/v1/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace(/^\/api\/v1/, "");
    const key = `${req.method()} ${path}`;
    const json = (status: number, payload: unknown) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(payload) });
    if (key === "GET /platform/instance-log-settings") return json(200, state.logSettings);
    if (key === "PUT /platform/instance-log-settings") {
      state.logSettings = req.postDataJSON() as LogSettings;
      state.writes.push({ key, body: state.logSettings });
      return json(200, state.logSettings);
    }
    if (key === "GET /model-provider-settings") return json(200, state.providerSettings);
    if (key === "PUT /model-provider-settings") {
      const b = req.postDataJSON() as { auto_test: boolean };
      state.writes.push({ key, body: b });
      state.providerSettings = { ...state.providerSettings, ...b };
      for (const p of providers) {
        if (b.auto_test) {
          p.last_test = {
            ok: false,
            error_class: "auth",
            latency_ms: 87,
            checked_at: "2026-10-25T08:00:00Z",
            automatic: true,
          };
        } else delete p.last_test;
      }
      return json(200, state.providerSettings);
    }
    return route.fallback();
  });
  return state;
}
