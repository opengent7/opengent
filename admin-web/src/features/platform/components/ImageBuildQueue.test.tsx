import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  ImageBuildQueue,
  type ImageBuildQueueSearch,
} from "~/features/platform/components/ImageBuildQueue";
import { buildStatusParam, type PlatformImageBuild } from "~/features/platform/imageBuild";

vi.mock("@tanstack/react-router", () => ({
  Link: ({
    to,
    children,
    params,
  }: {
    to?: string;
    children?: ReactNode;
    params?: Record<string, string>;
  }) => {
    let href = to ?? "/";
    if (params) {
      for (const [k, v] of Object.entries(params)) {
        href = href.replace(`$${k}`, v);
      }
    }
    return <a href={href}>{children}</a>;
  },
}));

const NOW = "2026-10-23T08:00:00Z";

const build = (over: Partial<PlatformImageBuild>): PlatformImageBuild => ({
  id: "cib_1",
  tenant_id: "tnt_acme",
  tenant_slug: "acme",
  tenant_name: "Acme",
  custom_image_id: "cim_1",
  custom_image_key: "java-21",
  custom_image_name: "Java 21",
  revision: 2,
  runtime_version_id: "rtv_1",
  runtime_version: "1.4.0",
  platform: "linux/amd64",
  trigger: "manual",
  status: "building",
  error_code: "",
  scan_status: "pending",
  verification_status: "pending",
  builder_target_id: "tgt_b",
  builder_target_name: "builder-1",
  added_bytes: 0,
  build_seconds: 0,
  created_at: NOW,
  updated_at: NOW,
  ...over,
});

function setup(search: ImageBuildQueueSearch = {}) {
  const onSearchChange = vi.fn();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ImageBuildQueue search={search} onSearchChange={onSearchChange} />
    </QueryClientProvider>,
  );
  return onSearchChange;
}

beforeEach(() => {
  vi.spyOn(api.tenants, "list").mockResolvedValue({
    items: [{ id: "tnt_acme", slug: "acme", name: "Acme" }],
  } as never);
  vi.spyOn(api.targets, "list").mockResolvedValue({
    items: [
      { id: "tgt_b", name: "builder-1", role: "builder" },
      { id: "tgt_i", name: "pool-1", role: "instances" },
    ],
  } as never);
});
afterEach(() => vi.restoreAllMocks());

it("expands status groups into repeated status parameters", () => {
  expect(buildStatusParam("active")).toEqual([
    "queued",
    "preparing",
    "building",
    "scanning",
    "publishing",
    "verifying",
  ]);
  expect(buildStatusParam("unsuccessful")).toEqual(["failed", "rejected", "cancelled"]);
  expect(buildStatusParam("succeeded")).toEqual(["succeeded"]);
  expect(buildStatusParam(undefined)).toBeUndefined();
});

it("lists builds of all tenants with metadata only", async () => {
  const list = vi.spyOn(api.platform, "listImageBuilds").mockResolvedValue({
    items: [
      build({}),
      build({
        id: "cib_2",
        tenant_slug: "globex",
        tenant_name: "Globex",
        status: "rejected",
        error_code: "IMAGE_SCAN_BLOCKED",
        scan_status: "blocked",
        builder_target_id: undefined,
        builder_target_name: undefined,
        build_seconds: 192,
      }),
    ],
  });
  setup({ status: "active", tenant: "tnt_acme" });
  const row = await screen.findByRole("row", { name: /cib_1/ });
  expect(row).toHaveTextContent("Acme");
  expect(row).toHaveTextContent("Java 21");
  expect(row).toHaveTextContent("java-21 / r2");
  expect(row).toHaveTextContent("1.4.0");
  expect(row).toHaveTextContent("构建中");
  expect(row).toHaveTextContent("builder-1");
  expect(within(row).getByRole("link", { name: "cib_1" })).toHaveAttribute(
    "href",
    "/t/acme/config/custom-images/builds/cib_1",
  );
  expect(within(row).getByRole("link", { name: "Acme" })).toHaveAttribute("href", "/t/acme");
  expect(within(row).getByRole("link", { name: "Java 21" })).toHaveAttribute(
    "href",
    "/t/acme/config/custom-images/cim_1",
  );
  expect(within(row).getByRole("link", { name: "builder-1" })).toHaveAttribute(
    "href",
    "/platform/pool/tgt_b",
  );
  const rejected = screen.getByRole("row", { name: /cib_2/ });
  expect(rejected).toHaveTextContent("IMAGE_SCAN_BLOCKED");
  expect(rejected).toHaveTextContent("3 分 12 秒");
  expect(list).toHaveBeenCalledWith({
    query: {
      status: ["queued", "preparing", "building", "scanning", "publishing", "verifying"],
      tenant_id: "tnt_acme",
      builder_target_id: undefined,
      page_size: 50,
      page_token: undefined,
    },
  });
});

it("filters by builder and clears the filters", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "listImageBuilds").mockResolvedValue({ items: [] });
  const onSearchChange = setup({ status: "failed" });
  expect(await screen.findByText("没有符合条件的构建")).toBeVisible();
  await user.click(screen.getByRole("combobox", { name: "构建机" }));
  expect(screen.queryByRole("option", { name: "pool-1" })).not.toBeInTheDocument();
  await user.click(await screen.findByRole("option", { name: "builder-1" }));
  await waitFor(() =>
    expect(onSearchChange).toHaveBeenCalledWith({
      status: "failed",
      builder: "tgt_b",
      cursor: undefined,
    }),
  );
  await user.click(screen.getByRole("button", { name: "清除筛选" }));
  expect(onSearchChange).toHaveBeenLastCalledWith({
    status: undefined,
    tenant: undefined,
    builder: undefined,
  });
});

it("shows the empty state without filters", async () => {
  vi.spyOn(api.platform, "listImageBuilds").mockResolvedValue({ items: [] });
  setup();
  expect(await screen.findByText("还没有构建")).toBeVisible();
});
