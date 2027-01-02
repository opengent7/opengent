import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { CheckIcon, CopyIcon, RefreshCwIcon } from "~/components/icons";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { toast } from "~/components/ui/toast";
import { instanceLogsQuery } from "~/features/instances/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Instance = components["schemas"]["Instance"];

type InstanceLogsCardProps = { tenant: string; instance: Instance };

const TAIL = 200;
const LOG_CHUNK_MAX_LINES = 50;
const LOG_CHUNK_MAX_BYTES = 128 * 1024;
const utf8Encoder = new TextEncoder();
const utf8Decoder = new TextDecoder();

function utf8ByteLength(value: string): number {
  return utf8Encoder.encode(value).byteLength;
}

function sliceTailUtf8Bytes(value: string, maxBytes: number): string {
  if (maxBytes <= 0) return "";
  const bytes = utf8Encoder.encode(value);
  if (bytes.byteLength <= maxBytes) return value;
  let start = bytes.byteLength - maxBytes;
  while (start < bytes.byteLength && (bytes[start]! & 0xc0) === 0x80) {
    start += 1;
  }
  return utf8Decoder.decode(bytes.subarray(start));
}

type LogTailSlice = {
  text: string;
  startIndex: number;
  shownLines: number;
  truncatedLeadingLine: boolean;
};

function computeLogTailSlice(
  lines: readonly string[],
  maxLines: number,
  maxBytes: number,
): LogTailSlice {
  if (lines.length === 0) {
    return { text: "", startIndex: 0, shownLines: 0, truncatedLeadingLine: false };
  }
  const lastIdx = lines.length - 1;
  const lastLine = lines[lastIdx]!;
  const lastBytes = utf8ByteLength(lastLine);
  if (lastBytes > maxBytes) {
    return {
      text: sliceTailUtf8Bytes(lastLine, maxBytes),
      startIndex: lastIdx,
      shownLines: 1,
      truncatedLeadingLine: true,
    };
  }
  let idx = lastIdx;
  let lineCount = 1;
  let byteCount = lastBytes;
  while (idx > 0 && lineCount < maxLines) {
    const nextBytes = utf8ByteLength(lines[idx - 1]!) + 1;
    if (byteCount + nextBytes > maxBytes) break;
    idx -= 1;
    lineCount += 1;
    byteCount += nextBytes;
  }
  return {
    text: (idx > 0 ? lines.slice(idx) : lines).join("\n"),
    startIndex: idx,
    shownLines: lineCount,
    truncatedLeadingLine: false,
  };
}

function LazyCopyButton({ getValue, label }: { getValue: () => string; label: string }) {
  const { t } = useTranslation("common");
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current) clearTimeout(timerRef.current);
    };
  }, []);

  const onCopy = async () => {
    try {
      await navigator.clipboard.writeText(getValue());
      setCopied(true);
      if (timerRef.current) clearTimeout(timerRef.current);
      timerRef.current = setTimeout(() => setCopied(false), 1500);
    } catch {
      toast.add({ type: "error", title: t("actions.copyFailed") });
    }
  };

  const baseLabel = copied ? t("actions.copied") : t("actions.copy");
  const ariaLabel = `${baseLabel} ${label}`;

  return (
    <Button
      type="button"
      variant="ghost"
      size="icon-xs"
      aria-label={ariaLabel}
      title={ariaLabel}
      className="shrink-0 text-muted-foreground hover:text-foreground"
      onClick={() => void onCopy()}
    >
      {copied ? (
        <CheckIcon className="size-3.5 text-success-foreground" />
      ) : (
        <CopyIcon className="size-3.5" />
      )}
    </Button>
  );
}

function LogViewer({ lines, label }: { lines: readonly string[]; label: string }) {
  const { t } = useTranslation("common");
  const [windowState, setWindowState] = useState<{
    linesRef: readonly string[];
    step: number;
  }>({
    linesRef: lines,
    step: 0,
  });

  let activeStep = windowState.step;
  if (windowState.linesRef !== lines) {
    activeStep = 0;
    setWindowState({ linesRef: lines, step: 0 });
  }

  const factor = 2 ** activeStep;
  const slice = computeLogTailSlice(
    lines,
    LOG_CHUNK_MAX_LINES * factor,
    LOG_CHUNK_MAX_BYTES * factor,
  );
  const hasMore = slice.startIndex > 0 || slice.truncatedLeadingLine;

  return (
    <div className="flex flex-col gap-2">
      {hasMore ? (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => {
              setWindowState({
                linesRef: lines,
                step: activeStep + 1,
              });
            }}
          >
            {t("actions.showMore")}
          </Button>
          <span className="text-xs text-muted-foreground tabular-nums">
            {t("table.showingOf", { shown: slice.shownLines, total: lines.length })}
          </span>
        </div>
      ) : null}
      <pre
        aria-label={label}
        className="max-h-96 overflow-auto rounded-md bg-muted/60 p-3 font-mono text-xs leading-relaxed whitespace-pre-wrap break-all"
      >
        {slice.text}
      </pre>
    </div>
  );
}

export function InstanceLogsCard({ tenant, instance }: InstanceLogsCardProps) {
  const { t } = useTranslation(["instances", "visibilitySwitches"]);
  if (instance.state !== "running") {
    return (
      <Card>
        <CardHeader>
          <CardTitle>{t("instances:logs.title")}</CardTitle>
        </CardHeader>
        <CardContent>
          <p className="py-4 text-xs text-muted-foreground">{t("instances:logs.notRunning")}</p>
        </CardContent>
      </Card>
    );
  }
  return (
    <RunningInstanceLogsCard
      key={`${tenant}:${instance.id}`}
      tenant={tenant}
      instanceId={instance.id}
    />
  );
}

function RunningInstanceLogsCard({ tenant, instanceId }: { tenant: string; instanceId: string }) {
  const { t } = useTranslation(["instances", "visibilitySwitches"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [requested, setRequested] = useState(false);
  const query = useQuery({
    ...instanceLogsQuery(tenant, instanceId, TAIL),
    enabled: requested,
  });

  let body;
  if (!requested) {
    body = (
      <div className="py-2">
        <Button variant="outline" size="sm" onClick={() => setRequested(true)}>
          {t("instances:logs.load")}
        </Button>
      </div>
    );
  } else if (query.isPending) {
    body = <Skeleton className="h-40" />;
  } else if (query.isError) {
    body = <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />;
  } else if (query.data.lines.length === 0) {
    body = <p className="py-4 text-xs text-muted-foreground">{t("instances:logs.empty")}</p>;
  } else {
    body = (
      <div className="flex flex-col gap-2">
        <LogViewer lines={query.data.lines} label={t("instances:logs.title")} />
        <p className="text-xs text-muted-foreground">
          {query.data.truncated
            ? t("instances:logs.truncated", { count: query.data.lines.length })
            : t("instances:logs.count", { count: query.data.lines.length })}
          {" / "}
          {t("instances:logs.collectedAt", { time: formatDateTime(query.data.collected_at) })}
          {query.data.redactions !== undefined ? (
            <>
              {" / "}
              {t("visibilitySwitches:instanceLogs.redacted", { count: query.data.redactions })}
            </>
          ) : null}
        </p>
      </div>
    );
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("instances:logs.title")}</CardTitle>
        {requested ? (
          <CardAction className="flex items-center gap-1">
            {query.data && query.data.lines.length > 0 ? (
              <LazyCopyButton
                getValue={() => query.data.lines.join("\n")}
                label={t("instances:logs.title")}
              />
            ) : null}
            <Button
              variant="ghost"
              size="sm"
              disabled={query.isFetching}
              onClick={() => void query.refetch()}
            >
              <RefreshCwIcon />
              {t("instances:logs.refresh")}
            </Button>
          </CardAction>
        ) : null}
      </CardHeader>
      <CardContent>{body}</CardContent>
    </Card>
  );
}
