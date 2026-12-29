import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  CheckCircle2Icon,
  FileCode2Icon,
  InfoIcon,
  PlayIcon,
  PlusIcon,
  ShieldCheckIcon,
} from "~/components/icons";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { BackLink } from "~/components/BackLink";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription } from "~/components/ui/alert";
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
import { Switch } from "~/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import {
  type EvalRecordedFixture,
  type EvalRun,
  evalKeys,
  evalRecordedFixturesQuery,
  evalRunsQuery,
  evalSuiteQuery,
} from "~/features/agent-eval/api";
import { RecordFixtureDialog } from "~/features/agent-eval/components/RecordFixtureDialog";
import { StartRunDialog } from "~/features/agent-eval/components/StartRunDialog";
import { useCurrentTenant } from "~/features/shell/context";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatDateTime } from "~/lib/format";
import {
  computeVirtualWindow,
  DEFAULT_ROW_HEIGHT,
  DEFAULT_VIEWPORT_HEIGHT,
  DEFAULT_VIRTUAL_THRESHOLD,
} from "~/lib/virtualWindow";

function useEvalTableWindow(totalCount: number, rowHeight = DEFAULT_ROW_HEIGHT) {
  const scrollerRef = useRef<HTMLDivElement>(null);
  const lastWindowRef = useRef({ startIndex: -1, endIndex: -1 });
  const [scrollMetrics, setScrollMetrics] = useState({
    scrollTop: 0,
    viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
  });
  const isVirtualized = totalCount > DEFAULT_VIRTUAL_THRESHOLD;

  useEffect(() => {
    if (!isVirtualized) return;
    const scroller = scrollerRef.current;
    if (!scroller) return;
    let rafId: number | null = null;
    const sync = () => {
      const viewportHeight = scroller.clientHeight || DEFAULT_VIEWPORT_HEIGHT;
      const maxScrollTop = Math.max(0, totalCount * rowHeight - viewportHeight);
      if (scroller.scrollTop > maxScrollTop) {
        scroller.scrollTop = maxScrollTop;
      }
      const next = computeVirtualWindow(scroller.scrollTop, viewportHeight, totalCount, rowHeight);
      const prev = lastWindowRef.current;
      if (next.startIndex !== prev.startIndex || next.endIndex !== prev.endIndex) {
        lastWindowRef.current = { startIndex: next.startIndex, endIndex: next.endIndex };
        setScrollMetrics({ scrollTop: scroller.scrollTop, viewportHeight });
      }
    };
    const scheduleSync = () => {
      if (rafId !== null) return;
      rafId = requestAnimationFrame(() => {
        rafId = null;
        sync();
      });
    };
    lastWindowRef.current = { startIndex: -1, endIndex: -1 };
    scheduleSync();
    scroller.addEventListener("scroll", scheduleSync, { passive: true });
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(scheduleSync) : null;
    observer?.observe(scroller);
    return () => {
      if (rafId !== null) cancelAnimationFrame(rafId);
      scroller.removeEventListener("scroll", scheduleSync);
      observer?.disconnect();
    };
  }, [isVirtualized, totalCount, rowHeight]);

  const virtualWindow = isVirtualized
    ? computeVirtualWindow(
        scrollMetrics.scrollTop,
        scrollMetrics.viewportHeight,
        totalCount,
        rowHeight,
      )
    : null;
  return { scrollerRef, isVirtualized, virtualWindow };
}

type EvalSuiteDetailPageProps = {
  tenant: string;
  suiteId: string;
  tab: "runs" | "fixtures";
};

export function EvalSuiteDetailPage({ tenant, suiteId, tab }: EvalSuiteDetailPageProps) {
  const { t } = useTranslation(["agentEval", "common"]);
  const navigate = useNavigate();
  const currentTenant = useCurrentTenant();

  const suiteQuery = useQuery(evalSuiteQuery(tenant, suiteId));
  const runsQuery = useQuery({
    ...evalRunsQuery(tenant, suiteId),
    enabled: tab === "runs",
  });
  const fixturesQuery = useQuery({
    ...evalRecordedFixturesQuery(tenant, suiteId),
    enabled: tab === "fixtures",
  });

  const [startingRun, setStartingRun] = useState(false);
  const [confirmDisableCapture, setConfirmDisableCapture] = useState(false);
  const [recordingFixture, setRecordingFixture] = useState(false);
  const [approvingFixture, setApprovingFixture] = useState<EvalRecordedFixture | null>(null);

  const toggleCapture = useApiMutation({
    mutationFn: (captureEnabled: boolean) =>
      api.agentEval.setEvalSuiteCapture({
        path: { suite: suiteId },
        headers: { "X-OpenGent-Tenant": tenant },
        body: { capture_enabled: captureEnabled },
      }),
    invalidate: [evalKeys.suite(tenant, suiteId), evalKeys.suitesAll(tenant)],
    success: (res, enabled) =>
      enabled
        ? t("agentEval:suiteDetail.captureEnabledToast")
        : t("agentEval:suiteDetail.captureDisabledToast", { count: res.purged_payload_rows }),
  });

  const approveFixture = useApiMutation({
    mutationFn: (fixtureId: string) =>
      api.agentEval.approveEvalRecordedFixture({
        path: { fixture: fixtureId },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    invalidate: [evalKeys.fixtures(tenant, suiteId)],
    success: t("agentEval:suiteDetail.fixtureApproved"),
  });

  const suite = suiteQuery.data;
  const runs = runsQuery.data?.items ?? [];
  const fixtures = fixturesQuery.data?.items ?? [];

  if (suiteQuery.isPending) {
    return (
      <div className="flex flex-col gap-4">
        <Skeleton className="h-8 w-48" />
        <Skeleton className="h-32 w-full" />
      </div>
    );
  }

  if (suiteQuery.error || !suite) {
    return (
      <div className="flex flex-col gap-4">
        <BackLink to="/t/$tenantSlug/eval" params={{ tenantSlug: tenant }}>
          {t("agentEval:backToSuites")}
        </BackLink>
        <ErrorAlert error={suiteQuery.error} onRetry={() => void suiteQuery.refetch()} />
      </div>
    );
  }

  const verifyCmd = suite.verify_recipe?.command?.join(" ");
  const securityPolicy = currentTenant?.security_policy;
  const platformD129 = securityPolicy?.platform_model_gateway_d129;
  const platformCaptureBlocked = platformD129 !== undefined && !platformD129.allow_body_capture;
  const tenantCaptureBlocked = securityPolicy?.eval_body_capture === false;
  const captureBlockedReason = suite.capture_enabled
    ? null
    : platformCaptureBlocked
      ? "platform"
      : tenantCaptureBlocked
        ? "tenant"
        : null;

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        <BackLink to="/t/$tenantSlug/eval" params={{ tenantSlug: tenant }}>
          {t("agentEval:backToSuites")}
        </BackLink>
        <PageHeader
          title={suite.name}
          actions={
            <Button size="sm" onClick={() => setStartingRun(true)}>
              <PlayIcon data-icon="inline-start" />
              {t("agentEval:suiteDetail.startRun")}
            </Button>
          }
        />
        {suite.description ? (
          <p className="text-xs text-muted-foreground">{suite.description}</p>
        ) : null}
      </div>

      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        <Card>
          <CardHeader>
            <CardTitle className="text-sm">{t("agentEval:suiteDetail.seedCard")}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-2 text-sm">
            <div className="flex items-center justify-between gap-2">
              <span className="text-muted-foreground">{t("agentEval:suiteDetail.seedKind")}</span>
              <Badge variant="outline">{t(`agentEval:seedKinds.${suite.seed_kind}`)}</Badge>
            </div>
            <div className="flex items-center justify-between gap-2">
              <span className="text-muted-foreground">{t("agentEval:suiteDetail.seedRef")}</span>
              <span className="max-w-[320px] truncate font-mono text-xs">{suite.seed_ref}</span>
            </div>
            <div className="flex items-center justify-between gap-2">
              <span className="text-muted-foreground">{t("agentEval:suiteDetail.seedDigest")}</span>
              <span className="max-w-[320px] truncate font-mono text-xs">
                {suite.seed_digest || t("agentEval:suiteDetail.none")}
              </span>
            </div>
            <div className="flex items-center justify-between gap-2">
              <span className="text-muted-foreground">
                {t("agentEval:suiteDetail.verifyRecipe")}
              </span>
              <span className="max-w-[320px] truncate font-mono text-xs">
                {verifyCmd || t("agentEval:suiteDetail.none")}
              </span>
            </div>
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-sm">
              <ShieldCheckIcon className="size-4 text-muted-foreground" />
              {t("agentEval:suiteDetail.captureCard")}
            </CardTitle>
            <CardDescription>{t("agentEval:suiteDetail.captureDescription")}</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <div className="flex items-center justify-between gap-4">
              <div className="flex flex-col gap-1">
                <span className="text-sm font-medium">
                  {t("agentEval:suiteDetail.captureLabel")}
                </span>
                <span className="font-mono text-xs text-muted-foreground">
                  {t("agentEval:suiteDetail.captureEpoch", { epoch: suite.capture_epoch })}
                </span>
              </div>
              <Switch
                aria-label={t("agentEval:suiteDetail.captureLabel")}
                checked={suite.capture_enabled}
                disabled={toggleCapture.isPending || captureBlockedReason !== null}
                onCheckedChange={(checked) => {
                  if (checked) {
                    toggleCapture.mutate(true);
                  } else {
                    setConfirmDisableCapture(true);
                  }
                }}
              />
            </div>
            {captureBlockedReason === "platform" ? (
              <p className="text-xs text-muted-foreground">
                {t("agentEval:suiteDetail.capturePlatformGateHint")}
              </p>
            ) : captureBlockedReason === "tenant" ? (
              <p className="text-xs text-muted-foreground">
                {t("agentEval:suiteDetail.captureTenantGateHint")}{" "}
                <Link
                  to="/t/$tenantSlug/config/model-gateway"
                  params={{ tenantSlug: tenant }}
                  search={{ drawer: "settings" }}
                  className="underline underline-offset-4 hover:text-foreground"
                >
                  {t("agentEval:suiteDetail.openGatewaySettings")}
                </Link>
              </p>
            ) : null}
          </CardContent>
        </Card>
      </div>

      <Tabs
        value={tab}
        onValueChange={(next) =>
          void navigate({
            to: "/t/$tenantSlug/eval/suites/$suiteId",
            params: { tenantSlug: tenant, suiteId },
            search: { tab: next as "runs" | "fixtures" },
            replace: true,
          })
        }
      >
        <TabsList variant="line">
          <TabsTrigger value="runs">
            {runsQuery.data !== undefined
              ? t("agentEval:suiteDetail.tabs.runs", { count: runs.length })
              : t("agentEval:suiteDetail.tabs.runsLabel")}
          </TabsTrigger>
          <TabsTrigger value="fixtures">
            {fixturesQuery.data !== undefined
              ? t("agentEval:suiteDetail.tabs.fixtures", { count: fixtures.length })
              : t("agentEval:suiteDetail.tabs.fixturesLabel")}
          </TabsTrigger>
        </TabsList>

        <TabsContent value="runs" className="pt-4">
          {runsQuery.error ? (
            <ErrorAlert error={runsQuery.error} onRetry={() => void runsQuery.refetch()} />
          ) : null}
          <Card>
            <CardContent className="p-0">
              {runsQuery.isPending ? (
                <div className="flex flex-col gap-3 p-6">
                  <Skeleton className="h-8 w-full" />
                </div>
              ) : runs.length === 0 ? (
                <Empty>
                  <EmptyHeader>
                    <EmptyMedia variant="icon">
                      <PlayIcon />
                    </EmptyMedia>
                    <EmptyTitle>{t("agentEval:suiteDetail.runsEmptyTitle")}</EmptyTitle>
                    <EmptyDescription>
                      {t("agentEval:suiteDetail.runsEmptyDescription")}
                    </EmptyDescription>
                  </EmptyHeader>
                  <EmptyContent>
                    <Button size="sm" onClick={() => setStartingRun(true)}>
                      <PlayIcon data-icon="inline-start" />
                      {t("agentEval:suiteDetail.startRun")}
                    </Button>
                  </EmptyContent>
                </Empty>
              ) : (
                <EvalRunsTable tenant={tenant} runs={runs} />
              )}
            </CardContent>
          </Card>
        </TabsContent>

        <TabsContent value="fixtures" className="flex flex-col gap-4 pt-4">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <Alert className="flex-1">
              <InfoIcon />
              <AlertDescription>{t("agentEval:suiteDetail.fixturesNotice")}</AlertDescription>
            </Alert>
            <Button size="sm" variant="outline" onClick={() => setRecordingFixture(true)}>
              <PlusIcon data-icon="inline-start" />
              {t("agentEval:suiteDetail.recordFixture")}
            </Button>
          </div>
          {fixturesQuery.error ? (
            <ErrorAlert error={fixturesQuery.error} onRetry={() => void fixturesQuery.refetch()} />
          ) : null}
          <Card>
            <CardContent className="p-0">
              {fixturesQuery.isPending ? (
                <div className="flex flex-col gap-3 p-6">
                  <Skeleton className="h-8 w-full" />
                </div>
              ) : fixtures.length === 0 ? (
                <Empty>
                  <EmptyHeader>
                    <EmptyMedia variant="icon">
                      <FileCode2Icon />
                    </EmptyMedia>
                    <EmptyTitle>{t("agentEval:suiteDetail.fixturesEmptyTitle")}</EmptyTitle>
                    <EmptyDescription>
                      {t("agentEval:suiteDetail.fixturesEmptyDescription")}
                    </EmptyDescription>
                  </EmptyHeader>
                </Empty>
              ) : (
                <EvalFixturesTable fixtures={fixtures} onApprove={setApprovingFixture} />
              )}
            </CardContent>
          </Card>
        </TabsContent>
      </Tabs>

      {startingRun ? (
        <StartRunDialog
          tenant={tenant}
          suiteId={suiteId}
          onClose={() => setStartingRun(false)}
          onCreated={(run) => {
            setStartingRun(false);
            void navigate({
              to: "/t/$tenantSlug/eval/runs/$runId",
              params: { tenantSlug: tenant, runId: run.id },
            });
          }}
        />
      ) : null}

      {recordingFixture ? (
        <RecordFixtureDialog
          tenant={tenant}
          suiteId={suiteId}
          onClose={() => setRecordingFixture(false)}
        />
      ) : null}

      <ConfirmDialog
        open={confirmDisableCapture}
        onOpenChange={setConfirmDisableCapture}
        destructive
        title={t("agentEval:suiteDetail.captureDisableTitle")}
        description={t("agentEval:suiteDetail.captureDisableDescription")}
        confirmLabel={t("agentEval:suiteDetail.captureDisableConfirm")}
        onConfirm={() => toggleCapture.mutateAsync(false)}
      />

      <ConfirmDialog
        open={approvingFixture !== null}
        onOpenChange={(open) => !open && setApprovingFixture(null)}
        title={t("agentEval:suiteDetail.approveFixtureTitle")}
        description={t("agentEval:suiteDetail.approveFixtureDescription", {
          name: approvingFixture?.name ?? "",
        })}
        confirmLabel={t("agentEval:suiteDetail.approveFixture")}
        onConfirm={async () => {
          if (!approvingFixture) return;
          await approveFixture.mutateAsync(approvingFixture.id);
          setApprovingFixture(null);
        }}
      />
    </div>
  );
}

function EvalRunsTable({ tenant, runs }: { tenant: string; runs: readonly EvalRun[] }) {
  const { t } = useTranslation(["agentEval", "common"]);
  const { scrollerRef, isVirtualized, virtualWindow } = useEvalTableWindow(runs.length);
  const renderedRuns = virtualWindow
    ? runs.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : runs;
  const startOffset = virtualWindow?.startIndex ?? 0;

  return (
    <Table
      containerRef={scrollerRef}
      containerClassName={isVirtualized ? "max-h-[70vh] overflow-y-auto" : undefined}
      aria-rowcount={isVirtualized ? runs.length + 1 : undefined}
    >
      <TableHeader
        className={isVirtualized ? "sticky top-0 z-10 bg-muted in-surface:bg-card" : undefined}
      >
        <TableRow aria-rowindex={isVirtualized ? 1 : undefined}>
          <TableHead>{t("agentEval:suiteDetail.runColumns.run")}</TableHead>
          <TableHead>{t("agentEval:suiteDetail.runColumns.verdict")}</TableHead>
          <TableHead>{t("agentEval:suiteDetail.runColumns.status")}</TableHead>
          <TableHead>{t("agentEval:suiteDetail.runColumns.arms")}</TableHead>
          <TableHead>{t("agentEval:suiteDetail.runColumns.startedAt")}</TableHead>
          <TableHead>{t("agentEval:suiteDetail.runColumns.finishedAt")}</TableHead>
          <TableHead className="text-right">
            {t("agentEval:suiteDetail.runColumns.actions")}
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {virtualWindow && virtualWindow.topSpacer > 0 ? (
          <tr aria-hidden="true" data-slot="table-spacer">
            <td colSpan={7} style={{ height: virtualWindow.topSpacer, padding: 0, border: 0 }} />
          </tr>
        ) : null}
        {renderedRuns.map((run, i) => (
          <TableRow key={run.id} aria-rowindex={isVirtualized ? startOffset + i + 2 : undefined}>
            <TableCell className="font-mono text-xs">
              <Link
                to="/t/$tenantSlug/eval/runs/$runId"
                params={{ tenantSlug: tenant, runId: run.id }}
                className="hover:underline"
              >
                {run.id}
              </Link>
            </TableCell>
            <TableCell>
              <Badge variant="outline">{t(`agentEval:verdictModes.${run.verdict_mode}`)}</Badge>
            </TableCell>
            <TableCell>
              <StatusBadge kind="evalRun" status={run.status} />
            </TableCell>
            <TableCell>
              <div className="flex flex-wrap gap-1">
                {run.arms.map((a) => (
                  <Badge key={a.arm_key} variant="secondary">
                    {a.arm_key}
                  </Badge>
                ))}
              </div>
            </TableCell>
            <TableCell className="text-xs text-muted-foreground">
              {run.started_at ? formatDateTime(run.started_at) : "—"}
            </TableCell>
            <TableCell className="text-xs text-muted-foreground">
              {run.finished_at ? formatDateTime(run.finished_at) : "—"}
            </TableCell>
            <TableCell className="text-right">
              <Button
                size="xs"
                variant="outline"
                render={
                  <Link
                    to="/t/$tenantSlug/eval/runs/$runId"
                    params={{ tenantSlug: tenant, runId: run.id }}
                  />
                }
              >
                {t("agentEval:suiteDetail.openRun")}
              </Button>
            </TableCell>
          </TableRow>
        ))}
        {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
          <tr aria-hidden="true" data-slot="table-spacer">
            <td colSpan={7} style={{ height: virtualWindow.bottomSpacer, padding: 0, border: 0 }} />
          </tr>
        ) : null}
      </TableBody>
    </Table>
  );
}

function EvalFixturesTable({
  fixtures,
  onApprove,
}: {
  fixtures: readonly EvalRecordedFixture[];
  onApprove: (fixture: EvalRecordedFixture) => void;
}) {
  const { t } = useTranslation(["agentEval", "common"]);
  const { scrollerRef, isVirtualized, virtualWindow } = useEvalTableWindow(fixtures.length, 60);
  const renderedFixtures = virtualWindow
    ? fixtures.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : fixtures;
  const startOffset = virtualWindow?.startIndex ?? 0;

  return (
    <Table
      containerRef={scrollerRef}
      containerClassName={isVirtualized ? "max-h-[70vh] overflow-y-auto" : undefined}
      aria-rowcount={isVirtualized ? fixtures.length + 1 : undefined}
    >
      <TableHeader
        className={isVirtualized ? "sticky top-0 z-10 bg-muted in-surface:bg-card" : undefined}
      >
        <TableRow aria-rowindex={isVirtualized ? 1 : undefined}>
          <TableHead>{t("agentEval:suiteDetail.fixtureColumns.name")}</TableHead>
          <TableHead>{t("agentEval:suiteDetail.fixtureColumns.sourceTrial")}</TableHead>
          <TableHead>{t("agentEval:suiteDetail.fixtureColumns.digest")}</TableHead>
          <TableHead>{t("agentEval:suiteDetail.fixtureColumns.secretScan")}</TableHead>
          <TableHead>{t("agentEval:suiteDetail.fixtureColumns.status")}</TableHead>
          <TableHead>{t("agentEval:suiteDetail.fixtureColumns.approvedAt")}</TableHead>
          <TableHead className="text-right">
            {t("agentEval:suiteDetail.fixtureColumns.actions")}
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {virtualWindow && virtualWindow.topSpacer > 0 ? (
          <tr aria-hidden="true" data-slot="table-spacer">
            <td colSpan={7} style={{ height: virtualWindow.topSpacer, padding: 0, border: 0 }} />
          </tr>
        ) : null}
        {renderedFixtures.map((fix, i) => (
          <TableRow key={fix.id} aria-rowindex={isVirtualized ? startOffset + i + 2 : undefined}>
            <TableCell className="font-medium">{fix.name}</TableCell>
            <TableCell className="font-mono text-xs">{fix.source_trial_id}</TableCell>
            <TableCell className="max-w-[200px] truncate font-mono text-xs text-muted-foreground">
              {fix.fixture_digest || "—"}
            </TableCell>
            <TableCell>
              <div className="flex flex-col gap-1">
                <Badge
                  variant={
                    fix.secret_scan_status === "blocked"
                      ? "destructive"
                      : fix.secret_scan_status === "clean"
                        ? "secondary"
                        : "outline"
                  }
                  className="w-fit"
                >
                  {t(`agentEval:suiteDetail.secretScanStatus.${fix.secret_scan_status}`)}
                </Badge>
                {fix.secret_scan_findings.length > 0
                  ? (() => {
                      const formatted = fix.secret_scan_findings.map(
                        (f) => `${f.rule} (#${f.turn_index} / ${f.field})`,
                      );
                      return (
                        <span
                          className="max-w-[260px] truncate font-mono text-xs text-destructive"
                          title={formatted.join(", ")}
                        >
                          {t("agentEval:suiteDetail.secretScanFindings", {
                            count: formatted.length,
                            items: formatted.slice(0, 3).join(", "),
                          })}
                        </span>
                      );
                    })()
                  : null}
              </div>
            </TableCell>
            <TableCell>
              <StatusBadge kind="evalFixture" status={fix.approved_at ? "approved" : "pending"} />
            </TableCell>
            <TableCell className="text-xs text-muted-foreground">
              {fix.approved_at ? formatDateTime(fix.approved_at) : "—"}
            </TableCell>
            <TableCell className="text-right">
              {!fix.approved_at ? (
                <Button
                  size="xs"
                  variant="outline"
                  disabled={fix.secret_scan_status === "blocked"}
                  title={
                    fix.secret_scan_status === "blocked"
                      ? t("agentEval:suiteDetail.approveBlockedHint")
                      : undefined
                  }
                  onClick={() => onApprove(fix)}
                >
                  <CheckCircle2Icon data-icon="inline-start" />
                  {t("agentEval:suiteDetail.approveFixture")}
                </Button>
              ) : null}
            </TableCell>
          </TableRow>
        ))}
        {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
          <tr aria-hidden="true" data-slot="table-spacer">
            <td colSpan={7} style={{ height: virtualWindow.bottomSpacer, padding: 0, border: 0 }} />
          </tr>
        ) : null}
      </TableBody>
    </Table>
  );
}
