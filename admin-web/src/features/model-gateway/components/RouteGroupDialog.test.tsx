import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { RouteGroup } from "~/features/model-gateway/api";
import { RouteGroupDialog } from "~/features/model-gateway/components/RouteGroupDialog";

const GROUP: RouteGroup = {
  id: "mrg_1",
  name: "Claude 主路由",
  model_slug: "claude-sonnet",
  description: "",
  strategy: "order",
  status: "published",
  draft_version: 3,
  members: [],
  allowed_project_ids: [],
  published_revision_id: "mrr_1",
  published_at: "2026-10-24T08:00:00Z",
  created_at: "2026-10-21T08:00:00Z",
  updated_at: "2026-10-21T08:00:00Z",
};

afterEach(() => vi.restoreAllMocks());

function renderDialog(initial: RouteGroup) {
  const update = vi.spyOn(api.modelRouteGroups, "update").mockResolvedValue(initial);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <RouteGroupDialog tenant="acme" initial={initial} onClose={vi.fn()} />
    </QueryClientProvider>,
  );
  return update;
}

it("warns that sessions must pick the model again when a published group is renamed (item 238)", async () => {
  const user = userEvent.setup();
  const update = renderDialog(GROUP);
  expect(screen.queryByTestId("route-group-rename-warning")).toBeNull();
  const slug = screen.getByLabelText("对外模型名");
  await user.clear(slug);
  await user.type(slug, "claude-sonnet-next");
  const warning = screen.getByTestId("route-group-rename-warning");
  expect(warning).toHaveTextContent("正在使用的会话需要重新选择模型");
  expect(warning).toHaveTextContent("claude-sonnet");
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { route_group: "mrg_1" },
      body: expect.objectContaining({ model_slug: "claude-sonnet-next", expected_version: 3 }),
    }),
  );
});

it("does not warn for a group that was never published or when the name is unchanged", async () => {
  const user = userEvent.setup();
  renderDialog({
    ...GROUP,
    status: "draft",
    published_revision_id: undefined,
    published_at: undefined,
  });
  const slug = screen.getByLabelText("对外模型名");
  await user.clear(slug);
  await user.type(slug, "claude-other");
  expect(screen.queryByTestId("route-group-rename-warning")).toBeNull();
});
