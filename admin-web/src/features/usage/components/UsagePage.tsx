import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ChartNoAxesCombinedIcon, DownloadIcon } from "~/components/icons";
import { type ComponentProps, type ReactNode, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyChunkBoundary, type LazyChunkLoader } from "~/components/LazyChunkBoundary";
import { PageHeader } from "~/components/PageHeader";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader } from "~/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel, FieldTitle } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { can, type TenantAccess, isTenantAdmin } from "~/features/access/permissions";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { exportUsageReport, usageReportQuery } from "~/features/usage/api";
import { usageDisplayMetrics } from "~/features/usage/format";
import {
  defaultUsageRange,
  GROUP_BY,
  type UsageFilters,
  type UsageSearch,
  validUsageRange,
} from "~/features/usage/search";
import type { LlmUsagePage } from "~/features/usage/components/LlmUsagePage";
import { type UnifiedUsageTab, UsageTabs } from "~/features/usage/components/UsageTabs";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

type UsageRow = components["schemas"]["UsageReportRow"];
type UsagePageProps = {
  access: TenantAccess;
  search: UsageSearch;
  onSearch: (search: UsageSearch) => void;
};

const ALL = "__all__";
const METRICS = [
  "running",
  "vcpu",
  "memory",
  "storage",
  "snapshots",
  "wakes",
  "imageBuild",
  "imageStorage",
] as const;
const IMAGE_METRICS = ["imageBuild", "imageStorage"] as const;

const loadLlmUsagePage: LazyChunkLoader<ComponentProps<typeof LlmUsagePage>> = () =>
  import("~/features/usage/components/LlmUsagePage").then((m) => ({
    default: m.LlmUsagePage,
  }));

export function UsagePage({ access, search, onSearch }: UsagePageProps) {
  const { t } = useTranslation("usage");
  const canResources = can(access, "resource_usage.view");
  const canBackendCosts = isTenantAdmin(access);
  const view = canResources ? search.view : "llm";
  const llmView =
    search.llm_view === "backend_costs" && !canBackendCosts ? "report" : search.llm_view;
  const activeTab: UnifiedUsageTab =
    view === "resources"
      ? "resources"
      : llmView === "requests"
        ? "llm_requests"
        : llmView === "backend_costs"
          ? "llm_backend_costs"
          : "llm_report";

  const handleSelectTab = (next: UnifiedUsageTab) => {
    if (next === "resources") {
      onSearch({ ...search, view: "resources", cursor: undefined });
      return;
    }
    const nextLlmView =
      next === "llm_requests"
        ? "requests"
        : next === "llm_backend_costs"
          ? "backend_costs"
          : "report";
    onSearch({
      ...search,
      view: "llm",
      llm_view: nextLlmView,
      llm_cursor: undefined,
      req_cursor: undefined,
      bc_cursor: undefined,
    });
  };

  const tabs = (
    <UsageTabs
      activeTab={activeTab}
      canResources={canResources}
      canBackendCosts={canBackendCosts}
      onSelect={handleSelectTab}
    />
  );
  return view === "llm" ? (
    <LazyChunkBoundary
      load={loadLlmUsagePage}
      componentProps={{
        access,
        search: canResources ? search : { ...search, view: "llm" },
        onSearch,
        tabs,
      }}
      fallback={
        <div className="flex flex-col gap-6">
          <PageHeader title={t("title")} />
          {tabs}
          <Skeleton className="h-64 w-full" />
        </div>
      }
      renderError={(error, retry) => (
        <div className="flex flex-col gap-6">
          <PageHeader title={t("title")} />
          {tabs}
          <ErrorAlert error={error} onRetry={retry} />
        </div>
      )}
    />
  ) : (
    <ResourceUsagePage access={access} search={search} onSearch={onSearch} tabs={tabs} />
  );
}

function ResourceUsagePage({
  access,
  search,
  onSearch,
  tabs,
}: UsagePageProps & { tabs: ReactNode }) {
  const { t } = useTranslation("usage");
  const queryClient = useQueryClient();
  const { timeZone } = useTimeZoneFormats();
  const tz = search.tz ?? timeZone;
  const defaults = defaultUsageRange(tz);
  const groupBy = search.group_by;
  const filters: UsageFilters = {
    group_by: groupBy,
    project_id: search.project_id,
    from: search.from ?? defaults.from,
    to: search.to ?? defaults.to,
    tz,
  };
  const { from, to } = filters;
  useEffect(() => {
    if (search.from === undefined || search.to === undefined || search.tz === undefined) {
      onSearch({ ...search, from, to, tz });
    }
  }, [search, from, to, tz, onSearch]);

  const set = (patch: Partial<UsageSearch>) =>
    onSearch({ ...search, ...filters, cursor: undefined, ...patch });
  const valid = validUsageRange(from, to);
  const [openedProjectsTenant, setOpenedProjectsTenant] = useState<string | null>(null);
  const lastRetriedProjectsErrorRef = useRef(0);
  const projectFilterOpened = openedProjectsTenant === access.tenant.slug;
  const projectsEnabled = projectFilterOpened || Boolean(filters.project_id);
  const projects = useQuery({
    ...tenantProjectsQuery(access.tenant.slug),
    enabled: projectsEnabled,
  });
  const activateProjects = () => {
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
  const loadedProjects = (projects.data ?? []).filter(
    (p) => isTenantAdmin(access) || access.managedProjectIds.includes(p.id),
  );
  const visibleProjects =
    filters.project_id && !loadedProjects.some((p) => p.id === filters.project_id)
      ? [{ id: filters.project_id, name: filters.project_id }, ...loadedProjects]
      : loadedProjects;
  const report = useQuery({
    ...usageReportQuery(access.tenant.id, filters, search.cursor),
    enabled: valid,
  });
  const pagination = useCursorPage(
    search.cursor,
    (cursor) => onSearch({ ...search, ...filters, cursor }),
    report.data?.next_page_token,
    report.isPlaceholderData,
    { list: "usage_report", tenant: access.tenant.id, ...filters },
  );
  const download = useMutation({
    mutationFn: (current: UsageFilters) => exportUsageReport(access.tenant.id, current),
  });
  const totals = report.data ? usageDisplayMetrics(report.data.totals) : undefined;
  const columns: ColumnDef<UsageRow>[] = [
    {
      id: "label",
      header: t(`groups.${groupBy}`),
      cell: ({ row: { original: row } }) => (
        <div className="flex flex-col gap-0.5">
          <span className="font-medium">
            {groupBy === "target_scope"
              ? t(`scopes.${row.key === "platform" ? "platform" : "tenant"}`)
              : row.label || row.key || t("unassigned")}
          </span>
          {row.key ? (
            <span className="font-mono text-xs text-muted-foreground">{row.key}</span>
          ) : null}
        </div>
      ),
    },
    ...(groupBy === "custom_image" ? IMAGE_METRICS : METRICS).map(
      (metric): ColumnDef<UsageRow> => ({
        id: metric,
        header: t(`metrics.${metric}`),
        meta: { label: t(`metrics.${metric}`), className: "text-right tabular-nums" },
        cell: ({ row }) => formatNumber(usageDisplayMetrics(row.original.metrics)[metric]),
      }),
    ),
  ];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("title")}
        actions={
          <Button disabled={!valid || download.isPending} onClick={() => download.mutate(filters)}>
            <DownloadIcon data-icon="inline-start" />
            {download.isPending ? t("exporting") : t("export")}
          </Button>
        }
      />
      {tabs}
      <FieldGroup className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <Field>
          <FieldTitle>{t("filters.groupBy")}</FieldTitle>
          <OptionSelect
            label={t("filters.groupBy")}
            value={filters.group_by}
            options={GROUP_BY.map((value) => ({ value, label: t(`groups.${value}`) }))}
            onChange={(value) => {
              const group = GROUP_BY.find((g) => g === value);
              if (group) set({ group_by: group });
            }}
          />
        </Field>
        <Field data-invalid={!valid}>
          <FieldLabel htmlFor="usage-from">{t("filters.from")}</FieldLabel>
          <Input
            id="usage-from"
            type="date"
            value={from}
            aria-invalid={!valid}
            aria-describedby={!valid ? "usage-range-error" : undefined}
            onChange={(event) => set({ from: event.target.value })}
          />
        </Field>
        <Field data-invalid={!valid}>
          <FieldLabel htmlFor="usage-to">{t("filters.to")}</FieldLabel>
          <Input
            id="usage-to"
            type="date"
            value={to}
            aria-invalid={!valid}
            aria-describedby={!valid ? "usage-range-error" : undefined}
            onChange={(event) => set({ to: event.target.value })}
          />
        </Field>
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
              value={filters.project_id || ALL}
              searchable
              loading={projectsEnabled && projects.isFetching}
              onOpenChange={(open) => {
                if (open) activateProjects();
              }}
              options={[
                {
                  value: ALL,
                  label: isTenantAdmin(access) ? t("allProjects") : t("managedProjects"),
                },
                ...visibleProjects.map((p) => ({ value: p.id, label: p.name })),
              ]}
              onChange={(value) => set({ project_id: value === ALL ? undefined : value })}
            />
          </div>
        </Field>
      </FieldGroup>
      <p className="text-xs text-muted-foreground">
        {t("timezone", { tz })} {groupBy === "custom_image" ? t("customImageNote") : t("imageNote")}
        {groupBy === "custom_image" && filters.project_id
          ? ` ${t("customImageProjectFilterNote")}`
          : ""}
      </p>
      {!valid ? <FieldError id="usage-range-error">{t("invalidRange")}</FieldError> : null}
      {projectsEnabled && projects.error ? <ErrorAlert error={projects.error} /> : null}
      {download.error ? <ErrorAlert error={download.error} title={t("exportFailed")} /> : null}
      {valid ? (
        <>
          {totals && !report.isError ? (
            <section aria-label={t("totals")} className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
              {(filters.group_by === "custom_image" ? IMAGE_METRICS : METRICS).map((metric) => (
                <Card key={metric} size="sm">
                  <CardHeader>
                    <CardDescription>{t(`metrics.${metric}`)}</CardDescription>
                  </CardHeader>
                  <CardContent className="text-xl font-medium tabular-nums">
                    {formatNumber(totals[metric])}
                  </CardContent>
                </Card>
              ))}
            </section>
          ) : null}
          <DataTable
            columns={columns}
            data={report.data?.items}
            isPending={report.isPending}
            error={report.error}
            onRetry={() => void report.refetch()}
            getRowId={(row) => row.key}
            pagination={pagination}
            empty={{
              icon: ChartNoAxesCombinedIcon,
              title: t("empty.title"),
              description: t("empty.description"),
            }}
          />
        </>
      ) : null}
    </div>
  );
}
