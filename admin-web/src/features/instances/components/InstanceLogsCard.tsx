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
import { useRowWindow } from "~/hooks/useRowWindow";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Instance = components["schemas"]["Instance"];

type InstanceLogsCardProps = { tenant: string; instance: Instance };

const TAIL = 200;
const LOG_LINE_HEIGHT = 20;
const LOG_VIEWPORT_HEIGHT = 384;
const LOG_VIRTUAL_THRESHOLD = 50;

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
  const {
    range,
    ref: scroller,
    enabled,
  } = useRowWindow<HTMLPreElement>(
    lines.length,
    LOG_LINE_HEIGHT,
    LOG_VIEWPORT_HEIGHT,
    LOG_VIRTUAL_THRESHOLD,
  );
  if (!enabled) {
    return (
      <pre
        aria-label={label}
        className="max-h-96 overflow-auto rounded-md bg-muted/60 p-3 font-mono text-xs leading-relaxed whitespace-pre-wrap break-all"
      >
        {lines.join("\n")}
      </pre>
    );
  }
  return (
    <pre
      ref={scroller}
      tabIndex={0}
      aria-label={label}
      className="max-h-96 overflow-auto rounded-md bg-muted/60 p-3 font-mono text-xs leading-5 whitespace-pre"
    >
      {range.topSpacer > 0 ? <div aria-hidden="true" style={{ height: range.topSpacer }} /> : null}
      <div>{lines.slice(range.startIndex, range.endIndex).join("\n")}</div>
      {range.bottomSpacer > 0 ? (
        <div aria-hidden="true" style={{ height: range.bottomSpacer }} />
      ) : null}
    </pre>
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
