import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { InfoIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { isApiError } from "~/api/errors";
import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription } from "~/components/ui/alert";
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
import { instanceClassesQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { projectImagesQuery } from "~/features/custom-images/api";
import { isHibernateColdStart } from "~/features/instances/actions";
import { instanceRuntimesQuery } from "~/features/instances/api";
import { formatResources } from "~/features/instances/format";
import { invalidateInstanceViews } from "~/features/instances/useInstanceAction";
import { sandboxDriversQuery, targetsQuery } from "~/features/machines/api";
import { sandboxDriverDisplayName } from "~/features/machines/sandboxCapabilities";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

const DEFAULT_VALUE = "__default__";
const STANDARD_IMAGE = "__standard__";

type CreateInstanceDialogProps = {
  tenant: string;
  tenantId?: string;
  fixedProject?: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

export function CreateInstanceDialog(props: CreateInstanceDialogProps) {
  return (
    <CreateInstanceForm
      key={JSON.stringify([props.tenant, props.tenantId, props.fixedProject])}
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

function CreateInstanceForm({
  tenant,
  tenantId = tenant,
  fixedProject,
  open,
  onOpenChange,
}: CreateInstanceDialogProps) {
  const { t, i18n } = useTranslation(["instances", "machines", "common"]);
  const queryClient = useQueryClient();
  const navigate = useNavigate();

  const [name, setName] = useState("");
  const [selectedProject, setSelectedProject] = useState(fixedProject ?? "");
  const [instanceClass, setInstanceClass] = useState(DEFAULT_VALUE);
  const [targetId, setTargetId] = useState(DEFAULT_VALUE);
  const [imageChoice, setImageChoice] = useState(DEFAULT_VALUE);

  const projects = useQuery({ ...tenantProjectsQuery(tenant), enabled: open, retry: false });
  const activeProjects = (projects.data ?? []).filter((p) => p.status === "active");
  const firstProject = activeProjects[0]?.id;
  if (open && !selectedProject && firstProject) setSelectedProject(firstProject);
  const projectAvailable =
    projects.isSuccess && activeProjects.some((p) => p.id === selectedProject);
  const projectId = projectAvailable ? selectedProject : "";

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
  const selectedTargetUnavailable =
    targetId !== DEFAULT_VALUE && (!targets.isSuccess || !selectedTarget);
  const coldStartTarget = isHibernateColdStart(selectedTarget?.sandbox?.capabilities);

  const publishedRuntimes = (runtimes.data?.items ?? []).filter((rt) => rt.status === "published");
  const defaultRuntime = runtimes.isSuccess
    ? publishedRuntimes.find((rt) => rt.is_default)
    : undefined;

  const availableImages = projectImages.data?.items ?? [];
  const canChooseImage = projectImages.data?.can_choose ?? false;
  const canChooseStandard = projectImages.data?.can_choose_standard ?? true;
  const showImagePicker = canChooseImage && (availableImages.length > 0 || canChooseStandard);
  const selectedClassUnavailable =
    instanceClass !== DEFAULT_VALUE &&
    (!classes.isSuccess || !classes.data.items.some((item) => item.key === instanceClass));
  const selectedImageUnavailable =
    imageChoice !== DEFAULT_VALUE &&
    (!projectImages.isSuccess ||
      !canChooseImage ||
      (imageChoice === STANDARD_IMAGE
        ? !canChooseStandard
        : !availableImages.some((image) => image.id === imageChoice)));

  const trimmedName = name.trim();
  const nameValid = trimmedName.length >= 1 && trimmedName.length <= 100;

  const create = useApiMutation({
    mutationFn: () => {
      const body: components["schemas"]["CreateInstanceRequest"] = {
        name: trimmedName,
        project_id: projectId,
        ...(instanceClass !== DEFAULT_VALUE ? { instance_class: instanceClass } : {}),
        ...(targetId !== DEFAULT_VALUE ? { target_id: targetId } : {}),
        ...(imageChoice === STANDARD_IMAGE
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
      setName("");
      setInstanceClass(DEFAULT_VALUE);
      setTargetId(DEFAULT_VALUE);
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
    if (target.type === "sandbox" && target.sandbox) {
      const driverName = sandboxDriverDisplayName(
        target.sandbox.driver,
        drivers.data?.items,
        (key) =>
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

  const classOptions = [
    { value: DEFAULT_VALUE, label: t("instances:create.classDefault") },
    ...(classes.data?.items ?? []).map((cls) => ({
      value: cls.key,
      label: `${cls.name} (${cls.key}, ${formatResources({
        cpu_millis: cls.cpu_millis,
        memory_bytes: cls.memory_bytes,
        disk_bytes: cls.disk_bytes,
      })})`,
    })),
  ];

  const targetOptions = [
    { value: DEFAULT_VALUE, label: t("instances:create.targetAuto") },
    ...readyTargets.map((target) => ({
      value: target.id,
      label: targetTypeLabel(target),
    })),
  ];

  const imageOptions = [
    { value: DEFAULT_VALUE, label: t("instances:create.imageDefault") },
    ...(canChooseStandard
      ? [{ value: STANDARD_IMAGE, label: t("instances:create.imageStandard") }]
      : []),
    ...availableImages.map((img) => ({
      value: img.id,
      label: `${img.name} (${img.key})`,
    })),
  ];

  const canSubmit =
    nameValid &&
    Boolean(projectId) &&
    !selectedTargetUnavailable &&
    !selectedClassUnavailable &&
    !selectedImageUnavailable &&
    !create.isPending;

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
                <FieldLabel htmlFor="create-instance-name">{t("instances:fields.name")}</FieldLabel>
                <HelpTip content={t("instances:create.nameHelp")} />
              </div>
              <Input
                id="create-instance-name"
                autoFocus
                maxLength={100}
                placeholder={t("instances:create.namePlaceholder")}
                disabled={create.isPending}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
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
                  onChange={setInstanceClass}
                />
              ) : null}
              {projectId && !selectedClassUnavailable && !classes.isSuccess ? (
                <FieldDescription>{t("instances:create.classDefault")}</FieldDescription>
              ) : null}
              {selectedClassUnavailable ? (
                <div role="alert">
                  <FieldError>{t("instances:create.selectionUnavailable")}</FieldError>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => setInstanceClass(DEFAULT_VALUE)}
                  >
                    {t("instances:create.classDefault")}
                  </Button>
                </div>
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
                  onChange={setTargetId}
                />
              ) : null}
              {projectId && !selectedTargetUnavailable && !targets.isSuccess ? (
                <FieldDescription>{t("instances:create.targetAuto")}</FieldDescription>
              ) : null}
              {selectedTargetUnavailable ? (
                <div role="alert">
                  <FieldError>{t("instances:create.selectionUnavailable")}</FieldError>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => setTargetId(DEFAULT_VALUE)}
                  >
                    {t("instances:create.targetAuto")}
                  </Button>
                </div>
              ) : null}
              <DependencyStatus
                label={t("machines:sandbox.driver")}
                query={drivers}
                empty={!drivers.data?.items.length}
              />
              {coldStartTarget ? (
                <Alert>
                  <InfoIcon />
                  <AlertDescription>{t("instances:create.coldStartTargetNotice")}</AlertDescription>
                </Alert>
              ) : null}
            </Field>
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
                  onChange={setImageChoice}
                />
              ) : null}
              {projectId &&
              !selectedImageUnavailable &&
              (!showImagePicker || !projectImages.isSuccess) ? (
                <FieldDescription>{t("instances:create.imageDefault")}</FieldDescription>
              ) : null}
              {selectedImageUnavailable ? (
                <div role="alert">
                  <FieldError>{t("instances:create.selectionUnavailable")}</FieldError>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => setImageChoice(DEFAULT_VALUE)}
                  >
                    {t("instances:create.imageDefault")}
                  </Button>
                </div>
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
