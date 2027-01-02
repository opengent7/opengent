import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import type { ScanPolicy, TenantImagePolicyView } from "~/features/custom-images/api";
import { ImagePolicyCard } from "~/features/custom-images/components/ImagePolicyCard";
import { DEFAULT_IMAGE_SWITCHES } from "~/test/imagePolicy";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const FLOOR_HIGH: ScanPolicy = { block_severity: "HIGH", block_unfixed: true, allow_waiver: false };

function view(over: Partial<TenantImagePolicyView> = {}): TenantImagePolicyView {
  return {
    require_project_approval: true,
    scan_block_severity: "HIGH",
    scan_block_unfixed: true,
    allow_scan_waiver: false,
    effective: { block_severity: "HIGH", block_unfixed: true, allow_waiver: false },
    platform_floor: FLOOR_HIGH,
    ...DEFAULT_IMAGE_SWITCHES,
    ...over,
  };
}

const SCAN_BODY = {
  require_project_approval: true,
  scan_block_severity: "HIGH",
  scan_block_unfixed: true,
  allow_scan_waiver: false,
} as const;
const SWITCH_BODY = {
  build_before_approval: true,
  secret_scan_scope: "files_env_run",
  verification_mode: "first_build_per_revision",
  require_tenant_image_verification: false,
  blocked_runtime_action: "fallback",
  blocked_runtime_grace_hours: 24,
  upgrade_when_image_not_ready: "error",
  revision_rollout: "on_next_start",
} as const;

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

beforeEach(() => mocks.access.mockReturnValue(null));
afterEach(() => vi.restoreAllMocks());

it("disables choices looser than the platform floor and shows compact inline lock badges", async () => {
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(view());
  setup();
  expect(await screen.findByRole("button", { name: "高危及以上" })).toBeEnabled();
  expect(screen.getByRole("button", { name: "低危及以上" })).toBeEnabled();
  expect(screen.getByRole("button", { name: "仅严重" })).toBeDisabled();
  expect(screen.getByRole("button", { name: "不阻断" })).toBeDisabled();
  for (const name of ["没有修复版本的漏洞也阻断", "允许豁免"]) {
    expect(screen.getByRole("switch", { name })).toHaveAttribute("aria-disabled", "true");
  }
  expect(screen.getByRole("switch", { name: "项目自用镜像的修订需要审批" })).not.toHaveAttribute(
    "aria-disabled",
    "true",
  );
  expect(screen.getByText("平台下限：高危及以上")).toBeVisible();
  expect(screen.getAllByText("平台下限要求")).toHaveLength(2);
  expect(screen.queryByTestId("image-policy-clamped-notice")).toBeNull();
  expect(screen.queryByRole("group", { name: "构建与发布" })).toBeNull();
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
        ...SCAN_BODY,
        ...SWITCH_BODY,
        require_project_approval: false,
        scan_block_severity: "MEDIUM",
      },
    }),
  );
});

it("starts from the floor and displays a single clamped notice when the floor was raised", async () => {
  const user = userEvent.setup();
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
  expect(screen.getByTestId("image-policy-clamped-notice")).toBeVisible();
  const submit = screen.getByRole("button", { name: "保存" });
  expect(submit).toBeEnabled();
  await user.click(submit);
  expect(await screen.findByText("镜像策略比平台下限宽松，请按下限调整后保存。")).toBeVisible();
  await user.click(submit);
  await waitFor(() => expect(save).toHaveBeenCalledTimes(2));
  expect(save).toHaveBeenLastCalledWith({
    path: { tenant: "acme" },
    body: { ...SCAN_BODY, ...SWITCH_BODY },
  });
});

it("collapses advanced switches, enforces conditional visibility, and does not block save on hidden grace hours", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(
    view({
      switch_floor: {
        verification_min_mode: "never",
        allow_blocked_runtime_stay: true,
        blocked_runtime_max_grace_hours: 48,
      },
    }),
  );
  const save = vi.spyOn(api.tenants, "setImagePolicy").mockResolvedValue(view());
  setup();

  await user.click(await screen.findByRole("button", { name: "高级构建与发布规则" }));
  const region = await screen.findByRole("group", { name: "构建与发布" });

  expect(within(region).queryByText("疑似密钥检测范围")).toBeNull();
  expect(within(region).getByRole("switch", { name: "待审批的修订可以先构建" })).toBeVisible();
  expect(
    within(region).getByRole("switch", { name: "租户公用镜像必须设置验证项目" }),
  ).toBeVisible();

  await user.click(within(region).getByRole("switch", { name: "待审批的修订可以先构建" }));
  await user.click(within(region).getByRole("switch", { name: "租户公用镜像必须设置验证项目" }));
  await user.click(within(region).getByRole("button", { name: "不验证" }));
  expect(within(region).queryByRole("switch", { name: "租户公用镜像必须设置验证项目" })).toBeNull();

  const grace = within(region).getByLabelText("回退前等待（小时）");
  await user.clear(grace);
  await fillInput(user, grace, "49");
  expect(within(region).getByText("必须是 1–48 之间的整数")).toBeVisible();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();

  await user.click(within(region).getByRole("button", { name: "保留原版本" }));
  expect(within(region).queryByLabelText("回退前等待（小时）")).toBeNull();
  expect(screen.getByRole("button", { name: "保存" })).toBeEnabled();

  await user.click(within(region).getByRole("button", { name: "先构建，稍后升级" }));
  await user.click(within(region).getByRole("button", { name: "空闲时重启切换" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: {
        ...SCAN_BODY,
        build_before_approval: false,
        secret_scan_scope: "files_env_run",
        verification_mode: "never",
        require_tenant_image_verification: true,
        blocked_runtime_action: "stay",
        blocked_runtime_grace_hours: 24,
        upgrade_when_image_not_ready: "wait",
        revision_rollout: "when_idle",
      },
    }),
  );
});

it("hides build_before_approval when require_project_approval is off and shows restore warning only when secret_scan_scope is files_only", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(
    view({
      require_project_approval: false,
      secret_scan_scope: "files_only",
    }),
  );
  const save = vi.spyOn(api.tenants, "setImagePolicy").mockResolvedValue(view());
  setup();

  const region = await screen.findByRole("group", { name: "构建与发布" });
  expect(within(region).queryByRole("switch", { name: "待审批的修订可以先构建" })).toBeNull();
  expect(within(region).getByText(/当前仅检测文件内容/)).toBeVisible();

  await user.click(within(region).getByRole("button", { name: "文件、环境变量与构建命令" }));
  await user.click(screen.getByRole("button", { name: "保存" }));

  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: expect.objectContaining({
        require_project_approval: false,
        secret_scan_scope: "files_env_run",
      }),
    }),
  );
});

it("tightens switches to the platform limits raised after the tenant saved them", async () => {
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(
    view({
      verification_mode: "never",
      blocked_runtime_action: "stay",
      blocked_runtime_grace_hours: 72,
      switch_floor: {
        verification_min_mode: "every_build",
        allow_blocked_runtime_stay: false,
        blocked_runtime_max_grace_hours: 12,
      },
    }),
  );
  setup();
  expect(await screen.findByTestId("image-policy-clamped-notice")).toBeVisible();
  const region = await screen.findByRole("group", { name: "构建与发布" });
  expect(within(region).getByRole("button", { name: "不验证" })).toBeDisabled();
  expect(within(region).getByRole("button", { name: "每个修订的首个构建" })).toBeDisabled();
  expect(within(region).getByRole("button", { name: "每次构建" })).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  expect(within(region).queryByRole("button", { name: "保留原版本" })).toBeNull();
  expect(within(region).getByLabelText("回退前等待（小时）")).toHaveValue(12);
  expect(within(region).getByText("平台上限：12 小时")).toBeVisible();
  expect(screen.getByRole("button", { name: "保存" })).toBeEnabled();
});

it("is read-only for super admins when the platform restricts them", async () => {
  const user = userEvent.setup();
  const access: TenantAccess = {
    tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
    isSuperAdmin: true,
    tenantRole: null,
    viaPlatform: true,
    managedProjectIds: [],
  };
  mocks.access.mockReturnValue(access);
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(view());
  vi.spyOn(api.platform, "getImageBuildSettings").mockResolvedValue({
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
    super_admin_tenant_image_access: "read_only",
  });
  setup();
  expect(await screen.findByText("只读")).toBeVisible();
  expect(screen.getByRole("switch", { name: "项目自用镜像的修订需要审批" })).toHaveAttribute(
    "aria-disabled",
    "true",
  );
  await user.click(screen.getByRole("button", { name: "高级构建与发布规则" }));
  expect(screen.getByRole("switch", { name: "待审批的修订可以先构建" })).toHaveAttribute(
    "aria-disabled",
    "true",
  );
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
});

it("disables policy controls while platform image settings are pending or fail for viaPlatform super admins", async () => {
  const user = userEvent.setup();
  mocks.access.mockReturnValue({
    tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
    isSuperAdmin: true,
    tenantRole: null,
    viaPlatform: true,
    managedProjectIds: [],
  });
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(view());
  vi.spyOn(api.platform, "getImageBuildSettings").mockRejectedValue(new Error("offline"));
  setup();

  expect(await screen.findByRole("switch", { name: "项目自用镜像的修订需要审批" })).toHaveAttribute(
    "aria-disabled",
    "true",
  );
  await user.click(screen.getByRole("button", { name: "高级构建与发布规则" }));
  expect(screen.getByRole("switch", { name: "待审批的修订可以先构建" })).toHaveAttribute(
    "aria-disabled",
    "true",
  );
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  expect(screen.queryByText("只读")).toBeNull();
});

it("explains the super admin read-only rejection", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(view());
  vi.spyOn(api.tenants, "setImagePolicy").mockRejectedValue(
    new OpenGentApiError(403, "PERMISSION_DENIED", "x", { reason: "super_admin_read_only" }),
  );
  setup();
  await user.click(await screen.findByRole("button", { name: "高级构建与发布规则" }));
  await user.click(screen.getByRole("switch", { name: "待审批的修订可以先构建" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  expect(
    (await screen.findAllByText(/超级管理员在租户视图中只能查看，不能修改自定义镜像与镜像策略/))
      .length,
  ).toBeGreaterThan(0);
});
