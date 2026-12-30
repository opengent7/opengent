import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";
import { TenantModelKeysPage } from "~/features/model-keys/components/TenantModelKeysPage";

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  Element.prototype.scrollIntoView ??= () => {};
});

const navigateMock = vi.fn();

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => navigateMock,
}));

vi.mock("~/features/shell/context", () => ({
  useMe: () => ({ user: { id: "usr_1", email: "admin@acme.test", name: "Admin" }, tenants: [] }),
  useCurrentAccess: () => ({
    tenant: { id: "tnt_1", slug: "acme", name: "Acme", status: "active" },
    isSuperAdmin: false,
    tenantRole: "tenant_admin",
    viaPlatform: false,
    managedProjectIds: [],
  }),
  useCurrentTenant: () => ({ id: "tnt_1", slug: "acme", name: "Acme", status: "active" }),
}));

vi.mock("~/features/access/permissions", async (orig) => {
  const mod = await orig<typeof import("~/features/access/permissions")>();
  return {
    ...mod,
    useCan: () => true,
  };
});

afterEach(() => {
  navigateMock.mockReset();
  vi.restoreAllMocks();
});

function setupPage(props: { projectId?: string } = {}) {
  vi.spyOn(api.modelVirtualKeys, "list").mockResolvedValue({
    items: [],
    policy: { enabled: true, gateway_available: true, max_ttl_days: 90, default_ttl_days: 30 },
  } as never);
  vi.spyOn(api.tenants, "get").mockResolvedValue({ security_policy: {} } as never);
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const res = render(
    <QueryClientProvider client={qc}>
      <TenantModelKeysPage tenant="acme" projectId={props.projectId} />
    </QueryClientProvider>,
  );
  return { ...res, qc };
}

describe("TenantModelKeysPage", () => {
  it("defers tenantProjectsQuery on cold mount, loads on filter focus or open, and recovers via refetch after error", async () => {
    const user = userEvent.setup();
    const listProjects = vi
      .spyOn(api.projects, "list")
      .mockRejectedValueOnce(new Error("projects backend timeout"))
      .mockResolvedValueOnce({
        items: [{ id: "prj_1", name: "Alpha Project", slug: "alpha" }],
      } as never);

    const { qc } = setupPage();
    await waitFor(() => expect(api.modelVirtualKeys.list).toHaveBeenCalled());
    expect(listProjects).not.toHaveBeenCalled();

    const projectTrigger = screen.getByRole("combobox", { name: "项目" });
    fireEvent.focus(projectTrigger);
    await waitFor(() =>
      expect(qc.getQueryState(tenantKeys.projects("acme"))?.status).toBe("error"),
    );
    expect(listProjects).toHaveBeenCalledTimes(1);

    await user.click(projectTrigger);
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(2));
    expect(await screen.findByRole("option", { name: "Alpha Project" })).toBeInTheDocument();
  });

  it("fetches tenantProjectsQuery immediately when projectId is deep-linked", async () => {
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_deep", name: "Deep Linked Project", slug: "deep" }],
    } as never);

    setupPage({ projectId: "prj_deep" });
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: "项目" })).toHaveTextContent(
        "Deep Linked Project",
      ),
    );
  });

  it("keeps the project filter popover open without remounting when lazy load resolves more than 60 projects", async () => {
    const user = userEvent.setup();
    let resolveProjects!: (val: unknown) => void;
    const listProjects = vi.spyOn(api.projects, "list").mockImplementation(
      () =>
        new Promise<unknown>((resolve) => {
          resolveProjects = resolve;
        }) as ReturnType<typeof api.projects.list>,
    );

    setupPage();
    await waitFor(() => expect(api.modelVirtualKeys.list).toHaveBeenCalled());
    expect(listProjects).not.toHaveBeenCalled();

    const projectTrigger = screen.getByRole("combobox", { name: "项目" });
    await user.click(projectTrigger);
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
    expect(projectTrigger).toHaveAttribute("aria-expanded", "true");

    resolveProjects({
      items: Array.from({ length: 70 }, (_, idx) => ({
        id: `prj_${idx}`,
        name: `Lazy Project ${String(idx).padStart(3, "0")}`,
        slug: `lazy-project-${idx}`,
      })),
    });

    const option = await screen.findByRole("option", { name: "Lazy Project 000" });
    expect(projectTrigger).toHaveAttribute("aria-expanded", "true");
    await user.click(option);
    expect(navigateMock).toHaveBeenCalled();
  });
});
