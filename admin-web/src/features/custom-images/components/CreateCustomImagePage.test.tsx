import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import {
  type CustomImage,
  customImageQuery,
  type CustomImageSpec,
  revisionsQuery,
} from "~/features/custom-images/api";
import { CreateCustomImagePage } from "~/features/custom-images/components/CreateCustomImagePage";
import * as specFieldsMod from "~/features/custom-images/components/SpecFields";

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

function setup(props: { project?: string; preset?: string; from?: string } = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <CreateCustomImagePage
        tenant="acme"
        project={props.project}
        preset={props.preset}
        from={props.from}
      />
    </QueryClientProvider>,
  );
}

it("renders the Dockerfile preview while editing and creates a tenant image", async () => {
  const user = userEvent.setup();
  const create = vi.spyOn(api.customImages, "create").mockResolvedValue(IMAGE);
  setup();

  const preview = await screen.findByRole("region", { name: "Dockerfile" });
  expect(preview).toHaveTextContent("FROM base");

  await fillInput(user, screen.getByLabelText("名称"), "Java 21");
  expect(screen.getByLabelText("Key")).toHaveValue("java-21");
  await fillInput(user, screen.getByLabelText("系统包（apt）"), "postgresql-client");
  await user.click(screen.getByRole("button", { name: "添加变量" }));
  await fillInput(user, screen.getByLabelText("第 1 个变量的名称"), "PGCONNECT_TIMEOUT");
  await fillInput(user, screen.getByLabelText("第 1 个变量的值"), "10");
  await user.click(screen.getByRole("button", { name: "添加命令" }));
  await fillInput(user, screen.getByLabelText("第 1 条命令"), "echo ok");

  await waitFor(() =>
    expect(screen.getByRole("region", { name: "Dockerfile" })).toHaveTextContent(
      "RUN apt-get install -y 'postgresql-client'",
    ),
  );
  expect(screen.getByText("配方有效")).toBeVisible();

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
  await fillInput(user, screen.getByLabelText("名称"), "Bad");
  await user.clear(screen.getByLabelText("Key"));
  await fillInput(user, screen.getByLabelText("Key"), "Bad_Key");
  await fillInput(user, screen.getByLabelText("npm 包", { exact: false }), "pnpm");
  await user.click(screen.getByRole("button", { name: "创建" }));
  expect(await screen.findByText(/Key 只能包含小写字母/)).toBeVisible();
  expect(screen.getByText("需要 name@version 格式：pnpm")).toBeVisible();
  expect(create).not.toHaveBeenCalled();

  await fillInput(user, screen.getByLabelText("系统包（apt）"), "vim-bad");
  const violations = await screen.findByRole("list", { name: "不符合要求的内容" });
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
  await fillInput(user, screen.getByLabelText("名称"), "Web tools");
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
    await screen.findByText("配方不符合要求，请按下列位置修改。", { selector: "div" }),
  ).toBeVisible();
  expect(screen.getByText("files[0].path")).toBeVisible();
  expect(screen.getByText("protected path")).toBeVisible();
});

it("creates a spec v2 custom image when selecting specific Runtime providers", async () => {
  const user = userEvent.setup();
  const create = vi.spyOn(api.customImages, "create").mockResolvedValue(IMAGE);
  setup();

  await fillInput(user, screen.getByLabelText("名称"), "Runtime Codex");
  expect(screen.getByLabelText("Key")).toHaveValue("runtime-codex");
  await user.click(screen.getByRole("button", { name: "自定义选择" }));
  await user.click(screen.getByRole("button", { name: "清空选择" }));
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
  await fillInput(user, screen.getByLabelText("系统包（apt）"), "\ncurl");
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

  expect(await screen.findByText(/所选项目不可用或你无权管理/)).toBeVisible();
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
  await fillInput(user, screen.getByLabelText("名称"), "Draft Preserved");
  await fillInput(user, screen.getByLabelText("系统包（apt）"), "curl");

  getSettings.mockRejectedValueOnce(new Error("boom"));
  await client.refetchQueries();
  expect(await screen.findByText(/无法确认你是否有权编辑镜像/)).toBeVisible();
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

it("clones an existing template via ?from=, selects the cloned preset card, and prompts before overwriting edits", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.customImages, "get").mockResolvedValue({
    ...IMAGE,
    id: "cim_src",
    key: "ml-base",
    name: "ML Base",
    description: "Preloaded Python stack",
    latest_revision: 2,
    published_revision: 2,
  });
  vi.spyOn(api.customImages, "listRevisions").mockResolvedValue({
    items: [
      {
        id: "rev_1",
        revision: 1,
        approval_status: "approved",
        spec: { version: 1, apt: ["git"] },
        spec_hash: "h1",
        dockerfile: "FROM base",
        created_at: "2026-10-20T00:00:00Z",
      },
      {
        id: "rev_2",
        revision: 2,
        approval_status: "approved",
        spec: { version: 1, apt: ["git", "ripgrep"], pip: ["uv"] },
        spec_hash: "h2",
        dockerfile: "FROM base",
        created_at: "2026-10-21T00:00:00Z",
      },
    ],
  } as never);

  setup({ from: "cim_src" });
  expect(await screen.findByText(/已从镜像「ML Base」（r2）复制配方/)).toBeVisible();
  expect(screen.getByLabelText("名称")).toHaveValue("ML Base 副本");
  expect(screen.getByLabelText("Key")).toHaveValue("ml-base-copy");
  expect(screen.getByLabelText("说明")).toHaveValue("Preloaded Python stack");
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("git\nripgrep");
  expect(screen.getByLabelText("pip 包")).toHaveValue("uv");
  expect(screen.getByRole("radio", { name: /复制自「ML Base」/ })).toHaveAttribute(
    "aria-checked",
    "true",
  );

  await fillInput(user, screen.getByLabelText("系统包（apt）"), "\njq");
  await user.click(screen.getByRole("radio", { name: /空白配方/ }));
  const dlg = await screen.findByRole("alertdialog");
  expect(within(dlg).getByText("替换当前配方？")).toBeVisible();
  await user.click(within(dlg).getByRole("button", { name: "取消" }));
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("git\nripgrep\njq");
});

it("shows non-retryable copy without retry for 404, standalone 403, and mixed 500+403 clone errors", async () => {
  vi.spyOn(api.customImages, "get").mockRejectedValueOnce(
    new OpenGentApiError(404, "NOT_FOUND", "not found"),
  );
  vi.spyOn(api.customImages, "listRevisions").mockResolvedValueOnce({ items: [] } as never);

  const first = setup({ from: "cim_missing" });
  expect(
    await screen.findByText(
      "无法访问来源镜像。请确认镜像存在且你有权查看其修订，或从空白配方新建。",
    ),
  ).toBeVisible();
  expect(screen.queryByRole("button", { name: "重试" })).toBeNull();
  expect(screen.getByRole("link", { name: "从空白配方新建" })).toBeVisible();
  first.unmount();

  vi.spyOn(api.customImages, "get").mockResolvedValueOnce({
    ...IMAGE,
    id: "cim_denied_only",
  });
  vi.spyOn(api.customImages, "listRevisions").mockRejectedValueOnce(
    new OpenGentApiError(403, "PERMISSION_DENIED", "denied"),
  );

  const second = setup({ from: "cim_denied_only" });
  expect(
    await screen.findByText(
      "无法访问来源镜像。请确认镜像存在且你有权查看其修订，或从空白配方新建。",
    ),
  ).toBeVisible();
  expect(screen.queryByRole("button", { name: "重试" })).toBeNull();
  second.unmount();

  vi.spyOn(api.customImages, "get").mockRejectedValueOnce(
    new OpenGentApiError(500, "INTERNAL", "boom"),
  );
  vi.spyOn(api.customImages, "listRevisions").mockRejectedValueOnce(
    new OpenGentApiError(403, "PERMISSION_DENIED", "denied"),
  );

  setup({ from: "cim_forbidden" });
  expect(
    await screen.findByText(
      "无法访问来源镜像。请确认镜像存在且你有权查看其修订，或从空白配方新建。",
    ),
  ).toBeVisible();
  expect(screen.queryByRole("button", { name: "重试" })).toBeNull();
});

it("fetches fresh revision and permission state on clone entry even when detail cache holds older r2", async () => {
  const user = userEvent.setup();
  const cachedImage: CustomImage = {
    ...IMAGE,
    id: "cim_cached",
    key: "cached-base",
    name: "Cached Base",
    latest_revision: 2,
  };
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  client.setQueryData(customImageQuery("acme", "cim_cached").queryKey, cachedImage);
  client.setQueryData(revisionsQuery("acme", "cim_cached").queryKey, {
    items: [
      {
        custom_image_id: "cim_cached",
        revision: 2,
        approval_status: "approved",
        spec: { version: 1, apt: ["git"] },
        spec_hash: "h2",
        dockerfile: "FROM base",
        created_at: "2026-10-21T00:00:00Z",
      },
    ],
  } as never);

  const getImg = vi.spyOn(api.customImages, "get").mockResolvedValueOnce({
    ...cachedImage,
    latest_revision: 3,
  });
  const listRevs = vi.spyOn(api.customImages, "listRevisions").mockResolvedValueOnce({
    items: [
      {
        id: "rev_2",
        revision: 2,
        approval_status: "approved",
        spec: { version: 1, apt: ["git"] },
        spec_hash: "h2",
        dockerfile: "FROM base",
        created_at: "2026-10-21T00:00:00Z",
      },
      {
        id: "rev_3",
        revision: 3,
        approval_status: "approved",
        spec: { version: 1, apt: ["git", "htop"] },
        spec_hash: "h3",
        dockerfile: "FROM base",
        created_at: "2026-10-22T00:00:00Z",
      },
    ],
  } as never);

  const first = render(
    <QueryClientProvider client={client}>
      <CreateCustomImagePage tenant="acme" from="cim_cached" />
    </QueryClientProvider>,
  );
  expect(await screen.findByText(/已从镜像「Cached Base」（r3）复制配方/)).toBeVisible();
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("git\nhtop");
  expect(getImg).toHaveBeenCalledTimes(1);
  expect(listRevs).toHaveBeenCalledTimes(1);

  await user.click(screen.getByRole("radio", { name: /空白配方/ }));
  expect(screen.queryByText(/已从镜像「Cached Base」（r3）复制配方/)).toBeNull();
  await user.click(screen.getByRole("radio", { name: /复制自「Cached Base」/ }));
  expect(screen.getByText(/已从镜像「Cached Base」（r3）复制配方/)).toBeVisible();
  first.unmount();

  getImg.mockResolvedValueOnce(cachedImage);
  listRevs.mockRejectedValueOnce(new OpenGentApiError(403, "PERMISSION_DENIED", "revoked"));

  render(
    <QueryClientProvider client={client}>
      <CreateCustomImagePage tenant="acme" from="cim_cached" />
    </QueryClientProvider>,
  );
  expect(
    await screen.findByText(
      "无法访问来源镜像。请确认镜像存在且你有权查看其修订，或从空白配方新建。",
    ),
  ).toBeVisible();
  expect(screen.queryByRole("button", { name: "重试" })).toBeNull();
});

it("allows retrying transient clone load failures and recovers into the cloned form", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.customImages, "get").mockResolvedValue({
    ...IMAGE,
    id: "cim_retry",
    key: "retry-base",
    name: "Retry Base",
  });
  const listRevs = vi
    .spyOn(api.customImages, "listRevisions")
    .mockRejectedValueOnce(new OpenGentApiError(500, "INTERNAL", "temp error"))
    .mockResolvedValueOnce({
      items: [
        {
          id: "rev_1",
          revision: 1,
          approval_status: "approved",
          spec: { version: 1, apt: ["curl"] },
          spec_hash: "h1",
          dockerfile: "FROM base",
          created_at: "2026-10-20T00:00:00Z",
        },
      ],
    } as never);

  setup({ from: "cim_retry" });
  expect(await screen.findByText("无法加载来源镜像，请重试或从空白配方新建。")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "重试" }));
  expect(await screen.findByText(/已从镜像「Retry Base」（r1）复制配方/)).toBeVisible();
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("curl");
  expect(listRevs).toHaveBeenCalledTimes(2);
});

it("preserves cloned drafts and initial r2 baseline across background refetch failure and r3 revision bump", async () => {
  const user = userEvent.setup();
  const getImg = vi.spyOn(api.customImages, "get").mockResolvedValue({
    ...IMAGE,
    id: "cim_bg",
    key: "bg-base",
    name: "BG Base",
    latest_revision: 2,
  });
  const listRevs = vi.spyOn(api.customImages, "listRevisions").mockResolvedValue({
    items: [
      {
        id: "rev_2",
        revision: 2,
        approval_status: "approved",
        spec: { version: 1, apt: ["git"] },
        spec_hash: "h2",
        dockerfile: "FROM base",
        created_at: "2026-10-21T00:00:00Z",
      },
    ],
  } as never);

  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <CreateCustomImagePage tenant="acme" from="cim_bg" preset="python-uv" />
    </QueryClientProvider>,
  );

  expect(await screen.findByText(/已从镜像「BG Base」（r2）复制配方/)).toBeVisible();
  expect(screen.getByRole("radio", { name: /复制自「BG Base」/ })).toHaveAttribute(
    "aria-checked",
    "true",
  );

  await fillInput(user, screen.getByLabelText("系统包（apt）"), "\ncurl");

  getImg.mockRejectedValueOnce(new Error("network offline"));
  listRevs.mockRejectedValueOnce(new Error("network offline"));
  await client.refetchQueries();
  expect(screen.queryByText(/无法加载来源镜像/)).toBeNull();
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("git\ncurl");

  listRevs.mockResolvedValueOnce({
    items: [
      {
        id: "rev_2",
        revision: 2,
        approval_status: "approved",
        spec: { version: 1, apt: ["git"] },
        spec_hash: "h2",
        dockerfile: "FROM base",
        created_at: "2026-10-21T00:00:00Z",
      },
      {
        id: "rev_3",
        revision: 3,
        approval_status: "approved",
        spec: { version: 1, apt: ["git", "curl"] },
        spec_hash: "h3",
        dockerfile: "FROM base",
        created_at: "2026-10-22T00:00:00Z",
      },
    ],
  } as never);
  await client.refetchQueries();

  expect(screen.getByText(/已从镜像「BG Base」（r2）复制配方/)).toBeVisible();
  expect(screen.queryByText(/（r3）/)).toBeNull();

  await user.click(screen.getByRole("radio", { name: /空白配方/ }));
  const dlg = await screen.findByRole("alertdialog");
  expect(within(dlg).getByText("替换当前配方？")).toBeVisible();
  await user.click(within(dlg).getByRole("button", { name: "取消" }));
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("git\ncurl");
});

it("handles empty revisions, highest pending revision, and highest rejected revision when cloning", async () => {
  vi.spyOn(api.customImages, "get").mockResolvedValue({
    ...IMAGE,
    id: "cim_empty_rev",
    key: "empty-rev",
    name: "Empty Rev",
  });
  vi.spyOn(api.customImages, "listRevisions").mockResolvedValueOnce({ items: [] } as never);

  const first = setup({ from: "cim_empty_rev" });
  expect(await screen.findByText(/已从镜像「Empty Rev」复制基本信息/)).toBeVisible();
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("");
  first.unmount();

  vi.spyOn(api.customImages, "listRevisions").mockResolvedValueOnce({
    items: [
      {
        id: "rev_1",
        revision: 1,
        approval_status: "approved",
        spec: { version: 1, apt: ["git"] },
        spec_hash: "h1",
        dockerfile: "FROM base",
        created_at: "2026-10-20T00:00:00Z",
      },
      {
        id: "rev_2",
        revision: 2,
        approval_status: "pending",
        spec: { version: 1, apt: ["jq"] },
        spec_hash: "h2",
        dockerfile: "FROM base",
        created_at: "2026-10-21T00:00:00Z",
      },
    ],
  } as never);

  const second = setup({ from: "cim_empty_rev" });
  expect(await screen.findByText(/已从镜像「Empty Rev」（r2）复制配方/)).toBeVisible();
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("jq");
  second.unmount();

  vi.spyOn(api.customImages, "listRevisions").mockResolvedValueOnce({
    items: [
      {
        id: "rev_1",
        revision: 1,
        approval_status: "approved",
        spec: { version: 1, apt: ["git"] },
        spec_hash: "h1",
        dockerfile: "FROM base",
        created_at: "2026-10-20T00:00:00Z",
      },
      {
        id: "rev_2",
        revision: 2,
        approval_status: "pending",
        spec: { version: 1, apt: ["jq"] },
        spec_hash: "h2",
        dockerfile: "FROM base",
        created_at: "2026-10-21T00:00:00Z",
      },
      {
        id: "rev_3",
        revision: 3,
        approval_status: "rejected",
        spec: { version: 1, apt: ["ripgrep"] },
        spec_hash: "h3",
        dockerfile: "FROM base",
        created_at: "2026-10-22T00:00:00Z",
      },
    ],
  } as never);

  setup({ from: "cim_empty_rev" });
  expect(await screen.findByText(/已从镜像「Empty Rev」（r3）复制配方/)).toBeVisible();
  expect(screen.getByLabelText("系统包（apt）")).toHaveValue("ripgrep");
});

it("prompts before overwriting a partially filled env row when switching presets", async () => {
  const user = userEvent.setup();
  setup();

  await user.click(screen.getByRole("button", { name: "添加变量" }));
  await fillInput(user, screen.getByLabelText("第 1 个变量的值"), "manual-draft");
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

it("isolates spec typing inside LiveSpecPreview without re-rendering SpecFields on subsequent keystrokes", async () => {
  const specFieldsSpy = vi.spyOn(specFieldsMod, "SpecFields");
  setup();
  await screen.findByRole("region", { name: "Dockerfile" });

  const apt = screen.getByLabelText("系统包（apt）");
  fireEvent.change(apt, { target: { value: "g" } });
  specFieldsSpy.mockClear();

  for (const value of ["gi", "git", "git\nc", "git\ncu", "git\ncur", "git\ncurl"]) {
    fireEvent.change(apt, { target: { value } });
  }
  expect(specFieldsSpy).toHaveBeenCalledTimes(0);
});

it("defers tenantProjectsQuery while scope is tenant and loads projects once switched to project scope", async () => {
  const user = userEvent.setup();
  const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({
    items: [
      {
        id: "prj_1",
        slug: "alpha",
        name: "Alpha",
        description: "",
        status: "active",
        member_count: 1,
        instance_count: 0,
        created_at: "2026-10-20T00:00:00Z",
        updated_at: "2026-10-20T00:00:00Z",
      },
    ],
  } as never);
  setup();
  await screen.findByRole("region", { name: "Dockerfile" });
  expect(listProjects).not.toHaveBeenCalled();

  await user.click(screen.getByRole("button", { name: "项目自用" }));
  await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
});
