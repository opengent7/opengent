import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import type { CustomImage } from "~/features/custom-images/api";
import {
  TenantDefaultImageCard,
  tenantDefaultCandidates,
} from "~/features/custom-images/components/TenantDefaultImageCard";

const mocks = vi.hoisted(() => ({ access: vi.fn<() => TenantAccess | null>() }));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const NOW = "2026-10-23T08:00:00Z";

const image = (over: Partial<CustomImage>): CustomImage => ({
  id: "cim_1",
  key: "java-21",
  name: "Java 21",
  description: "",
  scope: "tenant",
  status: "active",
  published_revision: 1,
  latest_revision: 1,
  pending_revisions: 0,
  auto_rebuild: true,
  allowed_project_ids: [],
  verification: {},
  created_at: NOW,
  updated_at: NOW,
  ...over,
});

const IMAGES = [
  image({}),
  image({ id: "cim_limited", key: "go", name: "Go", allowed_project_ids: ["prj_1", "prj_2"] }),
  image({ id: "cim_draft", key: "draft", name: "Draft", published_revision: undefined }),
  image({ id: "cim_old", key: "old", name: "Old", status: "deprecated" }),
  image({ id: "cim_proj", key: "proj", name: "Proj", scope: "project", project_id: "prj_1" }),
];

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
  security_policy: {},
  created_at: NOW,
} as components["schemas"]["Tenant"];

function setup(tenant = TENANT, access: TenantAccess | null = null) {
  mocks.access.mockReturnValue(access);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <TenantDefaultImageCard tenant={tenant} />
    </QueryClientProvider>,
  );
}

afterEach(() => vi.restoreAllMocks());

it("offers only published, active tenant-wide images", () => {
  expect(tenantDefaultCandidates(IMAGES).map((x) => x.id)).toEqual(["cim_1", "cim_limited"]);
});

it("sets and clears the tenant default image", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.customImages, "list").mockResolvedValue({ items: IMAGES });
  const update = vi.spyOn(api.tenants, "update").mockResolvedValue(TENANT);
  setup();
  const select = await screen.findByRole("combobox", { name: "默认镜像" });
  expect(select).toHaveTextContent("平台标准镜像（不设置）");
  await user.click(select);
  expect(await screen.findByRole("option", { name: "Go（仅 2 个项目可用）" })).toBeVisible();
  expect(screen.queryByRole("option", { name: /Draft|Old|Proj/ })).not.toBeInTheDocument();
  await user.click(screen.getByRole("option", { name: "Java 21 (java-21)" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: { default_custom_image_id: "cim_1" },
    }),
  );
});

it("warns when the configured default was deprecated and can clear it", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.customImages, "list").mockResolvedValue({ items: IMAGES });
  const update = vi.spyOn(api.tenants, "update").mockResolvedValue(TENANT);
  setup({ ...TENANT, default_custom_image_id: "cim_old" });
  expect(await screen.findByText("配置的默认镜像已不可用")).toBeVisible();
  expect(screen.getByRole("combobox", { name: "默认镜像" })).toHaveTextContent("Old（不可用）");
  await user.click(screen.getByRole("combobox", { name: "默认镜像" }));
  await user.click(await screen.findByRole("option", { name: "平台标准镜像（不设置）" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: { default_custom_image_id: null },
    }),
  );
});

it("remains editable for super admin even when super-admin image read-only policy is active", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.customImages, "list").mockResolvedValue({ items: IMAGES });
  vi.spyOn(api.platform, "getImageBuildSettings").mockResolvedValue({
    super_admin_tenant_image_access: "read_only",
  } as never);
  const update = vi.spyOn(api.tenants, "update").mockResolvedValue(TENANT);
  setup(TENANT, {
    tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
    isSuperAdmin: true,
    tenantRole: null,
    viaPlatform: true,
    managedProjectIds: [],
  });
  const select = await screen.findByRole("combobox", { name: "默认镜像" });
  expect(select).toBeEnabled();
  await user.click(select);
  await user.click(await screen.findByRole("option", { name: "Java 21 (java-21)" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: { default_custom_image_id: "cim_1" },
    }),
  );
});
