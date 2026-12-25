import {
  type ColumnDef,
  type ColumnDefTemplate,
  getCoreRowModel,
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
import { type ReactNode, useEffect, useRef, useState } from "react";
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
  const frameRef = useRef<HTMLDivElement>(null);
  const [hasRightOverflow, setHasRightOverflow] = useState(false);
  const [scrollMetrics, setScrollMetrics] = useState({
    scrollTop: 0,
    viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
  });
  const lastWindowRef = useRef({ startIndex: -1, endIndex: -1 });
  const scheduleOverflowCheckRef = useRef<(() => void) | null>(null);
  // oxlint-disable-next-line react/incompatible-library -- TanStack Table 返回不可记忆的函数，React Compiler 跳过本组件的记忆化是预期行为。
  const table = useReactTable({
    data: data ?? [],
    columns,
    getRowId,
    getCoreRowModel: getCoreRowModel(),
    manualPagination: true,
    state: { columnVisibility: visibility },
    onColumnVisibilityChange: setVisibility,
  });
  const allRows = table.getRowModel().rows;
  const rowCount = allRows.length;
  const isVirtualized = rowCount > virtualizeThreshold;
  const hideable = table.getAllLeafColumns().filter((c) => c.columnDef.meta?.label);
  const visibleHideableCount = hideable.filter((c) => c.getIsVisible()).length;
  const visibleLeafCols = table.getVisibleLeafColumns();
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
  const showTable = hasRows && !hideStaleRows;

  useEffect(() => {
    if (!showTable) {
      setHasRightOverflow(false);
      return;
    }
    const scroller = frameRef.current?.querySelector<HTMLElement>('[data-slot="table-container"]');
    if (!scroller) {
      setHasRightOverflow(false);
      return;
    }
    let rafId: number | null = null;
    let scheduled = false;
    let needsOverflowCheck = false;
    let needsVirtualSync = false;
    let lastScrollLeft = 0;
    let lastOverflow: boolean | null = null;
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
      if (!isVirtualized) return;
      const viewportHeight = scroller.clientHeight || DEFAULT_VIEWPORT_HEIGHT;
      const maxScrollTop = Math.max(0, rowCount * estimatedRowHeight - viewportHeight);
      if (scroller.scrollTop > maxScrollTop) {
        scroller.scrollTop = maxScrollTop;
      }
      const next = computeVirtualWindow(
        scroller.scrollTop,
        viewportHeight,
        rowCount,
        estimatedRowHeight,
      );
      const prev = lastWindowRef.current;
      if (next.startIndex !== prev.startIndex || next.endIndex !== prev.endIndex) {
        lastWindowRef.current = { startIndex: next.startIndex, endIndex: next.endIndex };
        setScrollMetrics({ scrollTop: scroller.scrollTop, viewportHeight });
      }
    };
    const updateOverflow = (scrollLeft?: number) => {
      const nextScrollLeft = scrollLeft ?? scroller.scrollLeft;
      lastScrollLeft = nextScrollLeft;
      const next = scroller.scrollWidth - scroller.clientWidth - nextScrollLeft > 1;
      if (next !== lastOverflow) {
        lastOverflow = next;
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
    const onScroll = () => {
      needsVirtualSync = true;
      scheduleFlush();
    };
    scheduleOverflowCheckRef.current = () => {
      needsOverflowCheck = true;
      scheduleFlush();
    };
    lastWindowRef.current = { startIndex: -1, endIndex: -1 };
    scroller.addEventListener("scroll", onScroll, { passive: true });
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(updateAll) : null;
    observer?.observe(scroller);
    const tableEl = scroller.querySelector("table");
    if (tableEl) observer?.observe(tableEl);
    needsOverflowCheck = true;
    needsVirtualSync = true;
    scheduleFlush();
    return () => {
      scheduleOverflowCheckRef.current = null;
      cancelScheduledFrame();
      scroller.removeEventListener("scroll", onScroll);
      observer?.disconnect();
    };
  }, [showTable, error, rowCount, visibility, isVirtualized, estimatedRowHeight]);

  useEffect(() => {
    if (!showTable) return;
    scheduleOverflowCheckRef.current?.();
  }, [showTable, data, columns, visibility]);

  let body: ReactNode;
  if ((isPending && !hasRows) || (hideStaleRows && !error && (isPending || isRefreshing))) {
    const colCount = Math.max(visibleLeafCols.length, 3);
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
    const virtualWindow = isVirtualized
      ? computeVirtualWindow(
          scrollMetrics.scrollTop,
          scrollMetrics.viewportHeight,
          rowCount,
          estimatedRowHeight,
        )
      : null;
    const renderedRows = virtualWindow
      ? allRows.slice(virtualWindow.startIndex, virtualWindow.endIndex)
      : allRows;
    const colSpan = Math.max(visibleLeafCols.length + (onRowClick ? 1 : 0), 1);

    body = (
      <>
        {error ? (
          <div className="border-b p-3">
            <ErrorAlert error={error} title={t("table.loadFailed")} onRetry={onRetry} />
          </div>
        ) : null}
        <Table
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
                    {h.isPlaceholder
                      ? null
                      : renderTemplate(h.column.columnDef.header, h.getContext())}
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
                  aria-rowindex={isVirtualized ? row.index + 2 : undefined}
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
                    const checked = c.getIsVisible();
                    return (
                      <DropdownMenuCheckboxItem
                        key={c.id}
                        checked={checked}
                        closeOnClick={false}
                        disabled={checked && visibleHideableCount <= 1}
                        onCheckedChange={(v) => c.toggleVisibility(Boolean(v))}
                      >
                        {c.columnDef.meta?.label}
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
        ref={frameRef}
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
