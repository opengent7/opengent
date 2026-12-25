import "~/i18n";

import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vite-plus/test";

import { PlatformSetupChecklist } from "~/features/platform/components/PlatformSetupChecklist";
import { i18n } from "~/i18n";

afterEach(() => {
  cleanup();
});

function renderChecklist(
  runtimes: Parameters<typeof PlatformSetupChecklist>[0]["runtimes"],
  settings: Parameters<typeof PlatformSetupChecklist>[0]["settings"],
) {
  const root = createRootRoute({
    component: () => (
      <div data-testid="checklist-mount">
        <PlatformSetupChecklist runtimes={runtimes} settings={settings} />
      </div>
    ),
  });
  const rtRoute = createRoute({ getParentRoute: () => root, path: "/platform/runtimes" });
  const settingsRoute = createRoute({ getParentRoute: () => root, path: "/platform/settings" });
  const router = createRouter({
    routeTree: root.addChildren([rtRoute, settingsRoute]),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  return { ...render(<RouterProvider router={router} />), router };
}

describe("PlatformSetupChecklist", () => {
  it("shows missing runtime, localhost env_domain and verification items and hides when all ready", async () => {
    renderChecklist([], {
      public_url: "https://opengent.example.com",
      env_domain: "env.localhost",
    } as never);

    expect(await screen.findByText(i18n.t("platform:overview.setup.title"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("platform:overview.setup.runtimeTitle"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("platform:overview.setup.envDomainTitle"))).toBeInTheDocument();
    expect(
      screen.getByText(i18n.t("platform:overview.setup.verificationTitle")),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("link", { name: i18n.t("platform:overview.setup.verificationAction") }),
    ).toHaveAttribute("href", "/platform/runtimes?tab=policy");

    cleanup();

    const { router } = renderChecklist(
      [{ id: "rtv_1", version: "0.1.13", status: "published", is_default: true } as never],
      {
        public_url: "https://opengent.example.com",
        env_domain: "env.opengent.example.com",
        verification: { tenant_id: "tnt_1", project_id: "prj_1", owner_id: "usr_1" },
      } as never,
    );
    await router.load();
    await screen.findByTestId("checklist-mount");
    expect(screen.queryByText(i18n.t("platform:overview.setup.title"))).not.toBeInTheDocument();
  });
});
