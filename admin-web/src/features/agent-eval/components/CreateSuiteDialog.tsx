import { useQuery } from "@tanstack/react-query";
import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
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
import {
  type CreateEvalSuiteRequest,
  EVAL_SEED_KINDS,
  type EvalSuiteSeedKind,
  evalKeys,
  parseCommandArgs,
} from "~/features/agent-eval/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { instancesQuery, useInstanceSnapshots } from "~/features/instances/api";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type CreateSuiteDialogProps = {
  tenant: string;
  defaultProjectId?: string;
  onClose: () => void;
};

export function CreateSuiteDialog({ tenant, defaultProjectId, onClose }: CreateSuiteDialogProps) {
  const { t } = useTranslation(["agentEval", "common", "instances"]);
  const id = useId();
  const projects = useQuery(tenantProjectsQuery(tenant));

  const [projectId, setProjectId] = useState(defaultProjectId ?? "");
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [seedKind, setSeedKind] = useState<EvalSuiteSeedKind>("git_ref");
  const [snapshotInstance, setSnapshotInstance] = useState<SearchPickerOption | null>(null);
  const [instanceSearch, setInstanceSearch] = useState("");
  const debouncedInstanceSearch = useDebouncedValue(instanceSearch.trim(), 250);
  const snapshotInstanceId = snapshotInstance?.value ?? "";
  const [seedRef, setSeedRef] = useState("");
  const [seedDigest, setSeedDigest] = useState("");
  const projectInstances = useQuery({
    ...instancesQuery(tenant, {
      project: projectId || undefined,
      q: debouncedInstanceSearch || undefined,
    }),
    enabled: seedKind === "fork_snapshot_ro" && Boolean(projectId),
    retry: false,
  });
  const instanceSnapshots = useInstanceSnapshots(tenant, snapshotInstanceId, {
    enabled: seedKind === "fork_snapshot_ro" && Boolean(snapshotInstanceId),
    retry: false,
  });
  const availableSnapshots = (instanceSnapshots.data?.pages ?? [])
    .flatMap((page) => page.items)
    .filter((s) => s.status === "available");
  const [recipeId, setRecipeId] = useState("");
  const [command, setCommand] = useState("");
  const [workdir, setWorkdir] = useState("");
  const [timeoutSec, setTimeoutSec] = useState("180");
  const [egressProfile, setEgressProfile] = useState<"default" | "hermetic">("default");
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});

  const create = useApiMutation({
    toastError: false,
    mutationFn: (body: CreateEvalSuiteRequest) =>
      api.agentEval.createEvalSuite({
        headers: { "X-OpenGent-Tenant": tenant },
        body,
      }),
    invalidate: [evalKeys.suitesAll(tenant)],
    success: t("agentEval:createSuite.created"),
    onSuccess: onClose,
  });

  const dirty =
    projectId !== (defaultProjectId ?? "") ||
    name !== "" ||
    description !== "" ||
    seedKind !== "git_ref" ||
    seedRef !== "" ||
    seedDigest !== "" ||
    recipeId !== "" ||
    command !== "" ||
    workdir !== "" ||
    timeoutSec !== "180" ||
    egressProfile !== "default";
  const guard = useDirtyGuard({ dirty, blocked: create.isPending, onClose });

  const handleSubmit = (e: React.FormEvent) => {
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

    create.mutate(body);
  };

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t("agentEval:createSuite.title")}</DialogTitle>
          <DialogDescription>{t("agentEval:createSuite.description")}</DialogDescription>
        </DialogHeader>
        <form onSubmit={handleSubmit} className="flex flex-col gap-4">
          {create.error ? <ErrorAlert error={create.error} /> : null}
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
                onChange={(next) => {
                  setProjectId(next);
                  setSnapshotInstance(null);
                  setInstanceSearch("");
                }}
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
            {seedKind === "fork_snapshot_ro" && projectId ? (
              <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                <Field>
                  <FieldLabel htmlFor={`${id}-snapshot-inst`}>
                    {t("agentEval:createSuite.snapshotInstance")}
                  </FieldLabel>
                  <SearchPicker
                    id={`${id}-snapshot-inst`}
                    label={t("agentEval:createSuite.snapshotInstance")}
                    placeholder={t("agentEval:createSuite.snapshotInstancePlaceholder")}
                    value={snapshotInstance}
                    options={(projectInstances.data?.items ?? []).map((inst) => ({
                      value: inst.id,
                      label: `${inst.name} (${inst.id})`,
                    }))}
                    search={instanceSearch}
                    onSearchChange={setInstanceSearch}
                    onChange={(opt) => setSnapshotInstance(opt)}
                    loading={projectInstances.isFetching}
                    error={projectInstances.error}
                    onRetry={() => void projectInstances.refetch()}
                    truncated={Boolean(projectInstances.data?.next_page_token)}
                    emptyText={t("agentEval:createSuite.snapshotInstanceEmpty")}
                  />
                </Field>
                {snapshotInstanceId ? (
                  <Field>
                    <FieldLabel>{t("agentEval:createSuite.snapshotPick")}</FieldLabel>
                    {availableSnapshots.length > 0 ? (
                      <OptionSelect
                        label={t("agentEval:createSuite.snapshotPick")}
                        value={
                          availableSnapshots.some((s) => s.id === seedRef) ? seedRef : undefined
                        }
                        placeholder={t("agentEval:createSuite.snapshotPickPlaceholder")}
                        options={availableSnapshots.map((snap) => ({
                          value: snap.id,
                          label: `${snap.id} (${snap.type})`,
                        }))}
                        onChange={setSeedRef}
                      />
                    ) : (
                      <FieldDescription>
                        {t("agentEval:createSuite.snapshotPickEmpty")}
                      </FieldDescription>
                    )}
                    {instanceSnapshots.hasNextPage ? (
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        className="self-start"
                        disabled={instanceSnapshots.isFetching}
                        onClick={() =>
                          void instanceSnapshots.fetchNextPage({ cancelRefetch: false })
                        }
                      >
                        {t("instances:activity.more")}
                      </Button>
                    ) : null}
                  </Field>
                ) : null}
              </div>
            ) : null}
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
            <Button
              type="button"
              variant="outline"
              onClick={guard.requestClose}
              disabled={create.isPending}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={create.isPending}>
              {create.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("agentEval:createSuite.submit")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
