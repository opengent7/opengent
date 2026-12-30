import { useQuery } from "@tanstack/react-query";
import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { evalKeys, evalRunDetailQuery, evalRunsQuery } from "~/features/agent-eval/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type RecordFixtureDialogProps = {
  tenant: string;
  suiteId: string;
  defaultTrialId?: string;
  onClose: () => void;
};

export function RecordFixtureDialog({
  tenant,
  suiteId,
  defaultTrialId,
  onClose,
}: RecordFixtureDialogProps) {
  const { t } = useTranslation(["agentEval", "common"]);
  const id = useId();

  const [name, setName] = useState("");
  const [selectedRunId, setSelectedRunId] = useState("");
  const [sourceTrialId, setSourceTrialId] = useState(defaultTrialId ?? "");
  const runsQuery = useQuery({
    ...evalRunsQuery(tenant, suiteId),
    enabled: !defaultTrialId,
    retry: false,
  });
  const activeRunId = selectedRunId || runsQuery.data?.items[0]?.id || "";
  const runDetailQuery = useQuery({
    ...evalRunDetailQuery(tenant, activeRunId),
    enabled: !defaultTrialId && Boolean(activeRunId),
    retry: false,
    refetchInterval: false,
  });
  const runs = runsQuery.data?.items ?? [];
  const trials = runDetailQuery.data?.trials ?? [];
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});

  const record = useApiMutation({
    toastError: false,
    mutationFn: (body: { name: string; source_trial_id: string }) =>
      api.agentEval.createEvalRecordedFixture({
        path: { suite: suiteId },
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          name: body.name,
          source_trial_id: body.source_trial_id,
          source_kind: "eval_trial",
        },
      }),
    invalidate: [evalKeys.fixtures(tenant, suiteId)],
    success: t("agentEval:recordFixtureDialog.created"),
    onSuccess: onClose,
  });

  const dirty = name !== "" || sourceTrialId !== (defaultTrialId ?? "");
  const guard = useDirtyGuard({ dirty, blocked: record.isPending, onClose });

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    const errs: Record<string, string> = {};
    if (!name.trim()) errs.name = t("agentEval:validation.fixtureNameRequired");
    if (!sourceTrialId.trim()) errs.sourceTrialId = t("agentEval:validation.sourceTrialRequired");
    setFieldErrors(errs);
    if (Object.keys(errs).length > 0) return;

    record.mutate({
      name: name.trim(),
      source_trial_id: sourceTrialId.trim(),
    });
  };

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("agentEval:recordFixtureDialog.title")}</DialogTitle>
          <DialogDescription>{t("agentEval:recordFixtureDialog.description")}</DialogDescription>
        </DialogHeader>
        <form onSubmit={handleSubmit} className="flex flex-col gap-4">
          {record.error ? <ErrorAlert error={record.error} /> : null}
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor={`${id}-name`}>
                {t("agentEval:recordFixtureDialog.name")}
              </FieldLabel>
              <Input
                id={`${id}-name`}
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={t("agentEval:recordFixtureDialog.namePlaceholder")}
              />
              {fieldErrors.name ? <FieldError>{fieldErrors.name}</FieldError> : null}
            </Field>
            {!defaultTrialId ? (
              <>
                <Field>
                  <FieldLabel>{t("agentEval:recordFixtureDialog.pickRun")}</FieldLabel>
                  {runs.length > 0 ? (
                    <OptionSelect
                      label={t("agentEval:recordFixtureDialog.pickRun")}
                      value={activeRunId || undefined}
                      placeholder={t("agentEval:recordFixtureDialog.pickRunPlaceholder")}
                      options={runs.map((r) => ({
                        value: r.id,
                        label: `${r.id} (${r.status})`,
                      }))}
                      onChange={setSelectedRunId}
                    />
                  ) : (
                    <FieldDescription>
                      {t("agentEval:recordFixtureDialog.pickRunEmpty")}
                    </FieldDescription>
                  )}
                </Field>
                {activeRunId ? (
                  <Field>
                    <FieldLabel>{t("agentEval:recordFixtureDialog.pickTrial")}</FieldLabel>
                    {trials.length > 0 ? (
                      <OptionSelect
                        label={t("agentEval:recordFixtureDialog.pickTrial")}
                        value={
                          trials.some((tr) => tr.id === sourceTrialId) ? sourceTrialId : undefined
                        }
                        placeholder={t("agentEval:recordFixtureDialog.pickTrialPlaceholder")}
                        options={trials.map((tr) => ({
                          value: tr.id,
                          label: `${tr.arm_key} / ${tr.id} (${tr.status})`,
                        }))}
                        onChange={setSourceTrialId}
                      />
                    ) : (
                      <FieldDescription>
                        {t("agentEval:recordFixtureDialog.pickTrialEmpty")}
                      </FieldDescription>
                    )}
                  </Field>
                ) : null}
              </>
            ) : null}
            <Field>
              <FieldLabel htmlFor={`${id}-trial`}>
                {t("agentEval:recordFixtureDialog.sourceTrialId")}
              </FieldLabel>
              <Input
                id={`${id}-trial`}
                value={sourceTrialId}
                onChange={(e) => setSourceTrialId(e.target.value)}
                placeholder={t("agentEval:recordFixtureDialog.sourceTrialPlaceholder")}
              />
              {fieldErrors.sourceTrialId ? (
                <FieldError>{fieldErrors.sourceTrialId}</FieldError>
              ) : null}
            </Field>
          </FieldGroup>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={guard.requestClose}
              disabled={record.isPending}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={record.isPending}>
              {record.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("agentEval:recordFixtureDialog.submit")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
