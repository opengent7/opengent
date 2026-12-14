import type { components } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { AgentCatalogPage } from "~/features/platform/components/AgentCatalogPage";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

type Agent = components["schemas"]["AgentDefinition"];
type Runtime = components["schemas"]["RuntimeVersion"];
type Preview = components["schemas"]["AgentVersionResolutionPreview"];

const CLAUDE: Agent = {
  id: "agt_claude",
  key: "claude-code",
  kind: "builtin",
  display_name: "Claude Code",
  t3_provider: "claudeAgent",
  executable: "claude",
  npm_package: "@anthropic-ai/claude-code",
  version_policy: {
    range: ">=2.1.300 <3.0.0",
    auto_discover: true,
    auto_publish: "beta",
    cooldown_hours: 48,
  },
  env_requirements: [],
  auth_methods: ["api_key"],
  enabled_by_default: true,
};

const QWEN: Agent = {
  id: "agt_qwen",
  key: "qwen-code",
  kind: "acp",
  acp: {
    registry_id: "qwen-code",
    npm_package: "@qwen-code/qwen-code",
    args: ["--acp"],
    auth_method_id: "openai",
    model_provider_type: "openai",
    wrapper: "qwen",
  },
  npm_package: "@qwen-code/qwen-code",
  display_name: "Qwen Code",
  t3_provider: "acpRegistry",
  executable: "qwen",
  env_requirements: [],
  auth_methods: ["api_key"],
  enabled_by_default: false,
};

const DEFAULT_RUNTIME: Runtime = {
  id: "rtv_1",
  version: "v0.1.15",
  image: `registry.example.com/opengent/runtime@sha256:${"a".repeat(64)}`,
  t3_version: "0.1.15",
  runtime_agent_version: "",
  min_client_version: "",
  agent_constraints: {},
  features: ["trusted_issuer"],
  installed_clis: { "claude-code": "2.1.300", codex: "0.162.1" },
  manifest_source: "image_labels",
  status: "published",
  is_default: true,
  blocked_reason: "",
  created_at: "2026-12-08T08:00:00Z",
};

const DEFAULT_PREVIEW: Preview = {
  agent_key: "claude-code",
  runtime_version: "v0.1.15",
  image_version: "2.1.300",
  platform_range: ">=2.1.300 <3.0.0",
  default_stable: { version: "2.1.340", source: "version" },
  default_beta: { version: "2.1.350-beta.1", source: "version" },
  tenants: [
    {
      tenant_id: "tnt_acme",
      tenant_slug: "acme",
      tenant_name: "Acme",
      channel: "stable",
      version_range: ">=2.1.300 <2.1.340",
      upgrade_policy: "keep",
      resolved_version: "2.1.300",
      source: "image",
    },
  ],
};

afterEach(() => vi.restoreAllMocks());

function mockCatalog(overrides?: {
  runtimes?: Runtime[];
  cliSource?: components["schemas"]["AgentPackageSettings"]["cli_source"];
  claudeVersions?: components["schemas"]["AgentVersion"][];
  preview?: Preview;
}) {
  vi.spyOn(api.agents, "list").mockResolvedValue({ items: [CLAUDE, QWEN] });
  vi.spyOn(api.runtimes, "list").mockResolvedValue({
    items: overrides?.runtimes ?? [DEFAULT_RUNTIME],
  });
  vi.spyOn(api.platform, "getAgentPackageSettings").mockResolvedValue({
    cli_source: overrides?.cliSource ?? "image",
    auto_fetch_on_publish: false,
    start_wait: "bounded",
    start_wait_seconds: 180,
    fail_on_noncompliant_image: false,
  });
  vi.spyOn(api.platform, "listRuntimeCliOverrides").mockResolvedValue({ items: [] });
  vi.spyOn(api.agents, "previewVersionResolution").mockResolvedValue(
    overrides?.preview ?? DEFAULT_PREVIEW,
  );
  vi.spyOn(api.agents, "listVersions").mockImplementation((async (opts: {
    path: { agent: string };
  }) => ({
    items: opts.path.agent === "claude-code" ? (overrides?.claudeVersions ?? []) : [],
  })) as unknown as typeof api.agents.listVersions);
}

describe("AgentCatalogPage", () => {
  it("renders per-Agent tabs, delivery mode switch, version policy, live preview, and switches tabs", async () => {
    mockCatalog();
    const onSelectAgent = vi.fn();
    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage onSelectAgent={onSelectAgent} />);

    // Default tab is the first agent (Claude Code)
    expect(await screen.findByTestId("agent-tab-claude-code")).toBeVisible();
    expect(
      screen.getByText(
        i18n.t("platform:agents.preinstalledFromDefault", {
          runtime: "v0.1.15",
          version: "2.1.300",
        }),
      ),
    ).toBeVisible();
    // Live resolution preview displays resolved versions and tenant breakdown
    expect(await screen.findByText("2.1.340")).toBeVisible();
    expect(screen.getByText("Acme")).toBeVisible();

    // Switch to Qwen Code tab
    await user.click(screen.getByRole("tab", { name: /Qwen Code/ }));
    expect(onSelectAgent).toHaveBeenCalledWith("qwen-code");
    expect(await screen.findByTestId("agent-tab-qwen-code")).toBeVisible();
  });

  it("saves version policy and triggers manual upstream sync", async () => {
    mockCatalog();
    const updateAgent = vi.spyOn(api.agents, "update").mockResolvedValue(CLAUDE);
    const syncSpy = vi.spyOn(api.agents, "syncUpstreamVersions").mockResolvedValue({
      agent_key: "claude-code",
      npm_package: "@anthropic-ai/claude-code",
      discovered: ["2.1.345"],
      published: [],
      skipped_count: 10,
      checked_at: "2026-12-14T10:00:00Z",
    });
    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage />);

    const policyCard = await screen.findByTestId("agent-policy-claude-code");
    const rangeInput = within(policyCard).getByLabelText(i18n.t("platform:agents.policy.range"));
    await user.clear(rangeInput);
    await user.type(rangeInput, ">=2.1.310 <3.0.0");

    await user.click(
      within(policyCard).getByRole("button", { name: i18n.t("platform:agents.policy.save") }),
    );
    await waitFor(() =>
      expect(updateAgent).toHaveBeenCalledWith({
        path: { agent: "claude-code" },
        body: {
          version_policy: {
            range: ">=2.1.310 <3.0.0",
            auto_discover: true,
            auto_publish: "beta",
            cooldown_hours: 48,
          },
        },
      }),
    );

    await user.click(
      within(policyCard).getByRole("button", { name: i18n.t("platform:agents.policy.syncNow") }),
    );
    await waitFor(() => expect(syncSpy).toHaveBeenCalledWith({ path: { agent: "claude-code" } }));
  });

  it("switches CLI delivery mode to managed and validates SemVer in AddVersionDialog", async () => {
    mockCatalog({ cliSource: "image" });
    const updateSettings = vi.spyOn(api.platform, "updateAgentPackageSettings").mockResolvedValue({
      cli_source: "managed",
      auto_fetch_on_publish: false,
      start_wait: "bounded",
      start_wait_seconds: 180,
      fail_on_noncompliant_image: false,
    });
    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage />);

    const deliveryCard = await screen.findByTestId("agent-cli-delivery-card");
    const modeSelect = await within(deliveryCard).findByRole("combobox", {
      name: i18n.t("platform:agents.cliSource.mode"),
    });
    await user.click(modeSelect);
    await user.click(
      await screen.findByRole("option", {
        name: i18n.t("platform:agents.cliSource.modes.managed"),
      }),
    );
    await waitFor(() =>
      expect(updateSettings).toHaveBeenCalledWith({
        body: expect.objectContaining({ cli_source: "managed", auto_fetch_on_publish: false }),
      }),
    );

    await user.click(screen.getByRole("button", { name: i18n.t("platform:agents.addVersion") }));
    const dialog = await screen.findByRole("dialog");
    const verInput = within(dialog).getByLabelText(i18n.t("agents:fields.version"));
    await user.type(verInput, "nightly");
    expect(within(dialog).getByText(i18n.t("platform:agents.validation.semver"))).toBeVisible();
    expect(
      within(dialog).getByRole("button", { name: i18n.t("common:actions.add") }),
    ).toBeDisabled();
  });
});
