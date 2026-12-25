import { OpenGentApiError } from "@opengent/sdk";
import type { ColumnDef } from "@tanstack/react-table";
import { act, fireEvent, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createPortal } from "react-dom";
import { describe, expect, it, vi } from "vite-plus/test";

import { DataTable } from "~/components/DataTable";
import { InboxIcon } from "~/components/icons";
import { renderWithQueryClient } from "~/test/render";

type Item = { id: string; name: string; role: string };

const COLUMNS: ColumnDef<Item>[] = [
  { id: "name", header: "Name", accessorKey: "name", meta: { label: "Name" } },
  { id: "role", header: "Role", accessorKey: "role", meta: { label: "Role" } },
];

const ROWS: Item[] = [
  { id: "1", name: "Alice", role: "Admin" },
  { id: "2", name: "Bob", role: "Member" },
];

describe("DataTable states", () => {
  it("renders a screen-reader accessible progressbar skeleton while pending without fake table rows", () => {
    renderWithQueryClient(
      <DataTable
        columns={COLUMNS}
        data={undefined}
        isPending={true}
        error={null}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );
    expect(screen.queryAllByRole("row")).toHaveLength(0);
    const loader = screen.getByRole("progressbar", { name: "加载中" });
    expect(loader).toHaveAttribute("aria-busy", "true");
  });

  it("keeps existing rows visible during background refresh and shows an overlay progressbar", () => {
    renderWithQueryClient(
      <DataTable
        columns={COLUMNS}
        data={ROWS}
        isPending={false}
        isRefreshing={true}
        error={null}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );
    expect(screen.getByText("Alice")).toBeVisible();
    expect(screen.getByRole("progressbar", { name: "加载中" })).toBeVisible();
  });

  it("preserves stale rows alongside a retryable error banner on transient failures", async () => {
    const onRetry = vi.fn();
    const user = userEvent.setup();
    renderWithQueryClient(
      <DataTable
        columns={COLUMNS}
        data={ROWS}
        isPending={false}
        error={new OpenGentApiError(503, "UNAVAILABLE", "service unavailable")}
        onRetry={onRetry}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );
    expect(screen.getByText("Alice")).toBeVisible();
    expect(screen.getByRole("alert")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "重试" }));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it.each([
    [401, "UNAUTHENTICATED"],
    [403, "PERMISSION_DENIED"],
    [404, "NOT_FOUND"],
  ] as const)(
    "hides stale cached rows immediately when refresh fails with HTTP %i (%s)",
    (status, code) => {
      renderWithQueryClient(
        <DataTable
          columns={COLUMNS}
          data={ROWS}
          isPending={false}
          error={new OpenGentApiError(status, code, "denied")}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(screen.queryByText("Alice")).toBeNull();
      expect(screen.queryAllByRole("row")).toHaveLength(0);
      expect(screen.getByRole("alert")).toBeVisible();
    },
  );

  it("keeps revoked cached rows hidden across 200 -> 403 -> 503 retries until a fresh 200 succeeds", () => {
    const { rerender } = renderWithQueryClient(
      <DataTable
        columns={COLUMNS}
        data={ROWS}
        isPending={false}
        error={null}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );
    expect(screen.getByText("Alice")).toBeVisible();

    rerender(
      <DataTable
        columns={COLUMNS}
        data={ROWS}
        isPending={false}
        error={new OpenGentApiError(403, "PERMISSION_DENIED", "forbidden")}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );
    expect(screen.queryByText("Alice")).toBeNull();
    expect(screen.getByRole("alert")).toBeVisible();

    rerender(
      <DataTable
        columns={COLUMNS}
        data={ROWS}
        isPending={false}
        error={new OpenGentApiError(503, "UNAVAILABLE", "service unavailable")}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );
    expect(screen.queryByText("Alice")).toBeNull();
    expect(screen.queryAllByRole("row")).toHaveLength(0);
    expect(screen.getByRole("alert")).toBeVisible();

    rerender(
      <DataTable
        columns={COLUMNS}
        data={ROWS}
        isPending={false}
        isRefreshing={false}
        error={null}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );
    expect(screen.getByText("Alice")).toBeVisible();
  });

  it("re-attaches horizontal overflow ResizeObserver after 200 -> 403 -> refreshing -> 200 recovery", () => {
    let activeObservers = 0;
    const observed = new Set<Element>();
    class FakeResizeObserver {
      private readonly targets = new Set<Element>();
      observe(target: Element) {
        if (this.targets.size === 0) activeObservers += 1;
        this.targets.add(target);
        observed.add(target);
      }
      unobserve(target: Element) {
        this.targets.delete(target);
        observed.delete(target);
      }
      disconnect() {
        if (this.targets.size > 0) activeObservers -= 1;
        for (const t of this.targets) observed.delete(t);
        this.targets.clear();
      }
    }
    const origResizeObserver = globalThis.ResizeObserver;
    vi.stubGlobal("ResizeObserver", FakeResizeObserver);
    try {
      const { rerender, unmount } = renderWithQueryClient(
        <DataTable
          columns={COLUMNS}
          data={ROWS}
          isPending={false}
          isRefreshing={false}
          error={null}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(activeObservers).toBe(1);
      expect(observed.size).toBe(2);

      rerender(
        <DataTable
          columns={COLUMNS}
          data={ROWS}
          isPending={false}
          isRefreshing={false}
          error={new OpenGentApiError(403, "PERMISSION_DENIED", "forbidden")}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(activeObservers).toBe(0);

      rerender(
        <DataTable
          columns={COLUMNS}
          data={ROWS}
          isPending={false}
          isRefreshing={true}
          error={null}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(activeObservers).toBe(0);
      expect(screen.getByRole("progressbar", { name: "加载中" })).toBeVisible();

      rerender(
        <DataTable
          columns={COLUMNS}
          data={ROWS}
          isPending={false}
          isRefreshing={false}
          error={null}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(screen.getByText("Alice")).toBeVisible();
      expect(activeObservers).toBe(1);
      expect(observed.size).toBe(2);

      unmount();
      expect(activeObservers).toBe(0);
    } finally {
      vi.stubGlobal("ResizeObserver", origResizeObserver);
    }
  });

  it("prevents hiding the last remaining visible column", async () => {
    const user = userEvent.setup();
    renderWithQueryClient(
      <DataTable
        columns={COLUMNS}
        data={ROWS}
        isPending={false}
        error={null}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );
    await user.click(screen.getByRole("button", { name: "列" }));
    const roleItem = await screen.findByRole("menuitemcheckbox", { name: "Role" });
    await user.click(roleItem);
    const nameItem = await screen.findByRole("menuitemcheckbox", { name: "Name" });
    expect(nameItem).toHaveAttribute("aria-disabled", "true");
  });

  it("supports full-row clicks with a visible cue while ignoring interactive controls, modifiers, selections, and non-clickable rows", async () => {
    const onRowClick = vi.fn();
    const onBtnClick = vi.fn();
    const user = userEvent.setup();
    const cols: ColumnDef<Item>[] = [
      {
        id: "select",
        header: "",
        cell: ({ row }) => <input type="checkbox" aria-label={`Select ${row.original.name}`} />,
      },
      {
        id: "name",
        header: "Name",
        cell: ({ row }) => (
          <a href={`#${row.original.id}`} onClick={(e) => e.preventDefault()}>
            {row.original.name}
          </a>
        ),
      },
      { id: "role", header: "Role", accessorKey: "role" },
      {
        id: "actions",
        header: "",
        cell: () => (
          <button type="button" onClick={onBtnClick}>
            Inspect
          </button>
        ),
      },
    ];
    const { container } = renderWithQueryClient(
      <DataTable
        columns={cols}
        data={ROWS}
        isPending={false}
        error={null}
        onRowClick={onRowClick}
        isRowClickable={(row) => row.id === "1"}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );

    const cues = container.querySelectorAll('[data-slot="row-click-cue"]');
    expect(cues).toHaveLength(1);

    const rows = screen.getAllByRole("row");
    expect(rows[1]).toHaveClass("cursor-pointer");
    expect(rows[2]).not.toHaveClass("cursor-pointer");

    await user.click(screen.getByText("Admin"));
    expect(onRowClick).toHaveBeenCalledTimes(1);
    expect(onRowClick).toHaveBeenCalledWith(ROWS[0]);

    await user.click(screen.getByText("Member"));
    expect(onRowClick).toHaveBeenCalledTimes(1);

    await user.click(screen.getAllByRole("button", { name: "Inspect" })[0]!);
    expect(onBtnClick).toHaveBeenCalledTimes(1);
    expect(onRowClick).toHaveBeenCalledTimes(1);

    await user.click(screen.getByRole("link", { name: "Alice" }));
    await user.click(screen.getByRole("checkbox", { name: "Select Alice" }));
    expect(onRowClick).toHaveBeenCalledTimes(1);

    for (const key of ["Control", "Meta", "Shift", "Alt"] as const) {
      await user.keyboard(`{${key}>}`);
      await user.click(screen.getByText("Admin"));
      await user.keyboard(`{/${key}}`);
    }
    expect(onRowClick).toHaveBeenCalledTimes(1);

    const getSelectionSpy = vi
      .spyOn(window, "getSelection")
      .mockReturnValue({ toString: () => "selected text" } as Selection);
    await user.click(screen.getByText("Admin"));
    getSelectionSpy.mockRestore();
    expect(onRowClick).toHaveBeenCalledTimes(1);
  });

  it("ignores React portal clicks that bubble from row cells rendered outside the row DOM", async () => {
    const onRowClick = vi.fn();
    const onPortalAction = vi.fn();
    const user = userEvent.setup();
    const cols: ColumnDef<Item>[] = [
      ...COLUMNS,
      {
        id: "actions",
        header: "",
        cell: ({ row }) =>
          row.original.id === "1"
            ? createPortal(
                <button type="button" onClick={onPortalAction}>
                  Portaled menu item
                </button>,
                document.body,
              )
            : null,
      },
    ];
    renderWithQueryClient(
      <DataTable
        columns={cols}
        data={ROWS}
        isPending={false}
        error={null}
        onRowClick={onRowClick}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );
    await user.click(screen.getByText("Portaled menu item"));
    expect(onPortalAction).toHaveBeenCalledTimes(1);
    expect(onRowClick).not.toHaveBeenCalled();
  });

  it("virtualizes tables exceeding the threshold, updates rows on scroll, and exits virtualization when filtered", () => {
    const manyRows: Item[] = Array.from({ length: 200 }, (_, i) => ({
      id: `item_${i}`,
      name: `Item ${i}`,
      role: i % 2 === 0 ? "Admin" : "Member",
    }));
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      const { container, rerender } = renderWithQueryClient(
        <DataTable
          columns={COLUMNS}
          data={manyRows}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );

      const table = screen.getByRole("table");
      expect(table).toHaveAttribute("aria-rowcount", "201");
      const renderedRows = screen.getAllByRole("row");
      expect(renderedRows.length).toBeLessThan(40);
      expect(screen.getByText("Item 0")).toBeVisible();
      expect(screen.queryByText("Item 150")).toBeNull();
      expect(container.querySelectorAll('[data-slot="table-spacer"]').length).toBeGreaterThan(0);

      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 520 });
      act(() => {
        scroller.scrollTop = 150 * 52;
        fireEvent.scroll(scroller);
      });

      expect(screen.getByText("Item 150")).toBeVisible();
      expect(screen.queryByText("Item 0")).toBeNull();

      rerender(
        <DataTable
          columns={COLUMNS}
          data={ROWS}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );

      expect(screen.getByRole("table")).not.toHaveAttribute("aria-rowcount");
      expect(container.querySelectorAll('[data-slot="table-spacer"]')).toHaveLength(0);
      expect(screen.getByText("Alice")).toBeVisible();
      expect(screen.getByText("Bob")).toBeVisible();
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("coalesces scroll events in rAF, skips horizontal overflow layout reads on pure vertical scroll, and updates overflow on horizontal scroll or resize", () => {
    const manyRows: Item[] = Array.from({ length: 120 }, (_, i) => ({
      id: `row_${i}`,
      name: `Row ${i}`,
      role: "Member",
    }));
    const actionCols: ColumnDef<Item>[] = [
      ...COLUMNS,
      { id: "actions", header: "", cell: () => <button type="button">Edit</button> },
    ];

    const callbacks = new Map<number, FrameRequestCallback>();
    let nextId = 1;
    let resizeCallback: ResizeObserverCallback | null = null;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const origRO = globalThis.ResizeObserver;

    const rafSpy = vi.fn((cb: FrameRequestCallback) => {
      const id = nextId++;
      callbacks.set(id, cb);
      return id;
    });
    const cancelRafSpy = vi.fn((id: number) => {
      callbacks.delete(id);
    });
    const flushAll = () => {
      const pending = [...callbacks.entries()];
      callbacks.clear();
      for (const [, cb] of pending) cb(0);
    };
    class FakeResizeObserver {
      constructor(cb: ResizeObserverCallback) {
        resizeCallback = cb;
      }
      observe() {}
      unobserve() {}
      disconnect() {}
    }

    vi.stubGlobal("requestAnimationFrame", rafSpy);
    vi.stubGlobal("cancelAnimationFrame", cancelRafSpy);
    vi.stubGlobal("ResizeObserver", FakeResizeObserver);

    try {
      const { container, unmount } = renderWithQueryClient(
        <DataTable
          columns={actionCols}
          data={manyRows}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );

      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      let scrollWidthVal = 1200;
      let clientWidthVal = 600;
      let scrollLeftVal = 0;
      let scrollWidthReads = 0;

      Object.defineProperty(scroller, "scrollWidth", {
        configurable: true,
        get: () => {
          scrollWidthReads += 1;
          return scrollWidthVal;
        },
      });
      Object.defineProperty(scroller, "clientWidth", {
        configurable: true,
        get: () => clientWidthVal,
      });
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 520 });
      Object.defineProperty(scroller, "scrollLeft", {
        configurable: true,
        get: () => scrollLeftVal,
        set: (v: number) => {
          scrollLeftVal = v;
        },
      });

      expect(scrollWidthReads).toBe(0);
      act(() => {
        flushAll();
      });
      expect(scrollWidthReads).toBe(1);

      const actionHeader = () => container.querySelectorAll("thead th")[2]!;
      expect(actionHeader().className).toContain("sticky right-0");

      scrollWidthReads = 0;
      rafSpy.mockClear();
      for (let i = 1; i <= 10; i++) {
        scroller.scrollTop = i * 52;
        fireEvent.scroll(scroller);
      }
      expect(rafSpy).toHaveBeenCalledTimes(1);
      act(() => {
        flushAll();
      });
      expect(scrollWidthReads).toBe(0);

      scrollLeftVal = 600;
      fireEvent.scroll(scroller);
      act(() => {
        flushAll();
      });
      expect(scrollWidthReads).toBe(1);
      expect(actionHeader().className).not.toContain("sticky right-0");

      scrollWidthVal = 1400;
      act(() => {
        resizeCallback?.([], {} as ResizeObserver);
      });
      expect(scrollWidthReads).toBe(2);
      expect(actionHeader().className).toContain("sticky right-0");

      scrollLeftVal = 200;
      fireEvent.scroll(scroller);
      const pendingId = rafSpy.mock.results.at(-1)?.value as number;
      unmount();
      expect(cancelRafSpy).toHaveBeenCalledWith(pendingId);
      expect(callbacks.size).toBe(0);
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });

  it("re-checks horizontal overflow in rAF when same-row-count data or columns widen without ResizeObserver", () => {
    const actionCols: ColumnDef<Item>[] = [
      ...COLUMNS,
      { id: "actions", header: "", cell: () => <button type="button">Edit</button> },
    ];
    const widerCols: ColumnDef<Item>[] = [
      ...COLUMNS,
      { id: "extra", header: "Extra", cell: () => "Extra value" },
      { id: "actions", header: "", cell: () => <button type="button">Edit</button> },
    ];

    const callbacks = new Map<number, FrameRequestCallback>();
    let nextId = 1;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const origRO = globalThis.ResizeObserver;

    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      const id = nextId++;
      callbacks.set(id, cb);
      return id;
    });
    vi.stubGlobal("cancelAnimationFrame", (id: number) => {
      callbacks.delete(id);
    });
    vi.stubGlobal("ResizeObserver", undefined);

    const flushAll = () => {
      const pending = [...callbacks.entries()];
      callbacks.clear();
      for (const [, cb] of pending) cb(0);
    };

    try {
      const { container, rerender } = renderWithQueryClient(
        <DataTable
          columns={actionCols}
          data={ROWS}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );

      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      let scrollWidthVal = 500;
      Object.defineProperty(scroller, "scrollWidth", {
        configurable: true,
        get: () => scrollWidthVal,
      });
      Object.defineProperty(scroller, "clientWidth", { configurable: true, value: 600 });

      act(() => {
        flushAll();
      });
      expect(container.querySelectorAll("thead th")[2]!.className).not.toContain("sticky right-0");

      scrollWidthVal = 900;
      const widenedRows: Item[] = [
        { id: "1", name: "Alice With A Much Wider Display Name", role: "Admin" },
        { id: "2", name: "Bob With A Much Wider Display Name", role: "Member" },
      ];
      rerender(
        <DataTable
          columns={actionCols}
          data={widenedRows}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      act(() => {
        flushAll();
      });
      expect(container.querySelectorAll("thead th")[2]!.className).toContain("sticky right-0");

      scrollWidthVal = 500;
      rerender(
        <DataTable
          columns={widerCols}
          data={widenedRows}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      act(() => {
        flushAll();
      });
      expect(container.querySelectorAll("thead th")[3]!.className).not.toContain("sticky right-0");
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });
});
