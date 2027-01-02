import { fillInput } from "~/test/render";
import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { ReclaimablePlacementsCard } from "~/features/machines/components/ReclaimablePlacementsCard";
import { i18n } from "~/i18n";

vi.mock("~/features/shell/context", () => ({
  useCurrentAccess: (): TenantAccess => ({
    tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
    isSuperAdmin: false,
    tenantRole: "tenant_admin",
    viaPlatform: false,
    managedProjectIds: [],
  }),
  useCurrentTenant: () => ({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    default_timezone: "UTC",
    security_policy: {},
  }),
  useMe: () => ({
    user: { id: "usr_admin", email: "admin@acme.test", name: "Admin", is_super_admin: false },
  }),
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function renderPanel(tenant = "acme", targetId = "tgt_1") {
  const rootRoute = createRootRoute({ component: Outlet });
  const targetRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/targets/$targetId",
    component: () => <ReclaimablePlacementsCard tenant={tenant} targetId={targetId} />,
  });
  const instRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/instances/$instanceId",
    component: () => null,
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([targetRoute, instRoute]),
    history: createMemoryHistory({ initialEntries: [`/t/${tenant}/targets/${targetId}`] }),
  });
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return qc;
}

const ITEMS: components["schemas"]["ReclaimablePlacementItem"][] = [
  {
    resource_kind: "placement",
    resource_id: "plm_01manual",
    instance_id: "ins_1",
    target_id: "tgt_1",
    original_project_id: "prj_1",
    reclaim_kind: "d079_manual_recovery_volumes",
    state: "retired_awaiting_recovery_release",
    data_generation: 3,
    provider_handle: "sbx-vol-99",
    created_at: "2026-12-27T10:00:00Z",
  },
  {
    resource_kind: "transition",
    resource_id: "trp_01drift",
    instance_id: "ins_2",
    target_id: "tgt_1",
    original_project_id: "prj_1",
    reclaim_kind: "orphan_transition",
    state: "unknown",
    data_generation: 2,
    dispatch_revision: 4,
    created_at: "2026-12-27T11:00:00Z",
  },
];

describe("ReclaimablePlacementsCard", () => {
  it("lists reclaimable resources and requires note plus exact resource ID to destroy manual recovery volumes", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.targets, "listReclaimablePlacements").mockResolvedValue({ items: ITEMS });
    const destroySpy = vi
      .spyOn(api.targets, "destroyReclaimablePlacement")
      .mockResolvedValue(undefined as never);

    renderPanel();

    expect(await screen.findByText("plm_01manual")).toBeVisible();
    expect(screen.getByText("trp_01drift")).toBeVisible();
    expect(screen.getByText("sbx-vol-99")).toBeVisible();

    const row = screen.getByRole("row", { name: /plm_01manual/ });
    await user.click(
      within(row).getByRole("button", { name: i18n.t("machines:reclaimable.resolveAction") }),
    );

    const dialog = await screen.findByRole("dialog");
    const confirmBtn = within(dialog).getByRole("button", {
      name: i18n.t("machines:reclaimable.dialog.confirmDestroy"),
    });
    expect(confirmBtn).toBeDisabled();

    await fillInput(
      user,
      within(dialog).getByLabelText(i18n.t("machines:reclaimable.dialog.noteLabel")),
      "Backup exported and verified",
    );
    expect(confirmBtn).toBeDisabled();

    await fillInput(
      user,
      within(dialog).getByLabelText(
        i18n.t("common:confirm.typeToConfirm", { name: "plm_01manual" }),
      ),
      "plm_01manual",
    );
    expect(confirmBtn).toBeEnabled();
    await user.click(confirmBtn);

    await waitFor(() =>
      expect(destroySpy).toHaveBeenCalledWith(
        expect.objectContaining({
          path: { target: "tgt_1", resource: "plm_01manual" },
          headers: expect.objectContaining({ "X-OpenGent-Tenant": "acme" }),
          body: {
            resource_kind: "placement",
            reclaim_kind: "d079_manual_recovery_volumes",
            verification_conclusion: "d079_data_exported_or_disposal_authorized",
            verification_note: "Backup exported and verified",
          },
        }),
      ),
    );
  });

  it("sends expected_dispatch_revision when reconciling a transition record", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.targets, "listReclaimablePlacements").mockResolvedValue({ items: ITEMS });
    const destroySpy = vi
      .spyOn(api.targets, "destroyReclaimablePlacement")
      .mockResolvedValue(undefined as never);

    renderPanel();

    const row = await screen.findByRole("row", { name: /trp_01drift/ });
    await user.click(
      within(row).getByRole("button", { name: i18n.t("machines:reclaimable.resolveAction") }),
    );

    const dialog = await screen.findByRole("dialog");
    expect(
      within(dialog).getByLabelText(i18n.t("machines:reclaimable.dialog.dispatchRevisionLabel")),
    ).toHaveValue(4);
    await fillInput(
      user,
      within(dialog).getByLabelText(i18n.t("machines:reclaimable.dialog.noteLabel")),
      "No container found",
    );
    await fillInput(
      user,
      within(dialog).getByLabelText(
        i18n.t("common:confirm.typeToConfirm", { name: "trp_01drift" }),
      ),
      "trp_01drift",
    );
    await user.click(
      within(dialog).getByRole("button", {
        name: i18n.t("machines:reclaimable.dialog.confirmReconcile"),
      }),
    );

    await waitFor(() =>
      expect(destroySpy).toHaveBeenCalledWith(
        expect.objectContaining({
          path: { target: "tgt_1", resource: "trp_01drift" },
          headers: expect.objectContaining({ "X-OpenGent-Tenant": "acme" }),
          body: {
            resource_kind: "transition",
            reclaim_kind: "orphan_transition",
            verification_conclusion: "all_resources_absent",
            verification_note: "No container found",
            expected_dispatch_revision: 4,
          },
        }),
      ),
    );
  });
});
