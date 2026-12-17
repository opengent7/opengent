import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { useCan } from "~/features/access/useCan";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { projectKeys } from "~/features/projects/api";
import { tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Project = components["schemas"]["Project"];
type Issuers = NonNullable<Project["model_key_issuers"]>;
const ISSUERS = ["inherit", "all_members", "project_admins"] as const satisfies readonly Issuers[];

export function ProjectModelKeysCard({
  tenant,
  project,
  onDirtyChange,
}: {
  tenant: string;
  project: Project;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const { t } = useTranslation(["gatewaySwitches", "common", "projects"]);
  const canEdit = useCan("project.manage", { projectId: project.id });
  const isTenantAdmin = useCan("settings.view");
  const tenantRes = useQuery(tenantQuery(tenant));
  const securityPolicy = tenantRes.data?.security_policy;
  const tenantPolicy = securityPolicy?.model_virtual_key_issuers;
  const canLoosen =
    isTenantAdmin ||
    tenantPolicy !== "project_admins" ||
    Boolean(securityPolicy?.model_virtual_key_project_admins_loosen);
  const saved: Issuers = project.model_key_issuers ?? "inherit";
  const [value, setValue] = useState<Issuers>(saved);
  const dirty = value !== saved;
  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);
  const save = useApiMutation({
    mutationFn: () =>
      api.projects.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project: project.id },
        body: { model_key_issuers: value },
      }),
    invalidate: [projectKeys.detail(tenant, project.id), projectKeys.list(tenant)],
    success: t("projects:updated"),
    toastError: false,
  });
  if (securityPolicy && !securityPolicy.allow_model_virtual_keys && saved === "inherit") {
    return null;
  }
  const policyLabel = t(
    tenantPolicy === "project_admins"
      ? "gatewaySwitches:modelKeys.projectAdmins"
      : "gatewaySwitches:modelKeys.allMembers",
  );
  const label = t("gatewaySwitches:project.label");
  return (
    <Card data-testid="project-model-keys">
      <CardHeader>
        <CardTitle>{t("gatewaySwitches:project.title")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel>{label}</FieldLabel>
            <HelpTip content={t("gatewaySwitches:project.help")} />
          </div>
          <OptionSelect
            label={label}
            value={value}
            disabled={!canEdit}
            options={ISSUERS.map((v) => ({
              value: v,
              label:
                v === "inherit"
                  ? t("gatewaySwitches:project.inherit", { value: policyLabel })
                  : t(
                      v === "all_members"
                        ? "gatewaySwitches:modelKeys.allMembers"
                        : "gatewaySwitches:modelKeys.projectAdmins",
                    ),
              disabled: v === "all_members" && !canLoosen && saved !== "all_members",
            }))}
            onChange={(v) => {
              const next = ISSUERS.find((x) => x === v);
              if (next) setValue(next);
            }}
          />
        </Field>
        {save.error ? <ErrorAlert error={save.error} /> : null}
      </CardContent>
      {canEdit ? (
        <CardFooter className="justify-end">
          <Button disabled={value === saved || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      ) : null}
    </Card>
  );
}
