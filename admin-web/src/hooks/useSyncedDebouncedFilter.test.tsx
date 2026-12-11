import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";

describe("useSyncedDebouncedFilter", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("debounces user typing, preserves spaces while editing, and trims on commit", () => {
    const onCommit = vi.fn();
    const { result } = renderHook(({ url }) => useSyncedDebouncedFilter(url, onCommit, 300), {
      initialProps: { url: undefined as string | undefined },
    });

    act(() => result.current.onChange("claude "));
    expect(result.current.text).toBe("claude ");
    expect(onCommit).not.toHaveBeenCalled();

    act(() => vi.advanceTimersByTime(300));
    expect(onCommit).toHaveBeenCalledTimes(1);
    expect(onCommit).toHaveBeenCalledWith("claude");
    // Input keeps trailing space without jumping cursor.
    expect(result.current.text).toBe("claude ");
  });

  it("syncs local input when URL changes externally and cancels pending commits", () => {
    const onCommit = vi.fn();
    const { result, rerender } = renderHook(
      ({ url }) => useSyncedDebouncedFilter(url, onCommit, 300),
      { initialProps: { url: "alice" as string | undefined } },
    );

    act(() => result.current.onChange("bob"));
    expect(result.current.text).toBe("bob");

    // External navigation (e.g. clicking sidebar link or browser Back) resets URL to undefined.
    rerender({ url: undefined });
    expect(result.current.text).toBe("");

    act(() => vi.advanceTimersByTime(500));
    expect(onCommit).not.toHaveBeenCalled();
  });

  it("clears immediately without re-applying the previous value after debounce", () => {
    const onCommit = vi.fn();
    const { result, rerender } = renderHook(
      ({ url }) => useSyncedDebouncedFilter(url, onCommit, 300),
      { initialProps: { url: "alice" as string | undefined } },
    );

    act(() => result.current.onChange("alice-edited"));
    act(() => result.current.clear());

    expect(result.current.text).toBe("");
    expect(onCommit).toHaveBeenCalledTimes(1);
    expect(onCommit).toHaveBeenCalledWith(undefined);

    rerender({ url: undefined });
    act(() => vi.advanceTimersByTime(500));
    expect(onCommit).toHaveBeenCalledTimes(1);
  });

  it("preserves keystrokes typed while a debounced commit is still landing in the URL", () => {
    const onCommit = vi.fn();
    const { result, rerender } = renderHook(
      ({ url }) => useSyncedDebouncedFilter(url, onCommit, 300),
      { initialProps: { url: undefined as string | undefined } },
    );

    act(() => result.current.onChange("ab"));
    act(() => vi.advanceTimersByTime(300));
    expect(onCommit).toHaveBeenCalledWith("ab");

    // Before async navigation updates the URL prop, the user keeps typing "c".
    act(() => result.current.onChange("abc"));
    expect(result.current.text).toBe("abc");

    // Now the earlier "ab" commit lands in the URL; it must NOT clobber "abc" or cancel its commit.
    rerender({ url: "ab" });
    expect(result.current.text).toBe("abc");

    act(() => vi.advanceTimersByTime(300));
    expect(onCommit).toHaveBeenCalledTimes(2);
    expect(onCommit).toHaveBeenLastCalledWith("abc");
  });
});
