import "~/i18n";

import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { TooltipProvider } from "~/components/ui/tooltip";
import type { TenantAccess } from "~/features/access/permissions";
import { NodesPage } from "~/features/machines/components/NodesPage";
import { SandboxTargetCard } from "~/features/machines/components/SandboxTargetCard";
import {
  emptySandboxInput,
  SandboxTargetFields,
} from "~/features/machines/components/SandboxTargetFields";
import { TargetDetailPage } from "~/features/machines/components/TargetDetailPage";
import { TargetsPage } from "~/features/machines/components/TargetsPage";
import { i18n } from "~/i18n";

const mocks = vi.hoisted(() => ({ navigate: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({
    children,
    to,
    search,
  }: {
    children?: ReactNode;
    to?: string;
    search?: Record<string, string>;
  }) => {
    const qs = search ? `?${new URLSearchParams(search).toString()}` : "";
    return <a href={`${to ?? "/"}${qs}`}>{children}</a>;
  },
  useNavigate: () => mocks.navigate,
  useMatch: () => undefined,
}));

vi.mock("~/features/machines/components/ConnectTargetWizard", () => ({
  ConnectTargetWizard: () => null,
}));

vi.mock("~/features/shell/context", () => ({
  useCurrentAccess: (): TenantAccess => ({
    tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
    isSuperAdmin: false,
    tenantRole: "tenant_admin",
    viaPlatform: false,
    managedProjectIds: [],
  }),
  useCurrentTenant: () => ({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    default_timezone: "UTC",
  }),
}));

type Target = components["schemas"]["Target"];
type SandboxDriver = components["schemas"]["SandboxDriver"];

const DYNAMIC_DRIVER = {
  driver: "acmecloud" as SandboxDriver["driver"],
  display_name: "Acme Cloud Sandbox",
  hosting: ["saas"] as ("self-hosted" | "saas")[],
  egress_modes: ["tunnel", "platform"] as ("tunnel" | "platform")[],
  capabilities: {
    persistence: "snapshot",
    hibernate: "stop",
    egress: "tunnel",
    hosting: "saas",
    user_isolation: true,
    custom_image: true,
    max_run_seconds: 86400,
    ephemeral: true,
    fork: true,
    warm_pool: true,
    egress_profiles: true,
    exec: true,
    port_preview: true,
  },
  limits: {
    max_cpu_millis: 4000,
    max_memory_bytes: 8 * 1024 ** 3,
    max_disk_bytes: 10 * 1024 ** 3,
  },
} satisfies SandboxDriver;

const DYNAMIC_SANDBOX_TARGET: Target = {
  id: "tgt_acme_sb",
  name: "acme-cloud-1",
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
  created_at: "2026-12-20T08:00:00Z",
  sandbox: {
    driver: DYNAMIC_DRIVER.driver,
    hosting: "saas",
    endpoint: "https://sandbox.acme.cloud",
    region: "us-east",
    data_processor: "Acme Cloud Inc.",
    max_concurrency: 10,
    running_instances: 2,
    key_last4: "9876",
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
    egress_modes: ["tunnel", "platform"],
    egress_pending: 0,
    capabilities: DYNAMIC_DRIVER.capabilities,
    limits: DYNAMIC_DRIVER.limits,
  },
};

function setup(node: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <TooltipProvider>{node}</TooltipProvider>
    </QueryClientProvider>,
  );
}

afterEach(() => vi.restoreAllMocks());

describe("zero-hardcode dynamic sandbox driver views", () => {
  it("renders dynamic driver display_name in TargetsPage without hardcoded driver lists", async () => {
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [DYNAMIC_SANDBOX_TARGET] });
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [DYNAMIC_DRIVER],
      relay_available: false,
      relay_selectable: false,
    });
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
      items: [{ id: "cls_1", allowed_target_types: ["sandbox"] }],
    } as never);

    setup(<TargetsPage tenant="acme" />);
    const row = await screen.findByRole("row", { name: /acme-cloud-1/ });
    expect(await within(row).findByText("Acme Cloud Sandbox")).toBeVisible();
  });

  it("renders dynamic driver display_name, extended capabilities, and View instances link on TargetDetailPage", async () => {
    vi.spyOn(api.targets, "get").mockResolvedValue(DYNAMIC_SANDBOX_TARGET);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [DYNAMIC_DRIVER],
      relay_available: false,
      relay_selectable: false,
    });

    setup(
      <TargetDetailPage tenant="acme" targetId="tgt_acme_sb" tab="nodes" onTabChange={vi.fn()} />,
    );
    expect(await screen.findByRole("heading", { name: "acme-cloud-1" })).toBeVisible();
    expect((await screen.findAllByText("Acme Cloud Sandbox")).length).toBeGreaterThanOrEqual(1);
    const viewInstancesLink = screen.getByRole("link", {
      name: i18n.t("machines:actions.viewInstances"),
    });
    expect(viewInstancesLink).toHaveAttribute(
      "href",
      "/t/$tenantSlug/instances?target=tgt_acme_sb",
    );
    expect(screen.getByText(i18n.t("machines:sandbox.capabilities.ephemeral"))).toBeVisible();
    expect(screen.getByText(i18n.t("machines:sandbox.capabilities.fork"))).toBeVisible();
    expect(screen.getByText(i18n.t("machines:sandbox.capabilities.warm_pool"))).toBeVisible();
    expect(screen.getByText(i18n.t("machines:sandbox.capabilities.port_preview"))).toBeVisible();
  });

  it("shows managed sandbox targets dynamically on NodesPage", async () => {
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [DYNAMIC_SANDBOX_TARGET] });
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [DYNAMIC_DRIVER],
      relay_available: false,
      relay_selectable: false,
    });

    setup(<NodesPage tenant="acme" />);
    expect(await screen.findByText(i18n.t("machines:managedSandboxes.title"))).toBeVisible();
    expect(await screen.findByText("Acme Cloud Sandbox")).toBeVisible();
    expect(
      screen.getByRole("link", { name: i18n.t("machines:actions.viewInstances") }),
    ).toHaveAttribute("href", "/t/$tenantSlug/instances?target=tgt_acme_sb");
  });

  it("renders dynamic driver choices and capability badges in SandboxTargetFields and SandboxTargetCard", async () => {
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [DYNAMIC_DRIVER],
      relay_available: false,
      relay_selectable: false,
    });

    const { unmount } = setup(
      <SandboxTargetFields
        drivers={[DYNAMIC_DRIVER]}
        value={{ ...emptySandboxInput, driver: DYNAMIC_DRIVER.driver, hosting: "saas" }}
        apiKey=""
        onChange={vi.fn()}
        onApiKeyChange={vi.fn()}
      />,
    );
    expect(screen.getByRole("button", { name: "Acme Cloud Sandbox" })).toBeVisible();
    expect(screen.getByText(i18n.t("machines:sandbox.capabilities.ephemeral"))).toBeVisible();
    expect(screen.getByText(i18n.t("machines:sandbox.capabilities.exec"))).toBeVisible();
    unmount();

    setup(<SandboxTargetCard tenant="acme" target={DYNAMIC_SANDBOX_TARGET} />);
    expect(await screen.findByText("Acme Cloud Sandbox")).toBeVisible();
    expect(screen.getByText(i18n.t("machines:sandbox.customImageHelp.supported"))).toBeVisible();
    expect(screen.getByText(i18n.t("machines:sandbox.unsupported"))).toBeVisible();
    expect(
      screen.queryByRole("button", { name: i18n.t("machines:sandbox.editConfig") }),
    ).toBeNull();
  });
});
