import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import type { CustomImage } from "~/features/custom-images/api";
import { CustomImageDetailPage } from "~/features/custom-images/components/CustomImageDetailPage";
import { i18n } from "~/i18n";

const mocks = vi.hoisted(() => ({ access: vi.fn(), navigate: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({
    children,
    to,
    search,
  }: {
    children?: ReactNode;
    to?: string;
    search?: Record<string, unknown>;
  }) => (
    <a href={to ?? "/"} data-search={search ? JSON.stringify(search) : undefined}>
      {children}
    </a>
  ),
  useNavigate: () => mocks.navigate,
  useBlocker: () => ({ status: "idle" }),
}));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const ADMIN: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const PUBLISHED_IMAGE: CustomImage = {
  id: "cim_1",
  key: "py-data",
  name: "Py Data",
  description: "Python image",
  scope: "project",
  project_id: "prj_1",
  status: "active",
  latest_revision: 2,
  published_revision: 2,
  pending_revisions: 0,
  auto_rebuild: true,
  allowed_project_ids: [],
  verification: {},
  created_at: "2026-10-20T00:00:00Z",
  updated_at: "2026-10-20T00:00:00Z",
};

beforeEach(() => {
  mocks.access.mockReturnValue(ADMIN);
  vi.spyOn(api.projects, "list").mockResolvedValue({
    items: [{ id: "prj_1", name: "Data", slug: "data", status: "active" }],
  } as never);
  vi.spyOn(api.customImages, "listRevisions").mockResolvedValue({
    items: [
      {
        id: "rev_2",
        revision: 2,
        approval_status: "approved",
        spec: { version: 1, apt: ["git"] },
        spec_hash: "abc",
        dockerfile: "FROM base",
        created_at: "2026-10-20T00:00:00Z",
      },
    ],
  } as never);
  vi.spyOn(api.customImages, "listBuilds").mockResolvedValue({ items: [] } as never);
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

function setup(image: CustomImage = PUBLISHED_IMAGE) {
  vi.spyOn(api.customImages, "get").mockResolvedValue(image);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <CustomImageDetailPage tenant="acme" imageId={image.id} tab="spec" onTabChange={vi.fn()} />
    </QueryClientProvider>,
  );
}

describe("CustomImageDetailPage launch and duplicate actions", () => {
  it("shows Create instance and Duplicate deep-links with project context for published active images", async () => {
    setup();
    const launch = await screen.findByRole("link", { name: "创建实例" });
    expect(JSON.parse(launch.getAttribute("data-search") ?? "{}")).toEqual({
      create: true,
      template: "cim_1",
      project: "prj_1",
    });

    const duplicate = screen.getByRole("link", { name: "复制为新镜像" });
    expect(JSON.parse(duplicate.getAttribute("data-search") ?? "{}")).toEqual({
      from: "cim_1",
      project: "prj_1",
    });
  });

  it("hides Create instance for unpublished templates while keeping Duplicate", async () => {
    setup({ ...PUBLISHED_IMAGE, published_revision: undefined });
    await screen.findByRole("heading", { name: "Py Data" });
    expect(screen.queryByRole("link", { name: "创建实例" })).toBeNull();
    expect(screen.getByRole("link", { name: "复制为新镜像" })).toBeVisible();
  });

  it("hides Create instance for deprecated templates while keeping Duplicate", async () => {
    setup({ ...PUBLISHED_IMAGE, status: "deprecated", published_revision: 2 });
    await screen.findByRole("heading", { name: "Py Data" });
    expect(screen.queryByRole("link", { name: "创建实例" })).toBeNull();
    expect(screen.getByRole("link", { name: "复制为新镜像" })).toBeVisible();
  });

  it("gates Duplicate on source revision readability for cross-project admins", async () => {
    mocks.access.mockReturnValue({
      ...ADMIN,
      tenantRole: "member",
      managedProjectIds: ["prj_a"],
    });
    setup({ ...PUBLISHED_IMAGE, id: "cim_b", project_id: "prj_b" });
    await screen.findByRole("heading", { name: "Py Data" });
    expect(screen.queryByRole("link", { name: "复制为新镜像" })).toBeNull();
  });

  it("hides Duplicate for tenant images outside a project admin's allowed_project_ids and shows it when shared", async () => {
    mocks.access.mockReturnValue({
      ...ADMIN,
      tenantRole: "member",
      managedProjectIds: ["prj_a"],
    });
    const restricted: CustomImage = {
      ...PUBLISHED_IMAGE,
      id: "cim_t_restricted",
      scope: "tenant",
      project_id: undefined,
      allowed_project_ids: ["prj_b"],
    };
    setup(restricted);
    await screen.findByRole("heading", { name: "Py Data" });
    expect(screen.queryByRole("link", { name: "复制为新镜像" })).toBeNull();

    const shared: CustomImage = {
      ...restricted,
      id: "cim_t_shared",
      name: "Shared Tenant Base",
      allowed_project_ids: ["prj_a"],
    };
    setup(shared);
    await screen.findByRole("heading", { name: "Shared Tenant Base" });
    const duplicate = screen.getByRole("link", { name: "复制为新镜像" });
    expect(JSON.parse(duplicate.getAttribute("data-search") ?? "{}")).toEqual({
      from: "cim_t_shared",
    });
  });

  it("hides Duplicate for viaPlatform read-only super admins while keeping Create instance", async () => {
    mocks.access.mockReturnValue({
      ...ADMIN,
      isSuperAdmin: true,
      tenantRole: null,
      viaPlatform: true,
    });
    vi.spyOn(api.platform, "getImageBuildSettings").mockResolvedValue({
      super_admin_tenant_image_access: "read_only",
    } as never);
    setup();
    expect(await screen.findByRole("link", { name: "创建实例" })).toBeVisible();
    expect(screen.queryByRole("link", { name: "复制为新镜像" })).toBeNull();
  });

  it("skips eager recent-builds and revisions queries on settings/spec when latest revision is already published, and polls only on builds tab", async () => {
    await Promise.all([
      import("./ImageSettingsCard"),
      import("./RevisionsTab"),
      import("./BuildsTab"),
    ]);
    vi.useFakeTimers();
    vi.spyOn(api.customImages, "get").mockResolvedValue(PUBLISHED_IMAGE);
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.projects, "listMembers").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    const listRevisions = vi.spyOn(api.customImages, "listRevisions").mockResolvedValue({
      items: [
        {
          id: "rev_2",
          revision: 2,
          approval_status: "approved",
          spec: { version: 1, apt: ["git"] },
          spec_hash: "abc",
          dockerfile: "FROM base",
          created_at: "2026-10-20T00:00:00Z",
        },
      ],
    } as never);
    const listBuilds = vi.spyOn(api.customImages, "listBuilds").mockResolvedValue({
      items: [
        {
          id: "cib_live",
          custom_image_id: PUBLISHED_IMAGE.id,
          revision: 2,
          runtime_version_id: "rtv_1",
          base_image_ref: "reg/rt:1",
          platform: "linux/amd64",
          trigger: "manual",
          status: "building",
          error_code: "",
          error: "",
          image_ref: "",
          added_bytes: 0,
          log_bytes: 0,
          scan_status: "pending",
          verification_status: "pending",
          scan_summary: {},
          stripped_files: [],
          log_truncated: false,
          created_by: "usr_1",
          created_at: "2026-10-20T00:00:00Z",
          updated_at: "2026-10-20T00:00:00Z",
        },
      ],
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { rerender, unmount } = render(
      <QueryClientProvider client={client}>
        <CustomImageDetailPage
          tenant="acme"
          imageId={PUBLISHED_IMAGE.id}
          tab="settings"
          onTabChange={vi.fn()}
        />
      </QueryClientProvider>,
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(listBuilds).toHaveBeenCalledTimes(0);
    expect(listRevisions).toHaveBeenCalledTimes(0);

    rerender(
      <QueryClientProvider client={client}>
        <CustomImageDetailPage
          tenant="acme"
          imageId={PUBLISHED_IMAGE.id}
          tab="spec"
          onTabChange={vi.fn()}
        />
      </QueryClientProvider>,
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_000);
    });
    expect(listBuilds).toHaveBeenCalledTimes(0);

    rerender(
      <QueryClientProvider client={client}>
        <CustomImageDetailPage
          tenant="acme"
          imageId={PUBLISHED_IMAGE.id}
          tab="revisions"
          onTabChange={vi.fn()}
        />
      </QueryClientProvider>,
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(100);
    });
    const countOnRevisions = listBuilds.mock.calls.length;
    expect(countOnRevisions).toBe(1);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_000);
    });
    expect(listBuilds).toHaveBeenCalledTimes(countOnRevisions);

    rerender(
      <QueryClientProvider client={client}>
        <CustomImageDetailPage
          tenant="acme"
          imageId={PUBLISHED_IMAGE.id}
          tab="builds"
          onTabChange={vi.fn()}
        />
      </QueryClientProvider>,
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(6_500);
    });
    expect(listBuilds.mock.calls.length).toBeGreaterThanOrEqual(3);

    const countBeforeLeaving = listBuilds.mock.calls.length;
    rerender(
      <QueryClientProvider client={client}>
        <CustomImageDetailPage
          tenant="acme"
          imageId={PUBLISHED_IMAGE.id}
          tab="settings"
          onTabChange={vi.fn()}
        />
      </QueryClientProvider>,
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_000);
    });
    expect(listBuilds).toHaveBeenCalledTimes(countBeforeLeaving);

    unmount();
    client.clear();
  });

  it("stops 3s recent-builds polling off-tab when probing an unpublished newer revision in ImageHeader", async () => {
    vi.useFakeTimers();
    const unpublishedNewer: CustomImage = { ...PUBLISHED_IMAGE, published_revision: 1 };
    vi.spyOn(api.customImages, "get").mockResolvedValue(unpublishedNewer);
    const listBuilds = vi.spyOn(api.customImages, "listBuilds").mockResolvedValue({
      items: [
        {
          id: "cib_live",
          custom_image_id: unpublishedNewer.id,
          revision: 2,
          runtime_version_id: "rtv_1",
          base_image_ref: "reg/rt:1",
          platform: "linux/amd64",
          trigger: "manual",
          status: "building",
          error_code: "",
          error: "",
          image_ref: "",
          added_bytes: 0,
          log_bytes: 0,
          scan_status: "pending",
          verification_status: "pending",
          scan_summary: {},
          stripped_files: [],
          log_truncated: false,
          created_by: "usr_1",
          created_at: "2026-10-20T00:00:00Z",
          updated_at: "2026-10-20T00:00:00Z",
        },
      ],
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { unmount } = render(
      <QueryClientProvider client={client}>
        <CustomImageDetailPage
          tenant="acme"
          imageId={unpublishedNewer.id}
          tab="spec"
          onTabChange={vi.fn()}
        />
      </QueryClientProvider>,
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(listBuilds).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_000);
    });
    expect(listBuilds).toHaveBeenCalledTimes(1);

    unmount();
    client.clear();
  });

  it.each<{
    name: string;
    image: CustomImage;
    expectedScopeText: string;
  }>([
    {
      name: "tenant-scoped image without project_id",
      image: {
        ...PUBLISHED_IMAGE,
        id: "cim_tenant_only",
        name: "Tenant Base",
        scope: "tenant",
        project_id: undefined,
      },
      expectedScopeText: i18n.t("customImages:scope.tenant"),
    },
    {
      name: "tenant-scoped image even if project_id is set",
      image: {
        ...PUBLISHED_IMAGE,
        id: "cim_tenant_with_pid",
        name: "Tenant Defensive",
        scope: "tenant",
        project_id: "prj_1",
      },
      expectedScopeText: i18n.t("customImages:scope.tenant"),
    },
    {
      name: "project-scoped image with empty project_id",
      image: {
        ...PUBLISHED_IMAGE,
        id: "cim_project_empty_pid",
        name: "Project Missing ID",
        scope: "project",
        project_id: "",
      },
      expectedScopeText: i18n.t("customImages:scope.projectOf", { name: "" }),
    },
  ])("makes 0 projects.list requests for $name", async ({ image, expectedScopeText }) => {
    setup(image);
    await screen.findByRole("heading", { name: image.name });
    expect(screen.getByText(expectedScopeText, { exact: false })).toBeVisible();
    expect(api.projects.list).not.toHaveBeenCalled();
  });

  it("fetches tenant projects and displays the resolved project name for project-scoped custom images", async () => {
    setup(PUBLISHED_IMAGE);
    await screen.findByRole("heading", { name: "Py Data" });
    expect(
      await screen.findByText(i18n.t("customImages:scope.projectOf", { name: "Data" }), {
        exact: false,
      }),
    ).toBeVisible();
    expect(api.projects.list).toHaveBeenCalledTimes(1);
    expect(api.projects.list).toHaveBeenCalledWith(
      expect.objectContaining({
        headers: { "X-OpenGent-Tenant": "acme" },
        query: expect.objectContaining({ page_size: 200 }),
      }),
    );
  });
});
