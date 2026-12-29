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
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api, setCurrentTenant } from "~/api/client";
import { OperationDetailPage } from "~/features/operations/components/OperationDetailPage";

afterEach(() => {
  setCurrentTenant(undefined);
  vi.restoreAllMocks();
});

type Operation = components["schemas"]["Operation"];

const waiting = {
  id: "op_1",
  instance_id: "ins_1",
  type: "create",
  status: "running",
  actor_type: "user",
  error_code: "",
  error_message: "",
  waiting_reason: "NO_CAPACITY",
  waiting_message: "no available node has enough free capacity for this instance",
  waiting_since: "2026-10-25T08:00:05Z",
  cancellable: true,
  created_at: "2026-10-25T08:00:00Z",
} as Operation;

function setup() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: "/",
    component: () => <OperationDetailPage tenant="acme" operationId="op_1" />,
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

it("shows why the operation waits and cancels it", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.instances, "getOperation").mockResolvedValue(waiting);
  const cancel = vi.spyOn(api.instances, "cancelOperation").mockResolvedValue({
    ...waiting,
    cancel_requested_at: "2026-10-25T08:01:00Z",
    cancellable: false,
  });
  setup();
  expect(await screen.findByText(/等待容量：没有放得下实例的节点/)).toBeVisible();
  expect(screen.getByText(waiting.waiting_message ?? "")).toBeVisible();
  expect(screen.getByRole("link", { name: "返回实例详情" })).toBeVisible();
  setCurrentTenant("other-tenant");
  await user.click(screen.getByRole("button", { name: "取消等待" }));
  const confirmDialog = await screen.findByRole("alertdialog");
  const confirmButtons = screen.getAllByRole("button", { name: "取消等待" });
  expect(confirmDialog).toBeVisible();
  await user.click(confirmButtons.at(-1)!);
  expect(cancel).toHaveBeenCalledWith({
    path: { operation: "op_1" },
    headers: { "X-OpenGent-Tenant": "acme" },
  });
  expect(await screen.findByText("正在取消…")).toBeVisible();
  expect(screen.queryByRole("button", { name: "取消等待" })).toBeNull();
});

it("offers no cancel for an operation that is not waiting and displays phase, actor and snapshots", async () => {
  const {
    waiting_reason: _r,
    waiting_message: _m,
    waiting_since: _s,
    cancellable: _c,
    ...plain
  } = waiting;
  vi.spyOn(api.instances, "getOperation").mockResolvedValue({
    ...plain,
    phase: "await_ready",
    actor_type: "system",
    snapshot_id: "snp_before",
    restore_snapshot_id: "snp_restore",
  });
  setup();
  expect(await screen.findByText("op_1")).toBeVisible();
  expect(screen.getByText("await_ready")).toBeVisible();
  expect(screen.getByText("系统")).toBeVisible();
  expect(screen.getByText("snp_before")).toBeVisible();
  expect(screen.getByText("snp_restore")).toBeVisible();
  expect(screen.queryByRole("button", { name: "取消等待" })).toBeNull();
  expect(screen.queryByText("等待")).toBeNull();
});

it("hides the instance link and marks the instance as purged when instance_purged is true", async () => {
  vi.spyOn(api.instances, "getOperation").mockResolvedValue({
    ...waiting,
    type: "delete",
    status: "succeeded",
    instance_name: "purged-box",
    instance_purged: true,
    cancellable: false,
    waiting_reason: undefined,
    waiting_message: undefined,
    waiting_since: undefined,
  });
  setup();
  expect(await screen.findByText("purged-box")).toBeVisible();
  expect(screen.getByText("(ins_1)")).toBeVisible();
  expect(screen.getByText("实例已清除")).toBeVisible();
  expect(screen.queryByRole("link", { name: "返回实例详情" })).toBeNull();
  expect(screen.queryByRole("link", { name: "purged-box" })).toBeNull();
});

it("explains a failed operation and keeps the code and backend message as detail", async () => {
  vi.spyOn(api.instances, "getOperation").mockResolvedValue({
    ...waiting,
    status: "failed",
    cancellable: false,
    waiting_reason: undefined,
    waiting_message: undefined,
    waiting_since: undefined,
    error_code: "NO_CAPACITY",
    error_message: "no available node has enough free capacity",
  });
  setup();
  expect(await screen.findByText("没有机器放得下这个实例")).toBeVisible();
  expect(screen.getByText(/^请添加节点/)).toBeVisible();
  expect(screen.getByText("NO_CAPACITY: no available node has enough free capacity")).toBeVisible();
});
