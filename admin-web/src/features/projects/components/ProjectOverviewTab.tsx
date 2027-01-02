import type { components } from "@opengent/sdk";
import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { useCan } from "~/features/access/useCan";
import { projectListAndPagesFilters, upsertProjectInCache } from "~/features/projects/api";
import {
  initialProjectModelDefaults,
  ProjectModelDefaultsFields,
  projectModelDefaultsDirty,
  toProjectModelDefaultsPayload,
  type ProjectModelDefaultsValue,
} from "~/features/projects/components/ProjectModelDefaultsCard";
import {
  ProjectModelKeysField,
  type ProjectModelKeyIssuers,
  useProjectModelKeysPolicy,
} from "~/features/projects/components/ProjectModelKeysCard";
import { useProjectActions } from "~/features/projects/useProjectActions";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Project = components["schemas"]["Project"];

type ProjectOverviewTabProps = {
  tenant: string;
  project: Project;
  onDirtyChange?: (dirty: boolean) => void;
};

export function ProjectOverviewTab({ tenant, project, onDirtyChange }: ProjectOverviewTabProps) {
  const { t } = useTranslation(["projects", "common"]);
  const canAdmin = useCan("project.create");
  const actions = useProjectActions(tenant, { afterDelete: "list" });

  return (
    <div className="flex flex-col gap-6">
      <ProjectOverviewForm
        key={project.id}
        tenant={tenant}
        project={project}
        onDirtyChange={onDirtyChange}
      />
      {canAdmin ? (
        <Card className="ring-destructive/40">
          <CardHeader>
            <CardTitle>{t("projects:overview.danger")}</CardTitle>
            <CardDescription>{t("projects:overview.dangerDescription")}</CardDescription>
          </CardHeader>
          <CardFooter className="justify-end border-destructive/30 bg-destructive/5">
            {project.status === "active" ? (
              <Button variant="outline" onClick={() => actions.request("archive", project)}>
                {t("projects:archive.action")}
              </Button>
            ) : (
              <Button variant="outline" onClick={() => actions.request("unarchive", project)}>
                {t("projects:unarchive.action")}
              </Button>
            )}
            <Button variant="destructive" onClick={() => actions.request("delete", project)}>
              {t("projects:delete.action")}
            </Button>
          </CardFooter>
        </Card>
      ) : null}
      {actions.dialog}
    </div>
  );
}

function ProjectOverviewForm({
  tenant,
  project,
  onDirtyChange,
}: {
  tenant: string;
  project: Project;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation(["projects", "gatewaySwitches", "common"]);
  const queryClient = useQueryClient();
  const canEdit = useCan("project.manage", { projectId: project.id });

  const savedIssuers: ProjectModelKeyIssuers = project.model_key_issuers ?? "inherit";
  const modelKeysPolicy = useProjectModelKeysPolicy(tenant, savedIssuers);

  const baselineKey = JSON.stringify({
    name: project.name,
    description: project.description,
    defaults: project.model_gateway_defaults ?? {},
    issuers: savedIssuers,
  });
  const [prevBaseline, setPrevBaseline] = useState(baselineKey);
  const [name, setName] = useState(project.name);
  const [description, setDescription] = useState(project.description);
  const [modelDefaults, setModelDefaults] = useState<ProjectModelDefaultsValue>(() =>
    initialProjectModelDefaults(project.model_gateway_defaults),
  );
  const [modelKeyIssuers, setModelKeyIssuers] = useState<ProjectModelKeyIssuers>(savedIssuers);
  const [submitted, setSubmitted] = useState(false);

  if (prevBaseline !== baselineKey) {
    setPrevBaseline(baselineKey);
    setName(project.name);
    setDescription(project.description);
    setModelDefaults(initialProjectModelDefaults(project.model_gateway_defaults));
    setModelKeyIssuers(savedIssuers);
    setSubmitted(false);
  }

  const trimmedName = name.trim();
  const nameInvalid = trimmedName.length === 0 || trimmedName.length > 100;
  const descriptionInvalid = description.length > 1000;
  const showNameError = (submitted || name !== project.name) && nameInvalid;

  const nameChanged = trimmedName !== project.name;
  const descriptionChanged = description !== project.description;
  const defaultsChanged = projectModelDefaultsDirty(modelDefaults, project.model_gateway_defaults);
  const issuersChanged = modelKeysPolicy.visible && modelKeyIssuers !== savedIssuers;

  const dirty = nameChanged || descriptionChanged || defaultsChanged || issuersChanged;
  const valid = !nameInvalid && !descriptionInvalid;

  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);

  const update = useApiMutation({
    mutationFn: () => {
      const body: components["schemas"]["ProjectUpdate"] = {};
      if (nameChanged) body.name = trimmedName;
      if (descriptionChanged) body.description = description;
      if (defaultsChanged) {
        body.model_gateway_defaults = toProjectModelDefaultsPayload(modelDefaults);
      }
      if (issuersChanged) body.model_key_issuers = modelKeyIssuers;
      return api.projects.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project: project.id },
        body,
      });
    },
    invalidateFilters: () => projectListAndPagesFilters(tenant),
    awaitInvalidation: false,
    onSuccess: async (updated) => {
      await upsertProjectInCache(queryClient, tenant, updated);
    },
    success: t("projects:updated"),
    toastError: false,
  });

  return (
    <Card>
      <form
        noValidate
        onSubmit={(e) => {
          e.preventDefault();
          setSubmitted(true);
          if (dirty && valid && !update.isPending) {
            update.mutate();
          }
        }}
      >
        <CardHeader>
          <CardTitle>{t("projects:overview.settingsTitle")}</CardTitle>
          <CardDescription className="flex flex-wrap items-center gap-1">
            <span>
              {t("projects:overview.meta", {
                id: project.id,
                created: formatDateTime(project.created_at),
              })}
            </span>
            <CopyButton value={project.id} label={project.id} />
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-6">
          {update.error ? <ErrorAlert error={update.error} /> : null}
          <section className="flex flex-col gap-4">
            <h2 className="text-sm font-medium">{t("projects:overview.general")}</h2>
            <FieldGroup>
              <Field data-invalid={showNameError || undefined}>
                <FieldLabel htmlFor="project-edit-name">{t("projects:fields.name")}</FieldLabel>
                <Input
                  id="project-edit-name"
                  maxLength={100}
                  disabled={!canEdit || update.isPending}
                  aria-invalid={showNameError || undefined}
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                />
                {showNameError ? <FieldError>{t("projects:validation.name")}</FieldError> : null}
              </Field>
              <Field data-invalid={descriptionInvalid || undefined}>
                <FieldLabel htmlFor="project-edit-description">
                  {t("projects:fields.description")}
                </FieldLabel>
                <Textarea
                  id="project-edit-description"
                  rows={3}
                  maxLength={1000}
                  disabled={!canEdit || update.isPending}
                  aria-invalid={descriptionInvalid || undefined}
                  value={description}
                  onChange={(e) => setDescription(e.target.value)}
                />
              </Field>
            </FieldGroup>
          </section>

          <section
            className="flex flex-col gap-4 border-t pt-5"
            data-testid="project-model-defaults"
          >
            <h2 className="text-sm font-medium">{t("projects:modelDefaults.title")}</h2>
            <ProjectModelDefaultsFields
              tenant={tenant}
              projectId={project.id}
              value={modelDefaults}
              disabled={!canEdit || update.isPending}
              onChange={setModelDefaults}
            />
          </section>

          {modelKeysPolicy.visible ? (
            <section className="flex flex-col gap-4 border-t pt-5" data-testid="project-model-keys">
              <h2 className="text-sm font-medium">{t("gatewaySwitches:project.title")}</h2>
              <ProjectModelKeysField
                value={modelKeyIssuers}
                saved={savedIssuers}
                tenantPolicy={modelKeysPolicy.tenantPolicy}
                canLoosen={modelKeysPolicy.canLoosen}
                disabled={!canEdit || update.isPending}
                onChange={setModelKeyIssuers}
              />
            </section>
          ) : null}
        </CardContent>
        {canEdit ? (
          <CardFooter className="justify-end">
            <Button type="submit" disabled={!dirty || !valid || update.isPending}>
              {update.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          </CardFooter>
        ) : null}
      </form>
    </Card>
  );
}
