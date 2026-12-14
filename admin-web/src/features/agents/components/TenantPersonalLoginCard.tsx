import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ShieldAlertIcon, TriangleAlertIcon } from "lucide-react";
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
import { tenantProviderKeys, tenantProvidersQuery } from "~/features/agents/api";
import { tenantKeys, tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Tenant = components["schemas"]["Tenant"];
type TenantSecurityPolicy = components["schemas"]["TenantSecurityPolicy"];
type TenantProvider = components["schemas"]["TenantProvider"];
type ProviderDriverKind = components["schemas"]["ProviderDriverKind"];

type TenantPersonalLoginCardProps = {
  tenant: string;
};

function sameDriverSet(
  a: readonly ProviderDriverKind[],
  b: readonly ProviderDriverKind[],
): boolean {
  const sa = [...new Set(a)].sort();
  const sb = [...new Set(b)].sort();
  return sa.length === sb.length && sa.every((v, i) => v === sb[i]);
}

export function TenantPersonalLoginCard({ tenant }: TenantPersonalLoginCardProps) {
  const { t } = useTranslation("agents");
  const tenantRes = useQuery(tenantQuery(tenant));
  const providersRes = useQuery(tenantProvidersQuery(tenant));

  const platformEnabled = providersRes.data?.platform_personal_login_enabled ?? false;
  const platformAllowedDrivers = (
    providersRes.data?.platform_allowed_personal_login_drivers ?? []
  ).filter((d): d is ProviderDriverKind => d !== "acpRegistry");

  return (
    <Card data-testid="tenant-personal-login-card">
      <CardHeader>
        <CardTitle>{t("personalLogin.title")}</CardTitle>
        <CardDescription>{t("personalLogin.description")}</CardDescription>
      </CardHeader>
      {tenantRes.isPending || providersRes.isPending ? (
        <CardContent>
          <Skeleton className="h-44" />
        </CardContent>
      ) : tenantRes.isError ? (
        <CardContent>
          <ErrorAlert error={tenantRes.error} />
        </CardContent>
      ) : providersRes.isError ? (
        <CardContent>
          <ErrorAlert error={providersRes.error} />
        </CardContent>
      ) : (
        <TenantPersonalLoginForm
          key={JSON.stringify([
            tenantRes.data.security_policy,
            platformEnabled,
            platformAllowedDrivers,
          ])}
          tenant={tenant}
          tenantData={tenantRes.data}
          providers={providersRes.data.items}
          platformEnabled={platformEnabled}
          platformAllowedDrivers={platformAllowedDrivers}
        />
      )}
    </Card>
  );
}

type TenantPersonalLoginFormProps = {
  tenant: string;
  tenantData: Tenant;
  providers: TenantProvider[];
  platformEnabled: boolean;
  platformAllowedDrivers: ProviderDriverKind[];
};

export function TenantPersonalLoginForm({
  tenant,
  tenantData,
  providers,
  platformEnabled,
  platformAllowedDrivers,
}: TenantPersonalLoginFormProps) {
  const { t } = useTranslation(["agents", "common"]);
  const policy = tenantData.security_policy;
  const initialAllowPersonalLogin = policy.allow_personal_provider_login ?? false;
  const initialSelectedDrivers = (policy.personal_login_drivers ?? []).filter((d) =>
    platformAllowedDrivers.includes(d),
  );
  const initialAllowMemberRequests = policy.allow_member_provider_requests ?? true;

  const [allowPersonalLogin, setAllowPersonalLogin] = useState(initialAllowPersonalLogin);
  const [selectedDrivers, setSelectedDrivers] =
    useState<ProviderDriverKind[]>(initialSelectedDrivers);
  const [allowMemberRequests, setAllowMemberRequests] = useState(initialAllowMemberRequests);
  const [mutationError, setMutationError] = useState<unknown>(null);

  const providerByDriver = new Map<ProviderDriverKind, TenantProvider>();
  for (const item of providers) {
    if (item.driver !== "acpRegistry" && !providerByDriver.has(item.driver)) {
      providerByDriver.set(item.driver, item);
    }
  }

  const dirty =
    allowPersonalLogin !== initialAllowPersonalLogin ||
    !sameDriverSet(selectedDrivers, initialSelectedDrivers) ||
    allowMemberRequests !== initialAllowMemberRequests;

  const invalidateKeys = [
    tenantKeys.detail(tenant),
    ...(tenantData.slug !== tenant ? [tenantKeys.detail(tenantData.slug)] : []),
    tenantProviderKeys.all(tenant),
  ];

  const save = useApiMutation({
    mutationFn: () => {
      const body: TenantSecurityPolicy = {
        ...tenantData.security_policy,
        allow_member_provider_requests: allowMemberRequests,
      };
      if (platformEnabled) {
        body.allow_personal_provider_login = allowPersonalLogin;
        body.personal_login_drivers = allowPersonalLogin
          ? selectedDrivers.filter((d) => platformAllowedDrivers.includes(d))
          : [];
      } else if (!allowPersonalLogin) {
        body.allow_personal_provider_login = false;
        body.personal_login_drivers = [];
      } else {
        // 平台总闸门关闭且租户历史仍为开启时，仅更新成员申请开关，避免触发平台下限校验错误。
        delete body.allow_personal_provider_login;
        delete body.personal_login_drivers;
      }
      return api.tenants.setSecurityPolicy({
        path: { tenant: tenantData.slug },
        body,
      });
    },
    invalidate: invalidateKeys,
    success: t("agents:personalLogin.saved"),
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

          {!platformEnabled ? (
            <Alert data-testid="platform-personal-login-disabled-banner">
              <TriangleAlertIcon className="text-warning-foreground" />
              <AlertTitle>{t("agents:personalLogin.platformDisabledTitle")}</AlertTitle>
              <AlertDescription className="flex flex-col gap-1">
                <span>{t("agents:personalLogin.platformDisabledDescription")}</span>
                {initialAllowPersonalLogin ? (
                  <span>{t("agents:personalLogin.platformDisabledCanTurnOff")}</span>
                ) : null}
              </AlertDescription>
            </Alert>
          ) : null}

          <Alert data-testid="tenant-personal-login-compliance-notice">
            <ShieldAlertIcon className="text-warning-foreground" />
            <AlertTitle>{t("agents:personalLogin.complianceTitle")}</AlertTitle>
            <AlertDescription>{t("agents:personalLogin.complianceNotice")}</AlertDescription>
          </Alert>

          <Field orientation="horizontal">
            <Switch
              id="tenant-allow-personal-login"
              checked={allowPersonalLogin}
              disabled={save.isPending || (!platformEnabled && !allowPersonalLogin)}
              onCheckedChange={(checked) => {
                setAllowPersonalLogin(checked);
                if (!checked && !platformEnabled) {
                  setSelectedDrivers([]);
                }
              }}
            />
            <FieldContent>
              <FieldLabel htmlFor="tenant-allow-personal-login">
                {t("agents:personalLogin.allowPersonalLogin")}
              </FieldLabel>
              <FieldDescription>
                {t("agents:personalLogin.allowPersonalLoginHelp")}
              </FieldDescription>
            </FieldContent>
          </Field>

          <div className="flex flex-col gap-3 border-t pt-4">
            <div className="flex flex-col gap-1">
              <span className="text-xs font-medium text-foreground">
                {t("agents:personalLogin.driversLabel")}
              </span>
              <p className="text-xs text-muted-foreground">
                {t("agents:personalLogin.driversDescription")}
              </p>
            </div>

            {platformAllowedDrivers.length === 0 ? (
              <p className="text-xs text-muted-foreground">
                {t("agents:personalLogin.driversEmpty")}
              </p>
            ) : (
              <div className="grid gap-2 sm:grid-cols-2">
                {platformAllowedDrivers.map((driver) => {
                  const meta = providerByDriver.get(driver);
                  const displayName = meta?.display_name ?? driver;
                  const domains = meta?.personal_login_egress_domains ?? [];
                  const id = `tenant-personal-login-driver-${driver}`;
                  return (
                    <Field
                      key={driver}
                      orientation="horizontal"
                      data-testid={`tenant-personal-login-driver-${driver}`}
                      className="rounded-lg border bg-card p-3"
                    >
                      <Checkbox
                        id={id}
                        checked={selectedDrivers.includes(driver)}
                        disabled={save.isPending || !platformEnabled}
                        onCheckedChange={(value) => toggleDriver(driver, value === true)}
                      />
                      <FieldContent>
                        <FieldLabel htmlFor={id} className="flex flex-wrap items-center gap-2">
                          <span>{displayName}</span>
                          <Badge variant="outline" className="font-mono text-xs font-normal">
                            {driver}
                          </Badge>
                        </FieldLabel>
                        {domains.length > 0 ? (
                          <FieldDescription className="font-mono break-words">
                            {t("agents:personalLogin.egressDomains", {
                              domains: domains.join(", "),
                            })}
                          </FieldDescription>
                        ) : null}
                      </FieldContent>
                    </Field>
                  );
                })}
              </div>
            )}
          </div>

          <div className="border-t pt-4">
            <Field orientation="horizontal">
              <Switch
                id="tenant-allow-member-provider-requests"
                checked={allowMemberRequests}
                disabled={save.isPending}
                onCheckedChange={setAllowMemberRequests}
              />
              <FieldContent>
                <FieldLabel htmlFor="tenant-allow-member-provider-requests">
                  {t("agents:personalLogin.allowMemberRequests")}
                </FieldLabel>
                <FieldDescription>
                  {t("agents:personalLogin.allowMemberRequestsHelp")}
                </FieldDescription>
              </FieldContent>
            </Field>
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
