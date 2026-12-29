import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import type { CustomImage, CustomImageSpec } from "~/features/custom-images/api";
import { CreateCustomImagePage } from "~/features/custom-images/components/CreateCustomImagePage";

const mocks = vi.hoisted(() => ({ access: vi.fn(), navigate: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  defaultParseSearch: () => ({}),
  useNavigate: () => mocks.navigate,
  useBlocker: () => ({ status: "idle" }),
}));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const ACCESS: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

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
  created_at: "2026-10-23T08:00:00Z",
  updated_at: "2026-10-23T08:00:00Z",
};

function renderDockerfile(spec: CustomImageSpec): string {
  const apt = spec.apt?.map((p) => `'${p}'`).join(" ");
  return ["FROM base", "USER root", ...(apt ? [`RUN apt-get install -y ${apt}`] : [])].join("\n");
}

beforeEach(() => {
  mocks.access.mockReturnValue(ACCESS);
  mocks.navigate.mockReset();
  vi.spyOn(api.projects, "list").mockResolvedValue({
    items: [
      {
        id: "prj_1",
        slug: "web",
        name: "Web",
        description: "",
        status: "active",
        created_at: "2026-10-01T00:00:00Z",
        member_count: 1,
        instance_count: 0,
      },
    ],
  } as never);
  vi.spyOn(api.runtimes, "list").mockResolvedValue({
    items: [{ id: "rtv_1", version: "2.4.0", status: "published", is_default: true }],
  } as never);
  vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue({
    effective: { block_severity: "HIGH", block_unfixed: false, allow_waiver: true },
  } as never);
  vi.spyOn(api.customImages, "renderSpec").mockImplementation(async ({ body }) => {
    const bad = body.spec.apt?.includes("vim-bad") ?? false;
    return {
      valid: !bad,
      violations: bad ? [{ field: "apt[0]", message: "package not allowed" }] : [],
      dockerfile: bad ? "" : renderDockerfile(body.spec),
      profile_script: "",
      spec_hash: "abc123",
    };
  });
});

afterEach(() => vi.restoreAllMocks());

function setup(props: { project?: string; preset?: string } = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <CreateCustomImagePage tenant="acme" project={props.project} preset={props.preset} />
    </QueryClientProvider>,
  );
}

it("renders the Dockerfile preview while editing and creates a tenant image", async () => {
  const user = userEvent.setup();
  const create = vi.spyOn(api.customImages, "create").mockResolvedValue(IMAGE);
  setup();

  const preview = await screen.findByRole("region", { name: "Dockerfile" });
  expect(preview).toHaveTextContent("FROM base");

  await user.type(screen.getByLabelText("名称"), "Java 21");
  expect(screen.getByLabelText("Key")).toHaveValue("java-21");
  await user.type(screen.getByLabelText("系统包（apt）"), "postgresql-client");
  await user.click(screen.getByRole("button", { name: "添加变量" }));
  await user.type(screen.getByLabelText("第 1 个变量的名称"), "PGCONNECT_TIMEOUT");
  await user.type(screen.getByLabelText("第 1 个变量的值"), "10");
  await user.click(screen.getByRole("button", { name: "添加命令" }));
  await user.type(screen.getByLabelText("第 1 条命令"), "echo ok");

  await waitFor(() =>
    expect(screen.getByRole("region", { name: "Dockerfile" })).toHaveTextContent(
      "RUN apt-get install -y 'postgresql-client'",
    ),
  );
  expect(screen.getByText("规范有效")).toBeVisible();

  await user.click(screen.getByRole("button", { name: "创建" }));
  await waitFor(() =>
    expect(create).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: {
        key: "java-21",
        name: "Java 21",
        description: "",
        auto_rebuild: true,
        allowed_project_ids: [],
        spec: {
          version: 1,
          apt: ["postgresql-client"],
          env: { PGCONNECT_TIMEOUT: "10" },
          run: ["echo ok"],
        },
      },
    }),
  );
  expect(mocks.navigate).toHaveBeenCalledWith({
    to: "/t/$tenantSlug/config/custom-images/$imageId",
    params: { tenantSlug: "acme", imageId: "cim_1" },
    ignoreBlocker: true,
  });
});

it("blocks invalid input on the client and lists server violations in the preview", async () => {
  const user = userEvent.setup();
  const create = vi.spyOn(api.customImages, "create");
  setup();
  await user.type(screen.getByLabelText("名称"), "Bad");
  await user.clear(screen.getByLabelText("Key"));
  await user.type(screen.getByLabelText("Key"), "Bad_Key");
  await user.type(screen.getByLabelText("npm 包", { exact: false }), "pnpm");
  await user.click(screen.getByRole("button", { name: "创建" }));
  expect(await screen.findByText(/Key 只能包含小写字母/)).toBeVisible();
  expect(screen.getByText("需要 name@version 格式：pnpm")).toBeVisible();
  expect(create).not.toHaveBeenCalled();

  await user.type(screen.getByLabelText("系统包（apt）"), "vim-bad");
  const violations = await screen.findByRole("list", { name: "违规项" });
  expect(within(violations).getByText("apt[0]")).toBeVisible();
  expect(within(violations).getByText("package not allowed")).toBeVisible();
});

it("creates a project image for a project admin and shows IMAGE_SPEC_INVALID details", async () => {
  const user = userEvent.setup();
  mocks.access.mockReturnValue({ ...ACCESS, tenantRole: "member", managedProjectIds: ["prj_1"] });
  const create = vi.spyOn(api.customImages, "create").mockRejectedValueOnce(
    new OpenGentApiError(400, "IMAGE_SPEC_INVALID", "invalid", {
      violations: [{ field: "files[0].path", message: "protected path" }],
    }),
  );
  setup({ project: "prj_1" });
  expect(screen.getByRole("button", { name: "租户公用" })).toHaveAttribute("aria-disabled", "true");
  await user.type(screen.getByLabelText("名称"), "Web tools");
  expect(screen.getByLabelText("Key")).toHaveValue("web-tools");
  await waitFor(() => expect(screen.getByRole("button", { name: "创建" })).toBeEnabled());
  await user.click(screen.getByRole("button", { name: "创建" }));
  await waitFor(() =>
    expect(create).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: expect.objectContaining({ project_id: "prj_1", spec: { version: 1 } }),
    }),
  );
  expect(
    await screen.findByText("规范不符合要求，请按下列位置修改。", { selector: "div" }),
  ).toBeVisible();
  expect(screen.getByText("files[0].path")).toBeVisible();
  expect(screen.getByText("protected path")).toBeVisible();
});

it("creates a spec v2 custom image when selecting specific Runtime providers", async () => {
  const user = userEvent.setup();
  const create = vi.spyOn(api.customImages, "create").mockResolvedValue(IMAGE);
  setup();

  await user.type(screen.getByLabelText("名称"), "Runtime Codex");
  expect(screen.getByLabelText("Key")).toHaveValue("runtime-codex");
  await user.click(screen.getByRole("button", { name: "自定义勾选" }));
  await user.click(screen.getByRole("button", { name: "清空（0 Provider 最小底座）" }));
  await user.click(screen.getByRole("checkbox", { name: /Codex/ }));
  await user.click(screen.getByRole("button", { name: "创建" }));

  await waitFor(() =>
    expect(create).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: expect.objectContaining({
        key: "runtime-codex",
        spec: { version: 2, providers: ["codex"] },
      }),
    }),
  );
});

it("pre-fills recipe fields when a starter preset is selected, clears auto metadata on blank, and confirms before overwriting manual edits", async () => {
  const user = userEvent.setup();
  setup();

  await user.click(await screen.findByRole("radio", { name: /Python 与 uv/ }));
  expect(screen.getByLabelText("名称")).toHaveValue("Python 与 uv");
  expect(screen.getByLabelText("Key")).toHaveValue("python-uv");
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("python3-venv");
  expect(screen.getByLabelText("pip 包")).toHaveValue("uv\nhttpx\npytest");

  await user.click(screen.getByRole("radio", { name: /空白配方/ }));
  expect(screen.getByLabelText("名称")).toHaveValue("");
  expect(screen.getByLabelText("Key")).toHaveValue("");
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("");

  await user.click(screen.getByRole("radio", { name: /Python 与 uv/ }));
  await user.type(screen.getByLabelText("系统包（apt）"), "\ncurl");
  await user.click(screen.getByRole("radio", { name: /Python 与 uv/ }));
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("python3-venv\ncurl");

  await user.click(screen.getByRole("radio", { name: /Go 工具链/ }));
  const confirmDialog = await screen.findByRole("alertdialog");
  expect(within(confirmDialog).getByText("替换当前配方？")).toBeVisible();

  await user.click(within(confirmDialog).getByRole("button", { name: "取消" }));
  expect(screen.getByRole("radio", { name: /Python 与 uv/ })).toHaveAttribute(
    "aria-checked",
    "true",
  );
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("python3-venv\ncurl");

  await user.click(screen.getByRole("radio", { name: /Go 工具链/ }));
  const confirmDialog2 = await screen.findByRole("alertdialog");
  await user.click(within(confirmDialog2).getByRole("button", { name: "替换配方" }));
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("golang-go\nmake\njq\nripgrep");
  expect(screen.getByLabelText("Key")).toHaveValue("go-tools");
});

it("selects blank preset when ?preset=standard and resets form when same-route preset prop changes", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const { rerender } = render(
    <QueryClientProvider client={client}>
      <CreateCustomImagePage tenant="acme" preset="standard" />
    </QueryClientProvider>,
  );
  expect(screen.getByRole("radio", { name: /空白配方/ })).toHaveAttribute("aria-checked", "true");

  rerender(
    <QueryClientProvider client={client}>
      <CreateCustomImagePage tenant="acme" preset="python-uv" />
    </QueryClientProvider>,
  );
  expect(screen.getByRole("radio", { name: /Python 与 uv/ })).toHaveAttribute(
    "aria-checked",
    "true",
  );
  expect(screen.getByLabelText("Key")).toHaveValue("python-uv");

  rerender(
    <QueryClientProvider client={client}>
      <CreateCustomImagePage tenant="acme" preset="go-tools" />
    </QueryClientProvider>,
  );
  expect(screen.getByRole("radio", { name: /Go 工具链/ })).toHaveAttribute("aria-checked", "true");
  expect(screen.getByLabelText("Key")).toHaveValue("go-tools");
});

it("blocks submission when URL project is outside current manageable active projects", async () => {
  const create = vi.spyOn(api.customImages, "create");
  mocks.access.mockReturnValue({ ...ACCESS, tenantRole: "member", managedProjectIds: ["prj_1"] });
  setup({ project: "prj_unmanaged" });

  expect(await screen.findByText(/所选项目不可用或无权管理/)).toBeVisible();
  expect(screen.getByRole("button", { name: "创建" })).toBeDisabled();
  expect(create).not.toHaveBeenCalled();
});

it("fails closed while platform write access is pending or fails for viaPlatform super admin, and preserves in-progress drafts across transient access refetch errors", async () => {
  const user = userEvent.setup();
  mocks.access.mockReturnValue({
    ...ACCESS,
    isSuperAdmin: true,
    tenantRole: null,
    viaPlatform: true,
  });
  const getSettings = vi.spyOn(api.platform, "getImageBuildSettings").mockResolvedValueOnce({
    super_admin_tenant_image_access: "full",
  } as never);

  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <CreateCustomImagePage tenant="acme" />
    </QueryClientProvider>,
  );

  await waitFor(() => expect(screen.getByRole("button", { name: "创建" })).toBeEnabled());
  await user.type(screen.getByLabelText("名称"), "Draft Preserved");
  await user.type(screen.getByLabelText("系统包（apt）"), "curl");

  getSettings.mockRejectedValueOnce(new Error("boom"));
  await client.refetchQueries();
  expect(await screen.findByText(/无法验证平台镜像写入权限/)).toBeVisible();
  expect(screen.getByRole("button", { name: "创建" })).toBeDisabled();
  expect(screen.getByLabelText("名称")).toHaveValue("Draft Preserved");
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("curl");

  getSettings.mockResolvedValueOnce({
    super_admin_tenant_image_access: "full",
  } as never);
  await user.click(screen.getByRole("button", { name: "重试" }));
  await waitFor(() => expect(screen.getByRole("button", { name: "创建" })).toBeEnabled());
  expect(screen.getByLabelText("名称")).toHaveValue("Draft Preserved");
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("curl");
});

it("allows switching to project scope immediately after async viaPlatform access resolves to full", async () => {
  const user = userEvent.setup();
  mocks.access.mockReturnValue({
    ...ACCESS,
    isSuperAdmin: true,
    tenantRole: null,
    viaPlatform: true,
  });
  let resolveSettings!: (v: unknown) => void;
  vi.spyOn(api.platform, "getImageBuildSettings").mockImplementation(
    () => new Promise((r) => (resolveSettings = r)) as never,
  );
  setup();

  expect(screen.getByRole("button", { name: "租户公用" })).toHaveAttribute("aria-disabled", "true");
  resolveSettings({ super_admin_tenant_image_access: "full" });
  await waitFor(() =>
    expect(screen.getByRole("button", { name: "租户公用" })).toHaveAttribute(
      "aria-pressed",
      "true",
    ),
  );

  await user.click(screen.getByRole("button", { name: "项目自用" }));
  await waitFor(() =>
    expect(screen.getByRole("button", { name: "项目自用" })).toHaveAttribute(
      "aria-pressed",
      "true",
    ),
  );
  expect(screen.getByRole("combobox", { name: "项目" })).toBeVisible();
});

it("prompts before overwriting a partially filled env row when switching presets", async () => {
  const user = userEvent.setup();
  setup();

  await user.click(screen.getByRole("button", { name: "添加变量" }));
  await user.type(screen.getByLabelText("第 1 个变量的值"), "manual-draft");
  await user.click(screen.getByRole("radio", { name: /Python 与 uv/ }));

  const confirmDialog = await screen.findByRole("alertdialog");
  expect(within(confirmDialog).getByText("替换当前配方？")).toBeVisible();
  await user.click(within(confirmDialog).getByRole("button", { name: "取消" }));
  expect(screen.getByLabelText("第 1 个变量的值")).toHaveValue("manual-draft");
});

it("distinguishes loading, permission denied, and load error in BuildCapabilitiesCard", async () => {
  vi.spyOn(api.runtimes, "list").mockRejectedValueOnce(
    new OpenGentApiError(403, "PERMISSION_DENIED", "denied"),
  );
  setup();
  expect(await screen.findByText("无权限读取")).toBeVisible();

  vi.spyOn(api.runtimes, "list").mockRejectedValueOnce(new Error("timeout"));
  setup();
  expect(await screen.findByText("加载失败")).toBeVisible();
});
