import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ListIcon, SearchIcon, StethoscopeIcon, XIcon } from "~/components/icons";
import { memo, useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { can, isTenantAdmin, type TenantAccess } from "~/features/access/permissions";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { allGatewayProvidersQuery, allRouteGroupsQuery } from "~/features/model-gateway/api";
import { MemberFilterPicker } from "~/features/projects/components/MemberFilterPicker";
import { llmUsageRequestsQuery } from "~/features/usage/api";
import { AutoRefreshToggle } from "~/features/usage/components/AutoRefreshToggle";
import { RequestDiagnosticsDrawer } from "~/features/usage/components/RequestDiagnosticsDrawer";
import {
  cacheHitRate,
  formatCurrency,
  formatDuration,
  formatPercent,
  formatRequestTime,
  formatSpeed,
} from "~/features/usage/format";
import {
  LLM_ERROR_CLASSES,
  LLM_REQUEST_STATUSES,
  type LlmRequestFilters,
  type LlmUsageFilters,
  type UsageSearch,
} from "~/features/usage/search";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";
import { formatNumber } from "~/lib/format";

type LlmRequest = components["schemas"]["LlmUsageRequest"];
type LlmFailoverUsage = components["schemas"]["LlmFailoverUsage"];

const failoverTokens = (f: LlmFailoverUsage) =>
  (f.input_tokens ?? 0) +
  (f.output_tokens ?? 0) +
  (f.cache_read_tokens ?? 0) +
  (f.cache_write_tokens ?? 0);

const ALL = "__all__";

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

export function LlmRequestsTable({ access, filters, search, onSearch }: LlmRequestsTableProps) {
  const canDiagnose = can(access, "model_gateway.manage");
  const [inspecting, setInspecting] = useState<LlmRequest | null>(null);

  return (
    <div className="flex flex-col gap-2">
      <LlmRequestsTableContent
        access={access}
        filters={filters}
        search={search}
        onSearch={onSearch}
        canDiagnose={canDiagnose}
        onInspect={setInspecting}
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

type LlmRequestsTableContentProps = LlmRequestsTableProps & {
  canDiagnose: boolean;
  onInspect: (request: LlmRequest) => void;
};

const LlmRequestsTableContent = memo(function LlmRequestsTableContent({
  access,
  filters,
  search,
  onSearch,
  canDiagnose,
  onInspect,
}: LlmRequestsTableContentProps) {
  const { t, i18n } = useTranslation(["llmUsage", "status", "common"]);
  const locale = i18n.language;
  const canInspectRequest = (r: LlmRequest) => canDiagnose && r.protocol_path === "model_gateway";
  const requestFilters: LlmRequestFilters = {
    ...filters,
    ...(search.llm_user ? { user_id: search.llm_user } : {}),
    ...(search.llm_model ? { model: search.llm_model } : {}),
    ...(search.llm_status ? { status: search.llm_status } : {}),
    ...(search.llm_provider ? { provider_id: search.llm_provider } : {}),
    ...(search.llm_route_group ? { route_group_id: search.llm_route_group } : {}),
    ...(search.llm_virtual_key ? { virtual_key_id: search.llm_virtual_key } : {}),
    ...(search.llm_error_class ? { error_class: search.llm_error_class } : {}),
    ...(search.llm_retried ? { retried_only: true } : {}),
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
  const providersQuery = useQuery({
    ...allGatewayProvidersQuery(access.tenant.slug),
    enabled: canDiagnose,
    retry: false,
  });
  const routeGroupsQuery = useQuery({
    ...allRouteGroupsQuery(access.tenant.slug),
    enabled: canDiagnose,
    retry: false,
  });
  const requestsOptions = llmUsageRequestsQuery(
    access.tenant.id,
    requestFilters,
    search.req_cursor,
  );
  const requests = useQuery(requestsOptions);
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
      cell: ({ row: { original: r } }) => (
        <div className="flex flex-col items-start gap-0.5">
          <span>{app(r)}</span>
          {(r.web_search_requests ?? 0) > 0 ? (
            <Badge variant="outline" className="text-xs font-normal tabular-nums">
              {t("metrics.webSearchSub", {
                count: formatNumber(r.web_search_requests ?? 0, locale),
              })}
            </Badge>
          ) : null}
        </div>
      ),
    },
    {
      id: "model",
      header: t("requests.columns.model"),
      meta: { label: t("requests.columns.model") },
      cell: ({ row: { original: r } }) => {
        const model = r.requested_model ?? r.served_model;
        const routingLine = [r.provider_label, r.route_group_label].filter(Boolean).join(" / ");
        return (
          <div className="flex flex-col gap-0.5">
            <span className="font-mono text-xs">{model ?? dash}</span>
            {r.requested_model && r.served_model && r.served_model !== r.requested_model ? (
              <span className="font-mono text-xs text-muted-foreground">
                {t("requests.servedBy", { model: r.served_model })}
              </span>
            ) : null}
            {routingLine ? (
              <span className="max-w-44 truncate text-xs text-muted-foreground" title={routingLine}>
                {routingLine}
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
      cell: ({ row: { original: r } }) => (
        <div className="flex flex-col items-end">
          <span>{num(r.output_tokens)}</span>
          {(r.reasoning_tokens ?? 0) > 0 ? (
            <span className="text-xs text-muted-foreground">
              {t("metrics.reasoningSub", {
                tokens: formatNumber(r.reasoning_tokens ?? 0, locale),
              })}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "cache_read",
      header: t("requests.columns.cacheRead"),
      meta: right(t("requests.columns.cacheRead")),
      cell: ({ row: { original: r } }) => {
        const rate = cacheHitRate(r.input_tokens, r.cache_read_tokens, r.cache_write_tokens);
        return (
          <div className="flex flex-col items-end">
            <span>{num(r.cache_read_tokens)}</span>
            {rate !== null && (r.cache_read_tokens ?? 0) > 0 ? (
              <span className="text-xs text-muted-foreground">{formatPercent(rate, locale)}</span>
            ) : null}
            {(r.cache_write_tokens ?? 0) > 0 ? (
              <span className="text-xs text-muted-foreground">
                {t("metrics.cacheWriteSub", {
                  tokens: formatNumber(r.cache_write_tokens ?? 0, locale),
                })}
              </span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "cost",
      header: t("requests.columns.cost"),
      meta: right(t("requests.columns.cost")),
      cell: ({ row: { original: r } }) => {
        const failover = r.failover_usage?.cost_usd;
        const isSubscription = r.cost_status === "subscription";
        return (
          <div className="flex flex-col items-end gap-0.5">
            {isSubscription ? (
              <Badge variant="secondary" className="text-xs font-normal">
                {t("cost.subscriptionBadge")}
              </Badge>
            ) : (
              <span>{r.cost_usd ? formatCurrency(r.cost_usd, locale) : dash}</span>
            )}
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
              {t(`requests.errorClasses.${r.error_class}`)} / {r.status_code}
            </span>
          ) : null}
          {(r.attempt_count ?? 0) > 1 ? (
            <span className="text-xs text-muted-foreground tabular-nums">
              {t("requests.attempts", { count: r.attempt_count })}
              {r.failover_usage && r.failover_usage.usage_reported_count > 0
                ? ` / ${t("requests.failoverTokens", { tokens: formatNumber(failoverTokens(r.failover_usage), locale) })}`
                : ""}
            </span>
          ) : null}
          {canInspectRequest(r) ? (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="mt-0.5 h-6 px-1.5 text-xs"
              onClick={() => onInspect(r)}
            >
              <StethoscopeIcon data-icon="inline-start" />
              {t("requests.diagnostics.trigger")}
            </Button>
          ) : null}
        </div>
      ),
    },
  ];

  const modelInput = useSyncedDebouncedFilter(search.llm_model, (llm_model) => set({ llm_model }));
  const hasFilters = Boolean(
    search.llm_user ||
    search.llm_model ||
    search.llm_status ||
    search.llm_provider ||
    search.llm_route_group ||
    search.llm_virtual_key ||
    search.llm_error_class ||
    search.llm_retried,
  );
  const resetFilters = () => {
    modelInput.clear();
    set({
      llm_user: undefined,
      llm_model: undefined,
      llm_status: undefined,
      llm_provider: undefined,
      llm_route_group: undefined,
      llm_virtual_key: undefined,
      llm_error_class: undefined,
      llm_retried: undefined,
    });
  };
  const showProviderSelect = canDiagnose && (providersQuery.data?.length ?? 0) > 0;
  const showRouteGroupSelect = canDiagnose && (routeGroupsQuery.data?.length ?? 0) > 0;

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
          value={modelInput.text}
          onChange={(event) => modelInput.onChange(event.target.value)}
        />
        <InputGroupAddon>
          <SearchIcon />
        </InputGroupAddon>
        {modelInput.text ? (
          <InputGroupAddon align="inline-end">
            <InputGroupButton
              aria-label={t("common:actions.clear")}
              onClick={() => modelInput.clear()}
            >
              <XIcon />
            </InputGroupButton>
          </InputGroupAddon>
        ) : null}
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
      <OptionSelect
        className="w-40"
        label={t("requests.filters.errorClass")}
        value={search.llm_error_class ?? ALL}
        options={[
          { value: ALL, label: t("requests.filters.allErrorClasses") },
          ...LLM_ERROR_CLASSES.map((value) => ({
            value,
            label: t(`requests.errorClasses.${value}`),
          })),
        ]}
        onChange={(value) => {
          const errorClass = LLM_ERROR_CLASSES.find((e) => e === value);
          set({ llm_error_class: errorClass });
        }}
      />
      {showProviderSelect ? (
        <OptionSelect
          className="w-44"
          label={t("requests.filters.provider")}
          value={search.llm_provider ?? ALL}
          options={[
            { value: ALL, label: t("requests.filters.allProviders") },
            ...(providersQuery.data ?? []).map((p) => ({ value: p.id, label: p.name })),
          ]}
          onChange={(value) => set({ llm_provider: value === ALL ? undefined : value })}
        />
      ) : null}
      {showRouteGroupSelect ? (
        <OptionSelect
          className="w-44"
          label={t("requests.filters.routeGroup")}
          value={search.llm_route_group ?? ALL}
          options={[
            { value: ALL, label: t("requests.filters.allRouteGroups") },
            ...(routeGroupsQuery.data ?? []).map((g) => ({ value: g.id, label: g.name })),
          ]}
          onChange={(value) => set({ llm_route_group: value === ALL ? undefined : value })}
        />
      ) : null}
      <Button
        type="button"
        variant={search.llm_retried ? "secondary" : "outline"}
        size="sm"
        onClick={() => set({ llm_retried: search.llm_retried ? undefined : true })}
      >
        {t("requests.filters.retriedOnly")}
      </Button>
      <AutoRefreshToggle
        queryKey={requestsOptions.queryKey}
        label={t("requests.filters.autoRefresh")}
      />
      {search.llm_virtual_key ? (
        <Badge variant="secondary" className="gap-1 font-mono text-xs">
          <span>{t("requests.diagnostics.virtualKey", { id: search.llm_virtual_key })}</span>
          <button
            type="button"
            aria-label={`${t("common:actions.clear")} ${t("requests.diagnostics.virtualKey", { id: search.llm_virtual_key })}`}
            className="rounded-xs hover:text-destructive focus-visible:ring-2 focus-visible:ring-ring"
            onClick={() => set({ llm_virtual_key: undefined })}
          >
            <XIcon className="size-3" />
          </button>
        </Badge>
      ) : null}
      {search.llm_provider && !showProviderSelect ? (
        <Badge variant="secondary" className="gap-1 font-mono text-xs">
          <span>{search.llm_provider}</span>
          <button
            type="button"
            aria-label={`${t("common:actions.clear")} ${search.llm_provider}`}
            className="rounded-xs hover:text-destructive focus-visible:ring-2 focus-visible:ring-ring"
            onClick={() => set({ llm_provider: undefined })}
          >
            <XIcon className="size-3" />
          </button>
        </Badge>
      ) : null}
      {search.llm_route_group && !showRouteGroupSelect ? (
        <Badge variant="secondary" className="gap-1 font-mono text-xs">
          <span>{search.llm_route_group}</span>
          <button
            type="button"
            aria-label={`${t("common:actions.clear")} ${search.llm_route_group}`}
            className="rounded-xs hover:text-destructive focus-visible:ring-2 focus-visible:ring-ring"
            onClick={() => set({ llm_route_group: undefined })}
          >
            <XIcon className="size-3" />
          </button>
        </Badge>
      ) : null}
      {hasFilters ? (
        <Button type="button" variant="ghost" size="sm" onClick={resetFilters}>
          {t("common:actions.resetFilters")}
        </Button>
      ) : null}
    </div>
  );

  return (
    <DataTable
      columns={columns}
      data={requests.data?.items}
      isPending={requests.isPending}
      isRefreshing={requests.isFetching && requests.isPlaceholderData}
      error={requests.error}
      onRetry={() => void requests.refetch()}
      getRowId={(row) => row.request_id}
      onRowClick={canDiagnose ? onInspect : undefined}
      isRowClickable={canDiagnose ? canInspectRequest : undefined}
      pagination={pagination}
      toolbar={toolbar}
      empty={{
        icon: ListIcon,
        title: t("requests.empty.title"),
        description: t("requests.empty.description"),
      }}
    />
  );
});
