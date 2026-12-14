import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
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
import {
  platformKeys,
  platformProviderPolicyQuery,
  providerDefinitionsQuery,
} from "~/features/platform/api";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type PlatformProviderPolicy = components["schemas"]["PlatformProviderPolicy"];
type ProviderDefinition = components["schemas"]["ProviderDefinition"];
type ProviderDriverKind = components["schemas"]["ProviderDriverKind"];

function sameDriverSet(
  a: readonly ProviderDriverKind[],
  b: readonly ProviderDriverKind[],
): boolean {
  const sa = [...new Set(a)].sort();
  const sb = [...new Set(b)].sort();
  return sa.length === sb.length && sa.every((v, i) => v === sb[i]);
}

export function PlatformProviderPolicyCard() {
  const { t } = useTranslation("platform");
  const policyQuery = useQuery(platformProviderPolicyQuery());
  const defsQuery = useQuery(providerDefinitionsQuery());

  return (
    <Card data-testid="platform-provider-policy-card">
      <CardHeader>
        <CardTitle>{t("providerPolicy.title")}</CardTitle>
        <CardDescription>{t("providerPolicy.description")}</CardDescription>
      </CardHeader>
      {policyQuery.isPending || defsQuery.isPending ? (
        <CardContent>
          <Skeleton className="h-40" />
        </CardContent>
      ) : policyQuery.isError ? (
        <CardContent>
          <ErrorAlert error={policyQuery.error} />
        </CardContent>
      ) : defsQuery.isError ? (
        <CardContent>
          <ErrorAlert error={defsQuery.error} />
        </CardContent>
      ) : (
        <PlatformProviderPolicyForm
          key={JSON.stringify(policyQuery.data)}
          policy={policyQuery.data}
          definitions={defsQuery.data.items}
        />
      )}
    </Card>
  );
}

type PlatformProviderPolicyFormProps = {
  policy: PlatformProviderPolicy;
  definitions: ProviderDefinition[];
};

export function PlatformProviderPolicyForm({
  policy,
  definitions,
}: PlatformProviderPolicyFormProps) {
  const { t } = useTranslation(["platform", "common"]);
  const capableDrivers = definitions.filter(
    (d) => d.supports_personal_login && d.driver !== "acpRegistry",
  );
  const initialDrivers = (policy.allowed_personal_login_drivers ?? []).filter(
    (d) => d !== "acpRegistry",
  );

  const [allowPersonalLogin, setAllowPersonalLogin] = useState(
    policy.allow_personal_provider_login,
  );
  const [selectedDrivers, setSelectedDrivers] = useState<ProviderDriverKind[]>(initialDrivers);
  const [mutationError, setMutationError] = useState<unknown>(null);

  const dirty =
    allowPersonalLogin !== policy.allow_personal_provider_login ||
    !sameDriverSet(selectedDrivers, initialDrivers);

  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateProviderPolicy({
        body: {
          allow_personal_provider_login: allowPersonalLogin,
          allowed_personal_login_drivers: selectedDrivers,
        },
      }),
    invalidate: [platformKeys.providerPolicy(), tenantKeys.root],
    success: t("platform:providerPolicy.saved"),
    toastError: false,
  });

  const toggleDriver = (driver: ProviderDriverKind, checked: boolean) => {
    setSelectedDrivers((prev) =>
      checked
        ? prev.includes(driver)
          ? prev
          : [...prev, driver]
        : prev.filter((item) => item !== driver),
    );
  };

  return (
    <>
      <CardContent>
        <FieldGroup>
          {mutationError ? <ErrorAlert error={mutationError} /> : null}

          <Alert data-testid="platform-provider-policy-warning">
            <TriangleAlertIcon className="text-warning-foreground" />
            <AlertTitle>{t("platform:providerPolicy.warningTitle")}</AlertTitle>
            <AlertDescription>{t("platform:providerPolicy.warningDescription")}</AlertDescription>
          </Alert>

          <Field orientation="horizontal">
            <Switch
              id="platform-allow-personal-login"
              checked={allowPersonalLogin}
              disabled={save.isPending}
              onCheckedChange={setAllowPersonalLogin}
            />
            <FieldContent>
              <FieldLabel htmlFor="platform-allow-personal-login">
                {t("platform:providerPolicy.masterSwitch")}
              </FieldLabel>
              <FieldDescription>{t("platform:providerPolicy.masterSwitchHelp")}</FieldDescription>
            </FieldContent>
          </Field>

          <div className="flex flex-col gap-3 border-t pt-4">
            <div className="flex flex-col gap-1">
              <span className="text-xs font-medium text-foreground">
                {t("platform:providerPolicy.driversLabel")}
              </span>
              <p className="text-xs text-muted-foreground">
                {allowPersonalLogin
                  ? t("platform:providerPolicy.driversDescription")
                  : t("platform:providerPolicy.driversDisabledHint")}
              </p>
            </div>

            {capableDrivers.length === 0 ? (
              <p className="text-xs text-muted-foreground">
                {t("platform:providerPolicy.driversEmpty")}
              </p>
            ) : (
              <div className="grid gap-2 sm:grid-cols-2">
                {capableDrivers.map((def) => {
                  const id = `platform-personal-login-driver-${def.driver}`;
                  const checked = selectedDrivers.includes(def.driver);
                  const domains = def.personal_login_egress_domains ?? [];
                  return (
                    <Field
                      key={def.driver}
                      orientation="horizontal"
                      data-testid={`platform-driver-option-${def.driver}`}
                      className="rounded-lg border bg-card p-3"
                    >
                      <Checkbox
                        id={id}
                        checked={checked}
                        disabled={!allowPersonalLogin || save.isPending}
                        onCheckedChange={(value) => toggleDriver(def.driver, value === true)}
                      />
                      <FieldContent>
                        <FieldLabel htmlFor={id} className="flex flex-wrap items-center gap-2">
                          <span>{def.display_name}</span>
                          <Badge variant="outline" className="font-mono text-xs font-normal">
                            {def.driver}
                          </Badge>
                        </FieldLabel>
                        <FieldDescription className="font-mono break-words">
                          {domains.length > 0
                            ? t("platform:providerPolicy.egressDomains", {
                                domains: domains.join(", "),
                              })
                            : t("platform:providerPolicy.noEgressDomains")}
                        </FieldDescription>
                      </FieldContent>
                    </Field>
                  );
                })}
              </div>
            )}
          </div>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={!dirty || save.isPending}
          onClick={() => {
            setMutationError(null);
            save.mutate(undefined, { onError: setMutationError });
          }}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </>
  );
}
