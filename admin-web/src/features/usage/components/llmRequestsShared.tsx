import type { components } from "@opengent/sdk";
import type { ColumnDef } from "@tanstack/react-table";
import type { TFunction } from "i18next";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { RefreshCwIcon, SearchIcon, StethoscopeIcon, XIcon } from "~/components/icons";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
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
  type LlmErrorClass,
  type LlmRequestStatus,
} from "~/features/usage/search";
import type { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";
import { formatNumber } from "~/lib/format";

type LlmRequest = components["schemas"]["LlmUsageRequest"];
type LlmFailoverUsage = components["schemas"]["LlmFailoverUsage"];

const ALL = "__all__";
const DASH = "—";

const failoverTokens = (f: LlmFailoverUsage) =>
  (f.input_tokens ?? 0) +
  (f.output_tokens ?? 0) +
  (f.cache_read_tokens ?? 0) +
  (f.cache_write_tokens ?? 0);

function formatMemberDisplayName(label: string): string {
  const m = /^(.+?)\s*<[^>]+>$/.exec(label.trim());
  return m?.[1]?.trim() || label;
}

export type ActiveFilterChip = {
  key: string;
  label: string;
  onClear: () => void;
};

type BuildLlmRequestColumnsOptions = {
  t: TFunction<["llmUsage", "status", "common"]>;
  locale: string;
  timeZone: string;
  includeMember?: boolean;
  includeFirstByte?: boolean;
  showDetailedMetadata?: boolean;
  canInspectRequest?: (r: LlmRequest) => boolean;
  onInspect?: (r: LlmRequest) => void;
};

export function buildLlmRequestColumns({
  t,
  locale,
  timeZone,
  includeMember = false,
  includeFirstByte = false,
  showDetailedMetadata = false,
  canInspectRequest,
  onInspect,
}: BuildLlmRequestColumnsOptions): ColumnDef<LlmRequest>[] {
  const num = (v: number | undefined) => (v === undefined ? DASH : formatNumber(v, locale));
  const right = (label: string) => ({ label, className: "text-right tabular-nums" });
  const appLabel = (r: LlmRequest) => {
    if (r.app) return t(`llmUsage:requests.apps.${r.app}`);
    if (r.client_protocol) return t(`llmUsage:requests.protocols.${r.client_protocol}`);
    return t(`llmUsage:requests.paths.${r.protocol_path}`);
  };

  return [
    {
      id: "project",
      header: t("llmUsage:requests.columns.project"),
      meta: { label: t("llmUsage:requests.columns.project") },
      cell: ({ row }) => (
        <span className="block max-w-32 truncate" title={row.original.project_label}>
          {row.original.project_label}
        </span>
      ),
    },
    ...(includeMember
      ? [
          {
            id: "member",
            header: t("llmUsage:requests.columns.member"),
            meta: { label: t("llmUsage:requests.columns.member") },
            cell: ({ row }) => {
              const display = formatMemberDisplayName(row.original.member_label);
              return (
                <span className="block max-w-40 truncate" title={row.original.member_label}>
                  {display}
                </span>
              );
            },
          } satisfies ColumnDef<LlmRequest>,
        ]
      : []),
    {
      id: "time",
      header: t("llmUsage:requests.columns.time"),
      meta: {
        label: t("llmUsage:requests.columns.time"),
        className: "tabular-nums whitespace-nowrap",
      },
      cell: ({ row }) => formatRequestTime(row.original.occurred_at, locale, timeZone),
    },
    {
      id: "app",
      header: t("llmUsage:requests.columns.app"),
      meta: { label: t("llmUsage:requests.columns.app") },
      cell: ({ row: { original: r } }) =>
        showDetailedMetadata ? (
          <div className="flex flex-col items-start gap-0.5">
            <span>{appLabel(r)}</span>
            {(r.web_search_requests ?? 0) > 0 ? (
              <Badge variant="outline" className="text-xs font-normal tabular-nums">
                {t("llmUsage:metrics.webSearchSub", {
                  count: formatNumber(r.web_search_requests ?? 0, locale),
                })}
              </Badge>
            ) : null}
          </div>
        ) : (
          appLabel(r)
        ),
    },
    {
      id: "model",
      header: t("llmUsage:requests.columns.model"),
      meta: { label: t("llmUsage:requests.columns.model") },
      cell: ({ row: { original: r } }) => {
        const model = r.requested_model ?? r.served_model;
        const routingLine = showDetailedMetadata
          ? [r.provider_label, r.route_group_label].filter(Boolean).join(" / ")
          : "";
        return (
          <div className="flex flex-col gap-0.5">
            <span className="font-mono text-xs">{model ?? DASH}</span>
            {r.requested_model && r.served_model && r.served_model !== r.requested_model ? (
              <span className="font-mono text-xs text-muted-foreground">
                {t("llmUsage:requests.servedBy", { model: r.served_model })}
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
      header: t("llmUsage:requests.columns.input"),
      meta: right(t("llmUsage:requests.columns.input")),
      cell: ({ row }) => num(row.original.input_tokens),
    },
    {
      id: "output",
      header: t("llmUsage:requests.columns.output"),
      meta: right(t("llmUsage:requests.columns.output")),
      cell: ({ row: { original: r } }) => (
        <div className="flex flex-col items-end">
          <span>{num(r.output_tokens)}</span>
          {(r.reasoning_tokens ?? 0) > 0 ? (
            <span className="text-xs text-muted-foreground">
              {t("llmUsage:metrics.reasoningSub", {
                tokens: formatNumber(r.reasoning_tokens ?? 0, locale),
              })}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "cache_read",
      header: t("llmUsage:requests.columns.cacheRead"),
      meta: right(t("llmUsage:requests.columns.cacheRead")),
      cell: ({ row: { original: r } }) => {
        const rate = cacheHitRate(r.input_tokens, r.cache_read_tokens, r.cache_write_tokens);
        return (
          <div className="flex flex-col items-end">
            <span>{num(r.cache_read_tokens)}</span>
            {rate !== null && (r.cache_read_tokens ?? 0) > 0 ? (
              <span className="text-xs text-muted-foreground">{formatPercent(rate, locale)}</span>
            ) : null}
            {showDetailedMetadata && (r.cache_write_tokens ?? 0) > 0 ? (
              <span className="text-xs text-muted-foreground">
                {t("llmUsage:metrics.cacheWriteSub", {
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
      header: t("llmUsage:requests.columns.cost"),
      meta: right(t("llmUsage:requests.columns.cost")),
      cell: ({ row: { original: r } }) => {
        const failover = showDetailedMetadata ? r.failover_usage?.cost_usd : undefined;
        const isSubscription = r.cost_status === "subscription";
        return (
          <div className="flex flex-col items-end gap-0.5">
            {isSubscription ? (
              <Badge variant="secondary" className="text-xs font-normal">
                {t("llmUsage:cost.subscriptionBadge")}
              </Badge>
            ) : (
              <span>{r.cost_usd ? formatCurrency(r.cost_usd, locale) : DASH}</span>
            )}
            {failover ? (
              <span className="text-xs text-muted-foreground">
                {t("llmUsage:requests.failoverCost", { amount: formatCurrency(failover, locale) })}
              </span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "speed",
      header: t("llmUsage:requests.columns.speed"),
      meta: right(t("llmUsage:requests.columns.speed")),
      cell: ({ row }) =>
        row.original.tokens_per_second === undefined
          ? DASH
          : formatSpeed(row.original.tokens_per_second, locale),
    },
    ...(includeFirstByte
      ? [
          {
            id: "first_byte",
            header: t("llmUsage:requests.columns.firstByte"),
            meta: right(t("llmUsage:requests.columns.firstByte")),
            cell: ({ row }) =>
              row.original.first_byte_ms === undefined
                ? DASH
                : formatDuration(row.original.first_byte_ms, locale),
          } satisfies ColumnDef<LlmRequest>,
        ]
      : []),
    {
      id: "latency",
      header: t("llmUsage:requests.columns.latency"),
      meta: right(t("llmUsage:requests.columns.latency")),
      cell: ({ row }) => formatDuration(row.original.latency_ms, locale),
    },
    {
      id: "status",
      header: t("llmUsage:requests.columns.status"),
      meta: { label: t("llmUsage:requests.columns.status") },
      cell: ({ row: { original: r } }) => (
        <div className="flex flex-col items-start gap-0.5">
          <StatusBadge kind="llmRequest" status={r.status} />
          {r.error_class !== "none" ? (
            <span className="text-xs text-muted-foreground tabular-nums">
              {t(`llmUsage:requests.errorClasses.${r.error_class}`)} / {r.status_code}
            </span>
          ) : null}
          {showDetailedMetadata && (r.attempt_count ?? 0) > 1 ? (
            <span className="text-xs text-muted-foreground tabular-nums">
              {t("llmUsage:requests.attempts", { count: r.attempt_count })}
              {r.failover_usage && r.failover_usage.usage_reported_count > 0
                ? ` / ${t("llmUsage:requests.failoverTokens", { tokens: formatNumber(failoverTokens(r.failover_usage), locale) })}`
                : ""}
            </span>
          ) : null}
          {canInspectRequest && onInspect && canInspectRequest(r) ? (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="mt-0.5 h-6 px-1.5 text-xs"
              onClick={() => onInspect(r)}
            >
              <StethoscopeIcon data-icon="inline-start" />
              {t("llmUsage:requests.diagnostics.trigger")}
            </Button>
          ) : null}
        </div>
      ),
    },
  ];
}

type LlmRequestsToolbarProps = {
  leadingFilters?: ReactNode;
  extraFilters?: ReactNode;
  modelInput: ReturnType<typeof useSyncedDebouncedFilter>;
  status: LlmRequestStatus | undefined;
  errorClass: LlmErrorClass | undefined;
  retried: boolean | undefined;
  autoRefresh: boolean;
  isFetching: boolean;
  onStatusChange: (status: LlmRequestStatus | undefined) => void;
  onErrorClassChange: (errorClass: LlmErrorClass | undefined) => void;
  onToggleRetried: () => void;
  onToggleAutoRefresh: () => void;
  chips: readonly ActiveFilterChip[];
  hasFilters: boolean;
  onReset: () => void;
  note?: ReactNode;
};

export function LlmRequestsToolbar({
  leadingFilters,
  extraFilters,
  modelInput,
  status,
  errorClass,
  retried,
  autoRefresh,
  isFetching,
  onStatusChange,
  onErrorClassChange,
  onToggleRetried,
  onToggleAutoRefresh,
  chips,
  hasFilters,
  onReset,
  note,
}: LlmRequestsToolbarProps) {
  const { t } = useTranslation(["llmUsage", "status", "common"]);

  return (
    <div className="flex flex-wrap items-center gap-2">
      {leadingFilters}
      <InputGroup className="w-56">
        <InputGroupInput
          aria-label={t("llmUsage:requests.filters.model")}
          placeholder={t("llmUsage:requests.filters.modelPlaceholder")}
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
        label={t("llmUsage:requests.filters.status")}
        value={status ?? ALL}
        options={[
          { value: ALL, label: t("llmUsage:requests.filters.allStatuses") },
          ...LLM_REQUEST_STATUSES.map((value) => ({
            value,
            label: t(`status:llmRequest.${value}`),
          })),
        ]}
        onChange={(value) => onStatusChange(LLM_REQUEST_STATUSES.find((s) => s === value))}
      />
      <OptionSelect
        className="w-40"
        label={t("llmUsage:requests.filters.errorClass")}
        value={errorClass ?? ALL}
        options={[
          { value: ALL, label: t("llmUsage:requests.filters.allErrorClasses") },
          ...LLM_ERROR_CLASSES.map((value) => ({
            value,
            label: t(`llmUsage:requests.errorClasses.${value}`),
          })),
        ]}
        onChange={(value) => onErrorClassChange(LLM_ERROR_CLASSES.find((e) => e === value))}
      />
      {extraFilters}
      <Button
        type="button"
        variant={retried ? "secondary" : "outline"}
        size="sm"
        onClick={onToggleRetried}
      >
        {t("llmUsage:requests.filters.retriedOnly")}
      </Button>
      <Button
        type="button"
        variant={autoRefresh ? "secondary" : "outline"}
        size="sm"
        onClick={onToggleAutoRefresh}
      >
        <RefreshCwIcon
          data-icon="inline-start"
          className={autoRefresh && isFetching ? "animate-spin" : undefined}
        />
        {t("llmUsage:requests.filters.autoRefresh")}
      </Button>
      {chips.map((chip) => (
        <Badge key={chip.key} variant="secondary" className="gap-1 font-mono text-xs">
          <span>{chip.label}</span>
          <button
            type="button"
            aria-label={`${t("common:actions.clear")} ${chip.label}`}
            className="rounded-xs hover:text-destructive focus-visible:ring-2 focus-visible:ring-ring"
            onClick={chip.onClear}
          >
            <XIcon className="size-3" />
          </button>
        </Badge>
      ))}
      {hasFilters ? (
        <Button type="button" variant="ghost" size="sm" onClick={onReset}>
          {t("common:actions.resetFilters")}
        </Button>
      ) : null}
      {note}
    </div>
  );
}
