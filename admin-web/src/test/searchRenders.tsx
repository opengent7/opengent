import { fireEvent, screen } from "@testing-library/react";
import { Profiler, type ReactNode } from "react";
import { expect, vi } from "vite-plus/test";
import * as table from "~/components/DataTable";
import * as cells from "~/components/ui/table";

let duration = 0;
export function Profile({ children }: { children: ReactNode }) {
  return (
    <Profiler
      id="table"
      onRender={(_, __, ms) => {
        duration += ms;
      }}
    >
      {children}
    </Profiler>
  );
}

export function trackSearchRenders() {
  const renders = vi.spyOn(table, "DataTable");
  const cell = vi.spyOn(cells, "TableCell");
  return () => {
    const input = screen.getByRole("textbox");
    expect(renders).toHaveBeenCalled();
    expect(cell).toHaveBeenCalled();
    renders.mockClear();
    cell.mockClear();
    duration = 0;
    fireEvent.change(input, { target: { value: "a" } });
    const initialRenders = renders.mock.calls.length;
    const initialCells = cell.mock.calls.length;
    for (const value of ["ab", "abc", "abcd", "abcde", "abcdef"]) {
      fireEvent.change(input, { target: { value } });
    }
    console.log("typing", renders.mock.calls.length, cell.mock.calls.length, duration);
    expect(input).toHaveValue("abcdef");
    expect(initialRenders).toBeLessThanOrEqual(1);
    expect(renders).toHaveBeenCalledTimes(initialRenders);
    expect(cell).toHaveBeenCalledTimes(initialCells);
  };
}
