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
import { useState } from "react";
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
  const runsQuery = useQuery(evalRunsQuery(tenant, suiteId));
  const fixturesQuery = useQuery(evalRecordedFixturesQuery(tenant, suiteId));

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
            {t("agentEval:suiteDetail.tabs.runs", { count: runs.length })}
          </TabsTrigger>
          <TabsTrigger value="fixtures">
            {t("agentEval:suiteDetail.tabs.fixtures", { count: fixtures.length })}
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
                <Table>
                  <TableHeader>
                    <TableRow>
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
                    {runs.map((run) => (
                      <TableRow key={run.id}>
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
                          <Badge variant="outline">
                            {t(`agentEval:verdictModes.${run.verdict_mode}`)}
                          </Badge>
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
                  </TableBody>
                </Table>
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
                <Table>
                  <TableHeader>
                    <TableRow>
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
                    {fixtures.map((fix) => (
                      <TableRow key={fix.id}>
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
                              {t(
                                `agentEval:suiteDetail.secretScanStatus.${fix.secret_scan_status}`,
                              )}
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
                          <StatusBadge
                            kind="evalFixture"
                            status={fix.approved_at ? "approved" : "pending"}
                          />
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
                              onClick={() => setApprovingFixture(fix)}
                            >
                              <CheckCircle2Icon data-icon="inline-start" />
                              {t("agentEval:suiteDetail.approveFixture")}
                            </Button>
                          ) : null}
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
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
