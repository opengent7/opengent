import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage, isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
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
  pool: boolean;
};

function builderErrorMessage(err: unknown): string {
  if (isApiError(err, "INVALID_STATE")) return i18n.t("machines:builder.errors.INVALID_STATE");
  return errorMessage(err);
}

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
    invalidate: [machineKeys.target(tenant, target.id), machineKeys.targetLists(tenant)],
    success: t("machines:builder.saved"),
    toastError: false,
  });
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("machines:builder.title")}</CardTitle>
      </CardHeader>
      <CardContent>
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
      <CardFooter className="justify-end">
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
