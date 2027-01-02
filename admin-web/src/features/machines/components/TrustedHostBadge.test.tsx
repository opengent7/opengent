import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vite-plus/test";

import { TooltipProvider } from "~/components/ui/tooltip";
import { PoolBadge } from "~/features/machines/components/PoolBadge";
import { TrustedHostBadge } from "~/features/machines/components/TrustedHostBadge";
import { i18n } from "~/i18n";

afterEach(() => {
  cleanup();
});

describe("TrustedHostBadge and PoolBadge lazy tooltip mounting", () => {
  it("renders TrustedHostBadge without tooltip until focus or hover and preserves focus", async () => {
    render(
      <TooltipProvider>
        <TrustedHostBadge />
      </TooltipProvider>,
    );

    const label = i18n.t("machines:trustedHost.label");
    const description = i18n.t("machines:trustedHost.description");
    const initialTrigger = screen.getByRole("button", { name: label });
    expect(initialTrigger).not.toHaveAttribute("aria-describedby");
    expect(screen.queryByRole("tooltip")).toBeNull();

    fireEvent.pointerEnter(initialTrigger, { pointerType: "touch" });
    expect(screen.queryByRole("tooltip")).toBeNull();

    act(() => {
      initialTrigger.focus();
    });
    const mountedTrigger = screen.getByRole("button", { name: label });
    expect(mountedTrigger).toHaveFocus();
    expect(await screen.findByRole("tooltip")).toHaveTextContent(description);
  });

  it("opens TrustedHostBadge tooltip on mouse hover", async () => {
    render(
      <TooltipProvider>
        <TrustedHostBadge />
      </TooltipProvider>,
    );

    const trigger = screen.getByRole("button", { name: i18n.t("machines:trustedHost.label") });
    fireEvent.pointerEnter(trigger, { pointerType: "mouse" });
    expect(await screen.findByRole("tooltip")).toHaveTextContent(
      i18n.t("machines:trustedHost.description"),
    );
  });

  it("renders PoolBadge without tooltip until hover or focus", async () => {
    render(
      <TooltipProvider>
        <PoolBadge />
      </TooltipProvider>,
    );

    const label = i18n.t("machines:pool.badge");
    const trigger = screen.getByRole("button", { name: label });
    expect(screen.queryByRole("tooltip")).toBeNull();

    fireEvent.pointerEnter(trigger, { pointerType: "touch" });
    expect(screen.queryByRole("tooltip")).toBeNull();

    fireEvent.pointerEnter(trigger, { pointerType: "mouse" });
    expect(await screen.findByRole("tooltip")).toHaveTextContent(i18n.t("machines:pool.badgeHelp"));
  });
});
