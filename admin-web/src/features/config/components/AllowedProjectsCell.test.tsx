import "~/i18n";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { type ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { AllowedProjectsCell } from "~/features/config/components/AllowedProjectsCell";
import { InstanceClassesPage } from "~/features/config/components/InstanceClassesPage";
import { SecretsTable } from "~/features/config/components/SecretsTable";
import type { GatewayProvider } from "~/features/model-gateway/api";
import { ProvidersPage } from "~/features/model-gateway/components/ProvidersPage";
import { i18n } from "~/i18n";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to }: { children?: ReactNode; to?: string }) => (
    <a href={to ?? "/"}>{children}</a>
  ),
  useNavigate: () => vi.fn(),
}));

vi.mock("~/features/shell/context", () => ({
  useCurrentTenant: () => ({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    security_policy: { min_sandbox_level: "standard" },
  }),
  useCurrentAccess: () => ({
    tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
    isSuperAdmin: false,
    tenantRole: "tenant_admin",
    viaPlatform: false,
    managedProjectIds: [],
  }),
}));

vi.mock("~/features/access/useCan", () => ({
  useCan: () => true,
}));

function makeProjects(count: number) {
  return Array.from({ length: count }, (_, i) => ({
    id: `prj_${i}`,
    name: `Project ${i}`,
    slug: `project-${i}`,
    description: "",
    status: "active" as const,
    member_count: 1,
    instance_count: 0,
    created_at: "2026-10-23T08:00:00Z",
  }));
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("AllowedProjectsCell", () => {
  it("shows allProjects label when projectIds is empty", () => {
    render(<AllowedProjectsCell projectIds={[]} projectsById={new Map()} />);
    expect(screen.getByText(i18n.t("config:allProjects"))).toBeVisible();
  });

  it.each([
    { count: 1, expectOverflow: false, overflowText: "" },
    { count: 3, expectOverflow: false, overflowText: "" },
    { count: 4, expectOverflow: true, overflowText: "+1" },
    { count: 23, expectOverflow: true, overflowText: "+20" },
    { count: 24, expectOverflow: true, overflowText: "+21" },
    { count: 1000, expectOverflow: true, overflowText: "+997" },
  ])(
    "caps inline badges at 3 and formats overflow tooltip cleanly for N=$count",
    ({ count, expectOverflow, overflowText }) => {
      const projects = makeProjects(count);
      const ids = projects.map((p) => p.id);
      const byId = new Map(projects.map((p) => [p.id, p.name]));

      const { container } = render(<AllowedProjectsCell projectIds={ids} projectsById={byId} />);
      const badges = container.querySelectorAll('[data-slot="badge"]');
      if (expectOverflow) {
        expect(badges).toHaveLength(4);
        const overflow = screen.getByText(overflowText);
        const title = overflow.getAttribute("title") ?? "";
        expect(title).toContain("Project 3");
        if (count <= 23) {
          expect(title).toContain(`Project ${count - 1}`);
          expect(title).not.toContain("(+");
        } else {
          expect(title).toContain("Project 22");
          expect(title).not.toContain("Project 23");
          expect(title).toContain(`(+${count - 23})`);
        }
      } else {
        expect(badges).toHaveLength(count);
        expect(screen.queryByText(/^\+\d+$/)).toBeNull();
      }
    },
  );

  it("supports legacy projects array prop and falls back to raw ID when missing", () => {
    const projects = [
      { id: "prj_0", name: "Core" },
      { id: "prj_1", name: "Billing" },
      { id: "prj_2", name: "Search" },
      { id: "prj_3", name: "Infra" },
    ];
    render(
      <AllowedProjectsCell
        projectIds={["prj_0", "prj_missing", "prj_2", "prj_3", "prj_unknown_2"]}
        projects={projects}
      />,
    );
    expect(screen.getByText("Core")).toBeVisible();
    expect(screen.getByText("prj_missing")).toBeVisible();
    expect(screen.getByText("Search")).toBeVisible();
    const overflow = screen.getByText("+2");
    expect(overflow).toHaveAttribute("title", "Infra, prj_unknown_2");
  });
});

describe("Table callers pass projectsById to AllowedProjectsCell with capped badges", () => {
  it("caps project badges in SecretsTable", async () => {
    const projects = makeProjects(50);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: projects } as never);
    vi.spyOn(api.secrets, "list").mockResolvedValue({
      items: [
        {
          id: "sec_1",
          scope: "tenant",
          name: "API_TOKEN",
          type: "env",
          env_name: "API_TOKEN",
          file_name: "",
          description: "",
          allowed_project_ids: projects.map((p) => p.id),
          last4: "9876",
          created_by: "usr_1",
          created_at: "2026-10-23T08:00:00Z",
          updated_at: "2026-10-23T08:00:00Z",
        },
      ],
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <SecretsTable tenant="acme" scope="tenant" />
      </QueryClientProvider>,
    );

    const row = await screen.findByRole("row", { name: /API_TOKEN/ });
    expect(await within(row).findByText("Project 0")).toBeVisible();
    expect(within(row).getByText("Project 2")).toBeVisible();
    expect(within(row).queryByText("Project 3")).toBeNull();
    expect(within(row).getByText("+47")).toHaveAttribute("title", expect.stringContaining("(+27)"));
  });

  it("caps project badges in InstanceClassesPage", async () => {
    const projects = makeProjects(12);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: projects } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
      items: [
        {
          id: "cls_1",
          key: "large",
          name: "Large",
          cpu_millis: 4000,
          memory_bytes: 8 * 1024 ** 3,
          disk_bytes: 40 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker"],
          allowed_project_ids: projects.map((p) => p.id),
          default: false,
        },
      ],
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <InstanceClassesPage tenant="acme" />
      </QueryClientProvider>,
    );

    const row = await screen.findByRole("row", { name: /Large/ });
    expect(await within(row).findByText("Project 0")).toBeVisible();
    expect(within(row).queryByText("Project 3")).toBeNull();
    expect(within(row).getByText("+9")).toHaveAttribute(
      "title",
      expect.stringContaining("Project 11"),
    );
  });

  it("caps project badges in model-gateway ProvidersPage", async () => {
    const projects = makeProjects(30);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: projects } as never);
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      security_policy: { instance_model_gateway: true },
    } as never);
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({
      items: [
        {
          id: "mgw_1",
          plugin_key: "opengent",
          conversion: "opengent",
          provider_kind: "native",
          plugin_version: "",
          name: "Anthropic Main",
          upstream_provider: "anthropic",
          upstream_base_url: "https://api.anthropic.com",
          backend_version: "",
          inference_base_url: "",
          inference_key_last4: "",
          management_base_url: "",
          management_key_last4: "",
          external_scope_ref: "",
          management_scope: "none",
          management_identity: "",
          management_result: "",
          status: "active",
          allowed_project_ids: projects.map((p) => p.id),
          model_sync: "off",
          fetch_models: true,
          auto_disable_missing: false,
          disable_on_empty_list: false,
          notify_email: false,
          created_at: "2026-10-23T08:00:00Z",
          updated_at: "2026-10-23T08:00:00Z",
        } satisfies GatewayProvider,
      ],
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <ProvidersPage tenant="acme" />
      </QueryClientProvider>,
    );

    const row = await screen.findByRole("row", { name: /Anthropic Main/ });
    expect(await within(row).findByText("Project 0")).toBeVisible();
    expect(within(row).queryByText("Project 3")).toBeNull();
    expect(within(row).getByText("+27")).toHaveAttribute("title", expect.stringContaining("(+7)"));
  });
});
