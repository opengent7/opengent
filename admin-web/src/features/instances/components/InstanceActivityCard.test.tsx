import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { InstanceActivityCard } from "~/features/instances/components/InstanceActivityCard";

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

type Instance = components["schemas"]["Instance"];

const instance = {
  id: "ins_1",
  project_id: "prj_1",
  owner_id: "usr_owner",
  name: "dev",
  state: "hibernated",
  desired_state: "hibernated",
  status_reason: "",
  status_message: "",
  pinned: false,
  created_at: "2026-10-25T08:00:00Z",
  updated_at: "2026-10-25T08:00:00Z",
} as unknown as Instance;

function setup() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/",
    component: () => <InstanceActivityCard tenant="acme" instance={instance} />,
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
}

it("lists operations with their initiator and loads more pages", async () => {
  const user = userEvent.setup();
  const list = vi
    .spyOn(api.instances, "listOperations")
    .mockResolvedValueOnce({
      items: [
        {
          id: "op_2",
          instance_id: "ins_1",
          type: "hibernate",
          status: "succeeded",
          actor_type: "system",
          error_code: "",
          error_message: "",
          created_at: "2026-10-25T09:00:00Z",
        },
      ],
      next_page_token: "next",
    })
    .mockResolvedValueOnce({
      items: [
        {
          id: "op_1",
          instance_id: "ins_1",
          type: "create",
          status: "failed",
          actor_type: "user",
          requested_by: "usr_owner",
          error_code: "NO_CAPACITY",
          error_message: "no node has room",
          created_at: "2026-10-25T08:00:00Z",
        },
      ],
    });
  const members = vi.spyOn(api.members, "listTenant").mockResolvedValue({
    items: [
      {
        user_id: "usr_owner",
        name: "Alice",
        email: "alice@example.com",
        role: "member",
        status: "active",
        joined_at: "2026-10-01T00:00:00Z",
      },
    ],
  });
  setup();
  expect(await screen.findByText("休眠")).toBeVisible();
  expect(screen.getByText("系统")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "加载更多" }));
  expect(await screen.findByText("Alice")).toBeVisible();
  const failed = screen.getByText("没有机器放得下这个实例");
  expect(failed).toBeVisible();
  expect(failed).toHaveAttribute("title", expect.stringContaining("请添加节点"));
  expect(failed).toHaveAttribute("title", expect.stringContaining("NO_CAPACITY: no node has room"));
  expect(screen.queryByRole("button", { name: "加载更多" })).toBeNull();
  expect(list).toHaveBeenLastCalledWith(
    expect.objectContaining({
      path: { instance: "ins_1" },
      query: { page_size: 20, page_token: "next" },
    }),
  );
  expect(members).toHaveBeenCalledTimes(1);
  expect(members).toHaveBeenCalledWith({
    path: { tenant: "acme" },
    query: { user_id: ["usr_owner"], page_size: 200 },
    signal: expect.any(AbortSignal),
  });
});

it("shows state changes and warnings on the events tab", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.instances, "listOperations").mockResolvedValue({ items: [] });
  const events = vi.spyOn(api.instances, "listEvents").mockResolvedValue({
    items: [
      {
        seq: 3,
        type: "instance.warning",
        data: { code: "acp_install_failed", message: "integrity mismatch" },
        created_at: "2026-10-25T09:01:00Z",
      },
      {
        seq: 2,
        type: "instance.updated",
        data: { id: "ins_1", state: "failed", status_reason: "NODE_TIMEOUT" },
        created_at: "2026-10-25T09:00:00Z",
      },
    ],
  });
  setup();
  expect(await screen.findByText("还没有操作记录")).toBeVisible();
  await user.click(screen.getByRole("tab", { name: "事件" }));
  expect(await screen.findByText("ACP Agent 安装失败")).toBeVisible();
  expect(screen.getByTitle(/acp_install_failed: integrity mismatch/)).toBeVisible();
  expect(screen.getByText("integrity mismatch")).toBeVisible();
  expect(screen.getByText("等待节点响应超时")).toBeVisible();
  expect(screen.getByTitle(/NODE_TIMEOUT/)).toBeVisible();
  expect(events).toHaveBeenCalledWith(
    expect.objectContaining({
      path: { instance: "ins_1" },
      query: {
        type: ["instance.updated", "instance.warning"],
        page_size: 20,
        page_token: undefined,
      },
    }),
  );
});

it("windows large operation and event histories and reveals the last records", async () => {
  vi.spyOn(api.instances, "listOperations").mockResolvedValue({
    items: Array.from({ length: 1000 }, (_, i) => ({
      id: "op_" + i,
      instance_id: "ins_1",
      type: "create" as const,
      status: "failed" as const,
      actor_type: "system" as const,
      error_code: "FAILED",
      error_message: "detail-" + i,
      created_at: instance.created_at,
    })),
  });
  vi.spyOn(api.instances, "listEvents").mockResolvedValue({
    items: Array.from({ length: 1000 }, (_, i) => ({
      seq: i,
      type: "instance.warning" as const,
      data: { message: "event-" + i },
      created_at: instance.created_at,
    })),
  });
  setup();
  const table = await screen.findByRole("table");
  expect(screen.getAllByRole("row").length).toBeLessThan(30);
  fireEvent.scroll(table.parentElement!, { target: { scrollTop: 48000 } });
  expect(await screen.findByText("FAILED: detail-999")).toBeVisible();
  await userEvent.setup().click(screen.getByRole("tab", { name: "事件" }));
  const list = await screen.findByRole("list");
  expect(screen.getAllByRole("listitem").length).toBeLessThan(30);
  fireEvent.scroll(list.parentElement!, { target: { scrollTop: 56000 } });
  const detail = await screen.findByText("event-999");
  expect(detail.closest("li")).toHaveStyle({ height: "56px" });
  expect(detail.closest("[title]")).toHaveAttribute("title", "event-999");
});

it("keeps the two member batches stable across operation windows", async () => {
  const members = vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] });
  vi.spyOn(api.instances, "listOperations").mockResolvedValue({
    items: Array.from({ length: 250 }, (_, i) => ({
      id: "op_" + i,
      instance_id: "ins_1",
      type: "create" as const,
      status: "failed" as const,
      actor_type: "user" as const,
      requested_by: "usr_" + i,
      error_code: "FAILED",
      error_message: "detail-" + i,
      created_at: instance.created_at,
    })),
  });
  setup();
  const table = await screen.findByRole("table");
  await waitFor(() => expect(members).toHaveBeenCalledTimes(2));
  expect(members.mock.calls.map(([args]) => args.query?.user_id?.length)).toEqual([200, 50]);
  for (const index of [30, 100, 180, 249, 0]) {
    fireEvent.scroll(table.parentElement!, { target: { scrollTop: index * 48 } });
    expect(await screen.findByText("usr_" + index)).toBeVisible();
    expect(members).toHaveBeenCalledTimes(2);
  }
});

it("polls only page 0 (1 request/tick) for multi-page transitional operations and preserves tail pages", async () => {
  vi.useFakeTimers();
  const transitionalInstance = { ...instance, state: "starting" } as unknown as Instance;
  let inserted = false;
  const listOps = vi.spyOn(api.instances, "listOperations").mockImplementation(async (args) => {
    const token = args.query?.page_token;
    if (!token) {
      return inserted
        ? {
            items: [
              {
                id: "op_new",
                instance_id: "ins_1",
                type: "start" as const,
                status: "running" as const,
                actor_type: "system" as const,
                error_code: "",
                error_message: "",
                created_at: "2026-10-25T09:05:00Z",
              },
              {
                id: "op_1",
                instance_id: "ins_1",
                type: "hibernate" as const,
                status: "succeeded" as const,
                actor_type: "system" as const,
                error_code: "",
                error_message: "",
                created_at: "2026-10-25T09:00:00Z",
              },
            ],
            next_page_token: "p2_shifted",
          }
        : {
            items: [
              {
                id: "op_1",
                instance_id: "ins_1",
                type: "hibernate" as const,
                status: "succeeded" as const,
                actor_type: "system" as const,
                error_code: "",
                error_message: "",
                created_at: "2026-10-25T09:00:00Z",
              },
            ],
            next_page_token: "p2",
          };
    }
    return {
      items: [
        {
          id: "op_old",
          instance_id: "ins_1",
          type: "create" as const,
          status: "succeeded" as const,
          actor_type: "system" as const,
          error_code: "",
          error_message: "",
          created_at: "2026-10-25T08:00:00Z",
        },
      ],
    };
  });

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/",
    component: () => <InstanceActivityCard tenant="acme" instance={transitionalInstance} />,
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

  await act(async () => {
    await vi.advanceTimersByTimeAsync(100);
  });
  fireEvent.click(screen.getByRole("button", { name: "加载更多" }));
  await act(async () => {
    await vi.advanceTimersByTimeAsync(100);
  });
  expect(listOps).toHaveBeenCalledTimes(2);
  expect(screen.getByText("创建")).toBeVisible();

  listOps.mockClear();
  inserted = true;
  await act(async () => {
    await vi.advanceTimersByTimeAsync(15_200);
  });

  expect(listOps).toHaveBeenCalledTimes(1);
  expect(listOps).toHaveBeenCalledWith(
    expect.objectContaining({ query: { page_size: 20, page_token: undefined } }),
  );
  expect(screen.getByText("启动")).toBeVisible();
  expect(screen.getByText("休眠")).toBeVisible();
  expect(screen.getByText("创建")).toBeVisible();
  client.clear();
});
