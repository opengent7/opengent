import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { KeyRoundIcon } from "lucide-react";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { DataTable, type CursorPagination } from "~/components/DataTable";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import type { ModelVirtualKey } from "~/features/model-keys/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { cn } from "~/lib/utils";

function formatUsd(v: number): string {
  return v >= 100 ? v.toFixed(0) : v.toFixed(2);
}

function formatCompactTokens(v: number): string {
  if (v >= 1_000_000) return `${(v / 1_000_000).toFixed(1)}M`;
  if (v >= 1_000) return `${(v / 1_000).toFixed(1)}K`;
  return String(v);
}

function BudgetMeter({ used, limit, label }: { used: number; limit: number; label: string }) {
  const ratio = limit > 0 ? Math.min(1, used / limit) : 0;
  const pct = Math.round(ratio * 100);
  const barTone = ratio >= 0.95 ? "bg-destructive" : ratio >= 0.75 ? "bg-warning" : "bg-primary";
  return (
    <div className="flex flex-col gap-0.5">
      <span className="text-[11px] text-muted-foreground tabular-nums">{label}</span>
      <div className="h-1.5 w-28 overflow-hidden rounded-full bg-muted">
        <div
          className={cn("h-full rounded-full transition-all", barTone)}
          style={{ width: `${pct}%` }}
        />
      </div>
    </div>
  );
}

type ModelKeysTableProps = {
  tenant?: string;
  accountTenant?: string;
  data: ModelVirtualKey[] | undefined;
  isPending: boolean;
  error: unknown;
  onRetry: () => void;
  pagination: CursorPagination;
  showMember?: boolean;
  onEdit?: (key: ModelVirtualKey) => void;
  onRotate?: (key: ModelVirtualKey) => void;
  onRevoke: (key: ModelVirtualKey) => void;
  empty: { title: string; description: string; action?: ReactNode };
  toolbar?: ReactNode;
};

export function ModelKeysTable({
  tenant,
  accountTenant,
  data,
  isPending,
  error,
  onRetry,
  pagination,
  showMember = false,
  onEdit,
  onRotate,
  onRevoke,
  empty,
  toolbar,
}: ModelKeysTableProps) {
  const { t } = useTranslation(["modelKeys", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const columns: ColumnDef<ModelVirtualKey>[] = [
    {
      id: "name",
      header: t("modelKeys:fields.name"),
      cell: ({ row }) => row.original.name || t("modelKeys:unnamed"),
    },
    ...(showMember
      ? [
          {
            id: "member",
            header: t("modelKeys:fields.member"),
            meta: { label: t("modelKeys:fields.member") },
            cell: ({ row }) => (
              <div className="flex flex-col">
                <span>{row.original.user_name || row.original.user_id}</span>
                {row.original.user_email ? (
                  <span className="text-xs text-muted-foreground">{row.original.user_email}</span>
                ) : null}
              </div>
            ),
          } satisfies ColumnDef<ModelVirtualKey>,
        ]
      : []),
    {
      id: "project",
      header: t("modelKeys:fields.project"),
      meta: { label: t("modelKeys:fields.project") },
      cell: ({ row }) => row.original.project_name,
    },
    {
      id: "token",
      header: t("modelKeys:fields.token"),
      meta: { label: t("modelKeys:fields.token") },
      cell: ({ row }) => <span className="font-mono">ogvk.…{row.original.last4}</span>,
    },
    {
      id: "restrictions",
      header: t("modelKeys:fields.modelPatterns"),
      meta: { label: t("modelKeys:fields.modelPatterns") },
      cell: ({ row }) => {
        const k = row.original;
        const hasPatterns = k.model_patterns.length > 0;
        const hasGroups = k.route_group_ids.length > 0;
        const hasInstance = Boolean(k.instance_id);
        if (!hasPatterns && !hasGroups && !hasInstance) {
          return <span className="text-muted-foreground">{t("modelKeys:allModels")}</span>;
        }
        return (
          <div className="flex flex-col gap-1">
            {hasPatterns ? (
              <span className="font-mono text-xs">{k.model_patterns.join(", ")}</span>
            ) : (
              <span className="text-xs text-muted-foreground">{t("modelKeys:allModels")}</span>
            )}
            <div className="flex flex-wrap gap-1">
              {hasGroups ? (
                <Badge
                  variant="outline"
                  className="text-[10px] tabular-nums"
                  title={k.route_group_ids.join(", ")}
                >
                  {t("modelKeys:routeGroupCount", { count: k.route_group_ids.length })}
                </Badge>
              ) : null}
              {hasInstance ? (
                <Badge variant="secondary" className="font-mono text-[10px]" title={k.instance_id}>
                  {t("modelKeys:boundInstance", { id: k.instance_id!.slice(-6) })}
                </Badge>
              ) : null}
            </div>
          </div>
        );
      },
    },
    {
      id: "budget",
      header: t("modelKeys:fields.budget"),
      meta: { label: t("modelKeys:fields.budget") },
      cell: ({ row }) => {
        const k = row.original;
        const hasAny =
          k.budget_usd_daily !== undefined ||
          k.budget_usd_monthly !== undefined ||
          k.budget_tokens_daily !== undefined ||
          k.max_concurrency !== undefined;
        if (!hasAny) {
          return <span className="text-muted-foreground">{t("modelKeys:unlimited")}</span>;
        }
        return (
          <div className="flex flex-col gap-1">
            {k.budget_usd_daily !== undefined ? (
              <BudgetMeter
                used={k.usage_usd_daily ?? 0}
                limit={k.budget_usd_daily}
                label={t("modelKeys:dailyUsage", {
                  used: formatUsd(k.usage_usd_daily ?? 0),
                  limit: formatUsd(k.budget_usd_daily),
                })}
              />
            ) : null}
            {k.budget_usd_monthly !== undefined ? (
              <BudgetMeter
                used={k.usage_usd_monthly ?? 0}
                limit={k.budget_usd_monthly}
                label={t("modelKeys:monthlyUsage", {
                  used: formatUsd(k.usage_usd_monthly ?? 0),
                  limit: formatUsd(k.budget_usd_monthly),
                })}
              />
            ) : null}
            {k.budget_tokens_daily !== undefined ? (
              <BudgetMeter
                used={k.usage_tokens_daily ?? 0}
                limit={k.budget_tokens_daily}
                label={t("modelKeys:tokensDailyUsage", {
                  used: formatCompactTokens(k.usage_tokens_daily ?? 0),
                  limit: formatCompactTokens(k.budget_tokens_daily),
                })}
              />
            ) : null}
            {k.max_concurrency !== undefined ? (
              <Badge variant="outline" className="w-fit text-[10px] tabular-nums">
                {t("modelKeys:concurrencyCap", { max: k.max_concurrency })}
              </Badge>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "status",
      header: t("modelKeys:fields.status"),
      meta: { label: t("modelKeys:fields.status") },
      cell: ({ row }) => (
        <div className="flex flex-col gap-0.5">
          <StatusBadge kind="modelVirtualKey" status={row.original.status} />
          {row.original.revoked_reason ? (
            <span className="text-xs text-muted-foreground">
              {t(`modelKeys:revokedReasons.${row.original.revoked_reason}`)}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "expiresAt",
      header: t("modelKeys:fields.expiresAt"),
      meta: { label: t("modelKeys:fields.expiresAt") },
      cell: ({ row }) => (
        <span className="tabular-nums">{formatDateTime(row.original.expires_at)}</span>
      ),
    },
    {
      id: "lastUsed",
      header: t("modelKeys:fields.lastUsed"),
      meta: { label: t("modelKeys:fields.lastUsed") },
      cell: ({ row }) =>
        row.original.last_used_at ? (
          <span className="tabular-nums">{formatDateTime(row.original.last_used_at)}</span>
        ) : (
          t("modelKeys:neverUsed")
        ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      cell: ({ row }) => (
        <div className="flex justify-end gap-1">
          {tenant ? (
            <Button
              variant="ghost"
              size="sm"
              nativeButton={false}
              render={
                <Link
                  to="/t/$tenantSlug/usage"
                  params={{ tenantSlug: tenant }}
                  search={{
                    view: "llm",
                    llm_view: "requests",
                    llm_virtual_key: row.original.id,
                  }}
                />
              }
            >
              {t("modelKeys:viewRequests")}
            </Button>
          ) : accountTenant ? (
            <Button
              variant="ghost"
              size="sm"
              nativeButton={false}
              render={
                <Link
                  to="/account/llm-usage"
                  search={{
                    tenant: accountTenant,
                    virtual_key: row.original.id,
                  }}
                />
              }
            >
              {t("modelKeys:viewRequests")}
            </Button>
          ) : null}
          {row.original.status !== "revoked" ? (
            <>
              {onEdit ? (
                <Button variant="ghost" size="sm" onClick={() => onEdit(row.original)}>
                  {t("common:actions.edit")}
                </Button>
              ) : null}
              {onRotate &&
              (row.original.status === "active" || row.original.status === "expired") ? (
                <Button variant="ghost" size="sm" onClick={() => onRotate(row.original)}>
                  {t("modelKeys:rotate.action")}
                </Button>
              ) : null}
              <Button variant="ghost" size="sm" onClick={() => onRevoke(row.original)}>
                {t("modelKeys:revoke.action")}
              </Button>
            </>
          ) : null}
        </div>
      ),
    },
  ];
  return (
    <DataTable
      columns={columns}
      data={data}
      isPending={isPending}
      error={error}
      onRetry={onRetry}
      getRowId={(k) => k.id}
      pagination={pagination}
      toolbar={toolbar}
      empty={{ icon: KeyRoundIcon, ...empty }}
    />
  );
}
