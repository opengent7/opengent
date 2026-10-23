import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { ScanPolicy, TenantImagePolicyView } from "~/features/custom-images/api";
import { ImagePolicyCard } from "~/features/custom-images/components/ImagePolicyCard";

const FLOOR_HIGH: ScanPolicy = { block_severity: "HIGH", block_unfixed: true, allow_waiver: false };

function view(over: Partial<TenantImagePolicyView> = {}): TenantImagePolicyView {
  return {
    require_project_approval: true,
    scan_block_severity: "HIGH",
    scan_block_unfixed: true,
    allow_scan_waiver: false,
    effective: { block_severity: "HIGH", block_unfixed: true, allow_waiver: false },
    platform_floor: FLOOR_HIGH,
    ...over,
  };
}

function setup() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ImagePolicyCard tenant="acme" />
    </QueryClientProvider>,
  );
}

afterEach(() => vi.restoreAllMocks());

it("disables choices looser than the platform floor", async () => {
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(view());
  setup();
  expect(await screen.findByRole("button", { name: "高危及以上" })).toBeEnabled();
  expect(screen.getByRole("button", { name: "低危及以上" })).toBeEnabled();
  expect(screen.getByRole("button", { name: "仅严重" })).toBeDisabled();
  expect(screen.getByRole("button", { name: "不阻断" })).toBeDisabled();
  // Base UI 的开关以 aria-disabled 表示禁用。
  for (const name of ["没有修复版本的漏洞也阻断", "允许豁免"]) {
    expect(screen.getByRole("switch", { name })).toHaveAttribute("aria-disabled", "true");
  }
  expect(screen.getByRole("switch", { name: "项目自用镜像的修订需要审批" })).not.toHaveAttribute(
    "aria-disabled",
    "true",
  );
  expect(
    screen.getAllByText("高危及以上阻断 · 含无修复版本 · 禁止豁免").length,
  ).toBeGreaterThanOrEqual(2);
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
});

it("saves a stricter policy", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(view());
  const save = vi.spyOn(api.tenants, "setImagePolicy").mockResolvedValue(view());
  setup();
  await user.click(await screen.findByRole("button", { name: "中危及以上" }));
  await user.click(screen.getByRole("switch", { name: "项目自用镜像的修订需要审批" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: {
        require_project_approval: false,
        scan_block_severity: "MEDIUM",
        scan_block_unfixed: true,
        allow_scan_waiver: false,
      },
    }),
  );
});

it("starts from the floor when the floor was raised after the tenant saved its policy", async () => {
  const user = userEvent.setup();
  // 租户之前设置了"不阻断、允许豁免"，平台之后把下限提高到 HIGH 并禁止豁免。
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(
    view({ scan_block_severity: "NONE", scan_block_unfixed: false, allow_scan_waiver: true }),
  );
  const save = vi
    .spyOn(api.tenants, "setImagePolicy")
    .mockRejectedValueOnce(
      new OpenGentApiError(400, "INVALID_ARGUMENT", "x", { field: "scan_block_severity" }),
    )
    .mockResolvedValue(view());
  setup();
  const high = await screen.findByRole("button", { name: "高危及以上" });
  expect(high).toHaveAttribute("aria-pressed", "true");
  expect(screen.getByRole("switch", { name: "允许豁免" })).not.toBeChecked();
  const submit = screen.getByRole("button", { name: "保存" });
  expect(submit).toBeEnabled();
  await user.click(submit);
  expect(await screen.findByText("镜像策略比平台下限宽松，请按下限调整后保存。")).toBeVisible();
  await user.click(submit);
  await waitFor(() => expect(save).toHaveBeenCalledTimes(2));
  expect(save).toHaveBeenLastCalledWith({
    path: { tenant: "acme" },
    body: {
      require_project_approval: true,
      scan_block_severity: "HIGH",
      scan_block_unfixed: true,
      allow_scan_waiver: false,
    },
  });
});
