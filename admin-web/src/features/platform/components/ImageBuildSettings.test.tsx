import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import { ImageBuildSettings } from "~/features/platform/components/ImageBuildSettings";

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
  verification_min_mode: "first_build_per_revision",
  allow_blocked_runtime_stay: false,
  blocked_runtime_max_grace_hours: 24,
  super_admin_tenant_image_access: "full",
  audit_registry_tokens: false,
  notify_existing_k8s_warnings: false,
  node_image_gc: {
    min_idle_minutes: 60,
    max_idle_hours: 168,
    max_cache_gib: 20,
    rootfs_unreferenced_hours: 24,
  },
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
      <ImageBuildSettings />
    </QueryClientProvider>,
  );
}

it("consolidates into 2 cards without raw doc filenames and saves limits, architectures, and scan floor", async () => {
  const user = userEvent.setup();
  const save = vi
    .spyOn(api.platform, "updateImageBuildSettings")
    .mockImplementation(async ({ body }) => body);
  setup();
  expect(await screen.findByTestId("image-build-policy-floor-card")).toBeVisible();
  expect(screen.getByTestId("image-build-resources-card")).toBeVisible();
  expect(screen.queryByText(/ops-image-build\.md/)).toBeNull();
  const concurrent = screen.getByLabelText("每租户并发构建");
  const saveButton = screen.getByRole("button", { name: "保存" });
  expect(saveButton).toBeDisabled();
  expect(saveButton.closest(".sticky")).toBeNull();
  await user.clear(concurrent);
  await fillInput(user, concurrent, "3");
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

it("validates core and advanced limits before saving", async () => {
  const user = userEvent.setup();
  setup();
  await user.click(await screen.findByRole("button", { name: "高级构建限额、日志与节点回收" }));
  const total = screen.getByLabelText("整次构建超时（分钟）");
  await user.clear(total);
  await fillInput(user, total, "10");
  expect(screen.getByText("不能短于构建步骤超时")).toBeVisible();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.clear(screen.getByLabelText("CPU（核）"));
  expect(screen.getByText("必须是正整数")).toBeVisible();
  await user.click(screen.getByRole("checkbox", { name: "linux/amd64" }));
  expect(screen.getByText("至少选择一个架构")).toBeVisible();
});

it("saves tenant policy floor, super admin access, advanced audit/notifications, and node image GC", async () => {
  const user = userEvent.setup();
  const save = vi
    .spyOn(api.platform, "updateImageBuildSettings")
    .mockImplementation(async ({ body }) => body);
  setup();
  const limits = await screen.findByRole("group", { name: "在线验证频率下限" });
  await user.click(within(limits).getByRole("button", { name: "每次构建" }));
  await user.click(screen.getByRole("switch", { name: "允许租户在 Runtime 被拉黑时保留原版本" }));
  const grace = screen.getByLabelText("回退等待上限（小时）");
  await user.clear(grace);
  await fillInput(user, grace, "721");
  expect(screen.getByText("必须是 1–720 之间的整数")).toBeVisible();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.clear(grace);
  await fillInput(user, grace, "72");
  await user.click(screen.getByRole("button", { name: "只读" }));

  expect(screen.queryByRole("switch", { name: "逐次审计仓库令牌的签发" })).toBeNull();
  expect(screen.queryByRole("switch", { name: "开启构建服务时补发 K8s 凭据告警" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "高级构建限额、日志与节点回收" }));
  await user.click(screen.getByRole("switch", { name: "逐次审计仓库令牌的签发" }));
  await user.click(screen.getByRole("switch", { name: "开启构建服务时补发 K8s 凭据告警" }));
  const cache = screen.getByLabelText("Docker：未使用镜像合计上限（GiB）");
  await user.clear(cache);
  await fillInput(user, cache, "20000");
  expect(screen.getByText("必须是 1–10240 之间的整数")).toBeVisible();
  await user.clear(cache);
  await fillInput(user, cache, "50");
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      body: {
        ...SETTINGS,
        verification_min_mode: "every_build",
        allow_blocked_runtime_stay: true,
        blocked_runtime_max_grace_hours: 72,
        super_admin_tenant_image_access: "read_only",
        audit_registry_tokens: true,
        notify_existing_k8s_warnings: true,
        node_image_gc: { ...SETTINGS.node_image_gc!, max_cache_gib: 50 },
      },
    }),
  );
});

it("fills defaults for switches missing from older settings", async () => {
  const user = userEvent.setup();
  const legacy = { ...SETTINGS };
  for (const k of [
    "verification_min_mode",
    "allow_blocked_runtime_stay",
    "blocked_runtime_max_grace_hours",
    "super_admin_tenant_image_access",
    "audit_registry_tokens",
    "notify_existing_k8s_warnings",
    "node_image_gc",
  ] as const)
    delete legacy[k];
  vi.spyOn(api.platform, "getImageBuildSettings").mockResolvedValue(legacy);
  const save = vi
    .spyOn(api.platform, "updateImageBuildSettings")
    .mockImplementation(async ({ body }) => body);
  setup();
  await user.click(await screen.findByRole("button", { name: "高级构建限额、日志与节点回收" }));
  expect(await screen.findByLabelText("Docker：最近使用后至少保留（分钟）")).toHaveValue(60);
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.click(screen.getByRole("switch", { name: "逐次审计仓库令牌的签发" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({ body: { ...SETTINGS, audit_registry_tokens: true } }),
  );
});
