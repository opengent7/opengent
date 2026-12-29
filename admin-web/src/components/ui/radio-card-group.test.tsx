import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it, vi } from "vite-plus/test";

import { RadioCardGroup, RadioCardItem } from "~/components/ui/radio-card-group";

function ControlledGroup({
  initial = "a",
  disableB = false,
  onChange,
  cancelChange = false,
}: {
  initial?: string;
  disableB?: boolean;
  onChange?: (next: string) => void;
  cancelChange?: boolean;
}) {
  const [value, setValue] = useState(initial);
  return (
    <RadioCardGroup
      aria-label="Test choices"
      value={value}
      onValueChange={(next, details) => {
        onChange?.(next);
        if (cancelChange) {
          details.cancel();
          return;
        }
        setValue(next);
      }}
    >
      <RadioCardItem value="a">Option A</RadioCardItem>
      <RadioCardItem value="b" disabled={disableB}>
        Option B
      </RadioCardItem>
      <RadioCardItem value="c">Option C</RadioCardItem>
    </RadioCardGroup>
  );
}

describe("RadioCardGroup", () => {
  it("exposes a single tab stop and moves selection with arrow keys following focus", async () => {
    const user = userEvent.setup();
    render(<ControlledGroup initial="a" />);

    const a = screen.getByRole("radio", { name: "Option A" });
    const b = screen.getByRole("radio", { name: "Option B" });
    const c = screen.getByRole("radio", { name: "Option C" });

    expect(a).toHaveAttribute("tabindex", "0");
    expect(b).toHaveAttribute("tabindex", "-1");
    expect(c).toHaveAttribute("tabindex", "-1");

    await user.tab();
    expect(a).toHaveFocus();

    await user.keyboard("{ArrowRight}");
    expect(b).toHaveFocus();
    expect(b).toHaveAttribute("aria-checked", "true");
    expect(a).toHaveAttribute("aria-checked", "false");

    await user.keyboard("{ArrowDown}");
    expect(c).toHaveFocus();
    expect(c).toHaveAttribute("aria-checked", "true");

    await user.keyboard("{ArrowLeft}");
    expect(b).toHaveFocus();
    expect(b).toHaveAttribute("aria-checked", "true");
  });

  it("skips disabled items during arrow navigation and ignores clicks on them", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    render(<ControlledGroup initial="a" disableB onChange={onChange} />);

    const a = screen.getByRole("radio", { name: "Option A" });
    const b = screen.getByRole("radio", { name: "Option B" });
    const c = screen.getByRole("radio", { name: "Option C" });

    await user.click(b);
    expect(onChange).not.toHaveBeenCalled();

    await user.tab();
    expect(a).toHaveFocus();

    await user.keyboard("{ArrowRight}");
    expect(c).toHaveFocus();
    expect(c).toHaveAttribute("aria-checked", "true");
  });

  it("ignores clicking the already selected item and supports canceling changes", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { rerender } = render(<ControlledGroup initial="a" onChange={onChange} />);

    await user.click(screen.getByRole("radio", { name: "Option A" }));
    expect(onChange).not.toHaveBeenCalled();

    rerender(<ControlledGroup initial="a" onChange={onChange} cancelChange />);
    await user.click(screen.getByRole("radio", { name: "Option C" }));
    expect(onChange).toHaveBeenCalledWith("c");
    expect(screen.getByRole("radio", { name: "Option A" })).toHaveAttribute("aria-checked", "true");
    expect(screen.getByRole("radio", { name: "Option C" })).toHaveAttribute(
      "aria-checked",
      "false",
    );
  });
});
