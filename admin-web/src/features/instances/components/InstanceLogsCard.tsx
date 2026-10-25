import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { RefreshCwIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { instanceLogsQuery } from "~/features/instances/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Instance = components["schemas"]["Instance"];

type InstanceLogsCardProps = { tenant: string; instance: Instance };

const TAIL = 200;

/**
 * 实例的 Runtime 运行日志（需求文档 §10.2.3）：实例内 og-init、Runtime Agent 与 T3 的最近系统日志，不含会话内容。
 * 读取会写审计，因此只在点击"查看日志"后加载；只有运行中的实例可以查看。
 */
export function InstanceLogsCard({ tenant, instance }: InstanceLogsCardProps) {
  const { t } = useTranslation(["instances", "visibilitySwitches"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [requested, setRequested] = useState(false);
  const running = instance.state === "running";
  const query = useQuery({
    ...instanceLogsQuery(tenant, instance.id, TAIL),
    enabled: requested && running,
  });

  let body;
  if (!running) {
    body = <p className="py-4 text-xs text-muted-foreground">{t("instances:logs.notRunning")}</p>;
  } else if (!requested) {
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
    body = <ErrorAlert error={query.error} />;
  } else if (query.data.lines.length === 0) {
    body = <p className="py-4 text-xs text-muted-foreground">{t("instances:logs.empty")}</p>;
  } else {
    body = (
      <div className="flex flex-col gap-2">
        <pre
          aria-label={t("instances:logs.title")}
          className="max-h-96 overflow-auto rounded-md border bg-muted/40 p-3 font-mono text-xs leading-relaxed whitespace-pre-wrap break-all"
        >
          {query.data.lines.join("\n")}
        </pre>
        <p className="text-xs text-muted-foreground">
          {query.data.truncated
            ? t("instances:logs.truncated", { count: query.data.lines.length })
            : t("instances:logs.count", { count: query.data.lines.length })}
          {" · "}
          {t("instances:logs.collectedAt", { time: formatDateTime(query.data.collected_at) })}
          {query.data.redactions !== undefined ? (
            <>
              {" · "}
              {t("visibilitySwitches:instanceLogs.redacted", { count: query.data.redactions })}
            </>
          ) : null}
        </p>
      </div>
    );
  }

  return (
    <Card>
      <CardHeader className="flex flex-row items-start justify-between gap-4">
        <div className="flex flex-col gap-1.5">
          <CardTitle>{t("instances:logs.title")}</CardTitle>
          <CardDescription>{t("instances:logs.description")}</CardDescription>
        </div>
        {requested && running ? (
          <Button
            variant="ghost"
            size="sm"
            disabled={query.isFetching}
            onClick={() => void query.refetch()}
          >
            <RefreshCwIcon />
            {t("instances:logs.refresh")}
          </Button>
        ) : null}
      </CardHeader>
      <CardContent>{body}</CardContent>
    </Card>
  );
}
