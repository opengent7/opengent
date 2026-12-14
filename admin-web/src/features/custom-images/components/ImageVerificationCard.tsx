import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { instanceClassesQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  type CustomImage,
  customImageKeys,
  type ImageVerification,
} from "~/features/custom-images/api";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { ProjectMemberPicker } from "~/features/projects/components/ProjectMemberPicker";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type ImageVerificationCardProps = { tenant: string; image: CustomImage; readOnly?: boolean };

const DEFAULT_CLASS = "__default__";

export function ImageVerificationCard({
  tenant,
  image,
  readOnly = false,
}: ImageVerificationCardProps) {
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
  const classes = useQuery({
    ...instanceClassesQuery(tenant, projectId || undefined),
    enabled: Boolean(projectId) || !readOnly,
  });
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
    value.owner_id !== ""
      ? {
          project_id: projectId,
          owner_id: value.owner_id,
          ...(value.instance_class ? { instance_class: value.instance_class } : {}),
        }
      : fixedProject !== undefined && value.instance_class !== ""
        ? { instance_class: value.instance_class }
        : {};
  const dirty = JSON.stringify(value) !== JSON.stringify(initial);
  const valid =
    fixedProject !== undefined
      ? true
      : (value.project_id === "" && value.owner_id === "") ||
        (value.project_id !== "" && value.owner_id !== "");
  const save = useApiMutation({
    mutationFn: () =>
      api.customImages.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: image.id },
        body: { verification: next },
      }),
    invalidate: [customImageKeys.detail(tenant, image.id)],
    success: t("customImages:saved"),
    toastError: false,
  });
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("customImages:verification.settingsTitle")}</CardTitle>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          {error ? <ErrorAlert error={error} message={imageErrorMessage(error, "update")} /> : null}
          {projects.error || classes.error ? (
            <ErrorAlert error={projects.error ?? classes.error} />
          ) : null}
          {fixedProject === undefined ? (
            <Field>
              <FieldLabel>{t("customImages:verification.project")}</FieldLabel>
              <OptionSelect
                label={t("customImages:verification.project")}
                value={value.project_id || undefined}
                placeholder={t("customImages:verification.notSet")}
                options={projectOptions}
                disabled={readOnly || projects.isPending}
                onChange={(project_id) =>
                  setValue({ project_id, owner_id: "", instance_class: "" })
                }
              />
            </Field>
          ) : null}
          <Field>
            <div className="flex items-center gap-1.5">
              <FieldLabel>{t("customImages:verification.owner")}</FieldLabel>
              <HelpTip content={t("customImages:verification.ownerHelp")} />
            </div>
            <ProjectMemberPicker
              tenant={tenant}
              project={projectId}
              label={t("customImages:verification.owner")}
              value={value.owner_id}
              disabled={readOnly}
              placeholder={
                fixedProject !== undefined
                  ? t("customImages:verification.ownerDefault")
                  : t("customImages:verification.notSet")
              }
              onChange={(owner_id) => setValue({ ...value, owner_id })}
            />
          </Field>
          <Field>
            <FieldLabel>{t("customImages:verification.instanceClass")}</FieldLabel>
            <OptionSelect
              label={t("customImages:verification.instanceClass")}
              value={value.instance_class || DEFAULT_CLASS}
              options={classOptions}
              disabled={
                readOnly ||
                (fixedProject === undefined && value.owner_id === "") ||
                classes.isPending
              }
              onChange={(c) => setValue({ ...value, instance_class: c === DEFAULT_CLASS ? "" : c })}
            />
          </Field>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-between gap-2">
        <Button
          variant="ghost"
          disabled={
            readOnly ||
            (value.owner_id === "" && value.project_id === "" && value.instance_class === "")
          }
          onClick={() => setValue({ project_id: "", owner_id: "", instance_class: "" })}
        >
          {t("customImages:verification.clear")}
        </Button>
        <Button
          disabled={readOnly || !dirty || !valid || save.isPending}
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
