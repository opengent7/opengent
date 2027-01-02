import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { InfoIcon, RefreshCwIcon, RotateCcwIcon, SlidersHorizontalIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { AdvancedSection } from "~/components/AdvancedSection";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { LazyDeferredDialog } from "~/components/LazyPanelBoundary";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { multiCloudRolloutQuery } from "~/features/platform/api";
import {
  blockingKeysForTransition,
  MULTI_CLOUD_BLOCKER_KEYS,
  ROLLOUT_TRANSITIONS,
  totalBlockers,
  type MultiCloudRolloutState,
} from "~/features/platform/multiCloud";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type RolloutStatus = components["schemas"]["MultiCloudRolloutStatus"];

const ROLLOUT_BADGE_CLASS: Record<MultiCloudRolloutState, string> = {
  disabled: "bg-muted text-muted-foreground",
  upgrading: "bg-info/10 text-info-foreground",
  enabled: "bg-success/10 text-success-foreground",
  draining: "bg-warning/10 text-warning-foreground",
};

const loadRolloutTransitionDialog = () =>
  import("~/features/platform/components/RolloutTransitionDialog").then((m) => ({
    default: m.RolloutTransitionDialog,
  }));
const loadResolveTransitionDialog = () =>
  import("~/features/platform/components/ResolveTransitionDialog").then((m) => ({
    default: m.ResolveTransitionDialog,
  }));
const loadClearFreshCreateGrantDialog = () =>
  import("~/features/platform/components/ClearFreshCreateGrantDialog").then((m) => ({
    default: m.ClearFreshCreateGrantDialog,
  }));

type ActiveDialog =
  | { kind: "transition"; next: MultiCloudRolloutState }
  | { kind: "resolveTransition" }
  | { kind: "clearFreshCreateGrant" }
  | null;

export function MultiCloudRolloutCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(multiCloudRolloutQuery());

  if (query.isPending) {
    return (
      <Card data-testid="multi-cloud-rollout-card">
        <CardHeader>
          <CardTitle>{t("multiCloud.title")}</CardTitle>
        </CardHeader>
        <CardContent>
          <Skeleton className="h-16" />
        </CardContent>
      </Card>
    );
  }
  if (query.isError) {
    return (
      <Card data-testid="multi-cloud-rollout-card">
        <CardHeader>
          <CardTitle>{t("multiCloud.title")}</CardTitle>
        </CardHeader>
        <CardContent>
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        </CardContent>
      </Card>
    );
  }

  return (
    <MultiCloudRolloutPanel
      status={query.data}
      refreshing={query.isFetching && !query.isPending}
      onRefresh={() => void query.refetch()}
    />
  );
}

type MultiCloudRolloutPanelProps = {
  status: RolloutStatus;
  refreshing: boolean;
  onRefresh: () => void;
};

function MultiCloudRolloutPanel({ status, refreshing, onRefresh }: MultiCloudRolloutPanelProps) {
  const { t } = useTranslation(["platform", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [showAllBlockers, setShowAllBlockers] = useState(false);
  const [activeDialog, setActiveDialog] = useState<ActiveDialog>(null);

  const nextStates = ROLLOUT_TRANSITIONS[status.rollout];
  const activeBlockersCount = totalBlockers(status.blockers);
  const compactDisabled = status.rollout === "disabled" && activeBlockersCount === 0;
  const nonZeroBlockerKeys = MULTI_CLOUD_BLOCKER_KEYS.filter((key) => status.blockers[key] > 0);
  const displayedBlockerKeys = showAllBlockers ? MULTI_CLOUD_BLOCKER_KEYS : nonZeroBlockerKeys;

  if (compactDisabled) {
    return (
      <Card data-testid="multi-cloud-rollout-card">
        <CardHeader>
          <CardTitle className="flex flex-wrap items-center gap-2">
            <span>{t("platform:multiCloud.title")}</span>
            <Badge variant="ghost" className={ROLLOUT_BADGE_CLASS.disabled}>
              {t("platform:multiCloud.states.disabled")}
            </Badge>
          </CardTitle>
          <CardDescription>{t("platform:multiCloud.stateDescriptions.disabled")}</CardDescription>
          <CardAction>
            <Button
              type="button"
              size="sm"
              onClick={() => setActiveDialog({ kind: "transition", next: "upgrading" })}
            >
              {t("platform:multiCloud.transitions.upgrading.action")}
            </Button>
          </CardAction>
        </CardHeader>
        {activeDialog?.kind === "transition" ? (
          <LazyDeferredDialog
            load={loadRolloutTransitionDialog}
            onClose={() => setActiveDialog(null)}
            componentProps={{
              from: status.rollout,
              to: activeDialog.next,
              onClose: () => setActiveDialog(null),
            }}
          />
        ) : null}
      </Card>
    );
  }

  return (
    <Card data-testid="multi-cloud-rollout-card">
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2">
          <span>{t("platform:multiCloud.title")}</span>
          <Badge variant="ghost" className={ROLLOUT_BADGE_CLASS[status.rollout]}>
            {t(`platform:multiCloud.states.${status.rollout}`)}
          </Badge>
        </CardTitle>
        <CardDescription>
          {t(`platform:multiCloud.stateDescriptions.${status.rollout}`)}
        </CardDescription>
        <CardAction>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={refreshing}
            onClick={onRefresh}
          >
            <RefreshCwIcon data-icon="inline-start" className={refreshing ? "animate-spin" : ""} />
            {t("common:actions.refresh")}
          </Button>
        </CardAction>
      </CardHeader>
      <CardContent className="flex flex-col gap-5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            {nextStates.map((next) => {
              const blocking = blockingKeysForTransition(next, status.blockers);
              const blocked = blocking.length > 0;
              const isDestructive = next === "draining" || next === "disabled";
              return (
                <Button
                  key={next}
                  type="button"
                  size="sm"
                  variant={isDestructive ? "outline" : "default"}
                  disabled={blocked}
                  title={
                    blocked
                      ? t("platform:multiCloud.transitionBlockedTooltip", {
                          blockers: blocking
                            .map((k) => t(`platform:multiCloud.blockers.${k}`))
                            .join(", "),
                        })
                      : undefined
                  }
                  onClick={() => setActiveDialog({ kind: "transition", next })}
                >
                  {t(`platform:multiCloud.transitions.${next}.action`)}
                </Button>
              );
            })}
          </div>
          <span className="text-xs text-muted-foreground tabular-nums">
            {t("platform:multiCloud.ledgerInstalledAt", {
              when: formatDateTime(status.transition_ledger_installed_at),
            })}
          </span>
        </div>

        {nextStates.some((next) => blockingKeysForTransition(next, status.blockers).length > 0) ? (
          <p className="text-xs text-muted-foreground">
            {t("platform:multiCloud.transitionBlockedHint")}
          </p>
        ) : null}

        <div className="flex flex-col gap-3 border-t pt-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-1.5">
              <h3 className="text-sm font-medium">{t("platform:multiCloud.blockersTitle")}</h3>
              <HelpTip content={t("platform:multiCloud.blockersHelp")} />
              {activeBlockersCount > 0 ? (
                <Badge
                  variant="ghost"
                  className="bg-warning/10 text-warning-foreground tabular-nums"
                >
                  {t("platform:multiCloud.activeBlockersBadge", { count: activeBlockersCount })}
                </Badge>
              ) : null}
            </div>
            <Button
              type="button"
              size="xs"
              variant="ghost"
              onClick={() => setShowAllBlockers((prev) => !prev)}
            >
              {t(
                showAllBlockers
                  ? "platform:multiCloud.showNonZeroBlockers"
                  : "platform:multiCloud.showAllBlockers",
              )}
            </Button>
          </div>
          {displayedBlockerKeys.length === 0 ? (
            <p className="text-xs text-muted-foreground">
              {t("platform:multiCloud.allBlockersZero")}
            </p>
          ) : (
            <dl className="grid grid-cols-1 gap-x-6 gap-y-2 text-xs sm:grid-cols-2 lg:grid-cols-3">
              {displayedBlockerKeys.map((key) => {
                const count = status.blockers[key];
                return (
                  <div
                    key={key}
                    className="flex items-center justify-between gap-3 rounded-lg bg-muted/30 px-3 py-2"
                  >
                    <dt className="text-muted-foreground">
                      {t(`platform:multiCloud.blockers.${key}`)}
                    </dt>
                    <dd
                      className={
                        count > 0
                          ? "font-mono font-medium text-warning-foreground tabular-nums"
                          : "font-mono text-muted-foreground tabular-nums"
                      }
                    >
                      {count}
                    </dd>
                  </div>
                );
              })}
            </dl>
          )}
        </div>

        <AdvancedSection
          title={t("platform:multiCloud.maintenance.title")}
          description={t("platform:multiCloud.maintenance.description")}
          badge={
            status.blockers.unreconciled_transitions > 0
              ? t("platform:multiCloud.maintenance.unreconciledBadge", {
                  count: status.blockers.unreconciled_transitions,
                })
              : undefined
          }
          defaultOpen={false}
          testId="multi-cloud-maintenance-section"
        >
          <Alert>
            <InfoIcon />
            <AlertDescription className="text-xs">
              {t("platform:multiCloud.maintenance.preferMachineHint")}
            </AlertDescription>
          </Alert>
          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() => setActiveDialog({ kind: "resolveTransition" })}
            >
              <SlidersHorizontalIcon data-icon="inline-start" />
              {t("platform:multiCloud.resolveTransition.trigger")}
            </Button>
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() => setActiveDialog({ kind: "clearFreshCreateGrant" })}
            >
              <RotateCcwIcon data-icon="inline-start" />
              {t("platform:multiCloud.clearGrant.trigger")}
            </Button>
          </div>
        </AdvancedSection>

        {activeDialog?.kind === "transition" ? (
          <LazyDeferredDialog
            load={loadRolloutTransitionDialog}
            onClose={() => setActiveDialog(null)}
            componentProps={{
              from: status.rollout,
              to: activeDialog.next,
              onClose: () => setActiveDialog(null),
            }}
          />
        ) : null}
        {activeDialog?.kind === "resolveTransition" ? (
          <LazyDeferredDialog
            load={loadResolveTransitionDialog}
            onClose={() => setActiveDialog(null)}
            componentProps={{ onClose: () => setActiveDialog(null) }}
          />
        ) : null}
        {activeDialog?.kind === "clearFreshCreateGrant" ? (
          <LazyDeferredDialog
            load={loadClearFreshCreateGrantDialog}
            onClose={() => setActiveDialog(null)}
            componentProps={{ onClose: () => setActiveDialog(null) }}
          />
        ) : null}
      </CardContent>
    </Card>
  );
}
