import type { components } from "@opengent/sdk";
import { useMutation, useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ChartNoAxesCombinedIcon, DownloadIcon } from "lucide-react";
import { useEffect } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader } from "~/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel, FieldTitle } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { type TenantAccess, isTenantAdmin } from "~/features/access/permissions";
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
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

type UsageRow = components["schemas"]["UsageReportRow"];
type UsagePageProps = {
  access: TenantAccess;
  search: UsageSearch;
  onSearch: (search: UsageSearch) => void;
};

const ALL = "__all__";
const METRICS = ["running", "vcpu", "memory", "storage", "snapshots", "wakes"] as const;

/** 用量报表的筛选、合计与 CSV 导出共享同一份 URL 参数。 */
export function UsagePage({ access, search, onSearch }: UsagePageProps) {
  const { t } = useTranslation("usage");
  const { timeZone } = useTimeZoneFormats();
  const tz = search.tz ?? timeZone;
  const defaults = defaultUsageRange(tz);
  const filters: UsageFilters = {
    ...search,
    from: search.from ?? defaults.from,
    to: search.to ?? defaults.to,
    tz,
  };
  const { from, to } = filters;
  // 首次访问也保存实际日期和时区，分享链接与稍后导出不会改变统计范围。
  useEffect(() => {
    if (search.from === undefined || search.to === undefined || search.tz === undefined) {
      onSearch({ ...search, from, to, tz });
    }
  }, [search, from, to, tz, onSearch]);

  const set = (patch: Partial<UsageSearch>) => onSearch({ ...filters, ...patch });
  const valid = validUsageRange(from, to);
  const projects = useQuery(tenantProjectsQuery(access.tenant.slug));
  const visibleProjects = (projects.data ?? []).filter(
    (p) => isTenantAdmin(access) || access.managedProjectIds.includes(p.id),
  );
  const report = useQuery({ ...usageReportQuery(access.tenant.id, filters), enabled: valid });
  const download = useMutation({
    mutationFn: (current: UsageFilters) => exportUsageReport(access.tenant.id, current),
  });
  const totals = report.data ? usageDisplayMetrics(report.data.totals) : undefined;
  const columns: ColumnDef<UsageRow>[] = [
    {
      id: "label",
      header: t(`groups.${filters.group_by}`),
      cell: ({ row: { original: row } }) => (
        <div className="flex flex-col gap-0.5">
          <span className="font-medium">
            {filters.group_by === "target_scope"
              ? t(`scopes.${row.key === "platform" ? "platform" : "tenant"}`)
              : row.label || row.key || t("unassigned")}
          </span>
          {row.key ? (
            <span className="font-mono text-xs text-muted-foreground">{row.key}</span>
          ) : null}
        </div>
      ),
    },
    ...METRICS.map((metric): ColumnDef<UsageRow> => ({
      id: metric,
      header: t(`metrics.${metric}`),
      meta: { label: t(`metrics.${metric}`), className: "text-right tabular-nums" },
      cell: ({ row }) => formatNumber(usageDisplayMetrics(row.original.metrics)[metric]),
    })),
  ];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("title")}
        description={t("description")}
        actions={
          <Button disabled={!valid || download.isPending} onClick={() => download.mutate(filters)}>
            <DownloadIcon data-icon="inline-start" />
            {download.isPending ? t("exporting") : t("export")}
          </Button>
        }
      />
      <FieldGroup className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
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
          <OptionSelect
            label={t("filters.project")}
            value={filters.project_id || ALL}
            disabled={projects.isPending || projects.isError}
            options={[
              {
                value: ALL,
                label: isTenantAdmin(access) ? t("allProjects") : t("managedProjects"),
              },
              ...visibleProjects.map((p) => ({ value: p.id, label: p.name })),
            ]}
            onChange={(value) => set({ project_id: value === ALL ? undefined : value })}
          />
        </Field>
      </FieldGroup>
      <p className="text-xs text-muted-foreground">{t("timezone", { tz })}</p>
      {!valid ? <FieldError id="usage-range-error">{t("invalidRange")}</FieldError> : null}
      {projects.error ? <ErrorAlert error={projects.error} /> : null}
      {download.error ? <ErrorAlert error={download.error} title={t("exportFailed")} /> : null}
      {valid ? (
        <>
          {totals && !report.isError ? (
            <section aria-label={t("totals")} className="grid gap-3 sm:grid-cols-3 xl:grid-cols-6">
              {METRICS.map((metric) => (
                <Card key={metric} size="sm">
                  <CardHeader>
                    <CardDescription>{t(`metrics.${metric}`)}</CardDescription>
                  </CardHeader>
                  <CardContent className="text-xl font-semibold tabular-nums">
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
