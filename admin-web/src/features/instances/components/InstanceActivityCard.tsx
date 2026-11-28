import type { components } from "@opengent/sdk";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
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

/**
 * 实例详情的操作记录与事件时间线（需求文档 §10.2.3）：操作记录是全部生命周期操作（用户与系统发起），事件是保留 24 小时的
 * 状态变化与警告。两者都只含状态与平台生成的说明，不含会话内容。
 */
export function InstanceActivityCard({ tenant, instance }: InstanceActivityCardProps) {
  const { t } = useTranslation(["instances", "common"]);
  const [tab, setTab] = useState<ActivityTab>("operations");
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("instances:activity.title")}</CardTitle>
        <CardDescription>{t("instances:activity.description")}</CardDescription>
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
  const members = useMemberNames(
    tenant,
    (query.data?.pages ?? []).flatMap((p) => p.items.map((op) => op.requested_by)),
  );
  if (query.isPending) {
    return <ListSkeleton />;
  }
  if (query.isError) {
    return <ErrorAlert error={query.error} />;
  }
  const items: Operation[] = query.data.pages.flatMap((p) => p.items);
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
      <Table>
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
          {items.map((op) => (
            <TableRow key={op.id}>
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
              <TableCell className="max-w-72 truncate text-xs text-muted-foreground">
                {op.error_code
                  ? `${op.error_code}: ${op.error_message}`
                  : op.waiting_reason
                    ? t(`instances:operation.waiting.reasons.${op.waiting_reason}`)
                    : ""}
              </TableCell>
            </TableRow>
          ))}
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

function EventsTimeline({ tenant, instance }: InstanceActivityCardProps) {
  const { t } = useTranslation(["instances", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const query = useInfiniteQuery(
    instanceEventsQuery(tenant, instance.id, isTransitional(instance.state)),
  );
  if (query.isPending) {
    return <ListSkeleton />;
  }
  if (query.isError) {
    return <ErrorAlert error={query.error} />;
  }
  const items: InstanceEvent[] = query.data.pages.flatMap((p) => p.items);
  return (
    <>
      {items.length === 0 ? (
        <p className="py-6 text-center text-xs text-muted-foreground">
          {t("instances:activity.eventsEmpty")}
        </p>
      ) : (
        <ol className="flex flex-col divide-y">
          {items.map((e) => (
            <li key={e.seq} className="flex items-start gap-3 py-2 text-sm">
              <span className="w-40 shrink-0 text-xs text-muted-foreground tabular-nums">
                {formatDateTime(e.created_at)}
              </span>
              <EventSummary event={e} />
            </li>
          ))}
        </ol>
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

function EventSummary({ event }: { event: InstanceEvent }) {
  const { t } = useTranslation(["instances"]);
  const d = event.data;
  if (event.type === "instance.warning") {
    const detail = str(d.message) || str(d.reason);
    return (
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <Badge variant="outline">{t("instances:activity.warning")}</Badge>
        <span className="font-mono text-xs">{str(d.code)}</span>
        {detail ? <span className="truncate text-xs text-muted-foreground">{detail}</span> : null}
      </div>
    );
  }
  const reason = [str(d.status_reason), str(d.status_message)].filter(Boolean).join(": ");
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      {str(d.state) ? <StatusBadge kind="instance" status={str(d.state)} /> : null}
      {reason ? <span className="truncate text-xs text-muted-foreground">{reason}</span> : null}
    </div>
  );
}
