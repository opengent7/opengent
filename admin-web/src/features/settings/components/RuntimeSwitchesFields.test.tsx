import { fillInput } from "~/test/render";
import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  galleryURLValid,
  switchesDirty,
  withSwitchDefaults,
} from "~/features/settings/components/RuntimeSwitchesFields";
import { SecurityCard } from "~/features/settings/components/SecurityCard";

const TENANT = {
  id: "tnt_acme",
  slug: "acme",
  name: "Acme",
  status: "active",
  plan_id: "pln_default",
  default_locale: "zh-CN",
  default_timezone: "UTC",
  quota_overrides: {},
  quotas: {},
  branding: {},
  security_policy: { min_sandbox_level: "standard", allow_member_capabilities: true },
  created_at: "2026-10-24T08:00:00Z",
} as components["schemas"]["Tenant"];

afterEach(() => vi.restoreAllMocks());

function setup(tenant = TENANT) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const root = createRootRoute({
    component: () => (
      <QueryClientProvider client={client}>
        <SecurityCard tenant={tenant} />
      </QueryClientProvider>
    ),
  });
  const gw = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/config/model-gateway",
  });
  const router = createRouter({
    routeTree: root.addChildren([gw]),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  render(<RouterProvider router={router} />);
}

it("fills defaults, compares and validates the switches", () => {
  expect(withSwitchDefaults({})).toEqual({
    ide_terminal_env: "proxy_only",
    ide_extension_marketplace: "default",
    ide_extension_gallery_url: "",
    rebuild_snapshot_fallback: "auto_restore_latest",
    model_gateway_unrouted_keys: "allow_member_keys",
  });
  expect(switchesDirty({}, { ide_terminal_env: "proxy_only" })).toBe(false);
  expect(switchesDirty({}, { model_gateway_unrouted_keys: "block_all" })).toBe(true);
  expect(galleryURLValid({ ide_extension_marketplace: "custom" })).toBe(false);
  expect(
    galleryURLValid({
      ide_extension_marketplace: "custom",
      ide_extension_gallery_url: "http://vsx.example.com",
    }),
  ).toBe(false);
  expect(
    galleryURLValid({
      ide_extension_marketplace: "custom",
      ide_extension_gallery_url: "https://vsx.example.com/?a=1",
    }),
  ).toBe(false);
  expect(
    galleryURLValid({
      ide_extension_marketplace: "custom",
      ide_extension_gallery_url: "https://vsx.example.com",
    }),
  ).toBe(true);
  expect(galleryURLValid({ ide_extension_marketplace: "disabled" })).toBe(true);
});

it("tucks runtime switches inside advanced section, guards gallery URL error until blur/typing, and saves", async () => {
  const user = userEvent.setup();
  const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue(TENANT);
  setup();

  const advanced = await screen.findByTestId("security-advanced-section");
  expect(screen.queryByRole("combobox", { name: "IDE 终端的环境变量" })).toBeNull();
  await user.click(advanced.querySelector("button")!);

  expect(screen.getByRole("combobox", { name: "IDE 终端的环境变量" })).toHaveTextContent(
    "只带代理设置（默认）",
  );
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();

  await user.click(screen.getByRole("combobox", { name: "IDE 扩展市场" }));
  await user.click(await screen.findByRole("option", { name: "自定义市场" }));
  const url = screen.getByLabelText("市场地址");
  expect(screen.queryByText("请输入不带查询参数与片段的 https 地址。")).toBeNull();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();

  await user.click(url);
  await user.tab();
  expect(screen.getByText("请输入不带查询参数与片段的 https 地址。")).toBeVisible();

  await fillInput(user, url, "https://vsx.example.com");

  await user.click(screen.getByRole("combobox", { name: "失败的沙箱重建前做不出快照时" }));
  await user.click(await screen.findByRole("option", { name: "需要成员确认" }));
  expect(screen.queryByRole("combobox", { name: "没有路由组的协议" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: expect.objectContaining({
        ide_terminal_env: "proxy_only",
        ide_extension_marketplace: "custom",
        ide_extension_gallery_url: "https://vsx.example.com",
        rebuild_snapshot_fallback: "require_confirmation",
      }),
    }),
  );
});
