import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { CustomImage, CustomImageBuild } from "~/features/custom-images/api";
import { BuildImageDialog } from "~/features/custom-images/components/BuildImageDialog";
import { CancelBuildButton } from "~/features/custom-images/components/CancelBuildButton";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, params }: { children?: ReactNode; params?: { buildId?: string } }) => (
    <a href={`/builds/${params?.buildId ?? ""}`}>{children}</a>
  ),
}));

const NOW = "2026-10-23T08:00:00Z";

const IMAGE: CustomImage = {
  id: "cim_1",
  key: "java-21",
  name: "Java 21",
  description: "",
  scope: "tenant",
  status: "active",
  latest_revision: 3,
  pending_revisions: 0,
  auto_rebuild: true,
  allowed_project_ids: [],
  verification: {},
  created_at: NOW,
  updated_at: NOW,
};

function build(over: Partial<CustomImageBuild> = {}): CustomImageBuild {
  return {
    id: "cib_1",
    custom_image_id: "cim_1",
    revision: 3,
    runtime_version_id: "rtv_2",
    base_image_ref: "registry.example.com/opengent/runtime@sha256:aa",
    platform: "linux/amd64",
    trigger: "manual",
    status: "queued",
    error_code: "",
    error: "",
    image_ref: "",
    added_bytes: 0,
    scan_status: "pending",
    scan_summary: {},
    verification_status: "pending",
    stripped_files: [],
    log_bytes: 0,
    log_truncated: false,
    created_at: NOW,
    updated_at: NOW,
    ...over,
  };
}

const revision = (n: number, approval: "approved" | "rejected" | "not_required") => ({
  custom_image_id: "cim_1",
  revision: n,
  spec: { version: 1 },
  spec_hash: `hash${n}`,
  dockerfile: "FROM base",
  approval_status: approval,
  reject_reason: approval === "rejected" ? "no" : "",
  created_at: NOW,
});

function wrap(node: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(<QueryClientProvider client={client}>{node}</QueryClientProvider>);
}

beforeEach(() => {
  vi.spyOn(api.customImages, "listRevisions").mockResolvedValue({
    items: [revision(1, "not_required"), revision(2, "rejected"), revision(3, "not_required")],
  });
  vi.spyOn(api.runtimes, "list").mockResolvedValue({
    items: [
      { id: "rtv_1", version: "rt-1.0.0", status: "published", is_default: true },
      { id: "rtv_2", version: "rt-1.1.0", status: "published", is_default: false },
      { id: "rtv_3", version: "rt-2.0.0-rc", status: "testing", is_default: false },
    ],
  } as never);
});

afterEach(() => vi.restoreAllMocks());

describe("BuildImageDialog", () => {
  it("queues a build for the chosen revision and published Runtime version", async () => {
    const user = userEvent.setup();
    const onQueued = vi.fn();
    const onClose = vi.fn();
    const start = vi.spyOn(api.customImages, "build").mockResolvedValue(build());
    wrap(
      <BuildImageDialog
        tenant="acme"
        image={IMAGE}
        revision={3}
        onClose={onClose}
        onQueued={onQueued}
      />,
    );
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("combobox", { name: "Runtime 版本" }));
    expect(await screen.findByRole("option", { name: "平台默认版本（rt-1.0.0）" })).toBeVisible();
    expect(screen.queryByRole("option", { name: "rt-2.0.0-rc" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: "rt-1.1.0" }));
    await user.click(within(dialog).getByRole("combobox", { name: "修订" }));
    const r1 = await screen.findByRole("option", { name: "r1" });
    expect(screen.queryByRole("option", { name: "r2" })).not.toBeInTheDocument();
    expect(r1).toBeVisible();
    await user.click(await screen.findByRole("option", { name: "r3" }));
    await user.click(within(dialog).getByRole("button", { name: "开始构建" }));
    await waitFor(() =>
      expect(start).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { custom_image: "cim_1" },
        body: { revision: 3, runtime_version_id: "rtv_2" },
      }),
    );
    expect(onQueued).toHaveBeenCalledWith(expect.objectContaining({ id: "cib_1" }));
    expect(onClose).toHaveBeenCalled();
  });

  it.each([
    [503, "BUILD_SERVICE_UNAVAILABLE", {}, "平台未开启镜像构建，请联系平台管理员。"],
    [
      422,
      "QUOTA_EXCEEDED",
      { limit: 600 },
      "本月构建分钟已用尽。请等待下月恢复，或联系管理员调整配额。",
    ],
  ])("explains %i %s inside the dialog", async (status, code, details, message) => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    vi.spyOn(api.customImages, "build").mockRejectedValue(
      new OpenGentApiError(status, code, "x", details, "req_1"),
    );
    wrap(<BuildImageDialog tenant="acme" image={IMAGE} onClose={onClose} />);
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "开始构建" }));
    expect(await within(dialog).findByText(message)).toBeVisible();
    expect(within(dialog).getByText("请求 ID：req_1")).toBeVisible();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("links to the build already in progress on CONFLICT", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "build").mockRejectedValue(
      new OpenGentApiError(409, "CONFLICT", "x", { build_id: "cib_running" }),
    );
    wrap(<BuildImageDialog tenant="acme" image={IMAGE} onClose={vi.fn()} />);
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "开始构建" }));
    expect(
      await within(dialog).findByText("该修订在此 Runtime 版本上已有进行中的构建。"),
    ).toBeVisible();
    expect(within(dialog).getByRole("link", { name: "查看进行中的构建" })).toHaveAttribute(
      "href",
      "/builds/cib_running",
    );
  });
});

describe("CancelBuildButton", () => {
  it("confirms before cancelling a running build", async () => {
    const user = userEvent.setup();
    const cancel = vi
      .spyOn(api.customImages, "cancelBuild")
      .mockResolvedValue(build({ status: "building" }));
    wrap(<CancelBuildButton tenant="acme" build={build({ status: "building" })} />);
    await user.click(screen.getByRole("button", { name: "取消构建" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("cib_1");
    expect(cancel).not.toHaveBeenCalled();
    await user.click(within(dialog).getByRole("button", { name: "取消构建" }));
    await waitFor(() =>
      expect(cancel).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { build: "cib_1" },
      }),
    );
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  });

  it("keeps the dialog open with a reason when the build already finished", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "cancelBuild").mockRejectedValue(
      new OpenGentApiError(409, "INVALID_STATE", "x"),
    );
    wrap(<CancelBuildButton tenant="acme" build={build({ status: "publishing" })} />);
    await user.click(screen.getByRole("button", { name: "取消构建" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "取消构建" }));
    expect(await within(dialog).findByText("构建已经结束，不能取消。")).toBeVisible();
  });

  it.each(["built", "succeeded", "failed", "cancelled"] as const)(
    "is hidden for a %s build",
    (status) => {
      wrap(<CancelBuildButton tenant="acme" build={build({ status })} />);
      expect(screen.queryByRole("button", { name: "取消构建" })).not.toBeInTheDocument();
    },
  );
});
