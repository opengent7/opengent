import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

const searchPickerLoaded = vi.hoisted(() => vi.fn());

vi.mock("~/components/SearchPicker", async (importOriginal) => {
  searchPickerLoaded();
  return importOriginal<typeof import("~/components/SearchPicker")>();
});

import { FilterSelect } from "~/components/FilterSelect";
import {
  clearLazyChunkCacheForTest,
  setLazyChunkInterceptorForTest,
} from "~/components/LazyChunkBoundary";

function makeOptions(count: number) {
  return Array.from({ length: count }, (_, i) => ({
    value: `opt_${i + 1}`,
    label: `Option ${i + 1}`,
  }));
}

afterEach(() => {
  setLazyChunkInterceptorForTest(null);
  clearLazyChunkCacheForTest();
  searchPickerLoaded.mockClear();
  vi.unstubAllGlobals();
});

describe("FilterSelect lazy SearchableSelect threshold", () => {
  it("renders native Select without loading SearchPicker when options.length <= 60", async () => {
    const onChange = vi.fn();
    const user = userEvent.setup();

    render(
      <FilterSelect
        label="Project filter"
        allLabel="All projects"
        value={undefined}
        options={makeOptions(60)}
        onChange={onChange}
      />,
    );

    const trigger = screen.getByRole("combobox", { name: "Project filter" });
    expect(trigger).toBeVisible();
    expect(searchPickerLoaded).not.toHaveBeenCalled();

    await user.click(trigger);
    await user.click(await screen.findByRole("option", { name: "Option 1" }));
    expect(onChange).toHaveBeenCalledWith("opt_1");
    expect(searchPickerLoaded).not.toHaveBeenCalled();
  });

  it("lazy-loads SearchableSelect only when options.length > 60 and handles selection + reset to all", async () => {
    vi.stubGlobal(
      "ResizeObserver",
      class {
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    );
    Element.prototype.scrollIntoView ??= () => {};

    const onChange = vi.fn();
    const user = userEvent.setup();

    render(
      <FilterSelect
        label="Large filter"
        allLabel="All items"
        value="opt_2"
        options={makeOptions(61)}
        onChange={onChange}
      />,
    );

    const trigger = await screen.findByRole("combobox", { name: "Large filter" });
    expect(trigger).toBeVisible();
    await waitFor(() => expect(searchPickerLoaded).toHaveBeenCalled());

    await user.click(trigger);
    await user.click(await screen.findByText("All items"));
    expect(onChange).toHaveBeenCalledWith(undefined);
  });

  it("falls back safely to capped native Select when SearchPicker chunk fails to load and upgrades on online recovery", async () => {
    vi.stubGlobal(
      "ResizeObserver",
      class {
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    );
    Element.prototype.scrollIntoView ??= () => {};

    let allowLoad = false;
    setLazyChunkInterceptorForTest(() => {
      if (!allowLoad) {
        return Promise.reject(new TypeError("Failed to fetch SearchPicker chunk"));
      }
      return null;
    });

    const onChange = vi.fn();
    const user = userEvent.setup();

    render(
      <div>
        <div data-testid="toolbar-sibling">Toolbar healthy</div>
        <FilterSelect
          label="Offline large filter"
          allLabel="All items"
          value="opt_115"
          options={makeOptions(120)}
          onChange={onChange}
        />
      </div>,
    );

    const fallbackTrigger = await screen.findByRole("combobox", { name: "Offline large filter" });
    expect(screen.getByTestId("toolbar-sibling")).toBeVisible();
    expect(fallbackTrigger).toHaveTextContent("Option 115");

    await user.click(fallbackTrigger);
    const fallbackOptions = await screen.findAllByRole("option");
    expect(fallbackOptions.length).toBeLessThanOrEqual(62);
    expect(screen.getByRole("option", { name: "Option 115" })).toBeVisible();
    await user.click(screen.getByRole("option", { name: "All items" }));
    expect(onChange).toHaveBeenCalledWith(undefined);

    allowLoad = true;
    act(() => {
      window.dispatchEvent(new Event("online"));
    });

    const upgradedTrigger = await screen.findByRole("combobox", { name: "Offline large filter" });
    await user.click(upgradedTrigger);
    expect(await screen.findByPlaceholderText(/搜索|Search/)).toBeVisible();
  });

  it("recovers via trigger focus using the shared loader with strictly two invocations total", async () => {
    vi.stubGlobal(
      "ResizeObserver",
      class {
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    );
    Element.prototype.scrollIntoView ??= () => {};

    let calls = 0;
    setLazyChunkInterceptorForTest((load) => {
      calls += 1;
      if (calls === 1) {
        return Promise.reject(new TypeError("Transient network drop"));
      }
      return load();
    });

    const user = userEvent.setup();

    render(
      <FilterSelect
        label="Focus recovery filter"
        allLabel="All items"
        value="opt_90"
        options={makeOptions(100)}
        onChange={vi.fn()}
      />,
    );

    const fallbackTrigger = await screen.findByRole("combobox", { name: "Focus recovery filter" });
    expect(calls).toBe(1);

    fireEvent.focus(fallbackTrigger);

    await waitFor(() => expect(calls).toBe(2));
    const upgradedTrigger = await screen.findByRole("combobox", { name: "Focus recovery filter" });
    await user.click(upgradedTrigger);
    expect(await screen.findByPlaceholderText(/搜索|Search/)).toBeVisible();
    expect(calls).toBe(2);
  });
});
