import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleCheckIcon, FileSearchIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Field, FieldError, FieldLabel } from "~/components/ui/field";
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
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { ReconcileOptions } from "~/features/model-gateway/components/ConnectionOptions";
import {
  type GatewayProvider,
  providerCapabilitiesQuery,
  type ReconciliationDiffKind,
  type ReconciliationFigures,
  type ReconciliationReport,
  reconciliationQuery,
} from "~/features/model-gateway/api";
import { formatDateTime, formatNumber } from "~/lib/format";

/** 与服务端 domain.MaxReconcileDays / ReconcileRetentionDays 一致：范围最多 7 天，起始日期不早于今天之前 29 天。 */
const MAX_DAYS = 7;
const RETENTION_DAYS = 30;
const DAY_MS = 86_400_000;
const DATE_RE = /^\d{4}-\d{2}-\d{2}$/;

const DIFF_KINDS = [
  "missing_on_backend",
  "missing_in_opengent",
  "token_mismatch",
  "cost_mismatch",
] as const satisfies readonly ReconciliationDiffKind[];

const COUNTS = [
  "matched",
  "token_mismatch",
  "cost_mismatch",
  "missing_on_backend",
  "missing_in_opengent",
  "untraced",
  "not_billed",
  "not_compared",
  "ledger_attempts",
  "backend_records",
] as const satisfies readonly (keyof ReconciliationReport["counts"])[];

type Range = { from: string; to: string };
type RangeField = keyof Range;
type RangeError = {
  field: RangeField;
  reason: "required" | "future" | "order" | "tooOld" | "tooLong";
};

/** 接口按 UTC 自然日计算。 */
function todayUTC(): string {
  return new Date().toISOString().slice(0, 10);
}

function addDays(date: string, days: number): string {
  return new Date(Date.parse(date) + days * DAY_MS).toISOString().slice(0, 10);
}

/** 与服务端 domain.ReconcileDayRange 相同的规则与字段，先在本地提示。 */
function rangeError({ from, to }: Range, today: string): RangeError | null {
  if (!DATE_RE.test(from) || Number.isNaN(Date.parse(from))) {
    return { field: "from", reason: "required" };
  }
  if (!DATE_RE.test(to) || Number.isNaN(Date.parse(to))) return { field: "to", reason: "required" };
  if (to > today) return { field: "to", reason: "future" };
  if (from > to) return { field: "from", reason: "order" };
  if (from < addDays(today, -(RETENTION_DAYS - 1))) return { field: "from", reason: "tooOld" };
  if (Date.parse(to) - Date.parse(from) > (MAX_DAYS - 1) * DAY_MS) {
    return { field: "to", reason: "tooLong" };
  }
  return null;
}

type ReconciliationCardProps = { tenant: string; provider: GatewayProvider };

/**
 * 外部连接的对账报告（usage.reconcile，plan §6.1.1 PR E.6）：按后端请求 ID 逐条比对后端记录与 OpenGent 账本。只在管理员点击"生成报告"
 * 时实时读取（产品决定 166：不轮询、不在聚焦时重读、失败不重试）；报告只读，从不更正账本，后端数字不用于结算。能力不可用时说明原因、
 * 不调用后端。差异只有请求 ID、时间、模型与两边的数字，没有成员、项目与实例。
 */
export function ReconciliationCard({ tenant, provider }: ReconciliationCardProps) {
  const { t } = useTranslation("modelGateway");
  const qc = useQueryClient();
  const caps = useQuery(providerCapabilitiesQuery(tenant, provider.id));
  const capability = caps.data?.items.find((c) => c.capability === "usage.reconcile");
  const supported = capability?.status === "supported";
  const today = todayUTC();
  const [range, setRange] = useState<Range>({ from: today, to: today });
  const [requested, setRequested] = useState<Range | null>(null);
  // 始终停用：只由"生成报告"读取（fetchQuery），失效连接的缓存（例如同步模型、保存连接）不会重新读取后端。
  const report = useQuery({
    ...reconciliationQuery(tenant, provider.id, requested?.from ?? "", requested?.to ?? ""),
    enabled: false,
  });
  const local = rangeError(range, today);
  const sameAsRequested = requested?.from === range.from && requested?.to === range.to;
  // 服务端按 details.field 指出不合法的日期（例如本地与服务端的 UTC 日期不同）；修改日期后不再显示。
  const serverField =
    isApiError(report.error, "INVALID_ARGUMENT") &&
    (report.error.details.field === "from" || report.error.details.field === "to")
      ? (report.error.details.field as RangeField)
      : null;
  const fieldError = (field: RangeField) =>
    local?.field === field
      ? t(`external.reconcile.errors.${local.reason}`, {
          days: MAX_DAYS,
          retention: RETENTION_DAYS,
        })
      : sameAsRequested && serverField === field
        ? t("external.reconcile.errors.server", { days: MAX_DAYS, retention: RETENTION_DAYS })
        : null;

  const generate = () => {
    if (local || !supported) return;
    const next = { ...range };
    setRequested(next);
    // staleTime 0：再次点击同一范围也重新读取；结果与错误由上面的 useQuery 显示。
    qc.fetchQuery({
      ...reconciliationQuery(tenant, provider.id, next.from, next.to),
      staleTime: 0,
    }).catch(() => undefined);
  };

  return (
    <Card data-testid="reconciliation-card">
      <CardHeader>
        <CardTitle>{t("external.reconcile.title")}</CardTitle>
        <CardDescription>{t("external.reconcile.description")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4 text-sm">
        <ReconcileOptions tenant={tenant} provider={provider} />
        {caps.isPending ? (
          <div
            className="flex flex-col gap-2"
            aria-busy="true"
            data-testid="reconciliation-loading"
          >
            <Skeleton className="h-9 w-96" />
            <Skeleton className="h-16" />
          </div>
        ) : caps.isError ? (
          <ErrorAlert error={caps.error} />
        ) : !supported ? (
          <p className="text-muted-foreground" data-testid="reconciliation-unavailable">
            {t("external.reconcile.unavailable", {
              reason: t(`external.reasons.${capability?.reason ?? "not_offered"}`),
            })}
          </p>
        ) : (
          <>
            <form
              className="flex flex-wrap items-start gap-3"
              noValidate
              onSubmit={(e) => {
                e.preventDefault();
                generate();
              }}
            >
              {(["from", "to"] as const).map((field) => {
                const error = fieldError(field);
                return (
                  <Field key={field} data-invalid={error ? true : undefined} className="w-44">
                    <FieldLabel htmlFor={`reconcile-${field}`}>
                      {t(`external.reconcile.${field}`)}
                    </FieldLabel>
                    <Input
                      id={`reconcile-${field}`}
                      type="date"
                      value={range[field]}
                      min={field === "from" ? addDays(today, -(RETENTION_DAYS - 1)) : range.from}
                      max={field === "from" ? range.to : today}
                      aria-invalid={error ? true : undefined}
                      aria-describedby={error ? `reconcile-${field}-error` : undefined}
                      onChange={(e) => setRange({ ...range, [field]: e.target.value })}
                    />
                    {error ? (
                      <FieldError id={`reconcile-${field}-error`}>{error}</FieldError>
                    ) : null}
                  </Field>
                );
              })}
              <Button type="submit" className="mt-6" disabled={!!local || report.isFetching}>
                <FileSearchIcon data-icon="inline-start" />
                {t("external.reconcile.generate")}
              </Button>
            </form>
            <p className="text-xs text-muted-foreground">
              {t("external.reconcile.rangeHelp", { days: MAX_DAYS, retention: RETENTION_DAYS })}
            </p>
            {requested === null ? (
              <p className="text-muted-foreground" data-testid="reconciliation-hint">
                {t("external.reconcile.hint")}
              </p>
            ) : report.isFetching || report.isPending ? (
              <div
                className="flex flex-col gap-2"
                aria-busy="true"
                data-testid="reconciliation-reading"
              >
                <Skeleton className="h-20" />
                <Skeleton className="h-32" />
              </div>
            ) : report.isError ? (
              serverField ? null : (
                <ErrorAlert error={report.error} />
              )
            ) : !report.data?.ok || !report.data.report ? (
              <p className="text-destructive" role="status">
                {t(`external.classes.${report.data?.error_class ?? "internal"}`)}
              </p>
            ) : (
              <ReportView report={report.data.report} />
            )}
          </>
        )}
      </CardContent>
    </Card>
  );
}

function ReportView({ report: r }: { report: ReconciliationReport }) {
  const { t } = useTranslation("modelGateway");
  const unit = t(`external.units.${r.unit}`);
  const notices = [
    r.ledger_truncated ? t("external.reconcile.ledgerTruncated") : null,
    r.backend_truncated ? t("external.reconcile.backendTruncated") : null,
    r.cost_compared
      ? r.quota_per_unit
        ? t("external.reconcile.costConverted", { qpu: r.quota_per_unit })
        : null
      : t("external.reconcile.costNotCompared", { unit }),
    r.reconcile_scope
      ? t("external.reconcile.scopeLabel", {
          scope: t(`connectionOptions.scopes.${r.reconcile_scope}`),
        })
      : null,
    ...(r.notes ?? []).map((n) => t(`external.reconcile.notes.${n}`)),
  ].filter((x): x is string => x !== null);
  return (
    <div className="flex flex-col gap-4" data-testid="reconciliation-report">
      <dl
        className="grid grid-cols-2 gap-3 sm:grid-cols-4 lg:grid-cols-5"
        aria-label={t("external.reconcile.countsLabel")}
      >
        {COUNTS.map((c) => (
          <div key={c} className="flex flex-col gap-1 rounded-md border px-3 py-2">
            <dt className="text-xs text-muted-foreground">{t(`external.reconcile.counts.${c}`)}</dt>
            <dd className="text-lg font-semibold tabular-nums">{formatNumber(r.counts[c])}</dd>
          </div>
        ))}
      </dl>
      <div className="flex flex-col gap-1 text-xs text-muted-foreground">
        <p>
          {t("external.reconcile.window", {
            since: formatDateTime(r.compared_since),
            until: formatDateTime(r.compared_until),
          })}
          {t("listSeparator")}
          {t("external.reconcile.unit", { unit })}
        </p>
        <p>{t("external.reconcile.countsHelp")}</p>
        {notices.map((n) => (
          <p key={n}>{n}</p>
        ))}
      </div>
      <Differences report={r} unit={unit} converted={!!r.quota_per_unit} />
      <p className="text-xs text-muted-foreground">
        {t("external.observedAt", { time: formatDateTime(r.observed_at) })}
        {r.backend_version
          ? t("listSeparator") + t("external.backendVersion", { version: r.backend_version })
          : null}
        {r.warnings?.includes("version_mismatch") ? (
          <span className="text-destructive">
            {t("listSeparator")}
            {t("external.versionMismatch")}
          </span>
        ) : null}
      </p>
    </div>
  );
}

type DifferencesProps = { report: ReconciliationReport; unit: string; converted: boolean };

function Differences({ report: r, unit, converted }: DifferencesProps) {
  const { t } = useTranslation(["modelGateway", "status"]);
  const [kind, setKind] = useState<string>("all");
  if (r.differences.length === 0) {
    return (
      <Empty>
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <CircleCheckIcon />
          </EmptyMedia>
          <EmptyTitle>{t("modelGateway:external.reconcile.noDifferences")}</EmptyTitle>
          <EmptyDescription>
            {t("modelGateway:external.reconcile.noDifferencesHelp")}
          </EmptyDescription>
        </EmptyHeader>
      </Empty>
    );
  }
  const rows = kind === "all" ? r.differences : r.differences.filter((d) => d.kind === kind);
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-sm font-medium">{t("modelGateway:external.reconcile.differences")}</h3>
        <OptionSelect
          label={t("modelGateway:external.reconcile.filterKind")}
          className="w-44"
          value={kind}
          onChange={setKind}
          options={[
            { value: "all", label: t("modelGateway:external.reconcile.allKinds") },
            ...DIFF_KINDS.map((k) => ({ value: k, label: t(`status:reconcileDiff.${k}`) })),
          ]}
        />
      </div>
      {rows.length === 0 ? (
        <p className="text-muted-foreground">{t("modelGateway:external.reconcile.noneOfKind")}</p>
      ) : (
        <Table aria-label={t("modelGateway:external.reconcile.differences")}>
          <TableHeader>
            <TableRow>
              <TableHead>{t("modelGateway:external.reconcile.kind")}</TableHead>
              <TableHead>{t("modelGateway:external.reconcile.time")}</TableHead>
              <TableHead>{t("modelGateway:external.reconcile.backendRequestId")}</TableHead>
              <TableHead>{t("modelGateway:external.reconcile.requestId")}</TableHead>
              <TableHead>{t("modelGateway:external.reconcile.model")}</TableHead>
              <TableHead>{t("modelGateway:external.reconcile.ledger")}</TableHead>
              <TableHead>{t("modelGateway:external.reconcile.backend")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((d) => (
              <TableRow key={`${d.kind}:${d.backend_request_id}:${d.attempt_id ?? ""}`}>
                <TableCell>
                  <StatusBadge kind="reconcileDiff" status={d.kind} />
                </TableCell>
                <TableCell className="whitespace-nowrap">{formatDateTime(d.at)}</TableCell>
                <TableCell className="font-mono text-xs break-all">
                  {d.backend_request_id}
                </TableCell>
                <TableCell className="font-mono text-xs break-all">{d.request_id || "—"}</TableCell>
                <TableCell>{d.model || "—"}</TableCell>
                <TableCell className="tabular-nums">
                  <Figures figures={d.ledger} side="ledger" unit={unit} />
                </TableCell>
                <TableCell className="tabular-nums">
                  <Figures figures={d.backend} side="backend" unit={unit} converted={converted} />
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      {r.differences_truncated ? (
        <p className="text-xs text-muted-foreground">
          {t("modelGateway:external.reconcile.differencesTruncated")}
        </p>
      ) : null}
    </div>
  );
}

type FiguresProps = {
  figures?: ReconciliationFigures;
  side: "ledger" | "backend";
  unit: string;
  /** 后端的费用是按 QuotaPerUnit 由额度点数换算的美元（第 179 项），不是后端的标准费用。 */
  converted?: boolean;
};

/** 一边的数字：Token、缓存 Token 与费用（OpenGent 的目录估算，或后端的标准费用与实际扣除）；未知的显示"—"。 */
function Figures({ figures: f, side, unit, converted }: FiguresProps) {
  const { t } = useTranslation("modelGateway");
  if (!f || Object.values(f).every((v) => v === undefined || v === null)) return <>—</>;
  const n = (v?: number) => (v === undefined || v === null ? "—" : formatNumber(v));
  const lines = [
    t("external.reconcile.tokens", { input: n(f.input_tokens), output: n(f.output_tokens) }),
  ];
  if (f.cache_read_tokens !== undefined || f.cache_write_tokens !== undefined) {
    lines.push(
      t("external.reconcile.cache", {
        read: n(f.cache_read_tokens),
        write: n(f.cache_write_tokens),
      }),
    );
  }
  if (f.cost) {
    lines.push(
      t(
        side === "ledger"
          ? "external.reconcile.estimatedCost"
          : converted
            ? "external.reconcile.convertedCost"
            : "external.reconcile.standardCost",
        { cost: f.cost },
      ),
    );
  }
  if (f.actual_cost) {
    lines.push(t("external.reconcile.actualCost", { cost: f.actual_cost, unit }));
  }
  return (
    <>
      {lines.map((l) => (
        <span key={l} className="block whitespace-nowrap">
          {l}
        </span>
      ))}
    </>
  );
}
