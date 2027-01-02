import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { useCan } from "~/features/access/useCan";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { myModelKeyModelsQuery } from "~/features/model-keys/api";
import { projectListAndPagesFilters, upsertProjectInCache } from "~/features/projects/api";
import { tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Project = components["schemas"]["Project"];
type DefaultModels = components["schemas"]["ModelGatewayDefaultModels"];
type ModelKeyModel = components["schemas"]["ModelKeyModel"];
type LaneKey = "claude_code" | "codex" | "acp";
type LaneProtocol = "anthropic" | "responses" | "chat";

export type ProjectModelDefaultsValue = {
  claude_code: string;
  codex: string;
  acp: string;
};

const LANE_SPECS: ReadonlyArray<{
  key: LaneKey;
  protocol: LaneProtocol;
  labelKey:
    | "projects:modelDefaults.lanes.claudeCode"
    | "projects:modelDefaults.lanes.codex"
    | "projects:modelDefaults.lanes.acp";
}> = [
  {
    key: "claude_code",
    protocol: "anthropic",
    labelKey: "projects:modelDefaults.lanes.claudeCode",
  },
  { key: "codex", protocol: "responses", labelKey: "projects:modelDefaults.lanes.codex" },
  { key: "acp", protocol: "chat", labelKey: "projects:modelDefaults.lanes.acp" },
];

export function initialProjectModelDefaults(
  defaults: DefaultModels | undefined,
): ProjectModelDefaultsValue {
  return {
    claude_code: defaults?.claude_code ?? "",
    codex: defaults?.codex ?? "",
    acp: defaults?.acp ?? "",
  };
}

export function projectModelDefaultsDirty(
  value: ProjectModelDefaultsValue,
  saved: DefaultModels | undefined,
): boolean {
  return (
    value.claude_code.trim() !== (saved?.claude_code ?? "") ||
    value.codex.trim() !== (saved?.codex ?? "") ||
    value.acp.trim() !== (saved?.acp ?? "")
  );
}

export function toProjectModelDefaultsPayload(value: ProjectModelDefaultsValue): DefaultModels {
  const next: DefaultModels = {};
  if (value.claude_code.trim()) next.claude_code = value.claude_code.trim();
  if (value.codex.trim()) next.codex = value.codex.trim();
  if (value.acp.trim()) next.acp = value.acp.trim();
  return next;
}

function protocolOptionsFor(
  items: readonly ModelKeyModel[] | undefined,
  protocol: LaneProtocol,
): Array<{ value: string; label: string }> {
  const bySlug = new Map<string, string>();
  for (const item of items ?? []) {
    if (item.protocol !== protocol || !item.slug) continue;
    if (bySlug.has(item.slug)) continue;
    const displayName = item.name?.trim();
    bySlug.set(
      item.slug,
      displayName && displayName !== item.slug ? `${displayName} (${item.slug})` : item.slug,
    );
  }
  return Array.from(bySlug.entries())
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([value, label]) => ({ value, label }));
}

type ProjectModelDefaultsFieldsProps = {
  tenant: string;
  projectId: string;
  value: ProjectModelDefaultsValue;
  disabled?: boolean;
  onChange: (next: ProjectModelDefaultsValue) => void;
};

export function ProjectModelDefaultsFields({
  tenant,
  projectId,
  value,
  disabled = false,
  onChange,
}: ProjectModelDefaultsFieldsProps) {
  const { t } = useTranslation(["projects", "common"]);
  const canEdit = useCan("project.manage", { projectId });
  const editable = canEdit && !disabled;

  const tenantDetail = useQuery(tenantQuery(tenant));
  const tenantDefaults = tenantDetail.data?.security_policy.model_gateway_default_models ?? {};

  const scopeKey = `${tenant}\0${projectId}`;
  const [openedScope, setOpenedScope] = useState<string | null>(null);
  const pickerOpened = openedScope === scopeKey;

  const modelsQuery = useQuery({
    ...myModelKeyModelsQuery(tenant, projectId),
    enabled: canEdit && pickerOpened,
  });

  const activatePicker = () => {
    if (!canEdit) return;
    if (!pickerOpened) {
      setOpenedScope(scopeKey);
      return;
    }
    if (modelsQuery.isError && !modelsQuery.isFetching) {
      void modelsQuery.refetch();
    }
  };

  const modelsLoading = canEdit && pickerOpened && modelsQuery.isFetching && !modelsQuery.data;
  const modelsError =
    canEdit && pickerOpened && modelsQuery.isError && !modelsQuery.isFetching
      ? modelsQuery.error
      : null;

  return (
    <div className="flex flex-col gap-4">
      {modelsError ? (
        <ErrorAlert error={modelsError} onRetry={() => void modelsQuery.refetch()} />
      ) : null}
      <div className="grid gap-4 sm:grid-cols-3" onFocusCapture={activatePicker}>
        {LANE_SPECS.map((lane) => {
          const laneValue = value[lane.key];
          const inherited = tenantDefaults[lane.key] ?? "";
          const label = t(lane.labelKey);
          const inheritLabel = inherited
            ? t("projects:modelDefaults.inherit", { value: inherited })
            : t("projects:modelDefaults.inheritAuto");
          const protocolOpts = protocolOptionsFor(modelsQuery.data?.items, lane.protocol);
          const hasCurrent = protocolOpts.some((opt) => opt.value === laneValue);
          const options = [
            { value: "", label: inheritLabel },
            ...(laneValue && !hasCurrent
              ? [
                  {
                    value: laneValue,
                    label: modelsQuery.isSuccess
                      ? t("projects:modelDefaults.unavailableOption", { value: laneValue })
                      : laneValue,
                  },
                ]
              : []),
            ...protocolOpts,
          ];
          return (
            <Field key={lane.key}>
              <FieldLabel>{label}</FieldLabel>
              <OptionSelect
                label={label}
                value={laneValue}
                disabled={!editable}
                searchable
                loading={modelsLoading}
                onOpenChange={(open) => {
                  if (open) activatePicker();
                }}
                options={options}
                onChange={(nextValue) => onChange({ ...value, [lane.key]: nextValue })}
              />
            </Field>
          );
        })}
      </div>
    </div>
  );
}

export function ProjectModelDefaultsCard({
  tenant,
  project,
  onDirtyChange,
}: {
  tenant: string;
  project: Project;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const { t } = useTranslation(["projects", "common"]);
  const queryClient = useQueryClient();
  const canEdit = useCan("project.manage", { projectId: project.id });
  const [value, setValue] = useState<ProjectModelDefaultsValue>(() =>
    initialProjectModelDefaults(project.model_gateway_defaults),
  );
  const dirty = projectModelDefaultsDirty(value, project.model_gateway_defaults);

  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);

  const save = useApiMutation({
    mutationFn: () =>
      api.projects.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project: project.id },
        body: { model_gateway_defaults: toProjectModelDefaultsPayload(value) },
      }),
    invalidateFilters: () => projectListAndPagesFilters(tenant),
    awaitInvalidation: false,
    onSuccess: async (updated) => {
      await upsertProjectInCache(queryClient, tenant, updated);
    },
    success: t("projects:updated"),
    toastError: false,
  });

  return (
    <Card data-testid="project-model-defaults">
      <CardHeader>
        <CardTitle>{t("projects:modelDefaults.title")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <ProjectModelDefaultsFields
          tenant={tenant}
          projectId={project.id}
          value={value}
          disabled={save.isPending}
          onChange={setValue}
        />
        {save.error ? <ErrorAlert error={save.error} /> : null}
      </CardContent>
      {canEdit ? (
        <CardFooter className="justify-end">
          <Button disabled={!dirty || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      ) : null}
    </Card>
  );
}
