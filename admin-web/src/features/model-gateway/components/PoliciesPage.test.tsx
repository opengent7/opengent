import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import type { GatewayPolicy } from "~/features/model-gateway/api";
import { PoliciesPage } from "~/features/model-gateway/components/PoliciesPage";
import { Route as PoliciesRoute } from "~/routes/_app/t/$tenantSlug/config/model-gateway-policies";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));

vi.mock("@tanstack/react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-router")>()),
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
  useBlocker: () => ({ status: "idle", reset: vi.fn(), proceed: vi.fn() }),
}));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

afterEach(() => vi.restoreAllMocks());

const tenant = { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" as const };
const ADMIN: TenantAccess = {
  tenant,
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};
const AUDITOR: TenantAccess = {
  tenant,
  isSuperAdmin: false,
  tenantRole: "auditor",
  viaPlatform: false,
  managedProjectIds: [],
};

const POLICY: GatewayPolicy = {
  id: "mgpol_01j9example0000000000000001",
  tenant_id: "tnt_acme",
  name: "Cap overnight tokens",
  description: "Limit output tokens overnight",
  enabled: true,
  priority: 50,
  mode: "enforce",
  conditions: {
    model_slugs: ["claude-*"],
    time_window_utc: { start_hour: 22, end_hour: 6 },
  },
  actions: { cap_max_tokens: 4096 },
  created_at: "2026-12-07T00:00:00Z",
  updated_at: "2026-12-07T00:00:00Z",
};

function renderPage(access: TenantAccess) {
  mocks.access.mockReturnValue(access);
  vi.spyOn(api.modelGatewayPolicies, "list").mockResolvedValue({ items: [POLICY] });
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [] });
  vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <PoliciesPage tenant="acme" />
    </QueryClientProvider>,
  );
}

describe("PoliciesPage", () => {
  it("renders policy table and lets tenant admins run unified routing+policy simulator", async () => {
    const simSpy = vi
      .spyOn(api.modelGatewayPolicies, "simulateModelGatewayRouting")
      .mockResolvedValue({
        route_group_id: "mrg_1",
        route_group_name: "Claude Sonnet",
        strategy: "order",
        content_routing_enabled: false,
        policy_stage: {
          content_inspection_enabled: false,
          skipped_content_policies: 0,
          denied: false,
          cap_max_tokens: 4096,
          require_pii_redaction: false,
          matched: [
            {
              policy_id: POLICY.id,
              name: POLICY.name,
              priority: POLICY.priority,
              mode: POLICY.mode,
              actions: POLICY.actions,
            },
          ],
        },
        content_route_stage: {
          evaluated: false,
          matched: false,
          decision_model_configured: false,
        },
        candidate_order: [
          {
            member_index: 0,
            provider_id: "mgw_a",
            provider_name: "Anthropic",
            backend_model: "claude-sonnet-4-5",
            protocol: "anthropic",
            priority: 1,
            weight: 1,
          },
        ],
        effective_outcome: {
          allowed: true,
          selected_provider_id: "mgw_a",
          selected_provider_name: "Anthropic",
          selected_backend_model: "claude-sonnet-4-5",
          selected_protocol: "anthropic",
          cap_max_tokens: 4096,
          pii_masking_effective: false,
        },
        overrides: [],
      });

    renderPage(ADMIN);
    expect(await screen.findByText("Cap overnight tokens")).toBeVisible();
    expect(screen.getByRole("button", { name: "新建策略" })).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "模拟运行" }));
    expect(await screen.findByText("策略模拟器")).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "运行模拟" }));

    await waitFor(() => expect(simSpy).toHaveBeenCalledTimes(1));
    expect(await screen.findByTestId("simulator-result")).toBeVisible();
    expect(screen.getByText("允许放行")).toBeVisible();
  });

  it("renders read-only view and lets auditors dry-run with manual project_id and route_group_id", async () => {
    const simSpy = vi
      .spyOn(api.modelGatewayPolicies, "simulateModelGatewayRouting")
      .mockResolvedValue({
        content_routing_enabled: false,
        policy_stage: {
          content_inspection_enabled: false,
          skipped_content_policies: 0,
          denied: false,
          require_pii_redaction: false,
          matched: [],
        },
        content_route_stage: {
          evaluated: false,
          matched: false,
          decision_model_configured: false,
        },
        candidate_order: [],
        effective_outcome: {
          allowed: true,
          pii_masking_effective: false,
        },
        overrides: [],
      });

    renderPage(AUDITOR);
    expect(await screen.findByText("Cap overnight tokens")).toBeVisible();
    expect(screen.queryByRole("button", { name: "新建策略" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "模拟运行" })).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "模拟运行" }));
    const projectInput = await screen.findByLabelText("项目（可选）");
    const routeGroupInput = screen.getByLabelText("路由组（可选）");
    fireEvent.change(projectInput, { target: { value: "prj_01j9example0000000000000001" } });
    fireEvent.change(routeGroupInput, { target: { value: "mrg_01j9example0000000000000002" } });
    fireEvent.click(screen.getByRole("button", { name: "运行模拟" }));

    await waitFor(() =>
      expect(simSpy).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        body: expect.objectContaining({
          project_id: "prj_01j9example0000000000000001",
          route_group_id: "mrg_01j9example0000000000000002",
        }),
      }),
    );

    expect(await screen.findByTestId("simulator-result")).toBeVisible();
    fireEvent.change(screen.getByLabelText("模拟 UTC 时间（ISO-8601，留空取当前时间）"), {
      target: { value: "2026-12-07 23:00:00" },
    });
    fireEvent.click(screen.getByRole("button", { name: "运行模拟" }));
    expect(await screen.findByText(/RFC 3339/)).toBeVisible();
    expect(screen.queryByTestId("simulator-result")).not.toBeInTheDocument();
    expect(simSpy).toHaveBeenCalledTimes(1);
  });

  it("exposes stale deleted IDs in edit dialog so admins can remove them and save", async () => {
    const stalePolicy: GatewayPolicy = {
      ...POLICY,
      conditions: { project_ids: ["prj_deleted_000000000000000000"] },
      actions: { cap_max_tokens: 2048, prefer_provider_ids: ["mgw_deleted_00000000000000000"] },
    };
    mocks.access.mockReturnValue(ADMIN);
    vi.spyOn(api.modelGatewayPolicies, "list").mockResolvedValue({ items: [stalePolicy] });
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
    const updateSpy = vi.spyOn(api.modelGatewayPolicies, "update").mockResolvedValue(POLICY);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <PoliciesPage tenant="acme" />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Cap overnight tokens")).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "编辑" }));

    const staleProjBtn = await screen.findByRole("button", {
      name: /prj_deleted_000000000000000000/,
    });
    const staleProvBtn = screen.getByRole("button", {
      name: /移除优先连接 mgw_deleted_00000000000000000/,
    });
    fireEvent.click(staleProjBtn);
    fireEvent.click(staleProvBtn);
    fireEvent.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() =>
      expect(updateSpy).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { policy: POLICY.id },
        body: expect.objectContaining({
          conditions: {},
          actions: { cap_max_tokens: 2048 },
        }),
      }),
    );
  });

  it("lets auditors who belong to one project still type arbitrary project_id in simulator", async () => {
    mocks.access.mockReturnValue(AUDITOR);
    vi.spyOn(api.modelGatewayPolicies, "list").mockResolvedValue({ items: [POLICY] });
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_own", name: "Own Project", slug: "own", status: "active" } as never],
    });
    const simSpy = vi
      .spyOn(api.modelGatewayPolicies, "simulateModelGatewayRouting")
      .mockResolvedValue({
        content_routing_enabled: false,
        policy_stage: {
          content_inspection_enabled: false,
          skipped_content_policies: 0,
          denied: false,
          require_pii_redaction: false,
          matched: [],
        },
        content_route_stage: {
          evaluated: false,
          matched: false,
          decision_model_configured: false,
        },
        candidate_order: [],
        effective_outcome: {
          allowed: true,
          pii_masking_effective: false,
        },
        overrides: [],
      });

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <PoliciesPage tenant="acme" />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Cap overnight tokens")).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "模拟运行" }));
    const projectInput = await screen.findByLabelText("项目（可选）");
    fireEvent.change(projectInput, { target: { value: "prj_other_0000000000000000000" } });
    fireEvent.click(screen.getByRole("button", { name: "运行模拟" }));

    await waitFor(() =>
      expect(simSpy).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        body: expect.objectContaining({ project_id: "prj_other_0000000000000000000" }),
      }),
    );
  });

  it("supports switching to the PII tab for tenant admins while keeping read-only auditors on rules", async () => {
    vi.spyOn(api.modelGatewayPolicies, "list").mockResolvedValue({ items: [POLICY] });
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      security_policy: {
        min_sandbox_level: "standard",
        allow_member_capabilities: true,
        model_gateway_pii_masking: false,
      },
    } as never);

    mocks.access.mockReturnValue(ADMIN);
    const onTabChange = vi.fn();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { rerender } = render(
      <QueryClientProvider client={client}>
        <PoliciesPage tenant="acme" tab="rules" onTabChange={onTabChange} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Cap overnight tokens")).toBeVisible();
    fireEvent.click(screen.getByRole("tab", { name: "PII 脱敏" }));
    expect(onTabChange).toHaveBeenCalledWith("pii");

    rerender(
      <QueryClientProvider client={client}>
        <PoliciesPage tenant="acme" tab="pii" onTabChange={onTabChange} />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("运行试测")).toBeVisible();

    mocks.access.mockReturnValue(AUDITOR);
    rerender(
      <QueryClientProvider client={client}>
        <PoliciesPage tenant="acme" tab="pii" onTabChange={onTabChange} />
      </QueryClientProvider>,
    );
    expect(screen.queryByRole("tab", { name: "PII 脱敏" })).toBeNull();
    expect(await screen.findByText("Cap overnight tokens")).toBeVisible();
  });

  it("normalizes ?tab=pii back to rules via route beforeLoad for read-only auditors while keeping cursor", () => {
    const beforeLoad = PoliciesRoute.options.beforeLoad!;
    let caught: unknown = null;
    try {
      beforeLoad({
        context: { access: AUDITOR },
        search: { tab: "pii", cursor: "cur_1" },
      } as never);
    } catch (err) {
      caught = err;
    }
    expect(caught).toMatchObject({
      options: {
        to: "/t/$tenantSlug/config/model-gateway-policies",
        params: { tenantSlug: "acme" },
        search: { tab: "rules", cursor: "cur_1" },
        replace: true,
      },
    });

    expect(() =>
      beforeLoad({
        context: { access: AUDITOR },
        search: { tab: "rules", cursor: "cur_1" },
      } as never),
    ).not.toThrow();
    expect(() =>
      beforeLoad({
        context: { access: ADMIN },
        search: { tab: "pii", cursor: "cur_1" },
      } as never),
    ).not.toThrow();
  });

  it("skips policy, project, provider, and route group fetches on the PII tab and defers provider/route group fetches until a dialog opens", async () => {
    const listPolicies = vi
      .spyOn(api.modelGatewayPolicies, "list")
      .mockResolvedValue({ items: [POLICY] });
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    const listProviders = vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({
      items: [],
    });
    const listRouteGroups = vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [],
    });
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      security_policy: {
        min_sandbox_level: "standard",
        allow_member_capabilities: true,
        model_gateway_pii_masking: false,
      },
    } as never);

    mocks.access.mockReturnValue(ADMIN);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { rerender } = render(
      <QueryClientProvider client={client}>
        <PoliciesPage tenant="acme" tab="pii" />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("运行试测")).toBeVisible();
    expect(listPolicies).not.toHaveBeenCalled();
    expect(listProjects).not.toHaveBeenCalled();
    expect(listProviders).not.toHaveBeenCalled();
    expect(listRouteGroups).not.toHaveBeenCalled();

    rerender(
      <QueryClientProvider client={client}>
        <PoliciesPage tenant="acme" tab="rules" />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("Cap overnight tokens")).toBeVisible();
    expect(listPolicies).toHaveBeenCalledTimes(1);
    expect(listProjects).not.toHaveBeenCalled();
    expect(listProviders).not.toHaveBeenCalled();
    expect(listRouteGroups).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "新建策略" }));
    await waitFor(() => {
      expect(listProjects).toHaveBeenCalledTimes(1);
      expect(listProviders).toHaveBeenCalledTimes(1);
      expect(listRouteGroups).toHaveBeenCalledTimes(1);
    });
  });

  it("loads projects only when visible policies have project_ids and skips providers for simulator", async () => {
    const projectScopedPolicy: GatewayPolicy = {
      ...POLICY,
      conditions: { ...POLICY.conditions, project_ids: ["prj_1"] },
    };
    vi.spyOn(api.modelGatewayPolicies, "list").mockResolvedValue({ items: [projectScopedPolicy] });
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Alpha", slug: "alpha", status: "active" } as never],
    });
    const listProviders = vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({
      items: [],
    });
    const listRouteGroups = vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [],
    });
    mocks.access.mockReturnValue(ADMIN);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <PoliciesPage tenant="acme" tab="rules" />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Cap overnight tokens")).toBeVisible();
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
    expect(listProviders).not.toHaveBeenCalled();
    expect(listRouteGroups).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "模拟运行" }));
    expect(await screen.findByText("策略模拟器")).toBeVisible();
    expect(listRouteGroups).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("combobox", { name: "路由组（可选）" }));
    await waitFor(() => expect(listRouteGroups).toHaveBeenCalledTimes(1));
    expect(listProviders).not.toHaveBeenCalled();
  });

  it("virtualizes 200 policy rows and updates the visible slice on scroll", async () => {
    const policies = Array.from({ length: 200 }, (_, i) => ({
      ...POLICY,
      id: `mgpol_${String(i).padStart(4, "0")}`,
      name: `Policy ${String(i).padStart(4, "0")}`,
      priority: i + 1,
    }));
    mocks.access.mockReturnValue(ADMIN);
    vi.spyOn(api.modelGatewayPolicies, "list").mockResolvedValue({ items: policies });
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <PoliciesPage tenant="acme" />
      </QueryClientProvider>,
    );

    const table = await screen.findByRole("table");
    expect(table).toHaveAttribute("aria-rowcount", "201");
    expect(table.querySelectorAll("[data-virtual-index]").length).toBeLessThan(30);
    expect(screen.getByText("Policy 0000")).toBeInTheDocument();
    expect(screen.queryByText("Policy 0199")).toBeNull();

    const scroller = table.closest('[data-slot="table-container"]') as HTMLElement;
    scroller.scrollTop = 150 * 64;
    fireEvent.scroll(scroller);

    await waitFor(() => expect(screen.getByText("Policy 0150")).toBeInTheDocument());
    expect(screen.queryByText("Policy 0000")).toBeNull();
  });

  it("guards switching away from PII tab when there are unsaved changes", async () => {
    vi.spyOn(api.modelGatewayPolicies, "list").mockResolvedValue({ items: [POLICY] });
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      security_policy: {
        min_sandbox_level: "standard",
        allow_member_capabilities: true,
        model_gateway_pii_masking: false,
      },
    } as never);

    mocks.access.mockReturnValue(ADMIN);
    const onTabChange = vi.fn();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <PoliciesPage tenant="acme" tab="pii" onTabChange={onTabChange} />
      </QueryClientProvider>,
    );

    const masterSwitch = await screen.findByRole("switch", { name: "启用租户默认 PII 脱敏" });
    fireEvent.click(masterSwitch);
    fireEvent.click(screen.getByRole("tab", { name: "策略规则" }));

    expect(await screen.findByText("放弃未保存的修改？")).toBeVisible();
    expect(onTabChange).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "放弃修改" }));
    await waitFor(() => expect(onTabChange).toHaveBeenCalledWith("rules"));
  });
});
