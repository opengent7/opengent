import type { components } from "@opengent/sdk";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { toast } from "~/components/ui/toast";
import { AgentCatalogPage } from "~/features/platform/components/AgentCatalogPage";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

const tableRenderCounter = vi.hoisted(() => ({ versionsTableRenders: 0 }));

vi.mock("~/components/DataTable", async (importOriginal) => {
  const actual = await importOriginal<typeof import("~/components/DataTable")>();
  return {
    ...actual,
    DataTable: <T,>(props: Parameters<typeof actual.DataTable<T>>[0]) => {
      if ((props.data?.length ?? 0) >= 200) {
        tableRenderCounter.versionsTableRenders += 1;
      }
      return actual.DataTable(props);
    },
  };
});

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

const ANTIGRAVITY: Agent = {
  id: "agt_antigravity",
  key: "antigravity",
  kind: "builtin",
  display_name: "Antigravity",
  t3_provider: "antigravity",
  executable: "agy",
  upstream_sync_supported: true,
  version_policy: {
    range: ">=1.5.26 <2.0.0",
    auto_discover: false,
    auto_publish: "off",
    cooldown_hours: 48,
  },
  env_requirements: [],
  auth_methods: ["api_key"],
  enabled_by_default: false,
};

const CURSOR: Agent = {
  id: "agt_cursor",
  key: "cursor",
  kind: "builtin",
  display_name: "Cursor CLI",
  t3_provider: "cursor",
  executable: "cursor-agent",
  upstream_sync_supported: false,
  version_policy: {
    range: "",
    auto_discover: false,
    auto_publish: "off",
    cooldown_hours: 48,
  },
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
  agents?: Agent[];
  runtimes?: Runtime[];
  cliSource?: components["schemas"]["AgentPackageSettings"]["cli_source"];
  claudeVersions?: components["schemas"]["AgentVersion"][];
  preview?: Preview;
}) {
  vi.spyOn(api.agents, "list").mockResolvedValue({ items: overrides?.agents ?? [CLAUDE, QWEN] });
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
    mockCatalog({
      preview: {
        ...DEFAULT_PREVIEW,
        default_stable: { ...DEFAULT_PREVIEW.default_stable, warning: "override_platform_pending" },
      },
    });
    const onSelectAgent = vi.fn();
    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage onSelectAgent={onSelectAgent} />);

    expect(await screen.findByTestId("agent-tab-claude-code")).toBeVisible();
    expect(
      screen.getByText(
        i18n.t("platform:agents.preinstalledFromDefault", {
          runtime: "v0.1.15",
          version: "2.1.300",
        }),
      ),
    ).toBeVisible();
    expect(await screen.findByText("2.1.340")).toBeVisible();
    expect(
      screen.getByText(i18n.t("platform:agents.preview.warnings.override_platform_pending")),
    ).toBeVisible();
    expect(screen.getByText("Acme")).toBeVisible();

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
    await fillInput(user, rangeInput, ">=2.1.310 <3.0.0");

    await user.click(
      within(policyCard).getByRole("button", { name: i18n.t("platform:agents.policy.save") }),
    );
    await waitFor(() =>
      expect(updateAgent).toHaveBeenCalledWith({
        path: { agent: "claude-code" },
        body: {
          version_policy: {
            range: ">=2.1.310 <3.0.0",
          },
        },
      }),
    );

    await user.click(
      within(policyCard).getByRole("button", { name: i18n.t("platform:agents.policy.syncNow") }),
    );
    await waitFor(() => expect(syncSpy).toHaveBeenCalledWith({ path: { agent: "claude-code" } }));
  });

  it("confirms CLI delivery mode switch, hides package option when unused, and validates SemVer range & AddVersionDialog", async () => {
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

    expect(await screen.findByTestId("agent-image-mode-note-claude-code")).toBeVisible();

    const policyCard = screen.getByTestId("agent-policy-claude-code");
    const rangeInput = within(policyCard).getByLabelText(i18n.t("platform:agents.policy.range"));
    await user.clear(rangeInput);
    await fillInput(user, rangeInput, "not-a-semver!!");
    expect(
      within(policyCard).getByText(i18n.t("platform:agents.policy.rangeInvalid")),
    ).toBeVisible();
    expect(
      within(policyCard).getByRole("button", { name: i18n.t("platform:agents.policy.save") }),
    ).toBeDisabled();

    const deliveryCard = await screen.findByTestId("agent-cli-delivery-card");
    const modeSelect = await within(deliveryCard).findByRole("combobox", {
      name: i18n.t("platform:agents.cliSource.mode"),
    });
    await user.click(modeSelect);
    expect(
      screen.queryByRole("option", { name: i18n.t("platform:agents.cliSource.modes.package") }),
    ).toBeNull();
    await user.click(
      await screen.findByRole("option", {
        name: i18n.t("platform:agents.cliSource.modes.managed"),
      }),
    );
    expect(updateSettings).not.toHaveBeenCalled();
    const confirmDialog = await screen.findByRole("alertdialog");
    await user.click(
      within(confirmDialog).getByRole("button", {
        name: i18n.t("platform:agents.cliSource.confirmAction"),
      }),
    );
    await waitFor(() =>
      expect(updateSettings).toHaveBeenCalledWith({
        body: { cli_source: "managed", auto_fetch_on_publish: false },
      }),
    );

    await user.click(screen.getByRole("button", { name: i18n.t("platform:agents.addVersion") }));
    const dialog = await screen.findByRole("dialog");
    const verInput = within(dialog).getByLabelText(i18n.t("agents:fields.version"));
    await fillInput(user, verInput, "nightly");
    expect(within(dialog).getByText(i18n.t("platform:agents.validation.semver"))).toBeVisible();
    expect(
      within(dialog).getByRole("button", { name: i18n.t("common:actions.add") }),
    ).toBeDisabled();
  });

  it("shows warning when CLI delivery mode is ineffective and allows clearing npmSpec in AddVersionDialog", async () => {
    mockCatalog({ cliSource: "package" });
    vi.spyOn(api.platform, "getAgentPackageSettings").mockResolvedValue({
      cli_source: "package",
      auto_fetch_on_publish: false,
      effective: false,
      ineffective_reason: "object_storage_not_configured",
      start_wait: "bounded",
      start_wait_seconds: 180,
      fail_on_noncompliant_image: false,
    });
    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage />);

    expect(await screen.findByTestId("agent-cli-source-ineffective")).toBeVisible();
    expect(screen.getByTestId("agent-cli-source-deprecated")).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("platform:agents.addVersion") }));
    const dialog = await screen.findByRole("dialog");
    await fillInput(user, within(dialog).getByLabelText(i18n.t("agents:fields.version")), "2.2.0");
    await user.click(
      within(dialog).getByRole("checkbox", {
        name: i18n.t("platform:agents.packages.optionalToggle"),
      }),
    );
    const npmInput = within(dialog).getByLabelText(i18n.t("platform:agents.packages.npmSpec"));
    expect(npmInput).toHaveValue("@anthropic-ai/claude-code@2.2.0");
    await user.clear(npmInput);
    expect(npmInput).toHaveValue("");
  });

  it("locks creation fields while pending and on partial-success retry in AddVersionDialog", async () => {
    mockCatalog({ cliSource: "managed" });
    let resolveCreate!: (value: components["schemas"]["AgentVersion"]) => void;
    const createVersion = vi.spyOn(api.agents, "createVersion").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveCreate = resolve;
        }),
    );
    const verifyVersion = vi
      .spyOn(api.agents, "verifyVersion")
      .mockRejectedValueOnce(new Error("verify failed"))
      .mockResolvedValueOnce({} as never);
    const publishVersion = vi.spyOn(api.agents, "publishVersion").mockResolvedValue({} as never);

    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage />);

    await user.click(
      await screen.findByRole("button", { name: i18n.t("platform:agents.addVersion") }),
    );
    const dialog = within(await screen.findByRole("dialog"));
    const verInput = dialog.getByLabelText(i18n.t("agents:fields.version"));
    const runtimeInput = dialog.getByLabelText(i18n.t("agents:fields.runtime"));
    const npmInput = dialog.getByLabelText(i18n.t("platform:agents.packages.npmSpec"));
    const integrityInput = dialog.getByLabelText(i18n.t("platform:agents.packages.integrity"));
    await fillInput(user, verInput, "2.3.0");
    await fillInput(user, integrityInput, `sha512-${"a".repeat(86)}==`);
    await user.click(
      dialog.getByRole("checkbox", { name: i18n.t("platform:agents.publishStableNow") }),
    );
    await user.click(dialog.getByRole("button", { name: i18n.t("common:actions.add") }));

    await waitFor(() => expect(createVersion).toHaveBeenCalledTimes(1));
    expect(verInput).toBeDisabled();
    expect(runtimeInput).toBeDisabled();
    expect(npmInput).toBeDisabled();
    expect(integrityInput).toBeDisabled();

    resolveCreate({ version: "2.3.0" } as components["schemas"]["AgentVersion"]);
    await waitFor(() => expect(verifyVersion).toHaveBeenCalledTimes(1));
    expect(verInput).toBeDisabled();
    expect(
      dialog.getByText(i18n.t("platform:agents.retryVerifyPublishNotice", { version: "2.3.0" })),
    ).toBeVisible();

    await user.click(
      dialog.getByRole("button", { name: i18n.t("platform:agents.retryVerifyPublish") }),
    );
    await waitFor(() => expect(publishVersion).toHaveBeenCalledTimes(1));
    expect(createVersion).toHaveBeenCalledTimes(1);
    expect(verifyVersion).toHaveBeenCalledTimes(2);
  });

  it("edits Agent display_name with Unicode length validation, trimmed payload, and inline-only error", async () => {
    mockCatalog();
    const updateAgent = vi
      .spyOn(api.agents, "update")
      .mockRejectedValueOnce(new ApiError(409, "CONFLICT", "conflict"))
      .mockResolvedValueOnce({ ...CLAUDE, display_name: "Claude Code Pro" });
    const toastSpy = vi.spyOn(toast, "add");
    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage />);

    const tab = await screen.findByTestId("agent-tab-claude-code");
    await user.click(
      within(tab).getByRole("button", { name: i18n.t("platform:agents.rename.action") }),
    );
    const dialog = within(await screen.findByRole("dialog"));
    const input = dialog.getByLabelText(i18n.t("platform:agents.rename.label"));
    const saveBtn = dialog.getByRole("button", { name: i18n.t("common:actions.save") });
    expect(input).toHaveValue("Claude Code");
    expect(saveBtn).toBeDisabled();

    await user.clear(input);
    await fillInput(user, input, "   ");
    expect(dialog.getByText(i18n.t("platform:agents.rename.invalid"))).toBeVisible();
    expect(saveBtn).toBeDisabled();

    await user.clear(input);
    await fillInput(user, input, "🚀".repeat(101));
    expect(dialog.getByText(i18n.t("platform:agents.rename.invalid"))).toBeVisible();
    expect(saveBtn).toBeDisabled();

    await user.clear(input);
    await fillInput(user, input, "  Claude Code Pro  ");
    expect(saveBtn).not.toBeDisabled();
    await user.click(saveBtn);

    expect(await dialog.findByRole("alert")).toBeVisible();
    expect(toastSpy).not.toHaveBeenCalledWith(expect.objectContaining({ type: "error" }));
    expect(updateAgent).toHaveBeenCalledWith({
      path: { agent: "claude-code" },
      body: { display_name: "Claude Code Pro" },
    });

    await user.click(saveBtn);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(updateAgent).toHaveBeenCalledTimes(2);
  });

  it("preserves the recovered range when repairing automatic publishing", async () => {
    const agent = {
      ...CLAUDE,
      invalid_policy_fields: ["auto_publish"],
      version_policy: { ...CLAUDE.version_policy, range: "<91.0.0", auto_publish: "off" as const },
    };
    mockCatalog({ agents: [agent] });
    const update = vi.spyOn(api.agents, "update").mockResolvedValue(CLAUDE);
    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage />);
    const card = within(await screen.findByTestId("agent-policy-claude-code"));
    expect(card.getByRole("alert")).toHaveTextContent(i18n.t("platform:agents.policy.autoPublish"));
    expect(card.getByLabelText(i18n.t("platform:agents.policy.range"))).toHaveValue("<91.0.0");
    await user.click(card.getByRole("button", { name: i18n.t("platform:agents.policy.save") }));
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        path: { agent: "claude-code" },
        body: { version_policy: { auto_publish: "off" } },
      }),
    );
  });

  it("requires confirmation to replace an unreadable policy with an unrestricted one", async () => {
    const policy = {
      range: "",
      auto_discover: false,
      auto_publish: "off" as const,
      cooldown_hours: 48,
    };
    mockCatalog({
      agents: [{ ...CLAUDE, invalid_policy_fields: Object.keys(policy), version_policy: policy }],
    });
    const update = vi.spyOn(api.agents, "update").mockResolvedValue(CLAUDE);
    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage />);
    const card = within(await screen.findByTestId("agent-policy-claude-code"));
    const save = card.getByRole("button", { name: i18n.t("platform:agents.policy.save") });
    expect(save).toBeDisabled();
    await user.click(
      card.getByRole("checkbox", { name: i18n.t("platform:agents.policy.confirmUnrestricted") }),
    );
    await user.click(save);
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        path: { agent: "claude-code" },
        body: { version_policy: policy },
      }),
    );
  });

  it("repairs only invalid fields and requires an explicit replacement for a lost range", async () => {
    const agent = {
      ...CLAUDE,
      invalid_policy_fields: ["range", "auto_publish"],
      version_policy: { ...CLAUDE.version_policy, range: "", auto_publish: "off" as const },
    };
    mockCatalog({ agents: [agent] });
    const update = vi.spyOn(api.agents, "update").mockResolvedValue(CLAUDE);
    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage />);
    const card = within(await screen.findByTestId("agent-policy-claude-code"));
    const save = card.getByRole("button", { name: i18n.t("platform:agents.policy.save") });
    expect(save).toBeDisabled();
    await fillInput(user, card.getByLabelText(i18n.t("platform:agents.policy.range")), "<2");
    await user.click(save);
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        path: { agent: "claude-code" },
        body: { version_policy: { range: "<2", auto_publish: "off" } },
      }),
    );
  });

  it("shows cooldown validation error and unlocks Save when auto_publish is switched off", async () => {
    mockCatalog();
    const updateAgent = vi.spyOn(api.agents, "update").mockResolvedValue(CLAUDE);
    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage />);

    const policyCard = await screen.findByTestId("agent-policy-claude-code");
    const autoPublishSelect = within(policyCard).getByRole("combobox", {
      name: i18n.t("platform:agents.policy.autoPublish"),
    });
    await user.click(autoPublishSelect);
    await user.click(
      await screen.findByRole("option", {
        name: i18n.t("platform:agents.policy.autoPublishModes.beta"),
      }),
    );

    const cooldownInput = within(policyCard).getByLabelText(
      i18n.t("platform:agents.policy.cooldownHours"),
    );
    const saveBtn = within(policyCard).getByRole("button", {
      name: i18n.t("platform:agents.policy.save"),
    });
    await user.clear(cooldownInput);
    expect(
      within(policyCard).getByText(i18n.t("platform:agents.policy.cooldownHoursInvalid")),
    ).toBeVisible();
    expect(saveBtn).toBeDisabled();

    await user.click(autoPublishSelect);
    await user.click(
      await screen.findByRole("option", {
        name: i18n.t("platform:agents.policy.autoPublishModes.off"),
      }),
    );
    expect(
      within(policyCard).queryByLabelText(i18n.t("platform:agents.policy.cooldownHours")),
    ).toBeNull();
    expect(saveBtn).toBeEnabled();
    await user.click(saveBtn);
    await waitFor(() =>
      expect(updateAgent).toHaveBeenCalledWith(
        expect.objectContaining({
          path: { agent: "claude-code" },
          body: expect.objectContaining({
            version_policy: { auto_publish: "off" },
          }),
        }),
      ),
    );
  });

  it("enables manifest upstream sync for Antigravity, locks AddVersionDialog to binary with sha512, and keeps unsupported binary agents disabled", async () => {
    mockCatalog({ agents: [ANTIGRAVITY, CURSOR], cliSource: "managed" });
    const syncSpy = vi.spyOn(api.agents, "syncUpstreamVersions").mockResolvedValue({
      agent_key: "antigravity",
      npm_package: "",
      upstream_source: "manifest:antigravity",
      discovered: ["1.5.27"],
      published: [],
      skipped_count: 0,
      checked_at: "2026-12-15T10:00:00Z",
    });
    const createVersion = vi.spyOn(api.agents, "createVersion").mockResolvedValue({
      id: "agv_1",
      version: "1.5.28",
    } as components["schemas"]["AgentVersion"]);

    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage />);

    const agyTab = await screen.findByTestId("agent-tab-antigravity");
    expect(within(agyTab).getByText(i18n.t("platform:agents.manifestBadge"))).toBeVisible();

    const policyCard = within(agyTab).getByTestId("agent-policy-antigravity");
    expect(
      within(policyCard).getByText(i18n.t("platform:agents.policy.autoDiscoverManifestHelp")),
    ).toBeVisible();
    const discoverSwitch = within(policyCard).getByRole("switch", {
      name: i18n.t("platform:agents.policy.autoDiscover"),
    });
    expect(discoverSwitch).toBeEnabled();

    const syncBtn = within(policyCard).getByRole("button", {
      name: i18n.t("platform:agents.policy.syncNow"),
    });
    expect(syncBtn).toBeEnabled();
    await user.click(syncBtn);
    await waitFor(() => expect(syncSpy).toHaveBeenCalledWith({ path: { agent: "antigravity" } }));

    await user.click(
      within(agyTab).getByRole("button", { name: i18n.t("platform:agents.addVersion") }),
    );
    const dialog = within(await screen.findByRole("dialog"));
    expect(dialog.getByText(i18n.t("platform:runtimes.cliOverrides.binaryOnlyHint"))).toBeVisible();
    expect(dialog.queryByLabelText(i18n.t("platform:agents.packages.npmSpec"))).toBeNull();

    const sha512 = "a".repeat(128);
    const url =
      "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.28-100/linux-x64/cli_linux_x64.tar.gz";
    await fillInput(user, dialog.getByLabelText(i18n.t("agents:fields.version")), "1.5.28");
    const urlInput = dialog.getByLabelText(
      i18n.t("platform:agents.packages.url", { platform: "linux-x64" }),
    );
    await user.click(urlInput);
    await user.paste(url);
    const checksumInput = dialog.getByLabelText(
      i18n.t("platform:agents.packages.checksum", { platform: "linux-x64" }),
    );
    await user.click(checksumInput);
    await user.paste(sha512);
    await fillInput(
      user,
      dialog.getByLabelText(i18n.t("platform:agents.packages.command", { platform: "linux-x64" })),
      "antigravity",
    );
    await user.click(dialog.getByRole("button", { name: i18n.t("common:actions.add") }));

    await waitFor(() =>
      expect(createVersion).toHaveBeenCalledWith({
        path: { agent: "antigravity" },
        body: {
          version: "1.5.28",
          compatible_runtime: undefined,
          packages: {
            binary: {
              "linux-x64": { url, sha512, command: "antigravity" },
            },
          },
        },
      }),
    );

    await user.click(screen.getByRole("tab", { name: /Cursor CLI/ }));
    const cursorPolicy = await screen.findByTestId("agent-policy-cursor");
    expect(
      within(cursorPolicy).getByText(i18n.t("platform:agents.policy.syncNotSupportedNote")),
    ).toBeVisible();
    expect(
      within(cursorPolicy).queryByRole("switch", {
        name: i18n.t("platform:agents.policy.autoDiscover"),
      }),
    ).toBeNull();
    expect(
      within(cursorPolicy).queryByRole("button", {
        name: i18n.t("platform:agents.policy.syncNow"),
      }),
    ).toBeNull();
  });

  it("isolates draftRange typing so the 200-row versions DataTable triggers 0 re-renders", async () => {
    tableRenderCounter.versionsTableRenders = 0;
    const versions = Array.from({ length: 200 }, (_, i) => ({
      id: `agv_${i}`,
      agent_key: "claude-code",
      version: `2.1.${i}`,
      status: "published" as const,
      channel: "stable" as const,
      semver_valid: true,
      created_at: "2026-12-01T00:00:00Z",
    }));
    mockCatalog({ claudeVersions: versions as never });

    renderWithQueryClient(<AgentCatalogPage />);

    const policyCard = await screen.findByTestId("agent-policy-claude-code");
    await screen.findByText("2.1.0");
    await screen.findByText("2.1.340");
    await waitFor(() =>
      expect(
        screen.getByText(
          i18n.t("platform:agents.preinstalledFromDefault", {
            runtime: "v0.1.15",
            version: "2.1.300",
          }),
        ),
      ).toBeVisible(),
    );
    const rendersAfterMount = tableRenderCounter.versionsTableRenders;
    expect(rendersAfterMount).toBeGreaterThan(0);

    const rangeInput = within(policyCard).getByLabelText(i18n.t("platform:agents.policy.range"));
    let val = ">=2.1.300 ";
    for (const ch of "<3.0.0-rc.1") {
      val += ch;
      fireEvent.change(rangeInput, { target: { value: val } });
    }

    expect(rangeInput).toHaveValue(val);
    expect(tableRenderCounter.versionsTableRenders).toBe(rendersAfterMount);
  });

  it("switches to searchable OptionSelect when >30 agents and caps AddVersionDialog datalist to 50 options", async () => {
    const manyAgents: Agent[] = Array.from({ length: 35 }, (_, i) => ({
      ...CLAUDE,
      id: `agt_${i}`,
      key: i === 0 ? "claude-code" : `agent-${String(i).padStart(2, "0")}`,
      display_name: i === 0 ? "Claude Code" : `Agent ${String(i).padStart(2, "0")}`,
    }));
    const manyRuntimes: Runtime[] = Array.from({ length: 120 }, (_, i) => ({
      ...DEFAULT_RUNTIME,
      id: `rtv_${i}`,
      version: `v0.1.${i}`,
      is_default: i === 0,
      installed_clis: { "claude-code": `2.1.${i}` },
    }));
    mockCatalog({ agents: manyAgents, runtimes: manyRuntimes });

    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage />);

    expect(
      await screen.findByRole("combobox", { name: i18n.t("nav:items.agentCatalog") }),
    ).toBeVisible();
    expect(screen.queryByRole("tablist")).toBeNull();

    await user.click(screen.getByRole("button", { name: i18n.t("platform:agents.addVersion") }));
    const dialog = await screen.findByRole("dialog");
    const datalist = dialog.querySelector("datalist");
    expect(datalist?.querySelectorAll("option")).toHaveLength(50);
  });
});
