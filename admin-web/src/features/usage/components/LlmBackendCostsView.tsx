import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ReceiptIcon, RotateCcwIcon, SearchIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { CopyButton } from "~/components/CopyButton";
import { DataTable } from "~/components/DataTable";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import type { TenantAccess } from "~/features/access/permissions";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { allGatewayProvidersQuery } from "~/features/model-gateway/api";
import { tenantQuery } from "~/features/tenants/api";
import { llmBackendCostsQuery } from "~/features/usage/api";
import { formatCurrency, formatRequestTime } from "~/features/usage/format";
import type { UsageSearch } from "~/features/usage/search";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useRowWindow } from "~/hooks/useRowWindow";
import { formatNumber } from "~/lib/format";

type BackendCost = components["schemas"]["LlmBackendCost"];
type BackendCostTotal = components["schemas"]["LlmBackendCostTotal"];
type Unit = BackendCost["unit"];

const DAY_MS = 86_400_000;
const RETENTION_DAYS = 30;
const ALL = "__all__";
const TOTALS_VIRTUAL_THRESHOLD = 50;
const TOTALS_ROW_HEIGHT = 44;
const TOTALS_VIEWPORT_HEIGHT = 360;
const EMPTY_TOTALS: readonly BackendCostTotal[] = [];

export function backendCostRange(from: string, to: string, now = new Date()) {
  const oldest = new Date(now.getTime() - (RETENTION_DAYS - 1) * DAY_MS).toISOString().slice(0, 10);
  const today = now.toISOString().slice(0, 10);
  const end = to > today ? today : to;
  const start = from < oldest ? oldest : from;
  if (start > end) {
    return { from: "", to: "", outOfRange: true, oldest, today } as const;
  }
  return { from: start, to: end, outOfRange: false, oldest, today } as const;
}

type LlmBackendCostsViewProps = {
  access: TenantAccess;
  from: string;
  to: string;
  search: UsageSearch;
  onSearch: (search: UsageSearch) => void;
};

export function LlmBackendCostsView({
  access,
  from,
  to,
  search,
  onSearch,
}: LlmBackendCostsViewProps) {
  const { t, i18n } = useTranslation(["llmUsage", "common"]);
  const locale = i18n.language;
  const range = backendCostRange(from, to);
  const tenantSlug = access.tenant.slug;
  const [providersOpenedFor, setProvidersOpenedFor] = useState<string | null>(null);
  const providersOpened = providersOpenedFor === tenantSlug;
  const tenant = useQuery(tenantQuery(tenantSlug));
  const recording = tenant.data?.security_policy.record_backend_cost === true;
  const providersQuery = useQuery({
    ...allGatewayProvidersQuery(tenantSlug),
    enabled: Boolean(tenantSlug) && (providersOpened || Boolean(search.bc_provider)),
    retry: false,
  });
  const costFilters = {
    from: range.from,
    to: range.to,
    ...(search.bc_provider ? { provider_id: search.bc_provider } : {}),
  };
  const costs = useQuery({
    ...llmBackendCostsQuery(access.tenant.id, costFilters, search.bc_cursor),
    enabled: !range.outOfRange,
  });
  const pagination = useCursorPage(
    search.bc_cursor,
    (cursor) => onSearch({ ...search, view: "llm", llm_view: "backend_costs", bc_cursor: cursor }),
    costs.data?.next_page_token,
    costs.isPlaceholderData,
    { list: "llm_backend_costs", tenant: access.tenant.id, ...costFilters },
  );
  const providerOptions = Array.from(
    new Map([
      ...(search.bc_provider ? [[search.bc_provider, search.bc_provider] as const] : []),
      ...(providersQuery.data ?? []).map((p) => [p.id, p.name] as const),
      ...(costs.data?.totals ?? []).map((row) => [row.provider_id, row.provider_name] as const),
    ]).entries(),
  ).map(([value, label]) => ({ value, label }));
  const showProviderFilter =
    Boolean(search.bc_provider) || providerOptions.length > 0 || !providersQuery.isSuccess;
  const dash = "—";
  const amount = (value: string | undefined, unit: Unit) => {
    if (value === undefined) return dash;
    return unit === "usd"
      ? formatCurrency(value, locale)
      : t("backendCosts.quotaPoints", { amount: formatNumber(Number(value), locale) });
  };
  const usd = (value: string | undefined) =>
    value === undefined ? dash : formatCurrency(value, locale);
  const right = (label: string) => ({ label, className: "text-right tabular-nums" });
  const columns: ColumnDef<BackendCost>[] = [
    {
      id: "time",
      header: t("backendCosts.columns.time"),
      meta: { label: t("backendCosts.columns.time"), className: "tabular-nums whitespace-nowrap" },
      cell: ({ row }) => formatRequestTime(row.original.started_at, locale, "UTC"),
    },
    {
      id: "provider",
      header: t("backendCosts.columns.provider"),
      meta: { label: t("backendCosts.columns.provider") },
      cell: ({ row }) => row.original.provider_name,
    },
    {
      id: "backend_request",
      header: t("backendCosts.columns.backendRequest"),
      meta: { label: t("backendCosts.columns.backendRequest") },
      cell: ({ row }) => (
        <div className="flex flex-col gap-0.5">
          <div className="flex items-center gap-1">
            <span
              className="max-w-44 truncate font-mono text-xs"
              title={row.original.backend_request_id}
            >
              {row.original.backend_request_id}
            </span>
            <CopyButton
              value={row.original.backend_request_id}
              label={t("backendCosts.columns.backendRequest")}
            />
          </div>
          <div className="flex items-center gap-1">
            <span
              className="max-w-44 truncate font-mono text-xs text-muted-foreground"
              title={row.original.request_id}
            >
              {row.original.request_id}
            </span>
            <CopyButton value={row.original.request_id} label={row.original.request_id} />
          </div>
        </div>
      ),
    },
    {
      id: "actual",
      header: t("backendCosts.columns.actual"),
      meta: right(t("backendCosts.columns.actual")),
      cell: ({ row }) => amount(row.original.actual_cost, row.original.unit),
    },
    {
      id: "standard",
      header: t("backendCosts.columns.standard"),
      meta: right(t("backendCosts.columns.standard")),
      cell: ({ row }) => usd(row.original.standard_cost),
    },
    {
      id: "actual_usd",
      header: t("backendCosts.columns.actualUSD"),
      meta: right(t("backendCosts.columns.actualUSD")),
      cell: ({ row }) => usd(row.original.actual_usd),
    },
    {
      id: "estimate",
      header: t("backendCosts.columns.estimate"),
      meta: right(t("backendCosts.columns.estimate")),
      cell: ({ row: { original: r } }) =>
        r.estimate_reversed && r.reversed_estimate_usd ? (
          <div className="flex flex-col items-end gap-0.5">
            <span className="text-muted-foreground line-through">
              {usd(r.reversed_estimate_usd)}
            </span>
            <Badge variant="outline">{t("backendCosts.reversed")}</Badge>
          </div>
        ) : (
          dash
        ),
    },
  ];

  const clamped = !range.outOfRange && (range.from !== from || range.to !== to);
  const totals = costs.data?.totals ?? EMPTY_TOTALS;
  const {
    range: totalsRange,
    ref: totalsScrollerRef,
    enabled: totalsVirtualEnabled,
  } = useRowWindow<HTMLDivElement>(
    totals.length,
    TOTALS_ROW_HEIGHT,
    TOTALS_VIEWPORT_HEIGHT,
    TOTALS_VIRTUAL_THRESHOLD,
  );
  const visibleTotals = totalsVirtualEnabled
    ? totals.slice(totalsRange.startIndex, totalsRange.endIndex)
    : totals;

  return (
    <div className="flex flex-col gap-4">
      {tenant.isSuccess && !recording ? (
        <p className="text-sm text-muted-foreground" data-testid="backend-costs-off">
          {t("backendCosts.off")}
        </p>
      ) : null}
      {range.outOfRange ? (
        <Alert data-testid="backend-costs-out-of-range">
          <AlertDescription>
            {t("backendCosts.rangeOutOfRetention", {
              days: RETENTION_DAYS,
              oldest: range.oldest,
              today: range.today,
            })}
          </AlertDescription>
        </Alert>
      ) : null}
      {clamped ? (
        <Alert>
          <AlertDescription>
            {t("backendCosts.rangeClamped", {
              days: RETENTION_DAYS,
              from: range.from,
              to: range.to,
            })}
          </AlertDescription>
        </Alert>
      ) : null}
      {range.outOfRange || costs.error ? null : (
        <Card size="sm">
          <CardHeader>
            <CardTitle>{t("backendCosts.totals")}</CardTitle>
          </CardHeader>
          <CardContent>
            {costs.isPending ? (
              <Skeleton className="h-16" aria-busy="true" />
            ) : totals.length === 0 ? (
              <p className="text-sm text-muted-foreground">{t("backendCosts.emptyTotals")}</p>
            ) : (
              <Table
                containerRef={totalsVirtualEnabled ? totalsScrollerRef : undefined}
                containerClassName={totalsVirtualEnabled ? "max-h-96 overflow-y-auto" : undefined}
                aria-rowcount={totalsVirtualEnabled ? totals.length + 1 : undefined}
              >
                <TableHeader
                  className={
                    totalsVirtualEnabled
                      ? "sticky top-0 z-10 bg-muted in-surface:bg-card"
                      : undefined
                  }
                >
                  <TableRow aria-rowindex={totalsVirtualEnabled ? 1 : undefined}>
                    <TableHead>{t("backendCosts.columns.provider")}</TableHead>
                    <TableHead>{t("backendCosts.columns.unit")}</TableHead>
                    <TableHead className="text-right">
                      {t("backendCosts.columns.records")}
                    </TableHead>
                    <TableHead className="text-right">{t("backendCosts.columns.actual")}</TableHead>
                    <TableHead className="text-right">
                      {t("backendCosts.columns.standard")}
                    </TableHead>
                    <TableHead className="text-right">
                      {t("backendCosts.columns.actualUSD")}
                    </TableHead>
                    <TableHead className="text-right">
                      {t("backendCosts.columns.estimate")}
                    </TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {totalsVirtualEnabled && totalsRange.topSpacer > 0 ? (
                    <tr aria-hidden="true" data-slot="table-spacer">
                      <td
                        colSpan={7}
                        style={{ height: totalsRange.topSpacer, padding: 0, border: 0 }}
                      />
                    </tr>
                  ) : null}
                  {visibleTotals.map((row: BackendCostTotal, idx) => (
                    <TableRow
                      key={`${row.provider_id}-${row.unit}`}
                      aria-rowindex={
                        totalsVirtualEnabled ? totalsRange.startIndex + idx + 2 : undefined
                      }
                      style={totalsVirtualEnabled ? { height: TOTALS_ROW_HEIGHT } : undefined}
                    >
                      <TableCell>{row.provider_name}</TableCell>
                      <TableCell>{t(`backendCosts.units.${row.unit}`)}</TableCell>
                      <TableCell className="text-right tabular-nums">
                        {formatNumber(row.record_count, locale)}
                      </TableCell>
                      <TableCell className="text-right tabular-nums">
                        {amount(row.actual_cost, row.unit)}
                      </TableCell>
                      <TableCell className="text-right tabular-nums">
                        {usd(row.standard_cost)}
                      </TableCell>
                      <TableCell className="text-right tabular-nums">
                        {usd(row.actual_usd)}
                      </TableCell>
                      <TableCell className="text-right tabular-nums text-muted-foreground">
                        {usd(row.reversed_estimate_usd)}
                      </TableCell>
                    </TableRow>
                  ))}
                  {totalsVirtualEnabled && totalsRange.bottomSpacer > 0 ? (
                    <tr aria-hidden="true" data-slot="table-spacer">
                      <td
                        colSpan={7}
                        style={{ height: totalsRange.bottomSpacer, padding: 0, border: 0 }}
                      />
                    </tr>
                  ) : null}
                </TableBody>
              </Table>
            )}
          </CardContent>
        </Card>
      )}
      {range.outOfRange ? null : (
        <DataTable
          columns={columns}
          data={costs.data?.items}
          isPending={costs.isPending}
          error={costs.error}
          onRetry={() => void costs.refetch()}
          getRowId={(row) => `${row.provider_id}-${row.backend_request_id}`}
          toolbar={
            showProviderFilter ? (
              <div className="flex flex-wrap items-center gap-2">
                <OptionSelect
                  className="h-8 w-auto min-w-32"
                  label={t("backendCosts.columns.provider")}
                  value={search.bc_provider ?? ALL}
                  options={[
                    { value: ALL, label: t("backendCosts.allProviders") },
                    ...providerOptions,
                  ]}
                  loading={providersQuery.isFetching}
                  onOpenChange={(open) => {
                    if (!open) return;
                    setProvidersOpenedFor(tenantSlug);
                    if (providersQuery.isError && !providersQuery.isFetching) {
                      void providersQuery.refetch({ cancelRefetch: false });
                    }
                  }}
                  onChange={(value) =>
                    onSearch({
                      ...search,
                      view: "llm",
                      llm_view: "backend_costs",
                      bc_provider: value === ALL ? undefined : value,
                      bc_cursor: undefined,
                    })
                  }
                />
                {search.bc_provider ? (
                  <Button
                    variant="ghost"
                    size="sm"
                    onClick={() =>
                      onSearch({
                        ...search,
                        view: "llm",
                        llm_view: "backend_costs",
                        bc_provider: undefined,
                        bc_cursor: undefined,
                      })
                    }
                  >
                    <RotateCcwIcon data-icon="inline-start" />
                    {t("common:actions.resetFilters")}
                  </Button>
                ) : null}
              </div>
            ) : undefined
          }
          empty={
            search.bc_provider
              ? {
                  icon: SearchIcon,
                  title: t("common:table.noMatch"),
                  description: t("common:table.noMatchDescription"),
                  action: (
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() =>
                        onSearch({
                          ...search,
                          view: "llm",
                          llm_view: "backend_costs",
                          bc_provider: undefined,
                          bc_cursor: undefined,
                        })
                      }
                    >
                      {t("common:actions.resetFilters")}
                    </Button>
                  ),
                }
              : {
                  icon: ReceiptIcon,
                  title: t("backendCosts.empty"),
                  description: recording
                    ? t("backendCosts.emptyDescription")
                    : t("backendCosts.off"),
                }
          }
          pagination={pagination}
        />
      )}
    </div>
  );
}
