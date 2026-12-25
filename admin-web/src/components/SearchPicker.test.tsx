import { useState } from "react";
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

  it("points combobox aria-controls to the open listbox element", async () => {
    const user = userEvent.setup();
    render(
      <SearchPicker
        label="时区"
        placeholder="选择时区"
        value={null}
        options={[{ value: "UTC", label: "UTC" }]}
        search=""
        onSearchChange={() => undefined}
        onChange={() => undefined}
        emptyText="无结果"
      />,
    );

    const trigger = screen.getByRole("combobox", { name: "时区" });
    expect(trigger).not.toHaveAttribute("aria-controls");
    await user.click(trigger);

    const listbox = await screen.findByRole("listbox");
    expect(listbox.id).toBeTruthy();
    expect(trigger).toHaveAttribute("aria-controls", listbox.id);
  });

  it("caps large option lists while keeping the selected item visible and allowing search for any option", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const options = Array.from({ length: 200 }, (_, i) => ({
      value: `opt_${i}`,
      label: `Option ${i}`,
    }));

    function ControlledPicker() {
      const [search, setSearch] = useState("");
      const [selected, setSelected] = useState(options[180]!);
      return (
        <SearchPicker
          label="选项"
          placeholder="选择选项"
          value={selected}
          options={options}
          search={search}
          onSearchChange={setSearch}
          onChange={(o) => {
            setSelected(o);
            onChange(o);
          }}
          emptyText="无结果"
        />
      );
    }

    render(<ControlledPicker />);
    await user.click(screen.getByRole("combobox"));

    const initialOptions = await screen.findAllByRole("option");
    expect(initialOptions).toHaveLength(60);
    expect(screen.getByRole("option", { name: "Option 180" })).toBeVisible();
    expect(screen.queryByRole("option", { name: "Option 185" })).toBeNull();
    expect(screen.getByText(/60.*200/)).toBeVisible();

    const searchInput = screen.getByPlaceholderText(/搜索|Search/);
    await user.type(searchInput, "Option 185");
    const targetOption = await screen.findByRole("option", { name: "Option 185" });
    await user.click(targetOption);
    expect(onChange).toHaveBeenCalledWith({ value: "opt_185", label: "Option 185" });
  });
});
