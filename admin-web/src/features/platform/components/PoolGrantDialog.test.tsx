import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { toast } from "~/components/ui/toast";
import { PoolGrantDialog } from "~/features/platform/components/PoolGrantDialog";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

type Target = components["schemas"]["Target"];

const TARGET: Target = {
  id: "tgt_1",
  name: "Shared Pool A",
  type: "docker",
  status: "ready",
  created_at: "2026-10-20T08:00:00Z",
} as Target;

afterEach(() => vi.restoreAllMocks());

describe("PoolGrantDialog", () => {
  it("defers plansQuery until switching from tenant mode to plan mode", async () => {
    const listPlans = vi.spyOn(api.plans, "list").mockResolvedValue({
      items: [{ id: "pln_1", name: "Pro" } as components["schemas"]["Plan"]],
    });
    vi.spyOn(api.tenants, "list").mockResolvedValue({ items: [] });
    const user = userEvent.setup();

    renderWithQueryClient(<PoolGrantDialog targets={[TARGET]} onClose={vi.fn()} />);

    expect(
      screen.getByRole("combobox", { name: i18n.t("platform:pool.grants.kinds.tenant") }),
    ).toBeVisible();
    expect(listPlans).not.toHaveBeenCalled();

    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:pool.grants.kinds.plan") }),
    );
    await waitFor(() => expect(listPlans).toHaveBeenCalledTimes(1));
  });

  it("renders inline ErrorAlert without firing a duplicate error toast on submit failure", async () => {
    vi.spyOn(api.plans, "list").mockResolvedValue({
      items: [{ id: "pln_1", name: "Pro" } as components["schemas"]["Plan"]],
    });
    vi.spyOn(api.tenants, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.poolGrants, "create").mockRejectedValue(
      new ApiError(409, "ALREADY_EXISTS", "grant already exists"),
    );
    const toastSpy = vi.spyOn(toast, "add");
    const user = userEvent.setup();

    renderWithQueryClient(<PoolGrantDialog targets={[TARGET]} onClose={vi.fn()} />);

    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:pool.grants.kinds.plan") }),
    );
    const planCombo = await screen.findByRole("combobox", {
      name: i18n.t("platform:pool.grants.kinds.plan"),
    });
    await waitFor(() => expect(planCombo).not.toBeDisabled());
    await user.click(planCombo);
    await user.click(await screen.findByRole("option", { name: "Pro" }));

    await user.click(screen.getByRole("button", { name: i18n.t("platform:pool.grants.add") }));

    expect(await screen.findByRole("alert")).toBeVisible();
    expect(toastSpy).not.toHaveBeenCalledWith(expect.objectContaining({ type: "error" }));
  });
});
