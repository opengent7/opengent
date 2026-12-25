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
