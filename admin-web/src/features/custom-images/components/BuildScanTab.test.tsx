import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import type {
  CustomImageBuild,
  ScanPolicy,
  ScanReport,
  TenantImagePolicyView,
  Vulnerability,
} from "~/features/custom-images/api";
import { BuildScanTab } from "~/features/custom-images/components/BuildScanTab";
import type { FindingSearch } from "~/features/custom-images/search";
import { DEFAULT_IMAGE_SWITCHES } from "~/test/imagePolicy";

const mocks = vi.hoisted(() => ({ access: vi.fn(), navigate: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => mocks.navigate,
}));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const NOW = "2026-10-23T08:00:00Z";

const TENANT_ADMIN: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};
const PROJECT_ADMIN: TenantAccess = {
  ...TENANT_ADMIN,
  tenantRole: "member",
  managedProjectIds: ["prj_1"],
};

const BLOCKED: CustomImageBuild = {
  id: "cib_1",
  custom_image_id: "cim_1",
  revision: 1,
  runtime_version_id: "rtv_1",
  base_image_ref: "registry.example.com/opengent/runtime@sha256:aa",
  platform: "linux/amd64",
  trigger: "manual",
  status: "rejected",
  error_code: "IMAGE_SCAN_BLOCKED",
  error: "",
  image_ref: "registry.example.com/t/java@sha256:bb",
  added_bytes: 1024,
  scan_status: "blocked",
  scan_summary: {},
  verification_status: "pending",
  stripped_files: [],
  log_bytes: 0,
  log_truncated: false,
  created_at: NOW,
  updated_at: NOW,
};

const vuln = (over: Partial<Vulnerability>): Vulnerability => ({
  id: "CVE-2019-10744",
  pkg: "lodash",
  installed: "4.17.11",
  fixed: "4.17.12",
  severity: "CRITICAL",
  status: "fixed",
  layer: "added",
  target: "Node.js",
  type: "node-pkg",
  title: "prototype pollution",
  ...over,
});

const ALLOW = { block_severity: "CRITICAL", block_unfixed: false, allow_waiver: true } as const;

function report(over: Partial<ScanReport> = {}): ScanReport {
  return {
    build_id: "cib_1",
    scan_status: "blocked",
    scan_db_version: "2026-10-10T07:00:00Z",
    scanned_at: "2026-10-20T08:05:00Z",
    summary: {
      added: { CRITICAL: 1, HIGH: 0, MEDIUM: 0, LOW: 0, UNKNOWN: 0 },
      base: { CRITICAL: 0, HIGH: 3, MEDIUM: 12, LOW: 40, UNKNOWN: 1 },
      blocking: 1,
      policy: ALLOW,
      db_stale: true,
      java_db: false,
    },
    total: 2,
    truncated: false,
    vulnerabilities: [
      vuln({}),
      vuln({ id: "CVE-2023-0001", pkg: "openssl", severity: "HIGH", layer: "base", fixed: "" }),
    ],
    ...over,
  };
}

function policy(floor: ScanPolicy = ALLOW, effective: ScanPolicy = ALLOW): TenantImagePolicyView {
  return {
    require_project_approval: true,
    scan_block_severity: "CRITICAL",
    scan_block_unfixed: false,
    allow_scan_waiver: effective.allow_waiver,
    effective,
    platform_floor: floor,
    ...DEFAULT_IMAGE_SWITCHES,
  };
}

function Harness({ build }: { build: CustomImageBuild }) {
  const [filters, setFilters] = useState<FindingSearch>({});
  return (
    <BuildScanTab
      tenant="acme"
      build={build}
      canManage
      filters={filters}
      onFiltersChange={setFilters}
    />
  );
}

function setup(build: CustomImageBuild = BLOCKED) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <Harness build={build} />
    </QueryClientProvider>,
  );
}

let scan: ScanReport;

beforeEach(() => {
  scan = report();
  mocks.access.mockReturnValue(TENANT_ADMIN);
  mocks.navigate.mockReset();
  vi.spyOn(api.customImages, "getBuildScan").mockImplementation(async () => scan);
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(policy());
});

afterEach(() => vi.restoreAllMocks());

const findingsTable = () =>
  within(screen.getByRole("region", { name: "漏洞明细" })).getByRole("table");

describe("scan report", () => {
  it("summarizes findings by layer and severity with database freshness", async () => {
    setup();
    const matrix = await screen.findByRole("table", { name: "按层与严重级别汇总" });
    const [, added, base] = within(matrix).getAllByRole("row");
    expect(added).toHaveTextContent(/^新增层按策略判定10000$/);
    expect(base).toHaveTextContent(/^基础层Runtime 镜像，只展示不阻断0312401$/);
    expect(screen.getByText("新增层有 1 个达到阈值的漏洞，构建被阻断")).toBeVisible();
    expect(screen.getByText("漏洞库超过 7 天没有更新")).toBeVisible();
    expect(screen.getByText("扫描时已有 10 天未更新")).toBeVisible();
    expect(screen.getByText(/jar \/ war/)).toBeVisible();
    expect(screen.getByText("严重及以上阻断, 只阻断有修复版本的, 允许豁免")).toBeVisible();

    const rows = within(findingsTable()).getAllByRole("row").slice(1);
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent("触发阻断");
    expect(within(rows[0]!).getByRole("link", { name: /CVE-2019-10744/ })).toHaveAttribute(
      "href",
      "https://nvd.nist.gov/vuln/detail/CVE-2019-10744",
    );
    expect(rows[1]).toHaveTextContent("无修复版本");
    expect(rows[1]).not.toHaveTextContent("触发阻断");
  });

  it("filters and paginates findings in the page", async () => {
    const user = userEvent.setup();
    scan = report({
      total: 60,
      vulnerabilities: Array.from({ length: 60 }, (_, i) =>
        vuln({
          id: `CVE-2024-${String(i).padStart(4, "0")}`,
          pkg: `pkg-${String(i).padStart(2, "0")}`,
          severity: i < 5 ? "CRITICAL" : "LOW",
        }),
      ),
    });
    setup();
    await screen.findByText("60 条");
    expect(within(findingsTable()).getAllByRole("row")).toHaveLength(51);
    expect(screen.getByText("第 1 / 2 页")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "下一页" }));
    expect(within(findingsTable()).getAllByRole("row")).toHaveLength(11);

    await user.click(screen.getByRole("combobox", { name: "严重级别" }));
    await user.click(await screen.findByRole("option", { name: "严重" }));
    await waitFor(() => expect(within(findingsTable()).getAllByRole("row")).toHaveLength(6));
    expect(screen.getByText("5 条")).toBeVisible();
    expect(screen.queryByText(/页$/)).not.toBeInTheDocument();

    await fillInput(user, screen.getByRole("textbox", { name: "搜索编号、包名或标题" }), "pkg-03");
    await waitFor(() => expect(within(findingsTable()).getAllByRole("row")).toHaveLength(2), {
      timeout: 3000,
    });
    await user.click(screen.getByRole("button", { name: "清除筛选" }));
    await waitFor(() => expect(screen.getByText("60 条")).toBeVisible(), { timeout: 3000 });
  });

  it("does not load a report before the build is scanned", async () => {
    setup({
      ...BLOCKED,
      status: "building",
      scan_status: "pending",
      error_code: "",
      image_ref: "",
    });
    expect(await screen.findByText("暂无扫描结果")).toBeVisible();
    expect(screen.getByText(/完成后在这里显示报告/)).toBeVisible();
    expect(api.customImages.getBuildScan).not.toHaveBeenCalled();
    expect(screen.queryByRole("button", { name: "重新扫描" })).not.toBeInTheDocument();
  });
});

describe("waiving", () => {
  it("requires a reason and waives the blocked build", async () => {
    const user = userEvent.setup();
    const waive = vi
      .spyOn(api.customImages, "waiveBuildScan")
      .mockResolvedValue({ ...BLOCKED, status: "succeeded", scan_status: "waived" });
    setup();
    await user.click(await screen.findByRole("button", { name: "豁免" }));
    const dialog = await screen.findByRole("dialog", { name: "豁免扫描阻断" });
    expect(dialog).toHaveTextContent("构建 cib_1 的新增层有 1 个达到阈值的漏洞。");
    await user.click(within(dialog).getByRole("button", { name: "确认豁免" }));
    expect(await within(dialog).findByText("原因为 1–500 个字符")).toBeVisible();
    expect(waive).not.toHaveBeenCalled();
    await fillInput(user, within(dialog).getByLabelText("豁免原因"), "only used at build time");
    await user.click(within(dialog).getByRole("button", { name: "确认豁免" }));
    await waitFor(() =>
      expect(waive).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { build: "cib_1" },
        body: { reason: "only used at build time" },
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("shows the server's refusal inside the dialog", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "waiveBuildScan").mockRejectedValue(
      new OpenGentApiError(403, "PERMISSION_DENIED", "x", { reason: "waiver_disabled" }),
    );
    setup();
    await user.click(await screen.findByRole("button", { name: "豁免" }));
    const dialog = await screen.findByRole("dialog");
    await fillInput(user, within(dialog).getByLabelText("豁免原因"), "ok");
    await user.click(within(dialog).getByRole("button", { name: "确认豁免" }));
    expect(
      await within(dialog).findByText("租户镜像策略或平台下限禁止豁免，或你不是租户管理员。"),
    ).toBeVisible();
  });

  it.each([
    [
      "the platform floor",
      policy({ ...ALLOW, allow_waiver: false }, { ...ALLOW, allow_waiver: false }),
      "平台不允许豁免。请升级或移除相关的包后重新构建。",
    ],
    [
      "the tenant policy",
      policy(ALLOW, { ...ALLOW, allow_waiver: false }),
      /租户镜像策略不允许豁免/,
    ],
  ])("disables waivers forbidden by %s", async (_name, view, message) => {
    vi.mocked(api.tenants.getImagePolicy).mockResolvedValue(view);
    setup();
    await waitFor(() => expect(screen.getByRole("button", { name: "豁免" })).toBeDisabled());
    expect(screen.getByText(message)).toBeVisible();
  });

  it("does not offer waivers to project admins", async () => {
    mocks.access.mockReturnValue(PROJECT_ADMIN);
    setup({ ...BLOCKED, project_id: "prj_1" });
    expect(
      await screen.findByText("升级或移除相关的包后重新构建；只有租户管理员可以豁免。"),
    ).toBeVisible();
    expect(screen.queryByRole("button", { name: "豁免" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "重新扫描" })).toBeVisible();
  });

  it("only offers a rescan for scan failures", async () => {
    const user = userEvent.setup();
    scan = report({
      scan_status: "failed",
      summary: { added: {}, base: {}, blocking: 0, error: "vulnerability database unavailable" },
      vulnerabilities: [],
      total: 0,
    });
    const rescan = vi
      .spyOn(api.customImages, "rescanBuild")
      .mockResolvedValue({ ...BLOCKED, id: "cib_2", status: "queued", trigger: "rescan" });
    setup({ ...BLOCKED, scan_status: "failed", error_code: "IMAGE_SCAN_FAILED" });
    expect(
      await screen.findByText("扫描失败", { selector: "[data-slot=alert-title]" }),
    ).toBeVisible();
    expect(screen.getByText("vulnerability database unavailable")).toBeVisible();
    expect(screen.getByText(/不能豁免/)).toBeVisible();
    expect(screen.queryByRole("button", { name: "豁免" })).not.toBeInTheDocument();
    expect(screen.getByText("没有发现漏洞")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "重新扫描" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "重新扫描" }));
    await waitFor(() =>
      expect(rescan).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { build: "cib_1" },
      }),
    );
    await waitFor(() =>
      expect(mocks.navigate).toHaveBeenCalledWith({
        to: "/t/$tenantSlug/config/custom-images/builds/$buildId",
        params: { tenantSlug: "acme", buildId: "cib_2" },
      }),
    );
  });

  it("defers large CVE search filtering without re-rendering ScanSummaryCard on keystrokes", async () => {
    const user = userEvent.setup();
    const parseSpy = vi.spyOn(await import("~/features/custom-images/scan"), "parseScanSummary");
    scan = report({
      total: 5000,
      vulnerabilities: Array.from({ length: 5000 }, (_, i) =>
        vuln({
          id: `CVE-2025-${String(i).padStart(5, "0")}`,
          pkg: i === 4999 ? "needle-target-pkg" : `lib-pkg-${i % 100}`,
          severity: i < 10 ? "CRITICAL" : "LOW",
          title: i === 4999 ? "Unique needle title" : `Generic issue ${i}`,
        }),
      ),
    });
    setup();
    await screen.findByText(/5,?000 条/);
    await waitFor(() => expect(screen.getByRole("button", { name: "豁免" })).toBeEnabled());
    const callsAfterMount = parseSpy.mock.calls.length;

    const searchInput = screen.getByRole("textbox", { name: "搜索编号、包名或标题" });
    await fillInput(user, searchInput, "needle-target-pkg");

    expect(searchInput).toHaveValue("needle-target-pkg");
    await waitFor(() => expect(screen.getByText("1 条")).toBeVisible(), { timeout: 3000 });
    expect(within(findingsTable()).getAllByRole("row")).toHaveLength(2);
    expect(parseSpy.mock.calls.length).toBe(callsAfterMount);
  });
});
