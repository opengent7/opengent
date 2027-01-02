import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import {
  type CustomImage,
  customImageKeys,
  type TenantImagePolicyView,
} from "~/features/custom-images/api";
import { CustomImageDetailPage } from "~/features/custom-images/components/CustomImageDetailPage";
import { ImagePolicySheetBody } from "~/features/custom-images/components/ImagePolicySheetBody";
import { ImageSettingsCard } from "~/features/custom-images/components/ImageSettingsCard";
import {
  DeprecateImageButton,
  PublishRevisionDialog,
} from "~/features/custom-images/components/PublishActions";
import { TenantDefaultImageCard } from "~/features/custom-images/components/TenantDefaultImageCard";
import { instanceKeys } from "~/features/instances/api";
import { tenantKeys } from "~/features/tenants/api";
import { DEFAULT_IMAGE_SWITCHES } from "~/test/imagePolicy";

const mocks = vi.hoisted(() => ({ access: vi.fn(), navigate: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="#mock">{children}</a>,
  useNavigate: () => mocks.navigate,
  useBlocker: () => ({ status: "idle" }),
}));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const NOW = "2026-10-23T08:00:00Z";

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

function makeImage(i: number, over: Partial<CustomImage> = {}): CustomImage {
  return {
    id: `cim_${i}`,
    key: `img-${i}`,
    name: `Image ${i}`,
    description: "",
    scope: "tenant",
    status: "active",
    latest_revision: 2,
    published_revision: 1,
    pending_revisions: 0,
    auto_rebuild: true,
    allowed_project_ids: [],
    verification: {},
    created_at: NOW,
    updated_at: NOW,
    ...over,
  };
}

function seedCustomImageMatrix() {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60_000 } },
  });
  const mutableKeys: (readonly unknown[])[] = [];
  const immutableKeys: (readonly unknown[])[] = [];
  const push = (k: readonly unknown[], imm = false) => {
    qc.setQueryData(k, { seeded: true });
    if (imm) immutableKeys.push(k);
    else mutableKeys.push(k);
  };
  for (let i = 1; i <= 10; i++) {
    const id = `cim_${i}`;
    push(customImageKeys.detail("acme", id));
    push(customImageKeys.revisions("acme", id));
    push([...customImageKeys.builds("acme", id), ""]);
    push(customImageKeys.recentBuilds("acme", id));
    push([...customImageKeys.instances("acme", id), ""]);
    push(customImageKeys.build("acme", `cib_${i}`));
    push([...customImageKeys.scan("acme", `cib_${i}`), NOW], true);
    push(customImageKeys.render("acme", `{"version":1,"apt":["p${i}"]}`), true);
  }
  push(customImageKeys.list("acme"));
  push(customImageKeys.policy("acme"));
  push(customImageKeys.projectImages("acme", "prj_1"));

  const activeKeys: (readonly unknown[])[] = [
    customImageKeys.detail("acme", "cim_1"),
    customImageKeys.revisions("acme", "cim_1"),
    [...customImageKeys.builds("acme", "cim_1"), ""],
    customImageKeys.recentBuilds("acme", "cim_1"),
    [...customImageKeys.instances("acme", "cim_1"), ""],
    customImageKeys.list("acme"),
    customImageKeys.policy("acme"),
    customImageKeys.build("acme", "cib_1"),
    [...customImageKeys.scan("acme", "cib_1"), NOW],
  ];
  const refetchedKeys = new Set<string>();
  const unsubs = activeKeys.map((queryKey) => {
    const obs = new QueryObserver(qc, {
      queryKey,
      queryFn: async () => {
        refetchedKeys.add(JSON.stringify(queryKey));
        return { refetched: true };
      },
      staleTime: 60_000,
    });
    return obs.subscribe(() => {});
  });

  const allKeys = [...mutableKeys, ...immutableKeys];
  const isTouched = (k: readonly unknown[]) =>
    qc.getQueryState(k)?.isInvalidated === true || refetchedKeys.has(JSON.stringify(k));

  return {
    qc,
    allKeys,
    immutableKeys,
    refetchedKeys,
    countTouched: () => allKeys.filter(isTouched).length,
    countImmutableWiped: () => immutableKeys.filter(isTouched).length,
    dispose: () => {
      for (const u of unsubs) u();
    },
  };
}

beforeEach(() => {
  mocks.access.mockReturnValue(ADMIN);
  mocks.navigate.mockReset();
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(POLICY);
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    default_custom_image_id: "cim_1",
  } as never);
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.projects, "listMembers").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.customImages, "listRevisions").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.customImages, "listBuilds").mockResolvedValue({ items: [] } as never);
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("custom-images scoped invalidations (0 immutable scan/render wiped)", () => {
  it("PublishRevisionDialog scopes invalidation to detail(exact) + lists + instances + projectImages + main instance lists/details while preserving logs/sub-queries and immutable scans", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "publish").mockResolvedValue(
      makeImage(1, { published_revision: 2 }),
    );
    const matrix = seedCustomImageMatrix();
    const instListKey = instanceKeys.list("acme", {});
    const instDetailKey = instanceKeys.detail("acme", "ins_1");
    const instLogsKey = instanceKeys.logs("acme", "ins_1", 100);
    const instOpsKey = [...instDetailKey, "operations"] as const;
    const instEventsKey = [...instDetailKey, "events"] as const;
    const instSnapsKey = [...instDetailKey, "snapshots"] as const;
    const instCapsKey = [...instDetailKey, "capabilities"] as const;
    const instSecretsKey = [...instDetailKey, "secret-bindings"] as const;
    for (const k of [
      instListKey,
      instDetailKey,
      instLogsKey,
      instOpsKey,
      instEventsKey,
      instSnapsKey,
      instCapsKey,
      instSecretsKey,
    ]) {
      matrix.qc.setQueryData(k, { seeded: true });
    }

    render(
      <QueryClientProvider client={matrix.qc}>
        <PublishRevisionDialog tenant="acme" image={makeImage(1)} revision={2} onClose={vi.fn()} />
      </QueryClientProvider>,
    );
    await user.click(await screen.findByRole("button", { name: "发布" }));
    await waitFor(() => expect(api.customImages.publish).toHaveBeenCalled());

    expect(matrix.allKeys).toHaveLength(83);
    expect(matrix.countImmutableWiped()).toBe(0);
    expect(matrix.countTouched()).toBe(4);
    expect(matrix.refetchedKeys.size).toBe(3);
    expect(matrix.qc.getQueryState(instListKey)?.isInvalidated).toBe(true);
    expect(matrix.qc.getQueryState(instDetailKey)?.isInvalidated).toBe(true);
    expect(matrix.qc.getQueryState(instLogsKey)?.isInvalidated).toBe(false);
    expect(matrix.qc.getQueryState(instOpsKey)?.isInvalidated).toBe(false);
    expect(matrix.qc.getQueryState(instEventsKey)?.isInvalidated).toBe(false);
    expect(matrix.qc.getQueryState(instSnapsKey)?.isInvalidated).toBe(false);
    expect(matrix.qc.getQueryState(instCapsKey)?.isInvalidated).toBe(false);
    expect(matrix.qc.getQueryState(instSecretsKey)?.isInvalidated).toBe(false);
    matrix.dispose();
  });

  it("DeprecateImageButton scopes invalidation to detail(exact) + lists + projectImages", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "deprecate").mockResolvedValue(
      makeImage(1, { status: "deprecated" }),
    );
    const matrix = seedCustomImageMatrix();

    render(
      <QueryClientProvider client={matrix.qc}>
        <DeprecateImageButton tenant="acme" image={makeImage(1)} />
      </QueryClientProvider>,
    );
    await user.click(screen.getByRole("button", { name: "弃用" }));
    const dlg = await screen.findByRole("alertdialog");
    await user.click(within(dlg).getByRole("button", { name: "弃用" }));
    await waitFor(() => expect(api.customImages.deprecate).toHaveBeenCalled());

    expect(matrix.countImmutableWiped()).toBe(0);
    expect(matrix.countTouched()).toBe(3);
    expect(matrix.refetchedKeys.size).toBe(2);
    matrix.dispose();
  });

  it("ImageSettingsCard scopes invalidation to detail(exact) + lists + projectImages", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "update").mockResolvedValue(makeImage(1, { name: "Renamed" }));
    const matrix = seedCustomImageMatrix();

    render(
      <QueryClientProvider client={matrix.qc}>
        <ImageSettingsCard
          tenant="acme"
          image={makeImage(1, { scope: "project", project_id: "prj_1" })}
        />
      </QueryClientProvider>,
    );
    const nameInput = await screen.findByLabelText("名称");
    await user.clear(nameInput);
    await fillInput(user, nameInput, "Renamed");
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(api.customImages.update).toHaveBeenCalled());

    expect(matrix.countImmutableWiped()).toBe(0);
    expect(matrix.countTouched()).toBe(3);
    expect(matrix.refetchedKeys.size).toBe(2);
    matrix.dispose();
  });

  it("CustomImageDetailPage delete invalidates tenant detail for tenant images, evicts matching standalone builds, and preserves unrelated builds and immutable scans", async () => {
    const user = userEvent.setup();
    const img = makeImage(1, { published_revision: 2, scope: "tenant" });
    vi.spyOn(api.customImages, "get").mockResolvedValue(img);
    vi.spyOn(api.customImages, "delete").mockResolvedValue(undefined as never);
    const matrix = seedCustomImageMatrix();
    matrix.qc.setQueryData(tenantKeys.detail("acme"), {
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      default_custom_image_id: "cim_1",
    });
    matrix.qc.setQueryData(customImageKeys.detail("acme", "cim_1"), img);
    matrix.qc.setQueryData(customImageKeys.revisions("acme", "cim_1"), { items: [] });
    matrix.qc.setQueryData(customImageKeys.build("acme", "cib_1"), {
      id: "cib_1",
      custom_image_id: "cim_1",
    });
    matrix.qc.setQueryData(customImageKeys.build("acme", "cib_2"), {
      id: "cib_2",
      custom_image_id: "cim_2",
    });

    render(
      <QueryClientProvider client={matrix.qc}>
        <CustomImageDetailPage tenant="acme" imageId="cim_1" tab="spec" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );
    await user.click(await screen.findByRole("button", { name: "删除" }));
    const dlg = await screen.findByRole("alertdialog");
    await fillInput(user, within(dlg).getByRole("textbox"), img.name);
    await user.click(within(dlg).getByRole("button", { name: "删除" }));
    await waitFor(() => expect(mocks.navigate).toHaveBeenCalled());

    expect(matrix.countImmutableWiped()).toBe(0);
    expect(matrix.qc.getQueryState(tenantKeys.detail("acme"))?.isInvalidated).toBe(true);
    expect(matrix.qc.getQueryState(customImageKeys.detail("acme", "cim_1"))).toBeUndefined();
    expect(matrix.qc.getQueryState(customImageKeys.build("acme", "cib_1"))).toBeUndefined();
    expect(matrix.qc.getQueryState(customImageKeys.build("acme", "cib_2"))?.isInvalidated).toBe(
      false,
    );
    expect(matrix.qc.getQueryState(customImageKeys.detail("acme", "cim_2"))?.isInvalidated).toBe(
      false,
    );
    expect(
      matrix.qc.getQueryState(customImageKeys.projectImages("acme", "prj_1"))?.isInvalidated,
    ).toBe(true);
    matrix.dispose();
    cleanup();

    const projImg = makeImage(3, {
      published_revision: 1,
      scope: "project",
      project_id: "prj_1",
    });
    vi.spyOn(api.customImages, "get").mockResolvedValue(projImg);
    const matrix2 = seedCustomImageMatrix();
    matrix2.qc.setQueryData(tenantKeys.detail("acme"), {
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
    });
    matrix2.qc.setQueryData(customImageKeys.detail("acme", "cim_3"), projImg);
    matrix2.qc.setQueryData(customImageKeys.revisions("acme", "cim_3"), { items: [] });
    matrix2.qc.setQueryData(customImageKeys.build("acme", "cib_3"), {
      id: "cib_3",
      custom_image_id: "cim_3",
    });

    render(
      <QueryClientProvider client={matrix2.qc}>
        <CustomImageDetailPage tenant="acme" imageId="cim_3" tab="spec" onTabChange={vi.fn()} />
      </QueryClientProvider>,
    );
    await user.click(await screen.findByRole("button", { name: "删除" }));
    const dlg2 = await screen.findByRole("alertdialog");
    await fillInput(user, within(dlg2).getByRole("textbox"), projImg.name);
    await user.click(within(dlg2).getByRole("button", { name: "删除" }));
    await waitFor(() => expect(mocks.navigate).toHaveBeenCalledTimes(2));

    expect(matrix2.countImmutableWiped()).toBe(0);
    expect(matrix2.qc.getQueryState(tenantKeys.detail("acme"))?.isInvalidated).toBe(false);
    expect(matrix2.qc.getQueryState(customImageKeys.build("acme", "cib_3"))).toBeUndefined();
    expect(matrix2.qc.getQueryState(customImageKeys.build("acme", "cib_2"))?.isInvalidated).toBe(
      false,
    );
    matrix2.dispose();
  });

  it("TenantDefaultImageCard and ImagePolicySheetBody scope default-image saves to tenant detail + projectImagesAll", async () => {
    const user = userEvent.setup();
    const updateTenant = vi.spyOn(api.tenants, "update").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
    } as never);
    const m1 = seedCustomImageMatrix();
    m1.qc.setQueryData(tenantKeys.detail("acme"), {
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      default_custom_image_id: "cim_1",
    });
    m1.qc.setQueryData(customImageKeys.list("acme"), { items: [makeImage(1)] });

    render(
      <QueryClientProvider client={m1.qc}>
        <TenantDefaultImageCard
          tenant={
            {
              id: "tnt_acme",
              slug: "acme",
              name: "Acme",
              status: "active",
              default_custom_image_id: "cim_1",
            } as never
          }
        />
      </QueryClientProvider>,
    );
    await user.click(await screen.findByRole("combobox", { name: "默认镜像" }));
    await user.click(await screen.findByRole("option", { name: "平台标准镜像（不设置）" }));
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(updateTenant).toHaveBeenCalledTimes(1));

    expect(m1.countImmutableWiped()).toBe(0);
    expect(m1.countTouched()).toBe(1);
    expect(m1.refetchedKeys.size).toBe(0);
    expect(m1.qc.getQueryState(tenantKeys.detail("acme"))?.isInvalidated).toBe(true);
    m1.dispose();
    cleanup();

    const m2 = seedCustomImageMatrix();
    const getTenant = vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
    } as never);
    m2.qc.setQueryData(tenantKeys.detail("acme"), {
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      default_custom_image_id: "cim_1",
    });
    m2.qc.setQueryData(customImageKeys.list("acme"), { items: [makeImage(1)] });
    m2.qc.setQueryData(customImageKeys.policy("acme"), POLICY);

    render(
      <QueryClientProvider client={m2.qc}>
        <ImagePolicySheetBody tenant="acme" onDirtyChange={vi.fn()} />
      </QueryClientProvider>,
    );
    await user.click(await screen.findByRole("combobox", { name: "默认镜像" }));
    await user.click(await screen.findByRole("option", { name: "平台标准镜像（不设置）" }));
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(updateTenant).toHaveBeenCalledTimes(2));

    expect(m2.countImmutableWiped()).toBe(0);
    expect(m2.countTouched()).toBe(1);
    expect(m2.refetchedKeys.size).toBe(0);
    await waitFor(() => expect(getTenant).toHaveBeenCalled());
    m2.dispose();
  });
});
