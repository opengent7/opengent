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
import { InstanceAgentVersionsCard } from "~/features/instances/components/InstanceAgentVersionsCard";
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
});
