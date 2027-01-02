import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type SyntheticEvent, useId, useRef, useState } from "react";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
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
import { meQuery } from "~/features/auth/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  type CreatedModelVirtualKey,
  myModelKeyModelsQuery,
  myProjectInstancesQuery,
} from "~/features/model-keys/api";
import type { CreateModelKeyDialogProps } from "~/features/model-keys/components/CreateModelKeyDialog";
import {
  collectModelAndRouteGroupOptions,
  filterBindableInstances,
  MAX_BUDGET_TOKENS_DAILY,
  MAX_BUDGET_USD_DAILY,
  MAX_BUDGET_USD_MONTHLY,
  MAX_CONCURRENCY,
  ModelKeyFormFields,
  type ModelKeySharedFormValues,
  modelKeySharedSchemaFields,
  parseOptionalPositiveFloat,
  parseOptionalPositiveInt,
  toggleStringItem,
} from "~/features/model-keys/components/modelKeyForm";
import { ModelKeyOnceDialog } from "~/features/model-keys/components/ModelKeyOnceDialog";
import { parseModelPatterns } from "~/features/model-keys/patterns";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type FormValues = ModelKeySharedFormValues & {
  project_id: string;
  ttl_days: number;
};

export function CreateModelKeyDialogBody({
  tenant,
  maxTTLDays,
  defaultTTLDays,
  onCreate,
  onClose,
}: CreateModelKeyDialogProps) {
  const { t } = useTranslation(["modelKeys", "common"]);
  const queryClient = useQueryClient();
  const id = useId();
  const me = useQuery(meQuery());
  const userId = me.data?.user.id ?? "";
  const [projectsOpened, setProjectsOpened] = useState(false);
  const [instancesOpenedProject, setInstancesOpenedProject] = useState<string | null>(null);
  const lastRetriedProjectsErrorRef = useRef(0);
  const lastRetriedInstancesErrorRef = useRef(0);
  const [issued, setIssued] = useState<CreatedModelVirtualKey | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [dismissed, setDismissed] = useState(false);
  const schema = z.object({
    project_id: z.string().min(1, t("modelKeys:validation.project")),
    ttl_days: z
      .number({ error: t("modelKeys:validation.ttl", { max: maxTTLDays }) })
      .int(t("modelKeys:validation.ttl", { max: maxTTLDays }))
      .min(1, t("modelKeys:validation.ttl", { max: maxTTLDays }))
      .max(maxTTLDays, t("modelKeys:validation.ttl", { max: maxTTLDays })),
    ...modelKeySharedSchemaFields(t),
  });
  const form = useForm<FormValues>({
    resolver: zodResolver(schema),
    defaultValues: {
      project_id: "",
      name: "",
      ttl_days: defaultTTLDays,
      model_patterns: "",
      route_group_ids: [],
      instance_id: "",
      budget_usd_daily: "",
      budget_usd_monthly: "",
      budget_tokens_daily: "",
      max_concurrency: "",
    },
  });
  const selectedProjectId = useWatch({ control: form.control, name: "project_id" });
  const currentPatternsRaw = useWatch({ control: form.control, name: "model_patterns" });
  const selectedRouteGroupIds = useWatch({ control: form.control, name: "route_group_ids" });
  const selectedInstanceId = useWatch({ control: form.control, name: "instance_id" });
  const projectsEnabled = projectsOpened || selectedProjectId !== "";
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: projectsEnabled,
  });
  const modelsQuery = useQuery({
    ...myModelKeyModelsQuery(tenant, selectedProjectId, userId),
    enabled: selectedProjectId !== "" && Boolean(userId),
  });
  const instancesOpened = selectedProjectId !== "" && instancesOpenedProject === selectedProjectId;
  const instancesEnabled = selectedProjectId !== "" && Boolean(userId) && instancesOpened;
  const instancesQuery = useQuery({
    ...myProjectInstancesQuery(tenant, selectedProjectId, userId),
    enabled: instancesEnabled,
  });
  const activateProjects = () => {
    if (!projectsEnabled) {
      lastRetriedProjectsErrorRef.current = 0;
      setProjectsOpened(true);
      return;
    }
    const state = queryClient.getQueryState(tenantProjectsQuery(tenant).queryKey);
    if (
      state?.status === "error" &&
      state.fetchStatus !== "fetching" &&
      state.errorUpdateCount !== lastRetriedProjectsErrorRef.current
    ) {
      lastRetriedProjectsErrorRef.current = state.errorUpdateCount;
      void projects.refetch();
    }
  };
  const activateInstances = () => {
    if (!selectedProjectId) return;
    if (!instancesOpened) {
      lastRetriedInstancesErrorRef.current = 0;
      setInstancesOpenedProject(selectedProjectId);
      return;
    }
    if (!userId) return;
    const state = queryClient.getQueryState(
      myProjectInstancesQuery(tenant, selectedProjectId, userId).queryKey,
    );
    if (
      state?.status === "error" &&
      state.fetchStatus !== "fetching" &&
      state.errorUpdateCount !== lastRetriedInstancesErrorRef.current
    ) {
      lastRetriedInstancesErrorRef.current = state.errorUpdateCount;
      void instancesQuery.refetch();
    }
  };
  const instanceFieldLabel = t("modelKeys:fields.instance");
  const handleInstancePickerInteraction = (event: SyntheticEvent) => {
    if (!selectedProjectId) return;
    const target = event.target;
    if (!(target instanceof Element)) return;
    const combobox = target.closest("[role='combobox']");
    if (combobox?.getAttribute("aria-label") === instanceFieldLabel) {
      activateInstances();
    }
  };
  const { errors, isSubmitting } = form.formState;
  const close = () => {
    setIssued(null);
    setDismissed(true);
    onClose();
  };
  const guard = useDirtyGuard({
    dirty: form.formState.isDirty,
    blocked: isSubmitting,
    onClose: close,
  });
  if (dismissed) return null;
  if (issued !== null)
    return <ModelKeyOnceDialog token={issued.token} endpoints={issued.endpoints} onClose={close} />;
  const active = (projects.data ?? []).filter((p) => p.status === "active");
  const { availableModels, availableRouteGroups } = selectedProjectId
    ? collectModelAndRouteGroupOptions(modelsQuery.data?.items ?? [])
    : { availableModels: [], availableRouteGroups: [] };
  const parsedCurrentPatterns = parseModelPatterns(currentPatternsRaw) ?? [];
  const bindableInstances = filterBindableInstances(instancesQuery.data?.items ?? []);

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t("modelKeys:create")}</DialogTitle>
          <DialogDescription>{t("modelKeys:createDescription")}</DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit(async (values) => {
            setError(null);
            const payload = {
              project_id: values.project_id,
              name: values.name.trim(),
              ttl_days: values.ttl_days,
              model_patterns: parseModelPatterns(values.model_patterns) ?? [],
              route_group_ids:
                values.route_group_ids.length > 0 ? values.route_group_ids : undefined,
              instance_id: values.instance_id || undefined,
              budget_usd_daily:
                parseOptionalPositiveFloat(values.budget_usd_daily, MAX_BUDGET_USD_DAILY) ??
                undefined,
              budget_usd_monthly:
                parseOptionalPositiveFloat(values.budget_usd_monthly, MAX_BUDGET_USD_MONTHLY) ??
                undefined,
              budget_tokens_daily:
                parseOptionalPositiveInt(values.budget_tokens_daily, MAX_BUDGET_TOKENS_DAILY) ??
                undefined,
              max_concurrency:
                parseOptionalPositiveInt(values.max_concurrency, MAX_CONCURRENCY) ?? undefined,
            };
            try {
              setIssued(await onCreate(payload));
            } catch (err) {
              setError(err);
            }
          })}
        >
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            {projectsEnabled && projects.isError ? (
              <ErrorAlert error={projects.error} onRetry={() => void projects.refetch()} />
            ) : null}
            <Controller
              control={form.control}
              name="project_id"
              render={({ field }) => (
                <Field data-invalid={Boolean(errors.project_id)}>
                  <div className="flex items-center gap-1.5">
                    <FieldLabel>{t("modelKeys:fields.project")}</FieldLabel>
                    <HelpTip content={t("modelKeys:projectHelp")} />
                  </div>
                  <div
                    onPointerDownCapture={activateProjects}
                    onClickCapture={activateProjects}
                    onFocusCapture={activateProjects}
                    onKeyDownCapture={(e) => {
                      if (e.key === "Enter" || e.key === " " || e.key === "ArrowDown") {
                        activateProjects();
                      }
                    }}
                  >
                    <OptionSelect
                      label={t("modelKeys:fields.project")}
                      value={field.value || undefined}
                      searchable
                      loading={projectsEnabled && projects.isFetching}
                      onOpenChange={(open) => {
                        if (open) activateProjects();
                      }}
                      placeholder={
                        projectsEnabled && projects.isFetching
                          ? t("modelKeys:projectsLoading")
                          : projectsEnabled && projects.isSuccess && active.length === 0
                            ? t("modelKeys:noProjects")
                            : t("modelKeys:selectProject")
                      }
                      disabled={
                        isSubmitting ||
                        (projectsEnabled && projects.isSuccess && active.length === 0)
                      }
                      options={active.map((p) => ({ value: p.id, label: p.name }))}
                      onChange={(v) => {
                        field.onChange(v);
                        form.setValue("route_group_ids", [], { shouldValidate: true });
                        form.setValue("instance_id", "");
                      }}
                    />
                  </div>
                  <FieldError errors={[errors.project_id]} />
                </Field>
              )}
            />
            <div
              className="contents"
              onPointerDownCapture={handleInstancePickerInteraction}
              onClickCapture={handleInstancePickerInteraction}
              onFocusCapture={handleInstancePickerInteraction}
            >
              <ModelKeyFormFields
                id={id}
                disabled={isSubmitting}
                errors={errors}
                register={(name) => form.register(name)}
                afterName={
                  <Field data-invalid={Boolean(errors.ttl_days)}>
                    <div className="flex items-center gap-1.5">
                      <FieldLabel htmlFor={`${id}-ttl`}>{t("modelKeys:fields.ttlDays")}</FieldLabel>
                      <HelpTip content={t("modelKeys:ttlHelp", { max: maxTTLDays })} />
                    </div>
                    <Input
                      id={`${id}-ttl`}
                      type="number"
                      min={1}
                      max={maxTTLDays}
                      step={1}
                      className="tabular-nums"
                      disabled={isSubmitting}
                      aria-invalid={Boolean(errors.ttl_days)}
                      {...form.register("ttl_days", { valueAsNumber: true })}
                    />
                    <FieldError errors={[errors.ttl_days]} />
                  </Field>
                }
                modelsLoading={Boolean(selectedProjectId && userId && modelsQuery.isPending)}
                availableModels={availableModels}
                availableRouteGroups={availableRouteGroups}
                selectedPatterns={parsedCurrentPatterns}
                selectedRouteGroupIds={selectedRouteGroupIds}
                onToggleModelSlug={(slug) =>
                  form.setValue(
                    "model_patterns",
                    toggleStringItem(
                      parseModelPatterns(form.getValues("model_patterns")) ?? [],
                      slug,
                    ).join(", "),
                    { shouldValidate: true, shouldDirty: true },
                  )
                }
                onToggleRouteGroup={(groupId) =>
                  form.setValue(
                    "route_group_ids",
                    toggleStringItem(form.getValues("route_group_ids"), groupId),
                    { shouldValidate: true, shouldDirty: true },
                  )
                }
                instancePicker={
                  selectedProjectId
                    ? {
                        value: selectedInstanceId,
                        loading: false,
                        instances: bindableInstances,
                        onChange: (v) =>
                          form.setValue("instance_id", v, {
                            shouldValidate: true,
                            shouldDirty: true,
                          }),
                      }
                    : undefined
                }
              />
            </div>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={isSubmitting}
                onClick={guard.requestClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={isSubmitting}>
                {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
                {t("common:actions.create")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
