import { OpenGentApiError } from "@opengent/sdk";
import type { ColumnDef } from "@tanstack/react-table";
import { act, fireEvent, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createPortal } from "react-dom";
import { describe, expect, it, vi } from "vite-plus/test";

import { clampVirtualViewportHeight, DataTable } from "~/components/DataTable";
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

function makeItems(count: number): Item[] {
  return Array.from({ length: count }, (_, i) => ({
    id: `item_${i}`,
    name: `Item ${i}`,
    role: i % 2 === 0 ? "Admin" : "Member",
  }));
}

describe("DataTable virtualization and memoization boundaries", () => {
  it("handles N=0, N=80 (non-virtualized boundary), N=81 (virtualized boundary), and N=10,000 cleanly", () => {
    const observed = new Set<Element>();
    class TrackingResizeObserver {
      observe(target: Element) {
        observed.add(target);
      }
      unobserve(target: Element) {
        observed.delete(target);
      }
      disconnect() {
        observed.clear();
      }
    }
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const origRO = globalThis.ResizeObserver;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);
    vi.stubGlobal("ResizeObserver", TrackingResizeObserver);

    try {
      const { container, rerender } = renderWithQueryClient(
        <DataTable
          columns={COLUMNS}
          data={[]}
          isPending={false}
          error={null}
          empty={{ icon: InboxIcon, title: "No items" }}
        />,
      );
      expect(screen.queryByRole("table")).toBeNull();
      expect(screen.getByText("No items")).toBeVisible();
      expect(container.querySelectorAll('[data-slot="table-spacer"]')).toHaveLength(0);

      rerender(
        <DataTable
          columns={COLUMNS}
          data={makeItems(80)}
          isPending={false}
          error={null}
          empty={{ icon: InboxIcon, title: "No items" }}
        />,
      );
      expect(screen.getByRole("table")).not.toHaveAttribute("aria-rowcount");
      expect(screen.getAllByRole("row")).toHaveLength(81);
      expect(container.querySelectorAll('[data-slot="table-spacer"]')).toHaveLength(0);
      expect(observed.size).toBe(2);

      rerender(
        <DataTable
          columns={COLUMNS}
          data={makeItems(81)}
          isPending={false}
          error={null}
          empty={{ icon: InboxIcon, title: "No items" }}
        />,
      );
      expect(screen.getByRole("table")).toHaveAttribute("aria-rowcount", "82");
      expect(screen.getAllByRole("row").length).toBeLessThan(40);
      expect(container.querySelectorAll('[data-slot="table-spacer"]').length).toBeGreaterThan(0);
      expect(screen.getByText("Item 0").closest("tr")).toHaveAttribute("aria-rowindex", "2");
      expect(observed.size).toBe(2);
      const scroller81 = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      expect(observed.has(scroller81)).toBe(true);

      rerender(
        <DataTable
          columns={COLUMNS}
          data={makeItems(10_000)}
          isPending={false}
          error={null}
          empty={{ icon: InboxIcon, title: "No items" }}
        />,
      );
      expect(screen.getByRole("table")).toHaveAttribute("aria-rowcount", "10001");
      expect(screen.getAllByRole("row").length).toBeLessThan(40);
      const scroller10k = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      Object.defineProperty(scroller10k, "clientHeight", { configurable: true, value: 520 });
      act(() => {
        scroller10k.scrollTop = 9_990 * 52;
        fireEvent.scroll(scroller10k);
      });
      expect(screen.getByText("Item 9990").closest("tr")).toHaveAttribute("aria-rowindex", "9992");
      expect(screen.getByText("Item 9999").closest("tr")).toHaveAttribute("aria-rowindex", "10001");
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });

  it.each([true, false])(
    "updates aria-rowindex accurately and preserves stable row DOM nodes across scroll shifts (withGetRowId=%s)",
    (withGetRowId) => {
      const origRaf = globalThis.requestAnimationFrame;
      const origCancelRaf = globalThis.cancelAnimationFrame;
      vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
        cb(0);
        return 1;
      });
      vi.stubGlobal("cancelAnimationFrame", () => undefined);

      try {
        const rows = makeItems(200);
        const { container } = renderWithQueryClient(
          <DataTable
            columns={COLUMNS}
            data={rows}
            isPending={false}
            error={null}
            getRowId={withGetRowId ? (r) => r.id : undefined}
            empty={{ icon: InboxIcon, title: "Empty" }}
          />,
        );
        const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
        Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 520 });

        act(() => {
          scroller.scrollTop = 10 * 52;
          fireEvent.scroll(scroller);
        });
        const row15Before = screen.getByText("Item 15").closest("tr")!;
        expect(row15Before).toHaveAttribute("aria-rowindex", "17");

        act(() => {
          scroller.scrollTop = 12 * 52;
          fireEvent.scroll(scroller);
        });
        const row15After = screen.getByText("Item 15").closest("tr")!;
        expect(row15After).toBe(row15Before);
        expect(row15After).toHaveAttribute("aria-rowindex", "17");
        expect(screen.getByText("Item 29").closest("tr")).toHaveAttribute("aria-rowindex", "31");
      } finally {
        vi.stubGlobal("requestAnimationFrame", origRaf);
        vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      }
    },
  );

  it("clamps scrollTop when filtered data shrinks and resets cleanly across virtualized transitions", () => {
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
          data={makeItems(500)}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 520 });

      act(() => {
        scroller.scrollTop = 500 * 52;
        fireEvent.scroll(scroller);
      });
      expect(screen.getByText("Item 499").closest("tr")).toHaveAttribute("aria-rowindex", "501");

      rerender(
        <DataTable
          columns={COLUMNS}
          data={makeItems(120)}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(scroller.scrollTop).toBe(120 * 52 - 520);
      expect(screen.getByRole("table")).toHaveAttribute("aria-rowcount", "121");
      expect(screen.getByText("Item 119").closest("tr")).toHaveAttribute("aria-rowindex", "121");

      rerender(
        <DataTable
          columns={COLUMNS}
          data={makeItems(10)}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(scroller.scrollTop).toBe(0);
      expect(screen.getByRole("table")).not.toHaveAttribute("aria-rowcount");
      expect(screen.getByText("Item 0")).toBeVisible();

      rerender(
        <DataTable
          columns={COLUMNS}
          data={makeItems(200)}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(screen.getByText("Item 0").closest("tr")).toHaveAttribute("aria-rowindex", "2");
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("toggles column visibility and updates horizontal overflow on column change and scroller resize while ignoring table height-only resize", async () => {
    const user = userEvent.setup();
    const colsWithHidden: ColumnDef<Item>[] = [
      ...COLUMNS,
      { id: "extra", header: "Extra", accessorKey: "id", meta: { label: "Extra" } },
      { id: "actions", header: "", cell: () => <button type="button">Edit</button> },
    ];
    const callbacksByTarget = new Map<Element, ResizeObserverCallback>();
    class ControllableRO {
      private readonly cb: ResizeObserverCallback;
      private readonly targets = new Set<Element>();
      constructor(cb: ResizeObserverCallback) {
        this.cb = cb;
      }
      observe(target: Element) {
        this.targets.add(target);
        callbacksByTarget.set(target, this.cb);
      }
      unobserve(target: Element) {
        this.targets.delete(target);
        if (callbacksByTarget.get(target) === this.cb) {
          callbacksByTarget.delete(target);
        }
      }
      disconnect() {
        for (const t of this.targets) {
          if (callbacksByTarget.get(t) === this.cb) {
            callbacksByTarget.delete(t);
          }
        }
        this.targets.clear();
      }
    }
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const origRO = globalThis.ResizeObserver;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);
    vi.stubGlobal("ResizeObserver", ControllableRO);

    try {
      const { container, rerender } = renderWithQueryClient(
        <DataTable
          columns={colsWithHidden}
          data={makeItems(120)}
          defaultHidden={["extra"]}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      let scrollWidthVal = 500;
      let clientWidthVal = 600;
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

      expect(screen.queryByRole("columnheader", { name: "Extra" })).toBeNull();
      const actionHeader = () => container.querySelectorAll("thead th");
      expect(actionHeader()[2]!.className).not.toContain("sticky right-0");

      scrollWidthVal = 1100;
      await user.click(screen.getByRole("button", { name: "列" }));
      const extraItem = await screen.findByRole("menuitemcheckbox", { name: "Extra" });
      await user.click(extraItem);
      expect(screen.getByRole("columnheader", { name: "Extra" })).toBeVisible();
      expect(actionHeader()[3]!.className).toContain("sticky right-0");

      clientWidthVal = 1200;
      act(() => {
        callbacksByTarget.get(scroller)?.(
          [
            {
              target: scroller,
              contentRect: { width: 1200, height: 520 } as DOMRectReadOnly,
              borderBoxSize: [{ inlineSize: 1200, blockSize: 520 }],
              contentBoxSize: [{ inlineSize: 1200, blockSize: 520 }],
              devicePixelContentBoxSize: [],
            } as unknown as ResizeObserverEntry,
          ],
          {} as ResizeObserver,
        );
      });
      expect(actionHeader()[3]!.className).not.toContain("sticky right-0");

      rerender(
        <DataTable
          columns={colsWithHidden}
          data={ROWS}
          defaultHidden={["extra"]}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      const tableEl = scroller.querySelector("table")!;
      act(() => {
        callbacksByTarget.get(tableEl)?.(
          [
            {
              target: tableEl,
              contentRect: { width: 900, height: 200 } as DOMRectReadOnly,
              borderBoxSize: [{ inlineSize: 900, blockSize: 200 }],
              contentBoxSize: [{ inlineSize: 900, blockSize: 200 }],
              devicePixelContentBoxSize: [],
            } as unknown as ResizeObserverEntry,
          ],
          {} as ResizeObserver,
        );
      });
      scrollWidthReads = 0;
      act(() => {
        callbacksByTarget.get(tableEl)?.(
          [
            {
              target: tableEl,
              contentRect: { width: 900, height: 240 } as DOMRectReadOnly,
              borderBoxSize: [{ inlineSize: 900, blockSize: 240 }],
              contentBoxSize: [{ inlineSize: 900, blockSize: 240 }],
              devicePixelContentBoxSize: [],
            } as unknown as ResizeObserverEntry,
          ],
          {} as ResizeObserver,
        );
      });
      expect(scrollWidthReads).toBe(0);
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });

  it("does not re-render visible table cells when only toolbar or outer metadata props change", () => {
    const cellRenderSpy = vi.fn();
    const stableCols: ColumnDef<Item>[] = [
      {
        id: "name",
        header: "Name",
        meta: { label: "Name" },
        cell: ({ row }) => {
          cellRenderSpy(row.original.id);
          return <span>{row.original.name}</span>;
        },
      },
      {
        id: "role",
        header: "Role",
        meta: { label: "Role" },
        cell: ({ row }) => {
          cellRenderSpy(row.original.id);
          return <span>{row.original.role}</span>;
        },
      },
    ];
    const stableRows = makeItems(200);
    const getRowId = (r: Item) => r.id;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      const { rerender } = renderWithQueryClient(
        <DataTable
          columns={stableCols}
          data={stableRows}
          isPending={false}
          error={null}
          getRowId={getRowId}
          toolbar={<input aria-label="Search" value="" readOnly />}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(cellRenderSpy).toHaveBeenCalled();
      cellRenderSpy.mockClear();

      for (const value of ["a", "ab", "abc", "abcd", "abcde"]) {
        rerender(
          <DataTable
            columns={stableCols}
            data={stableRows}
            isPending={false}
            isRefreshing={value.length % 2 === 0}
            error={null}
            getRowId={getRowId}
            toolbar={<input aria-label="Search" value={value} readOnly />}
            empty={{ icon: InboxIcon, title: "Empty" }}
          />,
        );
      }
      expect(screen.getByLabelText("Search")).toHaveValue("abcde");
      expect(cellRenderSpy).toHaveBeenCalledTimes(0);

      rerender(
        <DataTable
          columns={stableCols}
          data={stableRows.slice(0, 150)}
          isPending={false}
          error={null}
          getRowId={getRowId}
          toolbar={<input aria-label="Search" value="abcde" readOnly />}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(cellRenderSpy).toHaveBeenCalled();
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("re-checks horizontal overflow after virtualized window shifts and ignores table height-only churn", () => {
    const actionCols: ColumnDef<Item>[] = [
      ...COLUMNS,
      { id: "actions", header: "", cell: () => <button type="button">Edit</button> },
    ];
    const stableRows = makeItems(200);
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
    const flushStep = () => {
      const pending = [...callbacks.entries()];
      callbacks.clear();
      for (const [, cb] of pending) cb(0);
    };

    try {
      const callbacksByTarget = new Map<Element, ResizeObserverCallback>();
      class TrackingRO {
        private readonly cb: ResizeObserverCallback;
        private readonly targets = new Set<Element>();
        constructor(cb: ResizeObserverCallback) {
          this.cb = cb;
        }
        observe(target: Element) {
          this.targets.add(target);
          callbacksByTarget.set(target, this.cb);
        }
        unobserve(target: Element) {
          this.targets.delete(target);
          if (callbacksByTarget.get(target) === this.cb) callbacksByTarget.delete(target);
        }
        disconnect() {
          for (const t of this.targets) {
            if (callbacksByTarget.get(t) === this.cb) callbacksByTarget.delete(t);
          }
          this.targets.clear();
        }
      }
      vi.stubGlobal("ResizeObserver", TrackingRO);

      const first = renderWithQueryClient(
        <DataTable
          columns={actionCols}
          data={stableRows}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      const scrollerRO = first.container.querySelector<HTMLElement>(
        '[data-slot="table-container"]',
      )!;
      const tableRO = scrollerRO.querySelector("table")!;
      let scrollWidthRO = 500;
      let scrollWidthReadsRO = 0;
      Object.defineProperty(scrollerRO, "clientHeight", { configurable: true, value: 520 });
      Object.defineProperty(scrollerRO, "clientWidth", { configurable: true, value: 600 });
      Object.defineProperty(scrollerRO, "scrollWidth", {
        configurable: true,
        get: () => {
          scrollWidthReadsRO += 1;
          return scrollWidthRO;
        },
      });

      act(() => flushStep());
      const actionHeaderRO = () => first.container.querySelectorAll("thead th")[2]!;
      expect(actionHeaderRO().className).not.toContain("sticky right-0");

      act(() => {
        callbacksByTarget.get(tableRO)?.(
          [
            {
              target: tableRO,
              contentRect: { width: 500, height: 1000 } as DOMRectReadOnly,
              borderBoxSize: [{ inlineSize: 500, blockSize: 1000 }],
              contentBoxSize: [{ inlineSize: 500, blockSize: 1000 }],
              devicePixelContentBoxSize: [],
            } as unknown as ResizeObserverEntry,
          ],
          {} as ResizeObserver,
        );
      });

      scrollWidthReadsRO = 0;
      act(() => {
        scrollerRO.scrollTop = 8;
        fireEvent.scroll(scrollerRO);
        flushStep();
        callbacksByTarget.get(tableRO)?.(
          [
            {
              target: tableRO,
              contentRect: { width: 500, height: 1024 } as DOMRectReadOnly,
              borderBoxSize: [{ inlineSize: 500, blockSize: 1024 }],
              contentBoxSize: [{ inlineSize: 500, blockSize: 1024 }],
              devicePixelContentBoxSize: [],
            } as unknown as ResizeObserverEntry,
          ],
          {} as ResizeObserver,
        );
      });
      expect(scrollWidthReadsRO).toBe(0);

      scrollWidthRO = 950;
      act(() => {
        scrollerRO.scrollTop = 100 * 52;
        fireEvent.scroll(scrollerRO);
        flushStep();
        callbacksByTarget.get(tableRO)?.(
          [
            {
              target: tableRO,
              contentRect: { width: 950, height: 1400 } as DOMRectReadOnly,
              borderBoxSize: [{ inlineSize: 950, blockSize: 1400 }],
              contentBoxSize: [{ inlineSize: 950, blockSize: 1400 }],
              devicePixelContentBoxSize: [],
            } as unknown as ResizeObserverEntry,
          ],
          {} as ResizeObserver,
        );
      });
      expect(screen.getByText("Item 100")).toBeVisible();
      expect(actionHeaderRO().className).toContain("sticky right-0");

      scrollWidthRO = 500;
      act(() => {
        scrollerRO.scrollTop = 0;
        fireEvent.scroll(scrollerRO);
        flushStep();
        callbacksByTarget.get(tableRO)?.(
          [
            {
              target: tableRO,
              contentRect: { width: 500, height: 1000 } as DOMRectReadOnly,
              borderBoxSize: [{ inlineSize: 500, blockSize: 1000 }],
              contentBoxSize: [{ inlineSize: 500, blockSize: 1000 }],
              devicePixelContentBoxSize: [],
            } as unknown as ResizeObserverEntry,
          ],
          {} as ResizeObserver,
        );
      });
      expect(screen.getByText("Item 0")).toBeVisible();
      expect(actionHeaderRO().className).not.toContain("sticky right-0");
      first.unmount();

      vi.stubGlobal("ResizeObserver", undefined);
      const second = renderWithQueryClient(
        <DataTable
          columns={actionCols}
          data={stableRows}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      const scrollerFallback = second.container.querySelector<HTMLElement>(
        '[data-slot="table-container"]',
      )!;
      let scrollWidthVal = 500;
      let scrollWidthReads = 0;
      Object.defineProperty(scrollerFallback, "clientHeight", { configurable: true, value: 520 });
      Object.defineProperty(scrollerFallback, "clientWidth", { configurable: true, value: 600 });
      Object.defineProperty(scrollerFallback, "scrollWidth", {
        configurable: true,
        get: () => {
          scrollWidthReads += 1;
          return scrollWidthVal;
        },
      });

      act(() => flushStep());
      act(() => flushStep());
      const actionHeaderFallback = () => second.container.querySelectorAll("thead th")[2]!;
      expect(actionHeaderFallback().className).not.toContain("sticky right-0");

      scrollWidthReads = 0;
      act(() => {
        scrollerFallback.scrollTop = 8;
        fireEvent.scroll(scrollerFallback);
        flushStep();
      });
      act(() => flushStep());
      expect(scrollWidthReads).toBe(0);

      scrollWidthVal = 950;
      act(() => {
        scrollerFallback.scrollTop = 100 * 52;
        fireEvent.scroll(scrollerFallback);
        flushStep();
      });
      act(() => flushStep());
      expect(screen.getByText("Item 100")).toBeVisible();
      expect(actionHeaderFallback().className).toContain("sticky right-0");

      scrollWidthVal = 500;
      act(() => {
        scrollerFallback.scrollTop = 0;
        fireEvent.scroll(scrollerFallback);
        flushStep();
      });
      act(() => flushStep());
      expect(screen.getByText("Item 0")).toBeVisible();
      expect(actionHeaderFallback().className).not.toContain("sticky right-0");
      second.unmount();
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });

  it("does not snap back scrollTop at the bottom when a sticky header makes scrollHeight exceed count * estimatedRowHeight", () => {
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      const { container } = renderWithQueryClient(
        <DataTable
          columns={COLUMNS}
          data={makeItems(120)}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 520 });
      Object.defineProperty(scroller, "scrollHeight", {
        configurable: true,
        value: 120 * 52 + 40,
      });

      const bottomScrollTop = 120 * 52 + 40 - 520;
      act(() => {
        scroller.scrollTop = bottomScrollTop;
        fireEvent.scroll(scroller);
      });
      expect(scroller.scrollTop).toBe(bottomScrollTop);
      expect(screen.getByText("Item 119").closest("tr")).toHaveAttribute("aria-rowindex", "121");
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("constructs TanStack core row model in O(visible) rather than O(N) on mount, filter, and scroll at N=10,000", () => {
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      const fullRows = makeItems(10_000);
      const filteredRows = fullRows.slice(0, 5_000);
      const getRowId = vi.fn((r: Item) => r.id);

      const { container, rerender } = renderWithQueryClient(
        <DataTable
          columns={COLUMNS}
          data={fullRows}
          isPending={false}
          error={null}
          getRowId={getRowId}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(getRowId.mock.calls.length).toBeGreaterThan(0);
      expect(getRowId.mock.calls.length).toBeLessThan(50);

      getRowId.mockClear();
      rerender(
        <DataTable
          columns={COLUMNS}
          data={filteredRows}
          isPending={false}
          error={null}
          getRowId={getRowId}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(getRowId.mock.calls.length).toBeGreaterThan(0);
      expect(getRowId.mock.calls.length).toBeLessThan(50);

      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 520 });
      getRowId.mockClear();
      act(() => {
        scroller.scrollTop = 4_000 * 52;
        fireEvent.scroll(scroller);
      });
      expect(getRowId.mock.calls.length).toBeGreaterThan(0);
      expect(getRowId.mock.calls.length).toBeLessThan(50);
      expect(screen.getByText("Item 4000").closest("tr")).toHaveAttribute("aria-rowindex", "4002");
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("handles 10,000 -> 0 -> 10,000 transitions cleanly, detaching and re-attaching observers and resetting scroll window", () => {
    let activeObservers = 0;
    class CountingRO {
      private count = 0;
      observe() {
        if (this.count === 0) activeObservers += 1;
        this.count += 1;
      }
      unobserve() {}
      disconnect() {
        if (this.count > 0) activeObservers -= 1;
        this.count = 0;
      }
    }
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const origRO = globalThis.ResizeObserver;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);
    vi.stubGlobal("ResizeObserver", CountingRO);

    try {
      const fullRows = makeItems(10_000);
      const { container, rerender } = renderWithQueryClient(
        <DataTable
          columns={COLUMNS}
          data={fullRows}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(activeObservers).toBe(1);
      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 520 });
      act(() => {
        scroller.scrollTop = 5_000 * 52;
        fireEvent.scroll(scroller);
      });
      expect(screen.getByText("Item 5000").closest("tr")).toHaveAttribute("aria-rowindex", "5002");

      rerender(
        <DataTable
          columns={COLUMNS}
          data={[]}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "No matches" }}
        />,
      );
      expect(screen.queryByRole("table")).toBeNull();
      expect(screen.getByText("No matches")).toBeVisible();
      expect(activeObservers).toBe(0);

      rerender(
        <DataTable
          columns={COLUMNS}
          data={fullRows}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "No matches" }}
        />,
      );
      expect(activeObservers).toBe(1);
      expect(screen.getByRole("table")).toHaveAttribute("aria-rowcount", "10001");
      expect(screen.getByText("Item 0").closest("tr")).toHaveAttribute("aria-rowindex", "2");
      expect(screen.queryByText("Item 5000")).toBeNull();
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });

  it("preserves scroll position, updates spacer colSpan, and keeps defaultHidden stable when toggling columns at row 5,000", async () => {
    const user = userEvent.setup();
    const cellRenderSpy = vi.fn();
    const cols: ColumnDef<Item>[] = [
      {
        id: "name",
        header: "Name",
        meta: { label: "Name" },
        cell: ({ row }) => {
          cellRenderSpy(row.original.id);
          return <span>{row.original.name}</span>;
        },
      },
      { id: "role", header: "Role", accessorKey: "role", meta: { label: "Role" } },
      { id: "extra", header: "Extra", accessorKey: "id", meta: { label: "Extra" } },
    ];
    let scrollerObserveCount = 0;
    let scrollerRef: HTMLElement | null = null;
    class StableRO {
      observe(target: Element) {
        if (target === scrollerRef || target.getAttribute("data-slot") === "table-container") {
          scrollerObserveCount += 1;
        }
      }
      unobserve() {}
      disconnect() {}
    }
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const origRO = globalThis.ResizeObserver;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);
    vi.stubGlobal("ResizeObserver", StableRO);

    try {
      const fullRows = makeItems(10_000);
      const getRowId = (r: Item) => r.id;
      const { container, rerender } = renderWithQueryClient(
        <DataTable
          columns={cols}
          data={fullRows}
          defaultHidden={["extra"]}
          isPending={false}
          error={null}
          getRowId={getRowId}
          toolbar={<input aria-label="Filter" value="" readOnly />}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      scrollerRef = scroller;
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 520 });
      act(() => {
        scroller.scrollTop = 5_000 * 52;
        fireEvent.scroll(scroller);
      });
      expect(screen.getByText("Item 5000").closest("tr")).toHaveAttribute("aria-rowindex", "5002");
      const spacersBefore = container.querySelectorAll<HTMLTableCellElement>(
        '[data-slot="table-spacer"] td',
      );
      expect(spacersBefore).toHaveLength(2);
      expect(spacersBefore[0]!.colSpan).toBe(2);
      expect(spacersBefore[1]!.colSpan).toBe(2);

      const observesBeforeToggle = scrollerObserveCount;
      await user.click(screen.getByRole("button", { name: "列" }));
      await user.click(await screen.findByRole("menuitemcheckbox", { name: "Extra" }));

      expect(screen.getByRole("columnheader", { name: "Extra" })).toBeVisible();
      expect(screen.getByText("Item 5000").closest("tr")).toHaveAttribute("aria-rowindex", "5002");
      expect(scroller.scrollTop).toBe(5_000 * 52);
      const spacersAfter = container.querySelectorAll<HTMLTableCellElement>(
        '[data-slot="table-spacer"] td',
      );
      expect(spacersAfter[0]!.colSpan).toBe(3);
      expect(spacersAfter[1]!.colSpan).toBe(3);
      expect(scrollerObserveCount).toBe(observesBeforeToggle);

      cellRenderSpy.mockClear();
      rerender(
        <DataTable
          columns={cols}
          data={fullRows}
          defaultHidden={["extra"]}
          isPending={false}
          error={null}
          getRowId={getRowId}
          toolbar={<input aria-label="Filter" value="abc" readOnly />}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(screen.getByRole("columnheader", { name: "Extra" })).toBeVisible();
      expect(cellRenderSpy).toHaveBeenCalledTimes(0);
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });

  it("handles accessRevoked (200 -> 403 -> 503 -> refreshing -> 200) cleanly while virtualized at N=10,000", () => {
    let activeObservers = 0;
    class CountingRO {
      private count = 0;
      observe() {
        if (this.count === 0) activeObservers += 1;
        this.count += 1;
      }
      unobserve() {}
      disconnect() {
        if (this.count > 0) activeObservers -= 1;
        this.count = 0;
      }
    }
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const origRO = globalThis.ResizeObserver;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);
    vi.stubGlobal("ResizeObserver", CountingRO);

    try {
      const fullRows = makeItems(10_000);
      const { container, rerender } = renderWithQueryClient(
        <DataTable
          columns={COLUMNS}
          data={fullRows}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 520 });
      act(() => {
        scroller.scrollTop = 5_000 * 52;
        fireEvent.scroll(scroller);
      });
      expect(screen.getByText("Item 5000")).toBeVisible();
      expect(activeObservers).toBe(1);

      rerender(
        <DataTable
          columns={COLUMNS}
          data={fullRows}
          isPending={false}
          error={new OpenGentApiError(403, "PERMISSION_DENIED", "forbidden")}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(screen.queryByRole("table")).toBeNull();
      expect(screen.queryByText("Item 5000")).toBeNull();
      expect(screen.getByRole("alert")).toBeVisible();
      expect(screen.getByRole("button", { name: "列" })).toBeDisabled();
      expect(activeObservers).toBe(0);

      rerender(
        <DataTable
          columns={COLUMNS}
          data={fullRows}
          isPending={false}
          error={new OpenGentApiError(503, "UNAVAILABLE", "unavailable")}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(screen.queryByRole("table")).toBeNull();
      expect(activeObservers).toBe(0);

      rerender(
        <DataTable
          columns={COLUMNS}
          data={fullRows}
          isPending={false}
          isRefreshing={true}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(screen.getByRole("progressbar", { name: "加载中" })).toBeVisible();
      expect(screen.queryByRole("table")).toBeNull();
      expect(activeObservers).toBe(0);

      rerender(
        <DataTable
          columns={COLUMNS}
          data={fullRows}
          isPending={false}
          isRefreshing={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(activeObservers).toBe(1);
      expect(screen.getByRole("button", { name: "列" })).toBeEnabled();
      expect(screen.getByText("Item 0").closest("tr")).toHaveAttribute("aria-rowindex", "2");
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });

  it("memoizes unchanged visible rows on 1-row virtual scroll shifts so only the entering row renders", () => {
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      const cellRenderSpy = vi.fn();
      const cols: ColumnDef<Item>[] = [
        {
          id: "name",
          header: "Name",
          cell: ({ row }) => {
            cellRenderSpy(row.original.id, "name");
            return <span>{row.original.name}</span>;
          },
        },
        {
          id: "role",
          header: "Role",
          cell: ({ row }) => {
            cellRenderSpy(row.original.id, "role");
            return <span>{row.original.role}</span>;
          },
        },
      ];
      const rows = makeItems(200);
      const getRowId = (r: Item) => r.id;
      const { container } = renderWithQueryClient(
        <DataTable
          columns={cols}
          data={rows}
          isPending={false}
          error={null}
          getRowId={getRowId}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 520 });

      act(() => {
        scroller.scrollTop = 10 * 52;
        fireEvent.scroll(scroller);
      });
      cellRenderSpy.mockClear();

      for (let step = 11; step <= 20; step++) {
        act(() => {
          scroller.scrollTop = step * 52;
          fireEvent.scroll(scroller);
        });
      }
      expect(cellRenderSpy).toHaveBeenCalledTimes(20);
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("supports grouped column headers, accessorFn, nested dot accessorKey, and row.getValue", async () => {
    type NestedItem = {
      id: string;
      profile: { name: string };
      score: number;
    };
    const user = userEvent.setup();
    const cols: ColumnDef<NestedItem>[] = [
      {
        id: "identity",
        header: "Identity",
        columns: [
          {
            id: "profile_name",
            header: "Full Name",
            accessorKey: "profile.name",
            meta: { label: "Full Name" },
          },
          {
            id: "computed_score",
            header: "Score",
            accessorFn: (row) => `${row.score} pts`,
            meta: { label: "Score" },
          },
        ],
      },
      {
        id: "summary",
        header: "Summary",
        cell: ({ row }) => (
          <span>{`${String(row.getValue("profile_name"))}:${String(row.getValue("computed_score"))}`}</span>
        ),
      },
    ];
    const items: NestedItem[] = [{ id: "n1", profile: { name: "Ada" }, score: 99 }];
    renderWithQueryClient(
      <DataTable
        columns={cols}
        data={items}
        isPending={false}
        error={null}
        getRowId={(r) => r.id}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );

    const identityHeader = screen.getByRole("columnheader", { name: "Identity" });
    expect(identityHeader).toHaveAttribute("colspan", "2");
    expect(screen.getByText("Ada")).toBeVisible();
    expect(screen.getByText("99 pts")).toBeVisible();
    expect(screen.getByText("Ada:99 pts")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "列" }));
    await user.click(await screen.findByRole("menuitemcheckbox", { name: "Score" }));
    expect(screen.queryByRole("columnheader", { name: "Score" })).toBeNull();
    expect(screen.getByRole("columnheader", { name: "Identity" })).not.toHaveAttribute("colspan");
  });

  it("skips row cell re-renders when overflow changes on a table without an actions column", () => {
    const callbacks = new Map<number, FrameRequestCallback>();
    let nextId = 1;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      const id = nextId++;
      callbacks.set(id, cb);
      return id;
    });
    vi.stubGlobal("cancelAnimationFrame", (id: number) => {
      callbacks.delete(id);
    });
    const flushAll = () => {
      const pending = [...callbacks.entries()];
      callbacks.clear();
      for (const [, cb] of pending) cb(0);
    };

    try {
      const cellRenderSpy = vi.fn();
      const cols: ColumnDef<Item>[] = [
        {
          id: "name",
          header: "Name",
          cell: ({ row }) => {
            cellRenderSpy(row.original.id);
            return <span>{row.original.name}</span>;
          },
        },
      ];
      const { container } = renderWithQueryClient(
        <DataTable
          columns={cols}
          data={ROWS}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      let scrollWidthVal = 1200;
      Object.defineProperty(scroller, "scrollWidth", {
        configurable: true,
        get: () => scrollWidthVal,
      });
      Object.defineProperty(scroller, "clientWidth", { configurable: true, value: 600 });

      cellRenderSpy.mockClear();
      act(() => flushAll());
      expect(cellRenderSpy).toHaveBeenCalledTimes(0);

      scrollWidthVal = 400;
      fireEvent.scroll(scroller);
      act(() => flushAll());
      expect(cellRenderSpy).toHaveBeenCalledTimes(0);
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("exposes functional typed header, column, row, cell, and table context methods including toggleVisibility and renderValue", async () => {
    const user = userEvent.setup();
    type MetricRow = { id: string; name: string; optionalNote?: string };
    const cols: ColumnDef<MetricRow>[] = [
      {
        id: "name",
        accessorKey: "name",
        meta: { label: "Name" },
        header: ({ column, header, table }) => (
          <button
            type="button"
            onClick={() => table.getColumn("optionalNote")?.toggleVisibility(false)}
          >
            {`${column.id}:${String(column.getIsVisible())}:${String(column.getCanHide())}:${header.colSpan}:${table.getVisibleLeafColumns().length}/${table.getAllLeafColumns().length}:${table.getHeaderGroups().length}:${String(table.getState().columnVisibility.optionalNote !== false)}`}
          </button>
        ),
        cell: ({ row, column, cell, getValue, renderValue, table }) => (
          <span>
            {`${row.id}|${row.index}|${String(getValue())}|${String(renderValue())}|${String(row.renderValue("optionalNote"))}|${String(cell.renderValue())}|${String(column.getIsVisible())}|${row.getVisibleCells().length}/${row.getAllCells().length}|${table.getAllColumns().length}`}
          </span>
        ),
      },
      {
        id: "optionalNote",
        accessorKey: "optionalNote",
        header: "Note",
        meta: { label: "Note" },
      },
    ];

    renderWithQueryClient(
      <DataTable
        columns={cols}
        data={[{ id: "m1", name: "Alpha", optionalNote: undefined }]}
        isPending={false}
        error={null}
        getRowId={(r) => r.id}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );

    const headerBtn = screen.getByRole("button", { name: "name:true:true:1:2/2:1:true" });
    expect(headerBtn).toBeVisible();
    expect(screen.getByText("m1|0|Alpha|Alpha|null|Alpha|true|2/2|2")).toBeVisible();

    await user.click(headerBtn);
    expect(screen.queryByRole("columnheader", { name: "Note" })).toBeNull();
    expect(screen.getByRole("button", { name: "name:true:true:1:1/2:1:false" })).toBeVisible();
    expect(screen.getByText("m1|0|Alpha|Alpha|null|Alpha|true|1/2|2")).toBeVisible();
  });

  it("matches TanStack Table 8.21.3 default accessor formatting, dotted-key precedence, and default header generation", () => {
    type ParityRow = {
      id: string;
      flagTrue: boolean;
      flagFalse: boolean;
      zero: number;
      nil: null;
      undef?: string;
      obj: { nested: number };
      nullProto: Record<string, unknown>;
      "profile.name"?: string;
      profile?: { name: string };
      computedBase: number;
    };
    const nullProtoObj = Object.create(null) as Record<string, unknown>;
    nullProtoObj.k = 1;

    const cols: ColumnDef<ParityRow>[] = [
      { accessorKey: "flagTrue" },
      { accessorKey: "flagFalse" },
      { accessorKey: "zero" },
      { accessorKey: "nil" },
      { accessorKey: "undef" },
      { accessorKey: "obj" },
      { accessorKey: "nullProto" },
      { id: "dotted", accessorKey: "profile.name" },
      { id: "computed", accessorFn: (r) => r.computedBase * 2 },
      { id: "blankHeader", header: "", accessorKey: "id" },
    ];

    const data: ParityRow[] = [
      {
        id: "r1",
        flagTrue: true,
        flagFalse: false,
        zero: 0,
        nil: null,
        undef: undefined,
        obj: { nested: 1 },
        nullProto: nullProtoObj,
        "profile.name": "flat-shadowed",
        profile: { name: "nested-winner" },
        computedBase: 21,
      },
      {
        id: "r2",
        flagTrue: false,
        flagFalse: true,
        zero: 7,
        nil: null,
        undef: "present",
        obj: { nested: 2 },
        nullProto: nullProtoObj,
        "profile.name": "flat-fallback",
        computedBase: 5,
      },
    ];

    const { container } = renderWithQueryClient(
      <DataTable
        columns={cols}
        data={data}
        isPending={false}
        error={null}
        getRowId={(r) => r.id}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );

    const headers = [...container.querySelectorAll("thead th")].map((th) => th.textContent);
    expect(headers).toEqual([
      "flagTrue",
      "flagFalse",
      "zero",
      "nil",
      "undef",
      "obj",
      "nullProto",
      "profile.name",
      "computed",
      "",
    ]);

    const bodyRows = [...container.querySelectorAll("tbody tr")];
    const row1Cells = [...bodyRows[0]!.querySelectorAll("td")].map((td) => td.textContent);
    expect(row1Cells).toEqual([
      "true",
      "false",
      "0",
      "",
      "",
      "[object Object]",
      "",
      "nested-winner",
      "42",
      "r1",
    ]);

    const row2Cells = [...bodyRows[1]!.querySelectorAll("td")].map((td) => td.textContent);
    expect(row2Cells).toEqual([
      "false",
      "true",
      "7",
      "",
      "present",
      "[object Object]",
      "",
      "flat-fallback",
      "10",
      "r2",
    ]);
  });

  it("keeps ResizeObserver and scroll listeners attached across repeated rowCount updates", () => {
    let roConstructs = 0;
    let roDisconnects = 0;
    class CountingRO {
      constructor() {
        roConstructs += 1;
      }
      observe() {}
      unobserve() {}
      disconnect() {
        roDisconnects += 1;
      }
    }
    const origRO = globalThis.ResizeObserver;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("ResizeObserver", CountingRO);
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      const makeRows = (n: number): Item[] =>
        Array.from({ length: n }, (_, i) => ({ id: `r_${i}`, name: `Row ${i}`, role: "Member" }));
      const { container, rerender, unmount } = renderWithQueryClient(
        <DataTable
          columns={COLUMNS}
          data={makeRows(200)}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      const addSpy = vi.spyOn(scroller, "addEventListener");
      const removeSpy = vi.spyOn(scroller, "removeEventListener");

      expect(roConstructs).toBe(1);
      expect(roDisconnects).toBe(0);

      for (let n = 199; n >= 180; n -= 1) {
        rerender(
          <DataTable
            columns={COLUMNS}
            data={makeRows(n)}
            isPending={false}
            error={null}
            getRowId={(r) => r.id}
            empty={{ icon: InboxIcon, title: "Empty" }}
          />,
        );
      }

      expect(roConstructs).toBe(1);
      expect(roDisconnects).toBe(0);
      expect(addSpy).not.toHaveBeenCalledWith("scroll", expect.anything(), expect.anything());
      expect(removeSpy).not.toHaveBeenCalledWith("scroll", expect.anything());

      unmount();
      expect(roDisconnects).toBe(1);
    } finally {
      vi.stubGlobal("ResizeObserver", origRO);
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("clamps unconstrained scroller.clientHeight, constrains physical maxHeight, and scrolls to the 5000th row", () => {
    expect(clampVirtualViewportHeight(0)).toBe(640);
    expect(clampVirtualViewportHeight(800)).toBe(800);
    const maxViewport = Math.max(
      (typeof window !== "undefined" ? window.innerHeight : 900) * 2,
      2400,
    );
    expect(clampVirtualViewportHeight(260_000)).toBeLessThanOrEqual(maxViewport);

    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      const largeRows: Item[] = Array.from({ length: 5_000 }, (_, i) => ({
        id: `u_${i}`,
        name: `User ${i}`,
        role: "Member",
      }));
      const { container, rerender } = renderWithQueryClient(
        <DataTable
          columns={COLUMNS}
          data={largeRows}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 260_000 });
      Object.defineProperty(scroller, "scrollHeight", { configurable: true, value: 260_000 });

      act(() => {
        fireEvent.scroll(scroller);
      });

      expect(scroller.style.maxHeight).toBe(`${maxViewport}px`);
      expect(scroller.style.overflowY).toBe("auto");

      const renderedBodyRows = container.querySelectorAll(
        'tbody tr:not([data-slot="table-spacer"])',
      );
      expect(renderedBodyRows.length).toBeGreaterThan(0);
      expect(renderedBodyRows.length).toBeLessThan(120);

      act(() => {
        scroller.scrollTop = 260_000 - maxViewport;
        fireEvent.scroll(scroller);
      });
      expect(screen.getByText("User 4999")).toBeVisible();

      rerender(
        <DataTable
          columns={COLUMNS}
          data={largeRows.slice(0, 10)}
          isPending={false}
          error={null}
          getRowId={(r) => r.id}
          empty={{ icon: InboxIcon, title: "Empty" }}
        />,
      );
      expect(scroller.style.maxHeight).toBe("");
      expect(scroller.style.overflowY).toBe("");
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("matches TanStack Table dotted-key shadowing fallback across nested undefined, falsy, null, and deep objects", () => {
    type ShadowRow = {
      id: string;
      a?: Record<string, unknown> | null;
      "a.b"?: string;
      "a.b.c"?: string;
    };
    const nullProtoNested = Object.create(null) as Record<string, unknown>;
    const nullProtoRow = Object.create(null) as ShadowRow;
    nullProtoRow.id = "nullProto";
    nullProtoRow.a = nullProtoNested;
    nullProtoRow["a.b"] = "flat-null-proto";

    const rows: ShadowRow[] = [
      { id: "emptyNested", a: {}, "a.b": "flat-empty" },
      { id: "undefNested", a: { b: undefined }, "a.b": "flat-undef" },
      { id: "nullNested", a: { b: null }, "a.b": "flat-null" },
      { id: "zeroNested", a: { b: 0 }, "a.b": "flat-zero" },
      { id: "falseNested", a: { b: false }, "a.b": "flat-false" },
      { id: "emptyStrNested", a: { b: "" }, "a.b": "flat-empty-str" },
      { id: "nullParent", a: null, "a.b": "flat-null-parent" },
      { id: "deepEmpty", a: { b: {} }, "a.b.c": "flat3" },
      nullProtoRow,
    ];
    const cols: ColumnDef<ShadowRow>[] = [
      { id: "ab", accessorKey: "a.b", header: "AB" },
      { id: "abc", accessorKey: "a.b.c", header: "ABC" },
    ];

    const { container } = renderWithQueryClient(
      <DataTable
        columns={cols}
        data={rows}
        isPending={false}
        error={null}
        getRowId={(r) => r.id}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );

    const matrix = [...container.querySelectorAll("tbody tr")].map((tr) =>
      [...tr.querySelectorAll("td")].map((td) => td.textContent),
    );
    expect(matrix).toEqual([
      ["flat-empty", ""],
      ["flat-undef", ""],
      ["", ""],
      ["0", ""],
      ["false", ""],
      ["", ""],
      ["flat-null-parent", ""],
      ["[object Object]", "flat3"],
      ["flat-null-proto", ""],
    ]);
  });

  it("disambiguates colliding auto-derived column IDs without overwriting cells or visibility toggles", async () => {
    const user = userEvent.setup();
    type CollideRow = { id: string; a: { b: string }; a_b: string; extra: string };
    const seenColumnIds: string[] = [];
    const cols: ColumnDef<CollideRow>[] = [
      {
        accessorKey: "a.b",
        header: "Nested AB",
        meta: { label: "Nested AB" },
        cell: ({ column, getValue }) => {
          seenColumnIds.push(column.id);
          return <span>{`${column.id}=${String(getValue())}`}</span>;
        },
      },
      {
        accessorKey: "a_b",
        header: "Flat AB",
        meta: { label: "Flat AB" },
        cell: ({ column, getValue }) => {
          seenColumnIds.push(column.id);
          return <span>{`${column.id}=${String(getValue())}`}</span>;
        },
      },
      {
        id: "a_b_1",
        accessorKey: "extra",
        header: "Explicit Suffixed",
        meta: { label: "Explicit Suffixed" },
        cell: ({ column, getValue }) => {
          seenColumnIds.push(column.id);
          return <span>{`${column.id}=${String(getValue())}`}</span>;
        },
      },
    ];

    renderWithQueryClient(
      <DataTable
        columns={cols}
        data={[{ id: "c1", a: { b: "nested-val" }, a_b: "flat-val", extra: "extra-val" }]}
        isPending={false}
        error={null}
        getRowId={(r) => r.id}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );

    expect(new Set(seenColumnIds).size).toBe(3);
    expect(screen.getByText(/=nested-val/)).toBeVisible();
    expect(screen.getByText(/=flat-val/)).toBeVisible();
    expect(screen.getByText(/=extra-val/)).toBeVisible();

    await user.click(screen.getByRole("button", { name: "列" }));
    await user.click(await screen.findByRole("menuitemcheckbox", { name: "Flat AB" }));
    expect(screen.queryByText(/=flat-val/)).toBeNull();
    expect(screen.getByText(/=nested-val/)).toBeVisible();
    expect(screen.getByText(/=extra-val/)).toBeVisible();
  });

  it("synchronizes reactive defaultHidden changes while preserving explicit user toggles and inline array stability", async () => {
    const user = userEvent.setup();
    const cellSpy = vi.fn();
    type ThreeCol = { id: string; a: string; b: string; c: string };
    const cols: ColumnDef<ThreeCol>[] = [
      {
        id: "a",
        accessorKey: "a",
        header: "Col A",
        meta: { label: "Col A" },
        cell: ({ getValue }) => {
          cellSpy("a");
          return <span>{String(getValue())}</span>;
        },
      },
      { id: "b", accessorKey: "b", header: "Col B", meta: { label: "Col B" } },
      { id: "c", accessorKey: "c", header: "Col C", meta: { label: "Col C" } },
    ];
    const data: ThreeCol[] = [{ id: "1", a: "va", b: "vb", c: "vc" }];
    const getRowId = (r: ThreeCol) => r.id;

    const { rerender } = renderWithQueryClient(
      <DataTable
        columns={cols}
        data={data}
        isPending={false}
        error={null}
        getRowId={getRowId}
        defaultHidden={["b"]}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );

    expect(screen.getByRole("columnheader", { name: "Col A" })).toBeVisible();
    expect(screen.queryByRole("columnheader", { name: "Col B" })).toBeNull();
    expect(screen.getByRole("columnheader", { name: "Col C" })).toBeVisible();

    cellSpy.mockClear();
    rerender(
      <DataTable
        columns={cols}
        data={data}
        isPending={false}
        error={null}
        getRowId={getRowId}
        defaultHidden={["b"]}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );
    expect(cellSpy).toHaveBeenCalledTimes(0);

    await user.click(screen.getByRole("button", { name: "列" }));
    await user.click(await screen.findByRole("menuitemcheckbox", { name: "Col B" }));
    expect(screen.getByRole("columnheader", { name: "Col B" })).toBeVisible();

    rerender(
      <DataTable
        columns={cols}
        data={data}
        isPending={false}
        error={null}
        getRowId={getRowId}
        defaultHidden={["b", "c"]}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );
    expect(screen.getByRole("columnheader", { name: "Col A" })).toBeVisible();
    expect(screen.getByRole("columnheader", { name: "Col B" })).toBeVisible();
    expect(screen.queryByRole("columnheader", { name: "Col C" })).toBeNull();

    rerender(
      <DataTable
        columns={cols}
        data={data}
        isPending={false}
        error={null}
        getRowId={getRowId}
        defaultHidden={[]}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );
    expect(screen.getByRole("columnheader", { name: "Col A" })).toBeVisible();
    expect(screen.getByRole("columnheader", { name: "Col B" })).toBeVisible();
    expect(screen.getByRole("columnheader", { name: "Col C" })).toBeVisible();
  });

  it("computes real multi-level grouped header rowSpan and collapses maxDepth when deep groups are hidden", async () => {
    const user = userEvent.setup();
    type DeepRow = { id: string; a: string; b: string; c: string; flat: string };
    const cols: ColumnDef<DeepRow>[] = [
      {
        id: "topGroup",
        header: ({ header }) => <span>{`Top(r=${header.rowSpan},c=${header.colSpan})`}</span>,
        columns: [
          {
            id: "midGroup",
            header: ({ header }) => <span>{`Mid(r=${header.rowSpan},c=${header.colSpan})`}</span>,
            columns: [
              { id: "a", accessorKey: "a", header: "Leaf A", meta: { label: "Leaf A" } },
              { id: "b", accessorKey: "b", header: "Leaf B", meta: { label: "Leaf B" } },
            ],
          },
          {
            id: "c",
            accessorKey: "c",
            header: ({ header }) => <span>{`LeafC(r=${header.rowSpan})`}</span>,
            meta: { label: "Leaf C" },
          },
        ],
      },
      {
        id: "flat",
        accessorKey: "flat",
        header: ({ header }) => <span>{`Flat(r=${header.rowSpan})`}</span>,
        meta: { label: "Flat" },
      },
    ];

    const { container } = renderWithQueryClient(
      <DataTable
        columns={cols}
        data={[{ id: "1", a: "1", b: "2", c: "3", flat: "4" }]}
        isPending={false}
        error={null}
        getRowId={(r) => r.id}
        empty={{ icon: InboxIcon, title: "Empty" }}
      />,
    );

    expect(container.querySelectorAll("thead tr")).toHaveLength(3);
    const topTh = screen.getByRole("columnheader", { name: "Top(r=1,c=3)" });
    expect(topTh).toHaveAttribute("colspan", "3");
    expect(topTh).not.toHaveAttribute("rowspan");

    const flatTh = screen.getByRole("columnheader", { name: "Flat(r=3)" });
    expect(flatTh).toHaveAttribute("rowspan", "3");

    const midTh = screen.getByRole("columnheader", { name: "Mid(r=1,c=2)" });
    expect(midTh).toHaveAttribute("colspan", "2");

    const leafCTh = screen.getByRole("columnheader", { name: "LeafC(r=2)" });
    expect(leafCTh).toHaveAttribute("rowspan", "2");

    await user.click(screen.getByRole("button", { name: "列" }));
    await user.click(await screen.findByRole("menuitemcheckbox", { name: "Leaf A" }));
    await user.click(await screen.findByRole("menuitemcheckbox", { name: "Leaf B" }));

    expect(container.querySelectorAll("thead tr")).toHaveLength(2);
    expect(screen.getByRole("columnheader", { name: "Flat(r=2)" })).toHaveAttribute("rowspan", "2");
    expect(screen.getByRole("columnheader", { name: "LeafC(r=1)" })).not.toHaveAttribute("rowspan");
  });
});
