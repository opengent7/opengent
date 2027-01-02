import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import {
  ExternalLinkIcon,
  InfoIcon,
  SearchIcon,
  ShieldAlertIcon,
  ShieldCheckIcon,
  TriangleAlertIcon,
  XIcon,
} from "~/components/icons";
import { type ComponentProps, memo, useDeferredValue, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { LazyDeferredDialog, type LazyPanelLoader } from "~/components/LazyPanelBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Skeleton } from "~/components/ui/skeleton";
import {
  buildInProgress,
  type CustomImageBuild,
  imagePolicyQuery,
  type ScanReport,
  scanQuery,
  type Vulnerability,
} from "~/features/custom-images/api";
import { PolicySummary } from "~/features/custom-images/components/PolicySummary";
import { RescanButton } from "~/features/custom-images/components/RescanButton";
import type { WaiveScanDialog } from "~/features/custom-images/components/WaiveScanDialog";
import { useMemberNames } from "~/features/projects/api";
import {
  dbAgeDays,
  dbUpdatedAt,
  FINDING_SORTS,
  filterFindings,
  findingBlocks,
  parseScanPolicy,
  parseScanSummary,
  type ScanSummary,
  SEVERITIES,
  sortedFindings,
  vulnerabilityURL,
  type WaiveState,
  waiveState,
} from "~/features/custom-images/scan";
import type { FindingSearch } from "~/features/custom-images/search";
import { useCanApproveImages } from "~/features/custom-images/useImageAccess";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber, formatRelative } from "~/lib/format";

const PAGE_SIZE = 50;

const loadWaiveScanDialog: LazyPanelLoader<ComponentProps<typeof WaiveScanDialog>> = () =>
  import("~/features/custom-images/components/WaiveScanDialog").then((m) => ({
    default: m.WaiveScanDialog,
  }));

type BuildScanTabProps = {
  tenant: string;
  build: CustomImageBuild;
  canManage: boolean;
  filters: FindingSearch;
  onFiltersChange: (next: FindingSearch) => void;
};

export function BuildScanTab({
  tenant,
  build: b,
  canManage,
  filters,
  onFiltersChange,
}: BuildScanTabProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const noScan = b.scan_status === "pending";
  const report = useQuery({ ...scanQuery(tenant, b.id, b.updated_at), enabled: !noScan });
  if (noScan) {
    const running = buildInProgress(b.status);
    return (
      <Empty className="rounded-lg border">
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <ShieldAlertIcon />
          </EmptyMedia>
          <EmptyTitle>{t("customImages:scan.none")}</EmptyTitle>
          <EmptyDescription>
            {running ? t("customImages:scan.noneRunning") : t("customImages:scan.noneEnded")}
          </EmptyDescription>
        </EmptyHeader>
        {canManage ? (
          <EmptyContent>
            <RescanButton tenant={tenant} build={b} />
          </EmptyContent>
        ) : null}
      </Empty>
    );
  }
  if (report.isPending) {
    return (
      <div className="flex flex-col gap-3" aria-busy="true">
        <Skeleton className="h-40" />
        <Skeleton className="h-64" />
      </div>
    );
  }
  if (report.isError) {
    return (
      <div className="flex flex-col items-start gap-3">
        <ErrorAlert error={report.error} />
        <Button variant="outline" onClick={() => void report.refetch()}>
          {t("common:actions.retry")}
        </Button>
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-6">
      <ScanSummaryCard tenant={tenant} build={b} report={report.data} canManage={canManage} />
      <FindingsTable report={report.data} filters={filters} onFiltersChange={onFiltersChange} />
    </div>
  );
}

type ScanSummaryCardProps = {
  tenant: string;
  build: CustomImageBuild;
  report: ScanReport;
  canManage: boolean;
};

const ScanSummaryCard = memo(function ScanSummaryCard({
  tenant,
  build: b,
  report,
  canManage,
}: ScanSummaryCardProps) {
  const { t } = useTranslation(["customImages", "status"]);
  const { formatDateTime } = useTimeZoneFormats();
  const canWaive = useCanApproveImages();
  const policy = useQuery({ ...imagePolicyQuery(tenant), enabled: canManage });
  const [waiving, setWaiving] = useState(false);
  const summary = parseScanSummary(report.summary);
  const dbTime = dbUpdatedAt(report);
  const waive = waiveState(b, {
    isTenantAdmin: canWaive,
    effective: policy.data?.effective,
    platformFloor: policy.data?.platform_floor,
  });
  const waiver = report.waiver ?? b.scan_waiver;
  const members = useMemberNames(tenant, waiver ? [waiver.by] : []);
  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-3">
          <span>{t("customImages:scan.title")}</span>
          <StatusBadge kind="imageScan" status={report.scan_status} />
        </CardTitle>
        {canManage ? (
          <CardAction className="flex flex-wrap gap-2">
            <RescanButton tenant={tenant} build={b} />
            {waive.kind === "available" || waive.kind === "disabled" ? (
              <Button
                size="sm"
                variant="destructive-outline"
                disabled={waive.kind === "disabled"}
                onClick={() => setWaiving(true)}
              >
                <ShieldCheckIcon data-icon="inline-start" />
                {t("customImages:waive.action")}
              </Button>
            ) : null}
          </CardAction>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <ScanAlerts summary={summary} status={report.scan_status} waive={waive} />
        {waiver ? (
          <Alert>
            <ShieldCheckIcon />
            <AlertTitle>{t("customImages:waive.waivedTitle")}</AlertTitle>
            <AlertDescription>
              <p>{t("customImages:review.reason", { reason: waiver.reason })}</p>
              <p className="text-muted-foreground">
                {t("customImages:waive.waivedBy", {
                  by: members.name(waiver.by),
                  at: formatDateTime(waiver.at),
                })}
              </p>
            </AlertDescription>
          </Alert>
        ) : null}
        <dl className="grid grid-cols-[auto_1fr] gap-x-6 gap-y-2 text-sm">
          <dt className="text-muted-foreground">{t("customImages:scan.scannedAt")}</dt>
          <dd>
            {report.scanned_at ? (
              <span>
                {formatDateTime(report.scanned_at)}
                <span className="ml-2 text-muted-foreground">
                  {formatRelative(report.scanned_at)}
                </span>
              </span>
            ) : (
              "—"
            )}
          </dd>
          <dt className="text-muted-foreground">{t("customImages:scan.db")}</dt>
          <dd className="flex flex-wrap items-center gap-2">
            {dbTime ? (
              <>
                <span>{formatDateTime(dbTime)}</span>
                {report.scanned_at ? (
                  <span className="text-muted-foreground tabular-nums">
                    {t("customImages:scan.dbAge", {
                      count: dbAgeDays(dbTime, new Date(report.scanned_at)),
                    })}
                  </span>
                ) : null}
              </>
            ) : (
              <span className="font-mono">{report.scan_db_version || "—"}</span>
            )}
            {summary.dbStale ? (
              <Badge variant="outline">{t("customImages:scan.dbStaleBadge")}</Badge>
            ) : null}
          </dd>
          <dt className="text-muted-foreground">{t("customImages:scan.policy")}</dt>
          <dd>{summary.policy ? <PolicySummary policy={summary.policy} /> : "—"}</dd>
        </dl>
        <SeverityMatrix summary={summary} />
      </CardContent>
      {waiving ? (
        <LazyDeferredDialog
          load={loadWaiveScanDialog}
          namespaces={["customImages", "common"]}
          componentProps={{
            tenant,
            build: b,
            blocking: summary.blocking,
            onClose: () => setWaiving(false),
          }}
          onClose={() => setWaiving(false)}
        />
      ) : null}
    </Card>
  );
});

type ScanAlertsProps = {
  summary: ScanSummary;
  status: ScanReport["scan_status"];
  waive: WaiveState;
};

function ScanAlerts({ summary, status, waive }: ScanAlertsProps) {
  const { t } = useTranslation("customImages");
  return (
    <>
      {status === "blocked" ? (
        <Alert variant="destructive">
          <ShieldAlertIcon />
          <AlertTitle>{t("scan.blockedTitle", { count: summary.blocking })}</AlertTitle>
          <AlertDescription>
            {waive.kind === "disabled"
              ? t(waive.by === "platform" ? "waive.disabledPlatform" : "waive.disabledTenant")
              : waive.kind === "not_admin"
                ? t("waive.adminOnly")
                : t("scan.blockedHelp")}
          </AlertDescription>
        </Alert>
      ) : null}
      {status === "failed" ? (
        <Alert variant="destructive">
          <TriangleAlertIcon />
          <AlertTitle>{t("scan.failedTitle")}</AlertTitle>
          <AlertDescription>
            {summary.error ? <p className="font-mono text-xs">{summary.error}</p> : null}
            <p>{t("scan.failedHelp")}</p>
          </AlertDescription>
        </Alert>
      ) : null}
      {summary.dbStale ? (
        <Alert>
          <TriangleAlertIcon />
          <AlertTitle>{t("scan.dbStaleTitle")}</AlertTitle>
          <AlertDescription>{t("scan.dbStale")}</AlertDescription>
        </Alert>
      ) : null}
      {summary.javaDB === false ? (
        <Alert>
          <InfoIcon />
          <AlertDescription>{t("scan.noJavaDB")}</AlertDescription>
        </Alert>
      ) : null}
    </>
  );
}

function SeverityMatrix({ summary }: { summary: ScanSummary }) {
  const { t } = useTranslation(["customImages", "status"]);
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-sm" aria-label={t("customImages:scan.summary")}>
        <thead>
          <tr className="border-b text-xs text-muted-foreground">
            <th scope="col" className="px-3 py-2 text-left font-medium">
              {t("customImages:scan.layer")}
            </th>
            {SEVERITIES.map((s) => (
              <th key={s} scope="col" className="px-3 py-2 text-right font-medium">
                {t(`status:vulnSeverity.${s}`)}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {(["added", "base"] as const).map((layer) => (
            <tr key={layer} className="border-b last:border-0">
              <th scope="row" className="px-3 py-2 text-left font-normal">
                <div className="flex flex-col">
                  <span>{t(`customImages:scan.layers.${layer}`)}</span>
                  <span className="text-xs text-muted-foreground">
                    {t(`customImages:scan.layerHelp.${layer}`)}
                  </span>
                </div>
              </th>
              {SEVERITIES.map((s) => (
                <td key={s} className="px-3 py-2 text-right tabular-nums">
                  {formatNumber(summary[layer][s])}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

type FindingsTableProps = {
  report: ScanReport;
  filters: FindingSearch;
  onFiltersChange: (next: FindingSearch) => void;
};

const DEFAULT_HIDDEN_COLUMNS = ["target"];

const getFindingRowId = (v: Vulnerability) =>
  `${v.id}\u0000${v.pkg}\u0000${v.installed}\u0000${v.target}`;

type FindingsResultsProps = {
  report: ScanReport;
  sort: NonNullable<FindingSearch["sort"]>;
  severity?: FindingSearch["severity"];
  layer?: FindingSearch["layer"];
  fixable?: boolean;
  query?: string;
};

const FindingsResults = memo(function FindingsResults({
  report,
  sort,
  severity,
  layer,
  fixable,
  query,
}: FindingsResultsProps) {
  const { t } = useTranslation(["customImages", "status", "common"]);
  const filterKey = `${sort}\0${severity ?? ""}\0${layer ?? ""}\0${fixable ? "1" : ""}\0${query ?? ""}`;
  const [pageState, setPageState] = useState({ key: filterKey, page: 0 });
  const page = pageState.key === filterKey ? pageState.page : 0;
  const policy = parseScanPolicy(report.summary);

  const sorted = sortedFindings(report.vulnerabilities, sort);
  const rows = filterFindings(sorted, { severity, layer, fixable, q: query });
  const pages = Math.max(1, Math.ceil(rows.length / PAGE_SIZE));
  const current = Math.min(page, pages - 1);
  const visible = rows.slice(current * PAGE_SIZE, (current + 1) * PAGE_SIZE);
  const filtered = Boolean(severity || layer || fixable || query);

  const columns: ColumnDef<Vulnerability>[] = [
    {
      id: "severity",
      header: t("customImages:findings.severity"),
      cell: ({ row }) => (
        <div className="flex flex-col items-start gap-1">
          <StatusBadge kind="vulnSeverity" status={row.original.severity} />
          {findingBlocks(row.original, policy) ? (
            <span className="text-xs text-destructive">{t("customImages:findings.blocking")}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "id",
      header: t("customImages:findings.id"),
      cell: ({ row }) => (
        <a
          href={vulnerabilityURL(row.original.id)}
          target="_blank"
          rel="noreferrer noopener"
          className="inline-flex items-center gap-1 font-mono hover:underline"
        >
          {row.original.id}
          <ExternalLinkIcon className="size-3" aria-hidden />
        </a>
      ),
    },
    {
      id: "package",
      header: t("customImages:findings.package"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-mono">{row.original.pkg}</span>
          {row.original.title ? (
            <span className="line-clamp-1 max-w-80 text-xs text-muted-foreground">
              {row.original.title}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "installed",
      header: t("customImages:findings.installed"),
      meta: { label: t("customImages:findings.installed") },
      cell: ({ row }) => <span className="font-mono text-xs">{row.original.installed}</span>,
    },
    {
      id: "fixed",
      header: t("customImages:findings.fixed"),
      meta: { label: t("customImages:findings.fixed") },
      cell: ({ row }) =>
        row.original.fixed ? (
          <span className="font-mono text-xs">{row.original.fixed}</span>
        ) : (
          <span className="text-xs text-muted-foreground">{t("customImages:findings.noFix")}</span>
        ),
    },
    {
      id: "layer",
      header: t("customImages:findings.layer"),
      meta: { label: t("customImages:findings.layer") },
      cell: ({ row }) => (
        <Badge variant={row.original.layer === "added" ? "outline" : "ghost"}>
          {t(`customImages:scan.layers.${row.original.layer}`)}
        </Badge>
      ),
    },
    {
      id: "target",
      header: t("customImages:findings.target"),
      meta: { label: t("customImages:findings.target") },
      cell: ({ row }) => (
        <span className="text-xs text-muted-foreground">
          {[row.original.target, row.original.type].filter(Boolean).join(" / ")}
        </span>
      ),
    },
  ];

  return (
    <>
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <h2 className="text-sm font-medium">{t("customImages:findings.title")}</h2>
        <p className="text-xs text-muted-foreground tabular-nums">
          {report.truncated
            ? t("customImages:findings.truncated", {
                shown: report.vulnerabilities.length,
                total: report.total,
              })
            : t("customImages:findings.count", { count: rows.length })}
        </p>
      </div>
      <DataTable
        columns={columns}
        data={visible}
        isPending={false}
        error={null}
        getRowId={getFindingRowId}
        defaultHidden={DEFAULT_HIDDEN_COLUMNS}
        pagination={{
          hasPrev: current > 0,
          hasNext: current < pages - 1,
          onPrev: () => setPageState({ key: filterKey, page: Math.max(0, current - 1) }),
          onNext: () => setPageState({ key: filterKey, page: current + 1 }),
        }}
        empty={
          filtered
            ? { icon: SearchIcon, title: t("customImages:findings.emptyFiltered") }
            : { icon: ShieldCheckIcon, title: t("customImages:findings.empty") }
        }
      />
      {pages > 1 ? (
        <p className="text-right text-xs text-muted-foreground tabular-nums">
          {t("customImages:findings.page", { page: current + 1, pages })}
        </p>
      ) : null}
    </>
  );
});

function FindingsTable({ report, filters, onFiltersChange }: FindingsTableProps) {
  const { t } = useTranslation(["customImages", "status", "common"]);
  const searchRef = useRef<SearchInputHandle>(null);
  const [hasSearchText, setHasSearchText] = useState(Boolean(filters.q));
  const deferredQ = useDeferredValue(filters.q);
  const sort = filters.sort ?? "severity";
  const filtered = Boolean(
    filters.severity || filters.layer || filters.fixable || filters.q || hasSearchText,
  );
  const set = (patch: Partial<FindingSearch>) => onFiltersChange({ ...filters, ...patch });

  return (
    <section className="flex flex-col gap-3" aria-label={t("customImages:findings.title")}>
      <div className="flex flex-wrap items-center gap-2">
        <DebouncedSearchInput
          ref={searchRef}
          value={filters.q}
          onCommit={(q) => set({ q })}
          onHasTextChange={setHasSearchText}
          className="w-56"
          placeholder={t("customImages:findings.search")}
          aria-label={t("customImages:findings.search")}
          clearSize="icon-xs"
        />
        <FilterSelect
          label={t("customImages:findings.severity")}
          allLabel={t("customImages:findings.allSeverities")}
          value={filters.severity}
          options={SEVERITIES.map((s) => ({ value: s, label: t(`status:vulnSeverity.${s}`) }))}
          onChange={(v) => set({ severity: v as FindingSearch["severity"] })}
        />
        <FilterSelect
          label={t("customImages:findings.layer")}
          allLabel={t("customImages:findings.allLayers")}
          value={filters.layer}
          options={(["added", "base"] as const).map((l) => ({
            value: l,
            label: t(`customImages:scan.layers.${l}`),
          }))}
          onChange={(v) => set({ layer: v as FindingSearch["layer"] })}
        />
        <FilterSelect
          label={t("customImages:findings.fix")}
          allLabel={t("customImages:findings.allFixes")}
          value={filters.fixable ? "fixable" : undefined}
          options={[{ value: "fixable", label: t("customImages:findings.fixable") }]}
          onChange={(v) => set({ fixable: v === "fixable" ? true : undefined })}
        />
        <FilterSelect
          label={t("customImages:findings.sort")}
          allLabel={t("customImages:findings.sorts.severity")}
          value={sort === "severity" ? undefined : sort}
          options={FINDING_SORTS.filter((s) => s !== "severity").map((s) => ({
            value: s,
            label: t(`customImages:findings.sorts.${s}`),
          }))}
          onChange={(v) => set({ sort: v as FindingSearch["sort"] })}
        />
        {filtered ? (
          <Button
            variant="ghost"
            size="sm"
            onClick={() => {
              searchRef.current?.resetDraft();
              set({ severity: undefined, layer: undefined, fixable: undefined, q: undefined });
            }}
          >
            <XIcon data-icon="inline-start" />
            {t("customImages:filters.clear")}
          </Button>
        ) : null}
      </div>
      <FindingsResults
        report={report}
        sort={sort}
        severity={filters.severity}
        layer={filters.layer}
        fixable={filters.fixable}
        query={deferredQ}
      />
    </section>
  );
}
