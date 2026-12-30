import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { LogOutIcon, MonitorSmartphoneIcon, RefreshCwIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { toast } from "~/components/ui/toast";
import { meKeys, mySessionsQuery } from "~/features/auth/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Session = components["schemas"]["Session"];

const MAX_REVOKE_CONCURRENCY = 6;

export async function runSettledWithConcurrency<T>(
  items: readonly T[],
  limit: number,
  task: (item: T) => Promise<unknown>,
): Promise<{ succeeded: number; failed: number }> {
  let succeeded = 0;
  let failed = 0;
  let nextIndex = 0;
  const workerCount = Math.min(Math.max(1, limit), items.length);
  const workers = Array.from({ length: workerCount }, async () => {
    while (nextIndex < items.length) {
      const index = nextIndex;
      nextIndex += 1;
      try {
        await task(items[index]!);
        succeeded += 1;
      } catch {
        failed += 1;
      }
    }
  });
  await Promise.all(workers);
  return { succeeded, failed };
}

export function MySessionsPage() {
  const { t } = useTranslation(["auth", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const queryClient = useQueryClient();
  const query = useQuery(mySessionsQuery());
  const [revoking, setRevoking] = useState<Session | null>(null);
  const [revokingOthers, setRevokingOthers] = useState(false);

  const items = query.data?.items ?? [];
  const otherSessions = items.filter((s) => !s.current);

  const revoke = useApiMutation({
    mutationFn: (session: Session) => api.me.revokeMySession({ path: { session: session.id } }),
    invalidate: [meKeys.sessions()],
    success: t("auth:sessions.revoked"),
  });

  const revokeOthers = async () => {
    const targets = items.filter((s) => !s.current);
    if (targets.length === 0) return;
    const { succeeded, failed } = await runSettledWithConcurrency(
      targets,
      MAX_REVOKE_CONCURRENCY,
      (s) => api.me.revokeMySession({ path: { session: s.id } }),
    );
    await queryClient.invalidateQueries({ queryKey: meKeys.sessions() });
    if (failed === 0) {
      toast.add({
        type: "success",
        title: t("auth:sessions.revokeOthersDone", { count: succeeded }),
      });
    } else {
      toast.add({
        type: "warning",
        title: t("auth:sessions.revokeOthersPartial", { succeeded, failed }),
      });
    }
  };

  const columns: ColumnDef<Session>[] = [
    {
      id: "device",
      header: t("auth:sessions.fields.device"),
      cell: ({ row }) => {
        const s = row.original;
        return (
          <div className="flex flex-col gap-0.5">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium">{s.device || "—"}</span>
              {s.current ? <Badge variant="secondary">{t("auth:sessions.current")}</Badge> : null}
            </div>
            {s.user_agent ? (
              <span
                className="max-w-md truncate text-xs text-muted-foreground"
                title={s.user_agent}
              >
                {s.user_agent}
              </span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "ip",
      header: t("auth:sessions.fields.ip"),
      meta: { label: t("auth:sessions.fields.ip") },
      cell: ({ row }) => (
        <span className="font-mono text-xs text-muted-foreground">{row.original.ip || "—"}</span>
      ),
    },
    {
      id: "lastUsed",
      header: t("auth:sessions.fields.lastUsed"),
      meta: { label: t("auth:sessions.fields.lastUsed") },
      cell: ({ row }) => (
        <span className="whitespace-nowrap text-xs text-muted-foreground tabular-nums">
          {formatDateTime(row.original.last_used_at)}
        </span>
      ),
    },
    {
      id: "createdAt",
      header: t("auth:sessions.fields.createdAt"),
      meta: { label: t("auth:sessions.fields.createdAt") },
      cell: ({ row }) => (
        <span className="whitespace-nowrap text-xs text-muted-foreground tabular-nums">
          {formatDateTime(row.original.created_at)}
        </span>
      ),
    },
    {
      id: "expiresAt",
      header: t("auth:sessions.fields.expiresAt"),
      meta: { label: t("auth:sessions.fields.expiresAt") },
      cell: ({ row }) => (
        <span className="whitespace-nowrap text-xs text-muted-foreground tabular-nums">
          {formatDateTime(row.original.expires_at)}
        </span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-28 text-right" },
      cell: ({ row }) =>
        row.original.current ? null : (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="text-destructive hover:text-destructive"
            disabled={revoke.isPending}
            onClick={() => setRevoking(row.original)}
          >
            <LogOutIcon data-icon="inline-start" />
            {t("auth:sessions.revoke")}
          </Button>
        ),
    },
  ];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("auth:sessions.title")}
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={query.isFetching}
              onClick={() => void query.refetch()}
            >
              <RefreshCwIcon
                data-icon="inline-start"
                className={query.isFetching ? "animate-spin" : undefined}
              />
              {t("common:actions.refresh")}
            </Button>
            {otherSessions.length > 0 ? (
              <Button
                type="button"
                variant="destructive"
                size="sm"
                onClick={() => setRevokingOthers(true)}
              >
                <LogOutIcon data-icon="inline-start" />
                {t("auth:sessions.revokeOthers", { count: otherSessions.length })}
              </Button>
            ) : null}
          </div>
        }
      />
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        isRefreshing={query.isFetching && !query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(s) => s.id}
        empty={{
          icon: MonitorSmartphoneIcon,
          title: t("auth:sessions.empty"),
          description: t("auth:sessions.emptyDescription"),
        }}
      />
      {revoking ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setRevoking(null)}
          title={t("auth:sessions.revokeTitle", { device: revoking.device || revoking.id })}
          description={t("auth:sessions.revokeDescription")}
          confirmLabel={t("auth:sessions.revoke")}
          destructive
          onConfirm={() => revoke.mutateAsync(revoking)}
        />
      ) : null}
      <ConfirmDialog
        open={revokingOthers}
        onOpenChange={setRevokingOthers}
        title={t("auth:sessions.revokeOthersTitle", { count: otherSessions.length })}
        description={t("auth:sessions.revokeOthersDescription")}
        confirmLabel={t("auth:sessions.revoke")}
        destructive
        onConfirm={revokeOthers}
      />
    </div>
  );
}
