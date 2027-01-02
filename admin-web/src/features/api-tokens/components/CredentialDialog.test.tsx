import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { ApiError } from "~/api/client";
import { CredentialDialog } from "~/features/api-tokens/components/CredentialDialog";
import { SecretOnceDialog } from "~/features/api-tokens/components/SecretOnceDialog";

afterEach(() => vi.restoreAllMocks());

it("shows and copies a created token once, then discards it on dismissal without caching it", async () => {
  const user = userEvent.setup();
  const secret = "ogt_one-time-test-credential";
  const create = vi.fn().mockResolvedValue(secret);
  const onClose = vi.fn();
  const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
  const client = new QueryClient();
  const { unmount } = render(
    <QueryClientProvider client={client}>
      <CredentialDialog title="创建 API Token" showScopes onCreate={create} onClose={onClose} />
    </QueryClientProvider>,
  );

  expect(screen.queryByDisplayValue(secret)).not.toBeInTheDocument();
  expect(screen.getByLabelText("有效期（天）")).toHaveValue(90);
  await fillInput(user, screen.getByLabelText("名称"), "deploy");
  await user.click(screen.getByRole("checkbox", { name: "写" }));
  await user.click(screen.getByRole("button", { name: "创建" }));

  expect(await screen.findByDisplayValue(secret)).toHaveAttribute("readonly");
  expect(screen.getByText("请立即复制此令牌，关闭后将无法再次查看。")).toBeVisible();
  expect(create).toHaveBeenCalledExactlyOnceWith({
    name: "deploy",
    scopes: ["read", "write"],
    expires_in_days: 90,
    overlap_hours: undefined,
  });
  await user.click(screen.getByRole("button", { name: "复制" }));
  expect(copy).toHaveBeenCalledExactlyOnceWith(secret);
  await user.click(screen.getByRole("button", { name: "完成" }));
  expect(onClose).toHaveBeenCalledOnce();
  expect(screen.queryByDisplayValue(secret)).not.toBeInTheDocument();
  expect(client.getMutationCache().getAll()).toHaveLength(0);
  expect(client.getQueryCache().getAll()).toHaveLength(0);
  expect(localStorage.length).toBe(0);

  unmount();
  render(
    <CredentialDialog title="创建 API Token" showScopes onCreate={create} onClose={onClose} />,
  );
  expect(screen.getByLabelText("名称")).toHaveValue("");
  expect(screen.queryByDisplayValue(secret)).not.toBeInTheDocument();
  expect(create).toHaveBeenCalledOnce();
});

it("validates name, scope and expiry before creating a token and renders API errors by code", async () => {
  const user = userEvent.setup();
  const create = vi
    .fn()
    .mockRejectedValue(
      new ApiError(403, "PERMISSION_DENIED", "Untranslated server error", {}, "req_token_test"),
    );
  render(
    <CredentialDialog title="创建 API Token" showScopes onCreate={create} onClose={vi.fn()} />,
  );

  await user.click(screen.getByRole("button", { name: "创建" }));
  expect(await screen.findByText("请输入 1 至 100 个字符的名称。")).toBeVisible();
  await fillInput(user, screen.getByLabelText("名称"), "deploy");
  await user.click(screen.getByRole("checkbox", { name: "读" }));
  await user.clear(screen.getByLabelText("有效期（天）"));
  await fillInput(user, screen.getByLabelText("有效期（天）"), "366");
  await user.click(screen.getByRole("button", { name: "创建" }));
  expect(await screen.findByText("请至少选择一项权限范围。")).toBeVisible();
  expect(screen.getByText("请输入 1 至 365 之间的整数天数。")).toBeVisible();
  expect(create).not.toHaveBeenCalled();

  await user.click(screen.getByRole("checkbox", { name: "读" }));
  await user.clear(screen.getByLabelText("有效期（天）"));
  await fillInput(user, screen.getByLabelText("有效期（天）"), "1");
  await user.click(screen.getByRole("button", { name: "创建" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("没有权限执行该操作。");
  expect(screen.getByRole("alert")).toHaveTextContent("req_token_test");
  expect(screen.queryByText("Untranslated server error")).not.toBeInTheDocument();
  expect(screen.getByRole("dialog")).toBeVisible();
});

it("defaults rotation overlap to 24 hours and rejects a value beyond seven days", async () => {
  const user = userEvent.setup();
  const create = vi.fn().mockResolvedValue("ogt_rotated-key");
  render(<CredentialDialog title="轮换 Key" rotate onCreate={create} onClose={vi.fn()} />);
  expect(screen.getByLabelText("重叠期（小时）")).toHaveValue(24);
  expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
  await fillInput(user, screen.getByLabelText("名称"), "rotation");
  await user.clear(screen.getByLabelText("重叠期（小时）"));
  await fillInput(user, screen.getByLabelText("重叠期（小时）"), "169");
  await user.click(screen.getByRole("button", { name: "轮换" }));
  expect(await screen.findByText("请输入 0 至 168 之间的整数小时数。")).toBeVisible();
  expect(create).not.toHaveBeenCalled();
  await user.clear(screen.getByLabelText("重叠期（小时）"));
  await fillInput(user, screen.getByLabelText("重叠期（小时）"), "0");
  await user.click(screen.getByRole("button", { name: "轮换" }));
  expect(await screen.findByDisplayValue("ogt_rotated-key")).toBeVisible();
  expect(create).toHaveBeenCalledWith(expect.objectContaining({ overlap_hours: 0 }));
});

it("retains manual copying after clipboard failure and clears the field on Escape", async () => {
  const user = userEvent.setup();
  const onClose = vi.fn();
  vi.spyOn(navigator.clipboard, "writeText").mockRejectedValue(new Error("unavailable"));
  render(<SecretOnceDialog value="ogt_copy-fallback" onClose={onClose} />);
  await user.click(screen.getByRole("button", { name: "复制" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("复制失败，请选中令牌手动复制。");
  expect(screen.getByDisplayValue("ogt_copy-fallback")).toBeVisible();
  await user.keyboard("{Escape}");
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
  expect(screen.queryByDisplayValue("ogt_copy-fallback")).not.toBeInTheDocument();
});
