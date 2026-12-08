import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { GatewayDisabledNotice } from "~/features/model-gateway/components/GatewayDisabledNotice";

const BASE_TENANT = {
  id: "tnt_acme",
  slug: "acme",
  name: "Acme",
  status: "active",
  plan_id: "pln_default",
  default_locale: "zh-CN",
  default_timezone: "UTC",
  quota_overrides: {},
  quotas: {},
  branding: {},
  security_policy: { min_sandbox_level: "standard", allow_member_capabilities: true },
  created_at: "2026-12-04T08:00:00Z",
} as components["schemas"]["Tenant"];

afterEach(() => vi.restoreAllMocks());

function renderNotice(instanceModelGateway?: boolean) {
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    ...BASE_TENANT,
    security_policy: {
      ...BASE_TENANT.security_policy,
      ...(instanceModelGateway === undefined
        ? {}
        : { instance_model_gateway: instanceModelGateway }),
    },
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/",
    component: () => <GatewayDisabledNotice tenant="acme" />,
  });
  const settings = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/settings",
    component: () => <div>settings</div>,
  });
  const router = createRouter({
    routeTree: root.addChildren([page, settings]),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

describe("GatewayDisabledNotice", () => {
  it("shows a warning that opens the gateway settings drawer directly when instance_model_gateway is false", async () => {
    const user = userEvent.setup();
    renderNotice(false);
    expect(await screen.findByText("当前租户未开启“实例经模型网关使用模型”")).toBeVisible();
    const button = screen.getByRole("button", { name: "打开网关设置" });
    await user.click(button);
    expect(await screen.findByText("模型网关设置")).toBeVisible();
  });

  it("stays hidden when instance_model_gateway is true or omitted (default on)", async () => {
    renderNotice(true);
    await vi.waitFor(() => expect(api.tenants.get).toHaveBeenCalled());
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
