import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { instanceClassesQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  type CustomImage,
  customImageKeys,
  type ImageVerification,
  projectImagesInvalidationKey,
} from "~/features/custom-images/api";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { imageMetadataShape } from "~/features/custom-images/schema";
import { ProjectMemberPicker } from "~/features/projects/components/ProjectMemberPicker";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type ImageSettingsCardProps = { tenant: string; image: CustomImage; readOnly?: boolean };

const DEFAULT_CLASS = "__default__";

function verificationFromImage(image: CustomImage): Required<ImageVerification> {
  return {
    project_id: image.verification.project_id ?? "",
    owner_id: image.verification.owner_id ?? "",
    instance_class: image.verification.instance_class ?? "",
  };
}

export function ImageSettingsCard({ tenant, image, readOnly = false }: ImageSettingsCardProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const queryClient = useQueryClient();
  const [scopeValid, setScopeValid] = useState(true);
  const [error, setError] = useState<unknown>(null);
  const [openedProjectsTenant, setOpenedProjectsTenant] = useState<string | null>(null);
  const lastRetriedProjectsErrorRef = useRef(0);
  const [verificationBaseline, setVerificationBaseline] = useState<Required<ImageVerification>>(
    () => verificationFromImage(image),
  );
  const [verification, setVerification] = useState<Required<ImageVerification>>(() =>
    verificationFromImage(image),
  );

  const schema = z.object(imageMetadataShape());
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: {
      name: image.name,
      description: image.description,
      auto_rebuild: image.auto_rebuild,
      allowed_project_ids: image.allowed_project_ids,
    },
  });
  const { errors, isDirty } = form.formState;
  const draftAllowedProjectIds = useWatch({
    control: form.control,
    name: "allowed_project_ids",
  });

  const fixedProject = image.scope === "project" ? image.project_id : undefined;
  const projectId = fixedProject ?? verification.project_id;
  const projectsEnabled =
    fixedProject === undefined &&
    (openedProjectsTenant === tenant ||
      Boolean(verification.project_id) ||
      draftAllowedProjectIds.length > 0);
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: projectsEnabled,
  });
  const activateProjects = () => {
    if (fixedProject !== undefined) return;
    if (!projectsEnabled) {
      lastRetriedProjectsErrorRef.current = 0;
      setOpenedProjectsTenant(tenant);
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
  const classes = useQuery({
    ...instanceClassesQuery(tenant, projectId || undefined),
    enabled: Boolean(projectId) || !readOnly,
  });

  const allowedProjectIdSet =
    draftAllowedProjectIds.length > 0 ? new Set(draftAllowedProjectIds) : null;
  const projectOptions = (projects.data ?? [])
    .filter(
      (p) =>
        p.status === "active" && (allowedProjectIdSet === null || allowedProjectIdSet.has(p.id)),
    )
    .map((p) => ({ value: p.id, label: p.name }));
  const classOptions = [
    { value: DEFAULT_CLASS, label: t("customImages:verification.defaultClass") },
    ...(classes.data?.items ?? [])
      .filter(
        (c) => c.allowed_project_ids.length === 0 || c.allowed_project_ids.includes(projectId),
      )
      .map((c) => ({ value: c.key, label: `${c.name} (${c.key})` })),
  ];

  const nextVerification: ImageVerification =
    verification.owner_id !== ""
      ? {
          project_id: projectId,
          owner_id: verification.owner_id,
          ...(verification.instance_class ? { instance_class: verification.instance_class } : {}),
        }
      : fixedProject !== undefined && verification.instance_class !== ""
        ? { instance_class: verification.instance_class }
        : {};

  const verificationDirty =
    verification.project_id !== verificationBaseline.project_id ||
    verification.owner_id !== verificationBaseline.owner_id ||
    verification.instance_class !== verificationBaseline.instance_class;
  const ownerMissing =
    fixedProject === undefined && verification.project_id !== "" && verification.owner_id === "";
  const verificationValid = !ownerMissing;
  const anyDirty = isDirty || verificationDirty;
  const canClearVerification =
    verification.owner_id !== "" ||
    verification.project_id !== "" ||
    verification.instance_class !== "";

  const save = useApiMutation({
    mutationFn: (v: Values) =>
      api.customImages.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: image.id },
        body: {
          name: v.name,
          description: v.description,
          auto_rebuild: v.auto_rebuild,
          ...(image.scope === "tenant" ? { allowed_project_ids: v.allowed_project_ids } : {}),
          ...(verificationDirty ? { verification: nextVerification } : {}),
        },
      }),
    invalidateFilters: () => [
      { queryKey: customImageKeys.detail(tenant, image.id), exact: true },
      { queryKey: customImageKeys.lists(tenant) },
      { queryKey: projectImagesInvalidationKey(tenant, image) },
    ],
    success: t("customImages:saved"),
    toastError: false,
    onSuccess: (img) => {
      form.reset({
        name: img.name,
        description: img.description,
        auto_rebuild: img.auto_rebuild,
        allowed_project_ids: img.allowed_project_ids,
      });
      const nextBase = verificationFromImage(img);
      setVerificationBaseline(nextBase);
      setVerification(nextBase);
    },
  });

  return (
    <Card>
      <form
        noValidate
        onSubmit={form.handleSubmit((v) => {
          if (readOnly || (image.scope === "tenant" && !scopeValid) || !verificationValid) return;
          setError(null);
          save.mutate(v, { onError: setError });
        })}
      >
        <CardHeader>
          <CardTitle>{t("customImages:tabs.settings")}</CardTitle>
        </CardHeader>
        <CardContent>
          <FieldGroup>
            {error ? (
              <ErrorAlert error={error} message={imageErrorMessage(error, "update")} />
            ) : null}
            {projects.error || classes.error ? (
              <ErrorAlert error={projects.error ?? classes.error} />
            ) : null}
            <Field data-invalid={Boolean(errors.name)}>
              <FieldLabel htmlFor="cim-edit-name">{t("customImages:fields.name")}</FieldLabel>
              <Input
                id="cim-edit-name"
                disabled={readOnly}
                aria-invalid={Boolean(errors.name)}
                {...form.register("name")}
              />
              <FieldError errors={[errors.name]} />
            </Field>
            <Field data-invalid={Boolean(errors.description)}>
              <FieldLabel htmlFor="cim-edit-description">
                {t("customImages:fields.description")}
              </FieldLabel>
              <Textarea
                id="cim-edit-description"
                rows={2}
                disabled={readOnly}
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
                    id="cim-edit-auto-rebuild"
                    disabled={readOnly}
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                )}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="cim-edit-auto-rebuild">
                  {t("customImages:fields.autoRebuild")}
                </FieldLabel>
                <HelpTip content={t("customImages:autoRebuildHelp")} />
              </div>
            </Field>
            {image.scope === "tenant" ? (
              <Field>
                <FieldLabel>{t("customImages:fields.allowedProjects")}</FieldLabel>
                <Controller
                  control={form.control}
                  name="allowed_project_ids"
                  render={({ field }) => (
                    <ProjectScopePicker
                      tenant={tenant}
                      idPrefix="cim-edit-allowed"
                      label={t("customImages:fields.allowedProjects")}
                      value={field.value}
                      onChange={(nextIds) => {
                        field.onChange(nextIds);
                        if (
                          fixedProject === undefined &&
                          verification.project_id !== "" &&
                          nextIds.length > 0 &&
                          !nextIds.includes(verification.project_id)
                        ) {
                          setVerification({ project_id: "", owner_id: "", instance_class: "" });
                        }
                      }}
                      onValidChange={setScopeValid}
                      disabled={readOnly}
                    />
                  )}
                />
              </Field>
            ) : null}

            <div className="flex flex-col gap-4 border-t pt-4">
              <div className="flex items-center justify-between gap-2">
                <span className="text-sm font-medium text-foreground">
                  {t("customImages:verification.settingsTitle")}
                </span>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  disabled={readOnly || !canClearVerification}
                  onClick={() =>
                    setVerification({ project_id: "", owner_id: "", instance_class: "" })
                  }
                >
                  {t("customImages:verification.clear")}
                </Button>
              </div>

              {fixedProject === undefined ? (
                <Field>
                  <FieldLabel>{t("customImages:verification.project")}</FieldLabel>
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
                      label={t("customImages:verification.project")}
                      value={verification.project_id || undefined}
                      placeholder={t("customImages:verification.notSet")}
                      options={projectOptions}
                      searchable
                      loading={projectsEnabled && projects.isFetching}
                      disabled={readOnly}
                      onOpenChange={(open) => {
                        if (open) activateProjects();
                      }}
                      onChange={(project_id) =>
                        setVerification({ project_id, owner_id: "", instance_class: "" })
                      }
                    />
                  </div>
                </Field>
              ) : null}

              <Field data-invalid={ownerMissing || undefined}>
                <div className="flex items-center gap-1.5">
                  <FieldLabel>{t("customImages:verification.owner")}</FieldLabel>
                  <HelpTip content={t("customImages:verification.ownerHelp")} />
                </div>
                <ProjectMemberPicker
                  tenant={tenant}
                  project={projectId}
                  label={t("customImages:verification.owner")}
                  value={verification.owner_id}
                  disabled={readOnly}
                  placeholder={
                    fixedProject !== undefined
                      ? t("customImages:verification.ownerDefault")
                      : t("customImages:verification.notSet")
                  }
                  onChange={(owner_id) => setVerification({ ...verification, owner_id })}
                />
                {ownerMissing ? (
                  <FieldError>{t("customImages:verification.ownerRequired")}</FieldError>
                ) : null}
              </Field>

              <Field>
                <FieldLabel>{t("customImages:verification.instanceClass")}</FieldLabel>
                <OptionSelect
                  label={t("customImages:verification.instanceClass")}
                  value={verification.instance_class || DEFAULT_CLASS}
                  options={classOptions}
                  disabled={
                    readOnly ||
                    (fixedProject === undefined && verification.owner_id === "") ||
                    classes.isPending
                  }
                  onChange={(c) =>
                    setVerification({
                      ...verification,
                      instance_class: c === DEFAULT_CLASS ? "" : c,
                    })
                  }
                />
              </Field>
            </div>
          </FieldGroup>
        </CardContent>
        <CardFooter className="justify-end">
          <Button
            type="submit"
            disabled={
              readOnly ||
              !anyDirty ||
              (image.scope === "tenant" && !scopeValid) ||
              !verificationValid ||
              save.isPending
            }
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      </form>
    </Card>
  );
}
