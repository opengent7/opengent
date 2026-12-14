import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { PackageIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { rolloutsQuery, useRolloutMutations } from "~/features/platform/api";
import { RuntimeRolloutDialog } from "~/features/platform/components/RuntimeRolloutDialog";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

type Rollout = components["schemas"]["RuntimeRollout"];
type RuntimeRolloutsSectionProps = { versions: components["schemas"]["RuntimeVersion"][] };
/** waiting_image 表示等待自定义镜像在目标 Runtime 上构建完成，不计入失败率。 */
const counts = [
  "pending",
  "waiting_image",
  "upgrading",
  "applied",
  "failed",
  "remaining_eligible",
] as const;

export function RuntimeRolloutsSection({ versions }: RuntimeRolloutsSectionProps) {
  const { t } = useTranslation(["platform", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const query = useQuery(rolloutsQuery());
  const mutations = useRolloutMutations();
  const [creating, setCreating] = useState(false);
  const [promoting, setPromoting] = useState<Rollout | null>(null);
  const [cancelling, setCancelling] = useState<Rollout | null>(null);
  const columns: ColumnDef<Rollout>[] = [
    {
      id: "version",
      header: t("platform:rollouts.version"),
      cell: ({ row }) =>
        versions.find((rt) => rt.id === row.original.runtime_version_id)?.version ??
        row.original.runtime_version_id,
    },
    {
      id: "strategy",
      header: t("platform:rollouts.strategy"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-1">
          <span>{t(`platform:rollouts.strategies.${row.original.strategy}`)}</span>
          {row.original.strategy === "canary" ? (
            <span className="text-muted-foreground tabular-nums">
              {t("platform:rollouts.canarySummary", {
                percent: formatNumber(row.original.canary_percent),
                threshold: formatNumber(row.original.failure_threshold_percent),
              })}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "status",
      header: t("platform:rollouts.status"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-1">
          <StatusBadge kind="runtimeRollout" status={row.original.status} className="w-fit" />
          {row.original.pause_reason ? (
            <span className="text-muted-foreground">
              {t("platform:rollouts.pauseReason", { reason: row.original.pause_reason })}
            </span>
          ) : null}
        </div>
      ),
    },
    ...counts.map((key): ColumnDef<Rollout> => ({
      id: key,
      header: t(`platform:rollouts.counts.${key}`),
      cell: ({ row }) => (
        <span className="tabular-nums">{formatNumber(row.original.progress[key] ?? 0)}</span>
      ),
    })),
    {
      id: "created",
      header: t("platform:rollouts.created"),
      cell: ({ row }) => formatDateTime(row.original.created_at),
    },
    {
      id: "actions",
      header: t("common:table.actions"),
      cell: ({ row }) => {
        const rollout = row.original;
        if (rollout.status !== "active" && rollout.status !== "paused") return null;
        return (
          <div className="flex flex-wrap gap-2">
            <Button
              size="sm"
              variant="outline"
              disabled={mutations.action.isPending}
              onClick={() =>
                mutations.action.mutate({
                  id: rollout.id,
                  action: rollout.status === "active" ? "pause" : "resume",
                })
              }
            >
              {t(
                rollout.status === "active"
                  ? "platform:rollouts.pause"
                  : "platform:rollouts.resume",
              )}
            </Button>
            {rollout.strategy === "canary" && rollout.canary_percent < 100 ? (
              <Button size="sm" variant="outline" onClick={() => setPromoting(rollout)}>
                {t("platform:rollouts.promote")}
              </Button>
            ) : null}
            <Button size="sm" variant="destructive-outline" onClick={() => setCancelling(rollout)}>
              {t("platform:rollouts.cancel")}
            </Button>
          </div>
        );
      },
    },
  ];
  const hasPublished = versions.some((rt) => rt.status === "published");
  const hasActiveRollout = Boolean(
    query.data?.some((r) => r.status === "active" || r.status === "paused"),
  );
  const createDisabled = !query.isSuccess || !hasPublished || hasActiveRollout;
  const createDisabledReason = !hasPublished
    ? t("platform:rollouts.disabledNoPublished")
    : hasActiveRollout
      ? t("platform:rollouts.disabledActiveExists")
      : undefined;
  return (
    <section className="flex flex-col gap-4" aria-label={t("platform:rollouts.title")}>
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-0.5">
          <h2 className="text-base font-semibold">{t("platform:rollouts.title")}</h2>
          <p className="text-xs text-muted-foreground">{t("platform:rollouts.description")}</p>
        </div>
        <div className="flex flex-col items-end gap-1">
          <Button
            disabled={createDisabled}
            title={createDisabledReason}
            onClick={() => setCreating(true)}
          >
            {t("platform:rollouts.create")}
          </Button>
          {createDisabledReason && query.isSuccess ? (
            <span className="text-xs text-muted-foreground">{createDisabledReason}</span>
          ) : null}
        </div>
      </div>
      <DataTable
        columns={columns}
        data={query.data}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(r) => r.id}
        empty={{ icon: PackageIcon, title: t("platform:rollouts.empty") }}
      />
      {creating ? (
        <RuntimeRolloutDialog versions={versions} onClose={() => setCreating(false)} />
      ) : null}
      {promoting ? (
        <RuntimeRolloutDialog
          versions={versions}
          rollout={promoting}
          onClose={() => setPromoting(null)}
        />
      ) : null}
      {cancelling ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setCancelling(null)}
          title={t("platform:rollouts.cancel")}
          description={t("platform:rollouts.cancelHelp")}
          confirmLabel={t("platform:rollouts.cancel")}
          destructive
          onConfirm={() => mutations.action.mutateAsync({ id: cancelling.id, action: "cancel" })}
        />
      ) : null}
    </section>
  );
}
