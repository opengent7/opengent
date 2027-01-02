import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { HelpTip } from "~/components/HelpTip";
import { Dialog, DialogContent, DialogTitle } from "~/components/ui/dialog";
import "~/i18n";

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("HelpTip", () => {
  it("renders a lightweight accessible trigger initially without mounting popover content", () => {
    render(<HelpTip content="Helpful explanation" label="Field help" />);

    const button = screen.getByRole("button", { name: "Field help" });
    expect(button).toHaveAttribute("data-slot", "popover-trigger");
    expect(button).toHaveAttribute("aria-haspopup", "dialog");
    expect(button).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByText("Helpful explanation")).toBeNull();
  });

  it("defers popover mount by 150ms on hover and cancels if the pointer leaves early", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    render(<HelpTip content="Hover guidance" label="Hover help" />);

    const button = screen.getByRole("button", { name: "Hover help" });
    fireEvent.pointerEnter(button, { pointerType: "mouse" });
    act(() => {
      vi.advanceTimersByTime(100);
    });
    expect(screen.queryByText("Hover guidance")).toBeNull();

    fireEvent.pointerLeave(button, { pointerType: "mouse" });
    act(() => {
      vi.advanceTimersByTime(200);
    });
    expect(screen.queryByText("Hover guidance")).toBeNull();

    fireEvent.pointerEnter(button, { pointerType: "mouse" });
    act(() => {
      vi.advanceTimersByTime(150);
    });
    vi.useRealTimers();
    expect(await screen.findByText("Hover guidance")).toBeVisible();
  });

  it("ignores touch pointerEnter and opens immediately on click while staying open after pointer leave", async () => {
    const user = userEvent.setup();
    render(<HelpTip content="Click guidance" label="Click help" />);

    const button = screen.getByRole("button", { name: "Click help" });
    fireEvent.pointerEnter(button, { pointerType: "touch" });
    expect(screen.queryByText("Click guidance")).toBeNull();

    await user.click(button);
    expect(await screen.findByText("Click guidance")).toBeVisible();

    const mountedButton = screen.getByRole("button", { name: "Click help" });
    fireEvent.pointerLeave(mountedButton, { pointerType: "mouse" });
    fireEvent.mouseLeave(mountedButton);
    expect(screen.getByText("Click guidance")).toBeVisible();

    await user.keyboard("{Escape}");
    expect(screen.queryByText("Click guidance")).toBeNull();
  });

  it("preserves keyboard focus on initial focus and opens with Enter", async () => {
    const user = userEvent.setup();
    render(<HelpTip content="Keyboard guidance" label="Keyboard help" />);

    const initialButton = screen.getByRole("button", { name: "Keyboard help" });
    act(() => {
      initialButton.focus();
    });

    const mountedButton = screen.getByRole("button", { name: "Keyboard help" });
    expect(mountedButton).toHaveFocus();
    expect(screen.queryByText("Keyboard guidance")).toBeNull();

    await user.keyboard("{Enter}");
    expect(await screen.findByText("Keyboard guidance")).toBeVisible();
  });

  it("does not steal focus from a focused input inside a dialog when hovered past 150ms", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    render(
      <Dialog open>
        <DialogContent>
          <DialogTitle>Settings</DialogTitle>
          <input aria-label="Limit" defaultValue="20" />
          <HelpTip content="Hover inside dialog" label="Dialog field help" />
        </DialogContent>
      </Dialog>,
    );

    const input = screen.getByLabelText("Limit");
    act(() => {
      input.focus();
    });
    expect(input).toHaveFocus();

    const trigger = screen.getByRole("button", { name: "Dialog field help" });
    fireEvent.pointerEnter(trigger, { pointerType: "mouse" });
    act(() => {
      vi.advanceTimersByTime(160);
    });
    vi.useRealTimers();

    expect(await screen.findByText("Hover inside dialog")).toBeVisible();
    expect(input).toHaveFocus();
  });
});
