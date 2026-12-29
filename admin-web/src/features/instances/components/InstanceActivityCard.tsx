import { useRowWindow } from "~/hooks/useRowWindow";
import type { components } from "@opengent/sdk";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { isTransitional } from "~/features/instances/actions";
import { instanceEventsQuery, instanceOperationsQuery } from "~/features/instances/api";
import { describeFailure, describeWarning, failureText } from "~/features/instances/failure";
import { useMemberNames } from "~/features/projects/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Instance = components["schemas"]["Instance"];
type Operation = components["schemas"]["Operation"];
type InstanceEvent = components["schemas"]["InstanceEvent"];
type InstanceActivityCardProps = {
  tenant: string;
  instance: Instance;
};

type ActivityTab = "operations" | "events";

export function InstanceActivityCard({ tenant, instance }: InstanceActivityCardProps) {
  const { t } = useTranslation(["instances", "common"]);
  const [tab, setTab] = useState<ActivityTab>("operations");
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("instances:activity.title")}</CardTitle>
      </CardHeader>
      <CardContent>
        <Tabs value={tab} onValueChange={(v) => setTab(v as ActivityTab)}>
          <TabsList>
            <TabsTrigger value="operations">{t("instances:activity.tabs.operations")}</TabsTrigger>
            <TabsTrigger value="events">{t("instances:activity.tabs.events")}</TabsTrigger>
          </TabsList>
          <TabsContent value="operations" className="pt-2">
            <OperationsTable tenant={tenant} instance={instance} />
          </TabsContent>
          <TabsContent value="events" className="pt-2">
            <EventsTimeline tenant={tenant} instance={instance} />
          </TabsContent>
        </Tabs>
      </CardContent>
    </Card>
  );
}

function ListSkeleton() {
  return (
    <div className="flex flex-col gap-2">
      <Skeleton className="h-8" />
      <Skeleton className="h-8" />
    </div>
  );
}

type MoreProps = { hasNext: boolean; loading: boolean; onMore: () => void };

function LoadMore({ hasNext, loading, onMore }: MoreProps) {
  const { t } = useTranslation(["instances"]);
  if (!hasNext) {
    return null;
  }
  return (
    <div className="flex justify-center pt-2">
      <Button variant="ghost" size="sm" disabled={loading} onClick={onMore}>
        {t("instances:activity.more")}
      </Button>
    </div>
  );
}

function OperationsTable({ tenant, instance }: InstanceActivityCardProps) {
  const { t } = useTranslation(["instances", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const query = useInfiniteQuery(
    instanceOperationsQuery(tenant, instance.id, isTransitional(instance.state)),
  );
  const items: Operation[] = query.data?.pages.flatMap((p) => p.items) ?? [];
  const {
    range: rows,
    ref: scroller,
    enabled,
  } = useRowWindow<HTMLDivElement>(query.isError ? 0 : items.length, 48);
  const visible = items.slice(rows.startIndex, rows.endIndex);
  const members = useMemberNames(
    tenant,
    items.map((op) => op.requested_by),
  );
  if (query.isPending) {
    return <ListSkeleton />;
  }
  if (query.isError) {
    return <ErrorAlert error={query.error} />;
  }

  if (items.length === 0) {
    return (
      <p className="py-6 text-center text-xs text-muted-foreground">
        {t("instances:activity.operationsEmpty")}
      </p>
    );
  }
  const actor = (op: Operation) => {
    if (op.actor_type === "system") {
      return t("instances:activity.system");
    }
    return members.name(op.requested_by, op.requested_by ?? "—");
  };
  return (
    <>
      <Table
        containerRef={scroller}
        containerClassName={enabled ? "max-h-[400px] overflow-y-auto" : undefined}
      >
        <TableHeader>
          <TableRow>
            <TableHead>{t("instances:activity.columns.time")}</TableHead>
            <TableHead>{t("instances:activity.columns.operation")}</TableHead>
            <TableHead>{t("instances:activity.columns.status")}</TableHead>
            <TableHead>{t("instances:activity.columns.actor")}</TableHead>
            <TableHead>{t("instances:activity.columns.detail")}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.topSpacer > 0 ? (
            <tr aria-hidden="true">
              <td colSpan={5} style={{ height: rows.topSpacer, padding: 0 }} />
            </tr>
          ) : null}
          {visible.map((op) => (
            <TableRow key={op.id} style={enabled ? { height: 48 } : undefined}>
              <TableCell className="tabular-nums">{formatDateTime(op.created_at)}</TableCell>
              <TableCell>
                <Link
                  to="/t/$tenantSlug/operations/$operationId"
                  params={{ tenantSlug: tenant, operationId: op.id }}
                  className="underline-offset-4 hover:underline"
                >
                  {t(`instances:operation.types.${op.type}`)}
                </Link>
              </TableCell>
              <TableCell>
                <StatusBadge kind="operation" status={op.status} />
              </TableCell>
              <TableCell className="max-w-40 truncate">{actor(op)}</TableCell>
              <TableCell
                className="max-w-72 truncate text-xs text-muted-foreground"
                title={
                  op.error_code
                    ? failureText(describeFailure(op.error_code, op.error_message))
                    : undefined
                }
              >
                {op.error_code
                  ? describeFailure(op.error_code, op.error_message).reason
                  : op.waiting_reason
                    ? t(`instances:operation.waiting.reasons.${op.waiting_reason}`)
                    : ""}
              </TableCell>
            </TableRow>
          ))}
          {rows.bottomSpacer > 0 ? (
            <tr aria-hidden="true">
              <td colSpan={5} style={{ height: rows.bottomSpacer, padding: 0 }} />
            </tr>
          ) : null}
        </TableBody>
      </Table>
      <LoadMore
        hasNext={query.hasNextPage}
        loading={query.isFetchingNextPage}
        onMore={() => void query.fetchNextPage()}
      />
    </>
  );
}

const EVENT_HEIGHT = 56;

function EventsTimeline({ tenant, instance }: InstanceActivityCardProps) {
  const { t } = useTranslation(["instances", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const query = useInfiniteQuery(
    instanceEventsQuery(tenant, instance.id, isTransitional(instance.state)),
  );
  const items: InstanceEvent[] = query.data?.pages.flatMap((p) => p.items) ?? [];
  const {
    range: rows,
    ref: scroller,
    enabled,
  } = useRowWindow<HTMLDivElement>(query.isError ? 0 : items.length, EVENT_HEIGHT);
  if (query.isPending) {
    return <ListSkeleton />;
  }
  if (query.isError) {
    return <ErrorAlert error={query.error} />;
  }

  return (
    <>
      {items.length === 0 ? (
        <p className="py-6 text-center text-xs text-muted-foreground">
          {t("instances:activity.eventsEmpty")}
        </p>
      ) : (
        <div ref={scroller} style={enabled ? { maxHeight: 400, overflowY: "auto" } : undefined}>
          <ol
            className="flex flex-col divide-y"
            style={{ paddingTop: rows.topSpacer, paddingBottom: rows.bottomSpacer }}
          >
            {items.slice(rows.startIndex, rows.endIndex).map((e) => (
              <li
                key={e.seq}
                style={enabled ? { height: EVENT_HEIGHT } : undefined}
                className={
                  enabled
                    ? "flex flex-col justify-center gap-1 overflow-hidden text-sm"
                    : "flex items-start gap-3 py-2 text-sm"
                }
              >
                <span className="w-40 shrink-0 text-xs text-muted-foreground tabular-nums">
                  {formatDateTime(e.created_at)}
                </span>
                <EventSummary event={e} compact={enabled} />
              </li>
            ))}
          </ol>
        </div>
      )}
      <LoadMore
        hasNext={query.hasNextPage}
        loading={query.isFetchingNextPage}
        onMore={() => void query.fetchNextPage()}
      />
      <p className="pt-2 text-xs text-muted-foreground">{t("instances:activity.retention")}</p>
    </>
  );
}

function str(v: unknown): string {
  return typeof v === "string" ? v : "";
}

function EventSummary({ event, compact }: { event: InstanceEvent; compact: boolean }) {
  const { t } = useTranslation(["instances"]);
  const d = event.data;
  const className = compact
    ? "flex min-w-0 items-center gap-2 overflow-hidden whitespace-nowrap"
    : "flex min-w-0 flex-wrap items-center gap-2";
  if (event.type === "instance.warning") {
    const message = str(d.message) || str(d.reason);
    const warning = describeWarning(str(d.code), message);
    return (
      <div className={className} title={failureText(warning)}>
        <Badge variant="outline">{t("instances:activity.warning")}</Badge>
        <span className="truncate text-xs">{warning.reason}</span>
        {warning.detail && message ? (
          <span className="truncate text-xs text-muted-foreground">{message}</span>
        ) : null}
      </div>
    );
  }
  const message = str(d.status_message);
  const failure = describeFailure(str(d.status_reason), message);
  return (
    <div className={className} title={failureText(failure)}>
      {str(d.state) ? <StatusBadge kind="instance" status={str(d.state)} /> : null}
      {failure.reason ? <span className="truncate text-xs">{failure.reason}</span> : null}
      {failure.detail && message ? (
        <span className="truncate text-xs text-muted-foreground">{message}</span>
      ) : null}
    </div>
  );
}
