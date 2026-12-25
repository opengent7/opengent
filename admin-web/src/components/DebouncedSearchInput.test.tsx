import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
  useLocation,
} from "@tanstack/react-router";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { DebouncedSearchInput } from "./DebouncedSearchInput";

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

it("cancels pending drafts on back and forward and commits only the final trimmed value", async () => {
  vi.spyOn(window, "scrollTo").mockImplementation(() => {});
  const onCommit = vi.fn();
  const history = createMemoryHistory({ initialEntries: ["/?q=first", "/?q=second"] });
  function Search() {
    const value = useLocation({
      select: (location) => new URLSearchParams(location.searchStr).get("q") ?? undefined,
    });
    return (
      <DebouncedSearchInput
        className="w-64"
        value={value}
        placeholder="Search"
        onCommit={onCommit}
      />
    );
  }
  const router = createRouter({ routeTree: createRootRoute({ component: Search }), history });
  render(<RouterProvider router={router} />);
  const input = await screen.findByRole("textbox");
  expect(input).toHaveValue("second");
  vi.useFakeTimers();
  fireEvent.change(input, { target: { value: "draft" } });
  await act(async () => {
    history.back();
  });
  expect(input).toHaveValue("first");
  fireEvent.change(input, { target: { value: "another draft" } });
  await act(async () => {
    history.forward();
  });
  expect(input).toHaveValue("second");
  act(() => vi.advanceTimersByTime(500));
  expect(onCommit).not.toHaveBeenCalled();
  fireEvent.change(input, { target: { value: " final " } });
  act(() => vi.advanceTimersByTime(299));
  expect(onCommit).not.toHaveBeenCalled();
  act(() => vi.advanceTimersByTime(1));
  expect(onCommit).toHaveBeenCalledExactlyOnceWith("final");
});

it.each([
  { action: "clear", edits: [], expected: "" },
  { action: "delete", edits: [""], expected: "" },
  { action: "edit then delete", edits: ["beta", ""], expected: "" },
  { action: "return to alpha", edits: ["beta", "alpha"], expected: "alpha" },
  { action: "external navigation", edits: ["other"], expected: "beta" },
])(
  "keeps input, URL and results aligned during a delayed navigation: $action",
  async ({ action, edits, expected }) => {
    vi.spyOn(window, "scrollTo").mockImplementation(() => {});
    let release!: () => void;
    const delayed = new Promise<void>((resolve) => {
      release = resolve;
    });
    const history = createMemoryHistory({ initialEntries: ["/"] });
    const root = createRootRoute({
      validateSearch: (search) => ({ q: typeof search.q === "string" ? search.q : undefined }),
      beforeLoad: ({ search }) => (search.q === "alpha" ? delayed : undefined),
      component: Search,
    });
    const router = createRouter({ routeTree: root, history });
    const commit = vi.fn((q: string | undefined) =>
      router.navigate({ href: q ? "/?q=" + q : "/", replace: true }),
    );
    function Search() {
      const { q } = root.useSearch<typeof router>();
      return (
        <>
          <DebouncedSearchInput className="w-64" placeholder="Search" value={q} onCommit={commit} />
          <output>{["alpha", "beta"].filter((name) => name.includes(q ?? "")).join(",")}</output>
        </>
      );
    }
    render(<RouterProvider router={router} />);
    const input = await screen.findByRole("textbox");
    const type = (value: string) => fireEvent.change(input, { target: { value } });
    vi.useFakeTimers();
    type("alpha");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(300);
    });
    expect(commit).toHaveBeenCalledExactlyOnceWith("alpha");
    expect(router.state.status).toBe("pending");
    expect(screen.getByRole("status")).toHaveTextContent("alpha,beta");
    for (const edit of edits) type(edit);
    if (action === "clear") {
      fireEvent.click(screen.getByRole("button", { name: /清空|Clear/ }));
      expect(commit).toHaveBeenLastCalledWith(undefined);
    }
    if (action === "external navigation") {
      await act(async () => {
        await router.navigate({ href: "/?q=beta" });
      });
    }
    expect(input).toHaveValue(expected);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(300);
      release();
      await Promise.all(commit.mock.results.map((result) => result.value));
      await vi.advanceTimersByTimeAsync(300);
    });
    expect(input).toHaveValue(expected);
    expect(history.location.search).toBe(expected ? "?q=" + expected : "");
    expect(router.state.location.searchStr).toBe(history.location.search);
    expect(screen.getByRole("status").textContent).toBe(expected || "alpha,beta");
    expect(commit.mock.calls).toEqual(expected ? [["alpha"]] : [["alpha"], [undefined]]);
  },
);
