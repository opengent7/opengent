import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { PackageIcon, RotateCcwIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { LazyDeferredDialog } from "~/components/LazyPanelBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  activeRolloutsPollQuery,
  isRolloutActive,
  isRolloutPolling,
  ROLLOUT_DETAIL_POLL_THRESHOLD,
  rolloutsQuery,
  useRolloutMutations,
} from "~/features/platform/api";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";
import { statusStyle, type Tone } from "~/lib/status";
import { cn } from "~/lib/utils";

type Rollout = components["schemas"]["RuntimeRollout"];
type RollbackSummary = components["schemas"]["RuntimeRolloutRollbackSummary"];
type RollbackCategoryKey = keyof RollbackSummary;
type RuntimeRolloutsSectionProps = {
  versions: components["schemas"]["RuntimeVersion"][];
};

const SECONDARY_PROGRESS_BADGES = [
  { key: "upgrading", className: "bg-info/10 text-info-foreground" },
  { key: "waiting_image", className: "bg-info/10 text-info-foreground" },
  { key: "pending", className: "bg-muted text-muted-foreground" },
  { key: "remaining_eligible", className: "bg-muted text-muted-foreground" },
  { key: "failed", className: "bg-error/10 text-error-foreground" },
] as const;

const ROLLBACK_SUMMARY_KEYS: readonly RollbackCategoryKey[] = [
  "pending",
  "rolling_back",
  "rolled_back",
  "failed",
  "skipped_incompatible",
  "skipped_overridden",
  "skipped_not_applied",
  "waiting_active_op",
];

const TONE_CLASS: Record<Tone, string> = {
  success: "bg-success/10 text-success-foreground",
  warning: "bg-warning/10 text-warning-foreground",
  error: "bg-error/10 text-error-foreground",
  info: "bg-info/10 text-info-foreground",
  neutral: "bg-muted text-muted-foreground",
  progress: "bg-info/10 text-info-foreground",
};

const loadRuntimeRolloutDialog = () =>
  import("~/features/platform/components/RuntimeRolloutDialog").then((m) => ({
    default: m.RuntimeRolloutDialog,
  }));

const loadReasonDialog = () =>
  import("~/features/platform/components/ReasonDialog").then((m) => ({
    default: m.ReasonDialog,
  }));

function canRollbackRollout(rollout: Rollout): boolean {
  if (rollout.rollback_status) return false;
  if (rollout.status === "cancelled") return (rollout.progress.applied ?? 0) > 0;
  return true;
}

export function RuntimeRolloutsSection({ versions }: RuntimeRolloutsSectionProps) {
  const { t } = useTranslation(["platform", "common", "status"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [cursor, setCursor] = useState<string | undefined>();
  const query = useQuery(rolloutsQuery(cursor));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "runtime_rollouts" },
  );
  const pageItems = query.data?.items;
  const basePollingRollouts = (pageItems ?? []).filter(isRolloutPolling);
  const useDetailPoll =
    !query.isPlaceholderData &&
    basePollingRollouts.length > 0 &&
    basePollingRollouts.length <= ROLLOUT_DETAIL_POLL_THRESHOLD;
  const activeRolloutIds = useDetailPoll ? basePollingRollouts.map((r) => r.id).toSorted() : [];
  const activePoll = useQuery(
    activeRolloutsPollQuery(
      activeRolloutIds,
      useDetailPoll ? basePollingRollouts : undefined,
      useDetailPoll ? query.dataUpdatedAt : undefined,
    ),
  );
  const polledById =
    useDetailPoll && activePoll.data && activePoll.dataUpdatedAt > query.dataUpdatedAt
      ? new Map(activePoll.data.map((r) => [r.id, r]))
      : null;
  const rollouts = pageItems
    ? polledById
      ? pageItems.map((r) => polledById.get(r.id) ?? r)
      : pageItems
    : undefined;
  const mutations = useRolloutMutations();
  const [creating, setCreating] = useState(false);
  const [promoting, setPromoting] = useState<Rollout | null>(null);
  const [cancelling, setCancelling] = useState<Rollout | null>(null);
  const [rollingBack, setRollingBack] = useState<Rollout | null>(null);

  const versionById = new Map(versions.map((rt) => [rt.id, rt.version]));
  const versionLabel = (rollout: Rollout) =>
    versionById.get(rollout.runtime_version_id) ?? rollout.runtime_version_id;

  const columns: ColumnDef<Rollout>[] = [
    {
      id: "version",
      header: t("platform:rollouts.version"),
      cell: ({ row }) => versionLabel(row.original),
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
      cell: ({ row }) => {
        const rollout = row.original;
        const summary = rollout.rollback_summary;
        const summaryItems = summary
          ? ROLLBACK_SUMMARY_KEYS.filter((key) => (summary[key] ?? 0) > 0)
          : [];
        return (
          <div className="flex flex-col gap-1.5 whitespace-normal">
            <div className="flex flex-wrap items-center gap-1.5">
              <StatusBadge kind="runtimeRollout" status={rollout.status} className="w-fit" />
              {rollout.rollback_status ? (
                <StatusBadge
                  kind="runtimeRolloutRollback"
                  status={rollout.rollback_status}
                  className="w-fit"
                />
              ) : null}
            </div>
            {rollout.rolled_back_at ? (
              <span className="text-xs text-muted-foreground tabular-nums">
                {t("platform:rollouts.rolledBackAt", {
                  date: formatDateTime(rollout.rolled_back_at),
                })}
              </span>
            ) : null}
            {rollout.pause_reason ? (
              <span className="text-xs text-muted-foreground">
                {t("platform:rollouts.pauseReason", { reason: rollout.pause_reason })}
              </span>
            ) : null}
            {summaryItems.length > 0 && summary ? (
              <div
                className="flex flex-wrap gap-1"
                aria-label={t("platform:rollouts.rollbackSummary")}
              >
                {summaryItems.map((key) => {
                  const style = statusStyle("runtimeRolloutRollbackCategory", key);
                  const label = t(`status:runtimeRolloutRollbackCategory.${key}`);
                  return (
                    <Badge
                      key={key}
                      variant="ghost"
                      className={cn(TONE_CLASS[style.tone], "tabular-nums")}
                    >
                      <style.icon
                        data-icon="inline-start"
                        className={cn(style.tone === "progress" && "animate-spin")}
                      />
                      {t("platform:rollouts.rollbackSummaryItem", {
                        label,
                        count: formatNumber(summary[key]),
                      })}
                    </Badge>
                  );
                })}
              </div>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "progress",
      header: t("platform:rollouts.progress"),
      cell: ({ row }) => {
        const p = row.original.progress;
        const applied = p.applied ?? 0;
        const total =
          applied +
          (p.pending ?? 0) +
          (p.waiting_image ?? 0) +
          (p.upgrading ?? 0) +
          (p.failed ?? 0) +
          (p.remaining_eligible ?? 0);
        const activeBadges = SECONDARY_PROGRESS_BADGES.filter((item) => (p[item.key] ?? 0) > 0);
        return (
          <div className="flex flex-col gap-1 whitespace-normal">
            <span className="tabular-nums">
              {t("platform:rollouts.progressSummary", {
                applied: formatNumber(applied),
                total: formatNumber(total),
              })}
            </span>
            {activeBadges.length > 0 ? (
              <div className="flex flex-wrap gap-1">
                {activeBadges.map((item) => (
                  <Badge
                    key={item.key}
                    variant="ghost"
                    className={cn(item.className, "tabular-nums")}
                  >
                    {t("platform:rollouts.progressBadge", {
                      label: t(`platform:rollouts.counts.${item.key}`),
                      count: formatNumber(p[item.key] ?? 0),
                    })}
                  </Badge>
                ))}
              </div>
            ) : null}
          </div>
        );
      },
    },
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
        const inProgressStatus =
          !rollout.rollback_status && (rollout.status === "active" || rollout.status === "paused");
        const allowRollback = canRollbackRollout(rollout);
        if (!inProgressStatus && !allowRollback) return null;
        return (
          <div className="flex flex-wrap gap-2">
            {inProgressStatus ? (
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
            ) : null}
            {inProgressStatus && rollout.strategy === "canary" && rollout.canary_percent < 100 ? (
              <Button size="sm" variant="outline" onClick={() => setPromoting(rollout)}>
                {t("platform:rollouts.promote")}
              </Button>
            ) : null}
            {allowRollback ? (
              <Button
                size="sm"
                variant="destructive-outline"
                disabled={mutations.rollback.isPending}
                onClick={() => setRollingBack(rollout)}
              >
                <RotateCcwIcon data-icon="inline-start" />
                {t("platform:rollouts.rollback")}
              </Button>
            ) : null}
            {inProgressStatus ? (
              <Button
                size="sm"
                variant="destructive-outline"
                onClick={() => setCancelling(rollout)}
              >
                {t("platform:rollouts.cancel")}
              </Button>
            ) : null}
          </div>
        );
      },
    },
  ];

  const currentDefault = versions.find((version) => version.is_default);
  const defaultNotice = t("platform:rollouts.defaultNotice", {
    version: currentDefault?.version ?? "—",
  });
  const hasPublished = versions.some((rt) => rt.status === "published");
  const hasActiveRollout = Boolean(rollouts?.some(isRolloutActive));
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
          <h2 className="text-sm font-medium">{t("platform:rollouts.title")}</h2>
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
        data={rollouts}
        isPending={query.isPending}
        isRefreshing={query.isFetching && query.isPlaceholderData}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(r) => r.id}
        pagination={pagination}
        empty={{ icon: PackageIcon, title: t("platform:rollouts.empty") }}
      />
      {creating ? (
        <LazyDeferredDialog
          load={loadRuntimeRolloutDialog}
          onClose={() => setCreating(false)}
          componentProps={{ versions, onClose: () => setCreating(false) }}
        />
      ) : null}
      {promoting ? (
        <LazyDeferredDialog
          load={loadRuntimeRolloutDialog}
          onClose={() => setPromoting(null)}
          componentProps={{ versions, rollout: promoting, onClose: () => setPromoting(null) }}
        />
      ) : null}
      {rollingBack ? (
        <LazyDeferredDialog
          load={loadReasonDialog}
          onClose={() => setRollingBack(null)}
          componentProps={{
            title: t("platform:rollouts.rollbackTitle", { version: versionLabel(rollingBack) }),
            description: t("platform:rollouts.rollbackDescription") + " " + defaultNotice,
            label: t("platform:rollouts.rollbackReason"),
            confirmLabel: t("platform:rollouts.rollback"),
            optional: true,
            maxLength: 500,
            onConfirm: (reason: string) =>
              mutations.rollback.mutateAsync({
                id: rollingBack.id,
                reason: reason || undefined,
              }),
            onClose: () => setRollingBack(null),
          }}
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
