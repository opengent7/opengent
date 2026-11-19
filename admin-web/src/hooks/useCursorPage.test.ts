import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { prevOf, rememberPrev, useCursorPage } from "~/hooks/useCursorPage";

afterEach(() => sessionStorage.clear());

describe("useCursorPage", () => {
  it("goes forward and back across pages", () => {
    const setCursor = vi.fn();
    useCursorPage(undefined, setCursor, "p2").onNext();
    expect(setCursor).toHaveBeenLastCalledWith("p2");
    useCursorPage("p2", setCursor, "p3").onNext();
    expect(setCursor).toHaveBeenLastCalledWith("p3");

    useCursorPage("p3", setCursor, undefined).onPrev();
    expect(setCursor).toHaveBeenLastCalledWith("p2");
    useCursorPage("p2", setCursor, "p3").onPrev();
    expect(setCursor).toHaveBeenLastCalledWith(undefined);
  });

  it("keeps the previous page after a reload because it is stored per token", () => {
    rememberPrev("p3", "p2");
    expect(prevOf("p3")).toBe("p2");
  });

  it("falls back to the first page for a shared link without history", () => {
    const setCursor = vi.fn();
    const page = useCursorPage("unknown", setCursor, undefined);
    expect(page.hasPrev).toBe(true);
    page.onPrev();
    expect(setCursor).toHaveBeenLastCalledWith(undefined);
  });
});
