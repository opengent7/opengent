import type { components } from "@opengent/sdk";
import { useQueries, useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { BotIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { formatDate } from "~/lib/format";

type Version = components["schemas"]["AgentVersion"];
type Agent = components["schemas"]["AgentDefinition"];

/**
 * Agent 版本（需求文档 §10.2.4 租户管理员视图）：只读查看平台目录中各 Agent 的版本、状态与通道。租户内的默认通道、
 * 固定版本与灰度随对应后端提供。
 */
export function AgentsPage() {
  const { t } = useTranslation(["agents", "nav"]);
  const agents = useQuery({ queryKey: ["catalog", "agents"], queryFn: () => api.agents.list() });
  const list = (agents.data?.items ?? []) as Agent[];
  const versions = useQueries({
    queries: list.map((a) => ({
      queryKey: ["catalog", "agents", a.key, "versions"],
      queryFn: () => api.agents.listVersions({ path: { agent: a.key } }),
    })),
  });
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.agents")} description={t("agents:description")} />
      {agents.isPending ? (
        <Skeleton className="h-48" />
      ) : agents.isError ? (
        <ErrorAlert error={agents.error} />
      ) : list.length === 0 ? (
        <p className="text-xs text-muted-foreground">{t("agents:empty")}</p>
      ) : (
        list.map((a, i) => (
          <AgentCard
            key={a.key}
            agent={a}
            versions={versions[i]?.data?.items as Version[] | undefined}
            pending={versions[i]?.isPending ?? true}
            error={versions[i]?.error}
          />
        ))
      )}
    </div>
  );
}

function AgentCard({
  agent,
  versions,
  pending,
  error,
}: {
  agent: Agent;
  versions?: Version[];
  pending: boolean;
  error: unknown;
}) {
  const { t } = useTranslation("agents");
  const recommended = (ch: "stable" | "beta") =>
    versions?.find((v) => v.status === "published" && v.channel === ch)?.version;
  const columns: ColumnDef<Version>[] = [
    {
      id: "version",
      header: t("fields.version"),
      cell: ({ row }) => <span className="font-mono font-medium">{row.original.version}</span>,
    },
    {
      id: "status",
      header: t("fields.status"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-0.5">
          <Badge
            variant={
              row.original.status === "blocked"
                ? "destructive"
                : row.original.status === "published"
                  ? "default"
                  : "secondary"
            }
          >
            {t(`statuses.${row.original.status}`)}
          </Badge>
          {row.original.blocked_reason ? (
            <span className="text-muted-foreground">{row.original.blocked_reason}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "channel",
      header: t("fields.channel"),
      cell: ({ row }) => (row.original.channel ? t(`channels.${row.original.channel}`) : "—"),
    },
    {
      id: "runtime",
      header: t("fields.runtime"),
      cell: ({ row }) => (
        <span className="font-mono text-muted-foreground">
          {row.original.compatible_runtime || "—"}
        </span>
      ),
    },
    {
      id: "released",
      header: t("fields.released"),
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.released_at ? formatDate(row.original.released_at) : "—"}
        </span>
      ),
    },
  ];
  return (
    <Card>
      <CardHeader>
        <CardTitle>{agent.display_name}</CardTitle>
        <CardDescription>
          {t("recommended", {
            stable: recommended("stable") ?? "—",
            beta: recommended("beta") ?? "—",
          })}
        </CardDescription>
      </CardHeader>
      <CardContent>
        <DataTable
          columns={columns}
          data={versions}
          isPending={pending}
          error={error}
          getRowId={(v) => v.id}
          empty={{ icon: BotIcon, title: t("noVersions") }}
        />
      </CardContent>
    </Card>
  );
}
