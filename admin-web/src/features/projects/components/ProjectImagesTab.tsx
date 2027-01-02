import type { components } from "@opengent/sdk";
import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { ContainerIcon, InfoIcon, PlusIcon, TriangleAlertIcon } from "~/components/icons";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { useCan } from "~/features/access/useCan";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  type CustomImage,
  customImageKeys,
  customImagesQuery,
  type ProjectImage,
  type ProjectImageList,
  projectImagesQuery,
} from "~/features/custom-images/api";
import { defaultImageErrorMessage } from "~/features/custom-images/errors";
import { useImageWriteBlocked } from "~/features/custom-images/useImageAccess";
import { projectListAndPagesFilters, upsertProjectInCache } from "~/features/projects/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Project = components["schemas"]["Project"];
type ProjectImagesTabProps = {
  tenant: string;
  project: Project;
  onDirtyChange?: (dirty: boolean) => void;
};

export const NO_DEFAULT = "__none__";

export function ProjectImagesTab({ tenant, project, onDirtyChange }: ProjectImagesTabProps) {
  const { t } = useTranslation(["customImages", "projects"]);
  const query = useQuery(projectImagesQuery(tenant, project.id));
  const canEdit = useCan("project.manage", { projectId: project.id });
  return (
    <div className="flex flex-col gap-6">
      <Card>
        <CardHeader>
          <CardTitle>{t("customImages:projectImages.defaultTitle")}</CardTitle>
        </CardHeader>
        {query.isPending ? (
          <CardContent>
            <Skeleton className="h-32" aria-busy="true" />
          </CardContent>
        ) : query.isError ? (
          <CardContent>
            <ErrorAlert error={query.error} />
          </CardContent>
        ) : (
          <DefaultImageForm
            key={JSON.stringify([
              query.data.project_default_custom_image_id,
              query.data.member_image_choice,
              query.data.standard_image_choice,
            ])}
            tenant={tenant}
            project={project}
            list={query.data}
            canEdit={canEdit}
            onDirtyChange={onDirtyChange}
          />
        )}
      </Card>
      <AvailableImages tenant={tenant} query={query} />
      <ProjectOwnImages tenant={tenant} project={project} />
    </div>
  );
}

type DefaultImageFormProps = {
  tenant: string;
  project: Project;
  list: ProjectImageList;
  canEdit: boolean;
  onDirtyChange?: (dirty: boolean) => void;
};

function DefaultImageForm({
  tenant,
  project,
  list,
  canEdit,
  onDirtyChange,
}: DefaultImageFormProps) {
  const { t } = useTranslation(["customImages", "common", "projects"]);
  const queryClient = useQueryClient();
  const savedDefault = list.project_default_custom_image_id ?? NO_DEFAULT;
  const savedChoice = list.member_image_choice;
  const savedStandard = list.standard_image_choice;
  const [defaultId, setDefaultId] = useState(savedDefault);
  const [choice, setChoice] = useState(savedChoice);
  const [standard, setStandard] = useState(savedStandard);
  const [error, setError] = useState<unknown>(null);
  const configuredUnavailable =
    list.project_default_custom_image_id !== undefined &&
    !list.items.some((x) => x.id === list.project_default_custom_image_id);
  const name = (id: string | undefined) =>
    id
      ? (list.items.find((x) => x.id === id)?.name ?? id)
      : t("customImages:instanceImage.standard");
  const options = [
    { value: NO_DEFAULT, label: t("customImages:projectImages.noDefault") },
    ...list.items.map((x) => ({ value: x.id, label: `${x.name} (${x.key})` })),
    ...(configuredUnavailable
      ? [
          {
            value: list.project_default_custom_image_id!,
            label: t("customImages:projectImages.unavailableOption", {
              id: list.project_default_custom_image_id,
            }),
          },
        ]
      : []),
  ];
  const dirty = defaultId !== savedDefault || choice !== savedChoice || standard !== savedStandard;
  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);
  const save = useApiMutation({
    mutationFn: () =>
      api.projects.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project: project.id },
        body: {
          ...(defaultId !== savedDefault
            ? { default_custom_image_id: defaultId === NO_DEFAULT ? null : defaultId }
            : {}),
          ...(choice !== savedChoice ? { member_image_choice: choice } : {}),
          ...(standard !== savedStandard ? { standard_image_choice: standard } : {}),
        },
      }),
    invalidateFilters: () => [
      { queryKey: customImageKeys.projectImages(tenant, project.id) },
      ...projectListAndPagesFilters(tenant),
    ],
    onSuccess: async (updated) => {
      await upsertProjectInCache(queryClient, tenant, updated);
    },
    success: t("customImages:projectImages.saved"),
    toastError: false,
  });
  const source = list.effective_default.source;
  return (
    <>
      <CardContent>
        <FieldGroup>
          {error ? <ErrorAlert error={error} message={defaultImageErrorMessage(error)} /> : null}
          <Alert>
            <InfoIcon />
            <AlertTitle>
              {t("customImages:projectImages.effective", {
                name: name(list.effective_default.custom_image_id),
              })}
            </AlertTitle>
            <AlertDescription>{t(`customImages:projectImages.sources.${source}`)}</AlertDescription>
          </Alert>
          {configuredUnavailable ? (
            <Alert>
              <TriangleAlertIcon />
              <AlertTitle>{t("customImages:projectImages.unavailableTitle")}</AlertTitle>
              <AlertDescription>{t("customImages:projectImages.unavailableHelp")}</AlertDescription>
            </Alert>
          ) : null}
          <Field>
            <div className="flex items-center gap-1.5">
              <FieldLabel>{t("customImages:projectImages.default")}</FieldLabel>
              <HelpTip content={t("customImages:projectImages.defaultHelp")} />
            </div>
            <OptionSelect
              label={t("customImages:projectImages.default")}
              value={defaultId}
              options={options}
              disabled={!canEdit}
              onChange={setDefaultId}
            />
          </Field>
          <Field orientation="horizontal">
            <Switch
              id="project-member-image-choice"
              checked={choice}
              disabled={!canEdit}
              onCheckedChange={setChoice}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="project-member-image-choice">
                {t("customImages:projectImages.memberChoice")}
              </FieldLabel>
              <HelpTip content={t("customImages:projectImages.memberChoiceHelp")} />
            </div>
          </Field>
          <Field orientation="horizontal">
            <Switch
              id="project-standard-image-choice"
              checked={standard}
              disabled={!canEdit || !choice}
              onCheckedChange={setStandard}
            />
            {choice ? (
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="project-standard-image-choice">
                  {t("customImages:projectImages.standardChoice")}
                </FieldLabel>
                <HelpTip content={t("customImages:projectImages.standardChoiceHelp")} />
              </div>
            ) : (
              <FieldContent>
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="project-standard-image-choice">
                    {t("customImages:projectImages.standardChoice")}
                  </FieldLabel>
                  <HelpTip content={t("customImages:projectImages.standardChoiceHelp")} />
                </div>
                <FieldDescription>
                  {t("customImages:projectImages.standardChoiceNeedsMember")}
                </FieldDescription>
              </FieldContent>
            )}
          </Field>
        </FieldGroup>
      </CardContent>
      {canEdit ? (
        <CardFooter className="justify-end">
          <Button
            disabled={!dirty || save.isPending}
            onClick={() => {
              setError(null);
              save.mutate(undefined, { onError: setError });
            }}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      ) : null}
    </>
  );
}

type AvailableImagesProps = {
  tenant: string;
  query: UseQueryResult<ProjectImageList>;
};

function AvailableImages({ tenant, query }: AvailableImagesProps) {
  const { t } = useTranslation("customImages");
  const list = query.data;
  const columns: ColumnDef<ProjectImage>[] = [
    {
      id: "name",
      header: t("fields.name"),
      cell: ({ row }) => (
        <span className="flex flex-wrap items-center gap-2">
          <Link
            to="/t/$tenantSlug/config/custom-images/$imageId"
            params={{ tenantSlug: tenant, imageId: row.original.id }}
            className="font-medium hover:underline"
          >
            {row.original.name}
          </Link>
          {row.original.id === list?.project_default_custom_image_id ? (
            <Badge variant="secondary">{t("projectImages.projectDefault")}</Badge>
          ) : null}
          {row.original.id === list?.tenant_default_custom_image_id ? (
            <Badge variant="outline">{t("projectImages.tenantDefault")}</Badge>
          ) : null}
        </span>
      ),
    },
    {
      id: "key",
      header: t("fields.key"),
      cell: ({ row }) => <span className="font-mono">{row.original.key}</span>,
    },
    {
      id: "scope",
      header: t("fields.scope"),
      cell: ({ row }) => t(`scope.${row.original.scope}`),
    },
    {
      id: "revision",
      header: t("fields.revision"),
      cell: ({ row }) => (
        <span className="font-mono tabular-nums">
          {t("revisionPublished", { n: row.original.published_revision })}
        </span>
      ),
    },
  ];
  return (
    <section className="flex flex-col gap-3" aria-label={t("projectImages.availableTitle")}>
      <h2 className="text-sm font-medium">{t("projectImages.availableTitle")}</h2>
      <DataTable
        columns={columns}
        data={list?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(x) => x.id}
        empty={{
          icon: ContainerIcon,
          title: t("projectImages.availableEmpty"),
          description: t("projectImages.availableEmptyHelp"),
        }}
      />
    </section>
  );
}

type ProjectOwnImagesProps = { tenant: string; project: Project };

function ProjectOwnImages({ tenant, project }: ProjectOwnImagesProps) {
  const { t } = useTranslation("customImages");
  const query = useQuery(customImagesQuery(tenant, project.id));
  const canManage = useCan("custom_image.manage", { projectId: project.id });
  const writeBlocked = useImageWriteBlocked();
  const rows = query.data?.items.filter(
    (x) => x.scope === "project" && x.project_id === project.id,
  );
  const columns: ColumnDef<CustomImage>[] = [
    {
      id: "name",
      header: t("fields.name"),
      cell: ({ row }) => (
        <Link
          to="/t/$tenantSlug/config/custom-images/$imageId"
          params={{ tenantSlug: tenant, imageId: row.original.id }}
          className="font-medium hover:underline"
        >
          {row.original.name}
        </Link>
      ),
    },
    {
      id: "key",
      header: t("fields.key"),
      cell: ({ row }) => <span className="font-mono">{row.original.key}</span>,
    },
    {
      id: "status",
      header: t("fields.status"),
      cell: ({ row }) => <StatusBadge kind="customImage" status={row.original.status} />,
    },
    {
      id: "revision",
      header: t("fields.revision"),
      cell: ({ row }) => (
        <span className="flex flex-wrap items-center gap-2">
          <span className="font-mono tabular-nums">
            {row.original.published_revision
              ? t("revisionPublished", { n: row.original.published_revision })
              : t("unpublished")}
          </span>
          {row.original.pending_revisions > 0 ? (
            <Badge variant="outline">
              {t("pendingCount", { count: row.original.pending_revisions })}
            </Badge>
          ) : null}
        </span>
      ),
    },
  ];
  return (
    <section className="flex flex-col gap-3" aria-label={t("projectImages.ownTitle")}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-sm font-medium">{t("projectImages.ownTitle")}</h2>
        {canManage && !writeBlocked ? (
          <Button
            size="sm"
            variant="outline"
            nativeButton={false}
            render={
              <Link
                to="/t/$tenantSlug/config/custom-images/new"
                params={{ tenantSlug: tenant }}
                search={{ project: project.id }}
              />
            }
          >
            <PlusIcon data-icon="inline-start" />
            {t("projectImages.createOwn")}
          </Button>
        ) : null}
      </div>
      <DataTable
        columns={columns}
        data={rows}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(x) => x.id}
        empty={{ icon: ContainerIcon, title: t("projectImages.ownEmpty") }}
      />
    </section>
  );
}
