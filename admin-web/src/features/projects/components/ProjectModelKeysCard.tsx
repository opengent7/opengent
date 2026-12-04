import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { HelpTip } from "~/components/HelpTip";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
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

/**
 * 项目中谁能签发模型 API Key（D-084 第 151 项）：默认跟随租户策略；项目管理员可以收紧为只限项目管理员，租户策略只限项目管理员时
 * 放开给所有成员需要租户管理员，租户开启 model_virtual_key_project_admins_loosen 后项目管理员也可以（第 157 项，服务端校验）。
 */
export function ProjectModelKeysCard({ tenant, project }: { tenant: string; project: Project }) {
  const { t } = useTranslation(["gatewaySwitches", "common", "projects"]);
  const canEdit = useCan("project.manage", { projectId: project.id });
  const tenantPolicy = useQuery(tenantQuery(tenant)).data?.security_policy
    .model_virtual_key_issuers;
  const saved: Issuers = project.model_key_issuers ?? "inherit";
  const [value, setValue] = useState<Issuers>(saved);
  const save = useApiMutation({
    mutationFn: () =>
      api.projects.update({ path: { project: project.id }, body: { model_key_issuers: value } }),
    invalidate: [projectKeys.detail(tenant, project.id), projectKeys.list(tenant)],
    success: t("projects:updated"),
  });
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
        <CardDescription>{t("gatewaySwitches:project.description")}</CardDescription>
      </CardHeader>
      <CardContent>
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
            }))}
            onChange={(v) => {
              const next = ISSUERS.find((x) => x === v);
              if (next) setValue(next);
            }}
          />
        </Field>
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
