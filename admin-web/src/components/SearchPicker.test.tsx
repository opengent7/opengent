import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { SearchPicker } from "~/components/SearchPicker";
import "~/i18n";

beforeAll(() => {
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
  if (!Element.prototype.scrollIntoView) {
    Element.prototype.scrollIntoView = () => {};
  }
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("SearchPicker", () => {
  it("shows an error alert with retry instead of emptyText when loading fails", async () => {
    const user = userEvent.setup();
    const onRetry = vi.fn();

    render(
      <SearchPicker
        label="成员"
        placeholder="选择成员"
        value={null}
        options={[]}
        search=""
        onSearchChange={() => undefined}
        onChange={() => undefined}
        error={new Error("network down")}
        onRetry={onRetry}
        emptyText="没有匹配的成员"
      />,
    );

    await user.click(screen.getByRole("combobox"));
    expect(await screen.findByRole("alert")).toBeVisible();
    expect(screen.queryByText("没有匹配的成员")).toBeNull();

    await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });
});
