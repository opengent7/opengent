import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import {
  CheckIcon,
  ChevronDownIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  CodeIcon,
  ContainerIcon,
  CpuIcon,
  InfoIcon,
  LayersIcon,
  SearchIcon,
  ServerIcon,
  ShuffleIcon,
  XIcon,
} from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { PageHeader } from "~/components/PageHeader";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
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
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { RadioCardGroup, RadioCardItem } from "~/components/ui/radio-card-group";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { instanceClassesQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { projectImagesQuery } from "~/features/custom-images/api";
import { isHibernateColdStart } from "~/features/instances/actions";
import { instanceRuntimesQuery } from "~/features/instances/api";
import {
  evaluateCreateCompatibility,
  targetSandboxConfig,
  targetSupportsCustomImage,
} from "~/features/instances/compatibility";
import { STANDARD_IMAGE_VALUE } from "~/features/instances/constants";
import { formatResources } from "~/features/instances/format";
import {
  buildCreateInstanceSnippets,
  generateWorkspaceName,
} from "~/features/instances/nameGenerator";
import { invalidateInstanceViews } from "~/features/instances/useInstanceAction";
import { sandboxDriversQuery, targetsQuery } from "~/features/machines/api";
import { sandboxDriverDisplayName } from "~/features/machines/sandboxCapabilities";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

export { STANDARD_IMAGE_VALUE };

const DEFAULT_VALUE = "__default__";
const TEMPLATE_PREVIEW_LIMIT = 6;
const TEMPLATE_BATCH_SIZE = 24;

type CreateInstanceBaseProps = {
  tenant: string;
  tenantId?: string;
  fixedProject?: string;
  initialProject?: string;
  initialTemplate?: string;
};

type CreateInstanceDialogProps = CreateInstanceBaseProps & {
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

type CreateInstanceWorkspaceProps = CreateInstanceBaseProps & {
  onCancel: () => void;
};

export function CreateInstanceDialog(props: CreateInstanceDialogProps) {
  return (
    <CreateInstanceForm
      key={JSON.stringify([
        "dialog",
        props.tenant,
        props.tenantId,
        props.fixedProject,
        props.initialProject,
        props.initialTemplate,
      ])}
      mode="dialog"
      {...props}
    />
  );
}

export function CreateInstanceWorkspace(props: CreateInstanceWorkspaceProps) {
  return (
    <CreateInstanceForm
      key={JSON.stringify([
        "page",
        props.tenant,
        props.tenantId,
        props.fixedProject,
        props.initialProject,
        props.initialTemplate,
      ])}
      mode="page"
      open
      onOpenChange={(next) => {
        if (!next) props.onCancel();
      }}
      {...props}
    />
  );
}

function DependencyStatus({
  query,
  label,
  empty,
}: {
  query: { isPending: boolean; isError: boolean; error: unknown; refetch: () => Promise<unknown> };
  label: string;
  empty: boolean;
}) {
  const { t } = useTranslation(["instances", "common"]);
  if (query.isPending)
    return (
      <FieldDescription role="status">
        {label} {t("common:status.loading")}
      </FieldDescription>
    );
  if (query.isError) {
    const denied =
      isApiError(query.error, "PERMISSION_DENIED") ||
      (isApiError(query.error) && query.error.status === 403);
    return (
      <ErrorAlert
        error={query.error}
        title={label}
        onRetry={denied ? undefined : () => void query.refetch()}
      />
    );
  }
  return empty ? (
    <FieldDescription>{t("instances:create.emptyDependency", { label })}</FieldDescription>
  ) : null;
}

function SelectionUnavailableAlert({
  resetLabel,
  onReset,
}: {
  resetLabel: string;
  onReset: () => void;
}) {
  const { t } = useTranslation("instances");
  return (
    <div role="alert" className="flex flex-col items-start gap-2">
      <FieldError>{t("create.selectionUnavailable")}</FieldError>
      <Button type="button" size="sm" variant="outline" onClick={onReset}>
        {resetLabel}
      </Button>
    </div>
  );
}

function StepNumber({ step }: { step: number }) {
  return (
    <span
      aria-hidden="true"
      className="inline-flex size-6 shrink-0 items-center justify-center rounded-full border bg-muted text-xs font-medium text-foreground tabular-nums"
    >
      {step}
    </span>
  );
}

type FormProps = CreateInstanceBaseProps & {
  mode: "dialog" | "page";
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

function CreateInstanceForm({
  mode,
  tenant,
  tenantId = tenant,
  fixedProject,
  initialProject,
  initialTemplate,
  open,
  onOpenChange,
}: FormProps) {
  const { t, i18n } = useTranslation(["instances", "machines", "common"]);
  const queryClient = useQueryClient();
  const navigate = useNavigate();

  const [name, setName] = useState(() => (mode === "page" ? generateWorkspaceName() : ""));
  const [selectedProject, setSelectedProject] = useState(fixedProject ?? initialProject ?? "");
  const [instanceClass, setInstanceClass] = useState(DEFAULT_VALUE);
  const [targetId, setTargetId] = useState(DEFAULT_VALUE);
  const [allowTargetFallback, setAllowTargetFallback] = useState(false);
  const [imageChoice, setImageChoice] = useState(initialTemplate || DEFAULT_VALUE);
  const [templateSearch, setTemplateSearch] = useState("");
  const deferredTemplateSearch = useDeferredValue(templateSearch);
  const [extraTemplates, setExtraTemplates] = useState(0);
  const [prevTemplateScopeKey, setPrevTemplateScopeKey] = useState("");
  const [apiOpen, setApiOpen] = useState(false);
  const [snippetTab, setSnippetTab] = useState<"curl" | "ogctl">("curl");

  const projects = useQuery({ ...tenantProjectsQuery(tenant), enabled: open, retry: false });
  const activeProjects = (projects.data ?? []).filter((p) => p.status === "active");
  const firstProject = activeProjects[0]?.id;
  if (open && !selectedProject && firstProject) setSelectedProject(firstProject);
  const projectAvailable =
    projects.isSuccess && activeProjects.some((p) => p.id === selectedProject);
  const projectId = projectAvailable ? selectedProject : "";
  const activeProject = activeProjects.find((p) => p.id === projectId);

  const classes = useQuery({
    ...instanceClassesQuery(tenant, projectId || undefined),
    enabled: open && Boolean(projectId),
    retry: false,
  });
  const targets = useQuery({
    ...targetsQuery(tenant, projectId || undefined),
    enabled: open && Boolean(projectId),
    retry: false,
  });
  const drivers = useQuery({
    ...sandboxDriversQuery(tenant),
    enabled: open,
    retry: false,
  });
  const runtimes = useQuery({
    ...instanceRuntimesQuery(tenantId),
    enabled: open,
    retry: false,
  });
  const projectImages = useQuery({
    ...projectImagesQuery(tenant, projectId),
    enabled: open && Boolean(projectId),
    retry: false,
  });

  const readyTargets = (targets.data?.items ?? []).filter(
    (target) => target.status === "ready" && target.role !== "builder",
  );
  const selectedTarget =
    targetId !== DEFAULT_VALUE ? readyTargets.find((x) => x.id === targetId) : undefined;
  const selectedTargetPending = targetId !== DEFAULT_VALUE && (!projectId || targets.isPending);
  const selectedTargetUnavailable =
    targetId !== DEFAULT_VALUE &&
    Boolean(projectId) &&
    !targets.isPending &&
    (!targets.isSuccess || !selectedTarget);
  const coldStartTarget = isHibernateColdStart(
    selectedTarget ? targetSandboxConfig(selectedTarget)?.capabilities : undefined,
  );

  const publishedRuntimes = (runtimes.data?.items ?? []).filter((rt) => rt.status === "published");
  const defaultRuntime = runtimes.isSuccess
    ? publishedRuntimes.find((rt) => rt.is_default)
    : undefined;

  const availableImages = projectImages.data?.items ?? [];
  const canChooseImage = projectImages.data?.can_choose ?? false;
  const canChooseStandard = projectImages.data?.can_choose_standard ?? true;
  const showImagePicker = canChooseImage && (availableImages.length > 0 || canChooseStandard);
  const defaultImageIsCustom = Boolean(projectImages.data?.effective_default?.custom_image_id);
  const defaultClass = classes.data?.items.find((item) => item.default);
  const selectedClass =
    instanceClass !== DEFAULT_VALUE
      ? classes.data?.items.find((item) => item.key === instanceClass)
      : undefined;
  const selectedClassPending = instanceClass !== DEFAULT_VALUE && (!projectId || classes.isPending);
  const selectedClassUnavailable =
    instanceClass !== DEFAULT_VALUE &&
    Boolean(projectId) &&
    !classes.isPending &&
    (!classes.isSuccess || !selectedClass);
  const selectedImagePending =
    imageChoice !== DEFAULT_VALUE && (!projectId || projectImages.isPending);
  const selectedImageUnavailable =
    imageChoice !== DEFAULT_VALUE &&
    Boolean(projectId) &&
    !projectImages.isPending &&
    (!projectImages.isSuccess ||
      !canChooseImage ||
      (imageChoice === STANDARD_IMAGE_VALUE
        ? !canChooseStandard
        : !availableImages.some((image) => image.id === imageChoice)));

  const compatibilityUnverified =
    Boolean(selectedTarget) &&
    ((!targetSupportsCustomImage(selectedTarget!) &&
      imageChoice === DEFAULT_VALUE &&
      !projectImages.isSuccess) ||
      (instanceClass === DEFAULT_VALUE && !classes.isSuccess));

  const compatibility = evaluateCreateCompatibility({
    selectedClass,
    defaultClass,
    selectedTarget,
    imageChoice,
    defaultValue: DEFAULT_VALUE,
    standardValue: STANDARD_IMAGE_VALUE,
    defaultImageIsCustom,
  });

  const targetImageCompatVerified = (target: components["schemas"]["Target"]) =>
    targetSupportsCustomImage(target) || imageChoice !== DEFAULT_VALUE || projectImages.isSuccess;
  const eligibleSandboxTargets = targets.isSuccess
    ? readyTargets.filter(
        (target) =>
          target.type === "sandbox" &&
          classes.isSuccess &&
          targetImageCompatVerified(target) &&
          compatibility.targetSupportsImage(target) &&
          compatibility.targetAllowedByClass(target),
      )
    : [];
  const allowTargetFallbackApplicable =
    !compatibilityUnverified &&
    !selectedClassUnavailable &&
    !selectedImageUnavailable &&
    (targetId === DEFAULT_VALUE
      ? eligibleSandboxTargets.length > 0
      : Boolean(selectedTarget && eligibleSandboxTargets.some((t) => t.id === selectedTarget.id)));
  if (allowTargetFallback && !allowTargetFallbackApplicable) {
    setAllowTargetFallback(false);
  }
  const effectiveAllowTargetFallback = allowTargetFallback && allowTargetFallbackApplicable;

  const isFallbackStillEligible = (next: {
    nextTargetId?: string;
    nextClassKey?: string;
    nextImageChoice?: string;
  }): boolean => {
    const resolvedTargetId = next.nextTargetId ?? targetId;
    const resolvedClassKey = next.nextClassKey ?? instanceClass;
    const resolvedImageChoice = next.nextImageChoice ?? imageChoice;
    const resolvedTarget =
      resolvedTargetId !== DEFAULT_VALUE
        ? readyTargets.find((x) => x.id === resolvedTargetId)
        : undefined;
    if (
      resolvedTargetId !== DEFAULT_VALUE &&
      (!resolvedTarget || resolvedTarget.type !== "sandbox")
    ) {
      return false;
    }
    const resolvedClass =
      resolvedClassKey !== DEFAULT_VALUE
        ? classes.data?.items.find((item) => item.key === resolvedClassKey)
        : undefined;
    if (resolvedClassKey !== DEFAULT_VALUE && !resolvedClass) {
      return false;
    }
    const nextCompat = evaluateCreateCompatibility({
      selectedClass: resolvedClass,
      defaultClass,
      selectedTarget: resolvedTarget,
      imageChoice: resolvedImageChoice,
      defaultValue: DEFAULT_VALUE,
      standardValue: STANDARD_IMAGE_VALUE,
      defaultImageIsCustom,
    });
    const candidates = resolvedTarget ? [resolvedTarget] : readyTargets;
    return candidates.some(
      (target) =>
        target.type === "sandbox" &&
        classes.isSuccess &&
        (targetSupportsCustomImage(target) ||
          resolvedImageChoice !== DEFAULT_VALUE ||
          projectImages.isSuccess) &&
        nextCompat.targetSupportsImage(target) &&
        nextCompat.targetAllowedByClass(target),
    );
  };

  const handleTargetChange = (nextTargetId: string) => {
    setTargetId(nextTargetId);
    if (!isFallbackStillEligible({ nextTargetId })) setAllowTargetFallback(false);
  };

  const handleClassChange = (nextClassKey: string) => {
    setInstanceClass(nextClassKey);
    if (!isFallbackStillEligible({ nextClassKey })) setAllowTargetFallback(false);
  };

  const handleImageChange = (nextImageChoice: string) => {
    setImageChoice(nextImageChoice);
    if (!isFallbackStillEligible({ nextImageChoice })) setAllowTargetFallback(false);
  };

  const trimmedName = name.trim();
  const nameValid = trimmedName.length >= 1 && trimmedName.length <= 100;

  const requestBody: components["schemas"]["CreateInstanceRequest"] = {
    name: trimmedName || "my-workspace",
    project_id: projectId || "<PROJECT_ID>",
    ...(instanceClass !== DEFAULT_VALUE ? { instance_class: instanceClass } : {}),
    ...(targetId !== DEFAULT_VALUE ? { target_id: targetId } : {}),
    ...(effectiveAllowTargetFallback ? { allow_target_fallback: true } : {}),
    ...(imageChoice === STANDARD_IMAGE_VALUE
      ? { use_standard_image: true }
      : imageChoice !== DEFAULT_VALUE
        ? { custom_image_id: imageChoice }
        : {}),
  };

  const create = useApiMutation({
    mutationFn: () => {
      const body: components["schemas"]["CreateInstanceRequest"] = {
        name: trimmedName,
        project_id: projectId,
        ...(instanceClass !== DEFAULT_VALUE ? { instance_class: instanceClass } : {}),
        ...(targetId !== DEFAULT_VALUE ? { target_id: targetId } : {}),
        ...(effectiveAllowTargetFallback ? { allow_target_fallback: true } : {}),
        ...(imageChoice === STANDARD_IMAGE_VALUE
          ? { use_standard_image: true }
          : imageChoice !== DEFAULT_VALUE
            ? { custom_image_id: imageChoice }
            : {}),
      };
      return api.instances.create({
        headers: {
          "X-OpenGent-Tenant": tenant,
          "Idempotency-Key": crypto.randomUUID(),
        },
        body,
      });
    },
    success: (res) => t("instances:create.created", { name: res.instance.name }),
    toastError: false,
    onSuccess: async (res) => {
      await invalidateInstanceViews(queryClient, tenant);
      setName(mode === "page" ? generateWorkspaceName() : "");
      setInstanceClass(DEFAULT_VALUE);
      setTargetId(DEFAULT_VALUE);
      setAllowTargetFallback(false);
      setImageChoice(DEFAULT_VALUE);
      onOpenChange(false);
      void navigate({
        to: "/t/$tenantSlug/instances/$instanceId",
        params: { tenantSlug: tenant, instanceId: res.instance.id },
      });
    },
  });

  const handleOpenChange = (next: boolean) => {
    if (!next && !create.isPending) {
      create.reset();
      onOpenChange(false);
    } else if (next) {
      onOpenChange(true);
    }
  };

  const targetTypeLabel = (target: components["schemas"]["Target"]) => {
    const sb = targetSandboxConfig(target);
    if (target.type === "sandbox" && sb) {
      const driverName = sandboxDriverDisplayName(sb.driver, drivers.data?.items, (key) =>
        i18n.exists(`machines:sandbox.drivers.${key}`)
          ? t(`machines:sandbox.drivers.${key}` as never)
          : undefined,
      );
      return t("instances:create.targetSandboxOption", { name: target.name, driver: driverName });
    }
    const typeLabel = i18n.exists(`machines:types.${target.type}`)
      ? t(`machines:types.${target.type}` as never)
      : target.type;
    return t("instances:create.targetOption", { name: target.name, type: typeLabel });
  };

  const targetMetaLabel = (target: components["schemas"]["Target"]) => {
    const sb = targetSandboxConfig(target);
    if (target.type === "sandbox" && sb) {
      return sandboxDriverDisplayName(sb.driver, drivers.data?.items, (key) =>
        i18n.exists(`machines:sandbox.drivers.${key}`)
          ? t(`machines:sandbox.drivers.${key}` as never)
          : undefined,
      );
    }
    return i18n.exists(`machines:types.${target.type}`)
      ? t(`machines:types.${target.type}` as never)
      : target.type;
  };

  const canSubmit =
    nameValid &&
    Boolean(projectId) &&
    !selectedTargetPending &&
    !selectedTargetUnavailable &&
    !selectedClassPending &&
    !selectedClassUnavailable &&
    !selectedImagePending &&
    !selectedImageUnavailable &&
    !compatibilityUnverified &&
    compatibility.compatible &&
    !create.isPending;

  const canFallbackToStandardImage = canChooseImage && canChooseStandard;
  const canFallbackToDefaultImage = imageChoice !== DEFAULT_VALUE && !defaultImageIsCustom;

  const compatibilityAlerts =
    compatibility.incompatibilities.length > 0 ? (
      <div className="flex flex-col gap-2">
        {compatibility.incompatibilities.includes("target_custom_image_unsupported") ? (
          <div role="alert" className="flex flex-col items-start gap-2 rounded-md border p-3">
            <FieldError>{t("instances:create.targetCustomImageUnsupported")}</FieldError>
            <div className="flex flex-wrap gap-2">
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={() => handleTargetChange(DEFAULT_VALUE)}
              >
                {t("instances:create.targetAuto")}
              </Button>
              {canFallbackToStandardImage ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => handleImageChange(STANDARD_IMAGE_VALUE)}
                >
                  {t("instances:create.imageStandard")}
                </Button>
              ) : null}
              {canFallbackToDefaultImage ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => handleImageChange(DEFAULT_VALUE)}
                >
                  {t("instances:create.imageDefault")}
                </Button>
              ) : null}
            </div>
          </div>
        ) : null}
        {compatibility.incompatibilities.includes("class_target_type_mismatch") ? (
          <div role="alert" className="flex flex-col items-start gap-2 rounded-md border p-3">
            <FieldError>{t("instances:create.classTargetTypeMismatch")}</FieldError>
            <div className="flex flex-wrap gap-2">
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={() => handleTargetChange(DEFAULT_VALUE)}
              >
                {t("instances:create.targetAuto")}
              </Button>
              {instanceClass !== DEFAULT_VALUE && compatibility.defaultClassAllowedByTarget ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => handleClassChange(DEFAULT_VALUE)}
                >
                  {t("instances:create.classDefault")}
                </Button>
              ) : null}
            </div>
          </div>
        ) : null}
      </div>
    ) : null;

  const selectedTemplateLabel =
    imageChoice === DEFAULT_VALUE
      ? t("instances:create.imageDefault")
      : imageChoice === STANDARD_IMAGE_VALUE
        ? t("instances:create.imageStandard")
        : (availableImages.find((img) => img.id === imageChoice)?.name ?? imageChoice);

  const selectedClassLabel = selectedClass
    ? selectedClass.name
    : t("instances:create.classDefault");

  const selectedTargetLabel = selectedTarget
    ? targetTypeLabel(selectedTarget)
    : t("instances:create.targetAuto");

  if (mode === "dialog") {
    const classOptions = [
      {
        value: DEFAULT_VALUE,
        label: t("instances:create.classDefault"),
        disabled: !compatibility.defaultClassAllowedByTarget && instanceClass !== DEFAULT_VALUE,
      },
      ...(classes.data?.items ?? []).map((cls) => ({
        value: cls.key,
        label: `${cls.name} (${cls.key}, ${formatResources({
          cpu_millis: cls.cpu_millis,
          memory_bytes: cls.memory_bytes,
          disk_bytes: cls.disk_bytes,
        })})`,
        disabled: !compatibility.classAllowedByTarget(cls) && instanceClass !== cls.key,
      })),
    ];

    const targetOptions = [
      { value: DEFAULT_VALUE, label: t("instances:create.targetAuto") },
      ...readyTargets.map((target) => ({
        value: target.id,
        label: targetTypeLabel(target),
        disabled:
          (!compatibility.targetSupportsImage(target) ||
            !compatibility.targetAllowedByClass(target)) &&
          targetId !== target.id,
      })),
    ];

    const imageOptions = [
      {
        value: DEFAULT_VALUE,
        label: t("instances:create.imageDefault"),
        disabled:
          !compatibility.imageChoiceAllowedByTarget(DEFAULT_VALUE) && imageChoice !== DEFAULT_VALUE,
      },
      ...(canChooseStandard
        ? [{ value: STANDARD_IMAGE_VALUE, label: t("instances:create.imageStandard") }]
        : []),
      ...availableImages.map((img) => ({
        value: img.id,
        label: `${img.name} (${img.key})`,
        disabled: !compatibility.imageChoiceAllowedByTarget(img.id) && imageChoice !== img.id,
      })),
    ];

    return (
      <Dialog open={open} onOpenChange={handleOpenChange}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{t("instances:create.title")}</DialogTitle>
            <DialogDescription>{t("instances:create.description")}</DialogDescription>
          </DialogHeader>
          <form
            onSubmit={(e) => {
              e.preventDefault();
              if (canSubmit) create.mutate();
            }}
          >
            <FieldGroup>
              {create.error ? <ErrorAlert error={create.error} /> : null}
              <Field data-invalid={name.length > 0 && !nameValid}>
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="create-instance-name">
                    {t("instances:fields.name")}
                  </FieldLabel>
                  <HelpTip content={t("instances:create.nameHelp")} />
                </div>
                <div className="flex items-center gap-2">
                  <Input
                    id="create-instance-name"
                    autoFocus
                    maxLength={100}
                    placeholder={t("instances:create.namePlaceholder")}
                    disabled={create.isPending}
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                  />
                  <Button
                    type="button"
                    variant="outline"
                    size="icon"
                    aria-label={t("instances:create.shuffleName")}
                    title={t("instances:create.shuffleName")}
                    disabled={create.isPending}
                    onClick={() => setName(generateWorkspaceName())}
                  >
                    <ShuffleIcon className="size-4" />
                  </Button>
                </div>
                {name.length > 0 && !nameValid ? (
                  <FieldError>{t("instances:actions.rename.nameInvalid")}</FieldError>
                ) : null}
              </Field>
              {fixedProject && projectAvailable ? null : (
                <Field>
                  <FieldLabel>{t("instances:fields.project")}</FieldLabel>
                  <DependencyStatus
                    label={t("instances:fields.project")}
                    query={projects}
                    empty={false}
                  />
                  {projects.isSuccess && selectedProject && !projectAvailable ? (
                    <FieldError>{t("instances:create.selectionUnavailable")}</FieldError>
                  ) : null}
                  {projects.isSuccess && activeProjects.length === 0 ? (
                    <FieldDescription>{t("instances:create.noProjects")}</FieldDescription>
                  ) : (
                    <OptionSelect
                      label={t("instances:fields.project")}
                      placeholder={t("instances:create.projectPlaceholder")}
                      value={projectId || undefined}
                      disabled={
                        create.isPending ||
                        !!fixedProject ||
                        !projects.isSuccess ||
                        activeProjects.length === 0
                      }
                      options={activeProjects.map((p) => ({ value: p.id, label: p.name }))}
                      onChange={(nextProject) => {
                        setSelectedProject(nextProject);
                        setInstanceClass(DEFAULT_VALUE);
                        setTargetId(DEFAULT_VALUE);
                        setAllowTargetFallback(false);
                        setImageChoice(DEFAULT_VALUE);
                      }}
                    />
                  )}
                </Field>
              )}
              <Field>
                <FieldLabel>{t("instances:create.classLabel")}</FieldLabel>
                {projectId ? (
                  <DependencyStatus
                    query={classes}
                    label={t("instances:create.classLabel")}
                    empty={!classes.data?.items.length}
                  />
                ) : null}
                {classes.isSuccess ? (
                  <OptionSelect
                    label={t("instances:create.classLabel")}
                    value={instanceClass}
                    disabled={create.isPending || !projectId || !classes.isSuccess}
                    options={classOptions}
                    onChange={handleClassChange}
                  />
                ) : null}
                {projectId && !selectedClassUnavailable && !classes.isSuccess ? (
                  <FieldDescription>{t("instances:create.classDefault")}</FieldDescription>
                ) : null}
                {selectedClassUnavailable ? (
                  <SelectionUnavailableAlert
                    resetLabel={t("instances:create.classDefault")}
                    onReset={() => handleClassChange(DEFAULT_VALUE)}
                  />
                ) : null}
              </Field>
              <Field>
                <FieldLabel>{t("instances:create.targetLabel")}</FieldLabel>
                {projectId ? (
                  <DependencyStatus
                    query={targets}
                    label={t("instances:create.targetLabel")}
                    empty={!readyTargets.length}
                  />
                ) : null}
                {targets.isSuccess ? (
                  <OptionSelect
                    label={t("instances:create.targetLabel")}
                    value={targetId}
                    disabled={create.isPending || !projectId || !targets.isSuccess}
                    options={targetOptions}
                    onChange={handleTargetChange}
                  />
                ) : null}
                {projectId && !selectedTargetUnavailable && !targets.isSuccess ? (
                  <FieldDescription>{t("instances:create.targetAuto")}</FieldDescription>
                ) : null}
                {selectedTargetUnavailable ? (
                  <SelectionUnavailableAlert
                    resetLabel={t("instances:create.targetAuto")}
                    onReset={() => handleTargetChange(DEFAULT_VALUE)}
                  />
                ) : null}
                <DependencyStatus
                  label={t("machines:sandbox.driver")}
                  query={drivers}
                  empty={!drivers.data?.items.length}
                />
                {coldStartTarget ? (
                  <Alert>
                    <InfoIcon />
                    <AlertDescription>
                      {t("instances:create.coldStartTargetNotice")}
                    </AlertDescription>
                  </Alert>
                ) : null}
              </Field>
              {allowTargetFallbackApplicable ? (
                <Field orientation="horizontal">
                  <Switch
                    id="create-instance-allow-target-fallback"
                    checked={allowTargetFallback}
                    disabled={create.isPending}
                    onCheckedChange={setAllowTargetFallback}
                  />
                  <div className="flex flex-col gap-0.5">
                    <div className="flex items-center gap-1.5">
                      <FieldLabel htmlFor="create-instance-allow-target-fallback">
                        {t("instances:create.allowTargetFallbackLabel")}
                      </FieldLabel>
                      <HelpTip content={t("instances:create.allowTargetFallbackHelp")} />
                    </div>
                  </div>
                </Field>
              ) : null}
              <Field>
                <FieldLabel>{t("instances:create.runtimeLabel")}</FieldLabel>
                {projectId ? (
                  <DependencyStatus
                    query={projectImages}
                    label={t("instances:create.runtimeLabel")}
                    empty={!showImagePicker}
                  />
                ) : null}
                {showImagePicker && projectImages.isSuccess ? (
                  <OptionSelect
                    label={t("instances:create.runtimeLabel")}
                    value={imageChoice}
                    disabled={create.isPending || !projectId || !projectImages.isSuccess}
                    options={imageOptions}
                    onChange={handleImageChange}
                  />
                ) : null}
                {projectId &&
                !selectedImageUnavailable &&
                (!showImagePicker || !projectImages.isSuccess) ? (
                  <FieldDescription>{t("instances:create.imageDefault")}</FieldDescription>
                ) : null}
                {selectedImageUnavailable ? (
                  <SelectionUnavailableAlert
                    resetLabel={t("instances:create.imageDefault")}
                    onReset={() => handleImageChange(DEFAULT_VALUE)}
                  />
                ) : null}
                <DependencyStatus
                  label={t("instances:fields.runtime")}
                  query={runtimes}
                  empty={!defaultRuntime}
                />
                {defaultRuntime ? (
                  <FieldDescription>
                    {t("instances:create.defaultRuntimeHint", { version: defaultRuntime.version })}
                  </FieldDescription>
                ) : null}
              </Field>
              {compatibilityAlerts}
              <DialogFooter>
                <Button
                  type="button"
                  variant="outline"
                  disabled={create.isPending}
                  onClick={() => handleOpenChange(false)}
                >
                  {t("common:actions.cancel")}
                </Button>
                <Button type="submit" disabled={!canSubmit}>
                  {create.isPending ? <Spinner data-icon="inline-start" /> : null}
                  {t("instances:create.submit")}
                </Button>
              </DialogFooter>
            </FieldGroup>
          </form>
        </DialogContent>
      </Dialog>
    );
  }

  type TemplateCardOption = {
    value: string;
    title: string;
    subtitle: string;
    kind: "default" | "standard" | "custom";
  };

  const allTemplateCards: TemplateCardOption[] = [
    {
      value: DEFAULT_VALUE,
      title: t("instances:create.imageDefault"),
      subtitle: t("instances:create.templateDefaultDesc"),
      kind: "default",
    },
    ...(canChooseStandard
      ? [
          {
            value: STANDARD_IMAGE_VALUE,
            title: t("instances:create.imageStandard"),
            subtitle: t("instances:create.templateStandardDesc"),
            kind: "standard" as const,
          },
        ]
      : []),
    ...availableImages.map((img) => ({
      value: img.id,
      title: img.name,
      subtitle: img.key,
      kind: "custom" as const,
    })),
  ];

  const normalizedQuery = deferredTemplateSearch.trim().toLowerCase();
  const urgentTemplateQuery = templateSearch.trim().toLowerCase();
  const filteredTemplateCards = normalizedQuery
    ? allTemplateCards.filter(
        (card) =>
          card.title.toLowerCase().includes(normalizedQuery) ||
          card.subtitle.toLowerCase().includes(normalizedQuery),
      )
    : allTemplateCards;
  const templateScopeKey = `${projectId}\0${urgentTemplateQuery}`;
  if (prevTemplateScopeKey !== templateScopeKey) {
    setPrevTemplateScopeKey(templateScopeKey);
    if (extraTemplates !== 0) {
      setExtraTemplates(0);
    }
  }
  const baseTemplateLimit = normalizedQuery ? TEMPLATE_BATCH_SIZE : TEMPLATE_PREVIEW_LIMIT;
  const effectiveExtraTemplates = prevTemplateScopeKey === templateScopeKey ? extraTemplates : 0;
  const templateCap = baseTemplateLimit + effectiveExtraTemplates;
  const slicedTemplateCards = filteredTemplateCards.slice(0, templateCap);
  const selectedTemplateCard =
    imageChoice && !slicedTemplateCards.some((card) => card.value === imageChoice)
      ? filteredTemplateCards.find((card) => card.value === imageChoice)
      : undefined;
  const cappedTemplateCards = selectedTemplateCard
    ? [...slicedTemplateCards, selectedTemplateCard]
    : slicedTemplateCards;
  const hiddenTemplateCount = filteredTemplateCards.length - cappedTemplateCards.length;

  const snippets = buildCreateInstanceSnippets({ tenant, body: requestBody });
  const activeSnippet = snippetTab === "curl" ? snippets.curl : snippets.ogctl;

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="-ml-2 w-fit text-muted-foreground hover:text-foreground"
          onClick={() => handleOpenChange(false)}
        >
          <ChevronLeftIcon data-icon="inline-start" />
          {t("instances:create.backToList")}
        </Button>
        <PageHeader title={t("instances:create.title")} />
      </div>

      <form
        noValidate
        className="grid gap-6 xl:grid-cols-[minmax(0,1fr)_22rem]"
        onSubmit={(e) => {
          e.preventDefault();
          if (canSubmit) create.mutate();
        }}
      >
        <div className="flex min-w-0 flex-col gap-6">
          {create.error ? <ErrorAlert error={create.error} /> : null}

          <Card>
            <CardContent className="pt-5">
              <Field data-invalid={name.length > 0 && !nameValid}>
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="create-instance-name">
                    {t("instances:fields.name")}
                  </FieldLabel>
                  <HelpTip content={t("instances:create.nameHelp")} />
                </div>
                <div className="flex items-center gap-2">
                  <Input
                    id="create-instance-name"
                    maxLength={100}
                    placeholder={t("instances:create.namePlaceholder")}
                    disabled={create.isPending}
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                  />
                  <Button
                    type="button"
                    variant="outline"
                    size="icon"
                    aria-label={t("instances:create.shuffleName")}
                    title={t("instances:create.shuffleName")}
                    disabled={create.isPending}
                    onClick={() => setName(generateWorkspaceName())}
                  >
                    <ShuffleIcon className="size-4" />
                  </Button>
                </div>
                {name.length > 0 && !nameValid ? (
                  <FieldError>{t("instances:actions.rename.nameInvalid")}</FieldError>
                ) : null}
              </Field>
            </CardContent>
          </Card>

          <Card>
            <CardHeader className="gap-1">
              <div className="flex items-center gap-2.5">
                <StepNumber step={1} />
                <CardTitle>{t("instances:create.stepTemplateTitle")}</CardTitle>
              </div>
              <FieldDescription>{t("instances:create.stepTemplateDescription")}</FieldDescription>
            </CardHeader>
            <CardContent className="flex flex-col gap-4">
              {projectId ? (
                <DependencyStatus
                  query={projectImages}
                  label={t("instances:create.runtimeLabel")}
                  empty={false}
                />
              ) : null}
              {showImagePicker && projectImages.isSuccess ? (
                <>
                  {allTemplateCards.length > 4 || Boolean(templateSearch) ? (
                    <InputGroup className="max-w-sm">
                      <InputGroupInput
                        placeholder={t("instances:create.searchTemplates")}
                        aria-label={t("instances:create.searchTemplates")}
                        value={templateSearch}
                        onChange={(e) => setTemplateSearch(e.target.value)}
                      />
                      <InputGroupAddon>
                        <SearchIcon />
                      </InputGroupAddon>
                      {templateSearch ? (
                        <InputGroupAddon align="inline-end">
                          <InputGroupButton
                            size="icon-xs"
                            aria-label={t("common:actions.clear")}
                            onClick={() => setTemplateSearch("")}
                          >
                            <XIcon />
                          </InputGroupButton>
                        </InputGroupAddon>
                      ) : null}
                    </InputGroup>
                  ) : null}
                  {cappedTemplateCards.length === 0 ? (
                    <div className="flex items-center justify-between gap-3 rounded-lg border border-dashed p-4">
                      <FieldDescription>
                        {t("instances:create.emptyDependency", {
                          label: t("instances:create.runtimeLabel"),
                        })}
                      </FieldDescription>
                      {templateSearch ? (
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          onClick={() => setTemplateSearch("")}
                        >
                          {t("common:actions.clear")}
                        </Button>
                      ) : null}
                    </div>
                  ) : (
                    <RadioCardGroup
                      aria-label={t("instances:create.runtimeLabel")}
                      value={imageChoice}
                      disabled={create.isPending}
                      onValueChange={handleImageChange}
                      className="sm:grid-cols-2 lg:grid-cols-3"
                    >
                      {cappedTemplateCards.map((card) => {
                        const selected = imageChoice === card.value;
                        const incompatible = !compatibility.imageChoiceAllowedByTarget(card.value);
                        return (
                          <RadioCardItem
                            key={card.value}
                            value={card.value}
                            disabled={create.isPending || (incompatible && !selected)}
                          >
                            <div className="flex w-full items-center gap-2">
                              {card.kind === "custom" ? (
                                <ContainerIcon className="size-4 shrink-0 text-muted-foreground" />
                              ) : (
                                <LayersIcon className="size-4 shrink-0 text-muted-foreground" />
                              )}
                              <span className="min-w-0 flex-1 truncate text-sm font-medium">
                                {card.title}
                              </span>
                              {selected ? (
                                <CheckIcon className="size-4 shrink-0 text-foreground" />
                              ) : null}
                            </div>
                            <span className="line-clamp-2 w-full text-xs text-muted-foreground">
                              {incompatible
                                ? t("instances:create.templateIncompatibleTarget")
                                : card.subtitle}
                            </span>
                          </RadioCardItem>
                        );
                      })}
                    </RadioCardGroup>
                  )}
                  {hiddenTemplateCount > 0 || effectiveExtraTemplates > 0 ? (
                    <div className="flex flex-wrap items-center gap-2">
                      {hiddenTemplateCount > 0 ? (
                        <Button
                          type="button"
                          variant="ghost"
                          size="sm"
                          className="w-fit text-muted-foreground"
                          onClick={() => setExtraTemplates((prev) => prev + TEMPLATE_BATCH_SIZE)}
                        >
                          {t("common:actions.showMore")}
                        </Button>
                      ) : null}
                      {effectiveExtraTemplates > 0 ? (
                        <Button
                          type="button"
                          variant="ghost"
                          size="sm"
                          className="w-fit text-muted-foreground"
                          onClick={() => setExtraTemplates(0)}
                        >
                          {t("instances:create.showFewerTemplates")}
                        </Button>
                      ) : null}
                      <span className="text-xs text-muted-foreground tabular-nums">
                        {t("common:table.showingOf", {
                          shown: cappedTemplateCards.length,
                          total: filteredTemplateCards.length,
                        })}
                      </span>
                    </div>
                  ) : null}
                </>
              ) : (
                <FieldDescription>{t("instances:create.imageDefault")}</FieldDescription>
              )}
              {selectedImageUnavailable ? (
                <SelectionUnavailableAlert
                  resetLabel={t("instances:create.imageDefault")}
                  onReset={() => handleImageChange(DEFAULT_VALUE)}
                />
              ) : null}
              <DependencyStatus
                label={t("instances:fields.runtime")}
                query={runtimes}
                empty={!defaultRuntime}
              />
              {defaultRuntime ? (
                <FieldDescription>
                  {t("instances:create.defaultRuntimeHint", { version: defaultRuntime.version })}
                </FieldDescription>
              ) : null}
            </CardContent>
          </Card>

          <Card>
            <CardHeader className="gap-1">
              <div className="flex items-center gap-2.5">
                <StepNumber step={2} />
                <CardTitle>{t("instances:create.stepSizeTitle")}</CardTitle>
              </div>
              <FieldDescription>{t("instances:create.stepSizeDescription")}</FieldDescription>
            </CardHeader>
            <CardContent className="flex flex-col gap-3">
              {projectId ? (
                <DependencyStatus
                  query={classes}
                  label={t("instances:create.classLabel")}
                  empty={!classes.data?.items.length}
                />
              ) : null}
              {classes.isSuccess ? (
                <RadioCardGroup
                  aria-label={t("instances:create.classLabel")}
                  value={instanceClass}
                  disabled={create.isPending || !projectId}
                  onValueChange={handleClassChange}
                  className="sm:grid-cols-2 lg:grid-cols-3"
                >
                  <RadioCardItem
                    value={DEFAULT_VALUE}
                    disabled={
                      create.isPending ||
                      !projectId ||
                      (!compatibility.defaultClassAllowedByTarget &&
                        instanceClass !== DEFAULT_VALUE)
                    }
                  >
                    <div className="flex w-full items-center gap-2">
                      <CpuIcon className="size-4 shrink-0 text-muted-foreground" />
                      <span className="min-w-0 flex-1 truncate text-sm font-medium">
                        {t("instances:create.classDefault")}
                      </span>
                      {instanceClass === DEFAULT_VALUE ? (
                        <CheckIcon className="size-4 shrink-0 text-foreground" />
                      ) : null}
                    </div>
                    <span className="text-xs text-muted-foreground">
                      {!compatibility.defaultClassAllowedByTarget
                        ? t("instances:create.classIncompatibleTarget")
                        : t("instances:create.classDefaultDesc")}
                    </span>
                  </RadioCardItem>
                  {(classes.data?.items ?? []).map((cls) => {
                    const selected = instanceClass === cls.key;
                    const incompatible = !compatibility.classAllowedByTarget(cls);
                    const resText = formatResources({
                      cpu_millis: cls.cpu_millis,
                      memory_bytes: cls.memory_bytes,
                      disk_bytes: cls.disk_bytes,
                    });
                    return (
                      <RadioCardItem
                        key={cls.key}
                        value={cls.key}
                        disabled={create.isPending || !projectId || (incompatible && !selected)}
                      >
                        <div className="flex w-full items-center gap-2">
                          <span className="min-w-0 flex-1 truncate text-sm font-medium">
                            {cls.name}
                          </span>
                          {cls.sandbox_level && cls.sandbox_level !== "standard" ? (
                            <Badge variant="outline">{cls.sandbox_level}</Badge>
                          ) : null}
                          {selected ? (
                            <CheckIcon className="size-4 shrink-0 text-foreground" />
                          ) : null}
                        </div>
                        <span className="text-xs text-muted-foreground tabular-nums">
                          {incompatible ? t("instances:create.classIncompatibleTarget") : resText}
                        </span>
                      </RadioCardItem>
                    );
                  })}
                </RadioCardGroup>
              ) : projectId && !selectedClassUnavailable ? (
                <FieldDescription>{t("instances:create.classDefault")}</FieldDescription>
              ) : null}
              {selectedClassUnavailable ? (
                <SelectionUnavailableAlert
                  resetLabel={t("instances:create.classDefault")}
                  onReset={() => handleClassChange(DEFAULT_VALUE)}
                />
              ) : null}
            </CardContent>
          </Card>

          <Card>
            <CardHeader className="gap-1">
              <div className="flex items-center gap-2.5">
                <StepNumber step={3} />
                <CardTitle>{t("instances:create.stepPlacementTitle")}</CardTitle>
              </div>
              <FieldDescription>{t("instances:create.stepPlacementDescription")}</FieldDescription>
            </CardHeader>
            <CardContent>
              <FieldGroup>
                {fixedProject && projectAvailable ? null : (
                  <Field>
                    <FieldLabel>{t("instances:fields.project")}</FieldLabel>
                    <DependencyStatus
                      label={t("instances:fields.project")}
                      query={projects}
                      empty={false}
                    />
                    {projects.isSuccess && selectedProject && !projectAvailable ? (
                      <FieldError>{t("instances:create.selectionUnavailable")}</FieldError>
                    ) : null}
                    {projects.isSuccess && activeProjects.length === 0 ? (
                      <FieldDescription>{t("instances:create.noProjects")}</FieldDescription>
                    ) : (
                      <OptionSelect
                        label={t("instances:fields.project")}
                        placeholder={t("instances:create.projectPlaceholder")}
                        value={projectId || undefined}
                        disabled={
                          create.isPending ||
                          !!fixedProject ||
                          !projects.isSuccess ||
                          activeProjects.length === 0
                        }
                        options={activeProjects.map((p) => ({ value: p.id, label: p.name }))}
                        onChange={(nextProject) => {
                          setSelectedProject(nextProject);
                          setInstanceClass(DEFAULT_VALUE);
                          setTargetId(DEFAULT_VALUE);
                          setAllowTargetFallback(false);
                          setImageChoice(DEFAULT_VALUE);
                          setTemplateSearch("");
                          setExtraTemplates(0);
                        }}
                      />
                    )}
                  </Field>
                )}

                <Field>
                  <FieldLabel>{t("instances:create.targetLabel")}</FieldLabel>
                  {projectId ? (
                    <DependencyStatus
                      query={targets}
                      label={t("instances:create.targetLabel")}
                      empty={!readyTargets.length}
                    />
                  ) : null}
                  {targets.isSuccess ? (
                    <RadioCardGroup
                      aria-label={t("instances:create.targetLabel")}
                      value={targetId}
                      disabled={create.isPending || !projectId}
                      onValueChange={handleTargetChange}
                      className="sm:grid-cols-2"
                    >
                      <RadioCardItem
                        value={DEFAULT_VALUE}
                        disabled={create.isPending || !projectId}
                        className="gap-1"
                      >
                        <div className="flex w-full items-center gap-2">
                          <ServerIcon className="size-4 shrink-0 text-muted-foreground" />
                          <span className="min-w-0 flex-1 truncate text-sm font-medium">
                            {t("instances:create.targetAuto")}
                          </span>
                          {targetId === DEFAULT_VALUE ? (
                            <CheckIcon className="size-4 shrink-0 text-foreground" />
                          ) : null}
                        </div>
                        <span className="text-xs text-muted-foreground">
                          {t("instances:create.targetAutoDesc")}
                        </span>
                      </RadioCardItem>
                      {readyTargets.map((target) => {
                        const selected = targetId === target.id;
                        const imageIncompatible = !compatibility.targetSupportsImage(target);
                        const classIncompatible = !compatibility.targetAllowedByClass(target);
                        const incompatible = imageIncompatible || classIncompatible;
                        const metaText = imageIncompatible
                          ? t("instances:create.targetIncompatibleImage")
                          : classIncompatible
                            ? t("instances:create.targetIncompatibleClass")
                            : targetMetaLabel(target);
                        return (
                          <RadioCardItem
                            key={target.id}
                            value={target.id}
                            disabled={create.isPending || !projectId || (incompatible && !selected)}
                            className="gap-1"
                          >
                            <div className="flex w-full items-center gap-2">
                              <ServerIcon className="size-4 shrink-0 text-muted-foreground" />
                              <span className="min-w-0 flex-1 truncate text-sm font-medium">
                                {target.name}
                              </span>
                              {selected ? (
                                <CheckIcon className="size-4 shrink-0 text-foreground" />
                              ) : null}
                            </div>
                            <span className="text-xs text-muted-foreground">{metaText}</span>
                          </RadioCardItem>
                        );
                      })}
                    </RadioCardGroup>
                  ) : projectId && !selectedTargetUnavailable ? (
                    <FieldDescription>{t("instances:create.targetAuto")}</FieldDescription>
                  ) : null}
                  {selectedTargetUnavailable ? (
                    <SelectionUnavailableAlert
                      resetLabel={t("instances:create.targetAuto")}
                      onReset={() => handleTargetChange(DEFAULT_VALUE)}
                    />
                  ) : null}
                  <DependencyStatus
                    label={t("machines:sandbox.driver")}
                    query={drivers}
                    empty={!drivers.data?.items.length}
                  />
                  {coldStartTarget ? (
                    <Alert>
                      <InfoIcon />
                      <AlertDescription>
                        {t("instances:create.coldStartTargetNotice")}
                      </AlertDescription>
                    </Alert>
                  ) : null}
                </Field>
                {allowTargetFallbackApplicable ? (
                  <Field orientation="horizontal">
                    <Switch
                      id="create-instance-allow-target-fallback"
                      checked={allowTargetFallback}
                      disabled={create.isPending}
                      onCheckedChange={setAllowTargetFallback}
                    />
                    <div className="flex flex-col gap-0.5">
                      <div className="flex items-center gap-1.5">
                        <FieldLabel htmlFor="create-instance-allow-target-fallback">
                          {t("instances:create.allowTargetFallbackLabel")}
                        </FieldLabel>
                        <HelpTip content={t("instances:create.allowTargetFallbackHelp")} />
                      </div>
                    </div>
                  </Field>
                ) : null}
              </FieldGroup>
            </CardContent>
          </Card>
        </div>

        <div className="flex min-w-0 flex-col gap-4 xl:sticky xl:top-20 xl:self-start">
          <Card>
            <CardHeader className="flex-row items-center justify-between gap-2">
              <CardTitle>{t("instances:create.summaryTitle")}</CardTitle>
              <span className="text-xs text-muted-foreground">
                {canSubmit
                  ? t("instances:create.summaryReady")
                  : t("instances:create.summaryIncomplete")}
              </span>
            </CardHeader>
            <CardContent className="flex flex-col gap-4">
              <dl className="flex flex-col gap-2.5 text-xs">
                <div className="flex items-start justify-between gap-3">
                  <dt className="text-muted-foreground">{t("instances:fields.name")}</dt>
                  <dd className="truncate text-right font-medium text-foreground">
                    {trimmedName || t("instances:create.notSet")}
                  </dd>
                </div>
                <div className="flex items-start justify-between gap-3">
                  <dt className="text-muted-foreground">{t("instances:fields.project")}</dt>
                  <dd className="truncate text-right text-foreground">
                    {activeProject?.name ?? t("instances:create.notSet")}
                  </dd>
                </div>
                <div className="flex items-start justify-between gap-3">
                  <dt className="text-muted-foreground">{t("instances:create.runtimeLabel")}</dt>
                  <dd className="truncate text-right text-foreground">{selectedTemplateLabel}</dd>
                </div>
                {defaultRuntime ? (
                  <div className="flex items-start justify-between gap-3">
                    <dt className="text-muted-foreground">
                      {t("instances:create.summaryRuntime")}
                    </dt>
                    <dd className="truncate text-right text-foreground tabular-nums">
                      {defaultRuntime.version}
                    </dd>
                  </div>
                ) : null}
                <div className="flex items-start justify-between gap-3">
                  <dt className="text-muted-foreground">{t("instances:create.classLabel")}</dt>
                  <dd className="text-right text-foreground">{selectedClassLabel}</dd>
                </div>
                {selectedClass ? (
                  <div className="flex items-start justify-between gap-3">
                    <dt className="text-muted-foreground">{t("instances:fields.resources")}</dt>
                    <dd className="text-right text-muted-foreground tabular-nums">
                      {formatResources({
                        cpu_millis: selectedClass.cpu_millis,
                        memory_bytes: selectedClass.memory_bytes,
                        disk_bytes: selectedClass.disk_bytes,
                      })}
                    </dd>
                  </div>
                ) : null}
                <div className="flex items-start justify-between gap-3">
                  <dt className="text-muted-foreground">{t("instances:create.targetLabel")}</dt>
                  <dd className="truncate text-right text-foreground">{selectedTargetLabel}</dd>
                </div>
                {effectiveAllowTargetFallback ? (
                  <div className="flex items-start justify-between gap-3">
                    <dt className="text-muted-foreground">
                      {t("instances:create.allowTargetFallbackSummaryLabel")}
                    </dt>
                    <dd className="truncate text-right text-foreground">
                      {t("instances:create.allowTargetFallbackEnabled")}
                    </dd>
                  </div>
                ) : null}
              </dl>

              {compatibilityAlerts}
              <div className="flex flex-col gap-2 pt-1">
                <Button type="submit" className="w-full" disabled={!canSubmit}>
                  {create.isPending ? <Spinner data-icon="inline-start" /> : null}
                  {t("instances:create.submit")}
                </Button>
                <Button
                  type="button"
                  variant="outline"
                  className="w-full"
                  disabled={create.isPending}
                  onClick={() => handleOpenChange(false)}
                >
                  {t("common:actions.cancel")}
                </Button>
              </div>
            </CardContent>
          </Card>

          <Card>
            <CardContent className="p-0">
              <button
                type="button"
                aria-expanded={apiOpen}
                onClick={() => setApiOpen((prev) => !prev)}
                className="flex w-full items-center justify-between gap-2 px-4 py-3 text-left text-sm font-medium text-foreground transition-colors hover:bg-muted/50 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-hidden"
              >
                <span className="flex items-center gap-2">
                  <CodeIcon className="size-4 text-muted-foreground" />
                  {t("instances:create.apiSnippetTitle")}
                </span>
                {apiOpen ? (
                  <ChevronDownIcon className="size-4 text-muted-foreground" />
                ) : (
                  <ChevronRightIcon className="size-4 text-muted-foreground" />
                )}
              </button>
              {apiOpen ? (
                <div className="flex flex-col gap-3 border-t px-4 py-3">
                  <div className="flex items-center justify-between gap-2">
                    <ToggleGroup
                      variant="outline"
                      size="sm"
                      value={[snippetTab]}
                      onValueChange={(v) => {
                        const next = v[0] as "curl" | "ogctl" | undefined;
                        if (next) setSnippetTab(next);
                      }}
                    >
                      <ToggleGroupItem value="curl">
                        {t("instances:create.apiSnippetCurl")}
                      </ToggleGroupItem>
                      <ToggleGroupItem value="ogctl">
                        {t("instances:create.apiSnippetOgctl")}
                      </ToggleGroupItem>
                    </ToggleGroup>
                    <CopyButton
                      value={activeSnippet}
                      label={t("instances:create.apiSnippetTitle")}
                      showLabel
                      variant="outline"
                    />
                  </div>
                  <pre className="max-h-56 overflow-auto rounded-md bg-muted p-3 font-mono text-xs/relaxed whitespace-pre">
                    {activeSnippet}
                  </pre>
                  <p className="text-xs text-muted-foreground">
                    {t("instances:create.apiSnippetNote")}
                  </p>
                </div>
              ) : null}
            </CardContent>
          </Card>
        </div>
      </form>
    </div>
  );
}
