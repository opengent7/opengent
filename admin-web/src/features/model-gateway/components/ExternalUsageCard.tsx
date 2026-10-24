import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
import { RefreshCwIcon } from "lucide-react";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import {
  type BackendCost,
  type ExternalPricing,
  type ExternalQuota,
  type ExternalUsage,
  externalPricingQuery,
  externalQuotaQuery,
  externalUsageQuery,
  type GatewayProvider,
  type ManagementErrorClass,
  modelGatewayKeys,
  type ProviderCapability,
  providerCapabilitiesQuery,
} from "~/features/model-gateway/api";
import { formatDateTime, formatNumber } from "~/lib/format";

/** 管理能力词表（plan §6.1.1），徽标按此顺序显示。 */
const MANAGEMENT_CAPABILITIES = [
  "quota.read",
  "usage.read",
  "usage.reconcile",
  "pricing.read",
  "accounts.read",
  "routes.read",
  "routes.write",
  "tokens.issue",
  "oauth",
] as const;

type ExternalUsageCardProps = { tenant: string; provider: GatewayProvider };

/**
 * 外部连接的"额度与用量（后端上报，不用于结算）"（plan §6.1.1，D5 / D9）：能力徽标，以及能力可用时经 Gateway 实时读取的额度、用量与
 * 倍率。数字按后端的原始单位原样显示，不计入 OpenGent 账本；打开页面或点击刷新时才读取，不轮询。
 */
export function ExternalUsageCard({ tenant, provider }: ExternalUsageCardProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const qc = useQueryClient();
  const caps = useQuery(providerCapabilitiesQuery(tenant, provider.id));
  const supported = (name: string) =>
    caps.data?.items.some((c) => c.capability === name && c.status === "supported") ?? false;
  const quota = useQuery({
    ...externalQuotaQuery(tenant, provider.id),
    enabled: supported("quota.read"),
  });
  const usage = useQuery({
    ...externalUsageQuery(tenant, provider.id),
    enabled: supported("usage.read"),
  });
  const pricing = useQuery({
    ...externalPricingQuery(tenant, provider.id),
    enabled: supported("pricing.read"),
  });
  const anyRead = ["quota.read", "usage.read", "pricing.read"].some(supported);
  const management = (caps.data?.items ?? []).filter((c) =>
    (MANAGEMENT_CAPABILITIES as readonly string[]).includes(c.capability),
  );

  return (
    <Card data-testid="external-usage-card">
      <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
        <div className="flex flex-col gap-1.5">
          <CardTitle>{t("modelGateway:external.title")}</CardTitle>
          <CardDescription>{t("modelGateway:external.description")}</CardDescription>
        </div>
        {anyRead ? (
          <Button
            variant="outline"
            size="sm"
            onClick={() =>
              qc.invalidateQueries({
                queryKey: [...modelGatewayKeys.provider(tenant, provider.id), "external"],
              })
            }
          >
            <RefreshCwIcon data-icon="inline-start" />
            {t("modelGateway:external.refresh")}
          </Button>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-5 text-sm">
        {caps.isPending ? (
          <div className="flex flex-col gap-2" aria-busy="true">
            <Skeleton className="h-5 w-72" />
            <Skeleton className="h-16" />
          </div>
        ) : caps.isError ? (
          <ErrorAlert error={caps.error} />
        ) : (
          <>
            <ul
              className="flex flex-wrap gap-1.5"
              aria-label={t("modelGateway:external.capabilitiesLabel")}
            >
              {management.map((c) => (
                <li key={c.capability}>
                  <CapabilityBadge capability={c} />
                </li>
              ))}
            </ul>
            {!anyRead ? (
              <p className="text-muted-foreground" data-testid="external-usage-empty">
                {t("modelGateway:external.empty")}
              </p>
            ) : null}
            {supported("quota.read") ? (
              <Section title={t("modelGateway:external.quota.title")} query={quota}>
                {(r) => <QuotaView result={r} />}
              </Section>
            ) : null}
            {supported("usage.read") ? (
              <Section title={t("modelGateway:external.usage.title")} query={usage}>
                {(r) => <UsageView result={r} />}
              </Section>
            ) : null}
            {supported("pricing.read") ? (
              <Section title={t("modelGateway:external.pricing.title")} query={pricing}>
                {(r) => <PricingView result={r} />}
              </Section>
            ) : null}
          </>
        )}
      </CardContent>
    </Card>
  );
}

function CapabilityBadge({ capability: c }: { capability: ProviderCapability }) {
  const { t } = useTranslation("modelGateway");
  const name = t(`external.capabilities.${c.capability}`, { defaultValue: c.capability });
  const tier = c.tier ? t(`external.tiers.${c.tier}`) : "";
  const detail =
    c.status === "supported"
      ? t("external.badge.supported", { tier })
      : t("external.badge.unsupported", {
          reason: t(`external.reasons.${c.reason ?? "not_offered"}`),
          tier: tier || t("external.tiers.none"),
        });
  return (
    <Badge
      variant={c.status === "supported" ? "secondary" : "outline"}
      className={c.status === "supported" ? undefined : "text-muted-foreground line-through"}
      title={detail}
      aria-label={`${name}: ${detail}`}
    >
      {name}
    </Badge>
  );
}

type Result = { ok: boolean; error_class?: ManagementErrorClass; checked_at: string };

type SectionProps<T extends Result> = {
  title: string;
  query: UseQueryResult<T>;
  children: (r: T) => ReactNode;
};

function Section<T extends Result>({ title, query, children }: SectionProps<T>) {
  const { t } = useTranslation("modelGateway");
  return (
    <section className="flex flex-col gap-2" aria-label={title}>
      <h3 className="text-sm font-medium">{title}</h3>
      {query.isPending ? (
        <Skeleton className="h-12" aria-busy="true" />
      ) : query.isError ? (
        <ErrorAlert error={query.error} />
      ) : !query.data.ok ? (
        <p className="text-destructive" role="status">
          {t(`external.classes.${query.data.error_class ?? "internal"}`)}
        </p>
      ) : (
        children(query.data)
      )}
    </section>
  );
}

function Meta({
  report,
}: {
  report: { observed_at: string; backend_version?: string; warnings?: string[] };
}) {
  const { t } = useTranslation("modelGateway");
  return (
    <p className="text-xs text-muted-foreground">
      {t("external.observedAt", { time: formatDateTime(report.observed_at) })}
      {report.backend_version
        ? t("listSeparator") + t("external.backendVersion", { version: report.backend_version })
        : null}
      {report.warnings?.includes("version_mismatch") ? (
        <span className="text-destructive">
          {t("listSeparator")}
          {t("external.versionMismatch")}
        </span>
      ) : null}
    </p>
  );
}

function Rows({ rows }: { rows: [string, ReactNode][] }) {
  return (
    <dl className="grid grid-cols-1 gap-x-6 gap-y-2 sm:grid-cols-[max-content_1fr]">
      {rows.map(([label, value]) => (
        <div key={label} className="contents">
          <dt className="text-muted-foreground">{label}</dt>
          <dd className="min-w-0 tabular-nums">{value}</dd>
        </div>
      ))}
    </dl>
  );
}

function QuotaView({ result }: { result: ExternalQuota }) {
  const { t } = useTranslation("modelGateway");
  const q = result.quota;
  if (!q) return null;
  const unit = t(`external.units.${q.unit}`);
  const amount = (v?: string) => (v ? `${v} ${unit}` : "—");
  const rows: [string, ReactNode][] = [
    [t("external.quota.scope"), t(`external.quota.scopes.${q.scope}`)],
  ];
  if (q.unlimited) rows.push([t("external.quota.limit"), t("external.quota.unlimited")]);
  else rows.push([t("external.quota.limit"), amount(q.limit)]);
  rows.push([t("external.quota.used"), amount(q.used)]);
  if (!q.unlimited) rows.push([t("external.quota.remaining"), amount(q.remaining)]);
  if (q.key_status)
    rows.push([t("external.quota.keyStatus"), t(`external.keyStatus.${q.key_status}`)]);
  if (q.expires_at) rows.push([t("external.quota.expiresAt"), formatDateTime(q.expires_at)]);
  for (const w of q.windows ?? []) {
    rows.push([
      t("external.quota.window", { window: w.window }),
      t("external.quota.windowValue", { used: amount(w.used), limit: amount(w.limit) }),
    ]);
  }
  return (
    <div className="flex flex-col gap-2" data-testid="external-quota">
      <Rows rows={rows} />
      <Meta report={q} />
    </div>
  );
}

function costText(
  costs: BackendCost[] | undefined,
  unit: string,
  basis: (b: BackendCost["cost_basis"]) => string,
) {
  if (!costs?.length) return "—";
  return costs.map((c) => `${basis(c.cost_basis)} ${c.amount} ${unit}`).join(" · ");
}

function UsageView({ result }: { result: ExternalUsage }) {
  const { t } = useTranslation("modelGateway");
  const u = result.usage;
  if (!u) return null;
  const unit = t(`external.units.${u.unit}`);
  const tt = (b: BackendCost["cost_basis"]) => t(`external.costBasis.${b}`);
  return (
    <div className="flex flex-col gap-3" data-testid="external-usage">
      <Rows
        rows={u.totals.map((x) => [
          t(`external.usage.periods.${x.period}`),
          t("external.usage.figures", {
            requests: formatNumber(x.requests),
            tokens: formatNumber(x.total_tokens),
            cost: costText(x.costs, unit, tt),
          }),
        ])}
      />
      {u.models.length > 0 ? (
        <div className="flex flex-col gap-1">
          <p className="text-xs text-muted-foreground">
            {t("external.usage.models", { from: u.from, to: u.to })}
          </p>
          <Rows
            rows={u.models.map((m) => [
              m.model,
              t("external.usage.figures", {
                requests: formatNumber(m.requests),
                tokens: formatNumber(m.total_tokens),
                cost: costText(m.costs, unit, tt),
              }),
            ])}
          />
        </div>
      ) : (
        <p className="text-muted-foreground">{t("external.usage.noModels")}</p>
      )}
      <Meta report={u} />
    </div>
  );
}

function PricingView({ result }: { result: ExternalPricing }) {
  const { t } = useTranslation("modelGateway");
  const p = result.pricing;
  if (!p) return null;
  const rows: [string, ReactNode][] = p.multipliers.map((m) => [
    t(`external.pricing.kinds.${m.kind}`),
    `× ${m.value}`,
  ]);
  if (p.peak_window) {
    rows.push([
      t("external.pricing.peakWindow"),
      `${p.peak_window.start}–${p.peak_window.end}${p.peak_window.timezone ? ` (${p.peak_window.timezone})` : ""}`,
    ]);
  }
  return (
    <div className="flex flex-col gap-2" data-testid="external-pricing">
      <Rows rows={rows} />
      <Meta report={p} />
    </div>
  );
}
