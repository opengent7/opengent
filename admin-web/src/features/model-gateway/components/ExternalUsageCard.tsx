import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
import { RefreshCwIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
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
import {
  type AccountQuota,
  type BackendCost,
  type ExternalPricing,
  type ExternalQuota,
  type ExternalRoutes,
  type ExternalUsage,
  externalPricingQuery,
  externalQuotaQuery,
  externalRoutesQuery,
  externalUsageQuery,
  type GatewayProvider,
  type ManagementErrorClass,
  type ModelPricing,
  modelGatewayKeys,
  type ProviderCapability,
  providerCapabilitiesQuery,
  type UsageRequest,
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
 * 请求明细、价格与倍率、分组与可用模型。数字按后端的原始单位原样显示，不计入 OpenGent 账本；打开页面或点击刷新时才读取，不轮询。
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
  // 请求明细按后端请求 ID 筛选（New API 的 request_id，即 OpenGent 尝试记录的 backend_trace_id）。
  const [requestId, setRequestId] = useState("");
  const usage = useQuery({
    ...externalUsageQuery(tenant, provider.id, requestId),
    enabled: supported("usage.read"),
  });
  const pricing = useQuery({
    ...externalPricingQuery(tenant, provider.id),
    enabled: supported("pricing.read"),
  });
  const routes = useQuery({
    ...externalRoutesQuery(tenant, provider.id),
    enabled: supported("routes.read"),
  });
  const anyRead = ["quota.read", "usage.read", "pricing.read", "routes.read"].some(supported);
  const management = (caps.data?.items ?? []).filter((c) =>
    (MANAGEMENT_CAPABILITIES as readonly string[]).includes(c.capability),
  );

  return (
    <Card data-testid="external-usage-card">
      <CardHeader className="flex flex-row flex-wrap items-center justify-between gap-3">
        <CardTitle>{t("modelGateway:external.title")}</CardTitle>
        {anyRead ? (
          <Button
            variant="outline"
            size="sm"
            onClick={() => {
              // 只重读本卡片的四项；对账报告只在管理员点击生成时读取（产品决定 166）。
              for (const kind of ["quota", "usage", "pricing", "routes"] as const) {
                void qc.invalidateQueries({
                  queryKey: modelGatewayKeys.external(tenant, provider.id, kind),
                });
              }
            }}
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
                {(r) => (
                  <UsageView
                    result={r}
                    requestId={requestId}
                    onFilter={setRequestId}
                    reconcile={supported("usage.reconcile")}
                  />
                )}
              </Section>
            ) : null}
            {supported("pricing.read") ? (
              <Section title={t("modelGateway:external.pricing.title")} query={pricing}>
                {(r) => <PricingView result={r} />}
              </Section>
            ) : null}
            {supported("routes.read") ? (
              <Section title={t("modelGateway:external.routes.title")} query={routes}>
                {(r) => <RoutesView result={r} />}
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
  if (q.scope === "accounts") {
    return (
      <div className="flex flex-col gap-2" data-testid="external-quota">
        <AccountQuotas accounts={q.accounts ?? []} truncated={q.accounts_truncated ?? false} />
        <Meta report={q} />
      </div>
    );
  }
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
  const w = result.user_quota;
  return (
    <div className="flex flex-col gap-2" data-testid="external-quota">
      <Rows rows={rows} />
      <Meta report={q} />
      {w ? (
        <div className="flex flex-col gap-2" data-testid="external-wallet">
          <p className="text-xs font-medium">{t("external.quota.wallet")}</p>
          <Rows
            rows={[
              [
                t("external.quota.remaining"),
                w.remaining ? `${w.remaining} ${t(`external.units.${w.unit}`)}` : "—",
              ],
              [
                t("external.quota.used"),
                w.used ? `${w.used} ${t(`external.units.${w.unit}`)}` : "—",
              ],
            ]}
          />
        </div>
      ) : result.user_quota_error_class ? (
        <p className="text-xs text-destructive" role="status">
          {t("external.quota.walletError", {
            reason: t(`external.classes.${result.user_quota_error_class}`),
          })}
        </p>
      ) : null}
    </div>
  );
}

/** 各上游账户的额度水位（CLIProxyAPI，dedicated）：脱敏标签、供应商与上游响应头的原始水位（名称 = 值），按模型的另列。 */
function AccountQuotas({ accounts, truncated }: { accounts: AccountQuota[]; truncated: boolean }) {
  const { t } = useTranslation("modelGateway");
  const signals = (list: { name: string; value: string }[]) =>
    list.map((x) => `${x.name}=${x.value}`).join(t("listSeparator"));
  return (
    <div className="flex flex-col gap-2" data-testid="external-account-quotas">
      <p className="text-xs font-medium">{t("external.quota.accountsTitle")}</p>
      {accounts.length === 0 ? (
        <p className="text-muted-foreground">{t("external.quota.noAccounts")}</p>
      ) : (
        <Table aria-label={t("external.quota.accountsTitle")}>
          <TableHeader>
            <TableRow>
              <TableHead>{t("external.quota.account")}</TableHead>
              <TableHead>{t("external.quota.provider")}</TableHead>
              <TableHead>{t("external.quota.signals")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {accounts.map((a) => (
              <TableRow key={a.account_id}>
                <TableCell className="font-mono text-xs">{a.label || "—"}</TableCell>
                <TableCell>{a.provider || "—"}</TableCell>
                <TableCell className="font-mono text-xs break-all">
                  {signals(a.signals) || "—"}
                  {(a.models ?? []).map((m) => (
                    <span key={m.model} className="block">
                      {m.model}: {signals(m.signals)}
                    </span>
                  ))}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      {truncated ? (
        <p className="text-xs text-muted-foreground">{t("external.quota.accountsTruncated")}</p>
      ) : null}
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

type UsageViewProps = {
  result: ExternalUsage;
  requestId: string;
  onFilter: (requestId: string) => void;
  reconcile: boolean;
};

function UsageView({ result, requestId, onFilter, reconcile }: UsageViewProps) {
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
          u.request_counts_only
            ? t("external.usage.requestCounts", {
                requests: formatNumber(x.requests),
                failed: formatNumber(x.failed_requests ?? 0),
              })
            : t("external.usage.figures", {
                requests: formatNumber(x.requests),
                tokens: formatNumber(x.total_tokens),
                cost: costText(x.costs, unit, tt),
              }),
        ])}
      />
      {u.request_counts_only ? (
        <p className="text-xs text-muted-foreground">{t("external.usage.requestCountsOnly")}</p>
      ) : u.models.length > 0 ? (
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
      {u.total_tokens_only ? (
        <p className="text-xs text-muted-foreground">{t("external.usage.totalTokensOnly")}</p>
      ) : null}
      {reconcile && u.requests ? (
        <RequestsView
          requests={u.requests}
          truncated={u.requests_truncated ?? false}
          unit={unit}
          requestId={requestId}
          onFilter={onFilter}
        />
      ) : null}
      {result.requests_error_class ? (
        <p className="text-xs text-destructive" role="status">
          {t("external.requests.error", {
            reason: t(`external.classes.${result.requests_error_class}`),
          })}
        </p>
      ) : null}
      <Meta report={u} />
    </div>
  );
}

type RequestsViewProps = {
  requests: UsageRequest[];
  truncated: boolean;
  unit: string;
  requestId: string;
  onFilter: (requestId: string) => void;
};

/**
 * 后端日志中的最近请求（usage.reconcile）：只有请求 ID、时间、模型、分组、Token、扣除额度或按口径分列的费用、耗时与是否流式（Sub2API
 * 另有缓存 Token 与服务该请求的账户摘要）；可按请求 ID 筛选。
 */
function RequestsView({ requests, truncated, unit, requestId, onFilter }: RequestsViewProps) {
  const { t } = useTranslation("modelGateway");
  const [draft, setDraft] = useState(requestId);
  return (
    <div className="flex flex-col gap-2" data-testid="external-requests">
      <p className="text-xs font-medium">{t("external.requests.title")}</p>
      <form
        className="flex flex-wrap items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          onFilter(draft.trim());
        }}
      >
        <Input
          className="w-72 font-mono text-xs"
          aria-label={t("external.requests.filter")}
          placeholder={t("external.requests.filterPlaceholder")}
          value={draft}
          maxLength={128}
          onChange={(e) => setDraft(e.target.value)}
        />
        <Button type="submit" variant="outline" size="sm">
          {t("external.requests.apply")}
        </Button>
        {requestId ? (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => {
              setDraft("");
              onFilter("");
            }}
          >
            {t("external.requests.clear")}
          </Button>
        ) : null}
      </form>
      {requests.length === 0 ? (
        <p className="text-muted-foreground">{t("external.requests.empty")}</p>
      ) : (
        <Table aria-label={t("external.requests.title")}>
          <TableHeader>
            <TableRow>
              <TableHead>{t("external.requests.time")}</TableHead>
              <TableHead>{t("external.requests.requestId")}</TableHead>
              <TableHead>{t("external.requests.model")}</TableHead>
              <TableHead>{t("external.requests.group")}</TableHead>
              <TableHead className="text-right">{t("external.requests.tokens")}</TableHead>
              <TableHead className="text-right">{t("external.requests.quota")}</TableHead>
              <TableHead className="text-right">{t("external.requests.useTime")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {requests.map((r) => (
              <TableRow key={r.request_id}>
                <TableCell className="whitespace-nowrap">{formatDateTime(r.created_at)}</TableCell>
                <TableCell className="font-mono text-xs">{r.request_id}</TableCell>
                <TableCell>{r.model || "—"}</TableCell>
                <TableCell>{r.group || "—"}</TableCell>
                <TableCell className="text-right tabular-nums">
                  {t("external.requests.tokenValue", {
                    input: formatNumber(r.prompt_tokens),
                    output: formatNumber(r.completion_tokens),
                  })}
                  {r.cache_read_tokens || r.cache_write_tokens ? (
                    <span className="block text-xs text-muted-foreground">
                      {t("external.requests.cache", {
                        read: formatNumber(r.cache_read_tokens ?? 0),
                        write: formatNumber(r.cache_write_tokens ?? 0),
                      })}
                    </span>
                  ) : null}
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {r.costs?.length
                    ? costText(r.costs, unit, (b) => t(`external.costBasis.${b}`))
                    : r.quota
                      ? `${r.quota} ${unit}`
                      : "—"}
                  {r.account_id ? (
                    <span className="block font-mono text-xs text-muted-foreground">
                      {t("external.requests.account", { id: r.account_id })}
                    </span>
                  ) : null}
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {r.duration_ms
                    ? t("external.requests.durationValue", { n: formatNumber(r.duration_ms) })
                    : t(
                        r.is_stream
                          ? "external.requests.useTimeStream"
                          : "external.requests.useTimeValue",
                        {
                          n: r.use_time_seconds,
                        },
                      )}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      {truncated ? (
        <p className="text-xs text-muted-foreground">{t("external.requests.truncated")}</p>
      ) : null}
    </div>
  );
}

function PricingView({ result }: { result: ExternalPricing }) {
  const { t } = useTranslation("modelGateway");
  const p = result.pricing;
  if (!p) return null;
  const rows: [string, ReactNode][] = p.multipliers.map((m) => [
    m.group
      ? t("external.pricing.groupKind", { group: m.group })
      : t(`external.pricing.kinds.${m.kind}`),
    `× ${m.value}`,
  ]);
  if (p.peak_window) {
    rows.push([
      t("external.pricing.peakWindow"),
      `${p.peak_window.start}–${p.peak_window.end}${p.peak_window.timezone ? ` (${p.peak_window.timezone})` : ""}`,
    ]);
  }
  const models = p.models ?? [];
  return (
    <div className="flex flex-col gap-2" data-testid="external-pricing">
      {rows.length > 0 ? <Rows rows={rows} /> : null}
      {models.length > 0 ? (
        <div className="max-h-80 overflow-y-auto">
          <Table aria-label={t("external.pricing.models", { count: models.length })}>
            <TableHeader>
              <TableRow>
                <TableHead>{t("external.pricing.model")}</TableHead>
                <TableHead>{t("external.pricing.mode")}</TableHead>
                <TableHead>{t("external.pricing.params")}</TableHead>
                <TableHead>{t("external.pricing.groups")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {models.map((m) => (
                <TableRow key={m.model}>
                  <TableCell>{m.model}</TableCell>
                  <TableCell>{t(`external.pricing.modes.${m.billing_mode}`)}</TableCell>
                  <TableCell className="tabular-nums">
                    <PricingParams pricing={m} billingScope={p.billing_scope} />
                  </TableCell>
                  <TableCell>{m.groups?.join(t("listSeparator")) || "—"}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      ) : null}
      {rows.length === 0 && models.length === 0 ? (
        <p className="text-xs text-muted-foreground">{t("external.pricing.empty")}</p>
      ) : null}
      {p.models_truncated ? (
        <p className="text-xs text-muted-foreground">{t("external.pricing.truncated")}</p>
      ) : null}
      <Meta report={p} />
    </div>
  );
}

/** 一个模型的计费参数：按次价格、每百万输入 Token 美元单价，或模型 / 补全 / 缓存倍率。 */
function PricingParams({
  pricing: m,
  billingScope,
}: {
  pricing: ModelPricing;
  billingScope?: string;
}) {
  const { t } = useTranslation("modelGateway");
  if (m.billing_mode === "per_request") {
    return <>{t("external.pricing.price", { price: m.model_price ?? "—" })}</>;
  }
  const primary =
    billingScope === "usd_per_million_tokens"
      ? t("external.pricing.usdPerMillionInput", { price: m.model_ratio ?? "—" })
      : t("external.pricing.ratio", { ratio: m.model_ratio ?? "—" });
  const parts = [primary];
  if (m.completion_ratio)
    parts.push(t("external.pricing.completion", { ratio: m.completion_ratio }));
  if (m.cache_ratio) parts.push(t("external.pricing.cache", { ratio: m.cache_ratio }));
  if (m.cache_write_ratio) {
    parts.push(t("external.pricing.cacheWrite", { ratio: m.cache_write_ratio }));
  }
  return <>{parts.join(t("listSeparator"))}</>;
}

/** 后端的分组与可用模型（routes.read）：分组名与倍率（自动分组没有固定倍率），以及这些分组中启用的模型名。 */
function RoutesView({ result }: { result: ExternalRoutes }) {
  const { t } = useTranslation("modelGateway");
  const r = result.routes;
  if (!r) return null;
  return (
    <div className="flex flex-col gap-2" data-testid="external-routes">
      {r.groups.length > 0 ? (
        <Rows
          rows={r.groups.map((g) => [
            g.name,
            [
              g.auto ? t("external.routes.auto") : g.ratio ? `× ${g.ratio}` : "—",
              g.platform ? t("external.routes.platform", { platform: g.platform }) : null,
              g.status ? t("external.routes.status", { status: g.status }) : null,
            ]
              .filter(Boolean)
              .join(t("listSeparator")),
          ])}
        />
      ) : (
        <p className="text-muted-foreground">{t("external.routes.noGroups")}</p>
      )}
      <p className="text-xs text-muted-foreground">
        {t("external.routes.models", { count: r.models.length })}
      </p>
      {r.models.length > 0 ? (
        <ul className="flex flex-wrap gap-1.5" aria-label={t("external.routes.modelsLabel")}>
          {r.models.map((m) => (
            <li key={m}>
              <Badge variant="outline" className="font-mono">
                {m}
              </Badge>
            </li>
          ))}
        </ul>
      ) : (
        <p className="text-muted-foreground">{t("external.routes.noModels")}</p>
      )}
      {r.models_truncated ? (
        <p className="text-xs text-muted-foreground">{t("external.routes.truncated")}</p>
      ) : null}
      <Meta report={r} />
    </div>
  );
}
