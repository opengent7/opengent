import type { components } from "@opengent/sdk";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { PolicyApplication } from "~/features/agents/components/PolicyApplication";
import { TenantT3PolicySection } from "~/features/agents/components/TenantT3PolicySection";
import { checkSupportUrlControls } from "~/features/agents/t3PolicyValidation.fixtures";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

type TenantT3Policy = components["schemas"]["TenantT3Policy"];

vi.mock("~/features/access/useCan", () => ({
  useCan: () => true,
}));

const BASE_POLICY: TenantT3Policy = {
  organization: "",
  support_url: "",
  max_runtime_mode: "inherit",
  allowed_clients: [],
  allow_webhook_tasks: "inherit",
  allow_preview_tunnel: "inherit",
  allow_worktree_layout_commands: "inherit",
  allow_linked_environments: "inherit",
  managed_settings: {
    pullRequestMergeMethod: { value: "squash", locked: true },
  },
  allowed_setting_keys: [
    "defaultRuntimeMode",
    "pullRequestMergeMethod",
    "promptSuggestionsEnabled",
  ],
  effective_organization: "OpenGent",
  effective_support_url: "https://platform.example.com/help",
  effective_max_runtime_mode: "auto",
  effective_clients: ["desktop", "local-browser", "remote"],
  effective_webhook_tasks: false,
  effective_preview_tunnel: true,
  effective_worktree_layout_commands: true,
  effective_linked_environments: false,
  platform_max_runtime_mode_ceiling: "auto",
  platform_allowed_clients: ["desktop", "local-browser", "remote"],
  platform_allow_webhook_tasks: false,
  platform_allow_preview_tunnel: true,
  platform_allow_worktree_layout_commands: true,
  platform_allow_linked_environments: false,
};

afterEach(() => {
  vi.restoreAllMocks();
});

it("applies the shared support URL contract to tenant preview and save", async () => {
  vi.spyOn(api.agents, "getTenantT3Policy").mockResolvedValue({
    ...BASE_POLICY,
    support_url: "https://old.example/",
  });
  renderWithQueryClient(<TenantT3PolicySection tenant="acme" />);
  const field = await screen.findByLabelText<HTMLInputElement>(
    i18n.t("agents:t3Policy.fields.supportUrl"),
  );
  const save = screen.getByRole<HTMLButtonElement>("button", {
    name: i18n.t("common:actions.save"),
  });
  const preview = screen.getByTestId<HTMLButtonElement>("t3-policy-preview-button");
  await checkSupportUrlControls(field, save, preview);
}, 15000);

describe("TenantT3PolicySection", () => {
  it("keeps loaded receipts distinct from policy exclusions and runtime limitations", () => {
    renderWithQueryClient(
      <PolicyApplication
        receipt={{
          state: "loaded",
          mcp_limitations: [
            { name: "docs", reason: "policy_disabled" },
            { name: "search", driver: "claudeAgent", reason: "tool_filter_unsupported" },
            { name: "future", reason: "private diagnostic" },
            { name: "1legacy", reason: "name_unsupported" },
          ],
        }}
      />,
    );
    expect(screen.getByTestId("t3-policy-application-state")).toHaveTextContent(
      i18n.t("agents:t3Policy.preview.states.loaded"),
    );
    const rows = screen.getAllByRole("listitem");
    expect(rows[0]).toHaveTextContent("docs");
    expect(rows[0]).toHaveTextContent(i18n.t("agents:t3Policy.preview.mcp.all"));
    expect(rows[0]).toHaveTextContent("policy_disabled");
    expect(rows[1]).toHaveTextContent("search");
    expect(rows[1]).toHaveTextContent("claudeAgent");
    expect(rows[1]).toHaveTextContent(
      i18n.t("agents:t3Policy.preview.mcp.tool_filter_unsupported"),
    );
    expect(rows[2]).toHaveTextContent(i18n.t("agents:t3Policy.preview.mcp.unknown"));
    expect(screen.getByRole("status")).not.toHaveTextContent("private diagnostic");
    expect(rows[3]).toHaveTextContent("1legacy");
    expect(rows[3]).toHaveTextContent(i18n.t("agents:t3Policy.preview.mcp.name_unsupported"));
  });

  it("labels matching receipt and preview limits once regardless of order", () => {
    const limits = [
      { name: "docs", driver: "claudeAgent", reason: "agent_unsupported" },
      { name: "search", reason: "runtime_upgrade_required" },
    ];
    renderWithQueryClient(
      <PolicyApplication
        receipt={{ state: "loaded", mcp_limitations: limits }}
        desired={[...limits].reverse()}
      />,
    );
    expect(screen.getByRole("list")).toHaveAccessibleName(
      i18n.t("agents:t3Policy.preview.mcp.both"),
    );
    expect(screen.getAllByRole("listitem")).toHaveLength(2);
  });

  it.each(["unknown", "pending", "loaded", "failed"] as const)(
    "displays receipt state %s",
    (state) => {
      renderWithQueryClient(
        <PolicyApplication receipt={state === "unknown" ? undefined : { state }} />,
      );
      expect(screen.getByTestId("t3-policy-application-state")).toHaveTextContent(
        i18n.t(`agents:t3Policy.preview.states.${state}`),
      );
    },
  );

  it("never treats partial failure as a successful application", () => {
    renderWithQueryClient(
      <PolicyApplication
        receipt={{
          state: "loaded",
          failures: ["provider_unavailable"],
          retryable: true,
          config_seq: 6,
          capability_revision: 4,
        }}
      />,
    );
    expect(screen.getByTestId("t3-policy-application-state")).toHaveTextContent(
      i18n.t("agents:t3Policy.preview.states.failed"),
    );
    expect(screen.getByRole("status")).toHaveTextContent(
      i18n.t("agents:t3Policy.preview.applicationRetryable"),
    );
    expect(screen.getByRole("status")).toHaveTextContent(
      i18n.t("agents:t3Policy.preview.sequence", { seq: 6, revision: 4 }),
    );
  });

  it("renders platform ceilings, binary switches, direct client checkboxes, typed managed_settings, and saves via PATCH /t3-policy", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.agents, "getTenantT3Policy").mockResolvedValue(BASE_POLICY);
    const updateSpy = vi.spyOn(api.agents, "updateTenantT3Policy").mockResolvedValue({
      ...BASE_POLICY,
      organization: "Acme Engineering",
      support_url: "https://acme.example.com/support",
      max_runtime_mode: "auto-accept-edits",
      effective_max_runtime_mode: "auto-accept-edits",
      allowed_clients: ["local-browser", "remote"],
      effective_clients: ["local-browser", "remote"],
      allow_preview_tunnel: "disabled",
      effective_preview_tunnel: false,
      managed_settings: {
        pullRequestMergeMethod: { value: "squash", locked: true },
        promptSuggestionsEnabled: { value: false, locked: false },
      },
    });

    renderWithQueryClient(<TenantT3PolicySection tenant="acme" />);

    expect(await screen.findByTestId("tenant-t3-policy-section")).toBeVisible();
    expect(screen.getByTestId("t3-policy-mode-ceiling")).toHaveTextContent(
      i18n.t("agents:t3Policy.runtimeModes.auto"),
    );

    const webhookCard = screen.getByTestId("t3-policy-toggle-allow_webhook_tasks");
    const webhookSwitch = within(webhookCard).getByRole("switch");
    expect(webhookSwitch).not.toBeChecked();
    expect(webhookSwitch).toHaveAttribute("aria-disabled", "true");
    expect(
      within(webhookCard).getByText(i18n.t("agents:t3Policy.platformBlockedBadge")),
    ).toBeVisible();

    const localBrowserBox = screen.getByRole("checkbox", {
      name: i18n.t("agents:t3Policy.clients.local-browser"),
    });
    expect(localBrowserBox).toBeChecked();
    expect(localBrowserBox).toHaveAttribute("aria-disabled", "true");

    expect(screen.queryByLabelText(i18n.t("agents:t3Policy.fields.organization"))).toBeNull();
    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:t3Policy.orgSectionTitle") }),
    );
    fireEvent.change(screen.getByLabelText(i18n.t("agents:t3Policy.fields.organization")), {
      target: { value: "Acme Engineering" },
    });
    fireEvent.change(screen.getByLabelText(i18n.t("agents:t3Policy.fields.supportUrl")), {
      target: { value: "https://acme.example.com/support" },
    });

    await user.click(
      screen.getByRole("combobox", { name: i18n.t("agents:t3Policy.fields.maxRuntimeMode") }),
    );
    await user.click(
      await screen.findByRole("option", {
        name: i18n.t("agents:t3Policy.runtimeModes.auto-accept-edits"),
      }),
    );

    await user.click(
      screen.getByRole("checkbox", { name: i18n.t("agents:t3Policy.clients.desktop") }),
    );

    const previewTunnelCard = screen.getByTestId("t3-policy-toggle-allow_preview_tunnel");
    const previewTunnelSwitch = within(previewTunnelCard).getByRole("switch");
    expect(previewTunnelSwitch).toBeChecked();
    await user.click(previewTunnelSwitch);
    expect(previewTunnelSwitch).not.toBeChecked();

    await user.click(
      screen.getByRole("combobox", {
        name: i18n.t("agents:t3Policy.managedSettings.selectKey"),
      }),
    );
    await user.click(
      await screen.findByRole("option", {
        name: i18n.t("agents:t3ManagedSettings.keys.promptSuggestionsEnabled.label"),
      }),
    );
    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:t3Policy.managedSettings.add") }),
    );

    const newRow = await screen.findByTestId("t3-managed-setting-promptSuggestionsEnabled");
    const valueSwitch = within(newRow).getByRole("switch", {
      name: i18n.t("agents:t3Policy.managedSettings.valueAria", {
        key: "promptSuggestionsEnabled",
      }),
    });
    expect(valueSwitch).toBeChecked();
    await user.click(valueSwitch);
    expect(valueSwitch).not.toBeChecked();

    await user.click(
      within(newRow).getByRole("switch", {
        name: i18n.t("agents:t3Policy.managedSettings.lockedAria", {
          key: "promptSuggestionsEnabled",
        }),
      }),
    );

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() => expect(updateSpy).toHaveBeenCalledTimes(1));
    expect(updateSpy).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: {
        organization: "Acme Engineering",
        support_url: "https://acme.example.com/support",
        max_runtime_mode: "auto-accept-edits",
        allowed_clients: ["local-browser", "remote"],
        allow_webhook_tasks: "inherit",
        allow_preview_tunnel: "disabled",
        allow_worktree_layout_commands: "inherit",
        allow_linked_environments: "inherit",
        managed_settings: {
          pullRequestMergeMethod: { value: "squash", locked: true },
          promptSuggestionsEnabled: { value: false, locked: false },
        },
      },
    });
  });

  it("clamps defaultRuntimeMode to effective ceiling, collapses empty managed settings, and localizes conflict fields", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.agents, "getTenantT3Policy").mockResolvedValue({
      ...BASE_POLICY,
      allow_webhook_tasks: "enabled",
      managed_settings: {},
    });
    const updateSpy = vi.spyOn(api.agents, "updateTenantT3Policy").mockResolvedValue(BASE_POLICY);

    renderWithQueryClient(<TenantT3PolicySection tenant="acme" />);

    const conflictsAlert = await screen.findByTestId("t3-policy-conflicts");
    expect(conflictsAlert).toHaveTextContent(
      i18n.t("agents:t3Policy.conflictFields.allow_webhook_tasks"),
    );
    expect(conflictsAlert).not.toHaveTextContent("allow_webhook_tasks");

    expect(screen.queryByTestId("t3-policy-managed-settings")).toBeNull();
    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:t3Policy.managedSettings.title") }),
    );
    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:t3Policy.managedSettings.add") }),
    );

    const runtimeRow = await screen.findByTestId("t3-managed-setting-defaultRuntimeMode");
    expect(
      within(runtimeRow).getByRole("combobox", {
        name: i18n.t("agents:t3Policy.managedSettings.valueAria", { key: "defaultRuntimeMode" }),
      }),
    ).toHaveTextContent(i18n.t("agents:t3ManagedSettings.keys.defaultRuntimeMode.options.auto"));

    await user.click(
      screen.getByRole("combobox", { name: i18n.t("agents:t3Policy.fields.maxRuntimeMode") }),
    );
    await user.click(
      await screen.findByRole("option", {
        name: i18n.t("agents:t3Policy.runtimeModes.approval-required"),
      }),
    );

    expect(
      within(runtimeRow).getByRole("combobox", {
        name: i18n.t("agents:t3Policy.managedSettings.valueAria", { key: "defaultRuntimeMode" }),
      }),
    ).toHaveTextContent(
      i18n.t("agents:t3ManagedSettings.keys.defaultRuntimeMode.options.approval-required"),
    );

    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:t3Policy.conflicts.repair") }),
    );
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() =>
      expect(updateSpy).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        body: expect.objectContaining({
          max_runtime_mode: "approval-required",
          allow_webhook_tasks: "inherit",
          managed_settings: {
            defaultRuntimeMode: { value: "approval-required", locked: true },
          },
        }),
      }),
    );
  });

  it("serializes re-checking all platform-allowed clients back to empty inherit list", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.agents, "getTenantT3Policy").mockResolvedValue({
      ...BASE_POLICY,
      allowed_clients: ["local-browser", "remote"],
    });
    const updateSpy = vi.spyOn(api.agents, "updateTenantT3Policy").mockResolvedValue(BASE_POLICY);

    renderWithQueryClient(<TenantT3PolicySection tenant="acme" />);

    const desktopBox = await screen.findByRole("checkbox", {
      name: i18n.t("agents:t3Policy.clients.desktop"),
    });
    expect(desktopBox).not.toBeChecked();
    await user.click(desktopBox);
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() =>
      expect(updateSpy).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        body: expect.objectContaining({ allowed_clients: [] }),
      }),
    );
  });

  it("requires a platform administrator to resolve an invalid inherited baseline", async () => {
    vi.spyOn(api.agents, "getTenantT3Policy").mockResolvedValue({
      ...BASE_POLICY,
      platform_allowed_clients: ["remote"],
      runnable: false,
    });
    renderWithQueryClient(<TenantT3PolicySection tenant="acme" />);
    expect(
      await screen.findByText(i18n.t("agents:t3Policy.conflicts.platformInvalid")),
    ).toBeVisible();
    expect(screen.getByTestId("t3-policy-preview-button")).toBeDisabled();
    expect(
      screen.getByRole("button", { name: i18n.t("agents:t3Policy.conflicts.repair") }),
    ).toBeDisabled();
  });

  it("previews template-level draft policy and instance-level digests with restart_required", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.agents, "getTenantT3Policy").mockResolvedValue(BASE_POLICY);
    vi.spyOn(api.instances, "list").mockResolvedValue({
      items: [
        {
          id: "ins_123",
          name: "dev-box",
          state: "running",
        } as components["schemas"]["Instance"],
      ],
    });
    const previewSpy = vi
      .spyOn(api.agents, "previewTenantT3Policy")
      .mockResolvedValueOnce({
        scope: "template",
        policy_json: {
          schemaVersion: 1,
          organization: "Draft Org",
          limits: { maxRuntimeMode: "auto" },
        },
        effective_digest: "sha256_template_abc",
        desired_mcp_limitations: [{ name: "template-only", reason: "agent_unavailable" }],
        restart_required: false,
        locked_settings: ["enableProviderUpdateChecks", "pullRequestMergeMethod"],
      })
      .mockResolvedValueOnce({
        scope: "instance",
        instance_id: "ins_123",
        policy_json: {
          schemaVersion: 1,
          organization: "Draft Org",
          limits: { maxRuntimeMode: "auto", providers: { allowedDrivers: ["claudeAgent"] } },
        },
        effective_digest: "sha256_effective_new",
        desired_mcp_limitations: [{ name: "desired-only", reason: "transport_unsupported" }],
        policy_application: {
          state: "loaded",
          mcp_limitations: [{ name: "actual-only", reason: "gateway_unsupported" }],
        },
        desired_digest: "sha256_desired_old",
        applied_digest: "sha256_applied_old",
        restart_required: true,
        locked_settings: ["enableProviderUpdateChecks", "mcpServers.github.transport"],
      });

    renderWithQueryClient(<TenantT3PolicySection tenant="acme" />);

    await user.click(
      await screen.findByRole("button", { name: i18n.t("agents:t3Policy.orgSectionTitle") }),
    );
    fireEvent.change(screen.getByLabelText(i18n.t("agents:t3Policy.fields.organization")), {
      target: { value: "Draft Org" },
    });
    await user.click(screen.getByTestId("t3-policy-preview-button"));

    const sheet = await screen.findByTestId("t3-policy-preview-sheet");
    expect(await within(sheet).findByTestId("t3-policy-effective-digest")).toHaveTextContent(
      "sha256_template_abc",
    );
    expect(within(sheet).getByTestId("t3-policy-preview-json")).toHaveTextContent(
      '"organization": "Draft Org"',
    );
    expect(within(sheet).getByTestId("t3-policy-locked-settings")).toHaveTextContent(
      "pullRequestMergeMethod",
    );
    expect(within(sheet).getByTestId("t3-policy-restart-badge")).toHaveTextContent(
      i18n.t("agents:t3Policy.preview.noRestartRequired"),
    );
    expect(
      within(sheet).getByRole("list", { name: i18n.t("agents:t3Policy.preview.mcp.desired") }),
    ).toHaveTextContent("template-only");
    expect(previewSpy).toHaveBeenNthCalledWith(1, {
      headers: { "X-OpenGent-Tenant": "acme" },
      signal: expect.any(AbortSignal),
      body: {
        draft_policy: expect.objectContaining({ organization: "Draft Org" }),
      },
    });

    const instanceInput = within(sheet).getByLabelText(
      i18n.t("agents:t3Policy.preview.instanceLabel"),
    );
    await user.click(instanceInput);
    await user.click(await screen.findByRole("option", { name: "dev-box (ins_123)" }));
    await user.click(
      within(sheet).getByRole("button", { name: i18n.t("agents:t3Policy.preview.run") }),
    );

    expect(await within(sheet).findByTestId("t3-policy-effective-digest")).toHaveTextContent(
      "sha256_effective_new",
    );
    expect(within(sheet).getByTestId("t3-policy-desired-digest")).toHaveTextContent(
      "sha256_desired_old",
    );
    expect(within(sheet).getByTestId("t3-policy-applied-digest")).toHaveTextContent(
      "sha256_applied_old",
    );
    expect(within(sheet).getByTestId("t3-policy-restart-badge")).toHaveTextContent(
      i18n.t("agents:t3Policy.preview.restartRequired"),
    );
    expect(within(sheet).getByTestId("t3-policy-locked-settings")).toHaveTextContent(
      "mcpServers.github.transport",
    );
    expect(
      within(sheet).getByRole("list", { name: i18n.t("agents:t3Policy.preview.mcp.desired") }),
    ).toHaveTextContent("desired-only");
    expect(
      within(sheet).getByRole("list", { name: i18n.t("agents:t3Policy.preview.mcp.actual") }),
    ).toHaveTextContent("actual-only");
    expect(previewSpy).toHaveBeenNthCalledWith(2, {
      headers: { "X-OpenGent-Tenant": "acme" },
      signal: expect.any(AbortSignal),
      body: {
        instance_id: "ins_123",
        draft_policy: expect.objectContaining({ organization: "Draft Org" }),
      },
    });

    previewSpy.mockResolvedValueOnce({
      scope: "instance",
      instance_id: "ins_123",
      policy_json: { schemaVersion: 1 },
      effective_digest: "sha256_no_receipt",
      restart_required: false,
      locked_settings: [],
    });
    await user.click(
      within(sheet).getByRole("button", { name: i18n.t("agents:t3Policy.preview.run") }),
    );
    await within(sheet).findByText("sha256_no_receipt");
    expect(
      within(sheet).queryByText(i18n.t("agents:t3Policy.preview.noRestartRequired")),
    ).toBeNull();
    expect(within(sheet).getByTestId("t3-policy-restart-badge")).toHaveTextContent(
      i18n.t("agents:t3Policy.preview.restartUnknown"),
    );
  });

  it("blocks remote-only previews and saves, then restores inheritance without automatic writes", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.agents, "getTenantT3Policy").mockResolvedValue({
      ...BASE_POLICY,
      allowed_clients: ["remote"],
    });
    const update = vi.spyOn(api.agents, "updateTenantT3Policy").mockResolvedValue(BASE_POLICY);
    renderWithQueryClient(<TenantT3PolicySection tenant="acme" />);
    await user.click(
      await screen.findByRole("button", { name: i18n.t("agents:t3Policy.orgSectionTitle") }),
    );
    await fillInput(
      user,
      screen.getByLabelText(i18n.t("agents:t3Policy.fields.organization")),
      "Acme",
    );
    const preview = screen.getByTestId("t3-policy-preview-button");
    const save = screen.getByRole("button", { name: i18n.t("common:actions.save") });
    expect(preview).toBeDisabled();
    expect(save).toBeDisabled();
    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:t3Policy.conflicts.repair") }),
    );
    expect(update).not.toHaveBeenCalled();
    expect(preview).toBeEnabled();
    await user.click(save);
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        body: expect.objectContaining({ allowed_clients: [], organization: "Acme" }),
      }),
    );
  });

  it("preserves explicit allowed_clients matching platform list on unrelated edits, and serializes inherit when toggled back", async () => {
    const user = userEvent.setup();
    const explicitPolicy = {
      ...BASE_POLICY,
      platform_allowed_clients: ["desktop", "local-browser"] as ("desktop" | "local-browser")[],
      allowed_clients: ["desktop", "local-browser"] as ("desktop" | "local-browser")[],
      effective_allowed_clients: ["desktop", "local-browser"] as ("desktop" | "local-browser")[],
    };
    vi.spyOn(api.agents, "getTenantT3Policy").mockResolvedValue(explicitPolicy);
    const update = vi.spyOn(api.agents, "updateTenantT3Policy").mockResolvedValue(explicitPolicy);

    renderWithQueryClient(<TenantT3PolicySection tenant="acme" />);
    await user.click(
      await screen.findByRole("button", { name: i18n.t("agents:t3Policy.orgSectionTitle") }),
    );
    await fillInput(
      user,
      screen.getByLabelText(i18n.t("agents:t3Policy.fields.organization")),
      "Acme",
    );
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        body: expect.objectContaining({
          organization: "Acme",
          allowed_clients: ["desktop", "local-browser"],
        }),
      }),
    );

    const desktopBox = screen.getByRole("checkbox", {
      name: i18n.t("agents:t3Policy.clients.desktop"),
    });
    await user.click(desktopBox);
    await user.click(desktopBox);
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() =>
      expect(update).toHaveBeenLastCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        body: expect.objectContaining({
          organization: "Acme",
          allowed_clients: [],
        }),
      }),
    );
  });

  it("paginates 300 managed settings at 20 initially and expands with Show more while keeping org edits responsive", async () => {
    const user = userEvent.setup();
    const managed: Record<string, { value: string; locked: boolean }> = {};
    const allowed: string[] = [];
    for (let i = 0; i < 300; i += 1) {
      const key = `settingKey${String(i).padStart(3, "0")}`;
      allowed.push(key);
      managed[key] = { value: `v-${i}`, locked: i % 2 === 0 };
    }
    vi.spyOn(api.agents, "getTenantT3Policy").mockResolvedValue({
      ...BASE_POLICY,
      organization: "Acme",
      managed_settings: managed,
      allowed_setting_keys: allowed,
    });

    renderWithQueryClient(<TenantT3PolicySection tenant="acme" />);

    expect(await screen.findByTestId("t3-managed-setting-settingKey000")).toBeVisible();
    expect(screen.getByTestId("t3-managed-setting-settingKey019")).toBeVisible();
    expect(screen.queryByTestId("t3-managed-setting-settingKey020")).toBeNull();
    const more = screen.getByTestId("t3-policy-managed-settings-more");
    expect(more).toHaveTextContent("20");
    expect(more).toHaveTextContent("300");

    const orgInput = screen.getByLabelText(i18n.t("agents:t3Policy.fields.organization"));
    fireEvent.change(orgInput, { target: { value: "Acme Updated" } });
    expect(screen.getByRole("button", { name: i18n.t("common:actions.save") })).toBeEnabled();

    await user.click(within(more).getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(screen.getByTestId("t3-managed-setting-settingKey020")).toBeVisible();
    expect(screen.queryByTestId("t3-managed-setting-settingKey040")).toBeNull();
  });
});
