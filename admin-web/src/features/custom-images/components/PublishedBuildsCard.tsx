import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import {
  buildRuntimesQuery,
  type CustomImage,
  type CustomImageBuild,
  recentBuildsQuery,
} from "~/features/custom-images/api";
import { revisionTargets } from "~/features/custom-images/publish";
import { computeVirtualWindow } from "~/lib/virtualWindow";

const PUBLISHED_BUILD_HEADER_HEIGHT = 40;
const PUBLISHED_BUILD_ROW_HEIGHT = 48;
const PUBLISHED_BUILD_VIEWPORT_HEIGHT = 448;
const PUBLISHED_BUILD_VIRTUAL_THRESHOLD = 50;

type TableMetrics = {
  scrollTop: number;
  viewportHeight: number;
  headerHeight: number;
  rowHeight: number;
};

const INITIAL_TABLE_METRICS: TableMetrics = {
  scrollTop: 0,
  viewportHeight: PUBLISHED_BUILD_VIEWPORT_HEIGHT,
  headerHeight: PUBLISHED_BUILD_HEADER_HEIGHT,
  rowHeight: PUBLISHED_BUILD_ROW_HEIGHT,
};

type PublishedBuildsCardProps = { tenant: string; image: CustomImage };

export function PublishedBuildsCard({ tenant, image }: PublishedBuildsCardProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const builds = useQuery(recentBuildsQuery(tenant, image.id));
  const runtimes = useQuery(buildRuntimesQuery(tenant));
  const revision = image.published_revision ?? image.latest_revision;
  const error = builds.error ?? runtimes.error;
  const rows =
    builds.data && runtimes.data ? revisionTargets(builds.data, revision, runtimes.data) : [];
  const windowed = rows.length > PUBLISHED_BUILD_VIRTUAL_THRESHOLD;
  const scrollerRef = useRef<HTMLDivElement>(null);
  const theadRef = useRef<HTMLTableSectionElement>(null);
  const firstRowRef = useRef<HTMLTableRowElement>(null);
  const [metrics, setMetrics] = useState<TableMetrics>(INITIAL_TABLE_METRICS);
  const lastMetricsRef = useRef<TableMetrics>(INITIAL_TABLE_METRICS);
  const lastWindowRef = useRef({ startIndex: -1, endIndex: -1 });
  const prevRowCountRef = useRef(0);

  useLayoutEffect(() => {
    const scroller = scrollerRef.current;
    let pendingShrinkClamp = rows.length < prevRowCountRef.current;
    prevRowCountRef.current = rows.length;
    if (!scroller || !windowed) {
      lastWindowRef.current = { startIndex: -1, endIndex: -1 };
      if (lastMetricsRef.current.scrollTop === 0) return;
      const reset = { ...lastMetricsRef.current, scrollTop: 0 };
      lastMetricsRef.current = reset;
      const resetFrame = requestAnimationFrame(() => setMetrics(reset));
      return () => cancelAnimationFrame(resetFrame);
    }

    let frame: number | null = null;
    let scheduled = false;
    const cancelFrame = () => {
      if (frame !== null) {
        cancelAnimationFrame(frame);
        frame = null;
      }
      scheduled = false;
    };

    const sync = () => {
      const viewportHeight =
        scroller.clientHeight > 0 ? scroller.clientHeight : PUBLISHED_BUILD_VIEWPORT_HEIGHT;
      const headerHeight =
        theadRef.current && theadRef.current.offsetHeight > 0
          ? theadRef.current.offsetHeight
          : PUBLISHED_BUILD_HEADER_HEIGHT;
      const rowHeight =
        firstRowRef.current && firstRowRef.current.offsetHeight > 0
          ? firstRowRef.current.offsetHeight
          : PUBLISHED_BUILD_ROW_HEIGHT;
      const bodyViewportHeight = Math.max(rowHeight, viewportHeight - headerHeight);
      if (scroller.scrollHeight > 0) {
        const domMaxScrollTop = Math.max(0, scroller.scrollHeight - viewportHeight);
        if (scroller.scrollTop > domMaxScrollTop) {
          scroller.scrollTop = domMaxScrollTop;
        }
      } else if (pendingShrinkClamp) {
        const estimatedMaxScrollTop = Math.max(
          0,
          headerHeight + rows.length * rowHeight - viewportHeight,
        );
        if (scroller.scrollTop > estimatedMaxScrollTop) {
          scroller.scrollTop = estimatedMaxScrollTop;
        }
      }
      pendingShrinkClamp = false;
      const nextScrollTop = scroller.scrollTop;
      const next = computeVirtualWindow(nextScrollTop, bodyViewportHeight, rows.length, rowHeight);
      const prev = lastWindowRef.current;
      const cur = lastMetricsRef.current;
      if (
        next.startIndex !== prev.startIndex ||
        next.endIndex !== prev.endIndex ||
        cur.headerHeight !== headerHeight ||
        cur.rowHeight !== rowHeight ||
        cur.viewportHeight !== viewportHeight
      ) {
        lastWindowRef.current = { startIndex: next.startIndex, endIndex: next.endIndex };
        const updated: TableMetrics = {
          scrollTop: nextScrollTop,
          viewportHeight,
          headerHeight,
          rowHeight,
        };
        lastMetricsRef.current = updated;
        setMetrics(updated);
      }
    };

    const scheduleSync = () => {
      if (scheduled) return;
      scheduled = true;
      const id = requestAnimationFrame(() => {
        scheduled = false;
        frame = null;
        sync();
      });
      if (scheduled) frame = id;
    };

    const onResize = () => {
      cancelFrame();
      sync();
    };

    scheduleSync();
    scroller.addEventListener("scroll", scheduleSync, { passive: true });
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(onResize) : null;
    observer?.observe(scroller);
    if (theadRef.current) observer?.observe(theadRef.current);
    return () => {
      scroller.removeEventListener("scroll", scheduleSync);
      observer?.disconnect();
      cancelFrame();
    };
  }, [windowed, rows.length]);

  const bodyViewportHeight = Math.max(
    metrics.rowHeight,
    metrics.viewportHeight - metrics.headerHeight,
  );
  const range = windowed
    ? computeVirtualWindow(metrics.scrollTop, bodyViewportHeight, rows.length, metrics.rowHeight)
    : { startIndex: 0, endIndex: rows.length, topSpacer: 0, bottomSpacer: 0 };
  const visibleRows = windowed ? rows.slice(range.startIndex, range.endIndex) : rows;
  return (
    <Card>
      <CardHeader>
        <CardTitle>
          {image.published_revision
            ? t("customImages:targets.titlePublished", { n: revision })
            : t("customImages:targets.titleLatest", { n: revision })}
        </CardTitle>
        {!image.published_revision ? (
          <CardDescription>{t("customImages:targets.helpUnpublished")}</CardDescription>
        ) : null}
      </CardHeader>
      <CardContent>
        {builds.isPending || runtimes.isPending ? (
          <Skeleton className="h-20" aria-busy="true" />
        ) : error ? (
          <ErrorAlert error={error} />
        ) : rows.length === 0 ? (
          <p className="text-sm text-muted-foreground">{t("customImages:targets.noRuntimes")}</p>
        ) : (
          <div className="overflow-hidden">
            <Table
              containerRef={scrollerRef}
              containerClassName={windowed ? "max-h-[28rem] overflow-y-auto" : undefined}
              aria-label={t("customImages:targets.table")}
              aria-rowcount={windowed ? rows.length + 1 : undefined}
            >
              <TableHeader
                ref={theadRef}
                className={windowed ? "sticky top-0 z-10 bg-card" : undefined}
              >
                <TableRow aria-rowindex={windowed ? 1 : undefined}>
                  <TableHead>{t("customImages:fields.runtime")}</TableHead>
                  <TableHead>{t("customImages:fields.platform")}</TableHead>
                  <TableHead>{t("customImages:targets.latest")}</TableHead>
                  <TableHead>{t("customImages:targets.usable")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {windowed && range.topSpacer > 0 ? (
                  <tr aria-hidden="true" data-slot="table-spacer">
                    <td colSpan={4} style={{ height: range.topSpacer, padding: 0, border: 0 }} />
                  </tr>
                ) : null}
                {visibleRows.map((r, offset) => (
                  <TableRow
                    key={`${r.runtimeVersionId}:${r.platform ?? ""}`}
                    ref={offset === 0 ? firstRowRef : undefined}
                    className={windowed ? "h-12" : undefined}
                    aria-rowindex={windowed ? range.startIndex + offset + 2 : undefined}
                  >
                    <TableCell>
                      <div className="flex items-center gap-2">
                        <span className="font-mono">{r.runtime}</span>
                        {r.isDefault ? (
                          <Badge variant="outline">{t("customImages:targets.default")}</Badge>
                        ) : null}
                      </div>
                    </TableCell>
                    <TableCell className="font-mono">{r.platform ?? "—"}</TableCell>
                    <TableCell>
                      {r.latest ? (
                        <BuildLink tenant={tenant} build={r.latest} />
                      ) : (
                        <span className="text-muted-foreground">
                          {t("customImages:targets.notBuilt")}
                        </span>
                      )}
                    </TableCell>
                    <TableCell>
                      {r.succeeded ? (
                        <Link
                          to="/t/$tenantSlug/config/custom-images/builds/$buildId"
                          params={{ tenantSlug: tenant, buildId: r.succeeded.id }}
                          className="font-mono hover:underline"
                        >
                          {r.succeeded.id}
                        </Link>
                      ) : (
                        <span className="text-muted-foreground">—</span>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
                {windowed && range.bottomSpacer > 0 ? (
                  <tr aria-hidden="true" data-slot="table-spacer">
                    <td colSpan={4} style={{ height: range.bottomSpacer, padding: 0, border: 0 }} />
                  </tr>
                ) : null}
              </TableBody>
            </Table>
          </div>
        )}
      </CardContent>
    </Card>
  );
}

function BuildLink({ tenant, build }: { tenant: string; build: CustomImageBuild }) {
  return (
    <Link
      to="/t/$tenantSlug/config/custom-images/builds/$buildId"
      params={{ tenantSlug: tenant, buildId: build.id }}
      className="inline-flex items-center gap-2 hover:underline"
    >
      <span className="sr-only">{build.id}</span>
      <StatusBadge kind="imageBuild" status={build.status} />
      {build.status === "rejected" && build.scan_status === "blocked" ? (
        <StatusBadge kind="imageScan" status={build.scan_status} />
      ) : null}
    </Link>
  );
}
