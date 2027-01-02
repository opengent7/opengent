import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { machineKeys } from "~/features/machines/api";
import { ProjectMachinesTab } from "~/features/projects/components/ProjectMachinesTab";
import { i18n } from "~/i18n";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));
vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
}));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

type Project = components["schemas"]["Project"];
type Target = components["schemas"]["Target"];

const ACCESS: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const PROJECT: Project = {
  id: "prj_1",
  slug: "core",
  name: "Core",
  description: "",
  status: "active",
  member_count: 1,
  instance_count: 0,
  model_key_issuers: "inherit",
  created_at: "2026-10-01T00:00:00Z",
};

const makeTarget = (over: Partial<Target>): Target => ({
  id: "tgt_a",
  name: "Target A",
  type: "docker",
  access_mode: "agent",
  visibility: "projects",
  project_ids: [],
  min_sandbox_level: "standard",
  labels: {},
  status: "ready",
  nodes_total: 1,
  nodes_ready: 1,
  pool: false,
  created_at: "2026-10-01T00:00:00Z",
  ...over,
});

beforeEach(() => {
  mocks.access.mockReturnValue(ACCESS);
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("ProjectMachinesTab AssignDialog", () => {
  it("preserves server project membership for targets that appear on refetch after toggling another target", async () => {
    const targetA = makeTarget({ id: "tgt_a", name: "Target A", project_ids: [] });
    const targetB = makeTarget({ id: "tgt_b", name: "Target B", project_ids: ["prj_1"] });
    const targetC = makeTarget({ id: "tgt_c", name: "Target C", project_ids: ["prj_1", "prj_2"] });

    let currentTargets: Target[] = [targetA];
    vi.spyOn(api.targets, "list").mockImplementation(async (args) => {
      const projectId = args?.query?.project_id;
      if (projectId) {
        return {
          items: currentTargets.filter((x) => x.project_ids.includes(projectId)),
        } as never;
      }
      return { items: currentTargets } as never;
    });
    const setVisibility = vi
      .spyOn(api.targets, "setVisibility")
      .mockRejectedValueOnce(new Error("partial failure"))
      .mockResolvedValue({} as never);

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const user = userEvent.setup();
    render(
      <QueryClientProvider client={qc}>
        <ProjectMachinesTab tenant="acme" project={PROJECT} />
      </QueryClientProvider>,
    );

    await user.click(
      await screen.findByRole("button", { name: i18n.t("projects:machines.assign") }),
    );
    const checkboxA = await screen.findByRole("checkbox", { name: "Target A" });
    await user.click(checkboxA);
    expect(checkboxA).toBeChecked();

    currentTargets = [targetA, targetB, targetC];
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    const checkboxB = await screen.findByRole("checkbox", { name: "Target B" });
    const checkboxC = await screen.findByRole("checkbox", { name: "Target C" });
    expect(checkboxB).toBeChecked();
    expect(checkboxB).toHaveAttribute("aria-disabled", "true");
    expect(checkboxC).toBeChecked();

    setVisibility.mockClear();
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() => expect(setVisibility).toHaveBeenCalledTimes(1));
    expect(setVisibility).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { target: "tgt_a" },
      body: { mode: "projects", project_ids: ["prj_1"] },
    });
  });

  it("virtualizes and searches large machine lists and saves with bounded concurrency and single predicate invalidation", async () => {
    const manyTargets = Array.from({ length: 120 }, (_, i) =>
      makeTarget({
        id: `tgt_${i}`,
        name: `Worker ${String(i).padStart(3, "0")}`,
        project_ids: ["prj_2"],
      }),
    );
    vi.spyOn(api.targets, "list").mockImplementation(async (args) => {
      const pid = args?.query?.project_id;
      return {
        items: pid ? manyTargets.filter((t) => t.project_ids.includes(pid)) : manyTargets,
      } as never;
    });

    let inFlight = 0;
    let peakInFlight = 0;
    const setVisibility = vi.spyOn(api.targets, "setVisibility").mockImplementation(async () => {
      inFlight++;
      if (inFlight > peakInFlight) peakInFlight = inFlight;
      await new Promise((r) => setTimeout(r, 10));
      inFlight--;
      return {} as never;
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    qc.setQueryData(machineKeys.target("acme", "tgt_0"), manyTargets[0]);
    qc.setQueryData(machineKeys.target("acme", "tgt_115"), manyTargets[115]);
    qc.setQueryData(machineKeys.target("acme", "tgt_50"), manyTargets[50]);
    qc.setQueryData(machineKeys.egressTranslation("acme", "tgt_0"), { ok: true });
    const invalidateSpy = vi.spyOn(qc, "invalidateQueries");

    const user = userEvent.setup();
    render(
      <QueryClientProvider client={qc}>
        <ProjectMachinesTab tenant="acme" project={PROJECT} />
      </QueryClientProvider>,
    );

    await user.click(
      await screen.findByRole("button", { name: i18n.t("projects:machines.assign") }),
    );
    await screen.findByRole("checkbox", { name: "Worker 000" });

    const dialog = screen.getByRole("dialog");
    expect(dialog.querySelectorAll('[role="checkbox"]').length).toBeLessThan(40);

    for (let i = 0; i < 10; i++) {
      const name = `Worker ${String(i).padStart(3, "0")}`;
      await user.click(screen.getByRole("checkbox", { name }));
    }

    const search = screen.getByRole("textbox", {
      name: i18n.t("common:search.placeholderGeneric"),
    });
    await fillInput(user, search, "Worker 115");
    await user.click(await screen.findByRole("checkbox", { name: "Worker 115" }));

    await user.clear(search);
    await fillInput(user, search, "no-such-machine");
    expect(await screen.findByText(i18n.t("common:table.noMatch"))).toBeVisible();
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.clear") }));
    expect(await screen.findByRole("checkbox", { name: "Worker 000" })).toBeChecked();

    invalidateSpy.mockClear();
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() => expect(setVisibility).toHaveBeenCalledTimes(11));
    expect(peakInFlight).toBeLessThanOrEqual(6);
    expect(peakInFlight).toBeGreaterThan(1);

    await waitFor(() => expect(invalidateSpy).toHaveBeenCalledTimes(2));
    expect(qc.getQueryState(machineKeys.target("acme", "tgt_0"))?.isInvalidated).toBe(true);
    expect(qc.getQueryState(machineKeys.target("acme", "tgt_115"))?.isInvalidated).toBe(true);
    expect(qc.getQueryState(machineKeys.target("acme", "tgt_50"))?.isInvalidated).toBe(false);
    expect(qc.getQueryState(machineKeys.egressTranslation("acme", "tgt_0"))?.isInvalidated).toBe(
      false,
    );
  });

  it("rebinds scroll listener cleanly on cached open and reopen with exact 40px row stride", async () => {
    const manyTargets = Array.from({ length: 120 }, (_, i) =>
      makeTarget({
        id: `tgt_${i}`,
        name: `Worker ${String(i).padStart(3, "0")}`,
        project_ids: ["prj_2"],
      }),
    );
    vi.spyOn(api.targets, "list").mockImplementation(async (args) => {
      const pid = args?.query?.project_id;
      return {
        items: pid ? manyTargets.filter((t) => t.project_ids.includes(pid)) : manyTargets,
      } as never;
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    qc.setQueryData(machineKeys.targetList("acme"), { items: manyTargets });

    const user = userEvent.setup();
    render(
      <QueryClientProvider client={qc}>
        <ProjectMachinesTab tenant="acme" project={PROJECT} />
      </QueryClientProvider>,
    );

    const openDialog = async () => {
      await user.click(
        await screen.findByRole("button", { name: i18n.t("projects:machines.assign") }),
      );
      await screen.findByRole("checkbox", { name: "Worker 000" });
      const dialog = screen.getByRole("dialog");
      const scroller = dialog.querySelector<HTMLDivElement>(".max-h-72.overflow-y-auto")!;
      return { dialog, scroller };
    };

    const first = await openDialog();
    const listWrap = first.scroller.firstElementChild as HTMLDivElement;
    expect(listWrap.className).not.toContain("gap-");
    const topPad = Number.parseFloat(listWrap.style.paddingTop || "0");
    const bottomPad = Number.parseFloat(listWrap.style.paddingBottom || "0");
    const renderedCount = first.dialog.querySelectorAll('[role="checkbox"]').length;
    expect(topPad + renderedCount * 40 + bottomPad).toBe(120 * 40);

    first.scroller.scrollTop = 120 * 40;
    fireEvent.scroll(first.scroller);
    expect(await screen.findByRole("checkbox", { name: "Worker 119" })).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.cancel") }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    const second = await openDialog();
    expect(second.scroller.scrollTop).toBe(0);
    expect(screen.getByRole("checkbox", { name: "Worker 000" })).toBeVisible();
    expect(screen.queryByRole("checkbox", { name: "Worker 119" })).toBeNull();

    second.scroller.scrollTop = 120 * 40;
    fireEvent.scroll(second.scroller);
    expect(await screen.findByRole("checkbox", { name: "Worker 119" })).toBeVisible();
  });

  it("clears reverted overrides and prunes unassignable targets on refresh so stale overrides never become dirty", async () => {
    const targetA = makeTarget({ id: "tgt_a", name: "Target A", project_ids: [] });
    const targetB = makeTarget({ id: "tgt_b", name: "Target B", project_ids: [] });
    let currentTargets: Target[] = [targetA, targetB];

    vi.spyOn(api.targets, "list").mockImplementation(async (args) => {
      const pid = args?.query?.project_id;
      return {
        items: pid ? currentTargets.filter((t) => t.project_ids.includes(pid)) : currentTargets,
      } as never;
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const user = userEvent.setup();
    render(
      <QueryClientProvider client={qc}>
        <ProjectMachinesTab tenant="acme" project={PROJECT} />
      </QueryClientProvider>,
    );

    await user.click(
      await screen.findByRole("button", { name: i18n.t("projects:machines.assign") }),
    );
    const checkboxA = await screen.findByRole("checkbox", { name: "Target A" });
    const checkboxB = await screen.findByRole("checkbox", { name: "Target B" });
    const saveBtn = screen.getByRole("button", { name: i18n.t("common:actions.save") });

    await user.click(checkboxA);
    expect(saveBtn).toBeEnabled();
    await user.click(checkboxA);
    expect(saveBtn).toBeDisabled();

    currentTargets = [
      makeTarget({ id: "tgt_a", name: "Target A", project_ids: ["prj_1", "prj_2"] }),
      targetB,
    ];
    await qc.invalidateQueries({ queryKey: machineKeys.targetList("acme") });
    await waitFor(() => expect(screen.getByRole("checkbox", { name: "Target A" })).toBeChecked());
    expect(saveBtn).toBeDisabled();

    await user.click(checkboxB);
    expect(saveBtn).toBeEnabled();

    currentTargets = [
      makeTarget({ id: "tgt_a", name: "Target A", project_ids: ["prj_1", "prj_2"] }),
      makeTarget({ id: "tgt_b", name: "Target B", visibility: "tenant", project_ids: [] }),
    ];
    await qc.invalidateQueries({ queryKey: machineKeys.targetList("acme") });
    await waitFor(() =>
      expect(screen.queryByRole("checkbox", { name: "Target B" })).not.toBeInTheDocument(),
    );
    expect(saveBtn).toBeDisabled();

    currentTargets = [
      makeTarget({ id: "tgt_a", name: "Target A", project_ids: ["prj_1", "prj_2"] }),
      makeTarget({ id: "tgt_b", name: "Target B", visibility: "projects", project_ids: [] }),
    ];
    await qc.invalidateQueries({ queryKey: machineKeys.targetList("acme") });
    const restoredB = await screen.findByRole("checkbox", { name: "Target B" });
    expect(restoredB).not.toBeChecked();
    expect(saveBtn).toBeDisabled();
  });
});
