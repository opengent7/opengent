import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { useCan } from "~/features/access/useCan";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { allRouteGroupsQuery } from "~/features/model-gateway/api";
import { projectKeys } from "~/features/projects/api";
import { tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Project = components["schemas"]["Project"];
type DefaultModels = components["schemas"]["ModelGatewayDefaultModels"];

export function ProjectModelDefaultsCard({
  tenant,
  project,
  onDirtyChange,
}: {
  tenant: string;
  project: Project;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const { t } = useTranslation(["projects", "modelGateway", "common"]);
  const canEdit = useCan("project.manage", { projectId: project.id });
  const canListRoutes = useCan("model_gateway.manage");

  const tenantDetail = useQuery(tenantQuery(tenant));
  const tenantDefaults = tenantDetail.data?.security_policy.model_gateway_default_models ?? {};
  const [openedTenant, setOpenedTenant] = useState<string | null>(null);
  const pickerOpened = openedTenant === tenant;
  const routeGroupsQuery = useQuery({
    ...allRouteGroupsQuery(tenant),
    enabled: canListRoutes && canEdit && pickerOpened,
  });
  const activatePicker = () => {
    if (!canListRoutes || !canEdit) return;
    if (!pickerOpened) {
      setOpenedTenant(tenant);
      return;
    }
    if (routeGroupsQuery.isError && !routeGroupsQuery.isFetching) {
      void routeGroupsQuery.refetch();
    }
  };
  const groupsLoading =
    canListRoutes &&
    canEdit &&
    pickerOpened &&
    routeGroupsQuery.isFetching &&
    !routeGroupsQuery.data;
  const groupsError =
    canListRoutes &&
    canEdit &&
    pickerOpened &&
    routeGroupsQuery.isError &&
    !routeGroupsQuery.isFetching
      ? routeGroupsQuery.error
      : null;

  const saved = project.model_gateway_defaults ?? {};
  const [claudeCode, setClaudeCode] = useState(saved.claude_code ?? "");
  const [codex, setCodex] = useState(saved.codex ?? "");
  const [acp, setAcp] = useState(saved.acp ?? "");

  const dirty =
    claudeCode.trim() !== (saved.claude_code ?? "") ||
    codex.trim() !== (saved.codex ?? "") ||
    acp.trim() !== (saved.acp ?? "");

  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);

  const save = useApiMutation({
    mutationFn: () => {
      const next: DefaultModels = {};
      if (claudeCode.trim()) next.claude_code = claudeCode.trim();
      if (codex.trim()) next.codex = codex.trim();
      if (acp.trim()) next.acp = acp.trim();
      return api.projects.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project: project.id },
        body: { model_gateway_defaults: next },
      });
    },
    invalidate: [projectKeys.detail(tenant, project.id), projectKeys.list(tenant)],
    success: t("projects:updated"),
    toastError: false,
  });

  const availableSlugs = Array.from(
    new Set(
      (routeGroupsQuery.data ?? [])
        .filter(
          (g) =>
            g.status === "published" &&
            (g.allowed_project_ids.length === 0 || g.allowed_project_ids.includes(project.id)),
        )
        .map((g) => g.model_slug),
    ),
  ).sort();

  const lanes: {
    key: "claude_code" | "codex" | "acp";
    label: string;
    value: string;
    onChange: (v: string) => void;
    inherited: string;
  }[] = [
    {
      key: "claude_code",
      label: t("modelGateway:defaultModels.claudeCode"),
      value: claudeCode,
      onChange: setClaudeCode,
      inherited: tenantDefaults.claude_code ?? "",
    },
    {
      key: "codex",
      label: t("modelGateway:defaultModels.codex"),
      value: codex,
      onChange: setCodex,
      inherited: tenantDefaults.codex ?? "",
    },
    {
      key: "acp",
      label: t("modelGateway:defaultModels.acp"),
      value: acp,
      onChange: setAcp,
      inherited: tenantDefaults.acp ?? "",
    },
  ];

  return (
    <Card data-testid="project-model-defaults">
      <CardHeader>
        <CardTitle>{t("projects:modelDefaults.title")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {groupsError ? (
          <ErrorAlert error={groupsError} onRetry={() => void routeGroupsQuery.refetch()} />
        ) : null}
        <div className="grid gap-4 sm:grid-cols-3" onFocusCapture={activatePicker}>
          {lanes.map((lane) => {
            const inheritLabel = lane.inherited
              ? t("projects:modelDefaults.inherit", { value: lane.inherited })
              : t("projects:modelDefaults.inheritAuto");
            if (canListRoutes) {
              const slugs =
                lane.value && !availableSlugs.includes(lane.value)
                  ? [lane.value, ...availableSlugs]
                  : availableSlugs;
              return (
                <Field key={lane.key}>
                  <FieldLabel>{lane.label}</FieldLabel>
                  <OptionSelect
                    label={lane.label}
                    value={lane.value}
                    disabled={!canEdit}
                    searchable
                    loading={groupsLoading}
                    onOpenChange={(open) => {
                      if (open) activatePicker();
                    }}
                    options={[
                      { value: "", label: inheritLabel },
                      ...slugs.map((slug) => ({ value: slug, label: slug })),
                    ]}
                    onChange={lane.onChange}
                  />
                </Field>
              );
            }
            return (
              <Field key={lane.key}>
                <FieldLabel htmlFor={`proj-default-${lane.key}`}>{lane.label}</FieldLabel>
                <Input
                  id={`proj-default-${lane.key}`}
                  value={lane.value}
                  disabled={!canEdit}
                  onChange={(e) => lane.onChange(e.target.value)}
                  placeholder={
                    lane.inherited
                      ? t("projects:modelDefaults.placeholder", { value: lane.inherited })
                      : t("projects:modelDefaults.placeholderAuto")
                  }
                />
              </Field>
            );
          })}
        </div>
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
