import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import type {
  CustomImage,
  CustomImageBuild,
  CustomImageRevision,
} from "~/features/custom-images/api";
import { DeprecateImageButton } from "~/features/custom-images/components/PublishActions";
import { PublishedBuildsCard } from "~/features/custom-images/components/PublishedBuildsCard";
import { RevisionsTab } from "~/features/custom-images/components/RevisionsTab";
import { DEFAULT_IMAGE_SWITCHES } from "~/test/imagePolicy";

vi.mock("@tanstack/react-router", () => ({
  Link: ({
    children,
    params,
    search,
  }: {
    children?: ReactNode;
    params?: { buildId?: string };
    search?: { tab?: string };
  }) => (
    <a href={`/builds/${params?.buildId ?? ""}${search?.tab ? `?tab=${search.tab}` : ""}`}>
      {children}
    </a>
  ),
}));

const NOW = "2026-10-23T08:00:00Z";

const IMAGE: CustomImage = {
  id: "cim_p",
  key: "web-tools",
  name: "Web tools",
  description: "",
  scope: "project",
  project_id: "prj_1",
  status: "active",
  latest_revision: 2,
  pending_revisions: 1,
  auto_rebuild: true,
  allowed_project_ids: [],
  verification: {},
  created_at: NOW,
  updated_at: NOW,
};

const rev = (n: number, approval: CustomImageRevision["approval_status"]): CustomImageRevision => ({
  custom_image_id: "cim_p",
  revision: n,
  spec: { version: 1, apt: ["git"] },
  spec_hash: `${n}`.repeat(64),
  dockerfile: `FROM base\n# revision ${n}`,
  approval_status: approval,
  reject_reason: "",
  created_at: NOW,
});

const build = (over: Partial<CustomImageBuild>): CustomImageBuild => ({
  id: "cib_1",
  custom_image_id: "cim_p",
  revision: 1,
  runtime_version_id: "rtv_1",
  base_image_ref: "registry.example.com/opengent/runtime@sha256:aa",
  platform: "linux/amd64",
  trigger: "manual",
  status: "succeeded",
  error_code: "",
  error: "",
  image_ref: "registry.example.com/t/web-tools@sha256:bb",
  added_bytes: 1024,
  scan_status: "passed",
  scan_summary: {},
  verification_status: "skipped",
  stripped_files: [],
  log_bytes: 0,
  log_truncated: false,
  created_at: NOW,
  updated_at: NOW,
  ...over,
});

const policyView = (rollout: "on_next_start" | "when_idle") => ({
  require_project_approval: true,
  scan_block_severity: "CRITICAL" as const,
  scan_block_unfixed: false,
  allow_scan_waiver: true,
  effective: { block_severity: "CRITICAL" as const, block_unfixed: false, allow_waiver: true },
  platform_floor: { block_severity: "CRITICAL" as const, block_unfixed: false, allow_waiver: true },
  ...DEFAULT_IMAGE_SWITCHES,
  revision_rollout: rollout,
});

let revisions: CustomImageRevision[];
let builds: CustomImageBuild[];

beforeEach(() => {
  revisions = [rev(1, "approved"), rev(2, "pending")];
  builds = [];
  vi.spyOn(api.customImages, "listRevisions").mockImplementation(async () => ({
    items: revisions,
  }));
  vi.spyOn(api.customImages, "listBuilds").mockImplementation(async () => ({ items: builds }));
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(policyView("on_next_start"));
  vi.spyOn(api.runtimes, "list").mockResolvedValue({
    items: [
      { id: "rtv_1", version: "rt-1.4.0", status: "published", is_default: true },
      { id: "rtv_2", version: "rt-1.5.0", status: "published", is_default: false },
    ],
  } as never);
});

afterEach(() => vi.restoreAllMocks());

function setup(opts: { canApprove: boolean; canManage: boolean; image?: CustomImage }) {
  const onBuild = vi.fn();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <RevisionsTab tenant="acme" image={opts.image ?? IMAGE} onBuild={onBuild} {...opts} />
    </QueryClientProvider>,
  );
  return { onBuild };
}

const revisionTable = () => screen.getAllByRole("table").at(-1)!;
const row = (n: number) =>
  within(revisionTable()).getByRole("row", { name: new RegExp(`^r${n}\\b`) });

it("lets a tenant admin approve a pending revision after confirming", async () => {
  const user = userEvent.setup();
  const approve = vi.spyOn(api.customImages, "approveRevision").mockImplementation(async () => {
    revisions = [rev(1, "approved"), rev(2, "approved")];
    return revisions[1]!;
  });
  setup({ canApprove: true, canManage: true });
  await screen.findByText("待审批");
  expect(within(row(1)).queryByRole("button", { name: "批准" })).not.toBeInTheDocument();
  await user.click(within(row(2)).getByRole("button", { name: "批准" }));
  const dialog = await screen.findByRole("alertdialog");
  await user.click(within(dialog).getByRole("button", { name: "批准" }));
  await waitFor(() =>
    expect(approve).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { custom_image: "cim_p", revision: 2 },
    }),
  );
  await waitFor(() => expect(screen.queryByText("待审批")).not.toBeInTheDocument());
});

it("requires a reason to reject", async () => {
  const user = userEvent.setup();
  const reject = vi.spyOn(api.customImages, "rejectRevision").mockImplementation(async () => {
    revisions = [rev(1, "approved"), { ...rev(2, "rejected"), reject_reason: "uses curl | sh" }];
    return revisions[1]!;
  });
  setup({ canApprove: true, canManage: true });
  await screen.findByText("待审批");
  await user.click(within(row(2)).getByRole("button", { name: "驳回" }));
  const dialog = await screen.findByRole("dialog");
  await user.click(within(dialog).getByRole("button", { name: "驳回" }));
  expect(await within(dialog).findByText("原因为 1–500 个字符")).toBeVisible();
  expect(reject).not.toHaveBeenCalled();
  await fillInput(user, within(dialog).getByLabelText("驳回原因"), "uses curl | sh");
  await user.click(within(dialog).getByRole("button", { name: "驳回" }));
  await waitFor(() =>
    expect(reject).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { custom_image: "cim_p", revision: 2 },
      body: { reason: "uses curl | sh" },
    }),
  );
  expect(await screen.findByText("原因：uses curl | sh")).toBeVisible();
  expect(within(row(2)).queryByRole("button", { name: "构建" })).not.toBeInTheDocument();
});

it("hides approval from project admins but lets them build their own revisions", async () => {
  const user = userEvent.setup();
  const { onBuild } = setup({ canApprove: false, canManage: true });
  await screen.findByText("待审批");
  expect(screen.queryByRole("button", { name: "批准" })).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "驳回" })).not.toBeInTheDocument();
  await user.click(within(row(2)).getByRole("button", { name: "构建" }));
  expect(onBuild).toHaveBeenCalledWith(2);

  await user.click(within(row(1)).getByRole("button", { name: "查看" }));
  const dialog = await screen.findByRole("dialog");
  expect(within(dialog).getByText(/# revision 1/)).toBeVisible();
});

it("line-virtualizes long Dockerfiles (> 100 lines) while CopyButton copies the full text", async () => {
  const user = userEvent.setup();
  const longLines = Array.from({ length: 400 }, (_, i) => `RUN echo line-${i}`);
  const fullDockerfile = longLines.join("\n");
  revisions = [{ ...rev(1, "approved"), dockerfile: fullDockerfile }];
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText },
  });

  setup({ canApprove: false, canManage: true });
  await screen.findByText("r1");
  await user.click(within(row(1)).getByRole("button", { name: "查看" }));

  const dialog = await screen.findByRole("dialog");
  const region = within(dialog).getByRole("region", { name: "Dockerfile" });
  const pre = region.querySelector("pre") as HTMLPreElement;
  expect(pre).not.toBeNull();
  expect(pre.textContent).toContain("RUN echo line-0");
  expect(pre.textContent).not.toContain("RUN echo line-399");
  expect(pre.textContent!.length).toBeLessThan(fullDockerfile.length / 4);

  Object.defineProperty(pre, "scrollTop", { value: 380 * 20, writable: true });
  fireEvent.scroll(pre);
  await waitFor(() => {
    expect(pre.textContent).toContain("RUN echo line-399");
  });

  const copyBtn = within(region).getByRole("button", { name: /复制|Copy/ });
  await user.click(copyBtn);
  expect(writeText).toHaveBeenCalledWith(fullDockerfile);
});

it("is read-only for viewers who cannot manage the image", async () => {
  setup({ canApprove: false, canManage: false });
  await screen.findByText("待审批");
  expect(screen.queryByRole("button", { name: "构建" })).not.toBeInTheDocument();
});

describe("publishing", () => {
  const apiError = (status: number, code: string, details: Record<string, unknown> = {}) =>
    new OpenGentApiError(status, code, code, details, "req_1");

  it("publishes an approved revision after confirming; pending revisions cannot be published", async () => {
    const user = userEvent.setup();
    const publish = vi
      .spyOn(api.customImages, "publish")
      .mockResolvedValue({ ...IMAGE, published_revision: 1 });
    setup({ canApprove: true, canManage: true });
    await screen.findByText("待审批");
    expect(within(row(2)).queryByRole("button", { name: "发布" })).not.toBeInTheDocument();
    await user.click(within(row(1)).getByRole("button", { name: "发布" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("发布修订 1");
    await user.click(within(dialog).getByRole("button", { name: "发布" }));
    await waitFor(() =>
      expect(publish).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { custom_image: "cim_p" },
        body: { revision: 1 },
      }),
    );
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  });

  it("defaults the rollout to the tenant policy and sends an explicit choice", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(policyView("when_idle"));
    const publish = vi
      .spyOn(api.customImages, "publish")
      .mockResolvedValue({ ...IMAGE, published_revision: 1 });
    setup({ canApprove: true, canManage: true });
    await screen.findByText("待审批");
    await user.click(within(row(1)).getByRole("button", { name: "发布" }));
    const dialog = await screen.findByRole("alertdialog");
    const group = within(dialog).getByRole("group", { name: "使用该镜像的实例何时换到新修订" });
    await waitFor(() =>
      expect(within(group).getByRole("button", { name: "空闲时重启切换" })).toHaveAttribute(
        "aria-pressed",
        "true",
      ),
    );
    expect(dialog).toHaveTextContent("默认使用租户镜像策略（空闲时重启切换）");
    await user.click(within(group).getByRole("button", { name: "下次启动时切换" }));
    await user.click(within(dialog).getByRole("button", { name: "发布" }));
    await waitFor(() =>
      expect(publish).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { custom_image: "cim_p" },
        body: { revision: 1, rollout: "on_next_start" },
      }),
    );
  });

  it("follows the tenant policy when it cannot be read", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "getImagePolicy").mockRejectedValue(apiError(403, "PERMISSION_DENIED"));
    const publish = vi
      .spyOn(api.customImages, "publish")
      .mockResolvedValue({ ...IMAGE, published_revision: 1 });
    setup({ canApprove: true, canManage: true });
    await screen.findByText("待审批");
    await user.click(within(row(1)).getByRole("button", { name: "发布" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(await within(dialog).findByText(/不选择时使用租户镜像策略/)).toBeVisible();
    for (const name of ["下次启动时切换", "空闲时重启切换"]) {
      expect(within(dialog).getByRole("button", { name })).toHaveAttribute("aria-pressed", "false");
    }
    await user.click(within(dialog).getByRole("button", { name: "发布" }));
    await waitFor(() =>
      expect(publish).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { custom_image: "cim_p" },
        body: { revision: 1 },
      }),
    );
  });

  it.each([
    ["IMAGE_APPROVAL_REQUIRED", {}, "该修订需要租户管理员批准后才能发布。"],
    [
      "IMAGE_NOT_READY",
      { build_status: "" },
      "该修订还没有可发布的构建。请先在已发布的 Runtime 版本上完成构建、扫描与验证。",
    ],
  ])("explains %s", async (code, details, message) => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "publish").mockRejectedValue(apiError(409, code, details));
    setup({ canApprove: true, canManage: true });
    await screen.findByText("待审批");
    await user.click(within(row(1)).getByRole("button", { name: "发布" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "发布" }));
    expect(await within(dialog).findByText(message)).toBeVisible();
    expect(within(dialog).queryByRole("link")).not.toBeInTheDocument();
  });

  it("links a scan-blocked publish to the blocking build's vulnerability tab", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "publish").mockRejectedValue(
      apiError(409, "IMAGE_SCAN_BLOCKED", { build_id: "cib_9", revision: 1 }),
    );
    setup({ canApprove: true, canManage: true });
    await screen.findByText("待审批");
    await user.click(within(row(1)).getByRole("button", { name: "发布" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "发布" }));
    expect(
      await within(dialog).findByText(
        "该修订最近一次构建被漏洞扫描阻断。请先豁免，或修复后重新构建。",
      ),
    ).toBeVisible();
    expect(within(dialog).getByRole("link", { name: "查看构建 cib_9" })).toHaveAttribute(
      "href",
      "/builds/cib_9?tab=scan",
    );
  });

  it("shows the published revision's builds per Runtime version and architecture", async () => {
    builds = [
      build({
        id: "cib_3",
        status: "rejected",
        scan_status: "blocked",
        error_code: "IMAGE_SCAN_BLOCKED",
      }),
      build({ id: "cib_2" }),
      build({ id: "cib_1", platform: "linux/arm64" }),
      build({ id: "cib_0", revision: 2, runtime_version_id: "rtv_2" }),
    ];
    setup({
      canApprove: true,
      canManage: true,
      image: { ...IMAGE, published_revision: 1 },
    });
    const table = await screen.findByRole("table", { name: "各 Runtime 版本上的构建" });
    expect(screen.getByText("已发布修订 r1 的构建")).toBeVisible();
    const rows = within(table).getAllByRole("row").slice(1);
    expect(rows.map((r) => r.textContent)).toEqual([
      expect.stringMatching(/^rt-1\.4\.0默认linux\/amd64.*未通过检查.*被阻断cib_2$/),
      expect.stringMatching(/^rt-1\.4\.0默认linux\/arm64.*成功cib_1$/),
      "rt-1.5.0—未构建—",
    ]);
    expect(within(row(1)).queryByRole("button", { name: "发布" })).not.toBeInTheDocument();
  });

  it("hides publishing from viewers who cannot manage the image", async () => {
    setup({ canApprove: false, canManage: false });
    await screen.findByText("待审批");
    expect(screen.queryByRole("button", { name: "发布" })).not.toBeInTheDocument();
    expect(
      screen.queryByRole("table", { name: "各 Runtime 版本上的构建" }),
    ).not.toBeInTheDocument();
  });
});

describe("deprecating", () => {
  function renderButton(image: CustomImage) {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    return render(
      <QueryClientProvider client={client}>
        <DeprecateImageButton tenant="acme" image={image} />
      </QueryClientProvider>,
    );
  }

  it("deprecates a published image after a destructive confirmation", async () => {
    const user = userEvent.setup();
    const deprecate = vi
      .spyOn(api.customImages, "deprecate")
      .mockResolvedValue({ ...IMAGE, published_revision: 1, status: "deprecated" });
    renderButton({ ...IMAGE, published_revision: 1 });
    await user.click(screen.getByRole("button", { name: "弃用" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("已在使用的实例不受影响");
    await user.click(within(dialog).getByRole("button", { name: "弃用" }));
    await waitFor(() =>
      expect(deprecate).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { custom_image: "cim_p" },
      }),
    );
  });

  it("explains INVALID_STATE", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "deprecate").mockRejectedValue(
      new OpenGentApiError(409, "INVALID_STATE", "x"),
    );
    renderButton({ ...IMAGE, published_revision: 1 });
    await user.click(screen.getByRole("button", { name: "弃用" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "弃用" }));
    expect(await within(dialog).findByText("镜像已弃用。")).toBeVisible();
  });

  it("windows PublishedBuildsCard with exact 48px row stride + sticky thead offset and scrolls to runtime #999", async () => {
    const runtimes1k = Array.from({ length: 1000 }, (_, i) => ({
      id: `rtv_${i}`,
      version: `rt-${i}.0.0`,
      status: "published" as const,
      is_default: i === 0,
    }));
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: runtimes1k } as never);
    vi.spyOn(api.customImages, "listBuilds").mockResolvedValue({ items: [] } as never);

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <PublishedBuildsCard tenant="acme" image={{ ...IMAGE, published_revision: 1 }} />
      </QueryClientProvider>,
    );
    const table = await screen.findByRole("table", { name: "各 Runtime 版本上的构建" });
    const bodyRows = table.querySelectorAll("tbody tr");
    expect(bodyRows.length).toBeGreaterThan(0);
    expect(bodyRows.length).toBeLessThan(60);
    expect(screen.queryByText("rt-1.0.0")).toBeNull();

    const scroller = table.closest<HTMLDivElement>('[data-slot="table-container"]')!;
    const thead = table.querySelector("thead")!;
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 448 });
    Object.defineProperty(scroller, "scrollHeight", {
      configurable: true,
      value: 40 + 1000 * 48,
    });
    Object.defineProperty(thead, "offsetHeight", { configurable: true, value: 40 });

    scroller.scrollTop = 40 + 1000 * 48 - 448;
    fireEvent.scroll(scroller);
    await act(async () => {
      await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
    });

    const lastCell = await screen.findByText("rt-1.0.0");
    expect(lastCell).toBeVisible();
    const lastRow = lastCell.closest("tr");
    expect(lastRow).toHaveAttribute("aria-rowindex", "1001");
    expect(lastRow).toHaveClass("h-12");
  });
});
