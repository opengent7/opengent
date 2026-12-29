import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { POOL_TENANT } from "~/features/machines/api";
import { TargetDetailPage } from "~/features/machines/components/TargetDetailPage";
import type { AnyTargetTab } from "~/features/machines/search";
import { i18n } from "~/i18n";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
}));
vi.mock("~/features/access/useCan", () => ({ useCan: () => true }));
vi.mock("~/features/shell/context", () => ({
  useCurrentAccess: () => ({ isSuperAdmin: false }),
}));

type Target = components["schemas"]["Target"];
type Node = components["schemas"]["Node"];

function makeTarget(overrides: Partial<Target> = {}): Target {
  return {
    id: "tgt_dk",
    name: "docker-1",
    type: "docker",
    visibility: "tenant",
    project_ids: [],
    min_sandbox_level: "standard",
    labels: {},
    status: "ready",
    nodes_total: 1,
    nodes_ready: 1,
    created_at: "2026-12-01T00:00:00Z",
    ...overrides,
  } as unknown as Target;
}

function makeNode(id = "nod_1"): Node {
  return {
    id,
    hostname: "worker-1",
    status: "ready",
    cordoned: false,
    draining: false,
    firewall_status: "healthy",
    capacity: { cpu_millis: 8000, memory_bytes: 16 * 1024 ** 3, disk_bytes: 100 * 1024 ** 3 },
    used: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
    running_instances: 1,
    os: "linux",
    arch: "amd64",
    kernel: "6.8.0",
    form_factor: "vm",
    kvm: false,
    cgroup_version: "v2",
    firewall_healthy: true,
    sandbox_runtimes: ["runc"],
    agent_version: "0.4.0",
    last_heartbeat_at: "2026-12-08T00:00:00Z",
    created_at: "2026-12-01T00:00:00Z",
  };
}

function createPollingTestClient() {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 15_000, refetchOnWindowFocus: false },
      mutations: { retry: false },
    },
  });
}

beforeEach(() => {
  vi.spyOn(api.targets, "get").mockResolvedValue(makeTarget());
  vi.spyOn(api.targets, "listReclaimablePlacements").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.poolGrants, "list").mockResolvedValue({ items: [] } as never);
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("TargetDetailPage nodesQuery tab-scoped polling", () => {
  it.each<{ tenant: string; tab: AnyTargetTab }>([
    { tenant: "acme", tab: "reclaimable" },
    { tenant: "acme", tab: "access" },
    { tenant: POOL_TENANT, tab: "grants" },
  ])("does not poll listNodes on inactive $tab tab ($tenant)", async ({ tenant, tab }) => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const listNodes = vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [makeNode()] });
    const client = createPollingTestClient();

    render(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant={tenant} targetId="tgt_dk" tab={tab} onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("docker-1")).toBeVisible();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(95_000);
    });

    expect(listNodes).not.toHaveBeenCalled();
  });

  it("pauses 30s polling when leaving nodes tab and immediately refreshes and resumes polling on return", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const listNodes = vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [makeNode()] });
    const client = createPollingTestClient();

    const { rerender } = render(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="nodes" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(1));

    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_100);
    });
    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(2));

    rerender(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="access" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(95_000);
    });
    expect(listNodes).toHaveBeenCalledTimes(2);

    rerender(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="nodes" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(3));

    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_100);
    });
    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(4));
  });

  it("keeps nodesQuery enabled and polling on settings tab so hasNodes delete guard stays accurate", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.spyOn(api.targets, "get").mockResolvedValue(makeTarget({ nodes_total: 0 }));
    const listNodes = vi
      .spyOn(api.targets, "listNodes")
      .mockResolvedValueOnce({ items: [makeNode()] })
      .mockResolvedValueOnce({ items: [] });
    const client = createPollingTestClient();

    render(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="settings" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(1));
    const deleteButton = await screen.findByRole("button", {
      name: i18n.t("machines:delete.action"),
    });
    await waitFor(() => expect(deleteButton).toBeDisabled());
    expect(screen.getByText(i18n.t("machines:delete.hasNodes"))).toBeVisible();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_100);
    });

    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(deleteButton).toBeEnabled());
  });

  it("fetches nodes immediately and enforces hasNodes guard when switching directly from reclaimable to settings", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.spyOn(api.targets, "get").mockResolvedValue(makeTarget({ nodes_total: 0 }));
    const listNodes = vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [makeNode()] });
    const client = createPollingTestClient();

    const { rerender } = render(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="reclaimable" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("docker-1")).toBeVisible();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(65_000);
    });
    expect(listNodes).not.toHaveBeenCalled();

    rerender(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="settings" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(1));
    const deleteButton = await screen.findByRole("button", {
      name: i18n.t("machines:delete.action"),
    });
    await waitFor(() => expect(deleteButton).toBeDisabled());
    expect(screen.getByText(i18n.t("machines:delete.hasNodes"))).toBeVisible();
  });
});
