import { act, fireEvent, render, renderHook, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vite-plus/test";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { Button } from "~/components/ui/button";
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
});
