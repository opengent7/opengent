import { FilterSelect } from "~/components/FilterSelect";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { fireEvent } from "@testing-library/react";
import { useState } from "react";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import {
  filterSearchPickerOptions,
  indexSearchPickerOptions,
  SearchPicker,
} from "~/components/SearchPicker";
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
    await fillInput(user, searchInput, "Option 185");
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
  const filter = await screen.findByRole("combobox", { name: "Choice" });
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

it.each([60, 61])("echoes unknown values and sentinels at %i options", async (count) => {
  const options = Array.from({ length: count }, (_, i) => ({
    label: "Choice " + i,
    value: String(i),
  }));
  const props = { label: "Test", options, onChange: vi.fn() };
  const view = render(<FilterSelect {...props} allLabel="All" />);
  await screen.findByRole("combobox");
  for (const value of ["missing", "", "__all__", undefined]) {
    view.rerender(<FilterSelect {...props} value={value} allLabel="All" />);
    expect((await screen.findByRole("combobox")).firstElementChild?.textContent).toBe(
      value === undefined || value === "__all__" ? "All" : value,
    );
    view.rerender(<OptionSelect {...props} value={value} placeholder="Choose" />);
    expect(screen.getByRole("combobox").firstElementChild?.textContent).toBe(value || "Choose");
  }
  const withEmpty = [{ value: "", label: "Default" }, ...options.slice(1)];
  view.rerender(<OptionSelect {...props} options={withEmpty} value="" placeholder="Choose" />);
  expect(screen.getByRole("combobox")).toHaveTextContent("Choose");
  view.rerender(<OptionSelect {...props} options={withEmpty} value="" />);
  expect(screen.getByRole("combobox")).toHaveTextContent("Default");
});

it.each(["value", "label"])("puts an exact %s before 60 substring matches", async (field) => {
  const options = Array.from({ length: 60 }, (_, i) => ({ label: "Entry " + i, value: "v1" + i }));
  options.push(
    field === "value" ? { value: "v1", label: "Exact" } : { value: "exact", label: "V1" },
  );
  const onChange = vi.fn();
  const user = userEvent.setup();
  render(<OptionSelect options={options} label="Choice" value="v159" onChange={onChange} />);
  await user.click(screen.getByRole("combobox"));
  const input = screen.getByPlaceholderText("输入关键词搜索…");
  await fillInput(user, input, "v1");
  expect(screen.getAllByRole("option")[0]).toHaveTextContent(options[60]!.label);
  await user.keyboard("{Enter}");
  expect(onChange).toHaveBeenCalledWith(options[60]!.value);
});

it("expands duplicate labels in batches and resets on query changes and close", async () => {
  const options = Array.from({ length: 125 }, (_, i) => ({ value: String(i), label: "Repeated" }));
  const user = userEvent.setup();
  const onChange = vi.fn();
  render(<FilterSelect label="Choices" options={options} allLabel="All" onChange={onChange} />);
  const trigger = await screen.findByRole("combobox");
  await user.click(trigger);
  const input = screen.getByPlaceholderText("输入关键词搜索…");
  const more = () => screen.getByRole("button", { name: "显示更多" });
  await user.click(more());
  expect(screen.getAllByRole("option")).toHaveLength(120);
  fireEvent.change(input, { target: { value: "Repeated" } });
  expect(screen.getAllByRole("option")).toHaveLength(60);
  await user.click(more());
  await user.keyboard("{Escape}");
  await user.click(trigger);
  expect(screen.getAllByRole("option")).toHaveLength(60);
  await user.click(more());
  await user.click(more());
  expect(screen.queryByRole("button", { name: "显示更多" })).toBeNull();
  await user.click(screen.getAllByRole("option").at(-1)!);
  expect(onChange).toHaveBeenCalledWith("124");
});

it.each([0, -1, NaN, Infinity, 2.9])("normalizes the visible limit %s", async (limit) => {
  const options = Array.from({ length: 80 }, (_, i) => ({ value: String(i), label: String(i) }));
  render(
    <SearchPicker
      options={options}
      value={options.at(-1)!}
      label="Choice"
      maxVisible={limit}
      placeholder=""
      search=""
      onSearchChange={vi.fn()}
      onChange={vi.fn()}
      emptyText="none"
    />,
  );
  await userEvent.setup().click(screen.getByRole("combobox"));
  expect(screen.getAllByRole("option")).toHaveLength(limit === 2.9 ? 2 : 60);
  expect(screen.getByRole("option", { name: "79" })).toBeVisible();
});

it("WeakMap-caches normalized options and keeps ArrowDown navigation synced with aria-activedescendant", async () => {
  const options = Array.from({ length: 200 }, (_, i) => ({
    value: `val_${i}`,
    label: `Option ${i}`,
    disabled: i === 1,
  }));

  const firstIndex = indexSearchPickerOptions(options);
  const secondIndex = indexSearchPickerOptions(options);
  expect(secondIndex).toBe(firstIndex);

  const closedRes = filterSearchPickerOptions(false, options, "Option", undefined, true, 60, 60);
  expect(closedRes.visibleOptions).toHaveLength(0);
  expect(closedRes.total).toBe(0);

  const openRes = filterSearchPickerOptions(true, options, "option 199", undefined, true, 60, 60);
  expect(openRes.visibleOptions).toEqual([options[199]]);
  expect(openRes.enabledIndices).toEqual([0]);

  const onChange = vi.fn();
  const user = userEvent.setup();
  render(
    <SearchPicker
      label="Large"
      placeholder="Pick"
      value={null}
      options={options}
      search=""
      onSearchChange={vi.fn()}
      onChange={onChange}
      emptyText="none"
    />,
  );

  await user.click(screen.getByRole("combobox"));
  const input = await screen.findByPlaceholderText(/搜索|Search/);
  const renderedOptions = screen.getAllByRole("option");
  expect(input).toHaveAttribute("aria-activedescendant", renderedOptions[0]!.id);

  await user.keyboard("{ArrowDown}");
  expect(input).toHaveAttribute("aria-activedescendant", renderedOptions[2]!.id);
  expect(renderedOptions[2]).toHaveAttribute("aria-selected", "true");
  expect(renderedOptions[0]).toHaveAttribute("aria-selected", "false");

  await user.keyboard("{Enter}");
  expect(onChange).toHaveBeenCalledWith(options[2]);
});
