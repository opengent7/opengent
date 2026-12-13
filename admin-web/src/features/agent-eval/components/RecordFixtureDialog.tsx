import { useQueryClient } from "@tanstack/react-query";
import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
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
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import { evalKeys } from "~/features/agent-eval/api";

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
  const queryClient = useQueryClient();

  const [name, setName] = useState("");
  const [sourceTrialId, setSourceTrialId] = useState(defaultTrialId ?? "");
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});
  const [submitError, setSubmitError] = useState<unknown>(null);
  const [submitting, setSubmitting] = useState(false);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const errs: Record<string, string> = {};
    if (!name.trim()) errs.name = t("agentEval:validation.fixtureNameRequired");
    if (!sourceTrialId.trim()) errs.sourceTrialId = t("agentEval:validation.sourceTrialRequired");
    setFieldErrors(errs);
    if (Object.keys(errs).length > 0) return;

    setSubmitting(true);
    setSubmitError(null);
    try {
      await api.agentEval.createEvalRecordedFixture({
        path: { suite: suiteId },
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          name: name.trim(),
          source_trial_id: sourceTrialId.trim(),
          source_kind: "eval_trial",
        },
      });
      await queryClient.invalidateQueries({ queryKey: evalKeys.fixtures(tenant, suiteId) });
      toast.add({ type: "success", title: t("agentEval:recordFixtureDialog.created") });
      onClose();
    } catch (err) {
      setSubmitError(err);
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Dialog open onOpenChange={(open) => !open && !submitting && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("agentEval:recordFixtureDialog.title")}</DialogTitle>
          <DialogDescription>{t("agentEval:recordFixtureDialog.description")}</DialogDescription>
        </DialogHeader>
        <form onSubmit={(e) => void handleSubmit(e)} className="flex flex-col gap-4">
          {submitError ? <ErrorAlert error={submitError} /> : null}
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
            <Button type="button" variant="outline" onClick={onClose} disabled={submitting}>
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={submitting}>
              {submitting ? <Spinner data-icon="inline-start" /> : null}
              {t("agentEval:recordFixtureDialog.submit")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
