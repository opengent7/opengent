import type { Page } from "@playwright/test";
import type { components } from "@opengent/sdk";

import { mountRoutes, singletonProp } from "./mockRoute";

type ProviderSettings = components["schemas"]["ModelProviderSettings"];
type LogSettings = components["schemas"]["InstanceLogSettings"];
type SecretEnvSettings = components["schemas"]["SecretEnvSettings"];

export type VisibilitySwitchesMockState = {
  providerSettings: ProviderSettings;
  logSettings: LogSettings;
  secretEnvSettings: SecretEnvSettings;
  writes: { key: string; body: unknown }[];
};

export async function mockVisibilitySwitches(
  page: Page,
  providers: Record<string, unknown>[] = [],
): Promise<VisibilitySwitchesMockState> {
  const state: VisibilitySwitchesMockState = {
    providerSettings: { auto_test: false, auto_test_interval_minutes: 360 },
    logSettings: { redact_secrets: true },
    secretEnvSettings: {
      bindable_t3code_env_names: [],
      candidates: ["T3CODE_CODEX_LAUNCH_ARGS"],
    },
    writes: [],
  };
  await mountRoutes(
    page,
    [
      {
        ...singletonProp("/platform/instance-log-settings", "PUT", state, "logSettings"),
        ...singletonProp("/platform/secret-env-settings", "PUT", state, "secretEnvSettings"),
        ...singletonProp("/model-provider-settings", "PUT", state, "providerSettings", (patch) => {
          for (const p of providers) {
            if (patch.auto_test) {
              p.last_test = {
                ok: false,
                error_class: "auth",
                latency_ms: 87,
                checked_at: "2026-10-25T08:00:00Z",
                automatic: true,
              };
            } else delete p.last_test;
          }
        }),
      },
    ],
    { writes: state.writes, fallback: true },
  );
  return state;
}
