import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { RouteGroup, RouteRevision } from "~/features/model-gateway/api";
import { RevisionsTable } from "~/features/model-gateway/components/RevisionsTable";

afterEach(() => vi.restoreAllMocks());

const GROUP = {
  id: "mrg_1",
  name: "Claude 主路由",
  model_slug: "claude-sonnet",
  description: "",
  strategy: "order",
  status: "published",
  draft_version: 3,
  members: [],
  allowed_project_ids: [],
  published_revision_id: "mrr_2",
  created_at: "2026-10-21T08:00:00Z",
  updated_at: "2026-10-21T08:00:00Z",
} as RouteGroup;

const revision = (id: string, n: number, active?: number): RouteRevision => ({
  id,
  route_group_id: "mrg_1",
  revision_no: n,
  strategy: "order",
  members: [],
  published_by: "usr_1",
  published_at: "2026-10-21T09:00:00Z",
  ...(active === undefined ? {} : { active_continuations: active }),
});

// 第 189 项：每个发布版本仍有效的 continuation 数（只有计数）；旧服务端不返回时显示占位。
it("shows the active continuations of each revision", async () => {
  vi.spyOn(api.modelRouteGroups, "listRevisions").mockResolvedValue({
    items: [revision("mrr_2", 2, 0), revision("mrr_1", 1, 7)],
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <RevisionsTable tenant="acme" group={GROUP} />
    </QueryClientProvider>,
  );
  expect(await screen.findByRole("columnheader", { name: "仍在继续的会话" })).toBeVisible();
  const rows = screen.getAllByRole("row").slice(1);
  // columns: revision, members, active continuations, …
  expect(within(rows[0]!).getAllByRole("cell")[2]).toHaveTextContent(/^0$/);
  expect(within(rows[1]!).getAllByRole("cell")[2]).toHaveTextContent(/^7$/);
});

it("shows a placeholder when the server does not report counts", async () => {
  vi.spyOn(api.modelRouteGroups, "listRevisions").mockResolvedValue({
    items: [revision("mrr_2", 2)],
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <RevisionsTable tenant="acme" group={GROUP} />
    </QueryClientProvider>,
  );
  const rows = await screen.findAllByRole("row");
  expect(within(rows[1]!).getAllByRole("cell")[2]).toHaveTextContent(/^—$/);
});
