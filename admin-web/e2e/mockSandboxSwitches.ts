import type { Page } from "@playwright/test";
import type { components } from "@opengent/sdk";

import { mountRoutes, singletonProp } from "./mockRoute";

type Settings = components["schemas"]["SandboxInstanceSettings"];
type Reapply = components["schemas"]["EgressReapply"];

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
  await mountRoutes(
    page,
    [
      {
        ...singletonProp("/platform/sandbox-instance-settings", "PATCH", state, "settings"),
        "POST /targets/{id}:reapply-egress": (c) => {
          c.record(undefined, true);
          return c.ok({ target_id: c.params[0], ...state.reapply });
        },
      },
    ],
    { writes: state.writes, fallback: true },
  );
  return state;
}
