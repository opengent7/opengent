import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentType } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";

type SampleProps = { label: string };

function SampleDialog({ label }: SampleProps) {
  return <div role="dialog">{label}</div>;
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("LazyDialogBoundary", () => {
  it("shows a visible loading dialog during slow chunk load and resolves into the loaded dialog", async () => {
    let resolveChunk!: (mod: { default: ComponentType<SampleProps> }) => void;
    const load = vi.fn(
      () =>
        new Promise<{ default: ComponentType<SampleProps> }>((resolve) => {
          resolveChunk = resolve;
        }),
    );

    render(
      <LazyDialogBoundary load={load} componentProps={{ label: "已加载内容" }} onClose={vi.fn()} />,
    );

    const loadingDialog = await screen.findByRole("dialog", { name: "加载中" });
    expect(loadingDialog).toHaveAttribute("aria-busy", "true");

    resolveChunk({ default: SampleDialog });
    expect(await screen.findByText("已加载内容")).toBeVisible();
  });

  it("allows closing while the lazy chunk is still loading", async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    const load = vi.fn(() => new Promise<{ default: ComponentType<SampleProps> }>(() => {}));

    render(
      <LazyDialogBoundary load={load} componentProps={{ label: "不会出现" }} onClose={onClose} />,
    );

    const loadingDialog = await screen.findByRole("dialog", { name: "加载中" });
    await user.click(within(loadingDialog).getByRole("button", { name: "取消" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("catches chunk load failure locally without crashing siblings and retries with a fresh import", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const user = userEvent.setup();
    let attempt = 0;
    const load = vi.fn(async () => {
      attempt += 1;
      if (attempt === 1) {
        throw new TypeError("Failed to fetch dynamically imported module");
      }
      return { default: SampleDialog };
    });

    render(
      <div>
        <div data-testid="page-sibling">页面主体正常</div>
        <LazyDialogBoundary
          load={load}
          componentProps={{ label: "重试成功内容" }}
          onClose={vi.fn()}
        />
      </div>,
    );

    const errorDialog = await screen.findByRole("dialog", { name: "加载失败" });
    expect(screen.getByTestId("page-sibling")).toBeVisible();
    expect(within(errorDialog).getByRole("alert")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(1);

    await user.click(within(errorDialog).getByRole("button", { name: "重试" }));
    expect(await screen.findByText("重试成功内容")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it("clears failed cache entry so closing and reopening retries cleanly", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    let attempt = 0;
    const load = vi.fn(async () => {
      attempt += 1;
      if (attempt === 1) {
        throw new Error("chunk unavailable");
      }
      return { default: SampleDialog };
    });

    const { rerender } = render(
      <LazyDialogBoundary
        load={load}
        componentProps={{ label: "重新打开成功" }}
        onClose={vi.fn()}
      />,
    );

    expect(await screen.findByRole("dialog", { name: "加载失败" })).toBeVisible();
    expect(load).toHaveBeenCalledTimes(1);

    rerender(<div />);
    rerender(
      <LazyDialogBoundary
        load={load}
        componentProps={{ label: "重新打开成功" }}
        onClose={vi.fn()}
      />,
    );

    expect(await screen.findByText("重新打开成功")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(2);
  });
});
