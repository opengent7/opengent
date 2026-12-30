import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import {
  createToastManager,
  setToastPrimitiveLoaderForTest,
  Toaster,
  toast,
} from "~/components/ui/toast";

const loadRealToastModule = () => import("@base-ui/react/toast");

afterEach(() => {
  setToastPrimitiveLoaderForTest(null);
});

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

  it("keeps children mounted and interactive if the toast chunk fails to load and retries on the next toast.add()", async () => {
    let attempts = 0;
    const loader = vi.fn(() => {
      attempts += 1;
      if (attempts === 1) {
        return Promise.reject(new Error("Failed to fetch dynamically imported module"));
      }
      return loadRealToastModule();
    });
    setToastPrimitiveLoaderForTest(loader);

    function StatefulApp() {
      const [count, setCount] = useState(0);
      return (
        <button type="button" onClick={() => setCount((c) => c + 1)}>
          Clicks: {count}
        </button>
      );
    }

    const user = userEvent.setup();
    const manager = createToastManager();
    render(
      <Toaster toastManager={manager}>
        <StatefulApp />
      </Toaster>,
    );

    const btn = screen.getByRole("button", { name: "Clicks: 0" });
    await user.click(btn);
    expect(screen.getByRole("button", { name: "Clicks: 1" })).toBeVisible();

    act(() => {
      manager.add({ type: "error", title: "Queued while offline" });
    });

    await waitFor(() => expect(loader).toHaveBeenCalledTimes(1));
    await act(async () => {
      await Promise.resolve();
    });

    expect(screen.getByRole("button", { name: "Clicks: 1" })).toBeVisible();
    expect(document.querySelector("[data-slot='toast-viewport']")).toBeNull();

    await user.click(screen.getByRole("button", { name: "Clicks: 1" }));
    expect(screen.getByRole("button", { name: "Clicks: 2" })).toBeVisible();

    act(() => {
      manager.add({ type: "success", title: "Recovered toast" });
    });

    expect(await screen.findByText("Recovered toast")).toBeVisible();
    expect(screen.getByText("Queued while offline")).toBeVisible();
    expect(loader).toHaveBeenCalledTimes(2);
    expect(screen.getByRole("button", { name: "Clicks: 2" })).toBeVisible();
  });

  it("retries loading the toast chunk when the browser fires an online event while toasts are queued", async () => {
    let attempts = 0;
    const loader = vi.fn(() => {
      attempts += 1;
      if (attempts === 1) {
        return Promise.reject(new Error("Network offline"));
      }
      return loadRealToastModule();
    });
    setToastPrimitiveLoaderForTest(loader);

    const manager = createToastManager();
    render(
      <Toaster toastManager={manager}>
        <div data-testid="online-host">Online Host</div>
      </Toaster>,
    );

    act(() => {
      manager.add({ type: "info", title: "Pending until online" });
    });

    await waitFor(() => expect(loader).toHaveBeenCalledTimes(1));
    await act(async () => {
      await Promise.resolve();
    });
    expect(screen.getByTestId("online-host")).toBeVisible();
    expect(document.querySelector("[data-slot='toast-viewport']")).toBeNull();

    act(() => {
      window.dispatchEvent(new Event("online"));
    });

    expect(await screen.findByText("Pending until online")).toBeVisible();
    expect(loader).toHaveBeenCalledTimes(2);
  });

  it("does not refetch on online after pending toasts are closed", async () => {
    const loader = vi.fn(() => Promise.reject(new Error("Offline")));
    setToastPrimitiveLoaderForTest(loader);

    const manager = createToastManager();
    render(
      <Toaster toastManager={manager}>
        <div>Host</div>
      </Toaster>,
    );

    let id = "";
    act(() => {
      id = manager.add({ type: "info", title: "Dismissed offline" });
    });
    await waitFor(() => expect(loader).toHaveBeenCalledTimes(1));
    await act(async () => {
      await Promise.resolve();
    });

    act(() => {
      manager.close(id);
      window.dispatchEvent(new Event("online"));
    });
    await act(async () => {
      await Promise.resolve();
    });

    expect(loader).toHaveBeenCalledTimes(1);
    expect(document.querySelector("[data-slot='toast-viewport']")).toBeNull();
  });

  it("keeps offline queue bounded, handles close/update safely, and recovers from sync throw or malformed chunk", async () => {
    let attempts = 0;
    const loader = vi.fn(() => {
      attempts += 1;
      if (attempts === 1) {
        throw new Error("Synchronous loader failure");
      }
      if (attempts === 2) {
        return Promise.resolve({} as Awaited<ReturnType<typeof loadRealToastModule>>);
      }
      return loadRealToastModule();
    });
    setToastPrimitiveLoaderForTest(loader);

    const manager = createToastManager();
    render(
      <Toaster toastManager={manager}>
        <div data-testid="bounded-host">Bounded Host</div>
      </Toaster>,
    );

    act(() => {
      manager.add({ title: "Overflow toast 0" });
    });
    await waitFor(() => expect(loader).toHaveBeenCalledTimes(1));
    await act(async () => {
      await Promise.resolve();
    });

    let lastId = "";
    let cancelledId = "";
    act(() => {
      for (let i = 1; i < 60; i += 1) {
        lastId = manager.add({ title: `Overflow toast ${i}` });
      }
      cancelledId = manager.add({ title: "Cancelled offline toast" });
      manager.update(cancelledId, { title: "Cancelled offline toast edited" });
      manager.close(cancelledId);
      manager.update("missing-id", { title: "Ignored missing update" });
      manager.close("missing-id");
      manager.update(lastId, { title: "Overflow toast 59 updated" });
    });

    await waitFor(() => expect(loader).toHaveBeenCalledTimes(2));
    await act(async () => {
      await Promise.resolve();
    });
    expect(screen.getByTestId("bounded-host")).toBeVisible();
    expect(document.querySelector("[data-slot='toast-viewport']")).toBeNull();

    act(() => {
      window.dispatchEvent(new Event("online"));
    });

    expect(await screen.findByText("Overflow toast 59 updated")).toBeVisible();
    expect(screen.queryByText("Overflow toast 0")).toBeNull();
    expect(screen.queryByText("Cancelled offline toast")).toBeNull();
    expect(screen.queryByText("Cancelled offline toast edited")).toBeNull();
    expect(loader).toHaveBeenCalledTimes(3);
  });

  it("deduplicates concurrent toast.add() calls while the toast chunk is in flight", async () => {
    let resolveChunk!: (mod: Awaited<ReturnType<typeof loadRealToastModule>>) => void;
    const loader = vi.fn(
      () =>
        new Promise<Awaited<ReturnType<typeof loadRealToastModule>>>((resolve) => {
          resolveChunk = resolve;
        }),
    );
    setToastPrimitiveLoaderForTest(loader);

    const manager = createToastManager();
    render(
      <Toaster toastManager={manager}>
        <div>Concurrent Host</div>
      </Toaster>,
    );

    act(() => {
      manager.add({ title: "Concurrent 1" });
      manager.add({ title: "Concurrent 2" });
      manager.add({ title: "Concurrent 3" });
    });

    expect(loader).toHaveBeenCalledTimes(1);

    const realMod = await loadRealToastModule();
    act(() => {
      resolveChunk(realMod);
    });

    expect(await screen.findByText("Concurrent 1")).toBeVisible();
    expect(screen.getByText("Concurrent 2")).toBeVisible();
    expect(screen.getByText("Concurrent 3")).toBeVisible();
    expect(loader).toHaveBeenCalledTimes(1);
  });
});
