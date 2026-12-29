import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import "~/i18n";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function ControlledSearchPicker({
  options,
  initial = null,
  onChange = vi.fn(),
  clientFilter = true,
  emptyText = "无匹配结果",
}: {
  options: SearchPickerOption[];
  initial?: SearchPickerOption | null;
  onChange?: (opt: SearchPickerOption) => void;
  clientFilter?: boolean;
  emptyText?: string;
}) {
  const [search, setSearch] = useState("");
  const [value, setValue] = useState<SearchPickerOption | null>(initial);
  return (
    <SearchPicker
      label="环境"
      placeholder="选择环境"
      value={value}
      options={options}
      search={search}
      onSearchChange={setSearch}
      onChange={(opt) => {
        setValue(opt);
        onChange(opt);
      }}
      clientFilter={clientFilter}
      emptyText={emptyText}
    />
  );
}

describe("SearchPicker native keyboard & a11y navigation", () => {
  it("supports ArrowDown, ArrowUp, Home, End, wrapping, and skips disabled options", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const options: SearchPickerOption[] = [
      { value: "d0", label: "Disabled First", disabled: true },
      { value: "a", label: "Alpha" },
      { value: "d1", label: "Disabled Middle", disabled: true },
      { value: "b", label: "Beta" },
      { value: "c", label: "Gamma" },
      { value: "d2", label: "Disabled Last", disabled: true },
    ];

    render(<ControlledSearchPicker options={options} onChange={onChange} />);

    await user.click(screen.getByRole("combobox"));
    const input = screen.getByPlaceholderText(/搜索|Search/);
    const listbox = screen.getByRole("listbox");
    expect(input).toHaveAttribute("aria-controls", listbox.id);

    const optAlpha = screen.getByRole("option", { name: "Alpha" });
    const optBeta = screen.getByRole("option", { name: "Beta" });
    const optGamma = screen.getByRole("option", { name: "Gamma" });
    const optDisabledMid = screen.getByRole("option", { name: "Disabled Middle" });

    expect(input).toHaveAttribute("aria-activedescendant", optAlpha.id);
    expect(optAlpha).toHaveAttribute("aria-selected", "true");
    expect(optDisabledMid).toHaveAttribute("aria-disabled", "true");

    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", optBeta.id);
    expect(optBeta).toHaveAttribute("aria-selected", "true");
    expect(optAlpha).toHaveAttribute("aria-selected", "false");

    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", optGamma.id);

    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", optAlpha.id);

    await user.keyboard("{ArrowUp}");
    expect(input).toHaveAttribute("aria-activedescendant", optGamma.id);

    await user.keyboard("{Home}");
    expect(input).toHaveAttribute("aria-activedescendant", optAlpha.id);
    await user.keyboard("{End}");
    expect(input).toHaveAttribute("aria-activedescendant", optGamma.id);

    await user.click(optDisabledMid);
    expect(onChange).not.toHaveBeenCalled();
    expect(screen.getByRole("listbox")).toBeVisible();

    await user.keyboard("{Enter}");
    expect(onChange).toHaveBeenCalledWith({ value: "c", label: "Gamma" });
    expect(screen.queryByRole("listbox")).toBeNull();
  });

  it("closes on Escape without selecting and clears search query", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const options: SearchPickerOption[] = [
      { value: "a", label: "Alpha" },
      { value: "b", label: "Beta" },
    ];

    render(<ControlledSearchPicker options={options} onChange={onChange} />);

    const trigger = screen.getByRole("combobox");
    await user.click(trigger);
    const input = screen.getByPlaceholderText(/搜索|Search/);
    await user.type(input, "Bet");
    expect(screen.getAllByRole("option")).toHaveLength(1);

    await user.keyboard("{Escape}");
    expect(onChange).not.toHaveBeenCalled();
    expect(screen.queryByRole("listbox")).toBeNull();

    await user.click(trigger);
    expect(screen.getByPlaceholderText(/搜索|Search/)).toHaveValue("");
    expect(screen.getAllByRole("option")).toHaveLength(2);
  });

  it("handles empty results and all-disabled option lists without throwing", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const allDisabled: SearchPickerOption[] = [
      { value: "x", label: "Disabled X", disabled: true },
      { value: "y", label: "Disabled Y", disabled: true },
    ];

    const { rerender } = render(
      <ControlledSearchPicker options={allDisabled} onChange={onChange} />,
    );

    await user.click(screen.getByRole("combobox"));
    const input = screen.getByPlaceholderText(/搜索|Search/);
    expect(input).not.toHaveAttribute("aria-activedescendant");

    await user.keyboard("{ArrowDown}{ArrowUp}{Home}{End}{Enter}");
    expect(onChange).not.toHaveBeenCalled();

    await user.type(input, "no-such-match");
    expect(screen.getByText("无匹配结果")).toBeVisible();
    await user.keyboard("{ArrowDown}{Enter}");
    expect(onChange).not.toHaveBeenCalled();

    rerender(<ControlledSearchPicker options={[]} onChange={onChange} />);
  });

  it("highlights active selection and safely skips scrollIntoView when missing in jsdom", async () => {
    const user = userEvent.setup();
    const originalScroll = Element.prototype.scrollIntoView;
    Object.defineProperty(Element.prototype, "scrollIntoView", {
      value: undefined,
      configurable: true,
      writable: true,
    });
    try {
      const options: SearchPickerOption[] = [
        { value: "a", label: "Alpha" },
        { value: "b", label: "Beta" },
      ];
      render(<ControlledSearchPicker options={options} initial={options[1]!} />);
      await user.click(screen.getByRole("combobox"));
      const optBeta = screen.getByRole("option", { name: "Beta" });
      expect(optBeta).toHaveAttribute("data-checked", "true");

      await user.keyboard("{ArrowDown}");
      expect(optBeta).toHaveAttribute("data-selected", "true");
      expect(optBeta).toHaveAttribute("aria-selected", "true");
    } finally {
      Object.defineProperty(Element.prototype, "scrollIntoView", {
        value: originalScroll,
        configurable: true,
        writable: true,
      });
    }
  });

  it("filters and pins selected item cleanly on a 1,000-item list", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const options: SearchPickerOption[] = Array.from({ length: 1000 }, (_, i) => ({
      value: `item_${i}`,
      label: `Environment ${i}`,
    }));

    render(
      <ControlledSearchPicker options={options} initial={options[950]!} onChange={onChange} />,
    );

    await user.click(screen.getByRole("combobox"));
    expect(screen.getAllByRole("option")).toHaveLength(60);
    expect(screen.getByRole("option", { name: "Environment 950" })).toHaveAttribute(
      "data-checked",
      "true",
    );

    const input = screen.getByPlaceholderText(/搜索|Search/);
    await user.type(input, "Environment 777");
    expect(screen.getByRole("option", { name: "Environment 777" })).toBeVisible();
    await user.keyboard("{Enter}");
    expect(onChange).toHaveBeenCalledWith({ value: "item_777", label: "Environment 777" });
  });
});
