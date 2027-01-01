import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { FlaskConicalIcon, PlusIcon } from "~/components/icons";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent } from "~/components/ui/card";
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
import { type EvalSuite, evalSuitesQuery } from "~/features/agent-eval/api";
import { CreateSuiteDialog } from "~/features/agent-eval/components/CreateSuiteDialog";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { formatDateTime } from "~/lib/format";
import {
  DEFAULT_OVERSCAN,
  DEFAULT_VIEWPORT_HEIGHT,
  DEFAULT_VIRTUAL_THRESHOLD,
  type VirtualWindow,
} from "~/lib/virtualWindow";

const SUITE_ROW_HEIGHT = 60;
const EMPTY_SUITES: readonly EvalSuite[] = [];
const EMPTY_HEIGHTS: ReadonlyMap<number, number> = new Map();

function computeMeasuredWindow(
  scrollTop: number,
  viewportHeight: number,
  headerHeight: number,
  totalCount: number,
  estimatedRowHeight: number,
  overscan: number,
  measuredHeights: ReadonlyMap<number, number>,
): VirtualWindow {
  if (totalCount <= 0) {
    return { startIndex: 0, endIndex: 0, topSpacer: 0, bottomSpacer: 0 };
  }
  const safeViewport = viewportHeight > 0 ? viewportHeight : DEFAULT_VIEWPORT_HEIGHT;
  const bodyViewport = Math.max(estimatedRowHeight, safeViewport - Math.max(0, headerHeight));

  if (measuredHeights.size === 0) {
    const totalHeight = totalCount * estimatedRowHeight;
    const maxScroll = Math.max(0, totalHeight - bodyViewport);
    const clampedTop = Math.max(0, Math.min(scrollTop, maxScroll));
    const rawStart = Math.floor(clampedTop / estimatedRowHeight);
    const visibleCount = Math.ceil(bodyViewport / estimatedRowHeight);
    const startIndex = Math.max(0, rawStart - overscan);
    const endIndex = Math.min(totalCount, rawStart + visibleCount + overscan);
    return {
      startIndex,
      endIndex,
      topSpacer: startIndex * estimatedRowHeight,
      bottomSpacer: Math.max(0, (totalCount - endIndex) * estimatedRowHeight),
    };
  }

  let totalHeight = totalCount * estimatedRowHeight;
  for (const [idx, h] of measuredHeights) {
    if (idx >= 0 && idx < totalCount) {
      totalHeight += h - estimatedRowHeight;
    }
  }
  const maxScroll = Math.max(0, totalHeight - bodyViewport);
  const clampedTop = Math.max(0, Math.min(scrollTop, maxScroll));
  const visibleBottom = clampedTop + bodyViewport;

  let rawStart = totalCount;
  let rawEnd = totalCount;
  let offset = 0;
  for (let i = 0; i < totalCount; i++) {
    const h = measuredHeights.get(i) ?? estimatedRowHeight;
    const nextOffset = offset + h;
    if (rawStart === totalCount && nextOffset > clampedTop) {
      rawStart = i;
    }
    if (rawStart !== totalCount && offset >= visibleBottom) {
      rawEnd = i;
      break;
    }
    offset = nextOffset;
  }
  if (rawStart === totalCount) {
    rawStart = Math.max(0, totalCount - 1);
  }
  const startIndex = Math.max(0, rawStart - overscan);
  const endIndex = Math.min(totalCount, Math.max(rawStart + 1, rawEnd) + overscan);

  let topSpacer = startIndex * estimatedRowHeight;
  let bottomSpacer = Math.max(0, (totalCount - endIndex) * estimatedRowHeight);
  for (const [idx, h] of measuredHeights) {
    if (idx < 0 || idx >= totalCount) continue;
    const delta = h - estimatedRowHeight;
    if (idx < startIndex) topSpacer += delta;
    else if (idx >= endIndex) bottomSpacer += delta;
  }
  return {
    startIndex,
    endIndex,
    topSpacer: Math.max(0, topSpacer),
    bottomSpacer: Math.max(0, bottomSpacer),
  };
}

type EvalSuitesPageProps = {
  tenant: string;
  projectId?: string;
};

export function EvalSuitesPage({ tenant, projectId }: EvalSuitesPageProps) {
  const { t } = useTranslation(["agentEval", "common", "nav"]);
  const navigate = useNavigate();
  const [creating, setCreating] = useState(false);

  const suitesQuery = useQuery(evalSuitesQuery(tenant, projectId));
  const projectsQuery = useQuery(tenantProjectsQuery(tenant));
  const projectNames = new Map((projectsQuery.data ?? []).map((p) => [p.id, p.name]));
  const items = suitesQuery.data?.items ?? EMPTY_SUITES;

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.agentEval")}
        actions={
          <Button size="sm" onClick={() => setCreating(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("agentEval:suites.create")}
          </Button>
        }
      />

      <div className="flex flex-wrap items-center gap-3">
        <FilterSelect
          label={t("agentEval:suites.columns.project")}
          allLabel={t("agentEval:allProjects")}
          value={projectId}
          options={(projectsQuery.data ?? []).map((p) => ({ value: p.id, label: p.name }))}
          onChange={(v) =>
            void navigate({
              to: "/t/$tenantSlug/eval",
              params: { tenantSlug: tenant },
              search: { project: v },
              replace: true,
            })
          }
        />
      </div>

      {suitesQuery.error ? (
        <ErrorAlert error={suitesQuery.error} onRetry={() => void suitesQuery.refetch()} />
      ) : null}

      <Card className="gap-0 py-0">
        <CardContent className="p-0">
          {suitesQuery.isPending ? (
            <div className="flex flex-col gap-3 p-6">
              <Skeleton className="h-8 w-full" />
              <Skeleton className="h-8 w-full" />
            </div>
          ) : items.length === 0 ? (
            <Empty>
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <FlaskConicalIcon />
                </EmptyMedia>
                <EmptyTitle>{t("agentEval:suites.emptyTitle")}</EmptyTitle>
                <EmptyDescription>{t("agentEval:suites.emptyDescription")}</EmptyDescription>
              </EmptyHeader>
              <EmptyContent>
                <Button size="sm" onClick={() => setCreating(true)}>
                  <PlusIcon data-icon="inline-start" />
                  {t("agentEval:suites.create")}
                </Button>
              </EmptyContent>
            </Empty>
          ) : (
            <EvalSuitesTable tenant={tenant} items={items} projectNames={projectNames} />
          )}
        </CardContent>
      </Card>

      {creating ? (
        <CreateSuiteDialog
          tenant={tenant}
          defaultProjectId={projectId}
          onClose={() => setCreating(false)}
        />
      ) : null}
    </div>
  );
}

type EvalSuitesTableProps = {
  tenant: string;
  items: readonly EvalSuite[];
  projectNames: ReadonlyMap<string, string>;
};

function EvalSuitesTable({ tenant, items, projectNames }: EvalSuitesTableProps) {
  const { t } = useTranslation(["agentEval", "common"]);
  const scrollerRef = useRef<HTMLDivElement>(null);
  const measuredHeightsRef = useRef<Map<number, number>>(new Map());
  const lastItemsRef = useRef<readonly EvalSuite[] | null>(null);
  const lastWindowRef = useRef<VirtualWindow | null>(null);
  const scheduleSyncRef = useRef<(() => void) | null>(null);
  const [windowState, setWindowState] = useState<{
    items: readonly EvalSuite[];
    window: VirtualWindow;
  } | null>(null);
  const totalCount = items.length;
  const isVirtualized = totalCount > DEFAULT_VIRTUAL_THRESHOLD;

  const virtualWindow = isVirtualized
    ? windowState?.items === items
      ? windowState.window
      : computeMeasuredWindow(
          0,
          DEFAULT_VIEWPORT_HEIGHT,
          0,
          totalCount,
          SUITE_ROW_HEIGHT,
          DEFAULT_OVERSCAN,
          EMPTY_HEIGHTS,
        )
    : null;

  useEffect(() => {
    if (!isVirtualized) {
      scheduleSyncRef.current = null;
      return;
    }
    const scroller = scrollerRef.current;
    if (!scroller) return;
    if (lastItemsRef.current !== items) {
      lastItemsRef.current = items;
      measuredHeightsRef.current.clear();
      lastWindowRef.current = null;
    }
    let rafId: number | null = null;
    const sync = () => {
      const viewportHeight = scroller.clientHeight || DEFAULT_VIEWPORT_HEIGHT;
      const thead = scroller.querySelector<HTMLElement>("thead");
      const headerHeight = thead
        ? Math.round(thead.getBoundingClientRect().height || thead.offsetHeight)
        : 0;
      const rowEls = scroller.querySelectorAll<HTMLElement>("[data-virtual-index]");
      for (const el of rowEls) {
        const idx = Number(el.dataset.virtualIndex);
        if (!Number.isInteger(idx) || idx < 0 || idx >= totalCount) continue;
        const measured = Math.round(el.getBoundingClientRect().height || el.offsetHeight);
        if (measured > 0 && measuredHeightsRef.current.get(idx) !== measured) {
          measuredHeightsRef.current.set(idx, measured);
        }
      }
      const next = computeMeasuredWindow(
        scroller.scrollTop,
        viewportHeight,
        headerHeight,
        totalCount,
        SUITE_ROW_HEIGHT,
        DEFAULT_OVERSCAN,
        measuredHeightsRef.current,
      );
      const prev = lastWindowRef.current;
      if (
        !prev ||
        next.startIndex !== prev.startIndex ||
        next.endIndex !== prev.endIndex ||
        next.topSpacer !== prev.topSpacer ||
        next.bottomSpacer !== prev.bottomSpacer
      ) {
        lastWindowRef.current = next;
        setWindowState({ items, window: next });
      }
    };
    const scheduleSync = () => {
      if (rafId !== null) return;
      rafId = requestAnimationFrame(() => {
        rafId = null;
        sync();
      });
    };
    scheduleSyncRef.current = scheduleSync;
    scheduleSync();
    scroller.addEventListener("scroll", scheduleSync, { passive: true });
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(scheduleSync) : null;
    observer?.observe(scroller);
    const thead = scroller.querySelector<HTMLElement>("thead");
    if (thead) observer?.observe(thead);
    return () => {
      scheduleSyncRef.current = null;
      if (rafId !== null) cancelAnimationFrame(rafId);
      scroller.removeEventListener("scroll", scheduleSync);
      observer?.disconnect();
    };
  }, [isVirtualized, totalCount, items]);

  const startOffset = virtualWindow?.startIndex ?? 0;
  const endOffset = virtualWindow?.endIndex ?? totalCount;

  useEffect(() => {
    if (!isVirtualized || startOffset >= endOffset) return;
    scheduleSyncRef.current?.();
  }, [isVirtualized, startOffset, endOffset]);

  const renderedItems = virtualWindow
    ? items.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : items;

  return (
    <Table
      containerRef={scrollerRef}
      containerClassName={isVirtualized ? "max-h-[70vh] overflow-y-auto" : undefined}
      aria-rowcount={isVirtualized ? totalCount + 1 : undefined}
    >
      <TableHeader
        className={isVirtualized ? "sticky top-0 z-10 bg-muted in-surface:bg-card" : undefined}
      >
        <TableRow aria-rowindex={isVirtualized ? 1 : undefined}>
          <TableHead>{t("agentEval:suites.columns.name")}</TableHead>
          <TableHead>{t("agentEval:suites.columns.project")}</TableHead>
          <TableHead>{t("agentEval:suites.columns.seed")}</TableHead>
          <TableHead>{t("agentEval:suites.columns.verify")}</TableHead>
          <TableHead>{t("agentEval:suites.columns.capture")}</TableHead>
          <TableHead>{t("agentEval:suites.columns.createdAt")}</TableHead>
          <TableHead className="text-right">{t("agentEval:suites.columns.actions")}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {virtualWindow && virtualWindow.topSpacer > 0 ? (
          <tr aria-hidden="true" data-slot="table-spacer">
            <td colSpan={7} style={{ height: virtualWindow.topSpacer, padding: 0, border: 0 }} />
          </tr>
        ) : null}
        {renderedItems.map((suite, i) => {
          const cmdText = suite.verify_recipe?.command?.join(" ");
          return (
            <TableRow
              key={suite.id}
              data-virtual-index={isVirtualized ? startOffset + i : undefined}
              aria-rowindex={isVirtualized ? startOffset + i + 2 : undefined}
            >
              <TableCell>
                <div className="flex flex-col gap-0.5">
                  <Link
                    to="/t/$tenantSlug/eval/suites/$suiteId"
                    params={{ tenantSlug: tenant, suiteId: suite.id }}
                    className="font-medium text-foreground hover:underline"
                  >
                    {suite.name}
                  </Link>
                  {suite.description ? (
                    <span className="line-clamp-1 text-xs text-muted-foreground">
                      {suite.description}
                    </span>
                  ) : null}
                </div>
              </TableCell>
              <TableCell>{projectNames.get(suite.project_id) ?? suite.project_id}</TableCell>
              <TableCell>
                <div className="flex flex-col gap-0.5">
                  <Badge variant="outline" className="w-fit">
                    {t(`agentEval:seedKinds.${suite.seed_kind}`)}
                  </Badge>
                  <span className="max-w-[260px] truncate font-mono text-xs text-muted-foreground">
                    {suite.seed_ref}
                  </span>
                </div>
              </TableCell>
              <TableCell>
                {cmdText ? (
                  <span className="max-w-[200px] truncate font-mono text-xs">{cmdText}</span>
                ) : (
                  <span className="text-xs text-muted-foreground">
                    {t("agentEval:suites.noVerifyRecipe")}
                  </span>
                )}
              </TableCell>
              <TableCell>
                <Badge variant={suite.capture_enabled ? "secondary" : "outline"}>
                  {suite.capture_enabled
                    ? t("agentEval:suites.captureOn", { epoch: suite.capture_epoch })
                    : t("agentEval:suites.captureOff", { epoch: suite.capture_epoch })}
                </Badge>
              </TableCell>
              <TableCell className="text-xs text-muted-foreground">
                {formatDateTime(suite.created_at)}
              </TableCell>
              <TableCell className="text-right">
                <Button
                  size="xs"
                  variant="outline"
                  render={
                    <Link
                      to="/t/$tenantSlug/eval/suites/$suiteId"
                      params={{ tenantSlug: tenant, suiteId: suite.id }}
                    />
                  }
                >
                  {t("agentEval:suites.open")}
                </Button>
              </TableCell>
            </TableRow>
          );
        })}
        {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
          <tr aria-hidden="true" data-slot="table-spacer">
            <td colSpan={7} style={{ height: virtualWindow.bottomSpacer, padding: 0, border: 0 }} />
          </tr>
        ) : null}
      </TableBody>
    </Table>
  );
}
