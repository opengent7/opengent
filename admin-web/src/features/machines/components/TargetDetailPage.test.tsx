import type { components } from "@opengent/sdk";
import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import { machineKeys, POOL_TENANT } from "~/features/machines/api";
import { TargetDetailPage } from "~/features/machines/components/TargetDetailPage";
import type { AnyTargetTab } from "~/features/machines/search";
import { i18n } from "~/i18n";

const accessState = vi.hoisted(() => ({ isSuperAdmin: false }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
}));
vi.mock("~/features/access/useCan", () => ({ useCan: () => true }));
vi.mock("~/features/shell/context", () => ({
  useCurrentAccess: () => ({ isSuperAdmin: accessState.isSuperAdmin }),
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

function makeNode(id = "nod_1", hostname = "worker-1"): Node {
  return {
    id,
    hostname,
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

function createDeferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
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
  accessState.isSuperAdmin = false;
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
      void client.refetchQueries({ queryKey: machineKeys.nodes("acme", "tgt_dk") });
      await Promise.resolve();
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

  it("reuses cached nodes on quick (<15s) tab switch back to nodes and refetches once stale (>15s)", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const listNodes = vi
      .spyOn(api.targets, "listNodes")
      .mockResolvedValueOnce({ items: [makeNode("nod_1", "worker-1")] })
      .mockResolvedValueOnce({ items: [makeNode("nod_2", "worker-2")] });
    const client = createPollingTestClient();

    const { rerender } = render(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="nodes" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("worker-1")).toBeVisible();
    expect(listNodes).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_000);
    });
    rerender(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="reclaimable" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(3_000);
    });
    rerender(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="nodes" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    expect(screen.getByText("worker-1")).toBeVisible();
    expect(listNodes).toHaveBeenCalledTimes(1);

    rerender(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="reclaimable" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(16_000);
    });
    rerender(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="nodes" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(2));
    expect(await screen.findByText("worker-2")).toBeVisible();
  });

  it("refetches stale (>15s) nodes when returning to settings and fails closed while fetching or after error", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.spyOn(api.targets, "get").mockResolvedValue(makeTarget({ nodes_total: 0 }));
    const deferredRefetch = createDeferred<{ items: Node[] }>();
    const listNodes = vi
      .spyOn(api.targets, "listNodes")
      .mockResolvedValueOnce({ items: [] })
      .mockImplementationOnce(() => deferredRefetch.promise)
      .mockResolvedValueOnce({ items: [] });
    const client = createPollingTestClient();

    const { rerender } = render(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="nodes" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(1));

    rerender(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="reclaimable" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(16_000);
    });
    expect(listNodes).toHaveBeenCalledTimes(1);

    rerender(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="settings" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(2));
    const deleteButton = await screen.findByRole("button", {
      name: i18n.t("machines:delete.action"),
    });
    expect(deleteButton).toBeDisabled();

    await act(async () => {
      deferredRefetch.reject(new Error("nodes unavailable"));
      await Promise.resolve();
    });

    await waitFor(() => expect(deleteButton).toBeDisabled());

    await act(async () => {
      await client.refetchQueries({ queryKey: machineKeys.nodes("acme", "tgt_dk") });
    });

    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(3));
    await waitFor(() => expect(deleteButton).toBeEnabled());
  });

  it("enables nodesQuery once on settings tab for hasNodes delete guard without 30s background polling", async () => {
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
      await vi.advanceTimersByTimeAsync(95_000);
    });

    expect(listNodes).toHaveBeenCalledTimes(1);

    await act(async () => {
      await client.refetchQueries({ queryKey: machineKeys.nodes("acme", "tgt_dk") });
    });

    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(deleteButton).toBeEnabled());
  });

  it("keeps delete disabled before deferred nodesQuery resolves when switching from reclaimable to settings", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.spyOn(api.targets, "get").mockResolvedValue(makeTarget({ nodes_total: 0 }));
    const deferredNodes = createDeferred<{ items: Node[] }>();
    const listNodes = vi
      .spyOn(api.targets, "listNodes")
      .mockImplementationOnce(() => deferredNodes.promise);
    const client = createPollingTestClient();

    const { rerender } = render(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="reclaimable" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("docker-1")).toBeVisible();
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
    expect(deleteButton).toBeDisabled();

    await act(async () => {
      deferredNodes.resolve({ items: [makeNode()] });
      await Promise.resolve();
    });

    await waitFor(() => expect(screen.getByText(i18n.t("machines:delete.hasNodes"))).toBeVisible());
    expect(deleteButton).toBeDisabled();
  });

  it("blocks ConfirmDialog submission while a nodes refetch is in flight, failed, or returns nodes", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.spyOn(api.targets, "get").mockResolvedValue(makeTarget({ nodes_total: 0 }));
    const deleteSpy = vi.spyOn(api.targets, "delete").mockResolvedValue(undefined as never);
    const inFlightPoll = createDeferred<{ items: Node[] }>();
    const listNodes = vi
      .spyOn(api.targets, "listNodes")
      .mockResolvedValueOnce({ items: [] })
      .mockImplementationOnce(() => inFlightPoll.promise)
      .mockResolvedValueOnce({ items: [makeNode()] })
      .mockResolvedValueOnce({ items: [] })
      .mockResolvedValueOnce({ items: [] });
    const client = createPollingTestClient();

    render(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="settings" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(1));
    const openDeleteButton = await screen.findByRole("button", {
      name: i18n.t("machines:delete.action"),
    });
    await waitFor(() => expect(openDeleteButton).toBeEnabled());

    fireEvent.click(openDeleteButton);
    const dialog = await screen.findByRole("alertdialog");
    const confirmInput = within(dialog).getByRole("textbox");
    fireEvent.change(confirmInput, { target: { value: "docker-1" } });
    const confirmButton = within(dialog).getByRole("button", {
      name: i18n.t("machines:delete.action"),
    });
    expect(confirmButton).toBeEnabled();

    await act(async () => {
      void client.refetchQueries({ queryKey: machineKeys.nodes("acme", "tgt_dk") });
      await Promise.resolve();
    });
    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(confirmButton).toBeDisabled());
    fireEvent.keyDown(confirmInput, { key: "Enter" });
    expect(deleteSpy).not.toHaveBeenCalled();

    await act(async () => {
      inFlightPoll.reject(new Error("poll failed"));
      await Promise.resolve();
    });
    await waitFor(() => expect(confirmButton).toBeDisabled());
    fireEvent.keyDown(confirmInput, { key: "Enter" });
    expect(deleteSpy).not.toHaveBeenCalled();

    await act(async () => {
      await client.refetchQueries();
    });
    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(3));
    await waitFor(() => expect(confirmButton).toBeDisabled());
    fireEvent.keyDown(confirmInput, { key: "Enter" });
    expect(deleteSpy).not.toHaveBeenCalled();

    await act(async () => {
      await client.refetchQueries();
    });
    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(4));
    await waitFor(() => expect(confirmButton).toBeEnabled());
    fireEvent.click(confirmButton);
    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(5));
    await waitFor(() => expect(deleteSpy).toHaveBeenCalledTimes(1));
  });

  it("refetches nodes immediately on direct Nodes -> Settings switch within staleTime, blocks Delete when a node enrolled, and runs 0 background polls on Settings", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.spyOn(api.targets, "get").mockResolvedValue(makeTarget({ nodes_total: 0 }));
    const deferredFresh = createDeferred<{ items: Node[] }>();
    const listNodes = vi
      .spyOn(api.targets, "listNodes")
      .mockResolvedValueOnce({ items: [] })
      .mockImplementationOnce(() => deferredFresh.promise);
    const client = createPollingTestClient();

    const { rerender } = render(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="nodes" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(1));

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });

    rerender(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="settings" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    const deleteButton = await screen.findByRole("button", {
      name: i18n.t("machines:delete.action"),
    });
    expect(deleteButton).toBeDisabled();
    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(2));
    expect(deleteButton).toBeDisabled();

    await act(async () => {
      deferredFresh.resolve({ items: [makeNode("nod_enrolled", "worker-enrolled")] });
      await Promise.resolve();
    });

    await waitFor(() => expect(screen.getByText(i18n.t("machines:delete.hasNodes"))).toBeVisible());
    expect(deleteButton).toBeDisabled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(95_000);
    });
    expect(listNodes).toHaveBeenCalledTimes(2);
  });

  it("blocks deletion during ConfirmDialog submit if a node enrolls after Settings loaded", async () => {
    vi.spyOn(api.targets, "get").mockResolvedValue(makeTarget({ nodes_total: 0 }));
    const deleteSpy = vi.spyOn(api.targets, "delete").mockResolvedValue(undefined as never);
    const listNodes = vi
      .spyOn(api.targets, "listNodes")
      .mockResolvedValueOnce({ items: [] })
      .mockResolvedValueOnce({ items: [makeNode("nod_race", "worker-race")] });
    const client = createPollingTestClient();

    render(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_dk" tab="settings" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(1));
    const openDeleteButton = await screen.findByRole("button", {
      name: i18n.t("machines:delete.action"),
    });
    await waitFor(() => expect(openDeleteButton).toBeEnabled());

    fireEvent.click(openDeleteButton);
    const dialog = await screen.findByRole("alertdialog");
    const confirmInput = within(dialog).getByRole("textbox");
    fireEvent.change(confirmInput, { target: { value: "docker-1" } });
    const confirmButton = within(dialog).getByRole("button", {
      name: i18n.t("machines:delete.action"),
    });
    expect(confirmButton).toBeEnabled();

    fireEvent.click(confirmButton);
    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(confirmButton).toBeDisabled());
    expect(deleteSpy).not.toHaveBeenCalled();
    expect(screen.getByText(i18n.t("machines:delete.hasNodes"))).toBeVisible();
  });

  it("preserves sandbox target delete protection without requiring nodesQuery", async () => {
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [],
      relay_available: false,
      relay_selectable: false,
    });
    const listNodes = vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });

    vi.spyOn(api.targets, "get").mockResolvedValue(
      makeTarget({
        id: "tgt_sb",
        name: "sandbox-1",
        type: "sandbox",
        nodes_total: 0,
        sandbox: {
          driver: "e2b",
          hosting: "saas",
          egress_mode: "platform",
          egress_modes: ["platform"],
          capabilities: { egress_profiles: false },
          running_instances: 0,
        } as unknown as Target["sandbox"],
      }),
    );

    const client = createPollingTestClient();
    const { unmount } = render(
      <QueryClientProvider client={client}>
        <TargetDetailPage tenant="acme" targetId="tgt_sb" tab="settings" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );

    const deleteButton = await screen.findByRole("button", {
      name: i18n.t("machines:delete.action"),
    });
    expect(deleteButton).toBeEnabled();
    expect(listNodes).not.toHaveBeenCalled();
    unmount();

    vi.spyOn(api.targets, "get").mockResolvedValue(
      makeTarget({
        id: "tgt_sb_busy",
        name: "sandbox-busy",
        type: "sandbox",
        nodes_total: 0,
        sandbox: {
          driver: "e2b",
          hosting: "saas",
          egress_mode: "platform",
          egress_modes: ["platform"],
          capabilities: { egress_profiles: false },
          running_instances: 2,
        } as unknown as Target["sandbox"],
      }),
    );

    render(
      <QueryClientProvider client={createPollingTestClient()}>
        <TargetDetailPage
          tenant="acme"
          targetId="tgt_sb_busy"
          tab="settings"
          onTabChange={vi.fn()}
        />
      </QueryClientProvider>,
    );

    const busyDeleteButton = await screen.findByRole("button", {
      name: i18n.t("machines:delete.action"),
    });
    expect(busyDeleteButton).toBeDisabled();
    expect(screen.getByText(i18n.t("machines:delete.hasInstances"))).toBeVisible();
    expect(listNodes).not.toHaveBeenCalled();
  });
});

describe("TargetDetailPage folded builder settings", () => {
  it("folds pool Docker role into SettingsCard and saves in one api.targets.update call", async () => {
    accessState.isSuperAdmin = true;
    const poolTarget = makeTarget({
      id: "tgt_pool",
      name: "builder-1",
      min_sandbox_level: "gvisor",
      role: "instances",
    });
    vi.spyOn(api.targets, "get").mockResolvedValue(poolTarget);
    vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
    const update = vi
      .spyOn(api.targets, "update")
      .mockResolvedValue({ ...poolTarget, name: "builder-renamed", role: "builder" });

    const user = userEvent.setup();
    render(
      <QueryClientProvider client={createPollingTestClient()}>
        <TargetDetailPage
          tenant={POOL_TENANT}
          targetId="tgt_pool"
          tab="settings"
          onTabChange={vi.fn()}
        />
      </QueryClientProvider>,
    );

    const saveButtons = await screen.findAllByRole("button", {
      name: i18n.t("common:actions.save"),
    });
    expect(saveButtons).toHaveLength(1);
    expect(saveButtons[0]).toBeDisabled();

    const nameInput = screen.getByLabelText(i18n.t("machines:fields.name"));
    await user.clear(nameInput);
    await fillInput(user, nameInput, "builder-renamed");
    await user.click(
      screen.getByRole("button", { name: i18n.t("machines:builder.roles.builder") }),
    );
    expect(screen.getByText(i18n.t("machines:builder.roleHelp.builder"))).toBeVisible();
    await user.click(saveButtons[0]!);

    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        path: { target: "tgt_pool" },
        headers: { "X-OpenGent-Tenant": POOL_TENANT },
        body: {
          name: "builder-renamed",
          labels: {},
          min_sandbox_level: "gvisor",
          role: "builder",
        },
      }),
    );
  });

  it("explains INVALID_STATE inline when instances remain on a pool machine", async () => {
    accessState.isSuperAdmin = true;
    vi.spyOn(api.targets, "get").mockResolvedValue(
      makeTarget({ id: "tgt_pool_err", min_sandbox_level: "gvisor", role: "instances" }),
    );
    vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
    vi.spyOn(api.targets, "update").mockRejectedValue(
      new OpenGentApiError(409, "INVALID_STATE", "instances exist"),
    );

    const user = userEvent.setup();
    render(
      <QueryClientProvider client={createPollingTestClient()}>
        <TargetDetailPage
          tenant={POOL_TENANT}
          targetId="tgt_pool_err"
          tab="settings"
          onTabChange={vi.fn()}
        />
      </QueryClientProvider>,
    );

    await user.click(
      await screen.findByRole("button", { name: i18n.t("machines:builder.roles.builder") }),
    );
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
    expect(await screen.findByText(i18n.t("machines:builder.errors.INVALID_STATE"))).toBeVisible();
  });

  it("toggles build_enabled on a tenant Docker machine inside SettingsCard", async () => {
    accessState.isSuperAdmin = true;
    const dkTarget = makeTarget({ id: "tgt_dk_build", build_enabled: false });
    vi.spyOn(api.targets, "get").mockResolvedValue(dkTarget);
    vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
    const update = vi
      .spyOn(api.targets, "update")
      .mockResolvedValue({ ...dkTarget, build_enabled: true });

    const user = userEvent.setup();
    render(
      <QueryClientProvider client={createPollingTestClient()}>
        <TargetDetailPage
          tenant="acme"
          targetId="tgt_dk_build"
          tab="settings"
          onTabChange={vi.fn()}
        />
      </QueryClientProvider>,
    );

    expect(
      await screen.findByRole("switch", { name: i18n.t("machines:builder.buildEnabled") }),
    ).toBeVisible();
    expect(
      screen.queryByRole("button", { name: i18n.t("machines:builder.roles.builder") }),
    ).toBeNull();
    await user.click(screen.getByRole("switch", { name: i18n.t("machines:builder.buildEnabled") }));
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        path: { target: "tgt_dk_build" },
        headers: { "X-OpenGent-Tenant": "acme" },
        body: {
          name: "docker-1",
          labels: {},
          min_sandbox_level: "standard",
          build_enabled: true,
        },
      }),
    );
  });

  it("shows Kubernetes builder help and saves pool K8s role inside SettingsCard", async () => {
    accessState.isSuperAdmin = true;
    const k8sTarget = makeTarget({
      id: "tgt_k8s_build",
      name: "k3s-builder",
      type: "kubernetes",
      min_sandbox_level: "gvisor",
      role: "instances",
    });
    vi.spyOn(api.targets, "get").mockResolvedValue(k8sTarget);
    vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
    const update = vi
      .spyOn(api.targets, "update")
      .mockResolvedValue({ ...k8sTarget, role: "builder" });

    const user = userEvent.setup();
    render(
      <QueryClientProvider client={createPollingTestClient()}>
        <TargetDetailPage
          tenant={POOL_TENANT}
          targetId="tgt_k8s_build"
          tab="settings"
          onTabChange={vi.fn()}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByText(/builds\.enabled=true/)).toBeVisible();
    await user.click(
      screen.getByRole("button", { name: i18n.t("machines:builder.roles.builder") }),
    );
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        path: { target: "tgt_k8s_build" },
        headers: { "X-OpenGent-Tenant": POOL_TENANT },
        body: {
          name: "k3s-builder",
          labels: {},
          min_sandbox_level: "gvisor",
          role: "builder",
        },
      }),
    );
  });
});
