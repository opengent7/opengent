import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

const searchPickerLoaded = vi.hoisted(() => vi.fn());

vi.mock("~/components/SearchPicker", async (importOriginal) => {
  searchPickerLoaded();
  return importOriginal<typeof import("~/components/SearchPicker")>();
});

import { FilterSelect } from "~/components/FilterSelect";

function makeOptions(count: number) {
  return Array.from({ length: count }, (_, i) => ({
    value: `opt_${i + 1}`,
    label: `Option ${i + 1}`,
  }));
}

afterEach(() => {
  searchPickerLoaded.mockClear();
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
    vi.unstubAllGlobals();
  });
});
