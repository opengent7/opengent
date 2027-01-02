import type { components } from "@opengent/sdk";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { createQueryClient } from "~/api/queryClient";
import {
  activeRolloutsPollQuery,
  PLATFORM_BATCH_CONCURRENCY,
  plansQuery,
} from "~/features/platform/api";
import { PlansPage } from "~/features/platform/components/PlansPage";
import { i18n } from "~/i18n";

const SAMPLE_PLAN: components["schemas"]["Plan"] = {
  id: "pln_default",
  key: "default",
  name: "Default",
  default_quotas: {
    instances: 20,
    member_instances: 5,
    member_running_instances: 2,
    storage_gib: 100,
  },
  max_projects: 10,
  is_default: true,
  self_service: false,
  allow_saas_sandbox: false,
  allow_relay: false,
};

afterEach(() => {
  vi.restoreAllMocks();
});

describe("plansQuery", () => {
  it("keeps default staleTime without an extended override", () => {
    expect(plansQuery().staleTime).toBeUndefined();
  });

  it("refetches immediately after PlansPage updatePlan mutation invalidates platformKeys.plans()", async () => {
    const user = userEvent.setup();
    const updatedPlan = { ...SAMPLE_PLAN, self_service: true };
    const listPlans = vi
      .spyOn(api.plans, "list")
      .mockResolvedValueOnce({ items: [SAMPLE_PLAN] })
      .mockResolvedValueOnce({ items: [updatedPlan] });
    const updatePlan = vi.spyOn(api.tenants, "updatePlan").mockResolvedValue(updatedPlan);
    const qc = createQueryClient();
    qc.setDefaultOptions({ queries: { retry: false } });

    render(
      <QueryClientProvider client={qc}>
        <PlansPage />
      </QueryClientProvider>,
    );

    const selfServiceSwitch = await screen.findByRole("switch", {
      name: i18n.t("platform:plans.selfService"),
    });
    expect(listPlans).toHaveBeenCalledTimes(1);

    await user.click(selfServiceSwitch);
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() => expect(updatePlan).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(listPlans).toHaveBeenCalledTimes(2));
    qc.clear();
  });

  it("virtualizes large plan lists and edits a selected plan via sheet", async () => {
    const user = userEvent.setup();
    const plans = Array.from({ length: 100 }, (_, i) => ({
      ...SAMPLE_PLAN,
      id: `pln_${i}`,
      key: `plan-${i}`,
      name: `Plan ${i}`,
      is_default: i === 0,
    }));
    vi.spyOn(api.plans, "list").mockResolvedValue({ items: plans });
    const updatePlan = vi
      .spyOn(api.tenants, "updatePlan")
      .mockResolvedValue({ ...plans[0]!, allow_relay: true });
    const qc = createQueryClient();
    qc.setDefaultOptions({ queries: { retry: false } });

    const { container } = render(
      <QueryClientProvider client={qc}>
        <PlansPage />
      </QueryClientProvider>,
    );

    expect(await screen.findByTestId("plan-row-pln_0")).toBeVisible();
    expect(container.querySelectorAll('tbody tr[data-testid^="plan-row-"]').length).toBeLessThan(
      30,
    );
    expect(container.querySelectorAll("input")).toHaveLength(1);

    await user.click(screen.getAllByRole("button", { name: i18n.t("common:actions.edit") })[0]!);
    const relaySwitch = await screen.findByRole("switch", {
      name: i18n.t("platform:plans.allowRelay"),
    });
    await user.click(relaySwitch);
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() => expect(updatePlan).toHaveBeenCalledTimes(1));
    qc.clear();
  });

  it("bounds activeRolloutsPollQuery concurrency to PLATFORM_BATCH_CONCURRENCY while preserving order", async () => {
    let inFlight = 0;
    let maxInFlight = 0;
    vi.spyOn(api.runtimes, "getRollout").mockImplementation(async ({ path }) => {
      inFlight += 1;
      maxInFlight = Math.max(maxInFlight, inFlight);
      await new Promise((r) => setTimeout(r, 10));
      inFlight -= 1;
      return { id: path.rollout, status: "active" } as components["schemas"]["RuntimeRollout"];
    });

    const ids = Array.from({ length: 18 }, (_, i) => `rrl_${i}`);
    const qc = createQueryClient();
    const res = await qc.fetchQuery(activeRolloutsPollQuery(ids));
    expect(res.map((r) => r.id)).toEqual(ids);
    expect(maxInFlight).toBeLessThanOrEqual(PLATFORM_BATCH_CONCURRENCY);
    expect(maxInFlight).toBeGreaterThan(1);
    qc.clear();
  });
});
