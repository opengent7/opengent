import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { BotMessageSquareIcon, DownloadIcon } from "~/components/icons";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Button } from "~/components/ui/button";
import { Field, FieldError, FieldLabel, FieldTitle } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { isTenantAdmin, type TenantAccess } from "~/features/access/permissions";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { tenantProjectsQuery } from "~/features/tenants/api";
import {
  exportLlmUsageReport,
  llmUsageOverviewQuery,
  llmUsageReportQuery,
} from "~/features/usage/api";
import { LlmBackendCostsView } from "~/features/usage/components/LlmBackendCostsView";
import {
  estimatedUSD,
  HOURLY_MAX_DAYS,
  LlmOverviewSection,
  tokenTotal,
  UsageRangeToolbar,
} from "~/features/usage/components/LlmOverviewSection";
import { LlmRequestsTable } from "~/features/usage/components/LlmRequestsTable";
import {
  cacheHitRate,
  formatCurrency,
  formatDuration,
  formatPercent,
} from "~/features/usage/format";
import {
  defaultUsageRange,
  LLM_GROUP_BY,
  type LlmUsageFilters,
  usageRangeDays,
  type UsageSearch,
  validUsageRange,
} from "~/features/usage/search";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

type LlmMetrics = components["schemas"]["LlmUsageMetrics"];
type LlmRow = components["schemas"]["LlmUsageReportRow"];

const ALL = "__all__";

type LlmUsagePageProps = {
  access: TenantAccess;
  search: UsageSearch;
  onSearch: (search: UsageSearch) => void;
  tabs?: ReactNode;
};

export function LlmUsagePage({ access, search, onSearch, tabs }: LlmUsagePageProps) {
  const { t, i18n } = useTranslation("llmUsage");
  const locale = i18n.language;
  const { timeZone } = useTimeZoneFormats();
  const tz = search.tz ?? timeZone;
  const defaults = defaultUsageRange(tz);
  const filters: LlmUsageFilters = {
    from: search.from ?? defaults.from,
    to: search.to ?? defaults.to,
    tz,
    ...(search.project_id ? { project_id: search.project_id } : {}),
  };
  const { from, to } = filters;
  const groupBy = search.llm_group_by;
  const backendCostsVisible = isTenantAdmin(access);
  const llmView =
    search.llm_view === "backend_costs" && !backendCostsVisible ? "report" : search.llm_view;
  const valid = validUsageRange(from, to);
  const daysSpan = valid ? usageRangeDays(from, to) : 0;
  const hourlyAllowed = valid && daysSpan <= HOURLY_MAX_DAYS;
  const effectiveGranularity = search.llm_granularity === "hour" && hourlyAllowed ? "hour" : "day";
  const overviewFilters: LlmUsageFilters =
    effectiveGranularity === "hour" ? { ...filters, granularity: "hour" } : filters;

  useEffect(() => {
    if (search.from === undefined || search.to === undefined || search.tz === undefined) {
      onSearch({ ...search, from, to, tz });
    }
  }, [search, from, to, tz, onSearch]);

  const set = (patch: Partial<UsageSearch>) =>
    onSearch({
      ...search,
      from,
      to,
      tz,
      view: "llm",
      llm_cursor: undefined,
      req_cursor: undefined,
      bc_cursor: undefined,
      ...patch,
    });
  const queryClient = useQueryClient();
  const [openedProjectsTenant, setOpenedProjectsTenant] = useState<string | null>(null);
  const lastRetriedProjectsErrorRef = useRef(0);
  const projectFilterOpened = openedProjectsTenant === access.tenant.slug;
  const projectsEnabled =
    llmView !== "backend_costs" && (projectFilterOpened || Boolean(filters.project_id));
  const projects = useQuery({
    ...tenantProjectsQuery(access.tenant.slug),
    enabled: projectsEnabled,
  });
  const activateProjects = () => {
    if (llmView === "backend_costs") return;
    if (!projectsEnabled) {
      lastRetriedProjectsErrorRef.current = 0;
      setOpenedProjectsTenant(access.tenant.slug);
      return;
    }
    const state = queryClient.getQueryState(tenantProjectsQuery(access.tenant.slug).queryKey);
    if (
      state?.status === "error" &&
      state.fetchStatus !== "fetching" &&
      state.errorUpdateCount !== lastRetriedProjectsErrorRef.current
    ) {
      lastRetriedProjectsErrorRef.current = state.errorUpdateCount;
      void projects.refetch();
    }
  };
  const isAuditorOnly = access.tenantRole === "auditor" && !isTenantAdmin(access);
  const allProjects = isTenantAdmin(access) || access.tenantRole === "auditor";
  const auditorProjectsReport = useQuery({
    ...llmUsageReportQuery(access.tenant.id, { from, to, tz }, "project"),
    enabled: valid && isAuditorOnly && llmView !== "backend_costs",
  });
  const managedProjectIdSet = allProjects ? null : new Set(access.managedProjectIds);
  const projectOptionMap = new Map<string, string>();
  for (const p of projects.data ?? []) {
    if (managedProjectIdSet === null || managedProjectIdSet.has(p.id)) {
      projectOptionMap.set(p.id, p.name);
    }
  }
  if (isAuditorOnly) {
    for (const row of auditorProjectsReport.data?.items ?? []) {
      if (row.key && !projectOptionMap.has(row.key)) {
        projectOptionMap.set(row.key, row.label || row.key);
      }
    }
  }
  if (filters.project_id && !projectOptionMap.has(filters.project_id)) {
    projectOptionMap.set(filters.project_id, filters.project_id);
  }
  const visibleProjects = Array.from(projectOptionMap, ([id, name]) => ({ id, name }));
  const presetTz = llmView === "backend_costs" ? "UTC" : tz;
  const overview = useQuery({
    ...llmUsageOverviewQuery(access.tenant.id, overviewFilters),
    enabled: valid && llmView === "report",
  });
  const report = useQuery({
    ...llmUsageReportQuery(access.tenant.id, filters, groupBy, search.llm_cursor),
    enabled: valid && llmView === "report",
  });
  const pagination = useCursorPage(
    search.llm_cursor,
    (cursor) => onSearch({ ...search, from, to, tz, view: "llm", llm_cursor: cursor }),
    report.data?.next_page_token,
    report.isPlaceholderData,
    { list: "llm_report", tenant: access.tenant.id, groupBy, ...filters },
  );
  const download = useMutation({
    mutationFn: () => exportLlmUsageReport(access.tenant.id, filters, groupBy),
  });

  const reportCostVisible = report.data?.cost_visible === true;
  const showReasoningCol = (report.data?.items ?? []).some(
    (r) => (r.metrics.reasoning_tokens ?? 0) > 0,
  );
  const showSubscriptionCol =
    reportCostVisible &&
    (report.data?.items ?? []).some((r) => (r.cost?.subscription_request_count ?? 0) > 0);

  const number = (label: string, value: (m: LlmMetrics) => number, id: string) =>
    ({
      id,
      header: label,
      meta: { label, className: "text-right tabular-nums" },
      cell: ({ row }) => formatNumber(value(row.original.metrics), locale),
    }) satisfies ColumnDef<LlmRow>;
  const columns: ColumnDef<LlmRow>[] = [
    {
      id: "label",
      header: t(`groups.${groupBy}`),
      cell: ({ row: { original: row } }) => (
        <div className="flex flex-col gap-0.5">
          <span className="font-medium">{row.label || row.key || t("unassigned")}</span>
          {row.requested_model ? (
            <span className="text-xs text-muted-foreground">
              {t("models.requested")}: {row.requested_model}
              {row.served_model ? ` / ${t("models.served")}: ${row.served_model}` : ""}
            </span>
          ) : null}
          {row.key && row.key !== row.label ? (
            <span className="font-mono text-xs text-muted-foreground">{row.key}</span>
          ) : null}
        </div>
      ),
    },
    number(t("metrics.requests"), (m) => m.request_count, "requests"),
    number(t("metrics.failed"), (m) => m.failed_count, "failed"),
    number(t("metrics.attempts"), (m) => m.attempt_count ?? 0, "attempts"),
    number(t("metrics.tokens"), tokenTotal, "tokens"),
    number(t("metrics.inputTokens"), (m) => m.input_tokens, "input"),
    number(t("metrics.outputTokens"), (m) => m.output_tokens, "output"),
    {
      id: "cache_read",
      header: t("metrics.cacheReadTokens"),
      meta: { label: t("metrics.cacheReadTokens"), className: "text-right tabular-nums" },
      cell: ({ row: { original: r } }) => {
        const rate = cacheHitRate(
          r.metrics.input_tokens,
          r.metrics.cache_read_tokens,
          r.metrics.cache_write_tokens,
        );
        return (
          <div className="flex flex-col items-end">
            <span>{formatNumber(r.metrics.cache_read_tokens, locale)}</span>
            {rate !== null && r.metrics.cache_read_tokens > 0 ? (
              <span className="text-xs text-muted-foreground">{formatPercent(rate, locale)}</span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "cache_write",
      header: t("metrics.cacheWriteTokens"),
      meta: { label: t("metrics.cacheWriteTokens"), className: "text-right tabular-nums" },
      cell: ({ row: { original: r } }) => (
        <div className="flex flex-col items-end">
          <span>{formatNumber(r.metrics.cache_write_tokens, locale)}</span>
          {(r.metrics.cache_write_1h_tokens ?? 0) > 0 ? (
            <span className="text-xs text-muted-foreground">
              {t("metrics.cacheWrite1h", {
                tokens: formatNumber(r.metrics.cache_write_1h_tokens ?? 0, locale),
              })}
            </span>
          ) : null}
        </div>
      ),
    },
    ...(showReasoningCol
      ? [number(t("metrics.reasoningTokens"), (m) => m.reasoning_tokens ?? 0, "reasoning")]
      : []),
    {
      id: "avg_latency",
      header: t("metrics.avgLatency"),
      meta: { label: t("metrics.avgLatency"), className: "text-right tabular-nums" },
      cell: ({ row }) =>
        row.original.metrics.request_count > 0
          ? formatDuration(row.original.metrics.avg_latency_ms, locale)
          : "—",
    },
    ...(reportCostVisible
      ? [
          {
            id: "cost_usd",
            header: t("cost.estimated"),
            meta: { label: t("cost.estimated"), className: "text-right tabular-nums" },
            cell: ({ row }) => {
              const c = estimatedUSD(row.original.cost);
              return c ? formatCurrency(c.amount, locale) : "—";
            },
          } satisfies ColumnDef<LlmRow>,
        ]
      : []),
    ...(showSubscriptionCol
      ? [
          {
            id: "subscription",
            header: t("cost.subscription"),
            meta: { label: t("cost.subscription"), className: "text-right tabular-nums" },
            cell: ({ row }) =>
              formatNumber(row.original.cost?.subscription_request_count ?? 0, locale),
          } satisfies ColumnDef<LlmRow>,
        ]
      : []),
    ...(reportCostVisible
      ? [
          {
            id: "unpriced",
            header: t("cost.unpriced"),
            meta: { label: t("cost.unpriced"), className: "text-right tabular-nums" },
            cell: ({ row }) => formatNumber(row.original.cost?.unpriced_request_count ?? 0, locale),
          } satisfies ColumnDef<LlmRow>,
        ]
      : []),
  ];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("title")}
        actions={
          llmView === "report" ? (
            <Button disabled={!valid || download.isPending} onClick={() => download.mutate()}>
              <DownloadIcon data-icon="inline-start" />
              {download.isPending ? t("exporting") : t("export")}
            </Button>
          ) : null
        }
      />
      {tabs}
      <UsageRangeToolbar
        from={from}
        to={to}
        presetTz={presetTz}
        onRangeChange={set}
        showGranularity={llmView === "report"}
        effectiveGranularity={effectiveGranularity}
        hourlyAllowed={hourlyAllowed}
        onGranularityChange={(next) =>
          set({ llm_granularity: next === "day" ? undefined : "hour" })
        }
      />
      <div className="flex flex-col gap-2">
        <div
          className={
            llmView === "report"
              ? "grid gap-3 sm:grid-cols-2 lg:grid-cols-4"
              : llmView === "requests"
                ? "grid gap-3 sm:grid-cols-3"
                : "grid gap-3 sm:grid-cols-2"
          }
        >
          {llmView === "report" ? (
            <Field>
              <FieldTitle>{t("filters.groupBy")}</FieldTitle>
              <OptionSelect
                label={t("filters.groupBy")}
                value={groupBy}
                options={LLM_GROUP_BY.map((value) => ({ value, label: t(`groups.${value}`) }))}
                onChange={(value) => {
                  const group = LLM_GROUP_BY.find((g) => g === value);
                  if (group) set({ llm_group_by: group });
                }}
              />
            </Field>
          ) : null}
          <Field data-invalid={!valid}>
            <FieldLabel htmlFor="llm-usage-from">{t("filters.from")}</FieldLabel>
            <Input
              id="llm-usage-from"
              type="date"
              value={from}
              aria-invalid={!valid}
              aria-describedby={!valid ? "llm-usage-range-error" : undefined}
              onChange={(event) => set({ from: event.target.value })}
            />
          </Field>
          <Field data-invalid={!valid}>
            <FieldLabel htmlFor="llm-usage-to">{t("filters.to")}</FieldLabel>
            <Input
              id="llm-usage-to"
              type="date"
              value={to}
              aria-invalid={!valid}
              aria-describedby={!valid ? "llm-usage-range-error" : undefined}
              onChange={(event) => set({ to: event.target.value })}
            />
          </Field>
          {llmView === "backend_costs" ? null : (
            <Field>
              <FieldTitle>{t("filters.project")}</FieldTitle>
              <div
                onPointerDownCapture={activateProjects}
                onClickCapture={activateProjects}
                onFocusCapture={activateProjects}
                onKeyDownCapture={(e) => {
                  if (e.key === "Enter" || e.key === " " || e.key === "ArrowDown") {
                    activateProjects();
                  }
                }}
              >
                <OptionSelect
                  label={t("filters.project")}
                  value={filters.project_id ?? ALL}
                  searchable
                  loading={projectsEnabled && projects.isFetching}
                  onOpenChange={(open) => {
                    if (open) activateProjects();
                  }}
                  options={[
                    { value: ALL, label: allProjects ? t("allProjects") : t("managedProjects") },
                    ...visibleProjects.map((p) => ({ value: p.id, label: p.name })),
                  ]}
                  onChange={(value) => set({ project_id: value === ALL ? undefined : value })}
                />
              </div>
            </Field>
          )}
        </div>
        <p className="text-xs text-muted-foreground">
          {llmView === "backend_costs" ? t("backendCosts.timezone") : t("timezone", { tz })}
        </p>
      </div>
      {!valid ? <FieldError id="llm-usage-range-error">{t("invalidRange")}</FieldError> : null}
      {projectsEnabled && projects.error ? <ErrorAlert error={projects.error} /> : null}
      {download.error ? <ErrorAlert error={download.error} title={t("exportFailed")} /> : null}
      {valid && llmView === "requests" ? (
        <LlmRequestsTable access={access} filters={filters} search={search} onSearch={onSearch} />
      ) : null}
      {valid && llmView === "backend_costs" ? (
        <LlmBackendCostsView
          access={access}
          from={from}
          to={to}
          search={search}
          onSearch={onSearch}
        />
      ) : null}
      {valid && llmView === "report" ? (
        <>
          <LlmOverviewSection
            overview={overview.data}
            isPending={overview.isPending}
            error={overview.error}
            onRetry={() => void overview.refetch()}
            effectiveGranularity={effectiveGranularity}
            tz={tz}
            locale={locale}
            skeletonCount={3}
            showTenantBreakdown
          />
          <DataTable
            columns={columns}
            data={report.data?.items}
            isPending={report.isPending}
            error={report.error}
            onRetry={() => void report.refetch()}
            getRowId={(row) => row.key}
            pagination={pagination}
            empty={{
              icon: BotMessageSquareIcon,
              title: t("empty.title"),
              description: t("empty.description"),
            }}
          />
        </>
      ) : null}
    </div>
  );
}
