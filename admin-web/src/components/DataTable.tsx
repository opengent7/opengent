import {
  type ColumnDef,
  type ColumnDefTemplate,
  getCoreRowModel,
  type RowData,
  useReactTable,
  type VisibilityState,
} from "@tanstack/react-table";
import { ChevronLeftIcon, ChevronRightIcon, Columns3Icon, type LucideIcon } from "lucide-react";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuLabel,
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

declare module "@tanstack/react-table" {
  // oxlint-disable-next-line no-unused-vars -- TanStack Table 的模块扩展要求保留泛型参数。
  interface ColumnMeta<TData extends RowData, TValue> {
    label?: string;
    className?: string;
  }
}

const NONE: string[] = [];

// Invoke column header/cell render functions directly instead of flexRender's createElement so inline
// ColumnDef arrows never unmount/remount cell DOM when columns is recreated on parent renders.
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
  /** 列定义：用 id + cell（从 row.original 取值）的显示列，避免访问器列的泛型变型问题。 */
  columns: ColumnDef<T>[];
  data: T[] | undefined;
  isPending: boolean;
  isRefreshing?: boolean;
  error: unknown;
  onRetry?: () => void;
  getRowId?: (row: T) => string;
  empty: { icon: LucideIcon; title: string; description?: string; action?: ReactNode };
  toolbar?: ReactNode;
  pagination?: CursorPagination;
  defaultHidden?: string[];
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
  toolbar,
  pagination,
  defaultHidden = NONE,
}: DataTableProps<T>) {
  const { t } = useTranslation();
  const [visibility, setVisibility] = useState<VisibilityState>(() =>
    Object.fromEntries(defaultHidden.map((id) => [id, false])),
  );
  const frameRef = useRef<HTMLDivElement>(null);
  const [hasRightOverflow, setHasRightOverflow] = useState(false);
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
  const rowCount = table.getRowModel().rows.length;
  useEffect(() => {
    const scroller = frameRef.current?.querySelector<HTMLElement>('[data-slot="table-container"]');
    if (!scroller) {
      setHasRightOverflow(false);
      return;
    }
    const update = () => {
      setHasRightOverflow(scroller.scrollWidth - scroller.clientWidth - scroller.scrollLeft > 1);
    };
    update();
    scroller.addEventListener("scroll", update, { passive: true });
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(update) : null;
    observer?.observe(scroller);
    const tableEl = scroller.querySelector("table");
    if (tableEl) observer?.observe(tableEl);
    return () => {
      scroller.removeEventListener("scroll", update);
      observer?.disconnect();
    };
  }, [isPending, error, rowCount, visibility]);
  const hideable = table.getAllLeafColumns().filter((c) => c.columnDef.meta?.label);
  const showColumnsMenu = hideable.length > 0 && (isPending || rowCount > 0);

  let body: ReactNode;
  if (isPending) {
    body = (
      <div className="flex flex-col gap-2 p-3" aria-busy="true">
        {Array.from({ length: 5 }, (_, i) => (
          <Skeleton key={i} className="h-9" />
        ))}
      </div>
    );
  } else if (error) {
    body = (
      <div className="flex flex-col items-start gap-3 p-4">
        <ErrorAlert error={error} title={t("table.loadFailed")} />
        {onRetry ? (
          <Button variant="outline" onClick={onRetry}>
            {t("actions.retry")}
          </Button>
        ) : null}
      </div>
    );
  } else if (table.getRowModel().rows.length === 0) {
    body = (
      <Empty>
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <empty.icon />
          </EmptyMedia>
          <EmptyTitle>{empty.title}</EmptyTitle>
          {empty.description ? <EmptyDescription>{empty.description}</EmptyDescription> : null}
        </EmptyHeader>
        {empty.action ? <EmptyContent>{empty.action}</EmptyContent> : null}
      </Empty>
    );
  } else {
    body = (
      <Table>
        <TableHeader>
          {table.getHeaderGroups().map((hg) => (
            <TableRow key={hg.id}>
              {hg.headers.map((h) => (
                <TableHead
                  key={h.id}
                  className={cn(
                    h.column.columnDef.meta?.className,
                    h.column.id === "actions" &&
                      hasRightOverflow &&
                      "sticky right-0 z-10 bg-muted shadow-[-1px_0_0_var(--border)] in-surface:bg-card",
                  )}
                >
                  {h.isPlaceholder
                    ? null
                    : renderTemplate(h.column.columnDef.header, h.getContext())}
                </TableHead>
              ))}
            </TableRow>
          ))}
        </TableHeader>
        <TableBody>
          {table.getRowModel().rows.map((row) => (
            <TableRow key={row.id}>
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
            </TableRow>
          ))}
        </TableBody>
      </Table>
    );
  }

  return (
    <div className="flex flex-col gap-3">
      {toolbar || showColumnsMenu ? (
        <div className="flex flex-wrap items-start gap-2">
          <div className="flex flex-1 flex-wrap items-center gap-2">{toolbar}</div>
          {showColumnsMenu ? (
            <DropdownMenu>
              <DropdownMenuTrigger render={<Button variant="outline" size="sm" />}>
                <Columns3Icon data-icon="inline-start" />
                {t("table.columns")}
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuGroup>
                  <DropdownMenuLabel>{t("table.showColumns")}</DropdownMenuLabel>
                  {hideable.map((c) => (
                    <DropdownMenuCheckboxItem
                      key={c.id}
                      checked={c.getIsVisible()}
                      onCheckedChange={(v) => c.toggleVisibility(Boolean(v))}
                    >
                      {c.columnDef.meta?.label}
                    </DropdownMenuCheckboxItem>
                  ))}
                </DropdownMenuGroup>
              </DropdownMenuContent>
            </DropdownMenu>
          ) : null}
        </div>
      ) : null}
      <div
        ref={frameRef}
        aria-busy={isRefreshing && !isPending ? true : undefined}
        className={cn(
          "overflow-hidden rounded-xl border bg-card transition-opacity in-surface:rounded-none in-surface:border-0 in-surface:bg-transparent",
          isRefreshing && !isPending && "opacity-60",
        )}
      >
        {body}
      </div>
      {pagination && (pagination.hasPrev || pagination.hasNext) ? (
        <div className="flex items-center justify-end gap-2">
          <Button
            variant="outline"
            size="sm"
            disabled={!pagination.hasPrev}
            onClick={pagination.onPrev}
          >
            <ChevronLeftIcon data-icon="inline-start" />
            {t("table.prev")}
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={!pagination.hasNext}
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
