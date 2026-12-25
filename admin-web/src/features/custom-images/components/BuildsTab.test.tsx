import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  type CustomImage,
  type CustomImageBuild,
  recentBuildsQuery,
} from "~/features/custom-images/api";
import { BuildsTab } from "~/features/custom-images/components/BuildsTab";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, ...props }: { children?: React.ReactNode; [k: string]: unknown }) => (
    <a {...props}>{children}</a>
  ),
}));

const NOW = "2026-10-23T08:00:00Z";

const IMAGE: CustomImage = {
  id: "cim_1",
  key: "java-21",
  name: "Java 21",
  description: "",
  scope: "tenant",
  status: "active",
  latest_revision: 1,
  pending_revisions: 0,
  auto_rebuild: true,
  allowed_project_ids: [],
  verification: {},
  created_by: "usr_1",
  created_at: NOW,
  updated_at: NOW,
};

function makeBuild(i: number, status: CustomImageBuild["status"] = "succeeded"): CustomImageBuild {
  return {
    id: `cib_${String(i).padStart(3, "0")}`,
    custom_image_id: IMAGE.id,
    revision: 1,
    runtime_version_id: "rtv_1",
    base_image_ref: "registry.example.com/rt:1",
    platform: "linux/amd64",
    trigger: "manual",
    status,
    error_code: "",
    error: "",
    image_ref: "",
    added_bytes: 0,
    log_bytes: 0,
    scan_status: "pending",
    verification_status: "pending",
    scan_summary: {},
    stripped_files: [],
    log_truncated: false,
    created_by: "usr_1",
    created_at: NOW,
    updated_at: NOW,
  };
}

function HeaderAndBuildsTab() {
  const headerBuilds = useQuery(recentBuildsQuery("acme", IMAGE.id));
  return (
    <div>
      <span data-testid="header-count">{headerBuilds.data?.length ?? 0}</span>
      <BuildsTab tenant="acme" image={IMAGE} onBuild={() => {}} />
    </div>
  );
}

afterEach(() => vi.restoreAllMocks());

it("shares recent builds cache between header and BuildsTab and paginates 20 per page with cursor overflow", async () => {
  const user = userEvent.setup();
  const firstBatch = Array.from({ length: 25 }, (_, i) =>
    makeBuild(i, i === 0 ? "building" : "succeeded"),
  );
  const overflowBatch = [makeBuild(200, "succeeded")];

  vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
  const listBuilds = vi
    .spyOn(api.customImages, "listBuilds")
    .mockImplementation(async (args) =>
      args?.query?.page_token
        ? { items: overflowBatch }
        : { items: firstBatch, next_page_token: "tok_200" },
    );

  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <HeaderAndBuildsTab />
    </QueryClientProvider>,
  );

  await waitFor(() => expect(screen.getByTestId("header-count")).toHaveTextContent("25"));
  expect(screen.getByText("cib_000")).toBeVisible();
  expect(screen.queryByText("cib_020")).toBeNull();
  expect(listBuilds).toHaveBeenCalledTimes(1);

  await user.click(screen.getByRole("button", { name: "下一页" }));
  expect(screen.getByText("cib_020")).toBeVisible();
  expect(screen.queryByText("cib_000")).toBeNull();
  expect(listBuilds).toHaveBeenCalledTimes(1);

  await user.click(screen.getByRole("button", { name: "下一页" }));
  expect(await screen.findByText("cib_200")).toBeVisible();
  expect(listBuilds).toHaveBeenCalledTimes(2);
  expect(listBuilds).toHaveBeenLastCalledWith(
    expect.objectContaining({
      query: { page_size: 20, page_token: "tok_200" },
    }),
  );

  await user.click(screen.getByRole("button", { name: "上一页" }));
  expect(screen.getByText("cib_020")).toBeVisible();
});
