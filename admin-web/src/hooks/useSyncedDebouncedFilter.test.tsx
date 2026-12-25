import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { act, fireEvent, render, renderHook, screen } from "@testing-library/react";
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

    act(() => result.current.onChange("abc"));
    expect(result.current.text).toBe("abc");

    rerender({ url: "ab" });
    expect(result.current.text).toBe("abc");

    act(() => vi.advanceTimersByTime(300));
    expect(onCommit).toHaveBeenCalledTimes(2);
    expect(onCommit).toHaveBeenLastCalledWith("abc");
  });
});

function navigationGate() {
  let release!: () => void;
  const promise = new Promise<void>((resolve) => {
    release = resolve;
  });
  return { promise, release };
}

describe("parent filter resets during navigation", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it.each([
    { start: "pending", next: "alpha", timing: "before typing" },
    { start: "pending", next: "alpha", timing: "during debounce" },
    { start: "pending", next: "alpha", timing: "after debounce" },
    { start: "settled", next: "alpha", timing: "after debounce" },
    { start: "settled", next: "alpha", timing: "during debounce" },
    { start: "pending", next: "", timing: "during debounce" },
    { start: "settled", next: "beta", timing: "during debounce" },
    { start: "empty", next: "alpha", timing: "during debounce" },
  ])(
    "resets $start search then types '$next' (reset resolves $timing)",
    async ({ start, next, timing }) => {
      vi.spyOn(window, "scrollTo").mockImplementation(() => {});
      const firstSearch = navigationGate();
      const reset = navigationGate();
      let resetting = false;
      const history = createMemoryHistory({
        initialEntries: [start === "settled" ? "/?q=alpha" : "/"],
      });
      const root = createRootRoute({
        validateSearch: (search) => ({ q: typeof search.q === "string" ? search.q : undefined }),
        beforeLoad: ({ search }) => {
          if (resetting && !search.q) return reset.promise;
          if (!resetting && start === "pending" && search.q === "alpha") return firstSearch.promise;
        },
        component: Search,
      });
      const router = createRouter({ routeTree: root, history });
      const commit = vi.fn((q: string | undefined) =>
        router.navigate({ href: q ? "/?q=" + q : "/", replace: true }),
      );
      function Search() {
        const { q } = root.useSearch<typeof router>();
        const filter = useSyncedDebouncedFilter(q, commit);
        return (
          <>
            <input value={filter.text} onChange={(event) => filter.onChange(event.target.value)} />
            <button
              onClick={() => {
                filter.resetDraft();
                resetting = true;
                void router.navigate({ href: "/", replace: true });
              }}
            >
              Reset filters
            </button>
            <output>{q ?? "all"}</output>
          </>
        );
      }
      render(<RouterProvider router={router} />);
      const input = await screen.findByRole("textbox");
      vi.useFakeTimers();
      const type = (value: string) => fireEvent.change(input, { target: { value } });
      const debounce = () =>
        act(async () => {
          await vi.advanceTimersByTimeAsync(300);
        });
      if (start === "pending") {
        type("alpha");
        await debounce();
        expect(commit).toHaveBeenCalledExactlyOnceWith("alpha");
        expect(router.state.status).toBe("pending");
      }
      fireEvent.click(screen.getByRole("button"));
      expect(input).toHaveValue("");
      await act(async () => {
        firstSearch.release();
      });
      expect(input).toHaveValue("");
      if (start === "settled") expect(screen.getByRole("status")).toHaveTextContent("alpha");
      if (timing === "before typing")
        await act(async () => {
          reset.release();
        });
      if (next) type(next);
      if (timing === "during debounce")
        await act(async () => {
          reset.release();
        });
      await debounce();
      await act(async () => {
        reset.release();
        await Promise.all(commit.mock.results.map((result) => result.value));
      });
      expect(commit.mock.calls.flat()).toEqual(
        [start === "pending" ? "alpha" : "", next].filter(Boolean),
      );
      expect(input).toHaveValue(next);
      expect(history.location.search).toBe(next ? "?q=" + next : "");
      expect(router.state.location.searchStr).toBe(history.location.search);
      expect(screen.getByRole("status").textContent).toBe(next || "all");
    },
  );
});
