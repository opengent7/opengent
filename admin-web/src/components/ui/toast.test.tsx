import { act, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vite-plus/test";

import { createToastManager, Toaster, toast } from "~/components/ui/toast";

describe("deferred Toaster & toast manager", () => {
  it("defers mounting the Base UI toast viewport until the first toast is queued and replays queued add/update events", async () => {
    const manager = createToastManager();
    render(
      <Toaster toastManager={manager}>
        <div data-testid="app-root">App Content</div>
      </Toaster>,
    );

    expect(screen.getByTestId("app-root")).toBeVisible();
    expect(document.querySelector("[data-slot='toast-viewport']")).toBeNull();

    let toastId = "";
    act(() => {
      toastId = manager.add({
        type: "loading",
        title: "Saving changes",
        description: "Initial queued state",
      });
      manager.update(toastId, {
        type: "success",
        title: "Changes saved",
        description: "Updated before lazy viewport mounted",
      });
    });

    expect(await screen.findByText("Changes saved")).toBeVisible();
    expect(screen.getByText("Updated before lazy viewport mounted")).toBeVisible();
    expect(document.querySelector("[data-slot='toast-viewport']")).not.toBeNull();

    act(() => {
      manager.close(toastId);
    });
    await waitFor(() => expect(screen.queryByText("Changes saved")).toBeNull());
  });

  it("drops toasts fired while no Toaster is mounted so stale toasts never leak into later mounts", async () => {
    const manager = createToastManager();
    manager.add({ type: "error", title: "Orphaned toast" });

    render(
      <Toaster toastManager={manager}>
        <div>Fresh Tree</div>
      </Toaster>,
    );

    expect(screen.getByText("Fresh Tree")).toBeVisible();
    expect(document.querySelector("[data-slot='toast-viewport']")).toBeNull();
    expect(screen.queryByText("Orphaned toast")).toBeNull();

    act(() => {
      manager.add({ type: "info", title: "Live toast" });
    });
    expect(await screen.findByText("Live toast")).toBeVisible();
    expect(screen.queryByText("Orphaned toast")).toBeNull();
  });

  it("renders toasts queued through the default exported toast singleton", async () => {
    render(
      <Toaster>
        <div>Singleton Host</div>
      </Toaster>,
    );

    let id = "";
    act(() => {
      id = toast.add({ type: "warning", title: "Singleton warning" });
    });

    expect(await screen.findByText("Singleton warning")).toBeVisible();
    act(() => {
      toast.close(id);
    });
  });
});
