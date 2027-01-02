import type { components } from "@opengent/sdk";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { createQueryClient } from "~/api/queryClient";
import { plansQuery } from "~/features/platform/api";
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
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("plansQuery", () => {
  it("configures 5m staleTime and avoids redundant refetches across 5 remounts within the stale window", async () => {
    vi.useFakeTimers();
    expect(plansQuery().staleTime).toBe(5 * 60_000);

    const listPlans = vi.spyOn(api.plans, "list").mockResolvedValue({ items: [SAMPLE_PLAN] });
    const qc = createQueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    );

    for (let mount = 0; mount < 5; mount += 1) {
      if (mount > 0) {
        await act(async () => {
          await vi.advanceTimersByTimeAsync(16_000);
        });
      }
      const { result, unmount } = renderHook(() => useQuery(plansQuery()), { wrapper });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(10);
      });
      expect(result.current.data?.items).toHaveLength(1);
      unmount();
    }

    expect(listPlans).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(180_000);
    });
    const stillFresh = renderHook(() => useQuery(plansQuery()), { wrapper });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });
    expect(stillFresh.result.current.data?.items).toHaveLength(1);
    stillFresh.unmount();
    expect(listPlans).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(70_000);
    });
    const afterStaleWindow = renderHook(() => useQuery(plansQuery()), { wrapper });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });
    expect(afterStaleWindow.result.current.data?.items).toHaveLength(1);
    afterStaleWindow.unmount();
    expect(listPlans).toHaveBeenCalledTimes(2);

    qc.clear();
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
});
