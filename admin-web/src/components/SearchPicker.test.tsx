import { FilterSelect } from "~/components/FilterSelect";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { fireEvent } from "@testing-library/react";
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

it.each([60, 10000])("selects and clears with %i options", async (count) => {
  const options = Array.from({ length: count }, (_, i) => ({
    value: String(i),
    label: "Option " + i,
    disabled: i === 0,
  }));
  const change = vi.fn();
  const open = vi.fn();
  const user = userEvent.setup();
  const value = String(count - 1);
  const props = { options, value, onChange: change, label: "Choice" };
  const view = render(<OptionSelect {...props} onOpenChange={open} disabled />);
  const trigger = screen.getByRole("combobox", { name: "Choice" });
  expect(trigger).toBeDisabled();
  view.rerender(<OptionSelect {...props} onOpenChange={open} />);
  expect(trigger).toHaveTextContent("Option " + value);
  trigger.focus();
  await user.keyboard("{Enter}");
  expect(open.mock.calls[0]?.[0]).toBe(true);
  expect((await screen.findAllByRole("option")).length).toBeLessThanOrEqual(60);
  expect(screen.getByRole("option", { name: "Option 0" })).toHaveAttribute("aria-disabled", "true");
  if (count > 60) {
    fireEvent.change(screen.getByPlaceholderText(/搜索|Search/), {
      target: { value: "Option 9998" },
    });
    await user.keyboard("{Enter}");
  } else await user.click(screen.getByRole("option", { name: "Option 58" }));
  expect(change).toHaveBeenCalledWith(String(count - 2));
  expect(open.mock.calls.at(-1)?.[0]).toBe(false);
  view.unmount();
  render(<FilterSelect {...props} allLabel="All" />);
  const filter = screen.getByRole("combobox", { name: "Choice" });
  expect(filter).toHaveTextContent("Option " + value);
  filter.focus();
  await user.keyboard("{Enter}");
  expect((await screen.findAllByRole("option")).length).toBeLessThanOrEqual(61);
  await user.click(screen.getByRole("option", { name: "All" }));
  expect(change).toHaveBeenLastCalledWith(undefined);
});

it("counts 50k matches without allocating a filtered result and pins the last selection", async () => {
  const options = Array.from({ length: 50000 }, (_, i) => ({
    value: String(i),
    label: "Item " + i,
  }));
  const filter = vi.spyOn(options, "filter");
  render(
    <SearchPicker
      label="Choices"
      value={options.at(-1)!}
      options={options}
      search="ITEM"
      onSearchChange={vi.fn()}
      onChange={vi.fn()}
      placeholder=""
      emptyText="empty"
    />,
  );
  await userEvent.setup().click(screen.getByRole("combobox"));
  expect(await screen.findAllByRole("option")).toHaveLength(60);
  expect(screen.getByRole("option", { name: "Item 49999" })).toBeVisible();
  expect(screen.getByText(/50,?000/)).toBeVisible();
  expect(filter).not.toHaveBeenCalled();
});

it("preserves placeholder and keyboard selection of an empty value in a large select", async () => {
  const options = Array.from({ length: 100 }, (_, i) => ({
    value: i ? String(i) : "",
    label: "Choice " + i,
  }));
  const change = vi.fn();
  render(
    <OptionSelect
      label="List"
      placeholder="Choose"
      options={options}
      value={undefined}
      onChange={change}
    />,
  );
  const button = screen.getByRole("combobox");
  expect(button).toHaveTextContent("Choose");
  const user = userEvent.setup();
  await user.click(button);
  await user.keyboard("{Enter}");
  expect(change).toHaveBeenCalledWith("");
});
