import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useBlocker, useNavigate } from "@tanstack/react-router";
import { CheckIcon, InfoIcon } from "~/components/icons";
import { useEffect, useRef, useState } from "react";
import {
  Controller,
  FormProvider,
  useForm,
  useFormContext,
  useFormState,
  useWatch,
} from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { BackLink } from "~/components/BackLink";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { StepBadge } from "~/components/StepBadge";
import { Alert, AlertAction, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { RadioCardGroup, RadioCardItem } from "~/components/ui/radio-card-group";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useCan } from "~/features/access/useCan";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  type CustomImage,
  customImageKeys,
  type CustomImageRevision,
  imagePolicyQuery,
} from "~/features/custom-images/api";
import { ImageReadOnlyNote } from "~/features/custom-images/components/ImageReadOnlyNote";
import { SpecErrorAlert } from "~/features/custom-images/components/SpecErrorAlert";
import { SpecFields, type WithSpec } from "~/features/custom-images/components/SpecFields";
import { SpecPreview } from "~/features/custom-images/components/SpecPreview";
import {
  type BuilderPresetSelection,
  clampTemplateName,
  clonePresetSpec,
  cloneSpecValues,
  findTemplatePreset,
  resolveStarterPresetId,
  specFormEquals,
  STARTER_TEMPLATE_PRESETS,
  suggestCloneKey,
} from "~/features/custom-images/presets";
import {
  EMPTY_SPEC_FORM,
  fromSpec,
  imageMetadataShape,
  KEY_RE,
  type SpecFormValues,
  specFormSchema,
  toSpec,
} from "~/features/custom-images/schema";
import {
  type ImageAccessStatus,
  useImageAccessStatus,
  useImageScopes,
  useImageWriteBlocked,
} from "~/features/custom-images/useImageAccess";
import { instanceRuntimesQuery } from "~/features/instances/api";
import { targetSupportsCustomImage } from "~/features/instances/compatibility";
import { targetsQuery } from "~/features/machines/api";
import { imageBuildSettingsQuery } from "~/features/platform/api";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { suggestSlug } from "~/features/projects/slug";
import { useCurrentAccess } from "~/features/shell/context";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

type CreateCustomImagePageProps = {
  tenant: string;
  project?: string;
  preset?: string;
  from?: string;
};

type BuilderSelection = "clone" | BuilderPresetSelection;

type CloneSource = {
  id: string;
  name: string;
  key: string;
  description: string;
  scope: "tenant" | "project";
  projectId?: string;
  revision?: number;
  spec: SpecFormValues;
};

type AutoFilledMeta = {
  name: string;
  key: string;
  description: string;
};

function BuildCapabilitiesCard({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["customImages", "status", "common"]);
  const access = useCurrentAccess();
  const canMachines = useCan("machines.view");
  const canSettings = useCan("settings.view");
  const tenantId = access?.tenant.id ?? tenant;

  const runtimes = useQuery({
    ...instanceRuntimesQuery(tenantId),
    enabled: Boolean(tenantId),
    retry: false,
  });
  const targets = useQuery({
    ...targetsQuery(tenant),
    enabled: canMachines,
    retry: false,
  });
  const policy = useQuery({
    ...imagePolicyQuery(tenant),
    enabled: canSettings,
    retry: false,
  });

  const defaultRuntime = runtimes.data?.items.find(
    (rt) => rt.status === "published" && rt.is_default,
  );
  const readyTargets = (targets.data?.items ?? []).filter(
    (item) => item.status === "ready" && item.role !== "builder",
  );
  const supportedTargets = readyTargets.filter(targetSupportsCustomImage);
  const blockSeverity = policy.data?.effective.block_severity;

  const runtimeDenied =
    runtimes.isError &&
    (isApiError(runtimes.error, "PERMISSION_DENIED") ||
      (isApiError(runtimes.error) && runtimes.error.status === 403));

  const defaultRuntimeText = runtimes.isPending
    ? t("common:status.loading")
    : runtimes.isError
      ? runtimeDenied
        ? t("customImages:builder.capabilitiesPermissionDenied")
        : t("customImages:builder.capabilitiesLoadFailed")
      : defaultRuntime
        ? defaultRuntime.version
        : t("customImages:builder.noDefaultRuntime");

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("customImages:builder.capabilitiesTitle")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3 text-xs">
        <dl className="flex flex-col gap-2">
          <div className="flex items-center justify-between gap-2">
            <dt className="text-muted-foreground">{t("customImages:builder.defaultRuntime")}</dt>
            <dd className="font-medium text-foreground tabular-nums">{defaultRuntimeText}</dd>
          </div>
          {canMachines && targets.isSuccess ? (
            <div className="flex items-center justify-between gap-2">
              <dt className="text-muted-foreground">
                {t("customImages:builder.supportedTargets")}
              </dt>
              <dd className="text-foreground tabular-nums">
                {t("customImages:builder.supportedTargetsValue", {
                  supported: supportedTargets.length,
                  total: readyTargets.length,
                })}
              </dd>
            </div>
          ) : null}
          {canSettings && blockSeverity ? (
            <div className="flex items-center justify-between gap-2">
              <dt className="text-muted-foreground">{t("customImages:builder.scanFloor")}</dt>
              <dd className="text-foreground">
                {blockSeverity === "NONE"
                  ? t("customImages:policy.thresholdNone")
                  : t("customImages:policy.thresholdAt", {
                      severity: t(`status:vulnSeverity.${blockSeverity}` as never),
                    })}
              </dd>
            </div>
          ) : null}
        </dl>
        <p className="flex items-start gap-2 rounded-md bg-muted/50 p-2.5 text-xs text-muted-foreground">
          <InfoIcon className="mt-0.5 size-3.5 shrink-0" />
          <span>{t("customImages:builder.securityNotice")}</span>
        </p>
      </CardContent>
    </Card>
  );
}

function HowBuildsWorkCard() {
  const { t } = useTranslation("customImages");
  const steps = [
    { id: "render", num: 1, text: t("builder.howStep1") },
    { id: "build", num: 2, text: t("builder.howStep2") },
    { id: "publish", num: 3, text: t("builder.howStep3") },
  ];
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("builder.howItWorksTitle")}</CardTitle>
      </CardHeader>
      <CardContent>
        <ol className="flex flex-col gap-2.5 text-xs text-muted-foreground">
          {steps.map((step) => (
            <li key={step.id} className="flex items-start gap-2.5">
              <span className="inline-flex size-5 shrink-0 items-center justify-center rounded-full bg-muted text-xs font-medium text-foreground tabular-nums">
                {step.num}
              </span>
              <span className="leading-relaxed">{step.text}</span>
            </li>
          ))}
        </ol>
      </CardContent>
    </Card>
  );
}

let cloneSessionSeq = 0;

function nextCloneSessionId() {
  return ++cloneSessionSeq;
}

function isNonRetryableCloneError(err: unknown): boolean {
  return (
    isApiError(err, "PERMISSION_DENIED") ||
    isApiError(err, "NOT_FOUND") ||
    (isApiError(err) && (err.status === 403 || err.status === 404))
  );
}

function CloneTemplateSession({
  tenant,
  project,
  from,
  accessStatus,
}: {
  tenant: string;
  project?: string;
  from: string;
  accessStatus: ImageAccessStatus;
}) {
  const { t } = useTranslation(["customImages", "nav", "common"]);
  const [sessionId] = useState(nextCloneSessionId);
  const cloneQuery = useQuery({
    queryKey: customImageKeys.cloneSession(tenant, from, sessionId),
    queryFn: async ({ signal }): Promise<CloneSource> => {
      const [imageResult, revisionsResult] = await Promise.allSettled([
        api.customImages.get({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { custom_image: from },
          signal,
        }),
        api.customImages.listRevisions({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { custom_image: from },
          signal,
        }),
      ]);
      const cloneErrors: unknown[] = [];
      if (imageResult.status === "rejected") cloneErrors.push(imageResult.reason);
      if (revisionsResult.status === "rejected") cloneErrors.push(revisionsResult.reason);
      if (cloneErrors.length > 0) {
        throw cloneErrors.find(isNonRetryableCloneError) ?? cloneErrors[0];
      }
      const image = (imageResult as PromiseFulfilledResult<CustomImage>).value;
      const revisionItems = (
        revisionsResult as PromiseFulfilledResult<{ items: CustomImageRevision[] }>
      ).value.items;
      const latestRevision = revisionItems.reduce<CustomImageRevision | undefined>(
        (best, r) => (!best || r.revision > best.revision ? r : best),
        undefined,
      );
      return {
        id: image.id,
        name: image.name,
        key: image.key,
        description: image.description,
        scope: image.scope,
        projectId: image.project_id,
        revision: latestRevision?.revision,
        spec: fromSpec(latestRevision?.spec),
      };
    },
    retry: false,
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });

  if (!cloneQuery.data) {
    if (cloneQuery.isPending) {
      return (
        <div className="flex flex-col gap-6" aria-busy="true">
          <div className="flex flex-col gap-2">
            <BackLink to="/t/$tenantSlug/config/custom-images" params={{ tenantSlug: tenant }}>
              {t("nav:items.customImages")}
            </BackLink>
            <PageHeader title={t("customImages:create")} />
          </div>
          <div className="grid gap-6 xl:grid-cols-[minmax(0,1fr)_minmax(0,28rem)]">
            <Skeleton className="h-96" />
            <Skeleton className="h-80" />
          </div>
        </div>
      );
    }
    const nonRetryable = isNonRetryableCloneError(cloneQuery.error);
    return (
      <div className="flex flex-col gap-6">
        <div className="flex flex-col gap-2">
          <BackLink to="/t/$tenantSlug/config/custom-images" params={{ tenantSlug: tenant }}>
            {t("nav:items.customImages")}
          </BackLink>
          <PageHeader title={t("customImages:create")} />
        </div>
        <ErrorAlert
          error={cloneQuery.error}
          title={
            nonRetryable
              ? t("customImages:builder.cloneLoadUnavailable")
              : t("customImages:builder.cloneLoadFailed")
          }
          onRetry={nonRetryable ? undefined : () => void cloneQuery.refetch()}
        />
        <div>
          <Button
            variant="outline"
            nativeButton={false}
            render={
              <Link
                to="/t/$tenantSlug/config/custom-images/new"
                params={{ tenantSlug: tenant }}
                search={project ? { project } : {}}
              />
            }
          >
            {t("customImages:builder.cloneStartBlank")}
          </Button>
        </div>
      </div>
    );
  }

  const effectiveProject =
    project ?? (cloneQuery.data.scope === "project" ? cloneQuery.data.projectId : undefined);
  return (
    <CreateCustomImageForm
      key={JSON.stringify([tenant, project ?? "", "clone", from])}
      tenant={tenant}
      project={effectiveProject}
      initialSelection="clone"
      initialCloneSource={cloneQuery.data}
      accessStatus={accessStatus}
    />
  );
}

export function CreateCustomImagePage({
  tenant,
  project,
  preset,
  from,
}: CreateCustomImagePageProps) {
  const accessStatus = useImageAccessStatus();
  const initialPresetId = resolveStarterPresetId(preset);

  if (from) {
    return (
      <CloneTemplateSession
        key={JSON.stringify([tenant, from])}
        tenant={tenant}
        project={project}
        from={from}
        accessStatus={accessStatus}
      />
    );
  }

  return (
    <CreateCustomImageForm
      key={JSON.stringify([tenant, project ?? "", initialPresetId])}
      tenant={tenant}
      project={project}
      initialSelection={initialPresetId}
      accessStatus={accessStatus}
    />
  );
}

function LiveSpecPreview({ tenant }: { tenant: string }) {
  const form = useFormContext<WithSpec>();
  const specValues = useWatch({ control: form.control, name: "spec" }) as SpecFormValues;
  const debouncedSpec = useDebouncedValue(specValues, 150);
  return <SpecPreview tenant={tenant} spec={toSpec(debouncedSpec)} sticky={false} />;
}

function CreateCustomImageForm({
  tenant,
  project,
  initialSelection,
  initialCloneSource,
  accessStatus,
}: {
  tenant: string;
  project?: string;
  initialSelection: BuilderSelection;
  initialCloneSource?: CloneSource;
  accessStatus: ImageAccessStatus;
}) {
  const { t } = useTranslation(["customImages", "nav", "common"]);
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const writeBlocked = useImageWriteBlocked();
  const scopes = useImageScopes();
  const [cloneSource] = useState<CloneSource | undefined>(() =>
    initialCloneSource
      ? { ...initialCloneSource, spec: cloneSpecValues(initialCloneSource.spec) }
      : undefined,
  );
  const [scopeValid, setScopeValid] = useState(true);
  const tenantScopeInitializedRef = useRef(scopes.tenantScope && !project);
  const [selectedPreset, setSelectedPreset] = useState<BuilderSelection>(initialSelection);
  const [pendingPreset, setPendingPreset] = useState<BuilderSelection | null>(null);

  const presetMeta = (selection: BuilderSelection): AutoFilledMeta => {
    if (selection === "clone" && cloneSource) {
      return {
        name: clampTemplateName(
          String(t("customImages:builder.cloneName", { name: cloneSource.name })),
        ),
        key: suggestCloneKey(cloneSource.key),
        description: cloneSource.description,
      };
    }
    if (selection === "blank" || selection === "clone") {
      return { name: "", key: "", description: "" };
    }
    const found = findTemplatePreset(selection);
    if (!found) return { name: "", key: "", description: "" };
    return {
      name: String(t(`customImages:catalog.presetsMap.${found.id}.name` as never)),
      key: found.defaultKey,
      description: String(t(`customImages:catalog.presetsMap.${found.id}.description` as never)),
    };
  };

  const presetBaseSpec = (selection: BuilderSelection): SpecFormValues => {
    if (selection === "clone" && cloneSource) return cloneSpecValues(cloneSource.spec);
    if (selection === "blank" || selection === "clone") return EMPTY_SPEC_FORM;
    const found = findTemplatePreset(selection);
    return found ? clonePresetSpec(found) : EMPTY_SPEC_FORM;
  };

  const initialMeta = presetMeta(initialSelection);
  const [lastAutoMeta, setLastAutoMeta] = useState<AutoFilledMeta>(initialMeta);
  const [selectedScope, setSelectedScope] = useState<"tenant" | "project" | null>(() =>
    project ? "project" : null,
  );
  const desiredScope: "tenant" | "project" =
    selectedScope ?? (scopes.tenantScope && !project ? "tenant" : "project");
  const projectsEnabled =
    desiredScope === "project" && !writeBlocked && (accessStatus !== "pending" || Boolean(project));
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    retry: false,
    enabled: projectsEnabled,
  });
  const allowedScopeProjectIds = scopes.projectIds === "all" ? null : new Set(scopes.projectIds);
  const projectOptions = (projects.data ?? [])
    .filter((p) => p.status === "active")
    .filter((p) => allowedScopeProjectIds === null || allowedScopeProjectIds.has(p.id))
    .map((p) => ({ value: p.id, label: p.name }));
  const manageableProjectIds = new Set(projectOptions.map((p) => p.value));
  const [error, setError] = useState<unknown>(null);

  const schema = z
    .object({
      scope: z.enum(["tenant", "project"]),
      project_id: z.string(),
      key: z.string().trim().regex(KEY_RE, t("customImages:validation.key")),
      ...imageMetadataShape(),
      spec: specFormSchema(),
    })
    .superRefine((v, ctx) => {
      if (v.scope === "project") {
        if (!v.project_id) {
          ctx.addIssue({
            code: "custom",
            path: ["project_id"],
            message: t("customImages:validation.project"),
          });
        } else if (!projects.isSuccess || !manageableProjectIds.has(v.project_id)) {
          ctx.addIssue({
            code: "custom",
            path: ["project_id"],
            message: t("customImages:validation.projectUnavailable"),
          });
        }
      }
    });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: {
      scope: scopes.tenantScope && !project ? "tenant" : "project",
      project_id: project ?? "",
      key: initialMeta.key,
      name: initialMeta.name,
      description: initialMeta.description,
      allowed_project_ids: [],
      auto_rebuild: true,
      spec: presetBaseSpec(initialSelection),
    },
  });
  const { errors } = form.formState;
  const { isDirty, dirtyFields } = useFormState({ control: form.control });
  const blocker = useBlocker({
    shouldBlockFn: () => isDirty,
    enableBeforeUnload: isDirty,
    withResolver: true,
  });
  const scope = useWatch({ control: form.control, name: "scope" });
  const projectIdValue = useWatch({ control: form.control, name: "project_id" });

  useEffect(() => {
    if (
      !tenantScopeInitializedRef.current &&
      accessStatus === "full" &&
      scopes.tenantScope &&
      !project &&
      !isDirty &&
      !dirtyFields.scope &&
      scope === "project"
    ) {
      tenantScopeInitializedRef.current = true;
      form.resetField("scope", { defaultValue: "tenant" });
    }
  }, [accessStatus, scopes.tenantScope, project, isDirty, dirtyFields.scope, scope, form]);

  const projectScopeUnavailable =
    scope === "project" &&
    projects.isSuccess &&
    Boolean(projectIdValue) &&
    !manageableProjectIds.has(projectIdValue);
  const projectScopeValid =
    scope !== "project" ||
    (projects.isSuccess && Boolean(projectIdValue) && manageableProjectIds.has(projectIdValue));

  const commitPreset = (next: BuilderSelection) => {
    setSelectedPreset(next);
    const nextSpec = presetBaseSpec(next);
    form.setValue("spec", nextSpec, { shouldDirty: true, shouldValidate: true });

    const nextMeta = presetMeta(next);
    const currentName = form.getValues("name");
    const currentKey = form.getValues("key");
    const currentDescription = form.getValues("description");

    if (currentName === lastAutoMeta.name || currentName.trim() === "") {
      form.setValue("name", nextMeta.name, {
        shouldDirty: false,
        shouldValidate: Boolean(errors.name),
      });
    }
    if (currentKey === lastAutoMeta.key || currentKey.trim() === "") {
      form.setValue("key", nextMeta.key, {
        shouldDirty: false,
        shouldValidate: Boolean(errors.key),
      });
    }
    if (currentDescription === lastAutoMeta.description || currentDescription.trim() === "") {
      form.setValue("description", nextMeta.description, {
        shouldDirty: false,
        shouldValidate: Boolean(errors.description),
      });
    }
    setLastAutoMeta(nextMeta);
  };

  const handlePresetChange = (next: BuilderSelection, eventDetails: { cancel: () => void }) => {
    if (writeBlocked || next === selectedPreset) return;
    const currentSpec = form.getValues("spec");
    const currentBaseSpec = presetBaseSpec(selectedPreset);
    if (!specFormEquals(currentSpec, currentBaseSpec)) {
      eventDetails.cancel();
      setPendingPreset(next);
      return;
    }
    commitPreset(next);
  };

  const create = useApiMutation({
    mutationFn: (v: Values) =>
      api.customImages.create({
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          key: v.key,
          name: v.name,
          description: v.description,
          auto_rebuild: v.auto_rebuild,
          spec: toSpec(v.spec),
          ...(v.scope === "project"
            ? { project_id: v.project_id }
            : { allowed_project_ids: v.allowed_project_ids }),
        },
      }),
    invalidate: [customImageKeys.lists(tenant)],
    success: t("customImages:created"),
    toastError: false,
    onSuccess: (img) =>
      navigate({
        to: "/t/$tenantSlug/config/custom-images/$imageId",
        params: { tenantSlug: tenant, imageId: img.id },
        ignoreBlocker: true,
      }),
  });

  const submitBlocked =
    writeBlocked ||
    (scope === "tenant" && !scopeValid) ||
    (scope === "project" && !projectScopeValid) ||
    create.isPending;

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        <BackLink to="/t/$tenantSlug/config/custom-images" params={{ tenantSlug: tenant }}>
          {t("nav:items.customImages")}
        </BackLink>
        <PageHeader title={t("customImages:create")} />
      </div>
      <FormProvider {...form}>
        <form
          noValidate
          className="grid gap-6 xl:grid-cols-[minmax(0,1fr)_minmax(0,28rem)]"
          onSubmit={form.handleSubmit((v) => {
            if (
              writeBlocked ||
              (v.scope === "tenant" && !scopeValid) ||
              (v.scope === "project" &&
                (!projects.isSuccess || !manageableProjectIds.has(v.project_id)))
            ) {
              return;
            }
            setError(null);
            create.mutate(v, { onError: setError });
          })}
        >
          <div className="flex min-w-0 flex-col gap-6">
            <ImageReadOnlyNote />
            {accessStatus === "pending" ? (
              <FieldDescription role="status">
                {t("customImages:builder.accessChecking")}
              </FieldDescription>
            ) : null}
            {accessStatus === "error" ? (
              <Alert variant="destructive">
                <InfoIcon />
                <AlertDescription>{t("customImages:builder.accessCheckFailed")}</AlertDescription>
                <AlertAction>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() =>
                      void queryClient.refetchQueries({
                        queryKey: imageBuildSettingsQuery().queryKey,
                      })
                    }
                  >
                    {t("common:actions.retry")}
                  </Button>
                </AlertAction>
              </Alert>
            ) : null}
            {cloneSource && selectedPreset === "clone" ? (
              <Alert>
                <InfoIcon />
                <AlertDescription>
                  {cloneSource.revision
                    ? t("customImages:builder.cloneBanner", {
                        name: cloneSource.name,
                        revision: cloneSource.revision,
                      })
                    : t("customImages:builder.cloneBannerNoRevision", {
                        name: cloneSource.name,
                      })}
                </AlertDescription>
              </Alert>
            ) : null}
            {error ? <SpecErrorAlert error={error} context="save" /> : null}

            <Card>
              <CardHeader>
                <div className="flex items-center gap-2.5">
                  <StepBadge step={1} />
                  <CardTitle>{t("customImages:builder.stepPresetTitle")}</CardTitle>
                </div>
                <CardDescription>{t("customImages:builder.stepPresetDescription")}</CardDescription>
              </CardHeader>
              <CardContent>
                <RadioCardGroup<BuilderSelection>
                  aria-label={t("customImages:builder.stepPresetTitle")}
                  value={selectedPreset}
                  disabled={writeBlocked}
                  onValueChange={handlePresetChange}
                  className="sm:grid-cols-2 lg:grid-cols-3"
                >
                  {cloneSource ? (
                    <RadioCardItem<BuilderSelection> value="clone" disabled={writeBlocked}>
                      <div className="flex w-full items-center justify-between gap-2">
                        <span className="truncate text-sm font-medium">
                          {t("customImages:builder.clonePresetName", { name: cloneSource.name })}
                        </span>
                        {selectedPreset === "clone" ? (
                          <CheckIcon className="size-4 shrink-0" />
                        ) : null}
                      </div>
                      <span className="line-clamp-2 text-xs text-muted-foreground">
                        {t("customImages:builder.clonePresetDescription")}
                      </span>
                    </RadioCardItem>
                  ) : null}
                  <RadioCardItem<BuilderSelection> value="blank" disabled={writeBlocked}>
                    <div className="flex w-full items-center justify-between gap-2">
                      <span className="text-sm font-medium">
                        {t("customImages:builder.blankPresetName")}
                      </span>
                      {selectedPreset === "blank" ? (
                        <CheckIcon className="size-4 shrink-0" />
                      ) : null}
                    </div>
                    <span className="line-clamp-2 text-xs text-muted-foreground">
                      {t("customImages:builder.blankPresetDescription")}
                    </span>
                  </RadioCardItem>
                  {STARTER_TEMPLATE_PRESETS.map((item) => {
                    const presetId = item.id as Exclude<BuilderPresetSelection, "blank">;
                    const selected = selectedPreset === presetId;
                    return (
                      <RadioCardItem<BuilderSelection>
                        key={item.id}
                        value={presetId}
                        disabled={writeBlocked}
                      >
                        <div className="flex w-full items-center justify-between gap-2">
                          <span className="truncate text-sm font-medium">
                            {t(`customImages:catalog.presetsMap.${item.id}.name` as never)}
                          </span>
                          {selected ? <CheckIcon className="size-4 shrink-0" /> : null}
                        </div>
                        <span className="line-clamp-2 text-xs text-muted-foreground">
                          {t(`customImages:catalog.presetsMap.${item.id}.description` as never)}
                        </span>
                      </RadioCardItem>
                    );
                  })}
                </RadioCardGroup>
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <div className="flex items-center gap-2.5">
                  <StepBadge step={2} />
                  <CardTitle>{t("customImages:builder.stepBasicsTitle")}</CardTitle>
                </div>
              </CardHeader>
              <CardContent>
                <FieldGroup>
                  <Field>
                    <FieldLabel>{t("customImages:fields.scope")}</FieldLabel>
                    <Controller
                      control={form.control}
                      name="scope"
                      render={({ field }) => (
                        <ToggleGroup
                          variant="outline"
                          aria-label={t("customImages:fields.scope")}
                          value={[field.value]}
                          onValueChange={(v) => {
                            const next = v[0] as Values["scope"] | undefined;
                            if (next) {
                              setSelectedScope(next);
                              field.onChange(next);
                            }
                          }}
                        >
                          <ToggleGroupItem
                            value="tenant"
                            disabled={writeBlocked || !scopes.tenantScope}
                          >
                            {t("customImages:scope.tenant")}
                          </ToggleGroupItem>
                          <ToggleGroupItem value="project" disabled={writeBlocked}>
                            {t("customImages:scope.project")}
                          </ToggleGroupItem>
                        </ToggleGroup>
                      )}
                    />
                    <FieldDescription>{t(`customImages:scope.${scope}Help`)}</FieldDescription>
                  </Field>
                  {scope === "project" ? (
                    <Field data-invalid={Boolean(errors.project_id) || projectScopeUnavailable}>
                      <FieldLabel>{t("customImages:fields.project")}</FieldLabel>
                      {projects.isPending ? (
                        <FieldDescription role="status">
                          {t("common:status.loading")}
                        </FieldDescription>
                      ) : null}
                      {projects.isError ? (
                        <ErrorAlert
                          error={projects.error}
                          title={t("customImages:fields.project")}
                          onRetry={() => void projects.refetch()}
                        />
                      ) : null}
                      <Controller
                        control={form.control}
                        name="project_id"
                        render={({ field }) => (
                          <OptionSelect
                            label={t("customImages:fields.project")}
                            value={manageableProjectIds.has(field.value) ? field.value : undefined}
                            placeholder={t("customImages:pickProject")}
                            options={projectOptions}
                            disabled={writeBlocked || !projects.isSuccess}
                            onChange={field.onChange}
                          />
                        )}
                      />
                      {projectScopeUnavailable && !errors.project_id ? (
                        <FieldError>{t("customImages:validation.projectUnavailable")}</FieldError>
                      ) : null}
                      <FieldError errors={[errors.project_id]} />
                    </Field>
                  ) : (
                    <Field>
                      <FieldLabel>{t("customImages:fields.allowedProjects")}</FieldLabel>
                      <Controller
                        control={form.control}
                        name="allowed_project_ids"
                        render={({ field }) => (
                          <ProjectScopePicker
                            tenant={tenant}
                            idPrefix="cim-allowed"
                            label={t("customImages:fields.allowedProjects")}
                            value={field.value}
                            onChange={field.onChange}
                            onValidChange={setScopeValid}
                            disabled={writeBlocked}
                          />
                        )}
                      />
                    </Field>
                  )}
                  <Field data-invalid={Boolean(errors.name)}>
                    <FieldLabel htmlFor="cim-name">{t("customImages:fields.name")}</FieldLabel>
                    <Input
                      id="cim-name"
                      disabled={writeBlocked}
                      aria-invalid={Boolean(errors.name)}
                      {...form.register("name", {
                        onChange: (e: { target: { value: string } }) => {
                          if (!dirtyFields.key) {
                            form.setValue("key", suggestSlug(e.target.value), {
                              shouldValidate: Boolean(errors.key),
                            });
                          }
                        },
                      })}
                    />
                    <FieldError errors={[errors.name]} />
                  </Field>
                  <Field data-invalid={Boolean(errors.key)}>
                    <FieldLabel htmlFor="cim-key">{t("customImages:fields.key")}</FieldLabel>
                    <Input
                      id="cim-key"
                      className="font-mono"
                      disabled={writeBlocked}
                      aria-invalid={Boolean(errors.key)}
                      {...form.register("key")}
                    />
                    <FieldDescription>{t("customImages:keyHelp")}</FieldDescription>
                    <FieldError errors={[errors.key]} />
                  </Field>
                  <Field data-invalid={Boolean(errors.description)}>
                    <FieldLabel htmlFor="cim-description">
                      {t("customImages:fields.description")}
                    </FieldLabel>
                    <Textarea
                      id="cim-description"
                      rows={2}
                      disabled={writeBlocked}
                      aria-invalid={Boolean(errors.description)}
                      {...form.register("description")}
                    />
                    <FieldError errors={[errors.description]} />
                  </Field>
                  <Field orientation="horizontal">
                    <Controller
                      control={form.control}
                      name="auto_rebuild"
                      render={({ field }) => (
                        <Switch
                          id="cim-auto-rebuild"
                          disabled={writeBlocked}
                          checked={field.value}
                          onCheckedChange={field.onChange}
                        />
                      )}
                    />
                    <FieldContent>
                      <FieldLabel htmlFor="cim-auto-rebuild">
                        {t("customImages:fields.autoRebuild")}
                      </FieldLabel>
                      <FieldDescription>{t("customImages:autoRebuildHelp")}</FieldDescription>
                    </FieldContent>
                  </Field>
                </FieldGroup>
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <div className="flex items-center gap-2.5">
                  <StepBadge step={3} />
                  <CardTitle>{t("customImages:builder.stepSpecTitle")}</CardTitle>
                </div>
              </CardHeader>
              <CardContent>
                <SpecFields />
              </CardContent>
            </Card>

            <div className="flex justify-end gap-2">
              <Button
                type="button"
                variant="ghost"
                disabled={create.isPending}
                nativeButton={false}
                render={
                  <Link to="/t/$tenantSlug/config/custom-images" params={{ tenantSlug: tenant }} />
                }
              >
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={submitBlocked}>
                {create.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("common:actions.create")}
              </Button>
            </div>
          </div>

          <div className="flex min-w-0 flex-col gap-4 xl:sticky xl:top-20 xl:self-start">
            <BuildCapabilitiesCard tenant={tenant} />
            <HowBuildsWorkCard />
            <LiveSpecPreview tenant={tenant} />
          </div>
        </form>
      </FormProvider>
      <ConfirmDialog
        open={pendingPreset !== null}
        onOpenChange={(open) => {
          if (!open) setPendingPreset(null);
        }}
        title={t("customImages:builder.replacePresetTitle")}
        description={t("customImages:builder.replacePresetDescription")}
        confirmLabel={t("customImages:builder.replacePresetConfirm")}
        destructive
        onConfirm={async () => {
          if (pendingPreset !== null) {
            commitPreset(pendingPreset);
            setPendingPreset(null);
          }
        }}
      />
      <ConfirmDialog
        open={blocker.status === "blocked"}
        onOpenChange={(open) => {
          if (!open) blocker.reset?.();
        }}
        title={t("common:unsavedChanges.title")}
        description={t("common:unsavedChanges.description")}
        confirmLabel={t("common:unsavedChanges.discard")}
        destructive
        onConfirm={async () => {
          blocker.proceed?.();
        }}
      />
    </div>
  );
}
