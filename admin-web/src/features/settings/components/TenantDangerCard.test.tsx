import type { components } from "@opengent/sdk";
import { QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { toast } from "~/components/ui/toast";
import { TenantDangerCard } from "~/features/settings/components/TenantDangerCard";
import { i18n } from "~/i18n";
import { createTestQueryClient, fillInput } from "~/test/render";

type Tenant = components["schemas"]["Tenant"];

function renderDangerCard(tenant: Tenant) {
  const client = createTestQueryClient();
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/",
    component: () => <TenantDangerCard tenant={tenant} />,
  });
  const router = createRouter({
    routeTree: root.addChildren([page]),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

afterEach(() => vi.restoreAllMocks());

describe("TenantDangerCard", () => {
  it("shows inline ErrorAlert without duplicate error toast when deleting a tenant fails", async () => {
    vi.spyOn(api.tenants, "delete").mockRejectedValue(
      new ApiError(403, "PERMISSION_DENIED", "forbidden"),
    );
    const toastSpy = vi.spyOn(toast, "add");
    const user = userEvent.setup();

    renderDangerCard({
      id: "tnt_1",
      slug: "acme",
      name: "Acme",
      status: "active",
    } as Tenant);

    await user.click(await screen.findByRole("button", { name: i18n.t("settings:danger.delete") }));
    const reasonInput = await screen.findByLabelText(new RegExp(i18n.t("settings:danger.reason")));
    await user.click(reasonInput);
    await user.tab();
    expect(await screen.findByText(i18n.t("settings:danger.reasonRequired"))).toBeVisible();
    await fillInput(user, reasonInput, "Decommissioning test tenant");
    const confirmInput = screen.getByLabelText(
      i18n.t("common:confirm.typeToConfirm", { name: "acme" }),
    );
    await fillInput(user, confirmInput, "acme");
    const submitButtons = screen.getAllByRole("button", {
      name: i18n.t("settings:danger.delete"),
    });
    await waitFor(() => expect(submitButtons.at(-1)!).not.toBeDisabled());
    await user.click(submitButtons.at(-1)!);

    expect(await screen.findByRole("alert")).toBeVisible();
    expect(toastSpy).not.toHaveBeenCalledWith(expect.objectContaining({ type: "error" }));
  });

  it("shows inline ErrorAlert without duplicate error toast when cancelling tenant deletion fails", async () => {
    vi.spyOn(api.tenants, "restore").mockRejectedValue(new ApiError(409, "CONFLICT", "conflict"));
    const toastSpy = vi.spyOn(toast, "add");
    const user = userEvent.setup();

    renderDangerCard({
      id: "tnt_1",
      slug: "acme",
      name: "Acme",
      status: "deleting",
      delete_after: "2026-12-30T00:00:00Z",
    } as Tenant);

    await user.click(await screen.findByRole("button", { name: i18n.t("settings:danger.cancel") }));
    const confirmButtons = await screen.findAllByRole("button", {
      name: i18n.t("settings:danger.cancel"),
    });
    await user.click(confirmButtons.at(-1)!);

    expect(await screen.findByRole("alert")).toBeVisible();
    expect(toastSpy).not.toHaveBeenCalledWith(expect.objectContaining({ type: "error" }));
  });
});
