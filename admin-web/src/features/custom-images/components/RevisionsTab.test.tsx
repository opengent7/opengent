import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { CustomImage, CustomImageRevision } from "~/features/custom-images/api";
import { RevisionsTab } from "~/features/custom-images/components/RevisionsTab";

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

let revisions: CustomImageRevision[];

beforeEach(() => {
  revisions = [rev(1, "approved"), rev(2, "pending")];
  vi.spyOn(api.customImages, "listRevisions").mockImplementation(async () => ({
    items: revisions,
  }));
});

afterEach(() => vi.restoreAllMocks());

function setup(opts: { canApprove: boolean; canManage: boolean }) {
  const onBuild = vi.fn();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <RevisionsTab tenant="acme" image={IMAGE} onBuild={onBuild} {...opts} />
    </QueryClientProvider>,
  );
  return { onBuild };
}

const row = (n: number) => screen.getByRole("row", { name: new RegExp(`^r${n}\\b`) });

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
    expect(approve).toHaveBeenCalledWith({ path: { custom_image: "cim_p", revision: 2 } }),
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
  await user.type(within(dialog).getByLabelText("驳回原因"), "uses curl | sh");
  await user.click(within(dialog).getByRole("button", { name: "驳回" }));
  await waitFor(() =>
    expect(reject).toHaveBeenCalledWith({
      path: { custom_image: "cim_p", revision: 2 },
      body: { reason: "uses curl | sh" },
    }),
  );
  expect(await screen.findByText("原因：uses curl | sh")).toBeVisible();
  // 被驳回的修订不能构建。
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

it("is read-only for viewers who cannot manage the image", async () => {
  setup({ canApprove: false, canManage: false });
  await screen.findByText("待审批");
  expect(screen.queryByRole("button", { name: "构建" })).not.toBeInTheDocument();
});
