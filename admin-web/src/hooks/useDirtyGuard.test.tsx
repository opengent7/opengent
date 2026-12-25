import { act, fireEvent, render, renderHook, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vite-plus/test";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { Button } from "~/components/ui/button";
import { Dialog, DialogContent, DialogTitle } from "~/components/ui/dialog";
import { Sheet, SheetContent, SheetTitle } from "~/components/ui/sheet";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

describe("useDirtyGuard", () => {
  it("closes immediately when the form is clean", () => {
    const onClose = vi.fn();
    const { result } = renderHook(() => useDirtyGuard({ dirty: false, onClose }));
    act(() => result.current.requestClose());
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(result.current.confirmProps.open).toBe(false);
  });

  it("asks for confirmation when dirty and only closes after confirming", async () => {
    const onClose = vi.fn();
    const { result } = renderHook(() => useDirtyGuard({ dirty: true, onClose }));
    act(() => result.current.onOpenChange(false));
    expect(onClose).not.toHaveBeenCalled();
    expect(result.current.confirmProps.open).toBe(true);
    await act(() => result.current.confirmProps.onConfirm());
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(result.current.confirmProps.open).toBe(false);
  });

  it("ignores close requests while blocked", () => {
    const onClose = vi.fn();
    const { result } = renderHook(() => useDirtyGuard({ dirty: true, onClose, blocked: true }));
    act(() => result.current.requestClose());
    expect(onClose).not.toHaveBeenCalled();
    expect(result.current.confirmProps.open).toBe(false);
  });

  it("ignores open=true from the container", () => {
    const onClose = vi.fn();
    const { result } = renderHook(() => useDirtyGuard({ dirty: false, onClose }));
    act(() => result.current.onOpenChange(true));
    expect(onClose).not.toHaveBeenCalled();
  });
});

function GuardedSheet({ onClose }: { onClose: () => void }) {
  const [value, setValue] = useState("");
  const guard = useDirtyGuard({ dirty: value !== "", onClose });
  return (
    <Sheet open onOpenChange={guard.onOpenChange}>
      <SheetContent>
        <SheetTitle>form</SheetTitle>
        <input aria-label="field" value={value} onChange={(e) => setValue(e.target.value)} />
        <Button onClick={guard.requestClose}>cancel</Button>
        <Button onClick={onClose}>save</Button>
      </SheetContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Sheet>
  );
}

describe("useDirtyGuard inside a Sheet", () => {
  it("keeps the sheet open when the user backs out of the discard prompt", async () => {
    const onClose = vi.fn();
    render(<GuardedSheet onClose={onClose} />);
    fireEvent.change(await screen.findByLabelText("field"), { target: { value: "x" } });
    fireEvent.click(screen.getByRole("button", { name: "cancel" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
    expect(screen.queryByRole("alertdialog")).toBeNull();
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    expect(onClose).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "cancel" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByLabelText("field")).toHaveValue("x");
  });

  it("closes after the user confirms discarding", async () => {
    const onClose = vi.fn();
    render(<GuardedSheet onClose={onClose} />);
    fireEvent.change(await screen.findByLabelText("field"), { target: { value: "x" } });
    fireEvent.keyDown(screen.getByLabelText("field"), { key: "Escape" });
    fireEvent.click(await screen.findByRole("button", { name: "放弃修改" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  });

  it("lets the save path bypass the guard", async () => {
    const onClose = vi.fn();
    render(<GuardedSheet onClose={onClose} />);
    fireEvent.change(await screen.findByLabelText("field"), { target: { value: "x" } });
    fireEvent.click(screen.getByRole("button", { name: "save" }));
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
  });

  it("moves focus into inline confirm and restores trigger focus on cancel or Escape", async () => {
    const onClose = vi.fn();
    render(<GuardedSheet onClose={onClose} />);
    const field = await screen.findByLabelText("field");
    fireEvent.change(field, { target: { value: "x" } });
    const cancelTrigger = screen.getByRole("button", { name: "cancel" });
    cancelTrigger.focus();
    fireEvent.click(cancelTrigger);

    const inlineCancel = await screen.findByRole("button", { name: "取消" });
    await waitFor(() => expect(inlineCancel).toHaveFocus());

    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    await waitFor(() => expect(cancelTrigger).toHaveFocus());

    fireEvent.click(cancelTrigger);
    await waitFor(() => expect(screen.getByRole("button", { name: "取消" })).toHaveFocus());
    fireEvent.click(screen.getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    await waitFor(() => expect(cancelTrigger).toHaveFocus());
    expect(onClose).not.toHaveBeenCalled();
  });

  it("blocks Escape and backdrop dismissal while an inline confirm is busy, and keeps typeToConfirm focus", async () => {
    let resolveConfirm!: () => void;
    const onConfirm = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          resolveConfirm = resolve;
        }),
    );

    function InlineConfirmHost() {
      const [open, setOpen] = useState(false);
      return (
        <Sheet open onOpenChange={() => {}}>
          <SheetContent>
            <SheetTitle>busy test</SheetTitle>
            <Button onClick={() => setOpen(true)}>open confirm</Button>
          </SheetContent>
          <ConfirmDialog
            open={open}
            onOpenChange={setOpen}
            title="确认删除"
            description="删除后不可恢复"
            confirmLabel="确认执行"
            typeToConfirm="demo"
            destructive
            inline
            onConfirm={onConfirm}
          />
        </Sheet>
      );
    }

    render(<InlineConfirmHost />);
    fireEvent.click(await screen.findByRole("button", { name: "open confirm" }));
    const confirmInput = await screen.findByRole("textbox");
    confirmInput.focus();
    fireEvent.change(confirmInput, { target: { value: "demo" } });
    expect(confirmInput).toHaveFocus();

    fireEvent.click(screen.getByRole("button", { name: "确认执行" }));
    expect(onConfirm).toHaveBeenCalledTimes(1);

    fireEvent.keyDown(document, { key: "Escape" });
    const host = document.querySelector('[data-slot="modal-inline-overlay-host"]');
    expect(host).not.toBeNull();
    fireEvent.click(host!);
    expect(screen.getByText("确认删除")).toBeInTheDocument();

    await act(async () => {
      resolveConfirm();
    });
    await waitFor(() => expect(screen.queryByText("确认删除")).not.toBeInTheDocument());
  });

  it("dismisses only the active secondary inline confirm on backdrop click without stacking dirty guard", async () => {
    const onClose = vi.fn();

    function DualConfirmSheet() {
      const [value, setValue] = useState("");
      const [secondaryOpen, setSecondaryOpen] = useState(false);
      const guard = useDirtyGuard({ dirty: value !== "", onClose });
      return (
        <Sheet open onOpenChange={guard.onOpenChange}>
          <SheetContent>
            <SheetTitle>dual confirm</SheetTitle>
            <input aria-label="field" value={value} onChange={(e) => setValue(e.target.value)} />
            <Button onClick={() => setSecondaryOpen(true)}>leave for pii</Button>
          </SheetContent>
          <ConfirmDialog {...guard.confirmProps} />
          <ConfirmDialog
            open={secondaryOpen}
            onOpenChange={setSecondaryOpen}
            title="前往 PII 页面？"
            description="未保存修改将丢失"
            confirmLabel="继续前往"
            destructive
            inline
            onConfirm={async () => {
              setSecondaryOpen(false);
            }}
          />
        </Sheet>
      );
    }

    render(<DualConfirmSheet />);
    fireEvent.change(await screen.findByLabelText("field"), { target: { value: "dirty" } });
    fireEvent.click(screen.getByRole("button", { name: "leave for pii" }));
    expect(await screen.findByText("前往 PII 页面？")).toBeInTheDocument();

    const host = document.querySelector('[data-slot="modal-inline-overlay-host"]');
    expect(host).not.toBeNull();
    fireEvent.click(host!);
    await waitFor(() => expect(screen.queryByText("前往 PII 页面？")).not.toBeInTheDocument());
    expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "leave for pii" }));
    expect(await screen.findByText("前往 PII 页面？")).toBeInTheDocument();
    const outerBackdrop = document.querySelector('[data-slot="sheet-overlay"]');
    expect(outerBackdrop).not.toBeNull();
    fireEvent.pointerDown(outerBackdrop!);
    fireEvent.click(outerBackdrop!);
    await waitFor(() => expect(screen.queryByText("前往 PII 页面？")).not.toBeInTheDocument());
    expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("keeps inline overlay outside the scrollable Dialog body and keeps remounted children inert", async () => {
    function DynamicDialog({ formKey }: { formKey: number }) {
      const [value, setValue] = useState("");
      const guard = useDirtyGuard({ dirty: value !== "", onClose: () => {} });
      return (
        <Dialog open onOpenChange={guard.onOpenChange}>
          <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
            <DialogTitle>long form</DialogTitle>
            <form key={formKey}>
              <input
                aria-label={`dynamic-field-${formKey}`}
                value={value}
                onChange={(e) => setValue(e.target.value)}
              />
              <Button type="button" onClick={guard.requestClose}>
                close dialog
              </Button>
            </form>
          </DialogContent>
          <ConfirmDialog {...guard.confirmProps} />
        </Dialog>
      );
    }

    const { rerender } = render(<DynamicDialog formKey={1} />);
    const input1 = await screen.findByLabelText("dynamic-field-1");
    fireEvent.change(input1, { target: { value: "edited" } });
    fireEvent.click(screen.getByRole("button", { name: "close dialog" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();

    const popup = document.querySelector('[data-slot="dialog-content"]');
    const body = document.querySelector('[data-slot="modal-surface-body"]');
    const host = document.querySelector('[data-slot="modal-inline-overlay-host"]');
    expect(popup).not.toBeNull();
    expect(body).not.toBeNull();
    expect(host).not.toBeNull();
    expect(popup!.className).toContain("overflow-hidden");
    expect(body!.className).toContain("overflow-y-auto");
    expect(body!.contains(host!)).toBe(false);
    expect(body!).toHaveAttribute("inert");
    expect(body!).toHaveAttribute("aria-hidden", "true");

    rerender(<DynamicDialog formKey={2} />);
    const input2 = document.querySelector('[aria-label="dynamic-field-2"]');
    expect(input2).not.toBeNull();
    expect(body!.contains(input2)).toBe(true);
    expect(body!).toHaveAttribute("inert");
    expect(body!).toHaveAttribute("aria-hidden", "true");

    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    expect(body!).not.toHaveAttribute("inert");
    expect(body!).not.toHaveAttribute("aria-hidden");
    expect(screen.getByLabelText("dynamic-field-2")).toBeVisible();
  });
});
