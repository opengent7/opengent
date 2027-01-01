import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
import { RefreshCwIcon } from "~/components/icons";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Input } from "~/components/ui/input";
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
  type AccountQuota,
  type BackendCost,
  type ExternalPricing,
  type ExternalQuota,
  type ExternalRoutes,
  type ExternalUsage,
  externalPricingQuery,
  externalQuotaQuery,
  externalRoutesQuery,
  externalUsageQuery,
  type GatewayProvider,
  type ManagementErrorClass,
  type ModelPricing,
  modelGatewayKeys,
  type ProviderCapability,
  providerCapabilitiesQuery,
  type UsageRequest,
} from "~/features/model-gateway/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";
import type { VirtualWindow } from "~/lib/virtualWindow";

const EXTERNAL_TABLE_VIRTUAL_THRESHOLD = 50;
const EXTERNAL_TABLE_OVERSCAN = 6;
const ROUTES_MODELS_PAGE_SIZE = 60;
const EMPTY_PRICING_MODELS: readonly ModelPricing[] = [];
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
  const safeViewport = viewportHeight > 0 ? viewportHeight : 320;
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

function useVirtualTableWindow(
  items: readonly unknown[],
  rowHeight: number,
  defaultViewportHeight: number,
) {
  const scrollerRef = useRef<HTMLDivElement>(null);
  const measuredHeightsRef = useRef<Map<number, number>>(new Map());
  const lastItemsRef = useRef<readonly unknown[] | null>(null);
  const lastWindowRef = useRef<VirtualWindow | null>(null);
  const scheduleSyncRef = useRef<(() => void) | null>(null);
  const [windowState, setWindowState] = useState<{
    items: readonly unknown[];
    window: VirtualWindow;
  } | null>(null);
  const totalCount = items.length;
  const isVirtualized = totalCount > EXTERNAL_TABLE_VIRTUAL_THRESHOLD;

  const virtualWindow = isVirtualized
    ? windowState?.items === items
      ? windowState.window
      : computeMeasuredWindow(
          0,
          defaultViewportHeight,
          0,
          totalCount,
          rowHeight,
          EXTERNAL_TABLE_OVERSCAN,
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
      const viewportHeight = scroller.clientHeight || defaultViewportHeight;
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
        rowHeight,
        EXTERNAL_TABLE_OVERSCAN,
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
  }, [isVirtualized, totalCount, items, rowHeight, defaultViewportHeight]);

  const startOffset = virtualWindow?.startIndex ?? 0;
  const endOffset = virtualWindow?.endIndex ?? totalCount;

  useEffect(() => {
    if (!isVirtualized || startOffset >= endOffset) return;
    scheduleSyncRef.current?.();
  }, [isVirtualized, startOffset, endOffset]);

  const resetScroll = () => {
    if (scrollerRef.current) scrollerRef.current.scrollTop = 0;
    lastWindowRef.current = null;
    setWindowState(null);
  };
  return { scrollerRef, isVirtualized, virtualWindow, resetScroll };
}

const MANAGEMENT_CAPABILITIES = [
  "quota.read",
  "usage.read",
  "usage.reconcile",
  "pricing.read",
  "accounts.read",
  "routes.read",
  "routes.write",
  "tokens.issue",
  "oauth",
] as const;

type ExternalUsageCardProps = { tenant: string; provider: GatewayProvider };

export function ExternalUsageCard({ tenant, provider }: ExternalUsageCardProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const qc = useQueryClient();
  const caps = useQuery(providerCapabilitiesQuery(tenant, provider.id));
  const supported = (name: string) =>
    caps.data?.items.some((c) => c.capability === name && c.status === "supported") ?? false;
  const quota = useQuery({
    ...externalQuotaQuery(tenant, provider.id),
    enabled: supported("quota.read"),
  });
  const [requestId, setRequestId] = useState("");
  const usage = useQuery({
    ...externalUsageQuery(tenant, provider.id, requestId),
    enabled: supported("usage.read"),
  });
  const pricing = useQuery({
    ...externalPricingQuery(tenant, provider.id),
    enabled: supported("pricing.read"),
  });
  const routes = useQuery({
    ...externalRoutesQuery(tenant, provider.id),
    enabled: supported("routes.read"),
  });
  const anyRead = ["quota.read", "usage.read", "pricing.read", "routes.read"].some(supported);
  const management = (caps.data?.items ?? []).filter((c) =>
    (MANAGEMENT_CAPABILITIES as readonly string[]).includes(c.capability),
  );

  return (
    <Card data-testid="external-usage-card">
      <CardHeader>
        <CardTitle>{t("modelGateway:external.title")}</CardTitle>
        {anyRead ? (
          <CardAction>
            <Button
              variant="outline"
              size="sm"
              onClick={() => {
                for (const kind of ["quota", "usage", "pricing", "routes"] as const) {
                  void qc.invalidateQueries({
                    queryKey: modelGatewayKeys.external(tenant, provider.id, kind),
                  });
                }
              }}
            >
              <RefreshCwIcon data-icon="inline-start" />
              {t("modelGateway:external.refresh")}
            </Button>
          </CardAction>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-5 text-sm">
        {caps.isPending ? (
          <div className="flex flex-col gap-2" aria-busy="true">
            <Skeleton className="h-5 w-72" />
            <Skeleton className="h-16" />
          </div>
        ) : caps.isError ? (
          <ErrorAlert error={caps.error} />
        ) : (
          <>
            <ul
              className="flex flex-wrap gap-1.5"
              aria-label={t("modelGateway:external.capabilitiesLabel")}
            >
              {management.map((c) => (
                <li key={c.capability}>
                  <CapabilityBadge capability={c} />
                </li>
              ))}
            </ul>
            {!anyRead ? (
              <p className="text-muted-foreground" data-testid="external-usage-empty">
                {t("modelGateway:external.empty")}
              </p>
            ) : null}
            {supported("quota.read") ? (
              <Section title={t("modelGateway:external.quota.title")} query={quota}>
                {(r) => <QuotaView result={r} />}
              </Section>
            ) : null}
            {supported("usage.read") ? (
              <Section title={t("modelGateway:external.usage.title")} query={usage}>
                {(r) => (
                  <UsageView
                    result={r}
                    requestId={requestId}
                    onFilter={setRequestId}
                    reconcile={supported("usage.reconcile")}
                  />
                )}
              </Section>
            ) : null}
            {supported("pricing.read") ? (
              <Section title={t("modelGateway:external.pricing.title")} query={pricing}>
                {(r) => <PricingView result={r} />}
              </Section>
            ) : null}
            {supported("routes.read") ? (
              <Section title={t("modelGateway:external.routes.title")} query={routes}>
                {(r) => <RoutesView result={r} />}
              </Section>
            ) : null}
          </>
        )}
      </CardContent>
    </Card>
  );
}

function CapabilityBadge({ capability: c }: { capability: ProviderCapability }) {
  const { t } = useTranslation("modelGateway");
  const name = t(`external.capabilities.${c.capability}`, { defaultValue: c.capability });
  const tier = c.tier ? t(`external.tiers.${c.tier}`) : "";
  const detail =
    c.status === "supported"
      ? t("external.badge.supported", { tier })
      : t("external.badge.unsupported", {
          reason: t(`external.reasons.${c.reason ?? "not_offered"}`),
          tier: tier || t("external.tiers.none"),
        });
  return (
    <Badge
      variant={c.status === "supported" ? "secondary" : "outline"}
      className={c.status === "supported" ? undefined : "text-muted-foreground line-through"}
      title={detail}
      aria-label={`${name}: ${detail}`}
    >
      {name}
    </Badge>
  );
}

type Result = { ok: boolean; error_class?: ManagementErrorClass; checked_at: string };

type SectionProps<T extends Result> = {
  title: string;
  query: UseQueryResult<T>;
  children: (r: T) => ReactNode;
};

function Section<T extends Result>({ title, query, children }: SectionProps<T>) {
  const { t } = useTranslation("modelGateway");
  return (
    <section className="flex flex-col gap-2" aria-label={title}>
      <h3 className="text-sm font-medium">{title}</h3>
      {query.isPending ? (
        <Skeleton className="h-12" aria-busy="true" />
      ) : query.isError ? (
        <ErrorAlert error={query.error} />
      ) : !query.data.ok ? (
        <p className="text-destructive" role="status">
          {t(`external.classes.${query.data.error_class ?? "internal"}`)}
        </p>
      ) : (
        children(query.data)
      )}
    </section>
  );
}

function Meta({
  report,
}: {
  report: { observed_at: string; backend_version?: string; warnings?: string[] };
}) {
  const { t } = useTranslation("modelGateway");
  const { formatDateTime } = useTimeZoneFormats();
  return (
    <p className="text-xs text-muted-foreground">
      {t("external.observedAt", { time: formatDateTime(report.observed_at) })}
      {report.backend_version
        ? t("listSeparator") + t("external.backendVersion", { version: report.backend_version })
        : null}
      {report.warnings?.includes("version_mismatch") ? (
        <span className="text-destructive">
          {t("listSeparator")}
          {t("external.versionMismatch")}
        </span>
      ) : null}
    </p>
  );
}

function Rows({ rows }: { rows: [string, ReactNode][] }) {
  return (
    <dl className="grid grid-cols-1 gap-x-6 gap-y-2 sm:grid-cols-[max-content_1fr]">
      {rows.map(([label, value]) => (
        <div key={label} className="contents">
          <dt className="text-muted-foreground">{label}</dt>
          <dd className="min-w-0 tabular-nums">{value}</dd>
        </div>
      ))}
    </dl>
  );
}

function QuotaView({ result }: { result: ExternalQuota }) {
  const { t } = useTranslation("modelGateway");
  const { formatDateTime } = useTimeZoneFormats();
  const q = result.quota;
  if (!q) return null;
  if (q.scope === "accounts") {
    return (
      <div className="flex flex-col gap-2" data-testid="external-quota">
        <AccountQuotas accounts={q.accounts ?? []} truncated={q.accounts_truncated ?? false} />
        <Meta report={q} />
      </div>
    );
  }
  const unit = t(`external.units.${q.unit}`);
  const amount = (v?: string) => (v ? `${v} ${unit}` : "—");
  const rows: [string, ReactNode][] = [
    [t("external.quota.scope"), t(`external.quota.scopes.${q.scope}`)],
  ];
  if (q.unlimited) rows.push([t("external.quota.limit"), t("external.quota.unlimited")]);
  else rows.push([t("external.quota.limit"), amount(q.limit)]);
  rows.push([t("external.quota.used"), amount(q.used)]);
  if (!q.unlimited) rows.push([t("external.quota.remaining"), amount(q.remaining)]);
  if (q.key_status)
    rows.push([t("external.quota.keyStatus"), t(`external.keyStatus.${q.key_status}`)]);
  if (q.expires_at) rows.push([t("external.quota.expiresAt"), formatDateTime(q.expires_at)]);
  for (const w of q.windows ?? []) {
    rows.push([
      t("external.quota.window", { window: w.window }),
      t("external.quota.windowValue", { used: amount(w.used), limit: amount(w.limit) }),
    ]);
  }
  const w = result.user_quota;
  return (
    <div className="flex flex-col gap-2" data-testid="external-quota">
      <Rows rows={rows} />
      <Meta report={q} />
      {w ? (
        <div className="flex flex-col gap-2" data-testid="external-wallet">
          <p className="text-xs font-medium">{t("external.quota.wallet")}</p>
          <Rows
            rows={[
              [
                t("external.quota.remaining"),
                w.remaining ? `${w.remaining} ${t(`external.units.${w.unit}`)}` : "—",
              ],
              [
                t("external.quota.used"),
                w.used ? `${w.used} ${t(`external.units.${w.unit}`)}` : "—",
              ],
            ]}
          />
        </div>
      ) : result.user_quota_error_class ? (
        <p className="text-xs text-destructive" role="status">
          {t("external.quota.walletError", {
            reason: t(`external.classes.${result.user_quota_error_class}`),
          })}
        </p>
      ) : null}
    </div>
  );
}

function AccountQuotas({ accounts, truncated }: { accounts: AccountQuota[]; truncated: boolean }) {
  const { t } = useTranslation("modelGateway");
  const { scrollerRef, isVirtualized, virtualWindow } = useVirtualTableWindow(accounts, 52, 320);
  const renderedAccounts = virtualWindow
    ? accounts.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : accounts;
  const startOffset = virtualWindow?.startIndex ?? 0;
  const signals = (list: { name: string; value: string }[]) =>
    list.map((x) => `${x.name}=${x.value}`).join(t("listSeparator"));
  return (
    <div className="flex flex-col gap-2" data-testid="external-account-quotas">
      <p className="text-xs font-medium">{t("external.quota.accountsTitle")}</p>
      {accounts.length === 0 ? (
        <p className="text-muted-foreground">{t("external.quota.noAccounts")}</p>
      ) : (
        <Table
          containerRef={scrollerRef}
          containerClassName={isVirtualized ? "max-h-80 overflow-y-auto" : undefined}
          aria-label={t("external.quota.accountsTitle")}
          aria-rowcount={isVirtualized ? accounts.length + 1 : undefined}
        >
          <TableHeader
            className={isVirtualized ? "sticky top-0 z-10 bg-muted in-surface:bg-card" : undefined}
          >
            <TableRow aria-rowindex={isVirtualized ? 1 : undefined}>
              <TableHead>{t("external.quota.account")}</TableHead>
              <TableHead>{t("external.quota.provider")}</TableHead>
              <TableHead>{t("external.quota.signals")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {virtualWindow && virtualWindow.topSpacer > 0 ? (
              <tr aria-hidden="true" data-slot="table-spacer">
                <td
                  colSpan={3}
                  style={{ height: virtualWindow.topSpacer, padding: 0, border: 0 }}
                />
              </tr>
            ) : null}
            {renderedAccounts.map((a, i) => (
              <TableRow
                key={a.account_id}
                data-virtual-index={isVirtualized ? startOffset + i : undefined}
                aria-rowindex={isVirtualized ? startOffset + i + 2 : undefined}
              >
                <TableCell className="font-mono text-xs">{a.label || "—"}</TableCell>
                <TableCell>{a.provider || "—"}</TableCell>
                <TableCell className="font-mono text-xs break-all">
                  {signals(a.signals) || "—"}
                  {(a.models ?? []).map((m) => (
                    <span key={m.model} className="block">
                      {m.model}: {signals(m.signals)}
                    </span>
                  ))}
                </TableCell>
              </TableRow>
            ))}
            {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
              <tr aria-hidden="true" data-slot="table-spacer">
                <td
                  colSpan={3}
                  style={{ height: virtualWindow.bottomSpacer, padding: 0, border: 0 }}
                />
              </tr>
            ) : null}
          </TableBody>
        </Table>
      )}
      {truncated ? (
        <p className="text-xs text-muted-foreground">{t("external.quota.accountsTruncated")}</p>
      ) : null}
    </div>
  );
}

function costText(
  costs: BackendCost[] | undefined,
  unit: string,
  basis: (b: BackendCost["cost_basis"]) => string,
) {
  if (!costs?.length) return "—";
  return costs.map((c) => `${basis(c.cost_basis)} ${c.amount} ${unit}`).join(", ");
}

type UsageViewProps = {
  result: ExternalUsage;
  requestId: string;
  onFilter: (requestId: string) => void;
  reconcile: boolean;
};

function UsageView({ result, requestId, onFilter, reconcile }: UsageViewProps) {
  const { t } = useTranslation("modelGateway");
  const u = result.usage;
  if (!u) return null;
  const unit = t(`external.units.${u.unit}`);
  const tt = (b: BackendCost["cost_basis"]) => t(`external.costBasis.${b}`);
  return (
    <div className="flex flex-col gap-3" data-testid="external-usage">
      <Rows
        rows={u.totals.map((x) => [
          t(`external.usage.periods.${x.period}`),
          u.request_counts_only
            ? t("external.usage.requestCounts", {
                requests: formatNumber(x.requests),
                failed: formatNumber(x.failed_requests ?? 0),
              })
            : t("external.usage.figures", {
                requests: formatNumber(x.requests),
                tokens: formatNumber(x.total_tokens),
                cost: costText(x.costs, unit, tt),
              }),
        ])}
      />
      {u.request_counts_only ? (
        <p className="text-xs text-muted-foreground">{t("external.usage.requestCountsOnly")}</p>
      ) : u.models.length > 0 ? (
        <div className="flex flex-col gap-1">
          <p className="text-xs text-muted-foreground">
            {t("external.usage.models", { from: u.from, to: u.to })}
          </p>
          <Rows
            rows={u.models.map((m) => [
              m.model,
              t("external.usage.figures", {
                requests: formatNumber(m.requests),
                tokens: formatNumber(m.total_tokens),
                cost: costText(m.costs, unit, tt),
              }),
            ])}
          />
        </div>
      ) : (
        <p className="text-muted-foreground">{t("external.usage.noModels")}</p>
      )}
      {u.total_tokens_only ? (
        <p className="text-xs text-muted-foreground">{t("external.usage.totalTokensOnly")}</p>
      ) : null}
      {reconcile && u.requests ? (
        <RequestsView
          requests={u.requests}
          truncated={u.requests_truncated ?? false}
          unit={unit}
          requestId={requestId}
          onFilter={onFilter}
        />
      ) : null}
      {result.requests_error_class ? (
        <p className="text-xs text-destructive" role="status">
          {t("external.requests.error", {
            reason: t(`external.classes.${result.requests_error_class}`),
          })}
        </p>
      ) : null}
      <Meta report={u} />
    </div>
  );
}

type RequestsViewProps = {
  requests: UsageRequest[];
  truncated: boolean;
  unit: string;
  requestId: string;
  onFilter: (requestId: string) => void;
};

function RequestsView({ requests, truncated, unit, requestId, onFilter }: RequestsViewProps) {
  const { t } = useTranslation("modelGateway");
  const { formatDateTime } = useTimeZoneFormats();
  const [draft, setDraft] = useState(requestId);
  const { scrollerRef, isVirtualized, virtualWindow, resetScroll } = useVirtualTableWindow(
    requests,
    56,
    384,
  );
  const renderedRequests = virtualWindow
    ? requests.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : requests;
  const startOffset = virtualWindow?.startIndex ?? 0;
  return (
    <div className="flex flex-col gap-2" data-testid="external-requests">
      <p className="text-xs font-medium">{t("external.requests.title")}</p>
      <form
        className="flex flex-wrap items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          resetScroll();
          onFilter(draft.trim());
        }}
      >
        <Input
          className="w-72 font-mono text-xs"
          aria-label={t("external.requests.filter")}
          placeholder={t("external.requests.filterPlaceholder")}
          value={draft}
          maxLength={128}
          onChange={(e) => setDraft(e.target.value)}
        />
        <Button type="submit" variant="outline" size="sm">
          {t("external.requests.apply")}
        </Button>
        {requestId ? (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => {
              setDraft("");
              resetScroll();
              onFilter("");
            }}
          >
            {t("external.requests.clear")}
          </Button>
        ) : null}
      </form>
      {requests.length === 0 ? (
        <p className="text-muted-foreground">{t("external.requests.empty")}</p>
      ) : (
        <Table
          containerRef={scrollerRef}
          containerClassName={isVirtualized ? "max-h-96 overflow-y-auto" : undefined}
          aria-label={t("external.requests.title")}
          aria-rowcount={isVirtualized ? requests.length + 1 : undefined}
        >
          <TableHeader
            className={isVirtualized ? "sticky top-0 z-10 bg-muted in-surface:bg-card" : undefined}
          >
            <TableRow aria-rowindex={isVirtualized ? 1 : undefined}>
              <TableHead>{t("external.requests.time")}</TableHead>
              <TableHead>{t("external.requests.requestId")}</TableHead>
              <TableHead>{t("external.requests.model")}</TableHead>
              <TableHead>{t("external.requests.group")}</TableHead>
              <TableHead className="text-right">{t("external.requests.tokens")}</TableHead>
              <TableHead className="text-right">{t("external.requests.quota")}</TableHead>
              <TableHead className="text-right">{t("external.requests.useTime")}</TableHead>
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
            {renderedRequests.map((r, i) => (
              <TableRow
                key={r.request_id}
                data-virtual-index={isVirtualized ? startOffset + i : undefined}
                aria-rowindex={isVirtualized ? startOffset + i + 2 : undefined}
              >
                <TableCell className="whitespace-nowrap">{formatDateTime(r.created_at)}</TableCell>
                <TableCell className="font-mono text-xs">{r.request_id}</TableCell>
                <TableCell>{r.model || "—"}</TableCell>
                <TableCell>{r.group || "—"}</TableCell>
                <TableCell className="text-right tabular-nums">
                  {t("external.requests.tokenValue", {
                    input: formatNumber(r.prompt_tokens),
                    output: formatNumber(r.completion_tokens),
                  })}
                  {r.cache_read_tokens || r.cache_write_tokens ? (
                    <span className="block text-xs text-muted-foreground">
                      {t("external.requests.cache", {
                        read: formatNumber(r.cache_read_tokens ?? 0),
                        write: formatNumber(r.cache_write_tokens ?? 0),
                      })}
                    </span>
                  ) : null}
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {r.costs?.length
                    ? costText(r.costs, unit, (b) => t(`external.costBasis.${b}`))
                    : r.quota
                      ? `${r.quota} ${unit}`
                      : "—"}
                  {r.account_id ? (
                    <span className="block font-mono text-xs text-muted-foreground">
                      {t("external.requests.account", { id: r.account_id })}
                    </span>
                  ) : null}
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {r.duration_ms
                    ? t("external.requests.durationValue", { n: formatNumber(r.duration_ms) })
                    : t(
                        r.is_stream
                          ? "external.requests.useTimeStream"
                          : "external.requests.useTimeValue",
                        {
                          n: r.use_time_seconds,
                        },
                      )}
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
      {truncated ? (
        <p className="text-xs text-muted-foreground">{t("external.requests.truncated")}</p>
      ) : null}
    </div>
  );
}

function PricingView({ result }: { result: ExternalPricing }) {
  const { t } = useTranslation("modelGateway");
  const p = result.pricing;
  const models = p?.models ?? EMPTY_PRICING_MODELS;
  const { scrollerRef, isVirtualized, virtualWindow } = useVirtualTableWindow(models, 48, 320);
  if (!p) return null;
  const rows: [string, ReactNode][] = p.multipliers.map((m) => [
    m.group
      ? t("external.pricing.groupKind", { group: m.group })
      : t(`external.pricing.kinds.${m.kind}`),
    `× ${m.value}`,
  ]);
  if (p.peak_window) {
    rows.push([
      t("external.pricing.peakWindow"),
      `${p.peak_window.start}–${p.peak_window.end}${p.peak_window.timezone ? ` (${p.peak_window.timezone})` : ""}`,
    ]);
  }
  const renderedModels = virtualWindow
    ? models.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : models;
  const startOffset = virtualWindow?.startIndex ?? 0;
  return (
    <div className="flex flex-col gap-2" data-testid="external-pricing">
      {rows.length > 0 ? <Rows rows={rows} /> : null}
      {models.length > 0 ? (
        <Table
          containerRef={scrollerRef}
          containerClassName="max-h-80 overflow-y-auto"
          aria-label={t("external.pricing.models", { count: models.length })}
          aria-rowcount={isVirtualized ? models.length + 1 : undefined}
        >
          <TableHeader
            className={isVirtualized ? "sticky top-0 z-10 bg-muted in-surface:bg-card" : undefined}
          >
            <TableRow aria-rowindex={isVirtualized ? 1 : undefined}>
              <TableHead>{t("external.pricing.model")}</TableHead>
              <TableHead>{t("external.pricing.mode")}</TableHead>
              <TableHead>{t("external.pricing.params")}</TableHead>
              <TableHead>{t("external.pricing.groups")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {virtualWindow && virtualWindow.topSpacer > 0 ? (
              <tr aria-hidden="true" data-slot="table-spacer">
                <td
                  colSpan={4}
                  style={{ height: virtualWindow.topSpacer, padding: 0, border: 0 }}
                />
              </tr>
            ) : null}
            {renderedModels.map((m, i) => (
              <TableRow
                key={m.model}
                data-virtual-index={isVirtualized ? startOffset + i : undefined}
                aria-rowindex={isVirtualized ? startOffset + i + 2 : undefined}
              >
                <TableCell>{m.model}</TableCell>
                <TableCell>{t(`external.pricing.modes.${m.billing_mode}`)}</TableCell>
                <TableCell className="tabular-nums">
                  {formatPricingParams(m, p.billing_scope, t)}
                </TableCell>
                <TableCell>{m.groups?.join(t("listSeparator")) || "—"}</TableCell>
              </TableRow>
            ))}
            {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
              <tr aria-hidden="true" data-slot="table-spacer">
                <td
                  colSpan={4}
                  style={{ height: virtualWindow.bottomSpacer, padding: 0, border: 0 }}
                />
              </tr>
            ) : null}
          </TableBody>
        </Table>
      ) : null}
      {rows.length === 0 && models.length === 0 ? (
        <p className="text-xs text-muted-foreground">{t("external.pricing.empty")}</p>
      ) : null}
      {p.models_truncated ? (
        <p className="text-xs text-muted-foreground">{t("external.pricing.truncated")}</p>
      ) : null}
      <Meta report={p} />
    </div>
  );
}

function formatPricingParams(
  m: ModelPricing,
  billingScope: string | undefined,
  t: ReturnType<typeof useTranslation<"modelGateway">>["t"],
): string {
  if (m.billing_mode === "per_request") {
    return t("external.pricing.price", { price: m.model_price ?? "—" });
  }
  const primary =
    billingScope === "usd_per_million_tokens"
      ? t("external.pricing.usdPerMillionInput", { price: m.model_ratio ?? "—" })
      : t("external.pricing.ratio", { ratio: m.model_ratio ?? "—" });
  const parts = [primary];
  if (m.completion_ratio)
    parts.push(t("external.pricing.completion", { ratio: m.completion_ratio }));
  if (m.cache_ratio) parts.push(t("external.pricing.cache", { ratio: m.cache_ratio }));
  if (m.cache_write_ratio) {
    parts.push(t("external.pricing.cacheWrite", { ratio: m.cache_write_ratio }));
  }
  return parts.join(t("listSeparator"));
}

function RoutesView({ result }: { result: ExternalRoutes }) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const [visibleLimit, setVisibleLimit] = useState(ROUTES_MODELS_PAGE_SIZE);
  const r = result.routes;
  if (!r) return null;
  const visibleModels = r.models.length > visibleLimit ? r.models.slice(0, visibleLimit) : r.models;
  return (
    <div className="flex flex-col gap-2" data-testid="external-routes">
      {r.groups.length > 0 ? (
        <Rows
          rows={r.groups.map((g) => [
            g.name,
            [
              g.auto ? t("modelGateway:external.routes.auto") : g.ratio ? `× ${g.ratio}` : "—",
              g.platform
                ? t("modelGateway:external.routes.platform", { platform: g.platform })
                : null,
              g.status ? t("modelGateway:external.routes.status", { status: g.status }) : null,
            ]
              .filter(Boolean)
              .join(t("modelGateway:listSeparator")),
          ])}
        />
      ) : (
        <p className="text-muted-foreground">{t("modelGateway:external.routes.noGroups")}</p>
      )}
      <p className="text-xs text-muted-foreground">
        {t("modelGateway:external.routes.models", { count: r.models.length })}
      </p>
      {r.models.length > 0 ? (
        <div className="flex flex-col gap-2">
          <ul
            className="flex flex-wrap gap-1.5"
            aria-label={t("modelGateway:external.routes.modelsLabel")}
          >
            {visibleModels.map((m) => (
              <li key={m}>
                <Badge variant="outline" className="font-mono">
                  {m}
                </Badge>
              </li>
            ))}
          </ul>
          {r.models.length > visibleModels.length ? (
            <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
              <span>
                {t("common:table.showingOf", {
                  shown: visibleModels.length,
                  total: r.models.length,
                })}
              </span>
              <Button
                type="button"
                variant="outline"
                size="xs"
                onClick={() => setVisibleLimit((n) => n + ROUTES_MODELS_PAGE_SIZE)}
              >
                {t("common:actions.showMore")}
              </Button>
            </div>
          ) : null}
        </div>
      ) : (
        <p className="text-muted-foreground">{t("modelGateway:external.routes.noModels")}</p>
      )}
      {r.models_truncated ? (
        <p className="text-xs text-muted-foreground">
          {t("modelGateway:external.routes.truncated")}
        </p>
      ) : null}
      <Meta report={r} />
    </div>
  );
}
