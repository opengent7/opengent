import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import {
  platformKeys,
  platformProviderPolicyQuery,
  providerDefinitionsQuery,
} from "~/features/platform/api";
import { SettingsCardForm } from "~/features/platform/components/SettingsCardForm";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { sameSet } from "~/lib/utils";

type PlatformProviderPolicy = components["schemas"]["PlatformProviderPolicy"];
type ProviderDefinition = components["schemas"]["ProviderDefinition"];
type ProviderDriverKind = components["schemas"]["ProviderDriverKind"];

export function PlatformProviderPolicyCard() {
  const { t } = useTranslation("platform");
  const policyQuery = useQuery(platformProviderPolicyQuery());
  const defsQuery = useQuery(providerDefinitionsQuery());

  return (
    <Card data-testid="platform-provider-policy-card">
      <CardHeader>
        <CardTitle>{t("providerPolicy.title")}</CardTitle>
      </CardHeader>
      {policyQuery.isPending || defsQuery.isPending ? (
        <CardContent>
          <Skeleton className="h-40" />
        </CardContent>
      ) : policyQuery.isError ? (
        <CardContent>
          <ErrorAlert error={policyQuery.error} onRetry={() => void policyQuery.refetch()} />
        </CardContent>
      ) : defsQuery.isError ? (
        <CardContent>
          <ErrorAlert error={defsQuery.error} onRetry={() => void defsQuery.refetch()} />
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
  const [confirmDisable, setConfirmDisable] = useState(false);

  const dirty =
    allowPersonalLogin !== policy.allow_personal_provider_login ||
    !sameSet(selectedDrivers, initialDrivers);
  const showDrivers = allowPersonalLogin || selectedDrivers.length > 0;
  const noDriversSelectedWhenOn = allowPersonalLogin && selectedDrivers.length === 0;
  const disablingActivePolicy = policy.allow_personal_provider_login && !allowPersonalLogin;

  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateProviderPolicy({
        body: {
          allow_personal_provider_login: allowPersonalLogin,
          allowed_personal_login_drivers: selectedDrivers,
        },
      }),
    invalidate: [platformKeys.providerPolicy()],
    invalidateFilters: () => [
      {
        queryKey: tenantKeys.root,
        predicate: ({ queryKey }) =>
          queryKey[2] === "detail" ||
          queryKey[2] === "tenant-providers" ||
          queryKey[2] === "tenant-agents" ||
          queryKey[2] === "provider-requests",
      },
    ],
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

  const handleReset = () => {
    setAllowPersonalLogin(policy.allow_personal_provider_login);
    setSelectedDrivers(initialDrivers);
    save.reset();
  };

  return (
    <>
      <SettingsCardForm
        canSave={dirty && !noDriversSelectedWhenOn}
        canReset={dirty}
        saving={save.isPending}
        error={confirmDisable ? null : save.error}
        onSave={() => {
          if (disablingActivePolicy) {
            save.reset();
            setConfirmDisable(true);
            return;
          }
          save.mutate();
        }}
        onReset={handleReset}
      >
        <FieldGroup>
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

          {showDrivers ? (
            <div className="flex flex-col gap-3 border-t pt-4">
              <div className="flex flex-wrap items-start justify-between gap-2">
                <div className="flex flex-col gap-0.5">
                  <span className="text-xs font-medium text-foreground">
                    {t("platform:providerPolicy.driversLabel")}
                  </span>
                  <p className="text-xs text-muted-foreground">
                    {allowPersonalLogin
                      ? t("platform:providerPolicy.driversDescription")
                      : t("platform:providerPolicy.driversDisabledHint")}
                  </p>
                </div>
                {capableDrivers.length > 0 && allowPersonalLogin ? (
                  <div className="flex items-center gap-1.5">
                    <Button
                      type="button"
                      size="xs"
                      variant="outline"
                      disabled={save.isPending || selectedDrivers.length === capableDrivers.length}
                      onClick={() => setSelectedDrivers(capableDrivers.map((d) => d.driver))}
                    >
                      {t("platform:providerPolicy.selectAll")}
                    </Button>
                    <Button
                      type="button"
                      size="xs"
                      variant="ghost"
                      disabled={save.isPending || selectedDrivers.length === 0}
                      onClick={() => setSelectedDrivers([])}
                    >
                      {t("platform:providerPolicy.clearAll")}
                    </Button>
                  </div>
                ) : null}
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
                        className="rounded-lg bg-muted/30 p-3"
                      >
                        <Checkbox
                          id={id}
                          checked={checked}
                          disabled={!allowPersonalLogin || save.isPending}
                          onCheckedChange={(value) => toggleDriver(def.driver, value === true)}
                        />
                        <FieldContent>
                          <FieldLabel htmlFor={id} className="flex flex-wrap items-baseline gap-2">
                            <span>{def.display_name}</span>
                            {def.driver !== def.display_name ? (
                              <span className="font-mono text-xs font-normal text-muted-foreground">
                                {def.driver}
                              </span>
                            ) : null}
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

              {noDriversSelectedWhenOn ? (
                <FieldError>{t("platform:providerPolicy.noDriversSelectedError")}</FieldError>
              ) : null}
            </div>
          ) : (
            <p className="text-xs text-muted-foreground">
              {t("platform:providerPolicy.driversDisabledHint")}
            </p>
          )}
        </FieldGroup>
      </SettingsCardForm>
      <ConfirmDialog
        open={confirmDisable}
        onOpenChange={(open) => {
          setConfirmDisable(open);
          if (!open) save.reset();
        }}
        title={t("platform:providerPolicy.disableTitle")}
        description={t("platform:providerPolicy.disableDescription")}
        error={save.error ? <ErrorAlert error={save.error} /> : null}
        confirmLabel={t("platform:providerPolicy.confirmDisable")}
        destructive
        onConfirm={() => save.mutateAsync()}
      />
    </>
  );
}
