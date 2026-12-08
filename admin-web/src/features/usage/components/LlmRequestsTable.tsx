import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ListIcon, SearchIcon, StethoscopeIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { InputGroup, InputGroupAddon, InputGroupInput } from "~/components/ui/input-group";
import { can, isTenantAdmin, type TenantAccess } from "~/features/access/permissions";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { MemberFilterPicker } from "~/features/projects/components/MemberFilterPicker";
import { llmUsageRequestsQuery } from "~/features/usage/api";
import { RequestDiagnosticsDrawer } from "~/features/usage/components/RequestDiagnosticsDrawer";
import {
  formatCurrency,
  formatDuration,
  formatRequestTime,
  formatSpeed,
} from "~/features/usage/format";
import {
  LLM_REQUEST_STATUSES,
  type LlmRequestFilters,
  type LlmUsageFilters,
  type UsageSearch,
} from "~/features/usage/search";
import { useCursorPage } from "~/hooks/useCursorPage";
import { formatNumber } from "~/lib/format";

type LlmRequest = components["schemas"]["LlmUsageRequest"];
type LlmFailoverUsage = components["schemas"]["LlmFailoverUsage"];

const failoverTokens = (f: LlmFailoverUsage) =>
  (f.input_tokens ?? 0) +
  (f.output_tokens ?? 0) +
  (f.cache_read_tokens ?? 0) +
  (f.cache_write_tokens ?? 0);

const ALL = "__all__";

/** 将 "Name <email>" 精简为姓名展示，完整值放入 title 悬停查看，避免在 1200px 视口挤出状态与排障列。 */
function formatMemberDisplayName(label: string): string {
  const m = /^(.+?)\s*<[^>]+>$/.exec(label.trim());
  return m?.[1]?.trim() || label;
}

type LlmRequestsTableProps = {
  access: TenantAccess;
  filters: LlmUsageFilters;
  search: UsageSearch;
  onSearch: (search: UsageSearch) => void;
};

/** Token、费用、速度与首字缺失时显示 "—"，不按 0 处理。 */
export function LlmRequestsTable({ access, filters, search, onSearch }: LlmRequestsTableProps) {
  const { t, i18n } = useTranslation(["llmUsage", "status"]);
  const locale = i18n.language;
  const canDiagnose = can(access, "model_gateway.manage");
  const [inspecting, setInspecting] = useState<LlmRequest | null>(null);
  const requestFilters: LlmRequestFilters = {
    ...filters,
    ...(search.llm_user ? { user_id: search.llm_user } : {}),
    ...(search.llm_model ? { model: search.llm_model } : {}),
    ...(search.llm_status ? { status: search.llm_status } : {}),
  };
  const set = (patch: Partial<UsageSearch>) =>
    onSearch({
      ...search,
      ...filters,
      view: "llm",
      llm_view: "requests",
      req_cursor: undefined,
      ...patch,
    });
  const memberFilter = isTenantAdmin(access) || access.tenantRole === "auditor";
  const requests = useQuery(
    llmUsageRequestsQuery(access.tenant.id, requestFilters, search.req_cursor),
  );
  const pagination = useCursorPage(
    search.req_cursor,
    (cursor) =>
      onSearch({ ...search, ...filters, view: "llm", llm_view: "requests", req_cursor: cursor }),
    requests.data?.next_page_token,
    requests.isPlaceholderData,
    { list: "llm_requests", tenant: access.tenant.id, ...requestFilters },
  );

  const dash = "—";
  const num = (v: number | undefined) => (v === undefined ? dash : formatNumber(v, locale));
  const right = (label: string) => ({ label, className: "text-right tabular-nums" });
  const app = (r: LlmRequest) => {
    if (r.app) return t(`requests.apps.${r.app}`);
    if (r.client_protocol) return t(`requests.protocols.${r.client_protocol}`);
    return t(`requests.paths.${r.protocol_path}`);
  };
  const columns: ColumnDef<LlmRequest>[] = [
    {
      id: "project",
      header: t("requests.columns.project"),
      meta: { label: t("requests.columns.project") },
      cell: ({ row }) => (
        <span className="block max-w-32 truncate" title={row.original.project_label}>
          {row.original.project_label}
        </span>
      ),
    },
    {
      id: "member",
      header: t("requests.columns.member"),
      meta: { label: t("requests.columns.member") },
      cell: ({ row }) => {
        const display = formatMemberDisplayName(row.original.member_label);
        return (
          <span className="block max-w-40 truncate" title={row.original.member_label}>
            {display}
          </span>
        );
      },
    },
    {
      id: "time",
      header: t("requests.columns.time"),
      meta: { label: t("requests.columns.time"), className: "tabular-nums whitespace-nowrap" },
      cell: ({ row }) => formatRequestTime(row.original.occurred_at, locale, filters.tz),
    },
    {
      id: "app",
      header: t("requests.columns.app"),
      meta: { label: t("requests.columns.app") },
      cell: ({ row }) => app(row.original),
    },
    {
      id: "model",
      header: t("requests.columns.model"),
      meta: { label: t("requests.columns.model") },
      cell: ({ row: { original: r } }) => {
        const model = r.requested_model ?? r.served_model;
        return (
          <div className="flex flex-col gap-0.5">
            <span className="font-mono text-xs">{model ?? dash}</span>
            {r.requested_model && r.served_model && r.served_model !== r.requested_model ? (
              <span className="font-mono text-xs text-muted-foreground">
                {t("requests.servedBy", { model: r.served_model })}
              </span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "input",
      header: t("requests.columns.input"),
      meta: right(t("requests.columns.input")),
      cell: ({ row }) => num(row.original.input_tokens),
    },
    {
      id: "output",
      header: t("requests.columns.output"),
      meta: right(t("requests.columns.output")),
      cell: ({ row }) => num(row.original.output_tokens),
    },
    {
      id: "cache_read",
      header: t("requests.columns.cacheRead"),
      meta: right(t("requests.columns.cacheRead")),
      cell: ({ row }) => num(row.original.cache_read_tokens),
    },
    {
      id: "cost",
      header: t("requests.columns.cost"),
      meta: right(t("requests.columns.cost")),
      cell: ({ row: { original: r } }) => {
        const failover = r.failover_usage?.cost_usd;
        return (
          <div className="flex flex-col items-end gap-0.5">
            <span>{r.cost_usd ? formatCurrency(r.cost_usd, locale) : dash}</span>
            {failover ? (
              <span className="text-xs text-muted-foreground">
                {t("requests.failoverCost", { amount: formatCurrency(failover, locale) })}
              </span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "speed",
      header: t("requests.columns.speed"),
      meta: right(t("requests.columns.speed")),
      cell: ({ row }) =>
        row.original.tokens_per_second === undefined
          ? dash
          : formatSpeed(row.original.tokens_per_second, locale),
    },
    {
      id: "first_byte",
      header: t("requests.columns.firstByte"),
      meta: right(t("requests.columns.firstByte")),
      cell: ({ row }) =>
        row.original.first_byte_ms === undefined
          ? dash
          : formatDuration(row.original.first_byte_ms, locale),
    },
    {
      id: "latency",
      header: t("requests.columns.latency"),
      meta: right(t("requests.columns.latency")),
      cell: ({ row }) => formatDuration(row.original.latency_ms, locale),
    },
    {
      id: "status",
      header: t("requests.columns.status"),
      meta: { label: t("requests.columns.status") },
      cell: ({ row: { original: r } }) => (
        <div className="flex flex-col items-start gap-0.5">
          <StatusBadge kind="llmRequest" status={r.status} />
          {r.error_class !== "none" ? (
            <span className="text-xs text-muted-foreground tabular-nums">
              {t(`requests.errorClasses.${r.error_class}`)} · {r.status_code}
            </span>
          ) : null}
          {(r.attempt_count ?? 0) > 1 ? (
            <span className="text-xs text-muted-foreground tabular-nums">
              {t("requests.attempts", { count: r.attempt_count })}
              {r.failover_usage && r.failover_usage.usage_reported_count > 0
                ? ` · ${t("requests.failoverTokens", { tokens: formatNumber(failoverTokens(r.failover_usage), locale) })}`
                : ""}
            </span>
          ) : null}
          {canDiagnose && r.protocol_path === "model_gateway" ? (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="mt-0.5 h-6 px-1.5 text-xs"
              onClick={() => setInspecting(r)}
            >
              <StethoscopeIcon data-icon="inline-start" />
              {t("requests.diagnostics.trigger")}
            </Button>
          ) : null}
        </div>
      ),
    },
  ];

  const toolbar = (
    <div className="flex flex-wrap items-center gap-2">
      {memberFilter ? (
        <MemberFilterPicker
          tenant={access.tenant.slug}
          label={t("requests.filters.member")}
          allLabel={t("requests.filters.allMembers")}
          value={search.llm_user}
          onChange={(llm_user) => set({ llm_user })}
        />
      ) : null}
      <InputGroup className="w-56">
        <InputGroupInput
          aria-label={t("requests.filters.model")}
          placeholder={t("requests.filters.modelPlaceholder")}
          value={search.llm_model ?? ""}
          onChange={(event) => set({ llm_model: event.target.value.trim() || undefined })}
        />
        <InputGroupAddon>
          <SearchIcon />
        </InputGroupAddon>
      </InputGroup>
      <OptionSelect
        className="w-40"
        label={t("requests.filters.status")}
        value={search.llm_status ?? ALL}
        options={[
          { value: ALL, label: t("requests.filters.allStatuses") },
          ...LLM_REQUEST_STATUSES.map((value) => ({
            value,
            label: t(`status:llmRequest.${value}`),
          })),
        ]}
        onChange={(value) => {
          const status = LLM_REQUEST_STATUSES.find((s) => s === value);
          set({ llm_status: status });
        }}
      />
    </div>
  );

  return (
    <div className="flex flex-col gap-2">
      <DataTable
        columns={columns}
        data={requests.data?.items}
        isPending={requests.isPending}
        error={requests.error}
        onRetry={() => void requests.refetch()}
        getRowId={(row) => row.request_id}
        pagination={pagination}
        toolbar={toolbar}
        empty={{
          icon: ListIcon,
          title: t("requests.empty.title"),
          description: t("requests.empty.description"),
        }}
      />
      {canDiagnose ? (
        <RequestDiagnosticsDrawer
          tenantId={access.tenant.id}
          tenantSlug={access.tenant.slug}
          request={inspecting}
          onClose={() => setInspecting(null)}
        />
      ) : null}
    </div>
  );
}
