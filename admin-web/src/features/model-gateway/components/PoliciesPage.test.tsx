import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import type { GatewayPolicy } from "~/features/model-gateway/api";
import { PoliciesPage } from "~/features/model-gateway/components/PoliciesPage";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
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
  it("renders policy table and lets tenant admins run dry-run simulator", async () => {
    const evalSpy = vi.spyOn(api.modelGatewayPolicies, "evaluate").mockResolvedValue({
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
    });

    renderPage(ADMIN);
    expect(await screen.findByText("Cap overnight tokens")).toBeVisible();
    expect(screen.getByRole("button", { name: "新建策略" })).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "干跑模拟" }));
    expect(await screen.findByText("策略干跑模拟器")).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "运行模拟" }));

    await waitFor(() => expect(evalSpy).toHaveBeenCalledTimes(1));
    expect(await screen.findByTestId("simulator-result")).toBeVisible();
    expect(screen.getByText("允许放行")).toBeVisible();
  });

  it("renders read-only view with simulator for auditors without write buttons", async () => {
    renderPage(AUDITOR);
    expect(await screen.findByText("Cap overnight tokens")).toBeVisible();
    expect(screen.queryByRole("button", { name: "新建策略" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "干跑模拟" })).toBeVisible();
  });
});
