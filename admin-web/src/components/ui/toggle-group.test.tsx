import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it } from "vite-plus/test";

import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";

afterEach(cleanup);

describe("ToggleGroup orientation", () => {
  it("moves focus with ArrowDown and ArrowUp when orientation is vertical", async () => {
    const user = userEvent.setup();
    render(
      <ToggleGroup orientation="vertical" aria-label="mode">
        <ToggleGroupItem value="a">Alpha</ToggleGroupItem>
        <ToggleGroupItem value="b">Beta</ToggleGroupItem>
      </ToggleGroup>,
    );

    const alpha = screen.getByRole("button", { name: "Alpha" });
    const beta = screen.getByRole("button", { name: "Beta" });
    alpha.focus();
    expect(alpha).toHaveFocus();

    await user.keyboard("{ArrowDown}");
    expect(beta).toHaveFocus();

    await user.keyboard("{ArrowUp}");
    expect(alpha).toHaveFocus();
  });
});
