import { useQuery } from "@tanstack/react-query";
import {
  CheckSquareIcon,
  FlagIcon,
  PlayIcon,
  PlusIcon,
  RefreshCwIcon,
  ShieldCheckIcon,
} from "~/components/icons";
import { memo, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { BackLink } from "~/components/BackLink";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Skeleton } from "~/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import {
  computeLiveArmComparisons,
  type EvalTrial,
  evalKeys,
  evalRunDetailQuery,
  evalSuiteQuery,
  isTrialActive,
  trialTotalTokens,
} from "~/features/agent-eval/api";
import { allRouteGroupsQuery } from "~/features/model-gateway/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatNumber } from "~/lib/format";
import {
  computeVirtualWindow,
  DEFAULT_ROW_HEIGHT,
  DEFAULT_VIEWPORT_HEIGHT,
  DEFAULT_VIRTUAL_THRESHOLD,
} from "~/lib/virtualWindow";

const loadClaimTrialDialog = () =>
  import("~/features/agent-eval/components/ClaimTrialDialog").then((m) => ({
    default: m.ClaimTrialDialog,
  }));
const loadDriveTrialDialog = () =>
  import("~/features/agent-eval/components/DriveTrialDialog").then((m) => ({
    default: m.DriveTrialDialog,
  }));
const loadCompleteTrialDialog = () =>
  import("~/features/agent-eval/components/CompleteTrialDialog").then((m) => ({
    default: m.CompleteTrialDialog,
  }));
const loadTrialDetailSheet = () =>
  import("~/features/agent-eval/components/TrialDetailSheet").then((m) => ({
    default: m.TrialDetailSheet,
  }));

type EvalRunDetailPageProps = {
  tenant: string;
  runId: string;
};

export function EvalRunDetailPage({ tenant, runId }: EvalRunDetailPageProps) {
  const { t } = useTranslation(["agentEval", "common"]);

  const detailQuery = useQuery(evalRunDetailQuery(tenant, runId));
  const run = detailQuery.data?.run;
  const trials = detailQuery.data?.trials ?? [];

  const suiteQuery = useQuery({
    ...evalSuiteQuery(tenant, run?.suite_id ?? ""),
    enabled: Boolean(run?.suite_id),
  });
  const routeGroupsQuery = useQuery(allRouteGroupsQuery(tenant));
  const routeGroupById = new Map((routeGroupsQuery.data ?? []).map((rg) => [rg.id, rg]));

  const [claiming, setClaiming] = useState(false);
  const [confirmFinish, setConfirmFinish] = useState(false);
  const [drivingTrial, setDrivingTrial] = useState<EvalTrial | null>(null);
  const [completingTrial, setCompletingTrial] = useState<EvalTrial | null>(null);
  const [inspectingTrial, setInspectingTrial] = useState<EvalTrial | null>(null);

  const finishRun = useApiMutation({
    mutationFn: () =>
      api.agentEval.finishEvalRun({
        path: { run: runId },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    invalidate: [
      evalKeys.run(tenant, runId),
      ...(run?.suite_id ? [evalKeys.runs(tenant, run.suite_id)] : []),
    ],
    success: t("agentEval:runDetail.finishedToast"),
  });

  if (detailQuery.isPending) {
    return (
      <div className="flex flex-col gap-6">
        <Skeleton className="h-8 w-56" />
        <Skeleton className="h-40 w-full" />
      </div>
    );
  }

  if (detailQuery.error || !run) {
    return (
      <div className="flex flex-col gap-6">
        <BackLink to="/t/$tenantSlug/eval" params={{ tenantSlug: tenant }}>
          {t("agentEval:backToSuites")}
        </BackLink>
        <ErrorAlert error={detailQuery.error} onRetry={() => void detailQuery.refetch()} />
      </div>
    );
  }

  const runActive = run.status === "queued" || run.status === "running";
  const hasActiveTrials = trials.some(isTrialActive);
  const armComparisons =
    run.summary.arms.length > 0 ? run.summary.arms : computeLiveArmComparisons(run.arms, trials);

  return (
    <div className="flex min-w-0 flex-col gap-6">
      <div className="flex flex-col gap-2">
        <BackLink
          to="/t/$tenantSlug/eval/suites/$suiteId"
          params={{ tenantSlug: tenant, suiteId: run.suite_id }}
        >
          {t("agentEval:backToSuite")}
        </BackLink>
        <PageHeader
          title={t("agentEval:runDetail.title", { id: run.id })}
          actions={
            <div className="flex flex-wrap items-center gap-2">
              <Button
                size="sm"
                variant="outline"
                onClick={() => void detailQuery.refetch()}
                disabled={detailQuery.isFetching}
              >
                <RefreshCwIcon data-icon="inline-start" />
                {t("agentEval:runDetail.refresh")}
              </Button>
              {runActive ? (
                <>
                  <Button size="sm" onClick={() => setClaiming(true)}>
                    <PlusIcon data-icon="inline-start" />
                    {t("agentEval:runDetail.claimTrial")}
                  </Button>
                  <Button size="sm" variant="outline" onClick={() => setConfirmFinish(true)}>
                    <FlagIcon data-icon="inline-start" />
                    {t("agentEval:runDetail.finishRun")}
                  </Button>
                </>
              ) : null}
            </div>
          }
        />
        <div className="flex flex-wrap items-center gap-2">
          <StatusBadge kind="evalRun" status={run.status} />
          <Badge variant="outline">{t(`agentEval:verdictModes.${run.verdict_mode}`)}</Badge>
          <Badge variant="outline">
            <ShieldCheckIcon data-icon="inline-start" />
            {t("agentEval:runDetail.shadowDeniedBadge")}
          </Badge>
          <Badge variant="outline">{t("agentEval:runDetail.fleetGuardBadge")}</Badge>
          {hasActiveTrials ? (
            <Badge variant="secondary">{t("agentEval:runDetail.pollingActive")}</Badge>
          ) : null}
        </div>
      </div>

      <Card className="pb-0">
        <CardHeader>
          <CardTitle className="text-sm">{t("agentEval:runDetail.armComparisonTitle")}</CardTitle>
          {runActive ? (
            <CardDescription>{t("agentEval:runDetail.armComparisonLiveNote")}</CardDescription>
          ) : null}
        </CardHeader>
        <CardContent className="p-0">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="px-2.5">{t("agentEval:runDetail.armColumns.arm")}</TableHead>
                <TableHead className="px-2.5">
                  {t("agentEval:runDetail.armColumns.routeGroup")}
                </TableHead>
                <TableHead className="px-2.5">
                  {t("agentEval:runDetail.armColumns.agentVersion")}
                </TableHead>
                <TableHead className="px-2.5">
                  {t("agentEval:runDetail.armColumns.passRate")}
                </TableHead>
                <TableHead className="px-2.5">
                  {t("agentEval:runDetail.armColumns.breakdown")}
                </TableHead>
                <TableHead className="px-2.5">
                  {t("agentEval:runDetail.armColumns.tokens")}
                </TableHead>
                <TableHead className="px-2.5">
                  {t("agentEval:runDetail.armColumns.failovers")}
                </TableHead>
                <TableHead className="px-2.5">
                  {t("agentEval:runDetail.armColumns.avgLatency")}
                </TableHead>
                <TableHead className="px-2.5 text-right">
                  {t("agentEval:runDetail.armColumns.cost")}
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {armComparisons.map((arm) => {
                const rg = routeGroupById.get(arm.route_group_id);
                return (
                  <TableRow key={arm.arm_key}>
                    <TableCell className="px-2.5 font-medium">{arm.arm_key}</TableCell>
                    <TableCell className="max-w-[160px] px-2.5" title={arm.route_group_id}>
                      {rg ? (
                        <span className="block truncate text-xs font-medium">{rg.name}</span>
                      ) : (
                        <span className="block truncate font-mono text-xs text-muted-foreground">
                          {arm.route_group_id}
                        </span>
                      )}
                    </TableCell>
                    <TableCell className="max-w-[120px] truncate px-2.5 font-mono text-xs">
                      {arm.agent_version || "—"}
                    </TableCell>
                    <TableCell className="px-2.5 font-mono font-medium tabular-nums">
                      {Math.round(arm.pass_rate * 100)}%
                    </TableCell>
                    <TableCell className="px-2.5 font-mono text-xs tabular-nums">
                      {arm.trials_passed} / {arm.trials_failed} / {arm.trials_blocked} /{" "}
                      {arm.trials_infra_error}
                    </TableCell>
                    <TableCell className="px-2.5 font-mono text-xs tabular-nums">
                      {formatNumber(arm.total_tokens)}
                    </TableCell>
                    <TableCell className="px-2.5 font-mono text-xs tabular-nums">
                      {formatNumber(arm.total_failovers)}
                    </TableCell>
                    <TableCell className="px-2.5 font-mono text-xs tabular-nums">
                      {formatNumber(arm.avg_latency_ms)} ms
                    </TableCell>
                    <TableCell className="px-2.5 text-right font-mono text-xs tabular-nums">
                      ${arm.total_cost_amount}
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </CardContent>
      </Card>

      <Card className="pb-0">
        <CardHeader>
          <CardTitle className="text-sm">
            {t("agentEval:runDetail.trialsTitle", { count: trials.length })}
          </CardTitle>
        </CardHeader>
        <CardContent className="p-0">
          {trials.length === 0 ? (
            <Empty>
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <PlayIcon />
                </EmptyMedia>
                <EmptyTitle>{t("agentEval:runDetail.trialsEmptyTitle")}</EmptyTitle>
                <EmptyDescription>
                  {t("agentEval:runDetail.trialsEmptyDescription")}
                </EmptyDescription>
              </EmptyHeader>
              {runActive ? (
                <EmptyContent>
                  <Button size="sm" onClick={() => setClaiming(true)}>
                    <PlusIcon data-icon="inline-start" />
                    {t("agentEval:runDetail.claimTrial")}
                  </Button>
                </EmptyContent>
              ) : null}
            </Empty>
          ) : (
            <EvalTrialsTable
              trials={trials}
              onInspect={setInspectingTrial}
              onDrive={setDrivingTrial}
              onComplete={setCompletingTrial}
            />
          )}
        </CardContent>
      </Card>

      {claiming ? (
        <LazyDialogBoundary
          load={loadClaimTrialDialog}
          componentProps={{
            tenant,
            suiteId: run.suite_id,
            runId: run.id,
            projectId: suiteQuery.data?.project_id,
            arms: run.arms,
            onClose: () => setClaiming(false),
          }}
          onClose={() => setClaiming(false)}
        />
      ) : null}

      {drivingTrial ? (
        <LazyDialogBoundary
          load={loadDriveTrialDialog}
          componentProps={{
            tenant,
            suiteId: run.suite_id,
            runId: run.id,
            trial: drivingTrial,
            onClose: () => setDrivingTrial(null),
          }}
          onClose={() => setDrivingTrial(null)}
        />
      ) : null}

      {completingTrial ? (
        <LazyDialogBoundary
          load={loadCompleteTrialDialog}
          componentProps={{
            tenant,
            suiteId: run.suite_id,
            runId: run.id,
            trial: completingTrial,
            onClose: () => setCompletingTrial(null),
          }}
          onClose={() => setCompletingTrial(null)}
        />
      ) : null}

      {inspectingTrial ? (
        <LazyDialogBoundary
          load={loadTrialDetailSheet}
          componentProps={{
            tenant,
            initialTrial: inspectingTrial,
            onClose: () => setInspectingTrial(null),
          }}
          onClose={() => setInspectingTrial(null)}
        />
      ) : null}

      <ConfirmDialog
        open={confirmFinish}
        onOpenChange={setConfirmFinish}
        title={t("agentEval:runDetail.finishTitle")}
        description={t("agentEval:runDetail.finishDescription")}
        confirmLabel={t("agentEval:runDetail.finishConfirm")}
        onConfirm={async () => {
          await finishRun.mutateAsync();
          setConfirmFinish(false);
        }}
      />
    </div>
  );
}

type EvalTrialsTableProps = {
  trials: readonly EvalTrial[];
  onInspect: (trial: EvalTrial) => void;
  onDrive: (trial: EvalTrial) => void;
  onComplete: (trial: EvalTrial) => void;
};

const EvalTrialsTable = memo(function EvalTrialsTable({
  trials,
  onInspect,
  onDrive,
  onComplete,
}: EvalTrialsTableProps) {
  const { t } = useTranslation(["agentEval", "common"]);
  const scrollerRef = useRef<HTMLDivElement>(null);
  const lastWindowRef = useRef({ startIndex: -1, endIndex: -1 });
  const [scrollMetrics, setScrollMetrics] = useState({
    scrollTop: 0,
    viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
  });
  const totalCount = trials.length;
  const isVirtualized = totalCount > DEFAULT_VIRTUAL_THRESHOLD;

  useEffect(() => {
    if (!isVirtualized) return;
    const scroller = scrollerRef.current;
    if (!scroller) return;
    let rafId: number | null = null;
    const sync = () => {
      const viewportHeight = scroller.clientHeight || DEFAULT_VIEWPORT_HEIGHT;
      const maxScrollTop = Math.max(0, totalCount * DEFAULT_ROW_HEIGHT - viewportHeight);
      if (scroller.scrollTop > maxScrollTop) {
        scroller.scrollTop = maxScrollTop;
      }
      const next = computeVirtualWindow(scroller.scrollTop, viewportHeight, totalCount);
      const prev = lastWindowRef.current;
      if (next.startIndex !== prev.startIndex || next.endIndex !== prev.endIndex) {
        lastWindowRef.current = { startIndex: next.startIndex, endIndex: next.endIndex };
        setScrollMetrics({ scrollTop: scroller.scrollTop, viewportHeight });
      }
    };
    const onScroll = () => {
      if (rafId !== null) return;
      rafId = requestAnimationFrame(() => {
        rafId = null;
        sync();
      });
    };
    lastWindowRef.current = { startIndex: -1, endIndex: -1 };
    sync();
    scroller.addEventListener("scroll", onScroll, { passive: true });
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(sync) : null;
    observer?.observe(scroller);
    return () => {
      if (rafId !== null) cancelAnimationFrame(rafId);
      scroller.removeEventListener("scroll", onScroll);
      observer?.disconnect();
    };
  }, [isVirtualized, totalCount]);

  const virtualWindow = isVirtualized
    ? computeVirtualWindow(scrollMetrics.scrollTop, scrollMetrics.viewportHeight, totalCount)
    : null;
  const renderedTrials = virtualWindow
    ? trials.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : trials;
  const startOffset = virtualWindow?.startIndex ?? 0;

  return (
    <Table
      containerRef={scrollerRef}
      containerClassName={isVirtualized ? "max-h-[70vh] overflow-y-auto" : undefined}
      aria-rowcount={isVirtualized ? totalCount + 1 : undefined}
    >
      <TableHeader
        className={isVirtualized ? "sticky top-0 z-10 bg-muted in-surface:bg-card" : undefined}
      >
        <TableRow aria-rowindex={isVirtualized ? 1 : undefined}>
          <TableHead className="px-2.5">{t("agentEval:runDetail.trialColumns.trial")}</TableHead>
          <TableHead className="px-2.5">{t("agentEval:runDetail.trialColumns.arm")}</TableHead>
          <TableHead className="px-2.5">{t("agentEval:runDetail.trialColumns.sandbox")}</TableHead>
          <TableHead className="px-2.5">{t("agentEval:runDetail.trialColumns.seed")}</TableHead>
          <TableHead className="px-2.5">{t("agentEval:runDetail.trialColumns.drive")}</TableHead>
          <TableHead className="px-2.5">{t("agentEval:runDetail.trialColumns.status")}</TableHead>
          <TableHead className="px-2.5">{t("agentEval:runDetail.trialColumns.ledger")}</TableHead>
          <TableHead className="px-2.5 text-right">
            {t("agentEval:runDetail.trialColumns.actions")}
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {virtualWindow && virtualWindow.topSpacer > 0 ? (
          <tr aria-hidden="true" data-slot="table-spacer">
            <td colSpan={8} style={{ height: virtualWindow.topSpacer, padding: 0, border: 0 }} />
          </tr>
        ) : null}
        {renderedTrials.map((tr, i) => {
          const canMutate = tr.status === "queued" || tr.status === "running";
          return (
            <TableRow key={tr.id} aria-rowindex={isVirtualized ? startOffset + i + 2 : undefined}>
              <TableCell className="max-w-[132px] px-2.5">
                <div className="flex flex-col gap-0.5">
                  <span className="truncate font-mono text-xs" title={tr.id}>
                    {tr.id}
                  </span>
                  {tr.requested_model ? (
                    <span
                      className="truncate font-mono text-xs text-muted-foreground"
                      title={tr.requested_model}
                    >
                      {tr.requested_model}
                    </span>
                  ) : null}
                </div>
              </TableCell>
              <TableCell className="px-2.5">
                <Badge variant="secondary">{tr.arm_key}</Badge>
              </TableCell>
              <TableCell className="max-w-[120px] px-2.5">
                <div className="flex flex-col gap-1">
                  {tr.instance_state ? (
                    <StatusBadge kind="instance" status={tr.instance_state} />
                  ) : (
                    <span className="text-xs text-muted-foreground">—</span>
                  )}
                  {tr.instance_id ? (
                    <span
                      className="truncate font-mono text-xs text-muted-foreground"
                      title={tr.instance_id}
                    >
                      {tr.instance_id}
                    </span>
                  ) : null}
                </div>
              </TableCell>
              <TableCell className="px-2.5">
                {tr.seed_status ? (
                  <StatusBadge kind="evalSeed" status={tr.seed_status} />
                ) : (
                  <span className="text-xs text-muted-foreground">—</span>
                )}
              </TableCell>
              <TableCell className="max-w-[156px] px-2.5">
                <div className="flex flex-col gap-0.5">
                  {tr.drive_state ? (
                    <StatusBadge kind="evalDrive" status={tr.drive_state} />
                  ) : (
                    <span className="text-xs text-muted-foreground">
                      {t("agentEval:runDetail.notStarted")}
                    </span>
                  )}
                  {tr.drive_attempts ? (
                    <span className="text-xs text-muted-foreground">
                      {t("agentEval:runDetail.driveAttempts", { count: tr.drive_attempts })}
                    </span>
                  ) : null}
                  {tr.drive_last_error ? (
                    <span
                      className="truncate font-mono text-xs text-destructive"
                      title={tr.drive_last_error}
                    >
                      {tr.drive_last_error}
                    </span>
                  ) : null}
                </div>
              </TableCell>
              <TableCell className="px-2.5">
                <StatusBadge kind="evalTrial" status={tr.status} />
              </TableCell>
              <TableCell className="px-2.5 font-mono text-xs text-muted-foreground tabular-nums">
                {t("agentEval:runDetail.ledgerSummary", {
                  requests: formatNumber(tr.ledger_summary.request_count),
                  tokens: formatNumber(trialTotalTokens(tr)),
                  cost: tr.ledger_summary.total_cost_amount,
                })}
              </TableCell>
              <TableCell className="px-2.5 text-right">
                <div className="flex justify-end gap-1">
                  <Button size="xs" variant="outline" onClick={() => onInspect(tr)}>
                    {t("agentEval:runDetail.actions.inspect")}
                  </Button>
                  {canMutate ? (
                    <>
                      <Button
                        size="xs"
                        variant="outline"
                        disabled={tr.drive_state === "running"}
                        onClick={() => onDrive(tr)}
                      >
                        <PlayIcon data-icon="inline-start" />
                        {t("agentEval:runDetail.actions.drive")}
                      </Button>
                      <Button size="xs" variant="outline" onClick={() => onComplete(tr)}>
                        <CheckSquareIcon data-icon="inline-start" />
                        {t("agentEval:runDetail.actions.complete")}
                      </Button>
                    </>
                  ) : null}
                </div>
              </TableCell>
            </TableRow>
          );
        })}
        {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
          <tr aria-hidden="true" data-slot="table-spacer">
            <td colSpan={8} style={{ height: virtualWindow.bottomSpacer, padding: 0, border: 0 }} />
          </tr>
        ) : null}
      </TableBody>
    </Table>
  );
});
