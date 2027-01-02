import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import type { TenantImagePolicyView } from "~/features/custom-images/api";
import { CustomImagesPage } from "~/features/custom-images/components/CustomImagesPage";
import type { CustomImageFilters } from "~/features/custom-images/search";
import { DEFAULT_IMAGE_SWITCHES } from "~/test/imagePolicy";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));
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
  useNavigate: () => vi.fn(),
}));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const ADMIN: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const POLICY: TenantImagePolicyView = {
  require_project_approval: true,
  scan_block_severity: "HIGH",
  scan_block_unfixed: false,
  allow_scan_waiver: true,
  effective: { block_severity: "HIGH", block_unfixed: false, allow_waiver: true },
  platform_floor: { block_severity: "CRITICAL", block_unfixed: false, allow_waiver: true },
  ...DEFAULT_IMAGE_SWITCHES,
};

beforeEach(() => {
  mocks.access.mockReturnValue(ADMIN);
  vi.spyOn(api.customImages, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    security_policy: {},
  } as never);
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(POLICY);
});
afterEach(() => vi.restoreAllMocks());

function setup(initial: Partial<CustomImageFilters> = {}) {
  const changes: CustomImageFilters[] = [];
  function Harness() {
    const [filters, setFilters] = useState<CustomImageFilters>({
      tab: "images",
      catalog: "all",
      view: "cards",
      ...initial,
    });
    return (
      <CustomImagesPage
        tenant="acme"
        filters={filters}
        onFiltersChange={(f) => {
          changes.push(f);
          setFilters(f);
        }}
      />
    );
  }
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <Harness />
    </QueryClientProvider>,
  );
  return { changes };
}

describe("CustomImagesPage policy drawer", () => {
  it("opens image policy in a drawer from the page header instead of a tab", async () => {
    const user = userEvent.setup();
    const { changes } = setup();
    expect(screen.queryByRole("tab")).not.toBeInTheDocument();
    await user.click(await screen.findByRole("button", { name: "镜像策略" }));
    expect(changes.at(-1)?.tab).toBe("policy");
    expect(await screen.findByRole("region", { name: "自定义镜像策略" })).toBeInTheDocument();
  });

  it("auto-opens for the legacy ?tab=policy link and clears tab when closed untouched", async () => {
    const user = userEvent.setup();
    const { changes } = setup({ tab: "policy" });
    expect(await screen.findByRole("button", { name: "高危及以上" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(changes.at(-1)?.tab).toBe("images"));
    expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
  });

  it("asks before discarding an edited policy in the drawer", async () => {
    const user = userEvent.setup();
    const { changes } = setup({ tab: "policy" });
    await user.click(await screen.findByRole("button", { name: "中危及以上" }));
    await user.keyboard("{Escape}");
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
    expect(changes).toHaveLength(0);
    await user.click(screen.getByRole("button", { name: "放弃修改" }));
    await waitFor(() => expect(changes.at(-1)?.tab).toBe("images"));
  });

  it("saves both tenant default image and image policy with a single sticky SheetFooter Save button", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "list").mockResolvedValue({
      items: [
        {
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
          created_at: "2026-10-23T08:00:00Z",
          updated_at: "2026-10-23T08:00:00Z",
        },
      ],
    } as never);
    const updateTenant = vi.spyOn(api.tenants, "update").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      default_custom_image_id: "cim_1",
    } as never);
    const setPolicy = vi.spyOn(api.tenants, "setImagePolicy").mockResolvedValue(POLICY);

    setup({ tab: "policy" });

    const defaultSelect = await screen.findByRole("combobox", { name: "默认镜像" });
    await user.click(defaultSelect);
    await user.click(await screen.findByRole("option", { name: "Java 21 (java-21)" }));
    await user.click(screen.getByRole("button", { name: "中危及以上" }));

    const saveButtons = screen.getAllByRole("button", { name: "保存" });
    expect(saveButtons).toHaveLength(1);
    await user.click(saveButtons[0]!);

    await waitFor(() =>
      expect(updateTenant).toHaveBeenCalledWith({
        path: { tenant: "acme" },
        body: { default_custom_image_id: "cim_1" },
      }),
    );
    await waitFor(() =>
      expect(setPolicy).toHaveBeenCalledWith({
        path: { tenant: "acme" },
        body: expect.objectContaining({ scan_block_severity: "MEDIUM" }),
      }),
    );
  });

  it("hides the drawer entry for members who cannot manage policy", async () => {
    mocks.access.mockReturnValue({ ...ADMIN, tenantRole: "member" });
    setup({ tab: "policy" });
    expect(await screen.findByText("还没有自定义镜像")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "镜像策略" })).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "自定义镜像策略" })).not.toBeInTheDocument();
  });

  it("renders starter template cards, opens preset details sheet, and toggles view mode", async () => {
    const user = userEvent.setup();
    const { changes } = setup();
    expect(await screen.findByRole("region", { name: "官方预设" })).toBeInTheDocument();
    expect(screen.getByText("Python 与 uv")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "查看 Python 与 uv 详情" }));
    expect(await screen.findByText("预装工具与依赖")).toBeInTheDocument();
    await user.keyboard("{Escape}");

    await user.click(screen.getByRole("button", { name: "表格视图" }));
    expect(changes.at(-1)?.view).toBe("table");
  });

  it("never shows a blank result area when switching to presets from filtered private templates or via conflicting URL", async () => {
    const user = userEvent.setup();
    const { changes } = setup({ catalog: "custom", status: "active", project: "prj_1" });

    await user.click(await screen.findByRole("button", { name: "官方预设" }));
    expect(changes.at(-1)).toMatchObject({
      catalog: "presets",
      status: undefined,
      project: undefined,
      scope: undefined,
      approval: undefined,
    });
    expect(await screen.findByRole("region", { name: "官方预设" })).toBeVisible();
  });

  it("still renders starter presets for a direct conflicting URL and switches approval banner to custom", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "list").mockResolvedValue({
      items: [
        {
          id: "cim_pending",
          key: "team-py",
          name: "Team Py",
          description: "",
          scope: "project",
          project_id: "prj_1",
          status: "active",
          latest_revision: 2,
          pending_revisions: 1,
          auto_rebuild: true,
          allowed_project_ids: [],
          verification: {},
          created_at: "2026-10-23T08:00:00Z",
          updated_at: "2026-10-23T08:00:00Z",
        },
      ],
    } as never);
    const { changes } = setup({ catalog: "presets", status: "active" });
    expect(await screen.findByRole("region", { name: "官方预设" })).toBeVisible();

    await user.click(await screen.findByRole("button", { name: "只看待审批" }));
    expect(changes.at(-1)).toMatchObject({ catalog: "custom", approval: "pending" });
  });

  it("preserves project filter on tenant template launch links and omits preset=standard on customize", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "list").mockResolvedValue({
      items: [
        {
          id: "cim_tenant",
          key: "tenant-go",
          name: "Tenant Go",
          description: "",
          scope: "tenant",
          status: "active",
          latest_revision: 1,
          published_revision: 1,
          pending_revisions: 0,
          auto_rebuild: true,
          allowed_project_ids: ["prj_b"],
          verification: {},
          created_at: "2026-10-23T08:00:00Z",
          updated_at: "2026-10-23T08:00:00Z",
        },
        {
          id: "cim_proj",
          key: "proj-py",
          name: "Proj Py",
          description: "",
          scope: "project",
          project_id: "prj_a",
          status: "active",
          latest_revision: 1,
          published_revision: 1,
          pending_revisions: 0,
          auto_rebuild: true,
          allowed_project_ids: [],
          verification: {},
          created_at: "2026-10-23T08:00:00Z",
          updated_at: "2026-10-23T08:00:00Z",
        },
      ],
    } as never);
    setup({ catalog: "custom", project: "prj_b" });

    const launchLinks = await screen.findAllByRole("link", { name: "创建实例" });
    const parsedSearches = launchLinks.map((el) =>
      JSON.parse(el.getAttribute("data-search") ?? "{}"),
    );
    expect(parsedSearches).toContainEqual({
      create: true,
      template: "cim_tenant",
      project: "prj_b",
    });
    expect(parsedSearches).toContainEqual({
      create: true,
      template: "cim_proj",
      project: "prj_a",
    });

    await user.click(screen.getByRole("button", { name: "官方预设" }));
    await user.click(await screen.findByRole("button", { name: "查看 标准 Runtime 详情" }));
    const customizeLink = await screen.findByRole("link", { name: "基于此定制" });
    expect(JSON.parse(customizeLink.getAttribute("data-search") ?? "{}")).toEqual({});
  });

  it("caps card grid at 24 boundaries, paginates with Show more, and debounces search", async () => {
    const makeImages = (count: number) =>
      Array.from({ length: count }, (_, i) => ({
        id: `cim_${i}`,
        key: `dev-image-${String(i).padStart(4, "0")}`,
        name: `Dev Image ${String(i).padStart(4, "0")}`,
        description: `Runtime image ${i}`,
        scope: "tenant" as const,
        status: "active" as const,
        latest_revision: 1,
        published_revision: 1,
        pending_revisions: 0,
        auto_rebuild: true,
        allowed_project_ids: [],
        verification: {},
        created_at: "2026-10-23T08:00:00Z",
        updated_at: "2026-10-23T08:00:00Z",
      }));

    vi.spyOn(api.customImages, "list").mockResolvedValueOnce({ items: makeImages(24) } as never);
    const { unmount } = render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <CustomImagesPage
          tenant="acme"
          filters={{ tab: "images", catalog: "custom", view: "cards" }}
          onFiltersChange={vi.fn()}
        />
      </QueryClientProvider>,
    );
    const region24 = await screen.findByRole("region", { name: "自定义镜像" });
    expect(await within(region24).findAllByRole("link", { name: /Dev Image/ })).toHaveLength(24);
    expect(screen.queryByRole("button", { name: "显示更多" })).toBeNull();
    unmount();

    const user = userEvent.setup();
    vi.spyOn(api.customImages, "list").mockResolvedValue({ items: makeImages(1000) } as never);
    setup({ catalog: "custom", view: "cards" });

    const region1000 = await screen.findByRole("region", { name: "自定义镜像" });
    expect(await within(region1000).findAllByRole("link", { name: /Dev Image/ })).toHaveLength(24);
    expect(within(region1000).getByText("当前显示 24 / 1000 项")).toBeVisible();

    await user.click(within(region1000).getByRole("button", { name: "显示更多" }));
    expect(within(region1000).getAllByRole("link", { name: /Dev Image/ })).toHaveLength(48);
    expect(within(region1000).getByText("当前显示 48 / 1000 项")).toBeVisible();

    const searchInput = screen.getByLabelText("搜索名称或 Key");
    vi.useFakeTimers();
    try {
      fireEvent.change(searchInput, { target: { value: "dev-image-099" } });
      expect(within(region1000).getAllByRole("link", { name: /Dev Image/ })).toHaveLength(48);
      await act(async () => {
        await vi.advanceTimersByTimeAsync(350);
      });
    } finally {
      vi.useRealTimers();
    }

    await waitFor(() =>
      expect(within(region1000).getAllByRole("link", { name: /Dev Image/ })).toHaveLength(10),
    );
    expect(within(region1000).queryByRole("button", { name: "显示更多" })).toBeNull();

    await user.click(screen.getByRole("button", { name: "清空" }));
    await waitFor(() =>
      expect(within(region1000).getAllByRole("link", { name: /Dev Image/ })).toHaveLength(24),
    );
  });

  it("renders Customize link without preset=standard on Standard Runtime card for project admins", async () => {
    mocks.access.mockReturnValue({
      ...ADMIN,
      tenantRole: "member",
      managedProjectIds: ["prj_1"],
    });
    setup({ catalog: "presets", project: "prj_1" });

    const presetsRegion = await screen.findByRole("region", { name: "官方预设" });
    expect(presetsRegion).toBeVisible();

    const customizeLinks = screen.getAllByRole("link", { name: "基于此定制" });
    expect(customizeLinks).toHaveLength(1);
    expect(customizeLinks[0]).toHaveAttribute("href", "/t/$tenantSlug/config/custom-images/new");
    expect(JSON.parse(customizeLinks[0]!.getAttribute("data-search") ?? "{}")).toEqual({
      project: "prj_1",
    });

    expect(screen.queryByRole("link", { name: "创建实例" })).not.toBeInTheDocument();

    const starterLinks = screen.getAllByRole("link", { name: "使用预设" });
    expect(starterLinks.length).toBeGreaterThan(0);
    const starterSearches = starterLinks.map((el) =>
      JSON.parse(el.getAttribute("data-search") ?? "{}"),
    );
    expect(starterSearches).toContainEqual({ preset: "python-uv", project: "prj_1" });
    expect(starterSearches.some((s) => s.preset === "standard")).toBe(false);
  });

  it("gates tenantProjectsQuery on presets and tenant-only image lists, and avoids JSON.stringify on policy switch toggles", async () => {
    const user = userEvent.setup();
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.customImages, "list").mockResolvedValue({
      items: [
        {
          id: "cim_tenant_only",
          key: "tenant-only",
          name: "Tenant Only",
          description: "",
          scope: "tenant",
          status: "active",
          latest_revision: 1,
          published_revision: 1,
          pending_revisions: 0,
          auto_rebuild: true,
          allowed_project_ids: [],
          verification: {},
          created_at: "2026-10-23T08:00:00Z",
          updated_at: "2026-10-23T08:00:00Z",
        },
      ],
    } as never);

    setup({ catalog: "presets" });
    expect(await screen.findByRole("region", { name: "官方预设" })).toBeVisible();
    expect(listProjects).not.toHaveBeenCalled();
    cleanup();

    setup({ catalog: "custom" });
    expect(await screen.findByRole("link", { name: "Tenant Only" })).toBeVisible();
    expect(listProjects).not.toHaveBeenCalled();
    cleanup();

    setup({ tab: "policy", catalog: "custom" });
    const sw = await screen.findByRole("switch", { name: "项目自用镜像的修订需要审批" });
    await screen.findByRole("combobox", { name: "默认镜像" });
    const stringifySpy = vi.spyOn(JSON, "stringify");
    await user.click(sw);
    const policyStringifyCalls = stringifySpy.mock.calls.filter(
      ([arg]) =>
        typeof arg === "object" &&
        arg !== null &&
        !Array.isArray(arg) &&
        ("require_project_approval" in arg || "allow_build_network" in arg),
    );
    expect(policyStringifyCalls).toHaveLength(0);
  });
});
