import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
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
  expect(
    screen.queryByRole("button", { name: i18n.t("machines:sandbox.drivers.vercel") }),
  ).toBeNull();

  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.hostings.saas") }));
  expect(screen.getByLabelText(i18n.t("machines:sandbox.endpoint"))).toHaveValue(
    "https://api.e2b.app",
  );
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
