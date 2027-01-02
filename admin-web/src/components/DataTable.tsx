import type { ColumnMeta, RowData, VisibilityState } from "@tanstack/react-table";
import {
  ChevronLeftIcon,
  ChevronRightIcon,
  Columns3Icon,
  SearchIcon,
  type AppIcon,
} from "~/components/icons";
import {
  type Dispatch,
  memo,
  type ReactNode,
  type SetStateAction,
  useEffect,
  useRef,
  useState,
} from "react";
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

type BivariantRender<TContext> = {
  render(context: TContext): ReactNode;
}["render"];

export type DataTableTemplate<TContext> = string | BivariantRender<TContext>;

export type DataTableColumn<T> = {
  id: string;
  columnDef: DataTableColumnDef<T>;
  getIsVisible: () => boolean;
  getCanHide: () => boolean;
  toggleVisibility: (value?: boolean) => void;
  getLeafColumns: () => DataTableColumn<T>[];
};

export type DataTableHeader<T> = {
  id: string;
  index: number;
  depth: number;
  colSpan: number;
  rowSpan: number;
  isPlaceholder: boolean;
  column: DataTableColumn<T>;
  getContext: () => DataTableHeaderContext<T>;
};

export type DataTableHeaderGroup<T> = {
  id: string;
  depth: number;
  headers: DataTableHeader<T>[];
};

export type DataTableCell<T, TValue = unknown> = {
  id: string;
  row: DataTableRowModel<T>;
  column: DataTableColumn<T>;
  getValue: () => TValue;
  renderValue: () => TValue | null;
  getContext: () => DataTableCellContext<T, TValue>;
};

export type DataTableRowModel<T> = {
  id: string;
  index: number;
  original: T;
  getValue: <TValue = unknown>(columnId: string) => TValue;
  renderValue: <TValue = unknown>(columnId: string) => TValue | null;
  getVisibleCells: () => DataTableCell<T>[];
  getAllCells: () => DataTableCell<T>[];
};

export type DataTableInstance<T> = {
  getState: () => { columnVisibility: VisibilityState };
  getAllColumns: () => DataTableColumn<T>[];
  getAllLeafColumns: () => DataTableColumn<T>[];
  getVisibleLeafColumns: () => DataTableColumn<T>[];
  getHeaderGroups: () => DataTableHeaderGroup<T>[];
  getColumn: (columnId: string) => DataTableColumn<T> | undefined;
};

export type DataTableHeaderContext<T> = {
  column: DataTableColumn<T>;
  header: DataTableHeader<T>;
  table: DataTableInstance<T>;
};

export type DataTableCellContext<T, TValue = unknown> = {
  row: DataTableRowModel<T>;
  column: DataTableColumn<T>;
  cell: DataTableCell<T, TValue>;
  getValue: () => TValue;
  renderValue: () => TValue | null;
  table: DataTableInstance<T>;
};

export type DataTableColumnDef<T, TValue = unknown> = {
  id?: string;
  accessorKey?: string;
  accessorFn?: (originalRow: T, index: number) => TValue;
  header?: DataTableTemplate<DataTableHeaderContext<T>>;
  cell?: DataTableTemplate<DataTableCellContext<T, TValue>>;
  columns?: DataTableColumnDef<T, unknown>[];
  enableHiding?: boolean;
  meta?: ColumnMeta<T, unknown>;
};

const NONE: string[] = [];
const EMPTY_DATA: never[] = [];
const MIN_MAX_VIEWPORT_HEIGHT = 2_400;

export function getMaxVirtualViewportHeight(): number {
  const winHeight =
    typeof window !== "undefined" && Number.isFinite(window.innerHeight) && window.innerHeight > 0
      ? window.innerHeight
      : DEFAULT_VIEWPORT_HEIGHT;
  return Math.max(winHeight * 2, MIN_MAX_VIEWPORT_HEIGHT);
}

export function clampVirtualViewportHeight(clientHeight: number): number {
  if (!Number.isFinite(clientHeight) || clientHeight <= 0) {
    return DEFAULT_VIEWPORT_HEIGHT;
  }
  const maxAllowed = getMaxVirtualViewportHeight();
  return clientHeight > maxAllowed ? maxAllowed : clientHeight;
}

type LeafColumnInfo = {
  id: string;
  label: string | undefined;
  canHide: boolean;
};

type ResolvedLeafColumn<T> = {
  id: string;
  columnDef: DataTableColumnDef<T>;
  accessorSegments: readonly string[] | null;
  column: DataTableColumn<T>;
  label: string | undefined;
  canHide: boolean;
  visible: boolean;
};

type ColumnTreeNode<T> =
  | {
      kind: "leaf";
      leaf: ResolvedLeafColumn<T>;
      visibleDepth: number;
    }
  | {
      kind: "group";
      id: string;
      columnDef: DataTableColumnDef<T>;
      column: DataTableColumn<T>;
      children: ColumnTreeNode<T>[];
      visibleSpan: number;
      visibleDepth: number;
    };

function getColumnId<T>(col: DataTableColumnDef<T>): string | undefined {
  if (col.id != null) {
    const id = String(col.id);
    if (id) return id;
  }
  if (typeof col.accessorKey === "string" && col.accessorKey) {
    return col.accessorKey.replaceAll(".", "_");
  }
  if (typeof col.header === "string" && col.header) {
    return col.header;
  }
  return undefined;
}

function claimUniqueColumnId(baseId: string, usedIds: Set<string>): string {
  if (!usedIds.has(baseId)) {
    usedIds.add(baseId);
    return baseId;
  }
  let suffix = 1;
  let candidate = `${baseId}_${suffix}`;
  while (usedIds.has(candidate)) {
    suffix += 1;
    candidate = `${baseId}_${suffix}`;
  }
  usedIds.add(candidate);
  return candidate;
}

function collectLeafColumns<T>(columns: readonly DataTableColumnDef<T>[]): LeafColumnInfo[] {
  const out: LeafColumnInfo[] = [];
  const usedIds = new Set<string>();
  let fallbackIndex = 0;

  const walk = (defs: readonly DataTableColumnDef<T>[]) => {
    for (const col of defs) {
      if (Array.isArray(col.columns) && col.columns.length > 0) {
        const rawGroupId = getColumnId(col) ?? `group_${fallbackIndex++}`;
        claimUniqueColumnId(rawGroupId, usedIds);
        walk(col.columns);
      } else {
        const rawId = getColumnId(col) ?? `col_${fallbackIndex++}`;
        const id = claimUniqueColumnId(rawId, usedIds);
        out.push({
          id,
          label: col.meta?.label,
          canHide: col.enableHiding ?? true,
        });
      }
    }
  };
  walk(columns);
  return out;
}

function resolveColumns<T>(
  columns: readonly DataTableColumnDef<T>[],
  visibility: VisibilityState,
  onToggleVisibility: (columnId: string, value?: boolean) => void,
): {
  headerGroups: DataTableHeaderGroup<T>[];
  allLeafColumns: ResolvedLeafColumn<T>[];
  visibleColumns: ResolvedLeafColumn<T>[];
  allLeafColumnsById: Map<string, ResolvedLeafColumn<T>>;
  table: DataTableInstance<T>;
} {
  const allLeafColumns: ResolvedLeafColumn<T>[] = [];
  const visibleColumns: ResolvedLeafColumn<T>[] = [];
  const allLeafColumnsById = new Map<string, ResolvedLeafColumn<T>>();
  const allColumnsById = new Map<string, DataTableColumn<T>>();
  const topLevelColumns: DataTableColumn<T>[] = [];
  const usedIds = new Set<string>();
  let fallbackIndex = 0;

  const collectNodeLeaves = (node: ColumnTreeNode<T>): DataTableColumn<T>[] => {
    if (node.kind === "leaf") return [node.leaf.column];
    const leaves: DataTableColumn<T>[] = [];
    for (const child of node.children) {
      leaves.push(...collectNodeLeaves(child));
    }
    return leaves;
  };

  const buildTree = (defs: readonly DataTableColumnDef<T>[]): ColumnTreeNode<T>[] => {
    const nodes: ColumnTreeNode<T>[] = [];
    for (const col of defs) {
      if (Array.isArray(col.columns) && col.columns.length > 0) {
        const rawId = getColumnId(col) ?? `group_${fallbackIndex++}`;
        const id = claimUniqueColumnId(rawId, usedIds);
        const children = buildTree(col.columns);
        const visibleSpan = children.reduce(
          (sum, child) =>
            sum + (child.kind === "leaf" ? (child.leaf.visible ? 1 : 0) : child.visibleSpan),
          0,
        );
        const childVisibleDepth = children.reduce(
          (max, child) => Math.max(max, child.visibleDepth),
          0,
        );
        const canHide = col.enableHiding ?? true;
        const leafList: DataTableColumn<T>[] = [];
        for (const child of children) {
          leafList.push(...collectNodeLeaves(child));
        }
        const groupColumn: DataTableColumn<T> = {
          id,
          columnDef: col,
          getIsVisible: () => visibleSpan > 0,
          getCanHide: () => canHide,
          toggleVisibility: (value) => {
            if (!canHide) return;
            for (const leaf of leafList) {
              if (leaf.getCanHide()) {
                onToggleVisibility(leaf.id, value);
              }
            }
          },
          getLeafColumns: () => leafList,
        };
        allColumnsById.set(id, groupColumn);
        nodes.push({
          kind: "group",
          id,
          columnDef: col,
          column: groupColumn,
          children,
          visibleSpan,
          visibleDepth: visibleSpan > 0 ? childVisibleDepth + 1 : 0,
        });
      } else {
        const rawId = getColumnId(col) ?? `col_${fallbackIndex++}`;
        const id = claimUniqueColumnId(rawId, usedIds);
        const visible = visibility[id] !== false;
        const canHide = col.enableHiding ?? true;
        const accessorSegments =
          typeof col.accessorFn !== "function" &&
          typeof col.accessorKey === "string" &&
          col.accessorKey.includes(".")
            ? col.accessorKey.split(".")
            : null;
        const leafColumn: DataTableColumn<T> = {
          id,
          columnDef: col,
          getIsVisible: () => visible,
          getCanHide: () => canHide,
          toggleVisibility: (value) => {
            if (!canHide) return;
            onToggleVisibility(id, value);
          },
          getLeafColumns: () => [leafColumn],
        };
        const leaf: ResolvedLeafColumn<T> = {
          id,
          columnDef: col,
          accessorSegments,
          column: leafColumn,
          label: col.meta?.label,
          canHide,
          visible,
        };
        allLeafColumns.push(leaf);
        allLeafColumnsById.set(id, leaf);
        allColumnsById.set(id, leafColumn);
        if (visible) {
          visibleColumns.push(leaf);
        }
        nodes.push({
          kind: "leaf",
          leaf,
          visibleDepth: visible ? 1 : 0,
        });
      }
    }
    return nodes;
  };

  const roots = buildTree(columns);
  for (const root of roots) {
    topLevelColumns.push(root.kind === "leaf" ? root.leaf.column : root.column);
  }
  const maxDepth = Math.max(
    1,
    roots.reduce((max, node) => Math.max(max, node.visibleDepth), 0),
  );

  const headerGroups: DataTableHeaderGroup<T>[] = [];
  const table: DataTableInstance<T> = {
    getState: () => ({ columnVisibility: visibility }),
    getAllColumns: () => topLevelColumns,
    getAllLeafColumns: () => allLeafColumns.map((l) => l.column),
    getVisibleLeafColumns: () => visibleColumns.map((l) => l.column),
    getHeaderGroups: () => headerGroups,
    getColumn: (columnId) => allColumnsById.get(columnId),
  };

  const makeHeader = (
    id: string,
    index: number,
    depth: number,
    colSpan: number,
    rowSpan: number,
    isPlaceholder: boolean,
    column: DataTableColumn<T>,
  ): DataTableHeader<T> => {
    const header: DataTableHeader<T> = {
      id,
      index,
      depth,
      colSpan,
      rowSpan,
      isPlaceholder,
      column,
      getContext: () => ({ column, header, table }),
    };
    return header;
  };

  if (maxDepth === 1) {
    headerGroups.push({
      id: "0",
      depth: 0,
      headers: visibleColumns.map((leaf, index) =>
        makeHeader(leaf.id, index, 0, 1, 1, false, leaf.column),
      ),
    });
  } else {
    const levels: DataTableHeader<T>[][] = Array.from({ length: maxDepth }, () => []);
    const collectLevelHeaders = (nodes: readonly ColumnTreeNode<T>[], depth: number) => {
      for (const node of nodes) {
        if (node.kind === "leaf") {
          if (!node.leaf.visible) continue;
          const level = levels[depth]!;
          level.push(
            makeHeader(
              `${depth}_${node.leaf.id}`,
              level.length,
              depth,
              1,
              maxDepth - depth,
              false,
              node.leaf.column,
            ),
          );
        } else {
          if (node.visibleSpan === 0) continue;
          const level = levels[depth]!;
          level.push(
            makeHeader(
              `${depth}_${node.id}`,
              level.length,
              depth,
              node.visibleSpan,
              1,
              false,
              node.column,
            ),
          );
          collectLevelHeaders(node.children, depth + 1);
        }
      }
    };
    collectLevelHeaders(roots, 0);
    for (let depth = 0; depth < levels.length; depth++) {
      headerGroups.push({ id: String(depth), depth, headers: levels[depth]! });
    }
  }

  return {
    headerGroups,
    allLeafColumns,
    visibleColumns,
    allLeafColumnsById,
    table,
  };
}

function getAccessorValue<T>(
  col: DataTableColumnDef<T>,
  accessorSegments: readonly string[] | null,
  original: T,
  rowIndex: number,
): unknown {
  if (typeof col.accessorFn === "function") {
    return col.accessorFn(original, rowIndex);
  }
  if (typeof col.accessorKey === "string" && col.accessorKey) {
    const key = col.accessorKey;
    if (!accessorSegments) {
      if (original === null || original === undefined || typeof original !== "object") {
        return undefined;
      }
      return (original as Record<string, unknown>)[key];
    }
    let cur: unknown = original;
    for (let i = 0; i < accessorSegments.length; i++) {
      if (cur === null || cur === undefined || typeof cur !== "object") {
        cur = undefined;
        break;
      }
      cur = (cur as Record<string, unknown>)[accessorSegments[i]!];
    }
    if (cur !== undefined) return cur;
    if (
      original !== null &&
      original !== undefined &&
      typeof original === "object" &&
      Object.prototype.hasOwnProperty.call(original, key)
    ) {
      return (original as Record<string, unknown>)[key];
    }
    return undefined;
  }
  return undefined;
}

function formatDefaultCellValue(value: unknown): ReactNode {
  if (value === null || value === undefined) return null;
  if (typeof value === "string") return value;
  if (typeof value === "number" || typeof value === "boolean" || typeof value === "bigint") {
    return String(value);
  }
  if (typeof value === "symbol") {
    return value.toString();
  }
  if (typeof value === "object") {
    const maybeStringable = value as { toString?: unknown };
    if (typeof maybeStringable.toString === "function") {
      return maybeStringable.toString();
    }
  }
  return null;
}

function renderDefaultHeader<T>(col: DataTableColumn<T>): ReactNode {
  if (typeof col.columnDef.accessorKey === "string" && col.columnDef.accessorKey) {
    return col.columnDef.accessorKey;
  }
  if (typeof col.columnDef.accessorFn === "function") {
    return col.id;
  }
  return null;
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

// external: Invoking template functions directly avoids React unmount/remount churn when callers pass inline ColumnDef render arrows.
function renderTemplate<TContext>(
  template: DataTableTemplate<TContext> | undefined,
  context: TContext,
): ReactNode {
  if (template === undefined) return null;
  return typeof template === "function" ? template(context) : template;
}

export type CursorPagination = {
  hasPrev: boolean;
  hasNext: boolean;
  onPrev: () => void;
  onNext: () => void;
};

type DataTableProps<T> = {
  columns: readonly DataTableColumnDef<T>[];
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

type DataTableHeaderProps<T> = {
  headerGroups: readonly DataTableHeaderGroup<T>[];
  stickyActions: boolean;
  isVirtualized: boolean;
  hasRowClick: boolean;
};

function DataTableHeaderImpl<T>({
  headerGroups,
  stickyActions,
  isVirtualized,
  hasRowClick,
}: DataTableHeaderProps<T>) {
  return (
    <TableHeader
      className={isVirtualized ? "sticky top-0 z-10 bg-muted in-surface:bg-card" : undefined}
    >
      {headerGroups.map((hg) => (
        <TableRow key={hg.id} aria-rowindex={isVirtualized ? hg.depth + 1 : undefined}>
          {hg.headers.map((h) => (
            <TableHead
              key={h.id}
              colSpan={h.colSpan > 1 ? h.colSpan : undefined}
              rowSpan={h.rowSpan > 1 ? h.rowSpan : undefined}
              className={cn(
                h.column.columnDef.meta?.className,
                h.column.id === "actions" &&
                  stickyActions &&
                  cn(
                    "sticky right-0 bg-muted shadow-[-1px_0_0_var(--border)] in-surface:bg-card",
                    isVirtualized ? "z-20" : "z-10",
                  ),
              )}
            >
              {h.isPlaceholder
                ? null
                : h.column.columnDef.header !== undefined
                  ? renderTemplate(h.column.columnDef.header, h.getContext())
                  : renderDefaultHeader(h.column)}
            </TableHead>
          ))}
          {hasRowClick && hg.depth === 0 ? (
            <TableHead
              aria-hidden="true"
              rowSpan={headerGroups.length > 1 ? headerGroups.length : undefined}
              className="w-8 px-2"
            />
          ) : null}
        </TableRow>
      ))}
    </TableHeader>
  );
}

const DataTableHeader = memo(DataTableHeaderImpl) as typeof DataTableHeaderImpl;

type DataTableRowProps<T> = {
  rowId: string;
  rowData: T;
  rowIndex: number;
  ariaRowIndex: number | undefined;
  allLeafColumns: readonly ResolvedLeafColumn<T>[];
  visibleColumns: readonly ResolvedLeafColumn<T>[];
  allLeafColumnsById: ReadonlyMap<string, ResolvedLeafColumn<T>>;
  table: DataTableInstance<T>;
  stickyActions: boolean;
  onRowClick: ((row: T) => void) | undefined;
  isRowClickable: ((row: T) => boolean) | undefined;
};

function createRowModel<T>(
  rowId: string,
  rowData: T,
  rowIndex: number,
  allLeafColumns: readonly ResolvedLeafColumn<T>[],
  visibleColumns: readonly ResolvedLeafColumn<T>[],
  allLeafColumnsById: ReadonlyMap<string, ResolvedLeafColumn<T>>,
  table: DataTableInstance<T>,
): { row: DataTableRowModel<T>; createCell: (col: ResolvedLeafColumn<T>) => DataTableCell<T> } {
  const getRowValue = <TValue = unknown,>(columnId: string): TValue => {
    const target = allLeafColumnsById.get(columnId);
    return (
      target
        ? getAccessorValue(target.columnDef, target.accessorSegments, rowData, rowIndex)
        : undefined
    ) as TValue;
  };

  const renderRowValue = <TValue = unknown,>(columnId: string): TValue | null => {
    const value = getRowValue<TValue | undefined>(columnId);
    return value === undefined ? null : value;
  };

  let rowRef!: DataTableRowModel<T>;

  const createCell = (col: ResolvedLeafColumn<T>): DataTableCell<T> => {
    const getValue = () => getAccessorValue(col.columnDef, col.accessorSegments, rowData, rowIndex);
    const renderValue = () => {
      const val = getValue();
      return val === undefined ? null : val;
    };
    const cell: DataTableCell<T> = {
      id: `${rowId}_${col.id}`,
      row: rowRef,
      column: col.column,
      getValue,
      renderValue,
      getContext: () => ({
        row: rowRef,
        column: col.column,
        cell,
        getValue,
        renderValue,
        table,
      }),
    };
    return cell;
  };

  rowRef = {
    id: rowId,
    index: rowIndex,
    original: rowData,
    getValue: getRowValue,
    renderValue: renderRowValue,
    getVisibleCells: () => visibleColumns.map(createCell),
    getAllCells: () => allLeafColumns.map(createCell),
  };

  return { row: rowRef, createCell };
}

function DataTableRowImpl<T>({
  rowId,
  rowData,
  rowIndex,
  ariaRowIndex,
  allLeafColumns,
  visibleColumns,
  allLeafColumnsById,
  table,
  stickyActions,
  onRowClick,
  isRowClickable,
}: DataTableRowProps<T>) {
  const rowClickable = Boolean(onRowClick) && (isRowClickable ? isRowClickable(rowData) : true);
  const { createCell } = createRowModel(
    rowId,
    rowData,
    rowIndex,
    allLeafColumns,
    visibleColumns,
    allLeafColumnsById,
    table,
  );

  return (
    <TableRow
      aria-rowindex={ariaRowIndex}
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
              onRowClick(rowData);
            }
          : undefined
      }
    >
      {visibleColumns.map((col) => {
        const cellTemplate = col.columnDef.cell;
        let content: ReactNode;
        if (cellTemplate !== undefined) {
          content = renderTemplate(cellTemplate, createCell(col).getContext());
        } else {
          content = formatDefaultCellValue(
            getAccessorValue(col.columnDef, col.accessorSegments, rowData, rowIndex),
          );
        }
        return (
          <TableCell
            key={`${rowId}_${col.id}`}
            className={cn(
              col.columnDef.meta?.className,
              col.id === "actions" &&
                stickyActions &&
                "sticky right-0 z-10 bg-card shadow-[-1px_0_0_var(--border)]",
            )}
          >
            {content}
          </TableCell>
        );
      })}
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
}

const DataTableRow = memo(DataTableRowImpl) as typeof DataTableRowImpl;

type DataTableViewportProps<T> = {
  headerGroups: readonly DataTableHeaderGroup<T>[];
  allLeafColumns: readonly ResolvedLeafColumn<T>[];
  visibleColumns: readonly ResolvedLeafColumn<T>[];
  allLeafColumnsById: ReadonlyMap<string, ResolvedLeafColumn<T>>;
  table: DataTableInstance<T>;
  rows: T[];
  getRowId?: (row: T) => string;
  onRowClick?: (row: T) => void;
  isRowClickable?: (row: T) => boolean;
  virtualizeThreshold: number;
  estimatedRowHeight: number;
};

function DataTableViewport<T>({
  headerGroups,
  allLeafColumns,
  visibleColumns,
  allLeafColumnsById,
  table,
  rows,
  getRowId,
  onRowClick,
  isRowClickable,
  virtualizeThreshold,
  estimatedRowHeight,
}: DataTableViewportProps<T>) {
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
  const prevVirtualizedRef = useRef(false);
  const virtualParamsRef = useRef({ rowCount: 0, isVirtualized: false, estimatedRowHeight });
  const syncVirtualParamsRef = useRef<((shrunk: boolean, virtualChanged: boolean) => void) | null>(
    null,
  );
  const hasResizeObserverRef = useRef(false);
  const scheduleOverflowCheckRef = useRef<(() => void) | null>(null);
  const lastOverflowLayoutRef = useRef<{
    rows: T[];
    cols: readonly ResolvedLeafColumn<T>[];
  } | null>(null);
  const lastOverflowWindowRef = useRef({ start: -1, end: -1 });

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
  const hasActionsColumn = visibleColumns.some((col) => col.id === "actions");
  const stickyActions = hasRightOverflow && hasActionsColumn;
  const colSpan = Math.max(visibleColumns.length + (onRowClick ? 1 : 0), 1);

  useEffect(() => {
    virtualParamsRef.current = { rowCount, isVirtualized, estimatedRowHeight };
    const shrunk = rowCount < prevRowCountRef.current;
    prevRowCountRef.current = rowCount;
    const virtualChanged = isVirtualized !== prevVirtualizedRef.current;
    prevVirtualizedRef.current = isVirtualized;
    syncVirtualParamsRef.current?.(shrunk, virtualChanged);
  }, [rowCount, isVirtualized, estimatedRowHeight]);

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
    let pendingShrinkClamp = false;
    let fallbackConstrained = false;
    const clearFallbackHeightConstraint = () => {
      if (!fallbackConstrained) return;
      scroller.style.maxHeight = "";
      scroller.style.overflowY = "";
      fallbackConstrained = false;
    };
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
      const {
        rowCount: curRowCount,
        isVirtualized: curIsVirtualized,
        estimatedRowHeight: curEstimatedRowHeight,
      } = virtualParamsRef.current;
      if (!curIsVirtualized) {
        clearFallbackHeightConstraint();
        pendingShrinkClamp = false;
        if (lastMetricsRef.current.scrollTop !== 0) {
          const updated = { ...lastMetricsRef.current, scrollTop: 0 };
          lastMetricsRef.current = updated;
          setScrollMetrics(updated);
        }
        return;
      }
      const rawClientHeight = scroller.clientHeight;
      const maxAllowed = getMaxVirtualViewportHeight();
      if (rawClientHeight > maxAllowed) {
        scroller.style.maxHeight = `${maxAllowed}px`;
        scroller.style.overflowY = "auto";
        fallbackConstrained = true;
      }
      const viewportHeight = clampVirtualViewportHeight(rawClientHeight);
      if (scroller.scrollHeight > 0) {
        const domMaxScrollTop = Math.max(0, scroller.scrollHeight - viewportHeight);
        if (scroller.scrollTop > domMaxScrollTop) {
          scroller.scrollTop = domMaxScrollTop;
        }
      } else if (pendingShrinkClamp) {
        const estimatedMaxScrollTop = Math.max(
          0,
          curRowCount * curEstimatedRowHeight - viewportHeight,
        );
        if (scroller.scrollTop > estimatedMaxScrollTop) {
          scroller.scrollTop = estimatedMaxScrollTop;
        }
      }
      pendingShrinkClamp = false;
      const nextScrollTop = scroller.scrollTop;
      const next = computeVirtualWindow(
        nextScrollTop,
        viewportHeight,
        curRowCount,
        curEstimatedRowHeight,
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
    syncVirtualParamsRef.current = (shrunk, virtualChanged) => {
      if (shrunk) pendingShrinkClamp = true;
      lastWindowRef.current = { startIndex: -1, endIndex: -1 };
      if (!virtualParamsRef.current.isVirtualized && scroller.scrollTop !== 0) {
        scroller.scrollTop = 0;
      }
      needsVirtualSync = true;
      if (virtualChanged) needsOverflowCheck = true;
      scheduleFlush();
    };
    lastWindowRef.current = { startIndex: -1, endIndex: -1 };
    if (!virtualParamsRef.current.isVirtualized && scroller.scrollTop !== 0) {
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
      clearFallbackHeightConstraint();
      hasResizeObserverRef.current = false;
      scheduleOverflowCheckRef.current = null;
      syncVirtualParamsRef.current = null;
      cancelScheduledFrame();
      scroller.removeEventListener("scroll", onScroll);
      observer?.disconnect();
    };
  }, []);

  useEffect(() => {
    const prev = lastOverflowLayoutRef.current;
    if (prev && prev.rows === rows && prev.cols === visibleColumns) return;
    lastOverflowLayoutRef.current = { rows, cols: visibleColumns };
    scheduleOverflowCheckRef.current?.();
  }, [rows, visibleColumns]);

  useEffect(() => {
    const prev = lastOverflowWindowRef.current;
    if (prev.start === virtualStart && prev.end === virtualEnd) return;
    lastOverflowWindowRef.current = { start: virtualStart, end: virtualEnd };
    if (!hasResizeObserverRef.current && virtualStart >= 0) {
      scheduleOverflowCheckRef.current?.();
    }
  }, [virtualStart, virtualEnd]);

  return (
    <Table
      containerRef={scrollerRef}
      containerClassName={isVirtualized ? "max-h-[70vh] overflow-y-auto" : undefined}
      aria-rowcount={isVirtualized ? rowCount + headerGroups.length : undefined}
    >
      <DataTableHeader
        headerGroups={headerGroups}
        stickyActions={stickyActions}
        isVirtualized={isVirtualized}
        hasRowClick={Boolean(onRowClick)}
      />
      <TableBody>
        {virtualWindow && virtualWindow.topSpacer > 0 ? (
          <tr aria-hidden="true" data-slot="table-spacer">
            <td
              colSpan={colSpan}
              style={{ height: virtualWindow.topSpacer, padding: 0, border: 0 }}
            />
          </tr>
        ) : null}
        {visibleData.map((rowData, i) => {
          const absIndex = startOffset + i;
          const rowId = getRowId ? getRowId(rowData) : String(absIndex);
          return (
            <DataTableRow
              key={rowId}
              rowId={rowId}
              rowData={rowData}
              rowIndex={absIndex}
              ariaRowIndex={isVirtualized ? headerGroups.length + absIndex + 1 : undefined}
              allLeafColumns={allLeafColumns}
              visibleColumns={visibleColumns}
              allLeafColumnsById={allLeafColumnsById}
              table={table}
              stickyActions={stickyActions}
              onRowClick={onRowClick}
              isRowClickable={isRowClickable}
            />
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

type DataTableSurfaceProps<T> = {
  columns: readonly DataTableColumnDef<T>[];
  rows: T[];
  hiddenKey: string;
  userVisibility: VisibilityState;
  setUserVisibility: Dispatch<SetStateAction<VisibilityState>>;
  getRowId?: (row: T) => string;
  onRowClick?: (row: T) => void;
  isRowClickable?: (row: T) => boolean;
  virtualizeThreshold: number;
  estimatedRowHeight: number;
};

function applyToggleVisibility(
  setUserVisibility: Dispatch<SetStateAction<VisibilityState>>,
  hiddenKey: string,
  columnId: string,
  value?: boolean,
): void {
  setUserVisibility((prev) => {
    const hiddenIds = parseDefaultHiddenIds(hiddenKey);
    const currentlyVisible = Object.prototype.hasOwnProperty.call(prev, columnId)
      ? prev[columnId] !== false
      : !hiddenIds.includes(columnId);
    const next = value ?? !currentlyVisible;
    if (currentlyVisible === next) return prev;
    return { ...prev, [columnId]: next };
  });
}

function DataTableSurfaceImpl<T>({
  columns,
  rows,
  hiddenKey,
  userVisibility,
  setUserVisibility,
  getRowId,
  onRowClick,
  isRowClickable,
  virtualizeThreshold,
  estimatedRowHeight,
}: DataTableSurfaceProps<T>) {
  const visibility = buildEffectiveVisibility(hiddenKey, userVisibility);
  const handleToggleVisibility = (columnId: string, value?: boolean) => {
    applyToggleVisibility(setUserVisibility, hiddenKey, columnId, value);
  };
  const { headerGroups, allLeafColumns, visibleColumns, allLeafColumnsById, table } =
    resolveColumns(columns, visibility, handleToggleVisibility);
  return (
    <DataTableViewport
      headerGroups={headerGroups}
      allLeafColumns={allLeafColumns}
      visibleColumns={visibleColumns}
      allLeafColumnsById={allLeafColumnsById}
      table={table}
      rows={rows}
      getRowId={getRowId}
      onRowClick={onRowClick}
      isRowClickable={isRowClickable}
      virtualizeThreshold={virtualizeThreshold}
      estimatedRowHeight={estimatedRowHeight}
    />
  );
}

const DataTableSurface = memo(DataTableSurfaceImpl) as typeof DataTableSurfaceImpl;

function serializeDefaultHidden(defaultHidden: readonly string[]): string {
  if (defaultHidden.length === 0) return "";
  if (defaultHidden.length === 1) return JSON.stringify(defaultHidden);
  return JSON.stringify([...new Set(defaultHidden)].sort());
}

function parseDefaultHiddenIds(hiddenKey: string): string[] {
  return hiddenKey ? (JSON.parse(hiddenKey) as string[]) : NONE;
}

function buildEffectiveVisibility(
  hiddenKey: string,
  userVisibility: VisibilityState,
): VisibilityState {
  if (!hiddenKey) return userVisibility;
  const next: VisibilityState = {};
  for (const id of parseDefaultHiddenIds(hiddenKey)) {
    next[id] = false;
  }
  for (const [id, visible] of Object.entries(userVisibility)) {
    next[id] = visible;
  }
  return next;
}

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
  const [userVisibility, setUserVisibility] = useState<VisibilityState>({});
  const hiddenKey = serializeDefaultHidden(defaultHidden);
  const visibility = buildEffectiveVisibility(hiddenKey, userVisibility);
  const handleToggleVisibility = (columnId: string, value?: boolean) => {
    applyToggleVisibility(setUserVisibility, hiddenKey, columnId, value);
  };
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
          hiddenKey={hiddenKey}
          userVisibility={userVisibility}
          setUserVisibility={setUserVisibility}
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
                          handleToggleVisibility(c.id, Boolean(v));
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
