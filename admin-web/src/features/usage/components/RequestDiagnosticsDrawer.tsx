import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ApiError } from "~/api/client";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { llmRequestAttemptsQuery, llmRequestPayloadQuery } from "~/features/usage/api";
import { formatCurrency, formatDuration } from "~/features/usage/format";
import { useRowWindow } from "~/hooks/useRowWindow";
import { formatBytes, formatNumber } from "~/lib/format";

type LlmRequest = components["schemas"]["LlmUsageRequest"];
type LlmRequestAttempt = components["schemas"]["LlmRequestAttempt"];
type LlmRequestPayload = components["schemas"]["LlmRequestPayload"];
type PiiRecord = LlmRequestPayload["pii_records"][number];

const PREVIEW_INITIAL_BYTES = 8_192;
const PREVIEW_STEP_BYTES = 32_768;
const PII_VIRTUAL_THRESHOLD = 40;
const PII_ROW_HEIGHT = 32;
const PII_VIEWPORT_HEIGHT = 320;
const ATTEMPTS_BATCH_SIZE = 30;

const sharedTextEncoder = new TextEncoder();

function utf8CodePointBytes(cp: number): number {
  if (cp <= 0x7f) return 1;
  if (cp <= 0x7ff) return 2;
  if (cp <= 0xffff) return 3;
  return 4;
}

export function utf8ByteLength(text: string): number {
  if (text.length === 0) return 0;
  return sharedTextEncoder.encode(text).byteLength;
}

export function sliceUtf8Bytes(
  text: string,
  maxBytes: number,
): { text: string; bytes: number; truncated: boolean } {
  let bytes = 0;
  let end = 0;
  while (end < text.length) {
    const cp = text.codePointAt(end)!;
    const stepBytes = utf8CodePointBytes(cp);
    if (bytes + stepBytes > maxBytes) {
      return { text: text.slice(0, end), bytes, truncated: true };
    }
    bytes += stepBytes;
    end += cp > 0xffff ? 2 : 1;
  }
  return { text, bytes, truncated: false };
}

type RequestDiagnosticsDrawerProps = {
  tenantId: string;
  tenantSlug: string;
  request: LlmRequest | null;
  onClose: () => void;
};

type AttemptsTimelineProps = {
  items: readonly LlmRequestAttempt[];
  tenantSlug: string;
  locale: string;
  onClose: () => void;
};

function AttemptsTimeline({ items, tenantSlug, locale, onClose }: AttemptsTimelineProps) {
  const { t } = useTranslation("common");
  const [visibleCount, setVisibleCount] = useState(ATTEMPTS_BATCH_SIZE);
  const shownCount = Math.min(items.length, visibleCount);
  const visibleItems = shownCount < items.length ? items.slice(0, shownCount) : items;

  return (
    <div className="flex flex-col gap-3" data-testid="request-attempts-timeline">
      {visibleItems.map((attempt) => (
        <AttemptCard
          key={attempt.attempt_id}
          attempt={attempt}
          tenantSlug={tenantSlug}
          locale={locale}
          onClose={onClose}
        />
      ))}
      {shownCount < items.length ? (
        <div className="flex items-center justify-between gap-2 rounded-lg border bg-muted/20 px-3 py-2 text-xs text-muted-foreground">
          <span className="tabular-nums">
            {t("table.showingOf", { shown: shownCount, total: items.length })}
          </span>
          <Button
            type="button"
            variant="outline"
            size="xs"
            onClick={() => setVisibleCount((n) => Math.min(items.length, n + ATTEMPTS_BATCH_SIZE))}
          >
            {t("actions.showMore")}
          </Button>
        </div>
      ) : null}
    </div>
  );
}

type AttemptCardProps = {
  attempt: LlmRequestAttempt;
  tenantSlug: string;
  locale: string;
  onClose: () => void;
};

function AttemptCard({ attempt, tenantSlug, locale, onClose }: AttemptCardProps) {
  const { t } = useTranslation(["llmUsage", "status"]);
  return (
    <div className="flex flex-col gap-2.5 rounded-lg border bg-card p-3.5 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <Badge variant="outline" className="tabular-nums">
            {t("llmUsage:requests.diagnostics.attemptLabel", {
              no: attempt.attempt_no,
            })}
          </Badge>
          <StatusBadge kind="llmRequest" status={attempt.status} />
          {attempt.status_code ? (
            <Badge variant="secondary" className="font-mono tabular-nums">
              {t("llmUsage:requests.diagnostics.httpCode", {
                code: attempt.status_code,
              })}
            </Badge>
          ) : null}
          {attempt.error_class && attempt.error_class !== "none" ? (
            <span className="text-destructive">
              {t(`llmUsage:requests.errorClasses.${attempt.error_class}` as never)}
            </span>
          ) : null}
        </div>
        {attempt.route_group_id ? (
          <Button
            variant="ghost"
            size="sm"
            className="h-6 px-2 text-xs"
            nativeButton={false}
            render={
              <Link
                to="/t/$tenantSlug/config/route-groups/$routeGroupId"
                params={{ tenantSlug, routeGroupId: attempt.route_group_id }}
                search={{ tab: "health" }}
                onClick={onClose}
              />
            }
          >
            {t("llmUsage:requests.diagnostics.openRouteGroup")}
          </Button>
        ) : null}
      </div>

      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-muted-foreground">
        {attempt.provider_id ? (
          <Link
            to="/t/$tenantSlug/config/model-gateway/$providerId"
            params={{ tenantSlug, providerId: attempt.provider_id }}
            onClick={onClose}
            className="font-medium text-foreground hover:text-primary hover:underline"
          >
            {attempt.provider_name || attempt.provider_id}
          </Link>
        ) : (
          <span className="font-medium text-foreground">
            {attempt.provider_name || attempt.provider_id}
          </span>
        )}
        {attempt.account_label || attempt.account_id ? (
          <span>{attempt.account_label || attempt.account_id}</span>
        ) : null}
        {attempt.route_group_name ? <span>{attempt.route_group_name}</span> : null}
        {attempt.first_byte_ms !== undefined ? (
          <span className="tabular-nums">
            {t("llmUsage:requests.diagnostics.firstByte", {
              ms: formatDuration(attempt.first_byte_ms, locale),
            })}
          </span>
        ) : null}
        {attempt.latency_ms !== undefined ? (
          <span className="tabular-nums">
            {t("llmUsage:requests.diagnostics.latency", {
              ms: formatDuration(attempt.latency_ms, locale),
            })}
          </span>
        ) : null}
      </div>

      {attempt.input_tokens !== undefined ||
      attempt.output_tokens !== undefined ||
      attempt.cost_usd ? (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 rounded bg-muted/30 px-2.5 py-1.5 text-xs text-muted-foreground tabular-nums">
          {attempt.input_tokens !== undefined || attempt.output_tokens !== undefined ? (
            <span>
              {t("llmUsage:requests.diagnostics.tokensLine", {
                in: formatNumber(attempt.input_tokens ?? 0, locale),
                out: formatNumber(attempt.output_tokens ?? 0, locale),
              })}
            </span>
          ) : null}
          {(attempt.cache_read_tokens ?? 0) > 0 ? (
            <span>
              {t("llmUsage:requests.diagnostics.cacheRead", {
                tokens: formatNumber(attempt.cache_read_tokens ?? 0, locale),
              })}
            </span>
          ) : null}
          {(attempt.cache_write_tokens ?? 0) > 0 ? (
            <span>
              {t("llmUsage:requests.diagnostics.cacheWrite", {
                tokens: formatNumber(attempt.cache_write_tokens ?? 0, locale),
              })}
            </span>
          ) : null}
          {(attempt.reasoning_tokens ?? 0) > 0 ? (
            <span>
              {t("llmUsage:requests.diagnostics.reasoning", {
                tokens: formatNumber(attempt.reasoning_tokens ?? 0, locale),
              })}
            </span>
          ) : null}
          {(attempt.web_search_requests ?? 0) > 0 ? (
            <span>
              {t("llmUsage:requests.diagnostics.webSearch", {
                count: formatNumber(attempt.web_search_requests ?? 0, locale),
              })}
            </span>
          ) : null}
          {attempt.cost_usd ? (
            <span className="font-medium text-foreground">
              {t("llmUsage:requests.diagnostics.cost", {
                amount: formatCurrency(attempt.cost_usd, locale),
              })}
            </span>
          ) : null}
        </div>
      ) : null}

      <div className="flex flex-wrap items-center gap-1.5">
        {attempt.continuation ? (
          <Badge variant="secondary" className="text-xs font-normal">
            {t("llmUsage:requests.diagnostics.continuationTag")}
          </Badge>
        ) : null}
        {attempt.wrote ? (
          <Badge variant="outline" className="text-xs font-normal">
            {t("llmUsage:requests.diagnostics.wroteBody")}
          </Badge>
        ) : null}
        {attempt.content_route_source === "rule" ? (
          <Badge variant="secondary" className="text-xs font-normal">
            {t("llmUsage:requests.diagnostics.contentRouteRule")}
          </Badge>
        ) : attempt.content_route_source === "decision_model" ? (
          <Badge variant="secondary" className="text-xs font-normal">
            {t("llmUsage:requests.diagnostics.contentRouteDecision")}
          </Badge>
        ) : null}
        {attempt.content_route_rule_id ? (
          <Badge variant="outline" className="font-mono text-xs font-normal">
            {t("llmUsage:requests.diagnostics.contentRouteRuleId", {
              id: attempt.content_route_rule_id,
            })}
          </Badge>
        ) : null}
        {attempt.content_route_confidence ? (
          <Badge variant="outline" className="text-xs font-normal">
            {t(
              `llmUsage:requests.diagnostics.contentRouteConfidence.${attempt.content_route_confidence}` as never,
            )}
          </Badge>
        ) : null}
        {attempt.matched_policy_ids.length > 0 ? (
          <Badge variant="outline" className="font-mono text-xs font-normal">
            {t("llmUsage:requests.diagnostics.matchedPolicies")}:{" "}
            {attempt.matched_policy_ids.join(", ")}
          </Badge>
        ) : null}
      </div>

      {attempt.backend_trace_id ? (
        <div className="flex items-center justify-between gap-2 rounded bg-muted/40 px-2.5 py-1.5">
          <span className="truncate font-mono text-xs text-muted-foreground">
            {t("llmUsage:requests.diagnostics.traceId")}: {attempt.backend_trace_id}
          </span>
          <CopyButton
            value={attempt.backend_trace_id}
            label={t("llmUsage:requests.diagnostics.traceId")}
            textLabel={t("llmUsage:requests.diagnostics.copyTrace")}
            successToast={t("llmUsage:requests.diagnostics.traceCopied")}
            showLabel
            size="sm"
            className="h-6 px-2 text-xs"
          />
        </div>
      ) : null}
    </div>
  );
}

function PiiRecordsTable({ records }: { records: readonly PiiRecord[] }) {
  const { t } = useTranslation("llmUsage");
  const {
    range,
    ref: scroller,
    enabled: virtualEnabled,
  } = useRowWindow<HTMLDivElement>(
    records.length,
    PII_ROW_HEIGHT,
    PII_VIEWPORT_HEIGHT,
    PII_VIRTUAL_THRESHOLD,
  );
  const visibleRecords = virtualEnabled ? records.slice(range.startIndex, range.endIndex) : records;

  return (
    <div className="flex flex-col gap-1.5 rounded-lg border p-3">
      <span className="font-medium">{t("requests.diagnostics.piiAuditHeading")}</span>
      <div
        ref={virtualEnabled ? scroller : undefined}
        data-testid="pii-records-scroller"
        className={virtualEnabled ? "max-h-80 overflow-x-auto overflow-y-auto" : "overflow-x-auto"}
      >
        <table className="w-full text-left text-xs">
          <thead className={virtualEnabled ? "sticky top-0 z-10 bg-card" : undefined}>
            <tr className="border-b text-muted-foreground">
              <th className="py-1 pr-2 font-medium">{t("requests.diagnostics.piiCategory")}</th>
              <th className="py-1 pr-2 font-medium">{t("requests.diagnostics.piiPlaceholder")}</th>
              <th className="py-1 pr-2 font-medium">{t("requests.diagnostics.piiMasked")}</th>
              <th className="py-1 text-right font-medium">{t("requests.diagnostics.piiCount")}</th>
            </tr>
          </thead>
          <tbody>
            {virtualEnabled && range.topSpacer > 0 ? (
              <tr aria-hidden="true">
                <td colSpan={4} style={{ height: range.topSpacer, padding: 0 }} />
              </tr>
            ) : null}
            {visibleRecords.map((rec) => (
              <tr
                key={rec.placeholder}
                className="border-b last:border-b-0"
                style={virtualEnabled ? { height: PII_ROW_HEIGHT } : undefined}
              >
                <td className="py-1 pr-2 font-mono">{rec.category}</td>
                <td className="py-1 pr-2 font-mono text-muted-foreground">{rec.placeholder}</td>
                <td className="py-1 pr-2 font-mono">{rec.masked_original}</td>
                <td className="py-1 text-right tabular-nums">{rec.count}</td>
              </tr>
            ))}
            {virtualEnabled && range.bottomSpacer > 0 ? (
              <tr aria-hidden="true">
                <td colSpan={4} style={{ height: range.bottomSpacer, padding: 0 }} />
              </tr>
            ) : null}
          </tbody>
        </table>
      </div>
    </div>
  );
}

type PayloadBodyPreviewProps = {
  heading: string;
  body: string;
  truncated: boolean;
  testId: string;
  variant?: "default" | "destructive";
};

function PayloadBodyPreview({
  heading,
  body,
  truncated,
  testId,
  variant = "default",
}: PayloadBodyPreviewProps) {
  const { t, i18n } = useTranslation(["llmUsage", "common"]);
  const locale = i18n.language;
  const [maxBytes, setMaxBytes] = useState(PREVIEW_INITIAL_BYTES);
  const totalBytes = utf8ByteLength(body);
  const sliced =
    totalBytes > maxBytes
      ? sliceUtf8Bytes(body, maxBytes)
      : { text: body, bytes: totalBytes, truncated: false };
  const isDestructive = variant === "destructive";

  return (
    <div
      className={
        isDestructive
          ? "flex flex-col gap-1.5 rounded-lg border border-destructive/40 bg-destructive/5 p-3"
          : "flex flex-col gap-1.5 rounded-lg border bg-muted/20 p-3"
      }
      data-testid={testId}
    >
      <div className="flex items-center justify-between gap-2">
        <span className={isDestructive ? "font-medium text-destructive" : "font-medium"}>
          {heading}
        </span>
        <div className="flex items-center gap-1.5">
          {truncated ? (
            <Badge variant="outline" className="text-xs">
              {t("llmUsage:requests.diagnostics.truncated")}
            </Badge>
          ) : null}
          <CopyButton value={body} label={heading} className="size-6" />
        </div>
      </div>
      <pre
        className={
          isDestructive
            ? "max-h-36 overflow-auto font-mono text-xs whitespace-pre-wrap break-all"
            : "max-h-48 overflow-auto font-mono text-xs whitespace-pre-wrap break-all"
        }
      >
        {sliced.text}
      </pre>
      {sliced.truncated ? (
        <div className="flex flex-wrap items-center justify-between gap-2 border-t pt-2 text-xs text-muted-foreground">
          <span className="tabular-nums">
            {t("llmUsage:requests.diagnostics.previewShowing", {
              shown: `${formatNumber(sliced.bytes, locale)} B`,
              total: `${formatNumber(totalBytes, locale)} B`,
            })}
          </span>
          <div className="flex items-center gap-1.5">
            <Button
              type="button"
              variant="outline"
              size="xs"
              onClick={() => setMaxBytes((n) => Math.min(totalBytes, n + PREVIEW_STEP_BYTES))}
            >
              {t("common:actions.showMore")}
            </Button>
            <Button type="button" variant="ghost" size="xs" onClick={() => setMaxBytes(totalBytes)}>
              {t("llmUsage:requests.diagnostics.showAll")}
            </Button>
          </div>
        </div>
      ) : null}
    </div>
  );
}

export function RequestDiagnosticsDrawer({
  tenantId,
  tenantSlug,
  request,
  onClose,
}: RequestDiagnosticsDrawerProps) {
  const { t, i18n } = useTranslation(["llmUsage", "status", "common"]);
  const locale = i18n.language;
  const [loadedPayloadFor, setLoadedPayloadFor] = useState<string | null>(null);
  const payloadEnabled = Boolean(request && loadedPayloadFor === request.request_id);

  const query = useQuery({
    ...llmRequestAttemptsQuery(tenantId, request?.request_id ?? ""),
    enabled: Boolean(request),
  });
  const payloadQuery = useQuery({
    ...llmRequestPayloadQuery(tenantId, request?.request_id ?? ""),
    enabled: payloadEnabled,
  });

  return (
    <Sheet open={request !== null} onOpenChange={(o) => !o && onClose()}>
      <SheetContent side="right" className="flex w-full flex-col p-0 sm:max-w-xl">
        <SheetHeader className="border-b">
          <SheetTitle>{t("llmUsage:requests.diagnostics.title")}</SheetTitle>
          <SheetDescription>{t("llmUsage:requests.diagnostics.description")}</SheetDescription>
        </SheetHeader>
        <div className="flex flex-1 flex-col gap-4 overflow-y-auto p-6">
          {request ? (
            <div className="flex flex-col gap-2 rounded-lg bg-muted/30 px-3.5 py-2.5 text-xs">
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-mono font-medium">
                  {request.requested_model ?? request.served_model ?? "—"}
                </span>
                <StatusBadge kind="llmRequest" status={request.status} />
                {request.stream ? (
                  <span className="text-xs text-muted-foreground">
                    {t("llmUsage:requests.diagnostics.streamTag")}
                  </span>
                ) : null}
                {request.stop_reason ? (
                  <span className="font-mono text-xs text-muted-foreground">
                    {t("llmUsage:requests.diagnostics.stopReason", { reason: request.stop_reason })}
                  </span>
                ) : null}
                <span className="text-muted-foreground tabular-nums">
                  {t("llmUsage:requests.diagnostics.latency", {
                    ms: formatDuration(request.latency_ms, locale),
                  })}
                </span>
                {request.first_byte_ms !== undefined ? (
                  <span className="text-muted-foreground tabular-nums">
                    {t("llmUsage:requests.diagnostics.firstByte", {
                      ms: formatDuration(request.first_byte_ms, locale),
                    })}
                  </span>
                ) : null}
              </div>
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-muted-foreground">
                {request.provider_label ? <span>{request.provider_label}</span> : null}
                {request.route_group_label ? <span>{request.route_group_label}</span> : null}
                {request.bytes_in !== undefined || request.bytes_out !== undefined ? (
                  <span className="tabular-nums">
                    {t("llmUsage:requests.diagnostics.bytes", {
                      in: formatBytes(request.bytes_in ?? 0),
                      out: formatBytes(request.bytes_out ?? 0),
                    })}
                  </span>
                ) : null}
                {(request.web_search_requests ?? 0) > 0 ? (
                  <span className="tabular-nums">
                    {t("llmUsage:requests.diagnostics.webSearch", {
                      count: formatNumber(request.web_search_requests ?? 0, locale),
                    })}
                  </span>
                ) : null}
                {request.virtual_key_id ? (
                  <span className="inline-flex items-center gap-1 font-mono">
                    {t("llmUsage:requests.diagnostics.virtualKey", { id: request.virtual_key_id })}
                    <CopyButton
                      value={request.virtual_key_id}
                      label={request.virtual_key_id}
                      className="size-4"
                    />
                  </span>
                ) : null}
                <span className="inline-flex items-center gap-1 font-mono">
                  {t("llmUsage:requests.diagnostics.requestId", { id: request.request_id })}
                  <CopyButton
                    value={request.request_id}
                    label={request.request_id}
                    className="size-4"
                  />
                </span>
                {request.session_hash ? (
                  <span className="font-mono">
                    {t("llmUsage:requests.diagnostics.sessionHash", { hash: request.session_hash })}
                  </span>
                ) : null}
              </div>
              {request.system_bytes !== undefined ||
              request.tools_bytes !== undefined ||
              request.messages_bytes !== undefined ? (
                <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground tabular-nums">
                  <span>
                    {t("llmUsage:requests.diagnostics.contextSegments", {
                      system: formatBytes(request.system_bytes ?? 0),
                      tools: formatBytes(request.tools_bytes ?? 0),
                      messages: formatBytes(request.messages_bytes ?? 0),
                    })}
                  </span>
                </div>
              ) : null}
            </div>
          ) : null}

          {query.isPending ? (
            <div className="flex flex-col gap-3" aria-busy="true">
              <Skeleton className="h-24 rounded-lg" />
              <Skeleton className="h-24 rounded-lg" />
            </div>
          ) : query.isError ? (
            <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
          ) : (query.data?.items.length ?? 0) === 0 ? (
            <p className="rounded-lg bg-muted/30 p-6 text-center text-xs text-muted-foreground">
              {t("llmUsage:requests.diagnostics.empty")}
            </p>
          ) : (
            <AttemptsTimeline
              key={request?.request_id ?? ""}
              items={query.data!.items}
              tenantSlug={tenantSlug}
              locale={locale}
              onClose={onClose}
            />
          )}

          {request ? (
            <div className="flex flex-col gap-3 border-t pt-4">
              <div className="flex items-center justify-between gap-2">
                <h3 className="text-sm font-medium text-foreground">
                  {t("llmUsage:requests.diagnostics.payloadHeading")}
                </h3>
                {!payloadEnabled ? (
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="h-7 text-xs"
                    onClick={() => setLoadedPayloadFor(request.request_id)}
                  >
                    {t("llmUsage:requests.diagnostics.loadPayload")}
                  </Button>
                ) : null}
              </div>
              {payloadEnabled ? (
                payloadQuery.isPending ? (
                  <Skeleton className="h-24 rounded-lg" />
                ) : payloadQuery.isError ? (
                  payloadQuery.error instanceof ApiError && payloadQuery.error.status === 404 ? (
                    <p className="rounded-lg border border-dashed p-3.5 text-xs text-muted-foreground">
                      {t("llmUsage:requests.diagnostics.payloadEmpty")}
                    </p>
                  ) : (
                    <ErrorAlert
                      error={payloadQuery.error}
                      onRetry={() => void payloadQuery.refetch()}
                    />
                  )
                ) : payloadQuery.data ? (
                  <div className="flex flex-col gap-3 text-xs">
                    {payloadQuery.data.upstream_error_detail ? (
                      <PayloadBodyPreview
                        key={`${request.request_id}-upstream-error`}
                        heading={t("llmUsage:requests.diagnostics.upstreamErrorDetail")}
                        body={payloadQuery.data.upstream_error_detail}
                        truncated={false}
                        variant="destructive"
                        testId="upstream-error-detail-preview"
                      />
                    ) : null}
                    {payloadQuery.data.pii_records.length > 0 ? (
                      <PiiRecordsTable records={payloadQuery.data.pii_records} />
                    ) : null}
                    {payloadQuery.data.request_body_preview ? (
                      <PayloadBodyPreview
                        key={`${request.request_id}-request`}
                        heading={t("llmUsage:requests.diagnostics.requestPreview")}
                        body={payloadQuery.data.request_body_preview}
                        truncated={Boolean(payloadQuery.data.request_truncated)}
                        testId="request-body-preview"
                      />
                    ) : null}
                    {payloadQuery.data.response_body_preview ? (
                      <PayloadBodyPreview
                        key={`${request.request_id}-response`}
                        heading={t("llmUsage:requests.diagnostics.responsePreview")}
                        body={payloadQuery.data.response_body_preview}
                        truncated={Boolean(payloadQuery.data.response_truncated)}
                        testId="response-body-preview"
                      />
                    ) : null}
                  </div>
                ) : null
              ) : null}
            </div>
          ) : null}
        </div>
      </SheetContent>
    </Sheet>
  );
}
