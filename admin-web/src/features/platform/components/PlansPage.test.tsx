import "~/i18n";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { PlansPage } from "~/features/platform/components/PlansPage";
import { i18n } from "~/i18n";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("PlansPage", () => {
  it("toggles allow_saas_sandbox and submits it in updatePlan", async () => {
    vi.spyOn(api.plans, "list").mockResolvedValue({
      items: [
        {
          id: "pln_default",
          key: "default",
          name: "Default",
          is_default: true,
          max_projects: 0,
          self_service: false,
          allow_saas_sandbox: false,
          allow_relay: false,
          default_quotas: {
            max_instances: 0,
            max_running_instances: 0,
            max_cpu_millis: 0,
            max_memory_bytes: 0,
            max_storage_bytes: 0,
            member_max_instances: 0,
            member_max_running_instances: 0,
          },
        },
      ],
    } as never);
    const updatePlan = vi.spyOn(api.tenants, "updatePlan").mockResolvedValue({} as never);

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <PlansPage />
      </QueryClientProvider>,
    );

    const sw = await screen.findByRole("switch", {
      name: i18n.t("platform:plans.allowSaasSandbox"),
    });
    expect(sw).toHaveAttribute("aria-checked", "false");
    const maxProjectsInput = screen.getByLabelText(i18n.t("platform:plans.maxProjects"));
    expect(maxProjectsInput).toHaveValue(null);
    expect(maxProjectsInput).toHaveAttribute("placeholder", i18n.t("config:quotas.unlimited"));

    const user = userEvent.setup();
    await user.click(sw);
    expect(sw).toHaveAttribute("aria-checked", "true");

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
    expect(updatePlan).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { plan: "pln_default" },
        body: expect.objectContaining({ allow_saas_sandbox: true, max_projects: 0 }),
      }),
    );
  });
});
