import type { components } from "@opengent/sdk";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { CpuIcon, MoreHorizontalIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { machineKeys, tenantHeaders } from "~/features/machines/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatBytes, formatNumber, formatRelative } from "~/lib/format";

type Node = components["schemas"]["Node"] & { target?: { id: string; name: string } };

type NodesTableProps = {
  tenant: string;
  nodes: Node[] | undefined;
  isPending: boolean;
  error: unknown;
  onRetry: () => void;
  /** 显示所属机器列（节点页）。 */
  showTarget?: boolean;
  targetId?: string;
  /** 成员机器对租户管理员只读：保留状态信息，隐藏节点运维操作。 */
  readOnly?: boolean;
  empty: { title: string; description?: string; action?: React.ReactNode };
};

/** 节点列表：状态、版本、部署形态、资源、实例数、心跳、沙箱运行时；封锁 / 解除封锁、排空、移除（需求文档 §10.2.2）。 */
export function NodesTable({
  tenant,
  nodes,
  isPending,
  error,
  onRetry,
  showTarget,
  targetId,
  readOnly = false,
  empty,
}: NodesTableProps) {
  const { t } = useTranslation(["machines", "common"]);
  const [removing, setRemoving] = useState<Node | null>(null);
  const op = useApiMutation({
    mutationFn: (v: { node: Node; action: "cordon" | "uncordon" | "drain" | "remove" }) => {
      const path = { target: v.node.target?.id ?? targetId!, node: v.node.id };
      const headers = tenantHeaders(tenant);
      if (v.action === "cordon") return api.targets.cordonNode({ path, headers });
      if (v.action === "uncordon") return api.targets.uncordonNode({ path, headers });
      if (v.action === "drain") return api.targets.drainNode({ path, headers });
      return api.targets.deleteNode({ path, headers });
    },
    invalidate: [machineKeys.targets(tenant)],
    success: (_, v) => t(`machines:nodeActions.${v.action}Done`, { name: v.node.hostname }),
  });

  const columns: ColumnDef<Node>[] = [
    {
      id: "hostname",
      header: t("machines:node.hostname"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-medium">{row.original.hostname || row.original.id}</span>
          <span className="font-mono text-muted-foreground">{row.original.id}</span>
        </div>
      ),
    },
    ...(showTarget
      ? [
          {
            id: "target",
            header: t("machines:node.target"),
            cell: ({ row }) =>
              row.original.target ? (
                <Link
                  to="/t/$tenantSlug/targets/$targetId"
                  params={{ tenantSlug: tenant, targetId: row.original.target.id }}
                  className="hover:underline"
                >
                  {row.original.target.name}
                </Link>
              ) : null,
          } satisfies ColumnDef<Node>,
        ]
      : []),
    {
      id: "status",
      header: t("machines:fields.status"),
      cell: ({ row }) => (
        <div className="flex flex-wrap gap-1">
          <StatusBadge kind="node" status={row.original.status} />
          {row.original.draining ? (
            <StatusBadge kind="node" status="draining" />
          ) : row.original.cordoned ? (
            <StatusBadge kind="node" status="cordoned" />
          ) : null}
        </div>
      ),
    },
    {
      id: "firewall",
      header: t("machines:node.firewall"),
      cell: ({ row }) => {
        const status = row.original.firewall_status ?? "unknown";
        return (
          <div className="flex max-w-56 flex-col gap-1">
            <StatusBadge kind="firewall" status={status} />
            {status !== "healthy" ? (
              <span className="text-xs text-muted-foreground">
                {t(`machines:node.firewallHelp.${status}`)}
              </span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "resources",
      header: t("machines:node.resources"),
      meta: { label: t("machines:node.resources") },
      cell: ({ row }) => {
        const { used, capacity } = row.original;
        return (
          <div className="flex flex-col tabular-nums">
            <span>
              {formatNumber(used.cpu_millis / 1000)} / {formatNumber(capacity.cpu_millis / 1000)}{" "}
              vCPU
            </span>
            <span className="text-muted-foreground">
              {formatBytes(used.memory_bytes)} / {formatBytes(capacity.memory_bytes)}
            </span>
          </div>
        );
      },
    },
    {
      id: "instances",
      header: t("machines:node.instances"),
      meta: { label: t("machines:node.instances"), className: "tabular-nums" },
      cell: ({ row }) => row.original.running_instances,
    },
    {
      id: "platform",
      header: t("machines:node.platform"),
      meta: { label: t("machines:node.platform") },
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span>
            {row.original.os} / {row.original.arch} ·{" "}
            {t(`machines:formFactor.${row.original.form_factor}` as never, {
              defaultValue: row.original.form_factor,
            })}
          </span>
          <span className="font-mono text-muted-foreground">{row.original.kernel}</span>
        </div>
      ),
    },
    {
      id: "sandbox",
      header: t("machines:node.sandbox"),
      meta: { label: t("machines:node.sandbox") },
      cell: ({ row }) => (
        <div className="flex flex-wrap gap-1">
          {row.original.sandbox_runtimes.map((r) => (
            <Badge key={r} variant="secondary" className="font-mono">
              {r}
            </Badge>
          ))}
        </div>
      ),
    },
    {
      id: "agent",
      header: t("machines:node.agent"),
      meta: { label: t("machines:node.agent") },
      cell: ({ row }) => <span className="font-mono">{row.original.agent_version || "—"}</span>,
    },
    {
      id: "heartbeat",
      header: t("machines:node.heartbeat"),
      meta: { label: t("machines:node.heartbeat") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.last_heartbeat_at ? formatRelative(row.original.last_heartbeat_at) : "—"}
        </span>
      ),
    },
    ...(!readOnly
      ? [
          {
            id: "actions",
            header: () => <span className="sr-only">{t("common:table.actions")}</span>,
            meta: { className: "w-10" },
            cell: ({ row }) => {
              const n = row.original;
              return (
                <DropdownMenu>
                  <DropdownMenuTrigger
                    render={
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={t("machines:node.actionsFor", { name: n.hostname || n.id })}
                      />
                    }
                  >
                    <MoreHorizontalIcon />
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="end" className="w-44">
                    <DropdownMenuGroup>
                      {n.cordoned ? (
                        <DropdownMenuItem
                          onClick={() => op.mutate({ node: n, action: "uncordon" })}
                        >
                          {t("machines:nodeActions.uncordon")}
                        </DropdownMenuItem>
                      ) : (
                        <DropdownMenuItem onClick={() => op.mutate({ node: n, action: "cordon" })}>
                          {t("machines:nodeActions.cordon")}
                        </DropdownMenuItem>
                      )}
                      {n.draining ? null : (
                        <DropdownMenuItem onClick={() => op.mutate({ node: n, action: "drain" })}>
                          {t("machines:nodeActions.drain")}
                        </DropdownMenuItem>
                      )}
                    </DropdownMenuGroup>
                    <DropdownMenuSeparator />
                    <DropdownMenuGroup>
                      <DropdownMenuItem variant="destructive" onClick={() => setRemoving(n)}>
                        {t("machines:nodeActions.remove")}
                      </DropdownMenuItem>
                    </DropdownMenuGroup>
                  </DropdownMenuContent>
                </DropdownMenu>
              );
            },
          } satisfies ColumnDef<Node>,
        ]
      : []),
  ];

  return (
    <>
      <DataTable
        columns={columns}
        data={nodes}
        isPending={isPending}
        error={error}
        onRetry={onRetry}
        getRowId={(n) => n.id}
        defaultHidden={["agent", "sandbox"]}
        empty={{ icon: CpuIcon, ...empty }}
      />
      <ConfirmDialog
        open={removing !== null}
        onOpenChange={(o) => !o && setRemoving(null)}
        title={t("machines:nodeActions.removeTitle")}
        description={t("machines:nodeActions.removeDescription", {
          name: removing?.hostname || removing?.id || "",
        })}
        confirmLabel={t("machines:nodeActions.remove")}
        destructive
        onConfirm={async () => {
          if (removing) await op.mutateAsync({ node: removing, action: "remove" });
        }}
      />
    </>
  );
}
