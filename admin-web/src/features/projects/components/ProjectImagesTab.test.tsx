import { OpenGentApiError, type components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import type { CustomImage, ProjectImageList } from "~/features/custom-images/api";
import { ProjectImagesTab } from "~/features/projects/components/ProjectImagesTab";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
}));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const ACCESS: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "member",
  viaPlatform: false,
  managedProjectIds: ["prj_web"],
};

const NOW = "2026-10-23T08:00:00Z";
const PROJECT: components["schemas"]["Project"] = {
  id: "prj_web",
  slug: "web",
  name: "Web",
  description: "",
  status: "active",
  created_at: NOW,
  member_count: 1,
  instance_count: 0,
  member_image_choice: true,
};

const JAVA = {
  id: "cim_java",
  key: "java-21",
  name: "Java 21",
  description: "",
  scope: "tenant",
  published_revision: 3,
} as const;
const NODE = {
  id: "cim_node",
  key: "node-tools",
  name: "Node tools",
  description: "",
  scope: "project",
  published_revision: 1,
} as const;

function list(over: Partial<ProjectImageList> = {}): ProjectImageList {
  return {
    items: [JAVA, NODE],
    tenant_default_custom_image_id: "cim_java",
    effective_default: { custom_image_id: "cim_java", source: "tenant_default" },
    member_image_choice: true,
    can_choose: true,
    standard_image_choice: false,
    can_choose_standard: true,
    ...over,
  };
}

const OWN: CustomImage = {
  id: "cim_node",
  key: "node-tools",
  name: "Node tools",
  description: "",
  scope: "project",
  project_id: "prj_web",
  status: "active",
  published_revision: 1,
  latest_revision: 2,
  pending_revisions: 1,
  auto_rebuild: true,
  allowed_project_ids: [],
  verification: {},
  created_at: NOW,
  updated_at: NOW,
};

function setup(project = PROJECT) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ProjectImagesTab tenant="acme" project={project} />
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  mocks.access.mockReturnValue(ACCESS);
  vi.spyOn(api.customImages, "list").mockResolvedValue({ items: [OWN] });
});
afterEach(() => vi.restoreAllMocks());

it("shows the effective default and the available and project-own images", async () => {
  vi.spyOn(api.projects, "listImages").mockResolvedValue(list());
  setup();
  expect(await screen.findByText("新实例默认使用：Java 21")).toBeVisible();
  expect(screen.getByText("项目没有设置默认镜像，沿用租户默认镜像。")).toBeVisible();
  const available = screen.getByRole("region", { name: "可选的镜像" });
  const java = within(available).getByRole("row", { name: /Java 21/ });
  expect(java).toHaveTextContent("租户默认");
  expect(java).toHaveTextContent("已发布 r3");
  const own = screen.getByRole("region", { name: "项目自用镜像" });
  expect(await within(own).findByRole("row", { name: /Node tools/ })).toHaveTextContent(
    "1 个修订待审批",
  );
  expect(within(own).getByRole("link", { name: "新建项目自用镜像" })).toBeVisible();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
});

it("sets the project default and keeps member choice untouched", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.projects, "listImages").mockResolvedValue(list());
  const update = vi
    .spyOn(api.projects, "update")
    .mockResolvedValue({ ...PROJECT, default_custom_image_id: "cim_node" });
  setup();
  await user.click(await screen.findByRole("combobox", { name: "项目默认镜像" }));
  await user.click(await screen.findByRole("option", { name: "Node tools (node-tools)" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { project: "prj_web" },
      body: { default_custom_image_id: "cim_node" },
    }),
  );
});

it("only sends member choice when the configured default is no longer selectable", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.projects, "listImages").mockResolvedValue(
    list({
      project_default_custom_image_id: "cim_gone",
      effective_default: { custom_image_id: "cim_java", source: "tenant_default" },
    }),
  );
  const update = vi.spyOn(api.projects, "update").mockResolvedValue(PROJECT);
  setup({ ...PROJECT, default_custom_image_id: "cim_gone" });
  expect(await screen.findByText("配置的默认镜像已不可用")).toBeVisible();
  await user.click(screen.getByRole("switch", { name: "允许成员选择镜像" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { project: "prj_web" },
      body: { member_image_choice: false },
    }),
  );
});

it("only sends the standard image choice when it changes", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.projects, "listImages").mockResolvedValue(list());
  const update = vi
    .spyOn(api.projects, "update")
    .mockResolvedValue({ ...PROJECT, standard_image_choice: true });
  setup();
  const standard = await screen.findByRole("switch", { name: "允许成员选择平台标准镜像" });
  expect(standard).not.toBeChecked();
  expect(screen.queryByText(/需要同时允许成员选择镜像才生效/)).not.toBeInTheDocument();
  await user.click(standard);
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { project: "prj_web" },
      body: { standard_image_choice: true },
    }),
  );
});

it("explains that the standard image choice needs member choice and disables it until enabled", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.projects, "listImages").mockResolvedValue(
    list({ member_image_choice: false, standard_image_choice: true }),
  );
  setup({ ...PROJECT, member_image_choice: false, standard_image_choice: true });
  expect(await screen.findByText(/需要同时允许成员选择镜像才生效/)).toBeVisible();
  const standard = screen.getByRole("switch", { name: "允许成员选择平台标准镜像" });
  expect(standard).toHaveAttribute("aria-disabled", "true");
  await user.click(screen.getByRole("switch", { name: "允许成员选择镜像" }));
  expect(screen.queryByText(/需要同时允许成员选择镜像才生效/)).not.toBeInTheDocument();
  expect(standard).not.toHaveAttribute("aria-disabled", "true");
});

it("clears the default and explains why an image cannot be chosen", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.projects, "listImages").mockResolvedValue(
    list({
      project_default_custom_image_id: "cim_java",
      effective_default: { custom_image_id: "cim_java", source: "project_default" },
    }),
  );
  const update = vi
    .spyOn(api.projects, "update")
    .mockRejectedValueOnce(
      new OpenGentApiError(400, "INVALID_ARGUMENT", "x", { reason: "deprecated" }),
    );
  setup({ ...PROJECT, default_custom_image_id: "cim_java" });
  await user.click(await screen.findByRole("combobox", { name: "项目默认镜像" }));
  await user.click(await screen.findByRole("option", { name: "不设置（沿用租户默认）" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { project: "prj_web" },
      body: { default_custom_image_id: null },
    }),
  );
  expect((await screen.findAllByText("该镜像已弃用，不能设为默认镜像。")).length).toBeGreaterThan(
    0,
  );
});

it("is read-only for callers who cannot manage the project", async () => {
  mocks.access.mockReturnValue({ ...ACCESS, managedProjectIds: [] });
  vi.spyOn(api.projects, "listImages").mockResolvedValue(list({ items: [] }));
  setup();
  expect(await screen.findByText("本项目还没有可选的自定义镜像")).toBeVisible();
  expect(screen.queryByRole("button", { name: "保存" })).not.toBeInTheDocument();
  expect(screen.queryByRole("link", { name: "新建项目自用镜像" })).not.toBeInTheDocument();
  for (const name of ["允许成员选择镜像", "允许成员选择平台标准镜像"]) {
    expect(screen.getByRole("switch", { name })).toHaveAttribute("aria-disabled", "true");
  }
});
