import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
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
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { instanceClassesQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  type CustomImage,
  customImageKeys,
  type ImageVerification,
} from "~/features/custom-images/api";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { projectMembersQuery } from "~/features/projects/api";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type ImageVerificationCardProps = { tenant: string; image: CustomImage };

const DEFAULT_CLASS = "__default__";

/**
 * 在线验证设置（plan-custom-images.md 6.3）：验证实例所在的项目、所有者（该项目的成员）与规格（缺省为项目默认规格）。
 * 项目与所有者同时设置或同时为空；未设置时项目自用镜像用该项目与构建发起人验证，租户公用镜像跳过在线验证。
 */
export function ImageVerificationCard({ tenant, image }: ImageVerificationCardProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const initial: Required<ImageVerification> = {
    project_id: image.verification.project_id ?? "",
    owner_id: image.verification.owner_id ?? "",
    instance_class: image.verification.instance_class ?? "",
  };
  const [value, setValue] = useState(initial);
  const [error, setError] = useState<unknown>(null);
  const fixedProject = image.scope === "project" ? image.project_id : undefined;
  const projectId = fixedProject ?? value.project_id;
  const projects = useQuery(tenantProjectsQuery(tenant));
  const members = useQuery({
    ...projectMembersQuery(tenant, projectId),
    enabled: projectId !== "",
  });
  const classes = useQuery(instanceClassesQuery(tenant));
  const projectOptions = (projects.data ?? [])
    .filter(
      (p) =>
        p.status === "active" &&
        (image.allowed_project_ids.length === 0 || image.allowed_project_ids.includes(p.id)),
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
  const next: ImageVerification =
    value.owner_id === ""
      ? {}
      : {
          project_id: projectId,
          owner_id: value.owner_id,
          ...(value.instance_class ? { instance_class: value.instance_class } : {}),
        };
  const dirty = JSON.stringify(value) !== JSON.stringify(initial);
  // 项目与所有者同时设置或同时为空（规格依赖两者）。
  const valid =
    (value.owner_id === "" && (fixedProject !== undefined || value.project_id === "")) ||
    (projectId !== "" && value.owner_id !== "");
  const save = useApiMutation({
    mutationFn: () =>
      api.customImages.update({ path: { custom_image: image.id }, body: { verification: next } }),
    invalidate: [customImageKeys.detail(tenant, image.id)],
    success: t("customImages:saved"),
    error: (err) => imageErrorMessage(err, "update"),
  });
  return (
    <Card className="max-w-2xl">
      <CardHeader>
        <CardTitle>{t("customImages:verification.settingsTitle")}</CardTitle>
        <CardDescription>
          {image.scope === "project"
            ? t("customImages:verification.settingsHelpProject")
            : t("customImages:verification.settingsHelpTenant")}
        </CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          {error ? <ErrorAlert error={error} message={imageErrorMessage(error, "update")} /> : null}
          {projects.error || members.error || classes.error ? (
            <ErrorAlert error={projects.error ?? members.error ?? classes.error} />
          ) : null}
          {fixedProject === undefined ? (
            <Field>
              <FieldLabel>{t("customImages:verification.project")}</FieldLabel>
              <OptionSelect
                label={t("customImages:verification.project")}
                value={value.project_id || undefined}
                placeholder={t("customImages:verification.notSet")}
                options={projectOptions}
                disabled={projects.isPending}
                onChange={(project_id) =>
                  setValue({ project_id, owner_id: "", instance_class: "" })
                }
              />
            </Field>
          ) : null}
          <Field>
            <FieldLabel>{t("customImages:verification.owner")}</FieldLabel>
            <OptionSelect
              label={t("customImages:verification.owner")}
              value={value.owner_id || undefined}
              placeholder={
                fixedProject !== undefined
                  ? t("customImages:verification.ownerDefault")
                  : t("customImages:verification.notSet")
              }
              options={(members.data?.items ?? []).map((m) => ({
                value: m.user_id,
                label: `${m.name} (${m.email})`,
              }))}
              disabled={projectId === "" || members.isPending}
              onChange={(owner_id) => setValue({ ...value, owner_id })}
            />
            <FieldDescription>{t("customImages:verification.ownerHelp")}</FieldDescription>
          </Field>
          <Field>
            <FieldLabel>{t("customImages:verification.instanceClass")}</FieldLabel>
            <OptionSelect
              label={t("customImages:verification.instanceClass")}
              value={value.instance_class || DEFAULT_CLASS}
              options={classOptions}
              disabled={value.owner_id === "" || classes.isPending}
              onChange={(c) => setValue({ ...value, instance_class: c === DEFAULT_CLASS ? "" : c })}
            />
          </Field>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-between gap-2 pt-4">
        <Button
          variant="ghost"
          disabled={value.owner_id === "" && value.project_id === ""}
          onClick={() => setValue({ project_id: "", owner_id: "", instance_class: "" })}
        >
          {t("customImages:verification.clear")}
        </Button>
        <Button
          disabled={!dirty || !valid || save.isPending}
          onClick={() => {
            setError(null);
            save.mutate(undefined, { onError: setError });
          }}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
