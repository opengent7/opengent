import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { ImageBuildSettingsPage } from "~/features/platform/components/ImageBuildSettingsPage";

const SETTINGS: components["schemas"]["ImageBuildSettings"] = {
  max_concurrent_per_tenant: 1,
  build_timeout_minutes: 30,
  total_timeout_minutes: 45,
  cpu_cores: 2,
  memory_gib: 4,
  disk_gib: 20,
  max_added_gib: 4,
  log_mib: 10,
  log_retention_days: 30,
  platforms: ["linux/amd64"],
  allow_scan_waiver: true,
  scan_min_block_severity: "CRITICAL",
  scan_block_unfixed: false,
};

beforeEach(() => {
  vi.spyOn(api.platform, "getImageBuildSettings").mockResolvedValue(SETTINGS);
});

afterEach(() => vi.restoreAllMocks());

function setup() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ImageBuildSettingsPage />
    </QueryClientProvider>,
  );
}

it("saves limits, architectures and the scan floor", async () => {
  const user = userEvent.setup();
  const save = vi
    .spyOn(api.platform, "updateImageBuildSettings")
    .mockImplementation(async ({ body }) => body);
  setup();
  expect(await screen.findByText(/image_build\.enabled/)).toBeVisible();
  const concurrent = await screen.findByLabelText("每租户并发构建");
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.clear(concurrent);
  await user.type(concurrent, "3");
  await user.click(screen.getByRole("checkbox", { name: "linux/arm64" }));
  await user.click(screen.getByRole("button", { name: "高危及以上" }));
  await user.click(screen.getByRole("switch", { name: "允许租户豁免扫描阻断" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      body: {
        ...SETTINGS,
        max_concurrent_per_tenant: 3,
        platforms: ["linux/amd64", "linux/arm64"],
        scan_min_block_severity: "HIGH",
        allow_scan_waiver: false,
      },
    }),
  );
});

it("validates limits before saving", async () => {
  const user = userEvent.setup();
  setup();
  const total = await screen.findByLabelText("整次构建超时（分钟）");
  await user.clear(total);
  await user.type(total, "10");
  expect(screen.getByText("不能短于构建步骤超时")).toBeVisible();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.clear(screen.getByLabelText("CPU（核）"));
  expect(screen.getByText("必须是正整数")).toBeVisible();
  await user.click(screen.getByRole("checkbox", { name: "linux/amd64" }));
  expect(screen.getByText("至少选择一个架构")).toBeVisible();
});
