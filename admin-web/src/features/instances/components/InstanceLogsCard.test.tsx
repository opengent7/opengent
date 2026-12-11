import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { InstanceLogsCard } from "~/features/instances/components/InstanceLogsCard";

afterEach(() => vi.restoreAllMocks());

type Instance = components["schemas"]["Instance"];

const instance = (state: string) =>
  ({
    id: "ins_1",
    project_id: "prj_1",
    owner_id: "usr_1",
    name: "dev",
    state,
    desired_state: "running",
    status_reason: "",
    status_message: "",
    pinned: false,
    created_at: "2026-10-25T08:00:00Z",
    updated_at: "2026-10-25T08:00:00Z",
  }) as unknown as Instance;

function setup(state = "running") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <InstanceLogsCard tenant="acme" instance={instance(state)} />
    </QueryClientProvider>,
  );
}

it("loads the logs only on request and can refresh them", async () => {
  const user = userEvent.setup();
  const call = vi.spyOn(api.instances, "getLogs").mockResolvedValue({
    lines: ['{"msg":"process started"}', '{"msg":"runtime ready"}'],
    truncated: true,
    collected_at: "2026-10-25T08:05:00Z",
  });
  setup();
  expect(call).not.toHaveBeenCalled();
  await user.click(screen.getByRole("button", { name: "查看日志" }));
  expect(await screen.findByText(/runtime ready/)).toBeVisible();
  expect(screen.getByText(/显示最近 2 行/)).toBeVisible();
  expect(call).toHaveBeenCalledWith(
    expect.objectContaining({ path: { instance: "ins_1" }, query: { tail: 200 } }),
  );
  await user.click(screen.getByRole("button", { name: "刷新" }));
  expect(call).toHaveBeenCalledTimes(2);
});

it("explains that logs need a running instance", () => {
  const call = vi.spyOn(api.instances, "getLogs");
  setup("hibernated");
  expect(screen.getByText("实例运行时才能查看运行日志。")).toBeVisible();
  expect(screen.queryByRole("button", { name: "查看日志" })).toBeNull();
  expect(call).not.toHaveBeenCalled();
});

it("shows errors", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.instances, "getLogs").mockRejectedValue(new Error("boom"));
  setup();
  await user.click(screen.getByRole("button", { name: "查看日志" }));
  expect(await screen.findByRole("alert")).toBeVisible();
});
