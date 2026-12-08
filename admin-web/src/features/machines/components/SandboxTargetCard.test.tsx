import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { SandboxCheckResult } from "~/features/machines/components/SandboxCredentialForm";
import {
  PlatformEntryEditor,
  SandboxTargetCard,
} from "~/features/machines/components/SandboxTargetCard";
import { i18n } from "~/i18n";

type Target = components["schemas"]["Target"];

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

it("shows the private platform address warning without failing the check", () => {
  wrap(
    <SandboxCheckResult
      check={{
        ok: true,
        reachable: true,
        authorized: true,
        checked_at: "2026-10-23T08:00:00Z",
        warnings: ["platform_entry_private"],
      }}
    />,
  );
  expect(screen.getByText(i18n.t("machines:sandbox.checkOk"))).toBeVisible();
  expect(
    screen.getByText(i18n.t("machines:sandbox.checkWarnings.platform_entry_private.title")),
  ).toBeVisible();
});

it("labels a stop-hibernating target with its cold start, limits and driver options", () => {
  const target = {
    id: "tgt_vercel",
    name: "vercel",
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
    sandbox: {
      driver: "vercel",
      hosting: "saas",
      endpoint: "https://api.vercel.com",
      region: "iad1",
      data_processor: "Vercel Inc.",
      max_concurrency: 5,
      running_instances: 1,
      key_last4: "abcd",
      egress_policy: "sandbox",
      platform_entry: "relay",
      relay_available: true,
      instances_on_other_entry: 0,
      platform_entry_migration: "keep_until_rebuild",
      settings: { strict_account_checks: false, custom_images: true },
      driver_offered: true,
      platform_entry_editable: true,
      relay_selectable: true,
      options: { team_id: "team_abc", project_id: "prj_def" },
      egress_mode: "tunnel",
      egress_modes: ["tunnel"],
      egress_pending: 0,
      capabilities: {
        persistence: "snapshot",
        hibernate: "stop",
        egress: "tunnel",
        hosting: "saas",
        user_isolation: true,
        custom_image: true,
        max_run_seconds: 86400,
      },
      limits: {
        max_cpu_millis: 8000,
        max_memory_bytes: 16 * 2 ** 30,
        max_disk_bytes: 64 * 2 ** 30,
      },
    },
  } as Target;
  wrap(<SandboxTargetCard tenant="acme" target={target} />);
  expect(screen.getByText(i18n.t("machines:sandbox.hibernates.stop"))).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.hibernateStopHelp"))).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.persistences.snapshot"))).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.maxRunValue", { hours: 24 }))).toBeVisible();
  expect(screen.getByText("8 vCPU · 16 GiB · 64 GiB")).toBeVisible();
  expect(screen.getByText("team_abc")).toBeVisible();
  expect(screen.getByText("prj_def")).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.customImage"))).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.customImages.supported"))).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.customImageHelp.vercel"))).toBeVisible();
});

it("shows no limits and the pause label for existing drivers", () => {
  const target = {
    id: "tgt_osb",
    name: "osb",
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
    sandbox: {
      driver: "opensandbox",
      hosting: "self-hosted",
      endpoint: "http://10.0.0.5:8090",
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
      capabilities: {
        persistence: "disk",
        hibernate: "pause",
        egress: "tunnel",
        hosting: "self-hosted",
        user_isolation: true,
        custom_image: false,
        max_run_seconds: 0,
      },
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
    },
  } as Target;
  wrap(<SandboxTargetCard tenant="acme" target={target} />);
  expect(screen.getByText(i18n.t("machines:sandbox.hibernates.pause"))).toBeVisible();
  expect(screen.queryByText(i18n.t("machines:sandbox.hibernateStopHelp"))).toBeNull();
  expect(screen.getByText(i18n.t("machines:sandbox.noLimits"))).toBeVisible();
  expect(screen.queryByText(i18n.t("machines:sandbox.maxRun"))).toBeNull();
  expect(screen.getByText(i18n.t("machines:sandbox.customImages.unsupported"))).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.customImageHelp.unsupported"))).toBeVisible();
});

it("shows that a self-hosted E2B target has no session limit (item 136)", () => {
  const target = {
    id: "tgt_embed",
    name: "embed",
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
      capabilities: {
        persistence: "pause",
        hibernate: "pause",
        egress: "tunnel",
        hosting: "self-hosted",
        user_isolation: true,
        custom_image: true,
        max_run_seconds: 0,
      },
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
    },
  } as Target;
  const { unmount } = wrap(<SandboxTargetCard tenant="acme" target={target} />);
  expect(screen.getByText(i18n.t("machines:sandbox.maxRun"))).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.maxRunNone"))).toBeVisible();
  unmount();
  const capped = {
    ...target,
    sandbox: {
      ...target.sandbox!,
      options: { session_cap: "6h" },
      capabilities: { ...target.sandbox!.capabilities, max_run_seconds: 6 * 3600 },
    },
  } as Target;
  wrap(<SandboxTargetCard tenant="acme" target={capped} />);
  expect(screen.getByText(i18n.t("machines:sandbox.maxRunValue", { hours: 6 }))).toBeVisible();
});

it("explains Daytona check failures and warnings by their codes (M7-3)", () => {
  const { unmount } = wrap(
    <SandboxCheckResult
      check={{
        ok: false,
        reachable: true,
        authorized: true,
        checked_at: "2026-10-24T08:00:00Z",
        error:
          "daytona_network_tier: the Daytona organization's network restrictions (Tier 1 / 2) override sandbox settings",
      }}
    />,
  );
  expect(
    screen.getByText(i18n.t("machines:sandbox.checkReasons.daytona_network_tier")),
  ).toBeVisible();
  expect(screen.getByText(/override sandbox settings/)).toBeVisible();
  unmount();
  wrap(
    <SandboxCheckResult
      check={{
        ok: true,
        reachable: true,
        authorized: true,
        checked_at: "2026-10-24T08:00:00Z",
        warnings: ["daytona_network_tier_unknown", "daytona_registry_permission"],
      }}
    />,
  );
  expect(
    screen.getByText(i18n.t("machines:sandbox.checkWarnings.daytona_network_tier_unknown.title")),
  ).toBeVisible();
  expect(
    screen.getByText(i18n.t("machines:sandbox.checkWarnings.daytona_registry_permission.title")),
  ).toBeVisible();
});

it("allows editing sandbox platform endpoint, sandbox URL, session cap and concurrency", async () => {
  const target = {
    id: "tgt_e2b_edit",
    name: "e2b",
    type: "sandbox",
    access_mode: "agent",
    visibility: "tenant",
    project_ids: [],
    min_sandbox_level: "standard",
    labels: {},
    status: "not_ready",
    nodes_total: 0,
    nodes_ready: 0,
    pool: false,
    created_at: "2026-12-04T00:00:00Z",
    sandbox: {
      driver: "e2b",
      hosting: "self-hosted",
      endpoint: "https://app.daytona.io/api",
      region: "",
      data_processor: "",
      max_concurrency: 5,
      running_instances: 0,
      key_last4: "347b",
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
      capabilities: {
        persistence: "pause",
        hibernate: "pause",
        egress: "tunnel",
        hosting: "self-hosted",
        user_isolation: true,
        custom_image: true,
        max_run_seconds: 0,
      },
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
    },
  } as Target;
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
  const endpointInput = screen.getByLabelText(i18n.t("machines:sandbox.endpoint"));
  await user.clear(endpointInput);
  await user.type(endpointInput, "http://10.0.0.5:3000");
  const sandboxUrlInput = screen.getByLabelText(i18n.t("machines:sandbox.sandboxUrl"));
  await user.type(sandboxUrlInput, "http://10.0.0.5:3002");
  const concurrencyInput = screen.getByLabelText(i18n.t("machines:sandbox.concurrency"));
  await user.clear(concurrencyInput);
  await user.type(concurrencyInput, "12");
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

it("displays dedicated CubeSandbox and SPACE custom image explanations and hides empty settings for SPACE", () => {
  const baseTarget = {
    id: "tgt_space",
    name: "space-local",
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
    created_at: "2026-12-07T00:00:00Z",
    sandbox: {
      driver: "space",
      hosting: "self-hosted",
      endpoint: "http://10.0.0.5:8080",
      sandbox_url: "http://10.0.0.5:8090",
      region: "",
      data_processor: "",
      max_concurrency: 4,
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
      capabilities: {
        persistence: "pause",
        hibernate: "pause",
        egress: "tunnel",
        hosting: "self-hosted",
        user_isolation: true,
        custom_image: false,
        max_run_seconds: 0,
      },
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
    },
  } as Target;
  const { unmount } = wrap(<SandboxTargetCard tenant="acme" target={baseTarget} />);
  expect(screen.getByText(i18n.t("machines:sandbox.drivers.space"))).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.customImageHelp.space"))).toBeVisible();
  expect(screen.queryByText(i18n.t("machines:targetSettings.title"))).toBeNull();
  unmount();

  const cubeTarget = {
    ...baseTarget,
    id: "tgt_cube",
    name: "cube-local",
    sandbox: {
      ...baseTarget.sandbox!,
      driver: "cubesandbox" as const,
      endpoint: "http://10.0.0.5:80",
      sandbox_url: "http://10.0.0.5:80",
      capabilities: { ...baseTarget.sandbox!.capabilities, custom_image: true },
    },
  } as Target;
  wrap(<SandboxTargetCard tenant="acme" target={cubeTarget} />);
  expect(screen.getByText(i18n.t("machines:sandbox.drivers.cubesandbox"))).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.customImageHelp.cubesandbox"))).toBeVisible();
});

it("filters out unavailable drivers with empty hostings and prefills SaaS defaults when switching hosting", async () => {
  const target = {
    id: "tgt_e2b_host_switch",
    name: "e2b-local",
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
    created_at: "2026-12-08T00:00:00Z",
    sandbox: {
      driver: "e2b",
      hosting: "self-hosted",
      endpoint: "http://10.0.0.5:3000",
      sandbox_url: "http://10.0.0.5:3002",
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
      capabilities: {
        persistence: "pause",
        hibernate: "pause",
        egress: "tunnel",
        hosting: "self-hosted",
        user_isolation: true,
        custom_image: true,
        max_run_seconds: 0,
      },
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
    },
  } as Target;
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
  // Vercel has hosting: [] and must not be selectable in the editor.
  expect(
    screen.queryByRole("button", { name: i18n.t("machines:sandbox.drivers.vercel") }),
  ).toBeNull();

  // Switching E2B hosting to SaaS populates official defaults and requires acknowledgement.
  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.hostings.saas") }));
  expect(screen.getByLabelText(i18n.t("machines:sandbox.endpoint"))).toHaveValue(
    "https://api.e2b.app",
  );
  expect(screen.getByLabelText(i18n.t("machines:sandbox.dataProcessor"))).toHaveValue("E2B");
  expect(screen.getByLabelText(i18n.t("machines:sandbox.region"))).toHaveValue("us-east");
  expect(screen.getByRole("button", { name: saveLabel() })).toBeDisabled();

  // Switching back to self-hosted restores the original self-hosted endpoint.
  await user.click(
    screen.getByRole("button", { name: i18n.t("machines:sandbox.hostings.self-hosted") }),
  );
  expect(screen.getByLabelText(i18n.t("machines:sandbox.endpoint"))).toHaveValue(
    "http://10.0.0.5:3000",
  );
});

it("requires re-acknowledgement when editing SaaS region or data processor on an existing SaaS target", async () => {
  const target = {
    id: "tgt_e2b_saas_edit",
    name: "e2b-cloud",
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
    created_at: "2026-12-08T00:00:00Z",
    sandbox: {
      driver: "e2b",
      hosting: "saas",
      endpoint: "https://api.e2b.app",
      region: "us-east",
      data_processor: "E2B",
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
      capabilities: {
        persistence: "pause",
        hibernate: "pause",
        egress: "tunnel",
        hosting: "saas",
        user_isolation: true,
        custom_image: true,
        max_run_seconds: 86400,
      },
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
    },
  } as Target;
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
  const regionInput = screen.getByLabelText(i18n.t("machines:sandbox.region"));
  await user.clear(regionInput);
  await user.type(regionInput, "eu-central");
  // Editing region on a SaaS target must require re-acknowledgement, even after toggling hosting away and back.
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
