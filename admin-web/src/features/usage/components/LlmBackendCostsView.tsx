import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ReceiptIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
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
import type { TenantAccess } from "~/features/access/permissions";
import { tenantQuery } from "~/features/tenants/api";
import { llmBackendCostsQuery } from "~/features/usage/api";
import { formatCurrency, formatRequestTime } from "~/features/usage/format";
import type { UsageSearch } from "~/features/usage/search";
import { useCursorPage } from "~/hooks/useCursorPage";
import { formatNumber } from "~/lib/format";

type BackendCost = components["schemas"]["LlmBackendCost"];
type BackendCostTotal = components["schemas"]["LlmBackendCostTotal"];
type Unit = BackendCost["unit"];

const DAY_MS = 86_400_000;
/** 与服务端 domain.BackendCostMaxDays / ReconcileRetentionDays 一致：最多 30 天，起始日期不早于今天之前 29 天（UTC）。 */
const RETENTION_DAYS = 30;

/** 报表的日期与页面共用，但后端费用按 UTC 日期、只保留 30 天：起始日期早于保留期时从保留期起点开始。 */
export function backendCostRange(from: string, to: string, now = new Date()) {
  const oldest = new Date(now.getTime() - (RETENTION_DAYS - 1) * DAY_MS).toISOString().slice(0, 10);
  const today = now.toISOString().slice(0, 10);
  const end = to > today ? today : to;
  const start = from < oldest ? oldest : from;
  return { from: start > end ? end : start, to: end };
}

type LlmBackendCostsViewProps = {
  access: TenantAccess;
  from: string;
  to: string;
  search: UsageSearch;
  onSearch: (search: UsageSearch) => void;
};

/**
 * 外部后端上报的实际费用（第 202 项，只对租户管理员显示）：按连接与原始单位的合计，以及逐条记录（尝试开始时间倒序）。每条记录对应尝试的
 * 目录估算在这里标为已冲销，账本与成员、项目管理员看到的用量和费用不变。租户安全策略没有开启“记录后端实际费用”时说明如何开启。
 */
export function LlmBackendCostsView({
  access,
  from,
  to,
  search,
  onSearch,
}: LlmBackendCostsViewProps) {
  const { t, i18n } = useTranslation("llmUsage");
  const locale = i18n.language;
  const range = backendCostRange(from, to);
  const tenant = useQuery(tenantQuery(access.tenant.slug));
  const recording = tenant.data?.security_policy.record_backend_cost === true;
  const costs = useQuery(llmBackendCostsQuery(access.tenant.id, range, search.bc_cursor));
  const pagination = useCursorPage(
    search.bc_cursor,
    (cursor) => onSearch({ ...search, view: "llm", llm_view: "backend_costs", bc_cursor: cursor }),
    costs.data?.next_page_token,
    costs.isPlaceholderData,
    { list: "llm_backend_costs", tenant: access.tenant.id, ...range },
  );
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
          <span className="font-mono text-xs break-all">{row.original.backend_request_id}</span>
          <span className="font-mono text-xs text-muted-foreground">{row.original.request_id}</span>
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

  return (
    <div className="flex flex-col gap-4">
      <p className="text-sm text-muted-foreground">
        {t("backendCosts.description", { from: range.from, to: range.to })}
      </p>
      {tenant.isSuccess && !recording ? (
        <p className="text-sm text-muted-foreground" data-testid="backend-costs-off">
          {t("backendCosts.off")}
        </p>
      ) : null}
      {costs.error ? (
        <ErrorAlert error={costs.error} />
      ) : (
        <Card size="sm">
          <CardHeader>
            <CardTitle>{t("backendCosts.totals")}</CardTitle>
            <CardDescription>{t("backendCosts.totalsDescription")}</CardDescription>
          </CardHeader>
          <CardContent>
            {costs.isPending ? (
              <Skeleton className="h-16" aria-busy="true" />
            ) : costs.data.totals.length === 0 ? (
              <p className="text-sm text-muted-foreground">{t("backendCosts.emptyTotals")}</p>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow>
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
                  {costs.data.totals.map((row: BackendCostTotal) => (
                    <TableRow key={`${row.provider_id}-${row.unit}`}>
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
                </TableBody>
              </Table>
            )}
          </CardContent>
        </Card>
      )}
      <DataTable
        columns={columns}
        data={costs.data?.items}
        isPending={costs.isPending}
        error={costs.error}
        onRetry={() => void costs.refetch()}
        getRowId={(row) => `${row.provider_id}-${row.backend_request_id}`}
        empty={{
          icon: ReceiptIcon,
          title: t("backendCosts.empty"),
          description: recording ? t("backendCosts.emptyDescription") : t("backendCosts.off"),
        }}
        pagination={pagination}
      />
    </div>
  );
}
