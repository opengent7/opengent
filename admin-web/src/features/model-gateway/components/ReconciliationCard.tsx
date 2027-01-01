import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleCheckIcon, FileSearchIcon, RefreshCwIcon } from "~/components/icons";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Field, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  type BackendCostSyncResult,
  BackendCostSyncStatus,
} from "~/features/model-gateway/components/BackendCostSyncCard";
import { ReconcileOptions } from "~/features/model-gateway/components/ConnectionOptions";
import {
  type GatewayProvider,
  providerCapabilitiesQuery,
  type ReconciliationDiffKind,
  type ReconciliationFigures,
  type ReconciliationReport,
  reconciliationQuery,
} from "~/features/model-gateway/api";
import { tenantQuery } from "~/features/tenants/api";
import { llmUsageKeys } from "~/features/usage/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";
import {
  DEFAULT_OVERSCAN,
  DEFAULT_VIEWPORT_HEIGHT,
  DEFAULT_VIRTUAL_THRESHOLD,
  type VirtualWindow,
} from "~/lib/virtualWindow";

const DIFF_ROW_HEIGHT = 72;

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

const EMPTY_HEIGHTS: ReadonlyMap<number, number> = new Map();

const MAX_DAYS = 7;
const RETENTION_DAYS = 30;
const DAY_MS = 86_400_000;
const DATE_RE = /^\d{4}-\d{2}-\d{2}$/;

const DIFF_KINDS = [
  "missing_on_backend",
  "missing_in_opengent",
  "token_mismatch",
  "cost_mismatch",
] as const satisfies readonly ReconciliationDiffKind[];

const PRIMARY_COUNTS = [
  "matched",
  "token_mismatch",
  "cost_mismatch",
  "missing_on_backend",
  "missing_in_opengent",
] as const satisfies readonly (keyof ReconciliationReport["counts"])[];

const DIAGNOSTIC_COUNTS = [
  "untraced",
  "not_billed",
  "not_compared",
  "ledger_attempts",
  "backend_records",
] as const satisfies readonly (keyof ReconciliationReport["counts"])[];

type Range = { from: string; to: string };
type RangeField = keyof Range;
type RangeError = {
  field: RangeField;
  reason: "required" | "future" | "order" | "tooOld" | "tooLong";
};

function todayUTC(): string {
  return new Date().toISOString().slice(0, 10);
}

function addDays(date: string, days: number): string {
  return new Date(Date.parse(date) + days * DAY_MS).toISOString().slice(0, 10);
}

function rangeError({ from, to }: Range, today: string): RangeError | null {
  if (!DATE_RE.test(from) || Number.isNaN(Date.parse(from))) {
    return { field: "from", reason: "required" };
  }
  if (!DATE_RE.test(to) || Number.isNaN(Date.parse(to))) return { field: "to", reason: "required" };
  if (to > today) return { field: "to", reason: "future" };
  if (from > to) return { field: "from", reason: "order" };
  if (from < addDays(today, -(RETENTION_DAYS - 1))) return { field: "from", reason: "tooOld" };
  if (Date.parse(to) - Date.parse(from) > (MAX_DAYS - 1) * DAY_MS) {
    return { field: "to", reason: "tooLong" };
  }
  return null;
}

type ReconciliationCardProps = { tenant: string; provider: GatewayProvider };

export function ReconciliationCard({ tenant, provider }: ReconciliationCardProps) {
  const { t } = useTranslation("modelGateway");
  const qc = useQueryClient();
  const tenantView = useQuery(tenantQuery(tenant));
  const caps = useQuery(providerCapabilitiesQuery(tenant, provider.id));
  const capability = caps.data?.items.find((c) => c.capability === "usage.reconcile");
  const supported = capability?.status === "supported";
  const recording = tenantView.data?.security_policy.record_backend_cost === true;
  const today = todayUTC();
  const [range, setRange] = useState<Range>({ from: today, to: today });
  const [requested, setRequested] = useState<Range | null>(null);
  const [costSyncResult, setCostSyncResult] = useState<BackendCostSyncResult | null>(null);
  const report = useQuery({
    ...reconciliationQuery(tenant, provider.id, requested?.from ?? "", requested?.to ?? ""),
    enabled: false,
  });
  const syncCosts = useApiMutation({
    mutationFn: () =>
      api.modelGateway.syncProviderBackendCosts({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: provider.id },
        body: { from: range.from, to: range.to },
      }),
    invalidate: tenantView.data ? [llmUsageKeys.all(tenantView.data.id)] : [],
    onSuccess: (res) => setCostSyncResult(res),
    toastError: false,
  });
  const local = rangeError(range, today);
  const sameAsRequested = requested?.from === range.from && requested?.to === range.to;
  const serverField =
    isApiError(report.error, "INVALID_ARGUMENT") &&
    (report.error.details.field === "from" || report.error.details.field === "to")
      ? (report.error.details.field as RangeField)
      : null;
  const fieldError = (field: RangeField) =>
    local?.field === field
      ? t(`external.reconcile.errors.${local.reason}`, {
          days: MAX_DAYS,
          retention: RETENTION_DAYS,
        })
      : sameAsRequested && serverField === field
        ? t("external.reconcile.errors.server", { days: MAX_DAYS, retention: RETENTION_DAYS })
        : null;

  const generate = () => {
    if (local || !supported) return;
    const next = { ...range };
    setRequested(next);
    qc.fetchQuery({
      ...reconciliationQuery(tenant, provider.id, next.from, next.to),
      staleTime: 0,
    }).catch(() => undefined);
  };

  return (
    <Card data-testid="reconciliation-card">
      <CardHeader>
        <CardTitle>{t("external.reconcile.title")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4 text-sm">
        {caps.isPending ? (
          <div
            className="flex flex-col gap-2"
            aria-busy="true"
            data-testid="reconciliation-loading"
          >
            <Skeleton className="h-9 w-96" />
            <Skeleton className="h-16" />
          </div>
        ) : caps.isError ? (
          <ErrorAlert error={caps.error} />
        ) : !supported ? (
          <p className="text-muted-foreground" data-testid="reconciliation-unavailable">
            {t("external.reconcile.unavailable", {
              reason: t(`external.reasons.${capability?.reason ?? "not_offered"}`),
            })}
          </p>
        ) : (
          <>
            <ReconcileOptions tenant={tenant} provider={provider} />
            <form
              className="flex flex-wrap items-start gap-3"
              noValidate
              onSubmit={(e) => {
                e.preventDefault();
                generate();
              }}
            >
              {(["from", "to"] as const).map((field) => {
                const error = fieldError(field);
                return (
                  <Field key={field} data-invalid={error ? true : undefined} className="w-44">
                    <FieldLabel htmlFor={`reconcile-${field}`}>
                      {t(`external.reconcile.${field}`)}
                    </FieldLabel>
                    <Input
                      id={`reconcile-${field}`}
                      type="date"
                      value={range[field]}
                      min={field === "from" ? addDays(today, -(RETENTION_DAYS - 1)) : range.from}
                      max={field === "from" ? range.to : today}
                      aria-invalid={error ? true : undefined}
                      aria-describedby={error ? `reconcile-${field}-error` : undefined}
                      onChange={(e) => setRange({ ...range, [field]: e.target.value })}
                    />
                    {error ? (
                      <FieldError id={`reconcile-${field}-error`}>{error}</FieldError>
                    ) : null}
                  </Field>
                );
              })}
              <div className="mt-6 flex flex-wrap items-center gap-2">
                <Button type="submit" disabled={!!local || report.isFetching}>
                  <FileSearchIcon data-icon="inline-start" />
                  {t("external.reconcile.generate")}
                </Button>
                <Button
                  type="button"
                  variant="outline"
                  disabled={!!local || !recording || syncCosts.isPending}
                  onClick={() => syncCosts.mutate()}
                >
                  {syncCosts.isPending ? (
                    <Spinner data-icon="inline-start" />
                  ) : (
                    <RefreshCwIcon data-icon="inline-start" />
                  )}
                  {t("backendCostSync.sync")}
                </Button>
              </div>
            </form>
            <p className="text-xs text-muted-foreground">
              {t("external.reconcile.rangeHelp", { days: MAX_DAYS, retention: RETENTION_DAYS })}
            </p>
            <BackendCostSyncStatus
              tenant={tenant}
              recording={recording}
              recordingLoaded={tenantView.isSuccess}
              error={syncCosts.error}
              result={costSyncResult}
            />
            {requested === null ? (
              <p className="text-muted-foreground" data-testid="reconciliation-hint">
                {t("external.reconcile.hint")}
              </p>
            ) : report.isFetching || report.isPending ? (
              <div
                className="flex flex-col gap-2"
                aria-busy="true"
                data-testid="reconciliation-reading"
              >
                <Skeleton className="h-20" />
                <Skeleton className="h-32" />
              </div>
            ) : report.isError ? (
              serverField ? null : (
                <ErrorAlert error={report.error} />
              )
            ) : !report.data?.ok || !report.data.report ? (
              <p className="text-destructive" role="status">
                {t(`external.classes.${report.data?.error_class ?? "internal"}`)}
              </p>
            ) : (
              <ReportView report={report.data.report} />
            )}
          </>
        )}
      </CardContent>
    </Card>
  );
}

function ReportView({ report: r }: { report: ReconciliationReport }) {
  const { t } = useTranslation("modelGateway");
  const { formatDateTime } = useTimeZoneFormats();
  const unit = t(`external.units.${r.unit}`);
  const notices = [
    r.ledger_truncated ? t("external.reconcile.ledgerTruncated") : null,
    r.backend_truncated ? t("external.reconcile.backendTruncated") : null,
    r.cost_compared
      ? r.quota_per_unit
        ? t("external.reconcile.costConverted", { qpu: r.quota_per_unit })
        : null
      : t("external.reconcile.costNotCompared", { unit }),
    r.reconcile_scope
      ? t("external.reconcile.scopeLabel", {
          scope: t(`connectionOptions.scopes.${r.reconcile_scope}`),
        })
      : null,
    ...(r.notes ?? []).map((n) => t(`external.reconcile.notes.${n}`)),
  ].filter((x): x is string => x !== null);
  return (
    <div className="flex flex-col gap-4" data-testid="reconciliation-report">
      <dl
        className="grid grid-cols-2 gap-3 sm:grid-cols-5"
        aria-label={t("external.reconcile.countsLabel")}
      >
        {PRIMARY_COUNTS.map((c) => (
          <div key={c} className="flex flex-col gap-1">
            <dt className="text-xs text-muted-foreground">{t(`external.reconcile.counts.${c}`)}</dt>
            <dd className="text-xl font-medium tabular-nums">{formatNumber(r.counts[c])}</dd>
          </div>
        ))}
      </dl>
      <AdvancedSection
        title={t("external.reconcile.diagnosticsTitle")}
        borderless
        testId="reconciliation-diagnostics"
      >
        <dl className="grid grid-cols-2 gap-3 sm:grid-cols-5">
          {DIAGNOSTIC_COUNTS.map((c) => (
            <div key={c} className="flex flex-col gap-1">
              <dt className="text-xs text-muted-foreground">
                {t(`external.reconcile.counts.${c}`)}
              </dt>
              <dd className="text-xl font-medium tabular-nums">{formatNumber(r.counts[c])}</dd>
            </div>
          ))}
        </dl>
        <p className="text-xs text-muted-foreground">{t("external.reconcile.countsHelp")}</p>
      </AdvancedSection>
      <div className="flex flex-col gap-1 text-xs text-muted-foreground">
        <p>
          {t("external.reconcile.window", {
            since: formatDateTime(r.compared_since),
            until: formatDateTime(r.compared_until),
          })}
          {t("listSeparator")}
          {t("external.reconcile.unit", { unit })}
        </p>
        {notices.map((n) => (
          <p key={n}>{n}</p>
        ))}
      </div>
      <Differences report={r} unit={unit} converted={!!r.quota_per_unit} />
      <p className="text-xs text-muted-foreground">
        {t("external.observedAt", { time: formatDateTime(r.observed_at) })}
        {r.backend_version
          ? t("listSeparator") + t("external.backendVersion", { version: r.backend_version })
          : null}
        {r.warnings?.includes("version_mismatch") ? (
          <span className="text-destructive">
            {t("listSeparator")}
            {t("external.versionMismatch")}
          </span>
        ) : null}
      </p>
    </div>
  );
}

type DifferencesProps = { report: ReconciliationReport; unit: string; converted: boolean };

function Differences({ report: r, unit, converted }: DifferencesProps) {
  const { t } = useTranslation(["modelGateway", "status"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [kind, setKind] = useState<string>("all");
  const scrollerRef = useRef<HTMLDivElement>(null);
  const measuredHeightsRef = useRef<Map<number, number>>(new Map());
  const lastResetRef = useRef<{
    differences: ReconciliationReport["differences"];
    kind: string;
  } | null>(null);
  const lastWindowRef = useRef<VirtualWindow | null>(null);
  const scheduleSyncRef = useRef<(() => void) | null>(null);

  const differences = r.differences;
  const rows = kind === "all" ? differences : differences.filter((d) => d.kind === kind);
  const totalCount = rows.length;
  const isVirtualized = totalCount > DEFAULT_VIRTUAL_THRESHOLD;

  const [windowState, setWindowState] = useState<{
    differences: ReconciliationReport["differences"];
    kind: string;
    window: VirtualWindow;
  } | null>(null);

  const virtualWindow = isVirtualized
    ? windowState?.differences === differences && windowState.kind === kind
      ? windowState.window
      : computeMeasuredWindow(
          0,
          DEFAULT_VIEWPORT_HEIGHT,
          0,
          totalCount,
          DIFF_ROW_HEIGHT,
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
    if (lastResetRef.current?.differences !== differences || lastResetRef.current?.kind !== kind) {
      lastResetRef.current = { differences, kind };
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
        DIFF_ROW_HEIGHT,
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
        setWindowState({ differences, kind, window: next });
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
  }, [isVirtualized, totalCount, differences, kind]);

  const startOffset = virtualWindow?.startIndex ?? 0;
  const endOffset = virtualWindow?.endIndex ?? totalCount;

  useEffect(() => {
    if (!isVirtualized || startOffset >= endOffset) return;
    scheduleSyncRef.current?.();
  }, [isVirtualized, startOffset, endOffset]);

  if (r.differences.length === 0) {
    return (
      <Empty>
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <CircleCheckIcon />
          </EmptyMedia>
          <EmptyTitle>{t("modelGateway:external.reconcile.noDifferences")}</EmptyTitle>
          <EmptyDescription>
            {t("modelGateway:external.reconcile.noDifferencesHelp")}
          </EmptyDescription>
        </EmptyHeader>
      </Empty>
    );
  }

  const renderedRows = virtualWindow
    ? rows.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : rows;

  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-sm font-medium">{t("modelGateway:external.reconcile.differences")}</h3>
        <OptionSelect
          label={t("modelGateway:external.reconcile.filterKind")}
          className="w-44"
          value={kind}
          onChange={(nextKind) => {
            setKind(nextKind);
            if (scrollerRef.current) scrollerRef.current.scrollTop = 0;
            lastWindowRef.current = null;
            setWindowState(null);
          }}
          options={[
            { value: "all", label: t("modelGateway:external.reconcile.allKinds") },
            ...DIFF_KINDS.map((k) => ({ value: k, label: t(`status:reconcileDiff.${k}`) })),
          ]}
        />
      </div>
      {rows.length === 0 ? (
        <p className="text-muted-foreground">{t("modelGateway:external.reconcile.noneOfKind")}</p>
      ) : (
        <Table
          containerRef={scrollerRef}
          containerClassName={isVirtualized ? "max-h-[70vh] overflow-y-auto" : undefined}
          aria-label={t("modelGateway:external.reconcile.differences")}
          aria-rowcount={isVirtualized ? totalCount + 1 : undefined}
        >
          <TableHeader
            className={isVirtualized ? "sticky top-0 z-10 bg-muted in-surface:bg-card" : undefined}
          >
            <TableRow aria-rowindex={isVirtualized ? 1 : undefined}>
              <TableHead>{t("modelGateway:external.reconcile.kind")}</TableHead>
              <TableHead>{t("modelGateway:external.reconcile.time")}</TableHead>
              <TableHead>{t("modelGateway:external.reconcile.backendRequestId")}</TableHead>
              <TableHead>{t("modelGateway:external.reconcile.requestId")}</TableHead>
              <TableHead>{t("modelGateway:external.reconcile.model")}</TableHead>
              <TableHead>{t("modelGateway:external.reconcile.ledger")}</TableHead>
              <TableHead>{t("modelGateway:external.reconcile.backend")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {virtualWindow && virtualWindow.topSpacer > 0 ? (
              <tr aria-hidden="true" data-slot="table-spacer">
                <td
                  colSpan={7}
                  style={{ height: virtualWindow.topSpacer, padding: 0, border: 0 }}
                />
              </tr>
            ) : null}
            {renderedRows.map((d, i) => (
              <TableRow
                key={`${d.kind}:${d.backend_request_id}:${d.attempt_id ?? ""}`}
                data-virtual-index={isVirtualized ? startOffset + i : undefined}
                aria-rowindex={isVirtualized ? startOffset + i + 2 : undefined}
              >
                <TableCell>
                  <StatusBadge kind="reconcileDiff" status={d.kind} />
                </TableCell>
                <TableCell className="whitespace-nowrap">{formatDateTime(d.at)}</TableCell>
                <TableCell className="font-mono text-xs break-all">
                  {d.backend_request_id}
                </TableCell>
                <TableCell className="font-mono text-xs break-all">{d.request_id || "—"}</TableCell>
                <TableCell>{d.model || "—"}</TableCell>
                <TableCell className="tabular-nums">
                  {renderFigures(d.ledger, "ledger", unit, false, t)}
                </TableCell>
                <TableCell className="tabular-nums">
                  {renderFigures(d.backend, "backend", unit, converted, t)}
                </TableCell>
              </TableRow>
            ))}
            {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
              <tr aria-hidden="true" data-slot="table-spacer">
                <td
                  colSpan={7}
                  style={{ height: virtualWindow.bottomSpacer, padding: 0, border: 0 }}
                />
              </tr>
            ) : null}
          </TableBody>
        </Table>
      )}
      {r.differences_truncated ? (
        <p className="text-xs text-muted-foreground">
          {t("modelGateway:external.reconcile.differencesTruncated")}
        </p>
      ) : null}
    </div>
  );
}

function renderFigures(
  f: ReconciliationFigures | undefined,
  side: "ledger" | "backend",
  unit: string,
  converted: boolean,
  t: ReturnType<typeof useTranslation<["modelGateway", "status"]>>["t"],
) {
  if (!f || Object.values(f).every((v) => v === undefined || v === null)) return <>—</>;
  const n = (v?: number) => (v === undefined || v === null ? "—" : formatNumber(v));
  const lines = [
    t("modelGateway:external.reconcile.tokens", {
      input: n(f.input_tokens),
      output: n(f.output_tokens),
    }),
  ];
  if (f.cache_read_tokens !== undefined || f.cache_write_tokens !== undefined) {
    lines.push(
      t("modelGateway:external.reconcile.cache", {
        read: n(f.cache_read_tokens),
        write: n(f.cache_write_tokens),
      }),
    );
  }
  if (f.cost) {
    lines.push(
      t(
        side === "ledger"
          ? "modelGateway:external.reconcile.estimatedCost"
          : converted
            ? "modelGateway:external.reconcile.convertedCost"
            : "modelGateway:external.reconcile.standardCost",
        { cost: f.cost },
      ),
    );
  }
  if (f.actual_cost) {
    lines.push(t("modelGateway:external.reconcile.actualCost", { cost: f.actual_cost, unit }));
  }
  return (
    <>
      {lines.map((l) => (
        <span key={l} className="block whitespace-nowrap">
          {l}
        </span>
      ))}
    </>
  );
}
