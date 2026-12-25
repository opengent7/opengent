import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { parseOfflineManifest, RuntimesPage } from "~/features/platform/components/RuntimesPage";
import { missingTrustedIssuer } from "~/features/platform/runtimeFeatures";
import { i18n } from "~/i18n";

vi.mock("~/features/platform/components/RuntimeRolloutsSection", () => ({
  RuntimeRolloutsSection: () => <div data-testid="mock-runtime-rollouts" />,
}));

type Runtime = components["schemas"]["RuntimeVersion"];

const RUNTIME: Runtime = {
  id: "rtv_1",
  version: "0.4.0",
  image: `registry.example.com/opengent/runtime@sha256:${"a".repeat(64)}`,
  t3_version: "0.0.46",
  runtime_agent_version: "0.4.0",
  min_client_version: "",
  agent_constraints: {},
  features: ["trusted_issuer", "acp:qwen-code"],
  installed_clis: { "claude-code": "2.1.300", codex: "0.162.1" },
  manifest_source: "image_labels",
  status: "published",
  is_default: true,
  blocked_reason: "",
  created_at: "2026-10-20T08:00:00Z",
};

const label = (key: "trusted_issuer" | "mcp_assertion" | "acp_qwen_code" | "ide_code_server") =>
  i18n.t(`platform:runtimes.features.items.${key}.label`);

function setup(
  items: Runtime[] = [RUNTIME],
  desktopPolicies: components["schemas"]["DesktopChannelPolicy"][] = [
    {
      channel: "stable",
      recommended_version: "1.2.0",
      minimum_version: "1.0.0",
      update_url: "/downloads/desktop/stable/",
    },
    {
      channel: "beta",
      recommended_version: "",
      minimum_version: "",
      update_url: "/downloads/desktop/beta/",
    },
  ],
  pageProps?: React.ComponentProps<typeof RuntimesPage>,
  getSystemSettings?: () => Promise<components["schemas"]["SystemSettings"]>,
) {
  vi.spyOn(api.runtimes, "list").mockResolvedValue({ items });
  vi.spyOn(api.desktopReleases, "getPolicy").mockResolvedValue({ items: desktopPolicies });
  vi.spyOn(api.platform, "getT3Policy").mockResolvedValue({
    organization: "OpenGent",
    support_url: "",
    max_runtime_mode_ceiling: "full-access",
    allowed_clients: ["desktop", "local-browser", "remote"],
    allow_webhook_tasks: false,
    allow_preview_tunnel: true,
    allow_worktree_layout_commands: true,
    allow_linked_environments: false,
    managed_settings: {},
    allowed_setting_keys: ["defaultRuntimeMode"],
  });
  vi.spyOn(api.platform, "getRuntimeRegistrationSettings").mockResolvedValue({
    auto_verify_on_register: true,
    auto_promote: "manual",
  });
  const systemSettingsSpy = vi.spyOn(api.platform, "getSystemSettings");
  if (getSystemSettings) {
    systemSettingsSpy.mockImplementation(getSystemSettings);
  } else {
    systemSettingsSpy.mockResolvedValue({
      public_url: "https://opengent.example.com",
      env_domain: "env.opengent.example.com",
      branding: {},
      default_locale: "zh-CN",
      default_timezone: "Asia/Shanghai",
    } as components["schemas"]["SystemSettings"]);
  }
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return {
    client,
    systemSettingsSpy,
    ...render(
      <QueryClientProvider client={client}>
        <RuntimesPage {...pageProps} />
      </QueryClientProvider>,
    ),
  };
}

async function openAddDialog() {
  await userEvent.click(
    await screen.findByRole("button", { name: i18n.t("platform:runtimes.add") }),
  );
  return screen.findByRole("dialog");
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("missingTrustedIssuer", () => {
  it.each([
    [[], false],
    [["trusted_issuer"], false],
    [["mcp_assertion"], true],
    [["mcp_assertion", "trusted_issuer"], false],
    [["acp:qwen-code", "mcp_assertion"], true],
  ] as const)("%j -> %s", (features, want) => {
    expect(missingTrustedIssuer(features)).toBe(want);
  });
});

describe("RuntimesPage compatibility & metadata", () => {
  it("shows preinstalled CLIs, manifest source, and compatible agent ranges read-only", async () => {
    setup([
      RUNTIME,
      {
        ...RUNTIME,
        id: "rtv_2",
        version: "0.5.0",
        is_default: false,
        installed_clis: undefined,
        manifest_source: "manual",
        agent_constraints: { codex: ">=0.150.0" },
      },
    ]);
    expect(await screen.findByText("claude-code 2.1.300")).toBeVisible();
    expect(screen.getByText("codex 0.162.1")).toBeVisible();
    expect(screen.getByText(i18n.t("platform:runtimes.sources.image_labels"))).toBeVisible();
    expect(screen.getByText(i18n.t("platform:runtimes.sources.manual"))).toBeVisible();
    expect(screen.getByText("codex >=0.150.0")).toBeVisible();
    expect(screen.getByText(i18n.t("platform:runtimes.anyAgent"))).toBeVisible();
  });

  it("shows controlled_access_v2, t3_v2_migrations count, settings_defaults_digest, and desktop policy alignment warning", async () => {
    setup(
      [
        {
          ...RUNTIME,
          min_client_version: "1.5.0",
          controlled_access_v2: true,
          t3_v2_migrations: [1, 2, 3, 4],
          settings_defaults_digest: "sha256:abcdef1234567890",
        },
      ],
      [
        {
          channel: "stable",
          recommended_version: "1.4.0",
          minimum_version: "1.0.0",
          update_url: "/downloads/desktop/stable/",
        },
      ],
    );
    expect(await screen.findByText(i18n.t("platform:runtimes.controlledAccessV2"))).toBeVisible();
    expect(
      screen.getByText(i18n.t("platform:runtimes.v2MigrationsCount", { count: 4 })),
    ).toBeVisible();
    expect(
      screen.getByText(i18n.t("platform:runtimes.settingsDigest", { digest: "sha256:abcde" })),
    ).toBeVisible();
    const warning = await screen.findByTestId("runtime-desktop-policy-warning");
    expect(warning).toBeVisible();
    expect(warning).toHaveTextContent("1.5.0");
    expect(warning).toHaveTextContent("1.0.0");
  });

  it("returns structured validation hints for offline RuntimeManifest inputs", () => {
    const syntaxErr = parseOfflineManifest("{bad");
    expect(syntaxErr.ok).toBe(false);
    if (!syntaxErr.ok) expect(syntaxErr.issues[0]?.code).toBe("syntax");

    const arrayErr = parseOfflineManifest("[]");
    expect(arrayErr.ok).toBe(false);
    if (!arrayErr.ok) expect(arrayErr.issues).toEqual([{ code: "notObject" }]);

    const fieldsErr = parseOfflineManifest(
      JSON.stringify({
        schema: 2,
        version: "latest",
        t3_version: "",
        features: "not-array",
        t3_v2_migrations: [0, -1],
        controlled_access_v2: "yes",
      }),
    );
    expect(fieldsErr.ok).toBe(false);
    if (!fieldsErr.ok) {
      expect(fieldsErr.issues.map((i) => i.code)).toEqual([
        "schema",
        "version",
        "t3_version",
        "features",
        "t3_v2_migrations",
        "controlled_access_v2",
      ]);
    }

    const valid = parseOfflineManifest(
      JSON.stringify({
        schema: 1,
        version: "0.6.0",
        t3_version: "0.2.0",
        features: ["trusted_issuer"],
        settings_defaults_digest: "deadbeef1234",
        t3_v2_migrations: [1, 2, 3],
        controlled_access_v2: true,
      }),
    );
    expect(valid).toEqual({
      ok: true,
      value: {
        schema: 1,
        version: "0.6.0",
        t3_version: "0.2.0",
        features: ["trusted_issuer"],
        settings_defaults_digest: "deadbeef1234",
        t3_v2_migrations: [1, 2, 3],
        controlled_access_v2: true,
      },
    });
  });
});

describe("RuntimesPage auto-register & legacy fallback", () => {
  it("shows declared features read-only in the list", async () => {
    setup();
    expect(await screen.findByText(label("trusted_issuer"))).toBeVisible();
    expect(screen.getByText(label("acp_qwen_code"))).toBeVisible();
    expect(screen.queryByText(label("mcp_assertion"))).toBeNull();
    expect(screen.queryByRole("checkbox")).toBeNull();
  });

  it("defaults to auto-registering from an image digest without manual feature checkboxes", async () => {
    setup([]);
    const digest = `registry.example.com/opengent/runtime@sha256:${"b".repeat(64)}`;
    const register = vi.spyOn(api.runtimes, "registerFromImage").mockResolvedValue({
      created: true,
      verification_id: "rvf_1",
      runtime: { ...RUNTIME, version: "0.5.0", image: digest },
    });
    const user = userEvent.setup();
    const dialog = within(await openAddDialog());

    expect(dialog.queryByRole("checkbox", { name: label("trusted_issuer") })).toBeNull();
    await user.type(dialog.getByLabelText(i18n.t("platform:runtimes.image")), digest);
    await user.click(
      dialog.getByRole("button", { name: i18n.t("platform:runtimes.offlineOptionsToggle") }),
    );
    await user.type(dialog.getByLabelText(i18n.t("platform:runtimes.versionOverride")), "0.5.0");
    await user.click(
      dialog.getByRole("checkbox", { name: i18n.t("platform:runtimes.skipAutoVerify") }),
    );
    await user.click(
      dialog.getByRole("button", { name: i18n.t("platform:runtimes.registerFromImage") }),
    );

    await waitFor(() => expect(register).toHaveBeenCalledTimes(1));
    expect(register.mock.calls[0]?.[0]?.body).toEqual({
      image: digest,
      version: "0.5.0",
      manifest: undefined,
      auto_verify: false,
    });
  });

  it("supports submitting an offline runtime.json manifest in auto-register mode", async () => {
    setup([]);
    const digest = `registry.example.com/opengent/runtime@sha256:${"c".repeat(64)}`;
    const register = vi.spyOn(api.runtimes, "registerFromImage").mockResolvedValue({
      created: true,
      runtime: { ...RUNTIME, version: "0.5.1", image: digest, manifest_source: "manifest" },
    });
    const user = userEvent.setup();
    const dialog = within(await openAddDialog());

    await user.type(dialog.getByLabelText(i18n.t("platform:runtimes.image")), digest);
    await user.click(
      dialog.getByRole("button", { name: i18n.t("platform:runtimes.offlineOptionsToggle") }),
    );
    const manifestInput = dialog.getByLabelText(i18n.t("platform:runtimes.manifestJson"));
    await user.click(manifestInput);
    await user.paste("{invalid");
    expect(dialog.getByText(i18n.t("platform:runtimes.manifestJsonInvalid"))).toBeVisible();
    expect(
      dialog.getByRole("button", { name: i18n.t("platform:runtimes.registerFromImage") }),
    ).toBeDisabled();

    await user.clear(manifestInput);
    await user.paste(
      JSON.stringify({
        schema: 1,
        version: "0.5.1",
        t3_version: "0.1.15",
        features: ["trusted_issuer"],
        clis: { "claude-code": "2.1.300" },
      }),
    );
    await user.click(
      dialog.getByRole("button", { name: i18n.t("platform:runtimes.registerFromImage") }),
    );

    await waitFor(() => expect(register).toHaveBeenCalledTimes(1));
    expect(register.mock.calls[0]?.[0]?.body).toMatchObject({
      image: digest,
      manifest: {
        schema: 1,
        version: "0.5.1",
        t3_version: "0.1.15",
        features: ["trusted_issuer"],
        clis: { "claude-code": "2.1.300" },
      },
    });
  });

  it("ignores collapsed offline inputs during validation and submission", async () => {
    setup([]);
    const digest = `registry.example.com/opengent/runtime@sha256:${"d".repeat(64)}`;
    const register = vi.spyOn(api.runtimes, "registerFromImage").mockResolvedValue({
      created: true,
      runtime: { ...RUNTIME, version: "0.5.2", image: digest },
    });
    const user = userEvent.setup();
    const dialog = within(await openAddDialog());

    await user.type(dialog.getByLabelText(i18n.t("platform:runtimes.image")), digest);
    const toggle = dialog.getByRole("button", {
      name: i18n.t("platform:runtimes.offlineOptionsToggle"),
    });
    await user.click(toggle);
    await user.type(dialog.getByLabelText(i18n.t("platform:runtimes.versionOverride")), "0.5.2");
    const manifestInput = dialog.getByLabelText(i18n.t("platform:runtimes.manifestJson"));
    await user.click(manifestInput);
    await user.paste("{invalid");
    const submit = dialog.getByRole("button", {
      name: i18n.t("platform:runtimes.registerFromImage"),
    });
    expect(submit).toBeDisabled();

    await user.click(toggle);
    expect(submit).toBeEnabled();
    await user.click(submit);

    await waitFor(() => expect(register).toHaveBeenCalledTimes(1));
    expect(register.mock.calls[0]?.[0]?.body).toEqual({
      image: digest,
      version: undefined,
      manifest: undefined,
      auto_verify: undefined,
    });
  });

  it("allows legacy manual registration with selected features in enum order", async () => {
    setup([]);
    const create = vi.spyOn(api.runtimes, "create").mockResolvedValue(RUNTIME);
    const user = userEvent.setup();
    const dialog = within(await openAddDialog());

    await user.click(
      dialog.getByRole("button", { name: i18n.t("platform:runtimes.switchToManual") }),
    );
    await user.type(dialog.getByLabelText(i18n.t("platform:runtimes.version")), "0.5.0");
    await user.type(dialog.getByLabelText(i18n.t("platform:runtimes.t3")), "0.0.47");
    await user.type(
      dialog.getByLabelText(i18n.t("platform:runtimes.image")),
      `registry.example.com/opengent/runtime@sha256:${"b".repeat(64)}`,
    );
    await user.click(dialog.getByRole("checkbox", { name: label("ide_code_server") }));
    await user.click(dialog.getByRole("checkbox", { name: label("acp_qwen_code") }));
    await user.click(dialog.getByRole("checkbox", { name: label("trusted_issuer") }));
    await user.click(dialog.getByRole("button", { name: i18n.t("common:actions.add") }));

    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[0]?.body).toMatchObject({
      version: "0.5.0",
      t3_version: "0.0.47",
      features: ["trusted_issuer", "acp:qwen-code", "ide:code-server"],
    });
  });

  it("locks creation fields while pending and on retry when manual create+publish fails at publish step", async () => {
    setup([]);
    let resolveCreate!: (value: components["schemas"]["RuntimeVersion"]) => void;
    const create = vi.spyOn(api.runtimes, "create").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveCreate = resolve;
        }),
    );
    const publish = vi
      .spyOn(api.runtimes, "publish")
      .mockRejectedValueOnce(new Error("gate failed"))
      .mockResolvedValueOnce({ ...RUNTIME, version: "0.5.9", status: "published" });
    const user = userEvent.setup();
    const dialog = within(await openAddDialog());

    await user.click(
      dialog.getByRole("button", { name: i18n.t("platform:runtimes.switchToManual") }),
    );
    const versionInput = dialog.getByLabelText(i18n.t("platform:runtimes.version"));
    const imageInput = dialog.getByLabelText(i18n.t("platform:runtimes.image"));
    await user.type(versionInput, "0.5.9");
    await user.type(dialog.getByLabelText(i18n.t("platform:runtimes.t3")), "0.0.47");
    await user.type(imageInput, `registry.example.com/opengent/runtime@sha256:${"e".repeat(64)}`);
    await user.click(
      dialog.getByRole("checkbox", { name: i18n.t("platform:runtimes.publishNow") }),
    );
    await user.click(dialog.getByRole("button", { name: i18n.t("common:actions.add") }));

    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(versionInput).toBeDisabled();
    expect(imageInput).toBeDisabled();

    resolveCreate({ ...RUNTIME, version: "0.5.9", status: "testing", is_default: false });
    await waitFor(() => expect(publish).toHaveBeenCalledTimes(1));
    expect(versionInput).toBeDisabled();
    expect(
      dialog.getByText(i18n.t("platform:runtimes.retryPublishNotice", { version: "0.5.9" })),
    ).toBeVisible();

    await user.click(
      dialog.getByRole("button", { name: i18n.t("platform:runtimes.retryPublish") }),
    );
    await waitFor(() => expect(publish).toHaveBeenCalledTimes(2));
    expect(create).toHaveBeenCalledTimes(1);
  });

  it("warns, without blocking, when mcp_assertion lacks trusted_issuer in manual mode", async () => {
    setup([]);
    const user = userEvent.setup();
    const dialog = within(await openAddDialog());
    await user.click(
      dialog.getByRole("button", { name: i18n.t("platform:runtimes.switchToManual") }),
    );
    const hint = i18n.t("platform:runtimes.features.mcpNeedsTrustedIssuer");

    expect(dialog.queryByText(hint)).toBeNull();
    await user.click(dialog.getByRole("checkbox", { name: label("mcp_assertion") }));
    expect(dialog.getByText(hint)).toBeVisible();
    await user.click(dialog.getByRole("checkbox", { name: label("trusted_issuer") }));
    expect(dialog.queryByText(hint)).toBeNull();
  });

  it("opens the override confirmation directly when setting an unverified runtime as default", async () => {
    const unverified: Runtime = {
      ...RUNTIME,
      id: "rtv_unverified",
      version: "0.6.0",
      is_default: false,
      latest_verification: undefined,
    };
    setup([unverified]);
    const setDefault = vi.spyOn(api.runtimes, "setDefault").mockResolvedValue({
      ...unverified,
      is_default: true,
    });
    const user = userEvent.setup();
    await user.click(
      await screen.findByRole("button", {
        name: i18n.t("platform:actionsFor", { name: "0.6.0" }),
      }),
    );
    await user.click(
      await screen.findByRole("menuitem", { name: i18n.t("platform:runtimes.setDefault") }),
    );
    expect(setDefault).not.toHaveBeenCalled();
    expect(await screen.findByText(i18n.t("platform:verification.gateHelp"))).toBeVisible();
  });

  it("switches between versions, rollouts, and policy tabs and renders the active section", async () => {
    const onTabChange = vi.fn();
    const user = userEvent.setup();
    const { client, rerender } = setup([RUNTIME], [], { tab: "versions", onTabChange });

    expect(await screen.findByText("0.4.0")).toBeVisible();
    expect(screen.queryByTestId("mock-runtime-rollouts")).toBeNull();

    await user.click(screen.getByRole("tab", { name: i18n.t("platform:runtimes.tabs.rollouts") }));
    expect(onTabChange).toHaveBeenCalledWith("rollouts");

    rerender(
      <QueryClientProvider client={client}>
        <RuntimesPage tab="rollouts" onTabChange={onTabChange} />
      </QueryClientProvider>,
    );
    expect(screen.getByTestId("mock-runtime-rollouts")).toBeVisible();

    await user.click(screen.getByRole("tab", { name: i18n.t("platform:runtimes.tabs.policy") }));
    expect(onTabChange).toHaveBeenCalledWith("policy");

    rerender(
      <QueryClientProvider client={client}>
        <RuntimesPage tab="policy" onTabChange={onTabChange} />
      </QueryClientProvider>,
    );
    expect(await screen.findByTestId("platform-t3-policy-card")).toBeVisible();
    await waitFor(() =>
      expect(screen.queryByTestId("runtime-verification-settings-card")).toBeNull(),
    );
    expect(await screen.findByText(i18n.t("platform:verification.settingsTitle"))).toBeVisible();
    expect(screen.getByText(i18n.t("platform:verification.tenant"))).toBeVisible();
  });

  it("disables all auto-register fields while registerFromImage is pending", async () => {
    setup([]);
    let resolveRegister!: (value: {
      created: boolean;
      runtime: components["schemas"]["RuntimeVersion"];
    }) => void;
    const register = vi.spyOn(api.runtimes, "registerFromImage").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveRegister = resolve;
        }),
    );
    const digest = `registry.example.com/opengent/runtime@sha256:${"f".repeat(64)}`;
    const user = userEvent.setup();
    const dialog = within(await openAddDialog());

    const imageInput = dialog.getByLabelText(i18n.t("platform:runtimes.image"));
    await user.type(imageInput, digest);
    const offlineToggle = dialog.getByRole("button", {
      name: i18n.t("platform:runtimes.offlineOptionsToggle"),
    });
    await user.click(offlineToggle);
    const versionInput = dialog.getByLabelText(i18n.t("platform:runtimes.versionOverride"));
    const manifestInput = dialog.getByLabelText(i18n.t("platform:runtimes.manifestJson"));
    const skipVerifyCheckbox = dialog.getByRole("checkbox", {
      name: i18n.t("platform:runtimes.skipAutoVerify"),
    });
    await user.type(versionInput, "0.6.0");
    await user.click(
      dialog.getByRole("button", { name: i18n.t("platform:runtimes.registerFromImage") }),
    );

    await waitFor(() => expect(register).toHaveBeenCalledTimes(1));
    expect(imageInput).toBeDisabled();
    expect(offlineToggle).toBeDisabled();
    expect(versionInput).toBeDisabled();
    expect(manifestInput).toBeDisabled();
    expect(skipVerifyCheckbox).toHaveAttribute("aria-disabled", "true");
    expect(skipVerifyCheckbox).toHaveAttribute("data-disabled");

    resolveRegister({ created: true, runtime: { ...RUNTIME, version: "0.6.0", image: digest } });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("shows an error alert with retry in the policy tab when systemSettingsQuery fails", async () => {
    let calls = 0;
    const { client, systemSettingsSpy } = setup([RUNTIME], [], { tab: "policy" }, () => {
      calls += 1;
      if (calls === 1) return Promise.reject(new Error("settings unavailable"));
      return Promise.resolve({
        public_url: "https://opengent.example.com",
        env_domain: "env.opengent.example.com",
        branding: {},
        default_locale: "zh-CN",
        default_timezone: "Asia/Shanghai",
      } as components["schemas"]["SystemSettings"]);
    });

    const card = within(await screen.findByTestId("runtime-verification-settings-card"));
    expect(await card.findByRole("alert")).toBeVisible();

    await userEvent.click(card.getByRole("button", { name: i18n.t("common:actions.retry") }));
    await waitFor(() => expect(systemSettingsSpy).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(screen.queryByTestId("runtime-verification-settings-card")).toBeNull(),
    );
    expect(await screen.findByText(i18n.t("platform:verification.settingsTitle"))).toBeVisible();
    client.clear();
  });
});
