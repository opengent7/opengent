import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { TooltipProvider } from "~/components/ui/tooltip";
import { PoolPage } from "~/features/platform/components/PoolPage";
import { i18n } from "~/i18n";
import { Profile, trackSearchRenders } from "~/test/searchRenders";

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  Element.prototype.scrollIntoView ??= () => {};
});

const mocks = vi.hoisted(() => ({ wizard: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
}));

vi.mock("~/features/machines/components/ConnectTargetWizard", () => ({
  ConnectTargetWizard: (props: { tenant: string; pool?: boolean; open: boolean }) => {
    mocks.wizard(props);
    return null;
  },
}));

type Target = components["schemas"]["Target"];
type PoolGrant = components["schemas"]["PoolGrant"];

const POOL_TARGET: Target = {
  id: "tgt_pool",
  name: "pool-gvisor-1",
  type: "docker",
  access_mode: "agent",
  visibility: "tenant",
  project_ids: [],
  min_sandbox_level: "gvisor",
  labels: {},
  status: "ready",
  nodes_total: 2,
  nodes_ready: 1,
  pool: false,
  created_at: "2026-10-20T08:00:00Z",
};

const TENANT_GRANT: PoolGrant = {
  id: "pgr_tenant",
  target_id: "tgt_pool",
  target_name: "pool-gvisor-1",
  tenant_id: "tnt_acme",
  tenant_name: "Acme",
  created_at: "2026-10-20T08:00:00Z",
};

const PLAN_GRANT: PoolGrant = {
  id: "pgr_plan",
  target_id: "tgt_pool",
  target_name: "pool-gvisor-1",
  plan_id: "pln_default",
  plan_name: "Default",
  created_at: "2026-10-20T08:00:00Z",
};

function setup(props?: React.ComponentProps<typeof PoolPage>) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <TooltipProvider>
        <PoolPage {...props} />
      </TooltipProvider>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
  mocks.wizard.mockClear();
});

describe("PoolPage", () => {
  it("lists pool machines through the platform-pool tenant header and their grants", async () => {
    const list = vi.spyOn(api.targets, "list").mockResolvedValue({ items: [POOL_TARGET] });
    vi.spyOn(api.poolGrants, "list").mockResolvedValue({ items: [TENANT_GRANT, PLAN_GRANT] });
    setup();

    const machines = await screen.findByRole("region", {
      name: i18n.t("platform:pool.machines.title"),
    });
    expect(screen.getByText(i18n.t("platform:pool.gvisorCompatTitle"))).toBeVisible();
    expect(screen.getByText(i18n.t("platform:pool.gvisorCompatDescription"))).toBeVisible();
    expect(screen.getByText(i18n.t("platform:pool.gvisorCompatDescription"))).toHaveTextContent(
      /Docker.*K8s|Kubernetes.*模式 A|Mode A/i,
    );
    expect(screen.getByText(i18n.t("platform:pool.gvisorCompatDescription"))).toHaveTextContent(
      /模式 B|Mode B/i,
    );
    const row = await within(machines).findByRole("row", { name: /pool-gvisor-1/ });
    expect(within(row).getByText("1 / 2 就绪")).toBeVisible();
    expect(within(row).getByText(i18n.t("machines:sandboxLevels.gvisor"))).toBeVisible();
    expect(list).toHaveBeenCalledWith(
      expect.objectContaining({
        query: { project_id: undefined },
        headers: { "X-OpenGent-Tenant": "platform-pool" },
      }),
    );

    const grants = screen.getByRole("region", { name: i18n.t("platform:pool.grants.title") });
    expect(await within(grants).findByRole("row", { name: /Acme/ })).toHaveTextContent(
      i18n.t("platform:pool.grants.kinds.tenant"),
    );
    expect(within(grants).getByRole("row", { name: /Default/ })).toHaveTextContent(
      i18n.t("platform:pool.grants.kinds.plan"),
    );
    expect(mocks.wizard).not.toHaveBeenCalled();

    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: i18n.t("platform:pool.connect") }));
    await waitFor(() =>
      expect(mocks.wizard).toHaveBeenCalledWith(
        expect.objectContaining({ tenant: "platform-pool", pool: true, open: true }),
      ),
    );
  });

  it("creates a tenant grant for the selected machine", async () => {
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [POOL_TARGET] });
    const grantsList = vi.spyOn(api.poolGrants, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.tenants, "list").mockResolvedValue({
      items: [
        {
          id: "tnt_acme",
          slug: "acme",
          name: "Acme",
          status: "active",
          plan_id: "pln_default",
          default_locale: "zh-CN",
          default_timezone: "Asia/Shanghai",
          quota_overrides: {},
          quotas: {},
          branding: {},
          security_policy: {},
          created_at: "2026-10-20T08:00:00Z",
        } as components["schemas"]["Tenant"],
      ],
    });
    vi.spyOn(api.plans, "list").mockResolvedValue({ items: [] });
    const create = vi.spyOn(api.poolGrants, "create").mockResolvedValue(TENANT_GRANT);
    const user = userEvent.setup();
    setup();

    const machines = await screen.findByRole("region", {
      name: i18n.t("platform:pool.machines.title"),
    });
    const row = await within(machines).findByRole("row", { name: /pool-gvisor-1/ });
    await user.click(within(row).getByRole("button", { name: i18n.t("platform:pool.grants.add") }));

    const dialog = await screen.findByRole("dialog", {
      name: i18n.t("platform:pool.grants.addTitle"),
    });
    const submit = within(dialog).getByRole("button", { name: i18n.t("platform:pool.grants.add") });
    expect(submit).toBeDisabled();
    await user.click(
      within(dialog).getByRole("combobox", { name: i18n.t("platform:pool.grants.kinds.tenant") }),
    );
    await user.click(await screen.findByRole("option", { name: "Acme (acme)" }));
    await user.click(submit);

    await waitFor(() =>
      expect(create).toHaveBeenCalledWith({
        body: { target_id: "tgt_pool", tenant_id: "tnt_acme" },
      }),
    );
    await waitFor(() => expect(grantsList).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("revokes a grant only after confirmation", async () => {
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [POOL_TARGET] });
    vi.spyOn(api.poolGrants, "list").mockResolvedValue({ items: [TENANT_GRANT] });
    const remove = vi.spyOn(api.poolGrants, "delete").mockResolvedValue(undefined);
    const user = userEvent.setup();
    setup();

    const grants = await screen.findByRole("region", {
      name: i18n.t("platform:pool.grants.title"),
    });
    const row = await within(grants).findByRole("row", { name: /Acme/ });
    await user.click(
      within(row).getByRole("button", { name: i18n.t("platform:pool.grants.revoke") }),
    );
    expect(remove).not.toHaveBeenCalled();

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Acme");
    await user.click(
      within(dialog).getByRole("button", { name: i18n.t("platform:pool.grants.revoke") }),
    );
    await waitFor(() =>
      expect(remove).toHaveBeenCalledWith({ path: { pool_grant: "pgr_tenant" } }),
    );
  });
  it("resets all machine filters atomically in controlled URL mode while preserving grantTarget", async () => {
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [POOL_TARGET] });
    vi.spyOn(api.poolGrants, "list").mockResolvedValue({ items: [TENANT_GRANT] });
    const onSearchChange = vi.fn();
    const user = userEvent.setup();
    setup({
      search: {
        q: "nonexistent",
        type: "docker",
        status: "ready",
        role: "instances",
        grantTarget: "tgt_pool",
      },
      onSearchChange,
    });

    const resetBtn = await screen.findByRole("button", {
      name: i18n.t("common:actions.resetFilters"),
    });
    await user.click(resetBtn);
    expect(onSearchChange).toHaveBeenCalledTimes(1);
    expect(onSearchChange).toHaveBeenCalledWith({
      q: undefined,
      type: undefined,
      status: undefined,
      role: undefined,
      grantTarget: "tgt_pool",
    });
  });

  it("isolates machine search keystrokes from tables and filters via precomputed haystacks", async () => {
    const checkSearchRenders = trackSearchRenders();
    const machines: Target[] = Array.from({ length: 20 }, (_, i) => {
      const labels: Record<string, string> = i === 7 ? { zone: "ap-east-1" } : {};
      return {
        ...POOL_TARGET,
        id: `tgt_${i}`,
        name: i === 7 ? "abcdef-host" : `pool-host-${i}`,
        labels,
      };
    });
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: machines });
    vi.spyOn(api.poolGrants, "list").mockResolvedValue({ items: [TENANT_GRANT] });
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <TooltipProvider>
          <Profile>
            <PoolPage />
          </Profile>
        </TooltipProvider>
      </QueryClientProvider>,
    );

    const machinesRegion = await screen.findByRole("region", {
      name: i18n.t("platform:pool.machines.title"),
    });
    await within(machinesRegion).findByText("abcdef-host");

    vi.useFakeTimers();
    try {
      checkSearchRenders();
      act(() => vi.advanceTimersByTime(300));
      expect(within(machinesRegion).getByText("abcdef-host")).toBeVisible();
      expect(within(machinesRegion).queryByText("pool-host-0")).toBeNull();

      const clearBtn = within(machinesRegion).getByRole("button", {
        name: i18n.t("common:actions.resetFilters"),
      });
      fireEvent.click(clearBtn);
      expect(within(machinesRegion).getByText("pool-host-0")).toBeVisible();
    } finally {
      vi.useRealTimers();
    }
  });
});
