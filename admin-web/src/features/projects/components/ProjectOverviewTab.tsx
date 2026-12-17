import { zodResolver } from "@hookform/resolvers/zod";
import type { components } from "@opengent/sdk";
import { useEffect } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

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
import { projectKeys } from "~/features/projects/api";
import { ProjectModelDefaultsCard } from "~/features/projects/components/ProjectModelDefaultsCard";
import { useProjectActions } from "~/features/projects/useProjectActions";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Project = components["schemas"]["Project"];

type ProjectOverviewTabProps = {
  tenant: string;
  project: Project;
  onDirtyChange?: (dirty: boolean) => void;
  onModelDefaultsDirtyChange?: (dirty: boolean) => void;
};

export function ProjectOverviewTab({
  tenant,
  project,
  onDirtyChange,
  onModelDefaultsDirtyChange,
}: ProjectOverviewTabProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation(["projects", "common"]);
  const canAdmin = useCan("project.create");
  const actions = useProjectActions(tenant, { afterDelete: "list" });
  const schema = z.object({
    name: z.string().trim().min(1, t("projects:validation.name")).max(100),
    description: z.string().max(1000),
  });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    values: { name: project.name, description: project.description },
  });
  const update = useApiMutation({
    mutationFn: (v: Values) =>
      api.projects.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project: project.id },
        body: v,
      }),
    invalidate: [projectKeys.list(tenant)],
    success: t("projects:updated"),
    toastError: false,
  });
  const { errors, isDirty } = form.formState;

  useEffect(() => {
    onDirtyChange?.(isDirty);
    return () => onDirtyChange?.(false);
  }, [isDirty, onDirtyChange]);

  return (
    <div className="flex flex-col gap-6">
      <Card>
        <form onSubmit={form.handleSubmit((v) => update.mutate(v))} noValidate>
          <CardHeader>
            <CardTitle>{t("projects:overview.general")}</CardTitle>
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
          <CardContent>
            <FieldGroup>
              {update.error ? <ErrorAlert error={update.error} /> : null}
              <Field data-invalid={Boolean(errors.name)}>
                <FieldLabel htmlFor="project-edit-name">{t("projects:fields.name")}</FieldLabel>
                <Input
                  id="project-edit-name"
                  aria-invalid={Boolean(errors.name)}
                  {...form.register("name")}
                />
                <FieldError errors={[errors.name]} />
              </Field>
              <Field data-invalid={Boolean(errors.description)}>
                <FieldLabel htmlFor="project-edit-description">
                  {t("projects:fields.description")}
                </FieldLabel>
                <Textarea
                  id="project-edit-description"
                  rows={3}
                  maxLength={1000}
                  aria-invalid={Boolean(errors.description)}
                  {...form.register("description")}
                />
                <FieldError errors={[errors.description]} />
              </Field>
            </FieldGroup>
          </CardContent>
          <CardFooter className="justify-end">
            <Button type="submit" disabled={!isDirty || update.isPending}>
              {update.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          </CardFooter>
        </form>
      </Card>
      <ProjectModelDefaultsCard
        key={JSON.stringify(project.model_gateway_defaults ?? {})}
        tenant={tenant}
        project={project}
        onDirtyChange={onModelDefaultsDirtyChange}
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
