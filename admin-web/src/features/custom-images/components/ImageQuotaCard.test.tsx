import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { ImageQuotaCard } from "~/features/custom-images/components/ImageQuotaCard";

afterEach(() => vi.restoreAllMocks());

it("shows image usage against the tenant limits", async () => {
  const get = vi.spyOn(api.quotas, "getTenant").mockResolvedValue({
    tenant: {
      limits: { custom_images: 10 },
      usage: { instances: 0, running_instances: 0, cpu_millis: 0, memory_bytes: 0, disk_bytes: 0 },
    },
    member_defaults: {},
    admin_member_defaults: {},
    images: {
      custom_images: 3,
      custom_images_limit: 10,
      storage_bytes: 5 * 1024 ** 3,
      build_seconds: 1500,
      build_minutes_limit: 600,
      build_period_start: "2026-10-01T00:00:00Z",
    },
  });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ImageQuotaCard tenant="acme" />
    </QueryClientProvider>,
  );
  expect(await screen.findByText("3 / 10")).toBeVisible();
  // 镜像存储没有上限：显示用量与"不限"。
  expect(screen.getByText(/^5 \//)).toBeVisible();
  expect(screen.getByText("25 / 600")).toBeVisible();
  expect(screen.getByText(/本月构建分钟自 .*2026.*起统计/)).toBeVisible();
  expect(get).toHaveBeenCalledTimes(1);
});
