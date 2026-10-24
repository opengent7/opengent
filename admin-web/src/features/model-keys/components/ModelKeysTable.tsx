import type { ColumnDef } from "@tanstack/react-table";
import { KeyRoundIcon } from "lucide-react";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { DataTable, type CursorPagination } from "~/components/DataTable";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import type { ModelVirtualKey } from "~/features/model-keys/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type ModelKeysTableProps = {
  data: ModelVirtualKey[] | undefined;
  isPending: boolean;
  error: unknown;
  onRetry: () => void;
  pagination: CursorPagination;
  /** 显示成员列（租户管理员的列表）。 */
  showMember?: boolean;
  onRotate?: (key: ModelVirtualKey) => void;
  onRevoke: (key: ModelVirtualKey) => void;
  empty: { title: string; description: string; action?: ReactNode };
  toolbar?: ReactNode;
};

/** 模型 API Key 列表：名称、项目、令牌末 4 位、限制、状态、有效期与最近使用；有效的 Key 可以轮换（本人）或吊销。 */
export function ModelKeysTable({
  data,
  isPending,
  error,
  onRetry,
  pagination,
  showMember = false,
  onRotate,
  onRevoke,
  empty,
  toolbar,
}: ModelKeysTableProps) {
  const { t } = useTranslation(["modelKeys", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const columns: ColumnDef<ModelVirtualKey>[] = [
    {
      id: "name",
      header: t("modelKeys:fields.name"),
      cell: ({ row }) => row.original.name || t("modelKeys:unnamed"),
    },
    ...(showMember
      ? [
          {
            id: "member",
            header: t("modelKeys:fields.member"),
            meta: { label: t("modelKeys:fields.member") },
            cell: ({ row }) => (
              <div className="flex flex-col">
                <span>{row.original.user_name || row.original.user_id}</span>
                {row.original.user_email ? (
                  <span className="text-xs text-muted-foreground">{row.original.user_email}</span>
                ) : null}
              </div>
            ),
          } satisfies ColumnDef<ModelVirtualKey>,
        ]
      : []),
    {
      id: "project",
      header: t("modelKeys:fields.project"),
      meta: { label: t("modelKeys:fields.project") },
      cell: ({ row }) => row.original.project_name,
    },
    {
      id: "token",
      header: t("modelKeys:fields.token"),
      meta: { label: t("modelKeys:fields.token") },
      cell: ({ row }) => <span className="font-mono">ogvk.…{row.original.last4}</span>,
    },
    {
      id: "restrictions",
      header: t("modelKeys:fields.modelPatterns"),
      meta: { label: t("modelKeys:fields.modelPatterns") },
      cell: ({ row }) =>
        row.original.model_patterns.length > 0 ? (
          <span className="font-mono text-xs">{row.original.model_patterns.join(", ")}</span>
        ) : (
          <span className="text-muted-foreground">{t("modelKeys:allModels")}</span>
        ),
    },
    {
      id: "status",
      header: t("modelKeys:fields.status"),
      meta: { label: t("modelKeys:fields.status") },
      cell: ({ row }) => (
        <div className="flex flex-col gap-0.5">
          <StatusBadge kind="modelVirtualKey" status={row.original.status} />
          {row.original.revoked_reason ? (
            <span className="text-xs text-muted-foreground">
              {t(`modelKeys:revokedReasons.${row.original.revoked_reason}`)}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "expiresAt",
      header: t("modelKeys:fields.expiresAt"),
      meta: { label: t("modelKeys:fields.expiresAt") },
      cell: ({ row }) => (
        <span className="tabular-nums">{formatDateTime(row.original.expires_at)}</span>
      ),
    },
    {
      id: "lastUsed",
      header: t("modelKeys:fields.lastUsed"),
      meta: { label: t("modelKeys:fields.lastUsed") },
      cell: ({ row }) =>
        row.original.last_used_at ? (
          <span className="tabular-nums">{formatDateTime(row.original.last_used_at)}</span>
        ) : (
          t("modelKeys:neverUsed")
        ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      cell: ({ row }) =>
        row.original.status === "revoked" ? null : (
          <div className="flex justify-end gap-1">
            {onRotate && row.original.status === "active" ? (
              <Button variant="ghost" size="sm" onClick={() => onRotate(row.original)}>
                {t("modelKeys:rotate.action")}
              </Button>
            ) : null}
            <Button variant="ghost" size="sm" onClick={() => onRevoke(row.original)}>
              {t("modelKeys:revoke.action")}
            </Button>
          </div>
        ),
    },
  ];
  return (
    <DataTable
      columns={columns}
      data={data}
      isPending={isPending}
      error={error}
      onRetry={onRetry}
      getRowId={(k) => k.id}
      pagination={pagination}
      toolbar={toolbar}
      empty={{ icon: KeyRoundIcon, ...empty }}
    />
  );
}
