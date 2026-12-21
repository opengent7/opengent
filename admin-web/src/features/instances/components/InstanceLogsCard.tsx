import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { RefreshCwIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { instanceLogsQuery } from "~/features/instances/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Instance = components["schemas"]["Instance"];

type InstanceLogsCardProps = { tenant: string; instance: Instance };

const TAIL = 200;

export function InstanceLogsCard({ tenant, instance }: InstanceLogsCardProps) {
  const { t } = useTranslation(["instances", "visibilitySwitches"]);
  if (instance.state !== "running") {
    return (
      <Card>
        <CardHeader className="flex flex-row items-center justify-between gap-4">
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
        <pre
          aria-label={t("instances:logs.title")}
          className="max-h-96 overflow-auto rounded-md bg-muted/60 p-3 font-mono text-xs leading-relaxed whitespace-pre-wrap break-all"
        >
          {query.data.lines.join("\n")}
        </pre>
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
      <CardHeader className="flex flex-row items-center justify-between gap-4">
        <CardTitle>{t("instances:logs.title")}</CardTitle>
        {requested ? (
          <div className="flex items-center gap-1">
            {query.data && query.data.lines.length > 0 ? (
              <CopyButton value={query.data.lines.join("\n")} label={t("instances:logs.title")} />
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
          </div>
        ) : null}
      </CardHeader>
      <CardContent>{body}</CardContent>
    </Card>
  );
}
