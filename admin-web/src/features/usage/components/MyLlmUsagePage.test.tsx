import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeAll, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { MyLlmUsagePage } from "~/features/usage/components/MyLlmUsagePage";

const meMock = vi.hoisted(() => ({
  value: {
    user: { id: "usr_1", email: "alice@acme.test", name: "Alice", is_super_admin: false },
    last_tenant_id: "tnt_1",
    tenants: [{ id: "tnt_1", slug: "acme", name: "Acme", status: "active", role: "member" }],
  },
}));

vi.mock("~/features/shell/context", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/features/shell/context")>()),
  useMe: () => meMock.value,
}));

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
});

afterEach(() => {
  meMock.value = {
    user: { id: "usr_1", email: "alice@acme.test", name: "Alice", is_super_admin: false },
    last_tenant_id: "tnt_1",
    tenants: [{ id: "tnt_1", slug: "acme", name: "Acme", status: "active", role: "member" }],
  };
  vi.restoreAllMocks();
});

it("loads personal LLM overview and requests via /me/llm-usage endpoints", async () => {
  const getMy = vi.spyOn(api.llmUsage, "getMy").mockResolvedValue({
    from: "2026-10-01",
    to: "2026-10-07",
    tz: "Asia/Shanghai",
    cost_visible: true,
    totals: {
      request_count: 15,
      failed_count: 1,
      denied_count: 0,
      aborted_count: 0,
      usage_reported_count: 15,
      input_tokens: 1000,
      output_tokens: 500,
      cache_read_tokens: 3000,
      cache_write_tokens: 0,
      avg_latency_ms: 850,
    },
    total_cost: {
      estimated: [{ currency: "USD", amount: "1.25", request_count: 15 }],
      unpriced_request_count: 0,
    },
    daily: [
      {
        date: "2026-10-01",
        metrics: {
          request_count: 15,
          failed_count: 1,
          denied_count: 0,
          aborted_count: 0,
          usage_reported_count: 15,
          input_tokens: 1000,
          output_tokens: 500,
          cache_read_tokens: 3000,
          cache_write_tokens: 0,
          avg_latency_ms: 850,
        },
      },
    ],
  } as never);
  const listMyRequests = vi.spyOn(api.llmUsage, "listMyRequests").mockResolvedValue({
    from: "2026-10-01",
    to: "2026-10-07",
    tz: "Asia/Shanghai",
    items: [
      {
        request_id: "lrq_me_1",
        occurred_at: "2026-10-02T03:00:00Z",
        project_id: "prj_1",
        project_label: "Alpha",
        user_id: "usr_1",
        member_label: "Alice",
        app: "claude_code",
        client_protocol: "anthropic",
        protocol_path: "model_gateway",
        requested_model: "claude-sonnet",
        input_tokens: 1000,
        output_tokens: 500,
        cache_read_tokens: 3000,
        usage_status: "complete",
        cost_usd: "1.25",
        latency_ms: 850,
        status: "succeeded",
        error_class: "none",
        status_code: 200,
      },
    ],
  } as never);

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/",
    component: () => <MyLlmUsagePage search={{ from: "2026-10-01", to: "2026-10-07" }} />,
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

  await waitFor(() =>
    expect(getMy).toHaveBeenCalledWith(
      expect.objectContaining({
        headers: { "X-OpenGent-Tenant": "acme" },
      }),
    ),
  );
  expect(listMyRequests).toHaveBeenCalled();
  expect(await screen.findByRole("heading", { name: "我的模型用量" })).toBeVisible();
  expect(await screen.findByText("claude-sonnet")).toBeVisible();
  expect(screen.getAllByText("US$1.25").length).toBeGreaterThanOrEqual(1);
  expect(screen.getAllByText("75%").length).toBeGreaterThanOrEqual(1);
});

it("shows an empty state instead of blank space when user has no active tenant membership", async () => {
  meMock.value = {
    user: {
      id: "usr_sa",
      email: "admin@opengent.local",
      name: "Super Admin",
      is_super_admin: true,
    },
    last_tenant_id: "",
    tenants: [],
  };
  const getMy = vi.spyOn(api.llmUsage, "getMy");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/",
    component: () => <MyLlmUsagePage search={{ from: "2026-10-01", to: "2026-10-07" }} />,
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

  expect(await screen.findByText("尚未加入任何有效租户")).toBeVisible();
  expect(getMy).not.toHaveBeenCalled();
});
