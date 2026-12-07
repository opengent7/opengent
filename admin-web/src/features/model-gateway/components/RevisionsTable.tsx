import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { HistoryIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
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
import {
  type RouteGroup,
  type RouteRevision,
  routeRevisionQuery,
  routeRevisionsQuery,
} from "~/features/model-gateway/api";
import { RouteMemberTable } from "~/features/model-gateway/components/RouteMemberTable";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type RevisionsTableProps = { tenant: string; group: RouteGroup };

/** 路由组的发布版本（从新到旧，内容不可修改）；当前生效的版本带标记。 */
export function RevisionsTable({ tenant, group }: RevisionsTableProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [cursor, setCursor] = useState<string | undefined>();
  const query = useQuery(routeRevisionsQuery(tenant, group.id, cursor));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "route_revisions", tenant, groupId: group.id },
  );
  const [viewing, setViewing] = useState<RouteRevision | null>(null);
  const columns: ColumnDef<RouteRevision>[] = [
    {
      id: "revision",
      header: t("modelGateway:revisions.fields.revision"),
      cell: ({ row }) => (
        <div className="flex items-center gap-2">
          <span className="font-mono tabular-nums">
            {t("modelGateway:revisions.number", { n: row.original.revision_no })}
          </span>
          {row.original.id === group.published_revision_id ? (
            <Badge>{t("modelGateway:revisions.current")}</Badge>
          ) : null}
        </div>
      ),
    },
    {
      id: "members",
      header: t("modelGateway:revisions.fields.members"),
      meta: { className: "text-right" },
      cell: ({ row }) => <span className="tabular-nums">{row.original.members.length}</span>,
    },
    {
      // 第 189 项：仍有效、绑定到这个版本的 Responses continuation 数（只有计数），旧版本因此仍在服务时可以看到
      id: "activeContinuations",
      header: () => (
        <span title={t("modelGateway:revisions.activeContinuationsHelp")}>
          {t("modelGateway:revisions.fields.activeContinuations")}
        </span>
      ),
      meta: {
        className: "text-right",
        label: t("modelGateway:revisions.fields.activeContinuations"),
      },
      cell: ({ row }) =>
        row.original.active_continuations === undefined ? (
          <span className="text-muted-foreground">—</span>
        ) : (
          <span className="tabular-nums">{row.original.active_continuations}</span>
        ),
    },
    {
      id: "publishedAt",
      header: t("modelGateway:revisions.fields.publishedAt"),
      cell: ({ row }) => (
        <span className="tabular-nums">{formatDateTime(row.original.published_at)}</span>
      ),
    },
    {
      id: "publishedBy",
      header: t("modelGateway:revisions.fields.publishedBy"),
      meta: { label: t("modelGateway:revisions.fields.publishedBy") },
      cell: ({ row }) =>
        row.original.published_by ? (
          <span className="font-mono text-muted-foreground">{row.original.published_by}</span>
        ) : (
          <span className="text-muted-foreground">{t("modelGateway:revisions.deletedUser")}</span>
        ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-24 text-right" },
      cell: ({ row }) => (
        <Button variant="ghost" size="sm" onClick={() => setViewing(row.original)}>
          {t("modelGateway:revisions.view")}
        </Button>
      ),
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(r) => r.id}
        pagination={pagination}
        empty={{
          icon: HistoryIcon,
          title: t("modelGateway:revisions.empty"),
          description: t("modelGateway:revisions.emptyDescription"),
        }}
      />
      {viewing ? (
        <RevisionSheet
          tenant={tenant}
          group={group}
          revision={viewing}
          onClose={() => setViewing(null)}
        />
      ) : null}
    </>
  );
}

type RevisionSheetProps = {
  tenant: string;
  group: RouteGroup;
  revision: RouteRevision;
  onClose: () => void;
};

/** 只读查看一个发布版本的完整快照（策略与成员，不含凭据）。 */
function RevisionSheet({ tenant, group, revision, onClose }: RevisionSheetProps) {
  const { t } = useTranslation("modelGateway");
  const { formatDateTime } = useTimeZoneFormats();
  const query = useQuery({
    ...routeRevisionQuery(tenant, group.id, revision.id),
    initialData: revision,
  });
  return (
    <Sheet open onOpenChange={(o) => !o && onClose()}>
      <SheetContent className="sm:max-w-2xl">
        <SheetHeader>
          <SheetTitle>
            {t("revisions.sheetTitle", { name: group.name, n: revision.revision_no })}
          </SheetTitle>
          <SheetDescription>
            {t("revisions.sheetDescription", {
              when: formatDateTime(revision.published_at),
              strategy: t(`strategies.${revision.strategy}`),
            })}
          </SheetDescription>
        </SheetHeader>
        <div className="flex flex-col gap-3 overflow-y-auto px-4 pb-4">
          {query.isPending ? (
            <Skeleton className="h-32" />
          ) : query.isError ? (
            <ErrorAlert error={query.error} />
          ) : (
            <>
              {(query.data.affinity_mode && query.data.affinity_mode !== "session") ||
              query.data.sink_mode === "keep" ||
              (query.data.first_token_timeout_sec ?? 0) > 0 ||
              (query.data.patience_sec ?? 0) > 0 ||
              (query.data.content_routing?.rules?.length ?? 0) > 0 ? (
                <div className="flex flex-wrap gap-1.5">
                  {query.data.affinity_mode && query.data.affinity_mode !== "session" ? (
                    <Badge variant="secondary">
                      {t("affinity.label")}: {t(`affinity.${query.data.affinity_mode}`)}
                    </Badge>
                  ) : null}
                  {query.data.sink_mode === "keep" ? (
                    <Badge variant="secondary">{t("sink.keep")}</Badge>
                  ) : null}
                  {(query.data.first_token_timeout_sec ?? 0) > 0 ? (
                    <Badge variant="secondary" className="tabular-nums">
                      {t("firstToken.label")} {query.data.first_token_timeout_sec}s
                    </Badge>
                  ) : null}
                  {(query.data.patience_sec ?? 0) > 0 ? (
                    <Badge variant="secondary" className="tabular-nums">
                      {t("patience.label")} {query.data.patience_sec}s
                    </Badge>
                  ) : null}
                  {(query.data.content_routing?.rules?.length ?? 0) > 0 ? (
                    <Badge variant="secondary" className="tabular-nums">
                      {t("routeEditor.rulesCount", {
                        count: query.data.content_routing!.rules!.length,
                      })}
                    </Badge>
                  ) : null}
                </div>
              ) : null}
              <RouteMemberTable
                tenant={tenant}
                members={query.data.members}
                strategy={query.data.strategy}
              />
            </>
          )}
        </div>
      </SheetContent>
    </Sheet>
  );
}
