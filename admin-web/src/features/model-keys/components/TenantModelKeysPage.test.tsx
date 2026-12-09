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
import { buildCreateModelKeyBody } from "~/features/model-keys/components/CreateModelKeyDialog";
import { buildUpdateModelKeyBody } from "~/features/model-keys/components/EditModelKeyDialog";
import { TenantModelKeysPage } from "~/features/model-keys/components/TenantModelKeysPage";

vi.mock("~/features/shell/context", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/features/shell/context")>()),
  useMe: () => ({ user: { id: "usr_1", email: "admin@acme.test", is_super_admin: false } }),
}));

afterEach(() => vi.restoreAllMocks());

describe("buildCreateModelKeyBody", () => {
  it("preserves all budget and concurrency limit fields when set", () => {
    expect(
      buildCreateModelKeyBody({
        project_id: "prj_1",
        name: "ci-key",
        ttl_days: 30,
        model_patterns: ["claude-*"],
        budget_usd_daily: 10,
        budget_usd_monthly: 100,
        budget_tokens_daily: 500_000,
        max_concurrency: 4,
      }),
    ).toEqual({
      project_id: "prj_1",
      name: "ci-key",
      ttl_days: 30,
      model_patterns: ["claude-*"],
      budget_usd_daily: 10,
      budget_usd_monthly: 100,
      budget_tokens_daily: 500_000,
      max_concurrency: 4,
    });
  });

  it("preserves route_group_ids and instance_id when set", () => {
    expect(
      buildCreateModelKeyBody({
        project_id: "prj_1",
        name: "scoped-key",
        ttl_days: 14,
        model_patterns: ["claude-sonnet"],
        route_group_ids: ["mrg_1", "mrg_2"],
        instance_id: "ins_1",
      }),
    ).toEqual({
      project_id: "prj_1",
      name: "scoped-key",
      ttl_days: 14,
      model_patterns: ["claude-sonnet"],
      route_group_ids: ["mrg_1", "mrg_2"],
      instance_id: "ins_1",
    });
  });

  it("builds update body with explicit zero/empty clears", () => {
    expect(
      buildUpdateModelKeyBody(
        {
          name: "ci-updated",
          model_patterns: [],
          route_group_ids: ["mrg_1"],
          instance_id: "",
          budget_usd_daily: 0,
          budget_usd_monthly: 50,
          budget_tokens_daily: 0,
          max_concurrency: 6,
        },
        true,
      ),
    ).toEqual({
      name: "ci-updated",
      model_patterns: [],
      route_group_ids: ["mrg_1"],
      instance_id: "",
      budget_usd_daily: 0,
      budget_usd_monthly: 50,
      budget_tokens_daily: 0,
      max_concurrency: 6,
    });
  });

  it("omits empty name, empty model_patterns, and undefined limits", () => {
    expect(
      buildCreateModelKeyBody({
        project_id: "prj_1",
        name: "",
        ttl_days: 7,
        model_patterns: [],
      }),
    ).toEqual({
      project_id: "prj_1",
      name: undefined,
      ttl_days: 7,
      model_patterns: undefined,
    });
  });
});

describe("TenantModelKeysPage", () => {
  it("renders GatewayConnectPanel collapsed by default and expands on click", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelVirtualKeys, "list").mockResolvedValue({
      items: [],
      policy: {
        enabled: true,
        gateway_available: true,
        default_ttl_days: 30,
        max_ttl_days: 90,
        endpoints: {
          anthropic: "https://gw.example.com/m/anthropic",
          responses: "https://gw.example.com/m/responses",
          chat: "https://gw.example.com/m/chat",
        },
      },
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_1",
      slug: "acme",
      security_policy: { instance_model_gateway: true },
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const root = createRootRoute();
    const page = createRoute({
      getParentRoute: () => root,
      path: "/",
      component: () => <TenantModelKeysPage tenant="acme" />,
    });
    const router = createRouter({
      routeTree: root.addChildren([page]),
      history: createMemoryHistory({ initialEntries: ["/"] }),
    });
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    const panel = await screen.findByTestId("gateway-connect-panel");
    const toggleBtn = panel.querySelector<HTMLButtonElement>("button[aria-expanded]")!;
    expect(toggleBtn).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByText("https://gw.example.com/m/anthropic")).toBeNull();

    await user.click(toggleBtn);
    expect(toggleBtn).toHaveAttribute("aria-expanded", "true");
    expect(await screen.findByText("https://gw.example.com/m/anthropic")).toBeVisible();
  });
});
