import { useState } from "react";
import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vite-plus/test";
import { ProjectCheckboxList } from "~/features/projects/components/ProjectCheckboxList";

it.each([5000, 50000])(
  "bounds project rows and preserves keyboard selections across filters at %i",
  async (count) => {
    const projects = Array.from({ length: count }, (_, i) => ({
      name: "Project " + i,
      id: String(i),
      slug: "slug-" + i,
    }));
    function List() {
      const [ids, setIds] = useState<string[]>([]);
      return (
        <ProjectCheckboxList idPrefix="test" projects={projects} value={ids} onChange={setIds} />
      );
    }
    const user = userEvent.setup();
    render(<List />);
    expect(screen.getAllByRole("checkbox").length).toBeLessThan(30);
    const first = screen.getByRole("checkbox", { name: "Project 0" });
    const start = performance.now();
    fireEvent.click(first);
    expect(performance.now() - start).toBeLessThan(1000);
    expect(first).toBeChecked();
    first.focus();
    await user.keyboard("{End} ");
    const last = "Project " + (count - 1);
    expect(screen.getByRole("checkbox", { name: last })).toBeChecked();
    const input = screen.getByRole("textbox");
    fireEvent.change(input, { target: { value: "missing" } });
    expect(screen.queryByRole("checkbox")).toBeNull();
    fireEvent.change(input, { target: { value: "SLUG-" + (count - 1) } });
    expect(screen.getByRole("checkbox", { name: last })).toBeChecked();
    fireEvent.change(input, { target: { value: "" } });
    expect(screen.getByRole("checkbox", { name: "Project 0" })).toBeChecked();
  },
);

it("preserves empty and disabled states", () => {
  const props = {
    idPrefix: "scope",
    onChange: vi.fn(),
    value: ["x"],
    disabled: true,
    invalid: true,
  };
  const view = render(<ProjectCheckboxList {...props} projects={[]} emptyText="No projects" />);
  expect(screen.getByText("No projects")).toBeVisible();
  view.rerender(<ProjectCheckboxList {...props} projects={[{ id: "x", name: "X" }]} />);
  const box = screen.getByRole("checkbox", { name: "X" });
  expect(box).toHaveAttribute("aria-invalid", "true");
  expect(box).toBeChecked();
  fireEvent.click(box);
  expect(props.onChange).not.toHaveBeenCalled();
});
