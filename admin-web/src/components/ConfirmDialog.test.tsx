import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import "~/i18n";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("ConfirmDialog", () => {
  it("normalizes copied leading/trailing, non-breaking, and collapsed spaces when confirming", async () => {
    const onConfirm = vi.fn().mockResolvedValue(undefined);
    const onOpenChange = vi.fn();

    render(
      <ConfirmDialog
        open
        onOpenChange={onOpenChange}
        title="删除供应商配置或连接"
        description="将删除 Modelflare  (OpenAI)"
        confirmLabel="删除"
        destructive
        typeToConfirm="Modelflare  (OpenAI)"
        onConfirm={onConfirm}
      />,
    );

    const input = await screen.findByRole("textbox");
    const confirmBtn = screen.getByRole("button", { name: "删除" });
    expect(confirmBtn).toBeDisabled();

    // Wrong name remains blocked.
    fireEvent.change(input, { target: { value: "Modelflare" } });
    expect(confirmBtn).toBeDisabled();

    // Leading/trailing space + collapsed single space + NBSP + zero-width char unlocks delete.
    fireEvent.change(input, { target: { value: " \u200BModelflare\u00A0(OpenAI) " } });
    expect(confirmBtn).not.toBeDisabled();

    fireEvent.click(confirmBtn);
    await waitFor(() => expect(onConfirm).toHaveBeenCalledTimes(1));
  });

  it("supports one-click copy and Enter key submission", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });
    const onConfirm = vi.fn().mockResolvedValue(undefined);

    render(
      <ConfirmDialog
        open
        onOpenChange={() => undefined}
        title="删除供应商配置或连接"
        description="desc"
        confirmLabel="删除"
        destructive
        typeToConfirm="Modelflare (OpenAI)"
        onConfirm={onConfirm}
      />,
    );

    const copyBtn = await screen.findByRole("button", { name: /复制|Copy/ });
    fireEvent.click(copyBtn);
    await waitFor(() => expect(writeText).toHaveBeenCalledWith("Modelflare (OpenAI)"));

    const input = screen.getByRole("textbox");
    fireEvent.change(input, { target: { value: "Modelflare (OpenAI) " } });
    fireEvent.keyDown(input, { key: "Enter" });
    await waitFor(() => expect(onConfirm).toHaveBeenCalledTimes(1));
  });

  it("blocks dismissal while onConfirm is in-flight and avoids duplicate inline alerts when error prop is omitted", async () => {
    let rejectConfirm!: (err: Error) => void;
    const onConfirm = vi.fn(
      () =>
        new Promise<void>((_, reject) => {
          rejectConfirm = reject;
        }),
    );
    const onOpenChange = vi.fn();

    render(
      <ConfirmDialog
        open
        onOpenChange={onOpenChange}
        title="删除密钥"
        description="将永久删除"
        confirmLabel="删除"
        destructive
        onConfirm={onConfirm}
      />,
    );

    const confirmBtn = await screen.findByRole("button", { name: "删除" });
    const cancelBtn = screen.getByRole("button", { name: "取消" });
    fireEvent.click(confirmBtn);

    await waitFor(() => expect(cancelBtn).toBeDisabled());
    expect(confirmBtn).toBeDisabled();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(onOpenChange).not.toHaveBeenCalled();

    rejectConfirm(new Error("boom"));
    await waitFor(() => expect(cancelBtn).not.toBeDisabled());
    expect(onOpenChange).not.toHaveBeenCalled();
    // 调用方使用 useApiMutation toast 时不重复渲染内联 alert。
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("renders a single inline alert when caller passes explicit error prop", async () => {
    render(
      <ConfirmDialog
        open
        onOpenChange={() => undefined}
        title="删除密钥"
        description="将永久删除"
        confirmLabel="删除"
        error={<div role="alert">Explicit error</div>}
        onConfirm={() => Promise.resolve()}
      />,
    );

    const alerts = await screen.findAllByRole("alert");
    expect(alerts).toHaveLength(1);
    expect(alerts[0]).toHaveTextContent("Explicit error");
  });
});
