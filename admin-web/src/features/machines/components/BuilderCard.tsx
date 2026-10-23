import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage, isApiError } from "~/api/errors";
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
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { machineKeys, tenantHeaders } from "~/features/machines/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { i18n } from "~/i18n";

type Target = components["schemas"]["Target"];
type Role = NonNullable<Target["role"]>;

type BuilderCardProps = {
  tenant: string;
  target: Target;
  /** 资源池机器（平台区）：设置构建机角色；租户机器：设置兼作本租户构建机。 */
  pool: boolean;
};

/** 构建机设置的错误文案：INVALID_STATE 在设为构建机时表示机器上仍有实例。 */
function builderErrorMessage(err: unknown): string {
  if (isApiError(err, "INVALID_STATE")) return i18n.t("machines:builder.errors.INVALID_STATE");
  return errorMessage(err);
}

/**
 * 自定义镜像构建机（plan-custom-images.md 4.2，只限超级管理员）：资源池中的 Docker 机器与 K8s / K3s 集群可设为构建机
 * （之后只执行构建、不再运行实例）；单租户部署可让租户的这类机器兼作本租户的构建机（需要部署允许租户构建机）。
 */
export function BuilderCard({ tenant, target, pool }: BuilderCardProps) {
  const { t } = useTranslation(["machines", "common"]);
  const [role, setRole] = useState<Role>(target.role ?? "instances");
  const [buildEnabled, setBuildEnabled] = useState(target.build_enabled ?? false);
  const [error, setError] = useState<unknown>(null);
  const changed = pool
    ? role !== (target.role ?? "instances")
    : buildEnabled !== (target.build_enabled ?? false);
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.update({
        path: { target: target.id },
        headers: tenantHeaders(tenant),
        body: pool ? { role } : { build_enabled: buildEnabled },
      }),
    invalidate: [machineKeys.targets(tenant)],
    success: t("machines:builder.saved"),
    error: builderErrorMessage,
  });
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("machines:builder.title")}</CardTitle>
        <CardDescription>
          {pool ? t("machines:builder.poolDescription") : t("machines:builder.tenantDescription")}
        </CardDescription>
      </CardHeader>
      <CardContent className="pt-4">
        <FieldGroup>
          {error ? <ErrorAlert error={error} message={builderErrorMessage(error)} /> : null}
          {target.type === "kubernetes" ? (
            <FieldDescription>{t("machines:builder.kubernetesHelp")}</FieldDescription>
          ) : null}
          {pool ? (
            <Field>
              <FieldLabel>{t("machines:builder.role")}</FieldLabel>
              <ToggleGroup
                variant="outline"
                aria-label={t("machines:builder.role")}
                value={[role]}
                onValueChange={(v) => {
                  const next = v[0] as Role | undefined;
                  if (next) setRole(next);
                }}
              >
                <ToggleGroupItem value="instances">
                  {t("machines:builder.roles.instances")}
                </ToggleGroupItem>
                <ToggleGroupItem value="builder">
                  {t("machines:builder.roles.builder")}
                </ToggleGroupItem>
              </ToggleGroup>
              <FieldDescription>{t(`machines:builder.roleHelp.${role}`)}</FieldDescription>
            </Field>
          ) : (
            <Field orientation="horizontal">
              <Switch
                id="target-build-enabled"
                checked={buildEnabled}
                onCheckedChange={setBuildEnabled}
              />
              <FieldContent>
                <FieldLabel htmlFor="target-build-enabled">
                  {t("machines:builder.buildEnabled")}
                </FieldLabel>
                <FieldDescription>{t("machines:builder.buildEnabledHelp")}</FieldDescription>
              </FieldContent>
            </Field>
          )}
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end pt-4">
        <Button
          disabled={!changed || save.isPending}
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
