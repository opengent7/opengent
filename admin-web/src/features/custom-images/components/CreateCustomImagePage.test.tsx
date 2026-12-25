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

function setup(project?: string) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <CreateCustomImagePage tenant="acme" project={project} />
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
  setup("prj_1");
  expect(screen.getByRole("button", { name: "租户公用" })).toHaveAttribute("aria-disabled", "true");
  await user.type(screen.getByLabelText("名称"), "Web tools");
  expect(screen.getByLabelText("Key")).toHaveValue("web-tools");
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
