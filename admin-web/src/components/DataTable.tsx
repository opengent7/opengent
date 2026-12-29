import {
  type ColumnDef,
  type ColumnDefTemplate,
  getCoreRowModel,
  type OnChangeFn,
  type RowData,
  useReactTable,
  type VisibilityState,
} from "@tanstack/react-table";
import {
  ChevronLeftIcon,
  ChevronRightIcon,
  Columns3Icon,
  SearchIcon,
  type AppIcon,
} from "~/components/icons";
import { memo, type ReactNode, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Skeleton } from "~/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { cn } from "~/lib/utils";
import {
  computeVirtualWindow,
  DEFAULT_ROW_HEIGHT,
  DEFAULT_VIEWPORT_HEIGHT,
  DEFAULT_VIRTUAL_THRESHOLD,
} from "~/lib/virtualWindow";

declare module "@tanstack/react-table" {
  // oxlint-disable-next-line no-unused-vars -- TanStack Table 的模块扩展要求保留泛型参数。
  interface ColumnMeta<TData extends RowData, TValue> {
    label?: string;
    className?: string;
  }
}

const NONE: string[] = [];
const EMPTY_DATA: never[] = [];
const CORE_ROW_MODEL = getCoreRowModel();

function getCachedCoreRowModel<T>() {
  return CORE_ROW_MODEL as unknown as ReturnType<typeof getCoreRowModel<T>>;
}

type LeafColumnInfo = {
  id: string;
  label: string | undefined;
  canHide: boolean;
};

function getColumnId<T>(col: ColumnDef<T>): string | undefined {
  if (col.id != null) {
    const id = String(col.id);
    if (id) return id;
  }
  if ("accessorKey" in col && typeof col.accessorKey === "string" && col.accessorKey) {
    return col.accessorKey.replaceAll(".", "_");
  }
  if (typeof col.header === "string" && col.header) {
    return col.header;
  }
  return undefined;
}

function collectLeafColumns<T>(columns: readonly ColumnDef<T>[]): LeafColumnInfo[] {
  const out: LeafColumnInfo[] = [];
  for (const col of columns) {
    if ("columns" in col && Array.isArray(col.columns) && col.columns.length > 0) {
      out.push(...collectLeafColumns(col.columns as readonly ColumnDef<T>[]));
    } else {
      const id = getColumnId(col);
      if (id !== undefined) {
        out.push({
          id,
          label: col.meta?.label,
          canHide: col.enableHiding ?? true,
        });
      }
    }
  }
  return out;
}

function getResizeEntrySize(entry: ResizeObserverEntry) {
  const box = Array.isArray(entry.borderBoxSize) ? entry.borderBoxSize[0] : entry.borderBoxSize;
  return {
    width: box?.inlineSize ?? entry.contentRect?.width,
    height: box?.blockSize ?? entry.contentRect?.height,
  };
}

const ROW_CLICK_INTERACTIVE_SELECTOR =
  'a, button, input, select, textarea, label, summary, [role="button"], [role="link"], [role="menuitem"], [role="checkbox"], [role="switch"], [data-row-click-ignore]';

function isInteractiveRowTarget(target: EventTarget | null, rowEl: HTMLElement): boolean {
  if (!(target instanceof Node) || !rowEl.contains(target)) return true;
  if (!(target instanceof Element)) return false;
  const interactive = target.closest(ROW_CLICK_INTERACTIVE_SELECTOR);
  return Boolean(interactive && rowEl.contains(interactive));
}

// external: TanStack Table's flexRender uses createElement, which unmounts/remounts cell DOM when inline ColumnDef arrows are recreated.
function renderTemplate<TProps extends object>(
  template: ColumnDefTemplate<TProps> | undefined,
  props: TProps,
): ReactNode {
  if (!template) return null;
  return typeof template === "function" ? template(props) : template;
}

export type CursorPagination = {
  hasPrev: boolean;
  hasNext: boolean;
  onPrev: () => void;
  onNext: () => void;
};

type DataTableProps<T> = {
  columns: ColumnDef<T>[];
  data: T[] | undefined;
  isPending: boolean;
  isRefreshing?: boolean;
  error: unknown;
  onRetry?: () => void;
  getRowId?: (row: T) => string;
  empty: { icon: AppIcon; title: string; description?: string; action?: ReactNode };
  hasFilters?: boolean;
  onResetFilters?: () => void;
  toolbar?: ReactNode;
  pagination?: CursorPagination;
  defaultHidden?: string[];
  onRowClick?: (row: T) => void;
  isRowClickable?: (row: T) => boolean;
  virtualizeThreshold?: number;
  estimatedRowHeight?: number;
};

type DataTableSurfaceProps<T> = {
  columns: ColumnDef<T>[];
  rows: T[];
  visibility: VisibilityState;
  onVisibilityChange: OnChangeFn<VisibilityState>;
  getRowId?: (row: T) => string;
  onRowClick?: (row: T) => void;
  isRowClickable?: (row: T) => boolean;
  virtualizeThreshold: number;
  estimatedRowHeight: number;
};

function DataTableSurfaceImpl<T>({
  columns,
  rows,
  visibility,
  onVisibilityChange,
  getRowId,
  onRowClick,
  isRowClickable,
  virtualizeThreshold,
  estimatedRowHeight,
}: DataTableSurfaceProps<T>) {
  const scrollerRef = useRef<HTMLDivElement>(null);
  const [hasRightOverflow, setHasRightOverflow] = useState(false);
  const lastOverflowRef = useRef(false);
  const [scrollMetrics, setScrollMetrics] = useState({
    scrollTop: 0,
    viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
  });
  const lastMetricsRef = useRef({
    scrollTop: 0,
    viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
  });
  const lastWindowRef = useRef({ startIndex: -1, endIndex: -1 });
  const prevRowCountRef = useRef(0);
  const hasResizeObserverRef = useRef(false);
  const scheduleOverflowCheckRef = useRef<(() => void) | null>(null);

  const rowCount = rows.length;
  const isVirtualized = rowCount > virtualizeThreshold;
  const virtualWindow = isVirtualized
    ? computeVirtualWindow(
        scrollMetrics.scrollTop,
        scrollMetrics.viewportHeight,
        rowCount,
        estimatedRowHeight,
      )
    : null;
  const virtualStart = virtualWindow?.startIndex ?? -1;
  const virtualEnd = virtualWindow?.endIndex ?? -1;
  const startOffset = virtualWindow?.startIndex ?? 0;
  const visibleData = virtualWindow
    ? rows.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : rows;
  const resolvedGetRowId =
    getRowId ??
    (isVirtualized ? (_row: T, index: number) => String(startOffset + index) : undefined);

  // oxlint-disable-next-line react/incompatible-library -- TanStack Table 返回不可记忆的函数，React Compiler 跳过本组件的记忆化是预期行为。
  const table = useReactTable({
    data: visibleData,
    columns,
    getRowId: resolvedGetRowId,
    getCoreRowModel: getCachedCoreRowModel<T>(),
    manualPagination: true,
    state: { columnVisibility: visibility },
    onColumnVisibilityChange: onVisibilityChange,
  });
  const renderedRows = table.getRowModel().rows;
  const visibleLeafCols = table.getVisibleLeafColumns();
  const colSpan = Math.max(visibleLeafCols.length + (onRowClick ? 1 : 0), 1);

  useEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller) {
      if (lastOverflowRef.current) {
        lastOverflowRef.current = false;
        setHasRightOverflow(false);
      }
      return;
    }
    let rafId: number | null = null;
    let scheduled = false;
    let needsOverflowCheck = false;
    let needsVirtualSync = false;
    let lastScrollLeft = 0;
    let lastScrollerWidth = -1;
    let lastScrollerHeight = -1;
    let lastTableWidth = -1;
    let pendingShrinkClamp = rowCount < prevRowCountRef.current;
    prevRowCountRef.current = rowCount;
    const cancelScheduledFrame = () => {
      if (rafId !== null) {
        cancelAnimationFrame(rafId);
        rafId = null;
      }
      scheduled = false;
      needsOverflowCheck = false;
      needsVirtualSync = false;
    };
    const syncVirtualWindow = () => {
      if (!isVirtualized) {
        pendingShrinkClamp = false;
        if (lastMetricsRef.current.scrollTop !== 0) {
          const updated = { ...lastMetricsRef.current, scrollTop: 0 };
          lastMetricsRef.current = updated;
          setScrollMetrics(updated);
        }
        return;
      }
      const viewportHeight = scroller.clientHeight || DEFAULT_VIEWPORT_HEIGHT;
      if (scroller.scrollHeight > 0) {
        const domMaxScrollTop = Math.max(0, scroller.scrollHeight - viewportHeight);
        if (scroller.scrollTop > domMaxScrollTop) {
          scroller.scrollTop = domMaxScrollTop;
        }
      } else if (pendingShrinkClamp) {
        const estimatedMaxScrollTop = Math.max(0, rowCount * estimatedRowHeight - viewportHeight);
        if (scroller.scrollTop > estimatedMaxScrollTop) {
          scroller.scrollTop = estimatedMaxScrollTop;
        }
      }
      pendingShrinkClamp = false;
      const nextScrollTop = scroller.scrollTop;
      const next = computeVirtualWindow(
        nextScrollTop,
        viewportHeight,
        rowCount,
        estimatedRowHeight,
      );
      const prev = lastWindowRef.current;
      if (next.startIndex !== prev.startIndex || next.endIndex !== prev.endIndex) {
        lastWindowRef.current = { startIndex: next.startIndex, endIndex: next.endIndex };
        const cur = lastMetricsRef.current;
        if (cur.scrollTop !== nextScrollTop || cur.viewportHeight !== viewportHeight) {
          const updated = { scrollTop: nextScrollTop, viewportHeight };
          lastMetricsRef.current = updated;
          setScrollMetrics(updated);
        }
      }
    };
    const updateOverflow = (scrollLeft?: number) => {
      const nextScrollLeft = scrollLeft ?? scroller.scrollLeft;
      lastScrollLeft = nextScrollLeft;
      const next = scroller.scrollWidth - scroller.clientWidth - nextScrollLeft > 1;
      if (next !== lastOverflowRef.current) {
        lastOverflowRef.current = next;
        setHasRightOverflow(next);
      }
    };
    const scheduleFlush = () => {
      if (scheduled) return;
      scheduled = true;
      const id = requestAnimationFrame(() => {
        scheduled = false;
        rafId = null;
        const checkOverflow = needsOverflowCheck;
        const syncVirtual = needsVirtualSync;
        needsOverflowCheck = false;
        needsVirtualSync = false;
        const scrollLeft = scroller.scrollLeft;
        if (checkOverflow || scrollLeft !== lastScrollLeft) {
          updateOverflow(scrollLeft);
        }
        if (syncVirtual) {
          syncVirtualWindow();
        }
      });
      if (scheduled) {
        rafId = id;
      }
    };
    const updateAll = () => {
      cancelScheduledFrame();
      updateOverflow();
      syncVirtualWindow();
    };
    const tableEl = scroller.querySelector("table");
    const handleResize: ResizeObserverCallback = (entries) => {
      if (entries.length === 0) {
        updateAll();
        return;
      }
      let shouldCheckOverflow = false;
      let shouldSyncVirtual = false;
      for (const entry of entries) {
        const { width, height } = getResizeEntrySize(entry);
        if (entry.target === scroller) {
          if (
            width === undefined ||
            lastScrollerWidth < 0 ||
            Math.abs(width - lastScrollerWidth) >= 0.5
          ) {
            if (width !== undefined) lastScrollerWidth = width;
            shouldCheckOverflow = true;
          }
          if (
            height === undefined ||
            lastScrollerHeight < 0 ||
            Math.abs(height - lastScrollerHeight) >= 0.5
          ) {
            if (height !== undefined) lastScrollerHeight = height;
            shouldSyncVirtual = true;
          }
        } else if (entry.target === tableEl) {
          if (
            width === undefined ||
            lastTableWidth < 0 ||
            Math.abs(width - lastTableWidth) >= 0.5
          ) {
            if (width !== undefined) lastTableWidth = width;
            shouldCheckOverflow = true;
          }
        } else {
          shouldCheckOverflow = true;
          shouldSyncVirtual = true;
        }
      }
      if (!shouldCheckOverflow && !shouldSyncVirtual) return;
      if (shouldCheckOverflow) {
        needsOverflowCheck = false;
        updateOverflow();
      }
      if (shouldSyncVirtual) {
        needsVirtualSync = false;
        syncVirtualWindow();
      }
      if (!needsOverflowCheck && !needsVirtualSync) {
        cancelScheduledFrame();
      }
    };
    const onScroll = () => {
      needsVirtualSync = true;
      scheduleFlush();
    };
    scheduleOverflowCheckRef.current = () => {
      needsOverflowCheck = true;
      scheduleFlush();
    };
    lastWindowRef.current = { startIndex: -1, endIndex: -1 };
    if (!isVirtualized && scroller.scrollTop !== 0) {
      scroller.scrollTop = 0;
    }
    scroller.addEventListener("scroll", onScroll, { passive: true });
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(handleResize) : null;
    observer?.observe(scroller);
    if (tableEl) observer?.observe(tableEl);
    hasResizeObserverRef.current = observer !== null;
    needsOverflowCheck = true;
    needsVirtualSync = true;
    scheduleFlush();
    return () => {
      hasResizeObserverRef.current = false;
      scheduleOverflowCheckRef.current = null;
      cancelScheduledFrame();
      scroller.removeEventListener("scroll", onScroll);
      observer?.disconnect();
    };
  }, [rowCount, isVirtualized, estimatedRowHeight]);

  useEffect(() => {
    scheduleOverflowCheckRef.current?.();
  }, [rows, columns, visibility]);

  useEffect(() => {
    if (!hasResizeObserverRef.current && virtualStart >= 0) {
      scheduleOverflowCheckRef.current?.();
    }
  }, [virtualStart, virtualEnd]);

  return (
    <Table
      containerRef={scrollerRef}
      containerClassName={isVirtualized ? "max-h-[70vh] overflow-y-auto" : undefined}
      aria-rowcount={isVirtualized ? rowCount + 1 : undefined}
    >
      <TableHeader
        className={isVirtualized ? "sticky top-0 z-10 bg-muted in-surface:bg-card" : undefined}
      >
        {table.getHeaderGroups().map((hg) => (
          <TableRow key={hg.id} aria-rowindex={isVirtualized ? 1 : undefined}>
            {hg.headers.map((h) => (
              <TableHead
                key={h.id}
                className={cn(
                  h.column.columnDef.meta?.className,
                  h.column.id === "actions" &&
                    hasRightOverflow &&
                    cn(
                      "sticky right-0 bg-muted shadow-[-1px_0_0_var(--border)] in-surface:bg-card",
                      isVirtualized ? "z-20" : "z-10",
                    ),
                )}
              >
                {h.isPlaceholder ? null : renderTemplate(h.column.columnDef.header, h.getContext())}
              </TableHead>
            ))}
            {onRowClick ? <TableHead aria-hidden="true" className="w-8 px-2" /> : null}
          </TableRow>
        ))}
      </TableHeader>
      <TableBody>
        {virtualWindow && virtualWindow.topSpacer > 0 ? (
          <tr aria-hidden="true" data-slot="table-spacer">
            <td
              colSpan={colSpan}
              style={{ height: virtualWindow.topSpacer, padding: 0, border: 0 }}
            />
          </tr>
        ) : null}
        {renderedRows.map((row) => {
          const rowClickable =
            Boolean(onRowClick) && (isRowClickable ? isRowClickable(row.original) : true);
          return (
            <TableRow
              key={row.id}
              aria-rowindex={isVirtualized ? startOffset + row.index + 2 : undefined}
              className={cn(rowClickable && "group/row cursor-pointer")}
              onClick={
                rowClickable && onRowClick
                  ? (e) => {
                      if (e.defaultPrevented) return;
                      if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
                      if (isInteractiveRowTarget(e.target, e.currentTarget)) return;
                      if (typeof window !== "undefined" && window.getSelection()?.toString()) {
                        return;
                      }
                      onRowClick(row.original);
                    }
                  : undefined
              }
            >
              {row.getVisibleCells().map((cell) => (
                <TableCell
                  key={cell.id}
                  className={cn(
                    cell.column.columnDef.meta?.className,
                    cell.column.id === "actions" &&
                      hasRightOverflow &&
                      "sticky right-0 z-10 bg-card shadow-[-1px_0_0_var(--border)]",
                  )}
                >
                  {renderTemplate(cell.column.columnDef.cell, cell.getContext())}
                </TableCell>
              ))}
              {onRowClick ? (
                <TableCell aria-hidden="true" className="w-8 px-2 text-right">
                  {rowClickable ? (
                    <ChevronRightIcon
                      data-slot="row-click-cue"
                      className="inline-block size-4 text-muted-foreground/70 transition-colors group-hover/row:text-foreground"
                    />
                  ) : null}
                </TableCell>
              ) : null}
            </TableRow>
          );
        })}
        {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
          <tr aria-hidden="true" data-slot="table-spacer">
            <td
              colSpan={colSpan}
              style={{ height: virtualWindow.bottomSpacer, padding: 0, border: 0 }}
            />
          </tr>
        ) : null}
      </TableBody>
    </Table>
  );
}

const DataTableSurface = memo(DataTableSurfaceImpl) as typeof DataTableSurfaceImpl;

export function DataTable<T>({
  columns,
  data,
  isPending,
  isRefreshing = false,
  error,
  onRetry,
  getRowId,
  empty,
  hasFilters = false,
  onResetFilters,
  toolbar,
  pagination,
  defaultHidden = NONE,
  onRowClick,
  isRowClickable,
  virtualizeThreshold = DEFAULT_VIRTUAL_THRESHOLD,
  estimatedRowHeight = DEFAULT_ROW_HEIGHT,
}: DataTableProps<T>) {
  const { t } = useTranslation();
  const [visibility, setVisibility] = useState<VisibilityState>(() =>
    Object.fromEntries(defaultHidden.map((id) => [id, false])),
  );
  const rows = data ?? (EMPTY_DATA as T[]);
  const rowCount = rows.length;
  const leafColumns = collectLeafColumns(columns);
  const hideable = leafColumns.filter((c) => c.label);
  const visibleHideableCount = hideable.filter((c) => visibility[c.id] !== false).length;
  const visibleLeafColCount = leafColumns.filter((c) => visibility[c.id] !== false).length;
  const showColumnsMenu = hideable.length > 0;
  const hasRows = rowCount > 0;
  const isAccessError =
    isApiError(error) && (error.status === 401 || error.status === 403 || error.status === 404);
  const [accessRevoked, setAccessRevoked] = useState(false);
  if (isAccessError && !accessRevoked) {
    setAccessRevoked(true);
  } else if (!error && !isPending && !isRefreshing && accessRevoked) {
    setAccessRevoked(false);
  }
  const hideStaleRows = isAccessError || accessRevoked;

  let body: ReactNode;
  if ((isPending && !hasRows) || (hideStaleRows && !error && (isPending || isRefreshing))) {
    const colCount = Math.max(visibleLeafColCount, 3);
    body = (
      <div role="progressbar" aria-busy="true" aria-label={t("status.loading")}>
        <span className="sr-only">{t("status.loading")}</span>
        <div
          aria-hidden="true"
          className="flex h-10 items-center gap-4 border-b bg-muted/50 px-4 in-surface:bg-transparent"
        >
          {Array.from({ length: colCount }, (_, c) => (
            <Skeleton key={c} className={cn("h-3.5", c === 0 ? "w-28" : "w-20")} />
          ))}
        </div>
        <div aria-hidden="true" className="divide-y">
          {Array.from({ length: 5 }, (_, r) => (
            <div key={r} className="flex h-12 items-center gap-4 px-4">
              {Array.from({ length: colCount }, (_, c) => (
                <Skeleton
                  key={c}
                  className={cn(
                    "h-4",
                    c === 0 ? "w-32" : c === colCount - 1 ? "ml-auto w-16" : "w-24",
                  )}
                />
              ))}
            </div>
          ))}
        </div>
      </div>
    );
  } else if (error && (!hasRows || hideStaleRows)) {
    body = (
      <div className="p-4">
        <ErrorAlert error={error} title={t("table.loadFailed")} onRetry={onRetry} />
      </div>
    );
  } else if (!hasRows) {
    const resolvedEmpty =
      hasFilters && onResetFilters
        ? {
            icon: SearchIcon,
            title: t("table.noMatch"),
            description: t("table.noMatchDescription"),
            action: (
              <Button variant="outline" size="sm" onClick={onResetFilters}>
                {t("actions.resetFilters")}
              </Button>
            ),
          }
        : empty;
    body = (
      <Empty>
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <resolvedEmpty.icon />
          </EmptyMedia>
          <EmptyTitle>{resolvedEmpty.title}</EmptyTitle>
          {resolvedEmpty.description ? (
            <EmptyDescription>{resolvedEmpty.description}</EmptyDescription>
          ) : null}
        </EmptyHeader>
        {resolvedEmpty.action ? <EmptyContent>{resolvedEmpty.action}</EmptyContent> : null}
      </Empty>
    );
  } else {
    body = (
      <>
        {error ? (
          <div className="border-b p-3">
            <ErrorAlert error={error} title={t("table.loadFailed")} onRetry={onRetry} />
          </div>
        ) : null}
        <DataTableSurface
          columns={columns}
          rows={rows}
          visibility={visibility}
          onVisibilityChange={setVisibility}
          getRowId={getRowId}
          onRowClick={onRowClick}
          isRowClickable={isRowClickable}
          virtualizeThreshold={virtualizeThreshold}
          estimatedRowHeight={estimatedRowHeight}
        />
      </>
    );
  }

  return (
    <div className="flex flex-col gap-3">
      {toolbar || showColumnsMenu ? (
        <div className="flex flex-wrap items-center gap-2">
          <div className="flex flex-1 flex-wrap items-center gap-2">{toolbar}</div>
          {showColumnsMenu ? (
            <DropdownMenu>
              <DropdownMenuTrigger
                render={
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={(!isPending && !hasRows) || hideStaleRows}
                  />
                }
              >
                <Columns3Icon data-icon="inline-start" />
                {t("table.columns")}
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuGroup aria-label={t("table.showColumns")}>
                  {hideable.map((c) => {
                    const checked = visibility[c.id] !== false;
                    return (
                      <DropdownMenuCheckboxItem
                        key={c.id}
                        checked={checked}
                        closeOnClick={false}
                        disabled={checked && visibleHideableCount <= 1}
                        onCheckedChange={(v) => {
                          if (!c.canHide) return;
                          setVisibility((prev) => ({ ...prev, [c.id]: Boolean(v) }));
                        }}
                      >
                        {c.label}
                      </DropdownMenuCheckboxItem>
                    );
                  })}
                </DropdownMenuGroup>
              </DropdownMenuContent>
            </DropdownMenu>
          ) : null}
        </div>
      ) : null}
      <div
        aria-busy={isRefreshing && !isPending ? true : undefined}
        className="relative overflow-hidden rounded-xl border bg-card in-surface:rounded-none in-surface:border-0 in-surface:bg-transparent"
      >
        {isRefreshing && !isPending && !hideStaleRows ? (
          <div
            role="progressbar"
            aria-label={t("status.loading")}
            className="pointer-events-none absolute inset-x-0 top-0 z-20 h-0.5 bg-primary/60"
          />
        ) : null}
        {body}
      </div>
      {!hideStaleRows && pagination && (pagination.hasPrev || pagination.hasNext) ? (
        <div className="flex items-center justify-end gap-2">
          <Button
            variant="outline"
            size="sm"
            disabled={!pagination.hasPrev || isRefreshing}
            onClick={pagination.onPrev}
          >
            <ChevronLeftIcon data-icon="inline-start" />
            {t("table.prev")}
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={!pagination.hasNext || isRefreshing}
            onClick={pagination.onNext}
          >
            {t("table.next")}
            <ChevronRightIcon data-icon="inline-end" />
          </Button>
        </div>
      ) : null}
    </div>
  );
}
