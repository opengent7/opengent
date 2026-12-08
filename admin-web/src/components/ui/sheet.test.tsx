import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vite-plus/test";

import { Sheet, SheetContent, SheetTitle } from "~/components/ui/sheet";
import { i18n } from "~/i18n";

describe("SheetContent width merging and localized close button", () => {
  it("merges caller w-full and sm:max-w-* overrides without keeping conflicting sm:max-w-sm", async () => {
    render(
      <Sheet open>
        <SheetContent side="right" className="w-full sm:max-w-2xl">
          <SheetTitle>Wide drawer</SheetTitle>
        </SheetContent>
      </Sheet>,
    );

    const dialog = await screen.findByRole("dialog");
    expect(dialog.className).toContain("w-full");
    expect(dialog.className).toContain("sm:max-w-2xl");
    expect(dialog.className).not.toContain("sm:max-w-sm");
    expect(dialog.className).not.toContain("w-3/4");
    expect(screen.getByRole("button", { name: i18n.t("common:actions.close") })).toBeVisible();
  });

  it("keeps default w-3/4 sm:max-w-sm when no width override is passed", async () => {
    render(
      <Sheet open>
        <SheetContent side="right">
          <SheetTitle>Default drawer</SheetTitle>
        </SheetContent>
      </Sheet>,
    );

    const dialog = await screen.findByRole("dialog");
    expect(dialog.className).toContain("w-3/4");
    expect(dialog.className).toContain("sm:max-w-sm");
  });
});
