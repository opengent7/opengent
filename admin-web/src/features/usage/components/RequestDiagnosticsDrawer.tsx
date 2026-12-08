import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowRightIcon, CheckIcon, CopyIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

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
import { toast } from "~/components/ui/toast";
import { llmRequestAttemptsQuery } from "~/features/usage/api";
import { formatDuration } from "~/features/usage/format";

type LlmRequest = components["schemas"]["LlmUsageRequest"];

type RequestDiagnosticsDrawerProps = {
  tenantId: string;
  tenantSlug: string;
  request: LlmRequest | null;
  onClose: () => void;
};

export function RequestDiagnosticsDrawer({
  tenantId,
  tenantSlug,
  request,
  onClose,
}: RequestDiagnosticsDrawerProps) {
  const { t, i18n } = useTranslation(["llmUsage", "status"]);
  const locale = i18n.language;
  const [copiedId, setCopiedId] = useState<string | null>(null);

  const query = useQuery({
    ...llmRequestAttemptsQuery(tenantId, request?.request_id ?? ""),
    enabled: Boolean(request),
  });

  const handleCopyTrace = async (traceId: string) => {
    try {
      await navigator.clipboard.writeText(traceId);
      setCopiedId(traceId);
      toast.add({ type: "success", title: t("llmUsage:requests.diagnostics.traceCopied") });
      window.setTimeout(() => setCopiedId((prev) => (prev === traceId ? null : prev)), 1500);
    } catch {
      // Clipboard unavailable in headless environments.
    }
  };

  return (
    <Sheet open={request !== null} onOpenChange={(o) => !o && onClose()}>
      <SheetContent side="right" className="flex w-full flex-col p-0 sm:max-w-xl">
        <SheetHeader className="border-b">
          <SheetTitle>{t("llmUsage:requests.diagnostics.title")}</SheetTitle>
          <SheetDescription>{t("llmUsage:requests.diagnostics.description")}</SheetDescription>
        </SheetHeader>
        <div className="flex flex-1 flex-col gap-4 overflow-y-auto p-6">
          {request ? (
            <div className="flex flex-wrap items-center gap-2 rounded-lg border bg-muted/20 px-3.5 py-2.5 text-xs">
              <span className="font-mono font-medium">
                {request.requested_model ?? request.served_model ?? "—"}
              </span>
              <StatusBadge kind="llmRequest" status={request.status} />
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
          ) : null}

          {query.isPending ? (
            <div className="flex flex-col gap-3" aria-busy="true">
              <Skeleton className="h-24 rounded-lg" />
              <Skeleton className="h-24 rounded-lg" />
            </div>
          ) : query.isError ? (
            <ErrorAlert error={query.error} />
          ) : (query.data?.items.length ?? 0) === 0 ? (
            <p className="rounded-lg border border-dashed p-6 text-center text-xs text-muted-foreground">
              {t("llmUsage:requests.diagnostics.empty")}
            </p>
          ) : (
            <div className="flex flex-col gap-3" data-testid="request-attempts-timeline">
              {query.data?.items.map((attempt) => (
                <div
                  key={attempt.attempt_id}
                  className="flex flex-col gap-2.5 rounded-lg border bg-card p-3.5 text-xs"
                >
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
                        <ArrowRightIcon data-icon="inline-end" />
                      </Button>
                    ) : null}
                  </div>

                  <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-muted-foreground">
                    <span className="font-medium text-foreground">
                      {attempt.provider_name || attempt.provider_id}
                    </span>
                    {attempt.account_label || attempt.account_id ? (
                      <span>· {attempt.account_label || attempt.account_id}</span>
                    ) : null}
                    {attempt.route_group_name ? <span>· {attempt.route_group_name}</span> : null}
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

                  <div className="flex flex-wrap items-center gap-1.5">
                    {attempt.continuation ? (
                      <Badge variant="secondary" className="text-[11px] font-normal">
                        {t("llmUsage:requests.diagnostics.continuationTag")}
                      </Badge>
                    ) : null}
                    {attempt.wrote ? (
                      <Badge variant="outline" className="text-[11px] font-normal">
                        {t("llmUsage:requests.diagnostics.wroteBody")}
                      </Badge>
                    ) : null}
                    {attempt.content_route_source === "rule" ? (
                      <Badge variant="secondary" className="text-[11px] font-normal">
                        {t("llmUsage:requests.diagnostics.contentRouteRule")}
                      </Badge>
                    ) : attempt.content_route_source === "decision_model" ? (
                      <Badge variant="secondary" className="text-[11px] font-normal">
                        {t("llmUsage:requests.diagnostics.contentRouteDecision")}
                      </Badge>
                    ) : null}
                    {attempt.matched_policy_ids.length > 0 ? (
                      <Badge variant="outline" className="font-mono text-[11px] font-normal">
                        {t("llmUsage:requests.diagnostics.matchedPolicies")}:{" "}
                        {attempt.matched_policy_ids.join(", ")}
                      </Badge>
                    ) : null}
                  </div>

                  {attempt.backend_trace_id ? (
                    <div className="flex items-center justify-between gap-2 rounded bg-muted/40 px-2.5 py-1.5">
                      <span className="truncate font-mono text-[11px] text-muted-foreground">
                        {t("llmUsage:requests.diagnostics.traceId")}: {attempt.backend_trace_id}
                      </span>
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        className="h-6 shrink-0 px-2 text-xs"
                        onClick={() => void handleCopyTrace(attempt.backend_trace_id!)}
                      >
                        {copiedId === attempt.backend_trace_id ? (
                          <CheckIcon data-icon="inline-start" />
                        ) : (
                          <CopyIcon data-icon="inline-start" />
                        )}
                        {t("llmUsage:requests.diagnostics.copyTrace")}
                      </Button>
                    </div>
                  ) : null}
                </div>
              ))}
            </div>
          )}
        </div>
      </SheetContent>
    </Sheet>
  );
}
