import { useQuery } from "@tanstack/react-query";
import { EyeIcon, FileCode2Icon, ShieldAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Separator } from "~/components/ui/separator";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Spinner } from "~/components/ui/spinner";
import { type EvalTrial, evalTrialPayloadsQuery, evalTrialQuery } from "~/features/agent-eval/api";
import { RecordFixtureDialog } from "~/features/agent-eval/components/RecordFixtureDialog";
import { formatDateTime, formatNumber } from "~/lib/format";

type TrialDetailSheetProps = {
  tenant: string;
  initialTrial: EvalTrial;
  onClose: () => void;
};

export function TrialDetailSheet({ tenant, initialTrial, onClose }: TrialDetailSheetProps) {
  const { t } = useTranslation(["agentEval", "common"]);
  const [loadPayloads, setLoadPayloads] = useState(false);
  const [recordingFixture, setRecordingFixture] = useState(false);

  const liveQuery = useQuery({
    ...evalTrialQuery(tenant, initialTrial.id),
    initialData: initialTrial,
  });
  const trial = liveQuery.data ?? initialTrial;

  const payloadsQuery = useQuery({
    ...evalTrialPayloadsQuery(tenant, trial.id),
    enabled: loadPayloads,
  });

  const ledger = trial.ledger_summary;
  const grader = trial.grader_results;

  return (
    <>
      <Sheet open onOpenChange={(open) => !open && onClose()}>
        <SheetContent side="right" className="w-full overflow-y-auto sm:max-w-xl">
          <SheetHeader className="p-6 pb-2">
            <SheetTitle className="font-mono text-base">
              {t("agentEval:trialSheet.title", { id: trial.id })}
            </SheetTitle>
            <SheetDescription>{t("agentEval:trialSheet.description")}</SheetDescription>
          </SheetHeader>

          <div className="flex flex-col gap-5 p-6 pt-2 text-sm">
            <section className="flex flex-col gap-2">
              <h3 className="font-medium">{t("agentEval:trialSheet.metadata")}</h3>
              <div className="grid grid-cols-2 gap-x-4 gap-y-2 rounded-lg border border-border p-3 text-xs">
                <span className="text-muted-foreground">{t("agentEval:trialSheet.arm")}</span>
                <span className="font-medium">{trial.arm_key}</span>

                <span className="text-muted-foreground">{t("agentEval:trialSheet.target")}</span>
                <span className="font-mono">{trial.target_id}</span>

                <span className="text-muted-foreground">{t("agentEval:trialSheet.model")}</span>
                <span className="font-mono">{trial.requested_model || "—"}</span>

                <span className="text-muted-foreground">
                  {t("agentEval:trialSheet.agentVersion")}
                </span>
                <span className="font-mono">{trial.agent_version || "—"}</span>

                <span className="text-muted-foreground">{t("agentEval:trialSheet.instance")}</span>
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="font-mono">{trial.instance_id || "—"}</span>
                  {trial.instance_state ? (
                    <StatusBadge kind="instance" status={trial.instance_state} />
                  ) : null}
                </div>

                <span className="text-muted-foreground">{t("agentEval:trialSheet.seed")}</span>
                <div className="flex flex-wrap items-center gap-1.5">
                  {trial.seed_status ? (
                    <StatusBadge kind="evalSeed" status={trial.seed_status} />
                  ) : (
                    <span>—</span>
                  )}
                </div>

                {trial.seed_digest_observed ? (
                  <>
                    <span className="text-muted-foreground">
                      {t("agentEval:trialSheet.seedDigest")}
                    </span>
                    <span className="truncate font-mono">{trial.seed_digest_observed}</span>
                  </>
                ) : null}

                <span className="text-muted-foreground">{t("agentEval:trialSheet.drive")}</span>
                <div className="flex flex-wrap items-center gap-1.5">
                  {trial.drive_state ? (
                    <StatusBadge kind="evalDrive" status={trial.drive_state} />
                  ) : (
                    <span>—</span>
                  )}
                  {trial.drive_attempts ? (
                    <span className="text-muted-foreground">
                      {t("agentEval:runDetail.driveAttempts", { count: trial.drive_attempts })}
                    </span>
                  ) : null}
                </div>

                {trial.drive_last_error ? (
                  <>
                    <span className="text-muted-foreground">
                      {t("agentEval:trialSheet.driveLastError")}
                    </span>
                    <span className="font-mono text-destructive">{trial.drive_last_error}</span>
                  </>
                ) : null}

                {trial.eval_approval_id ? (
                  <>
                    <span className="text-muted-foreground">
                      {t("agentEval:trialSheet.approval")}
                    </span>
                    <span className="truncate font-mono">{trial.eval_approval_id}</span>
                  </>
                ) : null}

                {trial.block_reason ? (
                  <>
                    <span className="text-muted-foreground">
                      {t("agentEval:trialSheet.blockReason")}
                    </span>
                    <span className="font-mono text-destructive">{trial.block_reason}</span>
                  </>
                ) : null}
              </div>
            </section>

            <Separator />

            <section className="flex flex-col gap-2">
              <h3 className="font-medium">{t("agentEval:trialSheet.graderTitle")}</h3>
              <p className="text-xs text-muted-foreground">
                {t("agentEval:trialSheet.graderPrivacyNote")}
              </p>
              <div className="grid grid-cols-2 gap-x-4 gap-y-2 rounded-lg border border-border p-3 text-xs">
                <span className="text-muted-foreground">
                  {t("agentEval:trialSheet.graderOutcome")}
                </span>
                <Badge variant={grader.passed ? "secondary" : "outline"} className="w-fit">
                  {grader.passed
                    ? t("agentEval:trialSheet.passed")
                    : t("agentEval:trialSheet.failed")}
                </Badge>

                {grader.failure_reason ? (
                  <>
                    <span className="text-muted-foreground">
                      {t("agentEval:trialSheet.failureReason")}
                    </span>
                    <span className="font-mono text-destructive">{grader.failure_reason}</span>
                  </>
                ) : null}

                {grader.verify ? (
                  <>
                    <span className="text-muted-foreground">
                      {t("agentEval:trialSheet.verifyRecipeId")}
                    </span>
                    <span className="font-mono">{grader.verify.recipe_id}</span>

                    <span className="text-muted-foreground">
                      {t("agentEval:trialSheet.verifyExit")}
                    </span>
                    <span className="font-mono">{grader.verify.exit_code}</span>

                    <span className="text-muted-foreground">
                      {t("agentEval:trialSheet.verifyDuration")}
                    </span>
                    <span className="font-mono">{grader.verify.duration_ms} ms</span>

                    <span className="text-muted-foreground">
                      {t("agentEval:trialSheet.verifyCounts")}
                    </span>
                    <span className="font-mono">
                      {grader.verify.passed_count} / {grader.verify.failed_count} /{" "}
                      {grader.verify.skipped_count}
                    </span>

                    <span className="text-muted-foreground">
                      {t("agentEval:trialSheet.verifyLogPath")}
                    </span>
                    <span className="truncate font-mono">{grader.verify.log_path}</span>
                  </>
                ) : null}

                {grader.mutation ? (
                  <>
                    <span className="text-muted-foreground">
                      {t("agentEval:trialSheet.mutationSummary")}
                    </span>
                    <div className="flex flex-wrap items-center gap-1.5 font-mono">
                      <span>
                        {t("agentEval:trialSheet.mutationCounts", {
                          killed: grader.mutation.mutants_killed,
                          total: grader.mutation.mutants_total,
                        })}
                      </span>
                      {grader.mutation.skipped ? (
                        <Badge variant="outline">{t("agentEval:trialSheet.skipped")}</Badge>
                      ) : null}
                    </div>
                  </>
                ) : null}

                {grader.contract ? (
                  <>
                    <span className="text-muted-foreground">
                      {t("agentEval:trialSheet.contractSummary")}
                    </span>
                    <span className="font-mono">
                      {t("agentEval:trialSheet.contractCounts", {
                        passed: grader.contract.checks_passed,
                        failed: grader.contract.checks_failed,
                        total: grader.contract.checks_total,
                      })}
                    </span>
                  </>
                ) : null}
              </div>
            </section>

            <Separator />

            <section className="flex flex-col gap-2">
              <h3 className="font-medium">{t("agentEval:trialSheet.ledgerTitle")}</h3>
              <div className="grid grid-cols-2 gap-x-4 gap-y-2 rounded-lg border border-border p-3 text-xs">
                <span className="text-muted-foreground">{t("agentEval:trialSheet.requests")}</span>
                <span className="font-mono">{formatNumber(ledger.request_count)}</span>

                <span className="text-muted-foreground">{t("agentEval:trialSheet.attempts")}</span>
                <span className="font-mono">{formatNumber(ledger.attempt_count)}</span>

                <span className="text-muted-foreground">{t("agentEval:trialSheet.failovers")}</span>
                <span className="font-mono">{formatNumber(ledger.failover_count)}</span>

                <span className="text-muted-foreground">{t("agentEval:trialSheet.errors")}</span>
                <span className="font-mono">{formatNumber(ledger.error_count)}</span>

                <span className="text-muted-foreground">
                  {t("agentEval:trialSheet.inputTokens")}
                </span>
                <span className="font-mono">{formatNumber(ledger.input_tokens)}</span>

                <span className="text-muted-foreground">
                  {t("agentEval:trialSheet.outputTokens")}
                </span>
                <span className="font-mono">{formatNumber(ledger.output_tokens)}</span>

                <span className="text-muted-foreground">
                  {t("agentEval:trialSheet.cacheTokens")}
                </span>
                <span className="font-mono">
                  {formatNumber(ledger.cache_read_tokens)} /{" "}
                  {formatNumber(ledger.cache_write_tokens)}
                </span>

                <span className="text-muted-foreground">
                  {t("agentEval:trialSheet.reasoningTokens")}
                </span>
                <span className="font-mono">{formatNumber(ledger.reasoning_tokens)}</span>

                <span className="text-muted-foreground">{t("agentEval:trialSheet.latency")}</span>
                <span className="font-mono">{formatNumber(ledger.total_latency_ms)} ms</span>

                <span className="text-muted-foreground">{t("agentEval:trialSheet.cost")}</span>
                <span className="font-mono">${ledger.total_cost_amount}</span>
              </div>
            </section>

            <Separator />

            <section className="flex flex-col gap-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <h3 className="font-medium">{t("agentEval:trialSheet.payloadsTitle")}</h3>
                <div className="flex items-center gap-2">
                  <Button size="xs" variant="outline" onClick={() => setRecordingFixture(true)}>
                    <FileCode2Icon data-icon="inline-start" />
                    {t("agentEval:trialSheet.recordFromTrial")}
                  </Button>
                  {!loadPayloads ? (
                    <Button size="xs" variant="secondary" onClick={() => setLoadPayloads(true)}>
                      <EyeIcon data-icon="inline-start" />
                      {t("agentEval:trialSheet.loadPayloads")}
                    </Button>
                  ) : null}
                </div>
              </div>

              <Alert>
                <ShieldAlertIcon />
                <AlertDescription>{t("agentEval:trialSheet.payloadsNotice")}</AlertDescription>
              </Alert>

              {loadPayloads ? (
                payloadsQuery.isPending ? (
                  <div className="flex items-center gap-2 text-xs text-muted-foreground">
                    <Spinner />
                  </div>
                ) : payloadsQuery.error ? (
                  <ErrorAlert
                    error={payloadsQuery.error}
                    onRetry={() => void payloadsQuery.refetch()}
                  />
                ) : (payloadsQuery.data?.items.length ?? 0) === 0 ? (
                  <p className="text-xs text-muted-foreground">
                    {t("agentEval:trialSheet.payloadsEmpty")}
                  </p>
                ) : (
                  <div className="flex flex-col gap-3">
                    {payloadsQuery.data!.items.map((p) => (
                      <div
                        key={p.id}
                        className="flex flex-col gap-2 rounded-lg border border-border p-3 text-xs"
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="font-mono text-muted-foreground">{p.request_id}</span>
                          <div className="flex items-center gap-1.5">
                            {p.truncated ? (
                              <Badge variant="outline">{t("agentEval:trialSheet.truncated")}</Badge>
                            ) : null}
                            <span className="text-muted-foreground">
                              {formatDateTime(p.occurred_at)}
                            </span>
                          </div>
                        </div>
                        <div className="flex flex-col gap-1">
                          <span className="font-medium">
                            {t("agentEval:trialSheet.requestBody")}
                          </span>
                          <pre className="max-h-36 overflow-auto rounded bg-muted p-2 font-mono text-[11px] whitespace-pre-wrap">
                            {p.request_body}
                          </pre>
                        </div>
                        <div className="flex flex-col gap-1">
                          <span className="font-medium">
                            {t("agentEval:trialSheet.responseBody")}
                          </span>
                          <pre className="max-h-36 overflow-auto rounded bg-muted p-2 font-mono text-[11px] whitespace-pre-wrap">
                            {p.response_body}
                          </pre>
                        </div>
                      </div>
                    ))}
                  </div>
                )
              ) : null}
            </section>
          </div>
        </SheetContent>
      </Sheet>

      {recordingFixture ? (
        <RecordFixtureDialog
          tenant={tenant}
          suiteId={trial.suite_id}
          defaultTrialId={trial.id}
          onClose={() => setRecordingFixture(false)}
        />
      ) : null}
    </>
  );
}
