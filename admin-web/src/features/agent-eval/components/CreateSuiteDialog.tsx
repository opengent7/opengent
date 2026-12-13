import { useQuery, useQueryClient } from "@tanstack/react-query";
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
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import {
  type CreateEvalSuiteRequest,
  EVAL_SEED_KINDS,
  type EvalSuiteSeedKind,
  evalKeys,
  parseCommandArgs,
} from "~/features/agent-eval/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { tenantProjectsQuery } from "~/features/tenants/api";

type CreateSuiteDialogProps = {
  tenant: string;
  defaultProjectId?: string;
  onClose: () => void;
};

export function CreateSuiteDialog({ tenant, defaultProjectId, onClose }: CreateSuiteDialogProps) {
  const { t } = useTranslation(["agentEval", "common"]);
  const id = useId();
  const queryClient = useQueryClient();
  const projects = useQuery(tenantProjectsQuery(tenant));

  const [projectId, setProjectId] = useState(defaultProjectId ?? "");
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [seedKind, setSeedKind] = useState<EvalSuiteSeedKind>("git_ref");
  const [seedRef, setSeedRef] = useState("");
  const [seedDigest, setSeedDigest] = useState("");
  const [recipeId, setRecipeId] = useState("");
  const [command, setCommand] = useState("");
  const [workdir, setWorkdir] = useState("");
  const [timeoutSec, setTimeoutSec] = useState("180");
  const [egressProfile, setEgressProfile] = useState<"default" | "hermetic">("default");
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});
  const [submitError, setSubmitError] = useState<unknown>(null);
  const [submitting, setSubmitting] = useState(false);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const errs: Record<string, string> = {};
    if (!projectId) errs.projectId = t("agentEval:validation.projectRequired");
    if (!name.trim()) errs.name = t("agentEval:validation.nameRequired");
    if (!seedRef.trim()) errs.seedRef = t("agentEval:validation.seedRefRequired");
    setFieldErrors(errs);
    if (Object.keys(errs).length > 0) return;

    const cmdTokens = parseCommandArgs(command);
    const body: CreateEvalSuiteRequest = {
      project_id: projectId,
      name: name.trim(),
      description: description.trim() || undefined,
      seed_kind: seedKind,
      seed_ref: seedRef.trim(),
      seed_digest: seedDigest.trim() || undefined,
    };
    if (cmdTokens.length > 0) {
      const parsedTimeout = Number.parseInt(timeoutSec.trim(), 10);
      body.verify_recipe = {
        recipe_id: recipeId.trim() || "verify-suite",
        command: cmdTokens,
        workdir: workdir.trim() || undefined,
        timeout_seconds:
          Number.isFinite(parsedTimeout) && parsedTimeout > 0 ? parsedTimeout : undefined,
        egress_profile: egressProfile,
      };
    }

    setSubmitting(true);
    setSubmitError(null);
    try {
      await api.agentEval.createEvalSuite({
        headers: { "X-OpenGent-Tenant": tenant },
        body,
      });
      await queryClient.invalidateQueries({ queryKey: evalKeys.suitesAll(tenant) });
      toast.add({ type: "success", title: t("agentEval:createSuite.created") });
      onClose();
    } catch (err) {
      setSubmitError(err);
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Dialog open onOpenChange={(open) => !open && !submitting && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t("agentEval:createSuite.title")}</DialogTitle>
          <DialogDescription>{t("agentEval:createSuite.description")}</DialogDescription>
        </DialogHeader>
        <form onSubmit={(e) => void handleSubmit(e)} className="flex flex-col gap-4">
          {submitError ? <ErrorAlert error={submitError} /> : null}
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor={`${id}-project`}>
                {t("agentEval:createSuite.project")}
              </FieldLabel>
              <OptionSelect
                label={t("agentEval:createSuite.project")}
                value={projectId || undefined}
                placeholder={t("agentEval:createSuite.projectPlaceholder")}
                options={(projects.data ?? []).map((p) => ({ value: p.id, label: p.name }))}
                onChange={setProjectId}
              />
              {fieldErrors.projectId ? <FieldError>{fieldErrors.projectId}</FieldError> : null}
            </Field>
            <Field>
              <FieldLabel htmlFor={`${id}-name`}>{t("agentEval:createSuite.name")}</FieldLabel>
              <Input
                id={`${id}-name`}
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={t("agentEval:createSuite.namePlaceholder")}
              />
              {fieldErrors.name ? <FieldError>{fieldErrors.name}</FieldError> : null}
            </Field>
            <Field>
              <FieldLabel htmlFor={`${id}-summary`}>
                {t("agentEval:createSuite.summary")}
              </FieldLabel>
              <Input
                id={`${id}-summary`}
                value={description}
                onChange={(e) => setDescription(e.target.value)}
                placeholder={t("agentEval:createSuite.summaryPlaceholder")}
              />
            </Field>
            <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
              <Field>
                <FieldLabel>{t("agentEval:createSuite.seedKind")}</FieldLabel>
                <OptionSelect
                  label={t("agentEval:createSuite.seedKind")}
                  value={seedKind}
                  options={EVAL_SEED_KINDS.map((k) => ({
                    value: k,
                    label: t(`agentEval:seedKinds.${k}`),
                  }))}
                  onChange={(v) => setSeedKind(v as EvalSuiteSeedKind)}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor={`${id}-digest`}>
                  {t("agentEval:createSuite.seedDigest")}
                </FieldLabel>
                <Input
                  id={`${id}-digest`}
                  value={seedDigest}
                  onChange={(e) => setSeedDigest(e.target.value)}
                  placeholder={t("agentEval:createSuite.seedDigestPlaceholder")}
                />
              </Field>
            </div>
            <Field>
              <FieldLabel htmlFor={`${id}-seed-ref`}>
                {t("agentEval:createSuite.seedRef")}
              </FieldLabel>
              <Input
                id={`${id}-seed-ref`}
                value={seedRef}
                onChange={(e) => setSeedRef(e.target.value)}
                placeholder={
                  seedKind === "git_ref"
                    ? t("agentEval:createSuite.seedRefGitPlaceholder")
                    : t("agentEval:createSuite.seedRefSnapshotPlaceholder")
                }
              />
              <FieldDescription>{t("agentEval:createSuite.seedRefHint")}</FieldDescription>
              {fieldErrors.seedRef ? <FieldError>{fieldErrors.seedRef}</FieldError> : null}
            </Field>
          </FieldGroup>

          <div className="flex flex-col gap-3 rounded-lg border border-border p-3">
            <p className="text-sm font-medium">{t("agentEval:createSuite.verifySection")}</p>
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <Field>
                <FieldLabel htmlFor={`${id}-recipe-id`}>
                  {t("agentEval:createSuite.recipeId")}
                </FieldLabel>
                <Input
                  id={`${id}-recipe-id`}
                  value={recipeId}
                  onChange={(e) => setRecipeId(e.target.value)}
                  placeholder={t("agentEval:createSuite.recipeIdPlaceholder")}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor={`${id}-workdir`}>
                  {t("agentEval:createSuite.workdir")}
                </FieldLabel>
                <Input
                  id={`${id}-workdir`}
                  value={workdir}
                  onChange={(e) => setWorkdir(e.target.value)}
                  placeholder={t("agentEval:createSuite.workdirPlaceholder")}
                />
              </Field>
            </div>
            <Field>
              <FieldLabel htmlFor={`${id}-cmd`}>{t("agentEval:createSuite.command")}</FieldLabel>
              <Textarea
                id={`${id}-cmd`}
                rows={2}
                value={command}
                onChange={(e) => setCommand(e.target.value)}
                placeholder={t("agentEval:createSuite.commandPlaceholder")}
              />
            </Field>
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <Field>
                <FieldLabel htmlFor={`${id}-timeout`}>
                  {t("agentEval:createSuite.timeoutSeconds")}
                </FieldLabel>
                <Input
                  id={`${id}-timeout`}
                  type="number"
                  min={1}
                  max={1800}
                  value={timeoutSec}
                  onChange={(e) => setTimeoutSec(e.target.value)}
                />
              </Field>
              <Field>
                <FieldLabel>{t("agentEval:createSuite.egressProfile")}</FieldLabel>
                <OptionSelect
                  label={t("agentEval:createSuite.egressProfile")}
                  value={egressProfile}
                  options={[
                    { value: "default", label: t("agentEval:egressProfiles.default") },
                    { value: "hermetic", label: t("agentEval:egressProfiles.hermetic") },
                  ]}
                  onChange={(v) => setEgressProfile(v as "default" | "hermetic")}
                />
              </Field>
            </div>
          </div>

          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={submitting}>
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={submitting}>
              {submitting ? <Spinner data-icon="inline-start" /> : null}
              {t("agentEval:createSuite.submit")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
