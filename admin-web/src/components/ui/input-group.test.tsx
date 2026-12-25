import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
  InputGroupTextarea,
} from "~/components/ui/input-group";

afterEach(cleanup);

describe("InputGroupAddon", () => {
  it("focuses the sibling InputGroupInput when clicked", () => {
    render(
      <InputGroup>
        <InputGroupAddon>prefix</InputGroupAddon>
        <InputGroupInput aria-label="name" />
      </InputGroup>,
    );

    const input = screen.getByRole("textbox", { name: "name" });
    expect(input).not.toHaveFocus();
    fireEvent.click(screen.getByText("prefix"));
    expect(input).toHaveFocus();
  });

  it("focuses the sibling InputGroupTextarea when clicked", () => {
    render(
      <InputGroup>
        <InputGroupAddon align="block-end">helper</InputGroupAddon>
        <InputGroupTextarea aria-label="notes" />
      </InputGroup>,
    );

    const textarea = screen.getByRole("textbox", { name: "notes" });
    expect(textarea).not.toHaveFocus();
    fireEvent.click(screen.getByText("helper"));
    expect(textarea).toHaveFocus();
  });

  it("does not steal focus when clicking a button inside the addon", () => {
    const onClick = vi.fn();
    render(
      <InputGroup>
        <InputGroupTextarea aria-label="notes" />
        <InputGroupAddon align="block-end">
          <InputGroupButton onClick={onClick}>action</InputGroupButton>
        </InputGroupAddon>
      </InputGroup>,
    );

    const textarea = screen.getByRole("textbox", { name: "notes" });
    fireEvent.click(screen.getByRole("button", { name: "action" }));
    expect(onClick).toHaveBeenCalledTimes(1);
    expect(textarea).not.toHaveFocus();
  });
});
