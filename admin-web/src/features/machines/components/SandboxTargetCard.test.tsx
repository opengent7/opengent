import type { components } from "@opengent/sdk";
import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import {
  PlatformEntryEditor,
  SandboxTargetCard,
} from "~/features/machines/components/SandboxTargetCard";
import { i18n } from "~/i18n";

type Target = components["schemas"]["Target"];
type SandboxConfig = NonNullable<Target["sandbox"]>;

function makeSandboxTarget(
  overrides: Partial<Omit<Target, "sandbox">> & {
    sandbox?: Partial<Omit<SandboxConfig, "capabilities" | "limits">> & {
      capabilities?: Partial<SandboxConfig["capabilities"]>;
      limits?: Partial<SandboxConfig["limits"]>;
    };
  } = {},
): Target {
  const { sandbox: sb, ...rest } = overrides;
  const { capabilities, limits, ...sbRest } = sb ?? {};
  return {
    id: "tgt_sb",
    name: "sandbox",
    type: "sandbox",
    access_mode: "agent",
    visibility: "tenant",
    project_ids: [],
    min_sandbox_level: "standard",
    labels: {},
    status: "ready",
    nodes_total: 0,
    nodes_ready: 0,
    pool: false,
    created_at: "2026-10-24T00:00:00Z",
    ...rest,
    sandbox: {
      driver: "e2b",
      hosting: "self-hosted",
      endpoint: "http://10.0.0.5:3000",
      region: "",
      data_processor: "",
      max_concurrency: 5,
      running_instances: 0,
      key_last4: "abcd",
      egress_policy: "sandbox",
      platform_entry: "direct",
      relay_available: false,
      instances_on_other_entry: 0,
      platform_entry_migration: "keep_until_rebuild",
      settings: { strict_account_checks: false, custom_images: true },
      driver_offered: true,
      platform_entry_editable: true,
      relay_selectable: false,
      options: {},
      egress_mode: "tunnel",
      egress_modes: ["tunnel"],
      egress_pending: 0,
      ...sbRest,
      capabilities: {
        persistence: "pause",
        hibernate: "pause",
        egress: "tunnel",
        hosting: sbRest.hosting ?? "self-hosted",
        user_isolation: true,
        custom_image: true,
        max_run_seconds: 0,
        ...capabilities,
      },
      limits: {
        max_cpu_millis: 0,
        max_memory_bytes: 0,
        max_disk_bytes: 0,
        ...limits,
      },
    },
  } as Target;
}

function wrap(node: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(<QueryClientProvider client={client}>{node}</QueryClientProvider>);
}

afterEach(() => vi.restoreAllMocks());

const relayLabel = () => i18n.t("machines:sandbox.platformEntries.relay");
const saveLabel = () => i18n.t("common:actions.save");

it("switches a sandbox target to the public relay", async () => {
  const update = vi.spyOn(api.targets, "update").mockResolvedValue({} as Target);
  const user = userEvent.setup();
  wrap(
    <PlatformEntryEditor
      tenant="acme"
      targetId="tgt_e2b"
      current="direct"
      relayAvailable
      relaySelectable
      editable
      onOtherEntry={0}
    />,
  );
  await user.click(screen.getByRole("button", { name: i18n.t("common:actions.helpTip") }));
  expect(
    await screen.findByText(i18n.t("machines:sandbox.platformEntryHelp.direct")),
  ).toBeVisible();
  expect(screen.queryByRole("button", { name: saveLabel() })).toBeNull();
  await user.click(screen.getByRole("button", { name: relayLabel() }));
  await user.click(screen.getByRole("button", { name: i18n.t("common:actions.helpTip") }));
  expect(await screen.findByText(i18n.t("machines:sandbox.platformEntryHelp.relay"))).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.platformEntryEffect"))).toBeVisible();
  await user.click(screen.getByRole("button", { name: saveLabel() }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { target: "tgt_e2b" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { platform_entry: "relay" },
    }),
  );
});

it("disables the relay when the deployment has none and counts instances on the old entry", () => {
  wrap(
    <PlatformEntryEditor
      tenant="acme"
      targetId="tgt_e2b"
      current="direct"
      relayAvailable={false}
      relaySelectable={false}
      editable
      onOtherEntry={3}
    />,
  );
  expect(screen.getByRole("button", { name: relayLabel() })).toBeDisabled();
  expect(screen.getByText(i18n.t("machines:sandbox.relayNotConfigured"))).toBeVisible();
  expect(
    screen.getByText(i18n.t("machines:sandbox.instancesOnOtherEntry", { count: 3 })),
  ).toBeVisible();
});

it("locks the entry when only super administrators may change it", () => {
  wrap(
    <PlatformEntryEditor
      tenant="acme"
      targetId="tgt_e2b"
      current="direct"
      relayAvailable
      relaySelectable={false}
      editable={false}
      onOtherEntry={0}
    />,
  );
  expect(screen.getByRole("button", { name: relayLabel() })).toBeDisabled();
  expect(
    screen.getByRole("button", { name: i18n.t("machines:sandbox.platformEntries.direct") }),
  ).toBeDisabled();
  expect(screen.getByText(i18n.t("machines:sandbox.platformEntryLocked"))).toBeVisible();
});

it("explains when the relay is configured but not allowed for the tenant", () => {
  wrap(
    <PlatformEntryEditor
      tenant="acme"
      targetId="tgt_e2b"
      current="direct"
      relayAvailable
      relaySelectable={false}
      editable
      onOtherEntry={0}
    />,
  );
  expect(screen.getByRole("button", { name: relayLabel() })).toBeDisabled();
  expect(
    screen.getByRole("button", { name: i18n.t("machines:sandbox.platformEntries.direct") }),
  ).toBeEnabled();
  expect(screen.getByText(i18n.t("machines:sandbox.relayNotAllowed"))).toBeVisible();
});

it("allows editing sandbox platform endpoint, sandbox URL, session cap and concurrency", async () => {
  const target = makeSandboxTarget({
    id: "tgt_e2b_edit",
    name: "e2b",
    status: "not_ready",
    created_at: "2026-12-04T00:00:00Z",
    sandbox: {
      endpoint: "https://app.daytona.io/api",
      key_last4: "347b",
    },
  });
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [
      {
        driver: "e2b",
        hosting: ["self-hosted", "saas"],
        capabilities: target.sandbox!.capabilities,
        limits: target.sandbox!.limits,
        egress_modes: ["tunnel"],
      },
    ],
    relay_available: false,
    relay_selectable: false,
  });
  const update = vi.spyOn(api.targets, "update").mockResolvedValue(target);
  const user = userEvent.setup();
  wrap(<SandboxTargetCard tenant="acme" target={target} />);

  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.editConfig") }));
  const endpointInput = await screen.findByLabelText(i18n.t("machines:sandbox.endpoint"));
  await user.clear(endpointInput);
  await fillInput(user, endpointInput, "http://10.0.0.5:3000");
  const sandboxUrlInput = screen.getByLabelText(i18n.t("machines:sandbox.sandboxUrl"));
  await fillInput(user, sandboxUrlInput, "http://10.0.0.5:3002");
  const concurrencyInput = screen.getByLabelText(i18n.t("machines:sandbox.concurrency"));
  await user.clear(concurrencyInput);
  await fillInput(user, concurrencyInput, "12");
  await user.click(screen.getByRole("button", { name: saveLabel() }));

  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { target: "tgt_e2b_edit" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: {
        sandbox: {
          driver: "e2b",
          hosting: "self-hosted",
          endpoint: "http://10.0.0.5:3000",
          sandbox_url: "http://10.0.0.5:3002",
          egress_policy: "sandbox",
          max_concurrency: 12,
          options: {},
        },
      },
    }),
  );
});

it("filters out unavailable drivers with empty hostings and prefills SaaS defaults when switching hosting", async () => {
  const target = makeSandboxTarget({
    id: "tgt_e2b_host_switch",
    name: "e2b-local",
    created_at: "2026-12-08T00:00:00Z",
    sandbox: {
      sandbox_url: "http://10.0.0.5:3002",
    },
  });
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [
      {
        driver: "e2b",
        hosting: ["self-hosted", "saas"],
        capabilities: target.sandbox!.capabilities,
        limits: target.sandbox!.limits,
        egress_modes: ["tunnel"],
      },
      {
        driver: "vercel",
        hosting: [],
        capabilities: target.sandbox!.capabilities,
        limits: target.sandbox!.limits,
        egress_modes: ["tunnel"],
      },
    ],
    relay_available: false,
    relay_selectable: false,
  });
  const user = userEvent.setup();
  wrap(<SandboxTargetCard tenant="acme" target={target} />);

  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.editConfig") }));
  await waitFor(() =>
    expect(
      screen.getByRole("button", { name: i18n.t("machines:sandbox.hostings.saas") }),
    ).toBeVisible(),
  );
  expect(
    screen.queryByRole("button", { name: i18n.t("machines:sandbox.drivers.vercel") }),
  ).toBeNull();

  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.hostings.saas") }));
  expect(screen.queryByLabelText(i18n.t("machines:sandbox.endpoint"))).toBeNull();
  await user.click(screen.getByRole("button", { name: i18n.t("machines:wizard.advanced") }));
  expect(screen.getByLabelText(i18n.t("machines:sandbox.endpoint"))).toHaveValue(
    "https://api.e2b.app",
  );
  expect(screen.queryByLabelText(i18n.t("machines:sandbox.region"))).toBeNull();
  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.saasAckEdit") }));
  expect(screen.getByLabelText(i18n.t("machines:sandbox.dataProcessor"))).toHaveValue("E2B");
  expect(screen.getByLabelText(i18n.t("machines:sandbox.region"))).toHaveValue("us-east");
  expect(screen.getByRole("button", { name: saveLabel() })).toBeDisabled();

  await user.click(
    screen.getByRole("button", { name: i18n.t("machines:sandbox.hostings.self-hosted") }),
  );
  expect(screen.getByLabelText(i18n.t("machines:sandbox.endpoint"))).toHaveValue(
    "http://10.0.0.5:3000",
  );
});

it("requires re-acknowledgement when editing SaaS region or data processor on an existing SaaS target", async () => {
  const target = makeSandboxTarget({
    id: "tgt_e2b_saas_edit",
    name: "e2b-cloud",
    created_at: "2026-12-08T00:00:00Z",
    sandbox: {
      hosting: "saas",
      endpoint: "https://api.e2b.app",
      region: "us-east",
      data_processor: "E2B",
      capabilities: {
        max_run_seconds: 86400,
      },
    },
  });
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [
      {
        driver: "e2b",
        hosting: ["self-hosted", "saas"],
        capabilities: target.sandbox!.capabilities,
        limits: target.sandbox!.limits,
        egress_modes: ["tunnel"],
      },
    ],
    relay_available: false,
    relay_selectable: false,
  });
  const update = vi.spyOn(api.targets, "update").mockResolvedValue(target);
  const user = userEvent.setup();
  wrap(<SandboxTargetCard tenant="acme" target={target} />);

  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.editConfig") }));
  expect(screen.queryByLabelText(i18n.t("machines:sandbox.endpoint"))).toBeNull();
  expect(screen.queryByLabelText(i18n.t("machines:sandbox.region"))).toBeNull();
  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.saasAckEdit") }));
  const regionInput = screen.getByLabelText(i18n.t("machines:sandbox.region"));
  await user.clear(regionInput);
  await fillInput(user, regionInput, "eu-central");
  expect(screen.getByRole("button", { name: saveLabel() })).toBeDisabled();
  await user.click(
    screen.getByRole("button", { name: i18n.t("machines:sandbox.hostings.self-hosted") }),
  );
  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.hostings.saas") }));
  expect(screen.getByRole("checkbox")).not.toBeChecked();
  expect(screen.getByRole("button", { name: saveLabel() })).toBeDisabled();
  await user.click(screen.getByRole("checkbox"));
  expect(screen.getByRole("button", { name: saveLabel() })).toBeEnabled();
  await user.click(screen.getByRole("button", { name: saveLabel() }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({
        body: {
          sandbox: expect.objectContaining({
            region: "eu-central",
            acknowledge_data_processing: true,
          }),
        },
      }),
    ),
  );
});

it("only alerts on unsupported drivers when the selected driver itself is unsupported", async () => {
  const target = makeSandboxTarget({
    id: "tgt_e2b_clean",
    name: "e2b",
    sandbox: {
      driver: "e2b",
      hosting: "self-hosted",
      endpoint: "http://10.0.0.5:3000",
    },
  });
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [
      {
        driver: "e2b",
        hosting: ["self-hosted"],
        capabilities: target.sandbox!.capabilities,
        limits: target.sandbox!.limits,
        egress_modes: ["tunnel"],
      },
    ],
    extension_items: [
      {
        driver: "broken-ext",
        display_name: "Broken Extension",
        hosting: ["self-hosted"],
        capabilities: target.sandbox!.capabilities,
        limits: target.sandbox!.limits,
        egress_modes: ["tunnel"],
      },
    ],
    relay_available: false,
    relay_selectable: false,
  } as never);
  const user = userEvent.setup();
  wrap(<SandboxTargetCard tenant="acme" target={target} />);

  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.editConfig") }));
  await waitFor(() => expect(api.targets.listSandboxDrivers).toHaveBeenCalled());
  expect(screen.queryByText(/Broken Extension/)).toBeNull();
  expect(screen.queryByText(i18n.t("machines:sandbox.unsupported"))).toBeNull();
});

it("unifies behavior, platform entry, migration, and egress into one save, hides revision by default, and offers reload inside stale-revision error alerts", async () => {
  const target = makeSandboxTarget({
    id: "tgt_unified",
    name: "e2b-unified",
    sandbox: {
      configuration_revision: 7,
      configuration_schema: {
        private_http_allowed: true,
        uses_traffic_url: true,
        saas_requires_https: false,
        allows_cluster_egress: false,
        supports_templates: false,
        supports_session_cap: true,
        supports_snapshot_settings: false,
        supports_resource_shape: false,
        requires_public_entry: false,
        option_specs: [],
      },
      relay_available: true,
      relay_selectable: true,
      platform_entry_editable: true,
      egress_mode: "tunnel",
      egress_modes: ["tunnel", "platform"],
      settings: { strict_account_checks: false, custom_images: true },
    },
  });
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [],
    relay_available: true,
    relay_selectable: true,
  });
  vi.spyOn(api.targets, "getEgressTranslation").mockResolvedValue({
    egress_mode: "tunnel",
    supported: true,
    platform_addresses: ["gw.example.com:8443"],
    allow_domains: ["github.com"],
    deny_cidrs: [],
    deny_domains: [],
    losses: [],
    max_rules: 0,
  });
  const update = vi
    .spyOn(api.targets, "update")
    .mockRejectedValueOnce(
      new OpenGentApiError(409, "CONFLICT", "stale", {
        reason: "configuration_revision_mismatch",
      }),
    )
    .mockResolvedValueOnce(target);

  const user = userEvent.setup();
  wrap(<SandboxTargetCard tenant="acme" target={target} />);

  expect(screen.getByText(i18n.t("machines:sandbox.behaviorAndEntryTitle"))).toBeVisible();
  expect(screen.queryByText(i18n.t("machines:sandbox.revision", { revision: 7 }))).toBeNull();
  expect(screen.queryByRole("button", { name: i18n.t("machines:sandbox.reload") })).toBeNull();

  await user.click(
    screen.getByRole("switch", { name: i18n.t("machines:targetSettings.customImages") }),
  );
  await user.click(screen.getByRole("button", { name: relayLabel() }));
  await user.click(
    screen.getByRole("button", { name: i18n.t("machines:sandbox.egressMode.modes.platform") }),
  );
  await user.click(
    await screen.findByRole("checkbox", {
      name: i18n.t("machines:sandbox.egressMode.acknowledge"),
    }),
  );

  const saveButtons = screen.getAllByRole("button", { name: saveLabel() });
  expect(saveButtons).toHaveLength(1);
  await user.click(saveButtons[0]!);

  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { target: "tgt_unified" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: {
        expected_driver: "e2b",
        if_configuration_revision: 7,
        sandbox_settings: { custom_images: false },
        platform_entry: "relay",
        egress_mode: "platform",
        acknowledge_egress_losses: true,
      },
    }),
  );

  expect(await screen.findByText(i18n.t("machines:sandbox.stale"))).toBeVisible();
  const reloadBtn = screen.getByRole("button", { name: i18n.t("machines:sandbox.reload") });
  expect(reloadBtn).toBeVisible();
  await user.click(reloadBtn);
  await waitFor(() => expect(screen.queryByText(i18n.t("machines:sandbox.stale"))).toBeNull());
});

it("paginates and searches large template lists while preserving multiline failure messages", async () => {
  const templates = Array.from({ length: 60 }, (_, i) => {
    const failed = i % 3 === 0 || i === 59;
    return {
      name: `tpl-${String(i).padStart(3, "0")}`,
      image: `registry.example.com/team/very-long-runtime-repository-path/runtime:${i}`,
      status: (failed ? "failed" : "ready") as "failed" | "ready",
      cpu_count: 2,
      memory_mb: 4096,
      error: failed
        ? `build failed for tpl-${String(i).padStart(3, "0")}\nstep 2: layer pull error\ncode=502`
        : "",
      updated_at: "2026-12-01T00:00:00Z",
    };
  });
  const target = makeSandboxTarget({
    id: "tgt_many_tpl",
    name: "e2b-many",
    sandbox: { templates },
  });
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [],
    relay_available: false,
    relay_selectable: false,
  });

  const user = userEvent.setup();
  const view = wrap(<SandboxTargetCard tenant="acme" target={target} />);
  const list = view.container.querySelector("ul")!;
  expect(list.querySelectorAll('li[aria-hidden="true"]')).toHaveLength(0);
  expect(list.querySelectorAll("li")).toHaveLength(20);
  expect(
    screen.getByText("registry.example.com/team/very-long-runtime-repository-path/runtime:0"),
  ).toBeVisible();
  expect(
    screen.queryByText("registry.example.com/team/very-long-runtime-repository-path/runtime:59"),
  ).toBeNull();

  const firstAlert = screen.getAllByRole("alert")[0]!;
  expect(firstAlert.textContent).toBe(
    "build failed for tpl-000\nstep 2: layer pull error\ncode=502",
  );
  expect(firstAlert.className).toContain("whitespace-pre-wrap");

  const nextButton = screen.getByRole("button", { name: i18n.t("common:table.next") });
  await user.click(nextButton);
  await user.click(nextButton);
  expect(
    await screen.findByText(
      "registry.example.com/team/very-long-runtime-repository-path/runtime:59",
    ),
  ).toBeVisible();
  expect(
    screen.getByText(/build failed for tpl-059[\s\S]*step 2: layer pull error[\s\S]*code=502/),
  ).toBeVisible();
  expect(nextButton).toBeDisabled();

  const prevButton = screen.getByRole("button", { name: i18n.t("common:table.prev") });
  await user.click(prevButton);
  expect(
    await screen.findByText(
      "registry.example.com/team/very-long-runtime-repository-path/runtime:20",
    ),
  ).toBeVisible();

  const searchInput = screen.getByPlaceholderText(i18n.t("common:search.placeholderGeneric"));
  await fillInput(user, searchInput, "tpl-059");
  await waitFor(() => expect(view.container.querySelectorAll("ul > li")).toHaveLength(1));
  expect(
    screen.getByText("registry.example.com/team/very-long-runtime-repository-path/runtime:59"),
  ).toBeVisible();
});
