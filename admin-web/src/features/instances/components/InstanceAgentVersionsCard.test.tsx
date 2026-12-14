import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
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
  it("shows retained vs latest agent versions and upgrades single or all agents", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.instances, "getAgentVersions").mockResolvedValue({
      member_version_choice: false,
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
      <InstanceAgentVersionsCard tenant="acme" instance={INSTANCE} canManage />,
    );

    expect(await screen.findByText("Claude Code")).toBeVisible();
    expect(screen.getByText("2.1.300")).toBeVisible();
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
});
