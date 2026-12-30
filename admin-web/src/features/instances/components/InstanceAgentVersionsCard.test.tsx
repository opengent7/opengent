import type { components } from "@opengent/sdk";
import {
  QueryClient,
  QueryClientProvider,
  useInfiniteQuery,
  useQuery,
} from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  instanceCapabilitiesQuery,
  instanceEventsQuery,
  instanceKeys,
  instanceOperationsQuery,
  instanceQuery,
  instanceSecretBindingsQuery,
  instanceSnapshotsQuery,
} from "~/features/instances/api";
import {
  InstanceAgentVersionsCard,
  mergeUpdatedInstance,
} from "~/features/instances/components/InstanceAgentVersionsCard";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

type Instance = components["schemas"]["Instance"];

const INSTANCE: Instance = {
  id: "ins_1",
  name: "dev-box",
  project_id: "prj_1",
  owner_id: "usr_1",
  state: "running",
  desired_state: "running",
  instance_class: "standard-2c4g",
  resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
  runtime_version_id: "rt_1",
  pinned: false,
  status_reason: "",
  status_message: "",
  resolved_agent_versions: { "claude-code": "2.1.300", codex: "0.162.1" },
  created_at: "2026-10-10T08:00:00Z",
  updated_at: "2026-10-10T08:00:00Z",
} as Instance;

afterEach(() => vi.restoreAllMocks());

describe("InstanceAgentVersionsCard", () => {
  it("does not treat a retained version as current when the selection is invalid", async () => {
    vi.spyOn(api.instances, "getAgentVersions").mockResolvedValue({
      member_version_choice: true,
      applies: true,
      runtime_version: "0.4.0",
      agents: [
        {
          agent_key: "codex",
          display_name: "Codex",
          selected_version: "0.170.0",
          default_version: "",
          selected_version_invalid_reason: "artifact",
          delivered_version: "0.165.0",
          versions: [],
        },
      ],
    });
    renderWithQueryClient(
      <InstanceAgentVersionsCard tenant="acme" instance={INSTANCE} canManage={false} isOwner />,
    );
    expect(await screen.findByText("Codex")).toBeVisible();
    expect(screen.queryByText(i18n.t("instances:agentVersions.upToDate"))).toBeNull();
    expect(screen.getByText("0.170.0")).toBeVisible();
    expect(screen.getByText("0.162.1")).toBeVisible();
    expect(screen.getByText("0.165.0")).toBeVisible();
    expect(screen.getByText(i18n.t("instances:agentVersions.invalid.artifact"))).toBeVisible();
    expect(screen.getByText(i18n.t("instances:t3.unknown"))).toBeVisible();
  });

  it("shows retained vs latest agent versions and upgrades single or all agents", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.instances, "getAgentVersions").mockResolvedValue({
      member_version_choice: true,
      applies: true,
      runtime_version: "0.4.0",
      agents: [
        {
          agent_key: "claude-code",
          display_name: "Claude Code",
          selected_version: "",
          default_version: "2.1.340",
          resolved_version: "2.1.300",
          delivered_version: "2.1.310",
          installed_version: "2.1.310",
          latest_version: "2.1.340",
          upgrade_available: true,
          versions: [],
        },
        {
          agent_key: "codex",
          display_name: "Codex",
          selected_version: "",
          default_version: "0.162.1",
          resolved_version: "0.162.1",
          latest_version: "0.162.1",
          upgrade_available: false,
          versions: [],
        },
      ],
    });
    const upgradeSpy = vi
      .spyOn(api.instances, "upgradeAgentVersions")
      .mockResolvedValue({ ...INSTANCE, resolved_agent_versions: { codex: "0.162.1" } });

    renderWithQueryClient(
      <InstanceAgentVersionsCard tenant="acme" instance={INSTANCE} canManage isOwner={false} />,
    );

    expect(await screen.findByText("Claude Code")).toBeVisible();
    expect(screen.getByText("2.1.300")).toBeVisible();
    expect(screen.queryByText("2.1.310")).toBeNull();
    expect(screen.getByText("2.1.340")).toBeVisible();
    expect(screen.getByText(i18n.t("instances:agentVersions.upgradeAvailable"))).toBeVisible();
    expect(screen.getByText(i18n.t("instances:agentVersions.upToDate"))).toBeVisible();

    await user.click(
      screen.getByRole("button", { name: i18n.t("instances:agentVersions.upgradeOne") }),
    );
    await waitFor(() =>
      expect(upgradeSpy).toHaveBeenCalledWith({
        path: { instance: "ins_1" },
        headers: { "X-OpenGent-Tenant": "acme" },
        body: { agent_keys: ["claude-code"] },
      }),
    );

    await user.click(
      screen.getByRole("button", { name: i18n.t("instances:agentVersions.upgradeAll") }),
    );
    await waitFor(() =>
      expect(upgradeSpy).toHaveBeenLastCalledWith({
        path: { instance: "ins_1" },
        headers: { "X-OpenGent-Tenant": "acme" },
        body: {},
      }),
    );
  });

  it("updates detail cache via setQueryData and refetches only agent-versions without cascading to sibling detail queries", async () => {
    const user = userEvent.setup();
    const getDetail = vi.spyOn(api.instances, "get").mockResolvedValue(INSTANCE);
    const listSnapshots = vi
      .spyOn(api.snapshots, "listInstance")
      .mockResolvedValue({ items: [] } as never);
    const listOperations = vi
      .spyOn(api.instances, "listOperations")
      .mockResolvedValue({ items: [] } as never);
    const listEvents = vi
      .spyOn(api.instances, "listEvents")
      .mockResolvedValue({ items: [] } as never);
    const listCapabilities = vi
      .spyOn(api.capabilities, "listInstance")
      .mockResolvedValue({ items: [], managed_only: false } as never);
    const listSecretBindings = vi
      .spyOn(api.secrets, "listInstanceBindings")
      .mockResolvedValue({ items: [] } as never);
    const getAgentVersions = vi.spyOn(api.instances, "getAgentVersions").mockResolvedValue({
      member_version_choice: true,
      applies: true,
      runtime_version: "0.4.0",
      agents: [
        {
          agent_key: "claude-code",
          display_name: "Claude Code",
          selected_version: "",
          default_version: "2.1.340",
          resolved_version: "2.1.300",
          latest_version: "2.1.340",
          upgrade_available: true,
          versions: [],
        },
      ],
    });
    const updatedInstance: Instance = {
      ...INSTANCE,
      resolved_agent_versions: { codex: "0.162.1" },
    };
    vi.spyOn(api.instances, "upgradeAgentVersions").mockResolvedValue(updatedInstance);

    function SiblingObservers() {
      useQuery(instanceQuery("acme", INSTANCE.id));
      useInfiniteQuery(instanceSnapshotsQuery("acme", INSTANCE.id));
      useInfiniteQuery(instanceOperationsQuery("acme", INSTANCE.id, false));
      useInfiniteQuery(instanceEventsQuery("acme", INSTANCE.id, false));
      useQuery(instanceCapabilitiesQuery("acme", INSTANCE.id));
      useQuery(instanceSecretBindingsQuery("acme", INSTANCE.id));
      return (
        <InstanceAgentVersionsCard tenant="acme" instance={INSTANCE} canManage isOwner={false} />
      );
    }

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <SiblingObservers />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Claude Code")).toBeVisible();
    await waitFor(() => {
      expect(getDetail).toHaveBeenCalledTimes(1);
      expect(listSnapshots).toHaveBeenCalledTimes(1);
      expect(listOperations).toHaveBeenCalledTimes(1);
      expect(listEvents).toHaveBeenCalledTimes(1);
      expect(listCapabilities).toHaveBeenCalledTimes(1);
      expect(listSecretBindings).toHaveBeenCalledTimes(1);
      expect(getAgentVersions).toHaveBeenCalledTimes(1);
    });

    getDetail.mockClear();
    listSnapshots.mockClear();
    listOperations.mockClear();
    listEvents.mockClear();
    listCapabilities.mockClear();
    listSecretBindings.mockClear();
    getAgentVersions.mockClear();

    await user.click(
      screen.getByRole("button", { name: i18n.t("instances:agentVersions.upgradeOne") }),
    );

    await waitFor(() => expect(getAgentVersions).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(client.getQueryData<Instance>(instanceKeys.detail("acme", INSTANCE.id))).toEqual(
        updatedInstance,
      ),
    );
    expect(getDetail).toHaveBeenCalledTimes(0);
    expect(listSnapshots).toHaveBeenCalledTimes(0);
    expect(listOperations).toHaveBeenCalledTimes(0);
    expect(listEvents).toHaveBeenCalledTimes(0);
    expect(listCapabilities).toHaveBeenCalledTimes(0);
    expect(listSecretBindings).toHaveBeenCalledTimes(0);
  });

  it.each([
    {
      name: "uses updated when cache is empty",
      prev: undefined,
      updated: { ...INSTANCE, revision: 2, state: "running" as const },
      expectedState: "running",
      expectedRevision: 2,
    },
    {
      name: "keeps strictly newer cached revision",
      prev: { ...INSTANCE, revision: 3, state: "stopped" as const },
      updated: { ...INSTANCE, revision: 2, state: "running" as const },
      expectedState: "stopped",
      expectedRevision: 3,
    },
    {
      name: "replaces older cached revision with upgrade response",
      prev: { ...INSTANCE, revision: 1, state: "running" as const },
      updated: {
        ...INSTANCE,
        revision: 2,
        state: "running" as const,
        resolved_agent_versions: { codex: "0.162.1" },
      },
      expectedState: "running",
      expectedRevision: 2,
    },
    {
      name: "keeps strictly newer updated_at on equal revision",
      prev: {
        ...INSTANCE,
        revision: 2,
        state: "stopped" as const,
        updated_at: "2026-10-10T09:00:00Z",
      },
      updated: {
        ...INSTANCE,
        revision: 2,
        state: "running" as const,
        updated_at: "2026-10-10T08:00:00Z",
      },
      expectedState: "stopped",
      expectedRevision: 2,
    },
    {
      name: "accepts updated on equal revision and equal or newer updated_at",
      prev: {
        ...INSTANCE,
        revision: 2,
        state: "stopped" as const,
        updated_at: "2026-10-10T08:00:00Z",
      },
      updated: {
        ...INSTANCE,
        revision: 2,
        state: "running" as const,
        updated_at: "2026-10-10T08:00:00Z",
      },
      expectedState: "running",
      expectedRevision: 2,
    },
    {
      name: "falls back to updated_at when revision is absent",
      prev: {
        ...INSTANCE,
        revision: undefined,
        state: "stopped" as const,
        updated_at: "2026-10-10T09:00:00Z",
      },
      updated: {
        ...INSTANCE,
        revision: undefined,
        state: "running" as const,
        updated_at: "2026-10-10T08:00:00Z",
      },
      expectedState: "stopped",
      expectedRevision: undefined,
    },
  ])("mergeUpdatedInstance: $name", ({ prev, updated, expectedState, expectedRevision }) => {
    const merged = mergeUpdatedInstance(prev, updated);
    expect(merged.state).toBe(expectedState);
    expect(merged.revision).toBe(expectedRevision);
  });

  it("never rolls back a newer cached Instance arriving before or during agent-versions refresh", async () => {
    const user = userEvent.setup();
    let resolveVersionsRefresh!: () => void;
    let versionsCalls = 0;
    const versionsPayload = {
      member_version_choice: true,
      applies: true,
      runtime_version: "0.4.0",
      agents: [
        {
          agent_key: "claude-code",
          display_name: "Claude Code",
          selected_version: "",
          default_version: "2.1.340",
          resolved_version: "2.1.300",
          latest_version: "2.1.340",
          upgrade_available: true,
          versions: [],
        },
      ],
    };
    vi.spyOn(api.instances, "getAgentVersions").mockImplementation(async () => {
      versionsCalls += 1;
      if (versionsCalls === 1) return versionsPayload;
      await new Promise<void>((resolve) => {
        resolveVersionsRefresh = resolve;
      });
      return {
        ...versionsPayload,
        agents: [{ ...versionsPayload.agents[0]!, upgrade_available: false }],
      };
    });

    const olderCached: Instance = { ...INSTANCE, revision: 1, state: "running" };
    const upgradedResp: Instance = {
      ...INSTANCE,
      revision: 2,
      state: "running",
      resolved_agent_versions: { codex: "0.162.1" },
    };
    const newerCached: Instance = {
      ...INSTANCE,
      revision: 3,
      state: "stopped",
      resolved_agent_versions: { codex: "0.162.1" },
    };
    vi.spyOn(api.instances, "upgradeAgentVersions").mockResolvedValue(upgradedResp);

    const detailKey = instanceKeys.detail("acme", INSTANCE.id);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    client.setQueryData(detailKey, olderCached);

    render(
      <QueryClientProvider client={client}>
        <InstanceAgentVersionsCard tenant="acme" instance={olderCached} canManage isOwner={false} />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("Claude Code")).toBeVisible();

    await user.click(
      screen.getByRole("button", { name: i18n.t("instances:agentVersions.upgradeOne") }),
    );
    await waitFor(() => expect(client.getQueryData<Instance>(detailKey)).toEqual(upgradedResp));

    client.setQueryData(detailKey, newerCached);
    resolveVersionsRefresh();

    await waitFor(() =>
      expect(
        screen.queryByRole("button", { name: i18n.t("instances:agentVersions.upgradeOne") }),
      ).toBeNull(),
    );
    expect(client.getQueryData<Instance>(detailKey)).toEqual(newerCached);
  });

  it("preserves a newer cached Instance that arrived before upgradeAgentVersions resolved", async () => {
    const user = userEvent.setup();
    let resolveUpgrade!: (inst: Instance) => void;
    vi.spyOn(api.instances, "getAgentVersions").mockResolvedValue({
      member_version_choice: true,
      applies: true,
      runtime_version: "0.4.0",
      agents: [
        {
          agent_key: "claude-code",
          display_name: "Claude Code",
          selected_version: "",
          default_version: "2.1.340",
          resolved_version: "2.1.300",
          latest_version: "2.1.340",
          upgrade_available: true,
          versions: [],
        },
      ],
    });
    vi.spyOn(api.instances, "upgradeAgentVersions").mockImplementation(
      () =>
        new Promise<Instance>((resolve) => {
          resolveUpgrade = resolve;
        }),
    );

    const detailKey = instanceKeys.detail("acme", INSTANCE.id);
    const newerCached: Instance = { ...INSTANCE, revision: 3, state: "stopped" };
    const staleUpgradeResp: Instance = {
      ...INSTANCE,
      revision: 2,
      state: "running",
      resolved_agent_versions: { codex: "0.162.1" },
    };
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    client.setQueryData(detailKey, { ...INSTANCE, revision: 1, state: "running" });

    render(
      <QueryClientProvider client={client}>
        <InstanceAgentVersionsCard
          tenant="acme"
          instance={{ ...INSTANCE, revision: 1, state: "running" }}
          canManage
          isOwner={false}
        />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("Claude Code")).toBeVisible();

    await user.click(
      screen.getByRole("button", { name: i18n.t("instances:agentVersions.upgradeOne") }),
    );
    client.setQueryData(detailKey, newerCached);
    resolveUpgrade(staleUpgradeResp);

    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: i18n.t("instances:agentVersions.upgradeOne") }),
      ).toBeEnabled(),
    );
    expect(client.getQueryData<Instance>(detailKey)).toEqual(newerCached);
  });

  it("cancels an older in-flight detail query and converges via one exact detail refetch without clobbering", async () => {
    const user = userEvent.setup();
    const staleDetail: Instance = {
      ...INSTANCE,
      revision: 1,
      resolved_agent_versions: { "claude-code": "2.1.300", codex: "0.162.1" },
    };
    const upgradedResp: Instance = {
      ...INSTANCE,
      revision: 2,
      resolved_agent_versions: { codex: "0.162.1" },
    };

    let detailAborted = false;
    let detailCalls = 0;
    let resolveInFlightDetail!: (inst: Instance) => void;
    const getDetail = vi.spyOn(api.instances, "get").mockImplementation(({ signal }) => {
      detailCalls += 1;
      if (detailCalls === 1) {
        return new Promise<Instance>((resolve, reject) => {
          resolveInFlightDetail = resolve;
          signal?.addEventListener("abort", () => {
            detailAborted = true;
            reject(new DOMException("Aborted", "AbortError"));
          });
        });
      }
      return Promise.resolve(upgradedResp);
    });
    vi.spyOn(api.instances, "getAgentVersions").mockResolvedValue({
      member_version_choice: true,
      applies: true,
      runtime_version: "0.4.0",
      agents: [
        {
          agent_key: "claude-code",
          display_name: "Claude Code",
          selected_version: "",
          default_version: "2.1.340",
          resolved_version: "2.1.300",
          latest_version: "2.1.340",
          upgrade_available: true,
          versions: [],
        },
      ],
    });
    vi.spyOn(api.instances, "upgradeAgentVersions").mockResolvedValue(upgradedResp);

    function WithDetailObserver() {
      useQuery(instanceQuery("acme", INSTANCE.id));
      return (
        <InstanceAgentVersionsCard tenant="acme" instance={staleDetail} canManage isOwner={false} />
      );
    }

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <WithDetailObserver />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("Claude Code")).toBeVisible();

    await user.click(
      screen.getByRole("button", { name: i18n.t("instances:agentVersions.upgradeOne") }),
    );
    const detailKey = instanceKeys.detail("acme", INSTANCE.id);
    await waitFor(() => expect(getDetail).toHaveBeenCalledTimes(2));
    expect(detailAborted).toBe(true);
    expect(client.getQueryData<Instance>(detailKey)).toEqual(upgradedResp);

    resolveInFlightDetail(staleDetail);
    await new Promise((r) => setTimeout(r, 10));
    expect(client.getQueryData<Instance>(detailKey)).toEqual(upgradedResp);
  });

  it("re-converges to a newer revision when cancelling a concurrent in-flight detail fetch without refetching siblings", async () => {
    const user = userEvent.setup();
    const initialDetail: Instance = { ...INSTANCE, revision: 1, state: "running" };
    const upgradedResp: Instance = {
      ...INSTANCE,
      revision: 2,
      state: "running",
      resolved_agent_versions: { codex: "0.162.1" },
    };
    const newerServerDetail: Instance = {
      ...INSTANCE,
      revision: 3,
      state: "stopped",
      resolved_agent_versions: { codex: "0.162.1" },
    };

    let detailCalls = 0;
    let cancelledConcurrentFetch = false;
    const getDetail = vi.spyOn(api.instances, "get").mockImplementation(({ signal }) => {
      detailCalls += 1;
      if (detailCalls === 1) return Promise.resolve(initialDetail);
      if (detailCalls === 2) {
        return new Promise<Instance>((_resolve, reject) => {
          signal?.addEventListener("abort", () => {
            cancelledConcurrentFetch = true;
            reject(new DOMException("Aborted", "AbortError"));
          });
        });
      }
      return Promise.resolve(newerServerDetail);
    });
    const listSnapshots = vi
      .spyOn(api.snapshots, "listInstance")
      .mockResolvedValue({ items: [] } as never);
    const listOperations = vi
      .spyOn(api.instances, "listOperations")
      .mockResolvedValue({ items: [] } as never);
    const listCapabilities = vi
      .spyOn(api.capabilities, "listInstance")
      .mockResolvedValue({ items: [], managed_only: false } as never);
    vi.spyOn(api.instances, "getAgentVersions").mockResolvedValue({
      member_version_choice: true,
      applies: true,
      runtime_version: "0.4.0",
      agents: [
        {
          agent_key: "claude-code",
          display_name: "Claude Code",
          selected_version: "",
          default_version: "2.1.340",
          resolved_version: "2.1.300",
          latest_version: "2.1.340",
          upgrade_available: true,
          versions: [],
        },
      ],
    });
    vi.spyOn(api.instances, "upgradeAgentVersions").mockResolvedValue(upgradedResp);

    function WithDetailAndSiblings() {
      useQuery(instanceQuery("acme", INSTANCE.id));
      useInfiniteQuery(instanceSnapshotsQuery("acme", INSTANCE.id));
      useInfiniteQuery(instanceOperationsQuery("acme", INSTANCE.id, false));
      useQuery(instanceCapabilitiesQuery("acme", INSTANCE.id));
      return (
        <InstanceAgentVersionsCard
          tenant="acme"
          instance={initialDetail}
          canManage
          isOwner={false}
        />
      );
    }

    const detailKey = instanceKeys.detail("acme", INSTANCE.id);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <WithDetailAndSiblings />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Claude Code")).toBeVisible();
    await waitFor(() => {
      expect(getDetail).toHaveBeenCalledTimes(1);
      expect(listSnapshots).toHaveBeenCalledTimes(1);
      expect(listOperations).toHaveBeenCalledTimes(1);
      expect(listCapabilities).toHaveBeenCalledTimes(1);
    });

    listSnapshots.mockClear();
    listOperations.mockClear();
    listCapabilities.mockClear();

    void client.refetchQueries({ queryKey: detailKey, exact: true });
    await waitFor(() => expect(getDetail).toHaveBeenCalledTimes(2));

    await user.click(
      screen.getByRole("button", { name: i18n.t("instances:agentVersions.upgradeOne") }),
    );

    await waitFor(() =>
      expect(client.getQueryData<Instance>(detailKey)).toEqual(newerServerDetail),
    );
    expect(cancelledConcurrentFetch).toBe(true);
    expect(getDetail).toHaveBeenCalledTimes(3);
    expect(listSnapshots).toHaveBeenCalledTimes(0);
    expect(listOperations).toHaveBeenCalledTimes(0);
    expect(listCapabilities).toHaveBeenCalledTimes(0);
  });
});
