import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { publicBrandingQuery } from "~/features/auth/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { DesktopReleasesSection } from "~/features/desktop-releases/components/DesktopReleasesSection";
import { platformKeys, systemSettingsQuery } from "~/features/platform/api";
import { envDomainIsLocalOnPublicSite, sharesSite } from "~/features/platform/sameSite";
import { BrandingFields, brandingValid } from "~/features/settings/components/BrandingFields";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneOptions } from "~/hooks/useTimeZoneLabel";
import { LOCALES } from "~/i18n";
import { TIME_ZONES } from "~/lib/timezones";
import { RuntimeVerificationSettingsCard } from "~/features/platform/components/RuntimeVerificationSettingsCard";
import { RelaySettingsSection } from "~/features/platform/components/RelaySettingsSection";
import { SecretEnvSettingsCard } from "~/features/platform/components/SecretEnvSettingsCard";
import { InstanceLogSettingsCard } from "~/features/platform/components/InstanceLogSettingsCard";
import { SandboxDriverSettingsCard } from "~/features/platform/components/SandboxDriverSettingsCard";
import { SandboxInstanceSettingsCard } from "~/features/platform/components/SandboxInstanceSettingsCard";
import { ModelGatewaySettingsCard } from "~/features/platform/components/ModelGatewaySettingsCard";

type Settings = components["schemas"]["SystemSettings"];
type SettingsFormProps = { settings: Settings };

/**
 * 系统设置（需求文档 §10.2.12 的 P0 部分）：平台品牌、平台默认语言与时区；外部访问地址与实例域名来自部署配置（只读），
 * 与平台同站时提示风险（§7.7）。认证、邮件、对象存储等随对应后端提供。
 */
export function SystemSettingsPage() {
  const { t } = useTranslation(["platform", "nav"]);
  const query = useQuery(systemSettingsQuery());
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.systemSettings")}
        description={t("nav:descriptions.systemSettings")}
      />
      {query.isPending ? (
        <Skeleton className="h-64" />
      ) : query.isError ? (
        <ErrorAlert error={query.error} />
      ) : (
        <>
          <SettingsForm key={query.data.updated_at} settings={query.data} />
          <RuntimeVerificationSettingsCard
            key={`verification:${query.data.updated_at}`}
            settings={query.data}
          />
          <RelaySettingsSection />
          <SandboxDriverSettingsCard />
          <SecretEnvSettingsCard />
          <InstanceLogSettingsCard />
          <SandboxInstanceSettingsCard />
          <ModelGatewaySettingsCard />
          <DesktopReleasesSection />
        </>
      )}
    </div>
  );
}

function SettingsForm({ settings }: SettingsFormProps) {
  const { t } = useTranslation(["platform", "settings", "common"]);
  const [branding, setBranding] = useState(settings.branding);
  const [locale, setLocale] = useState<string>(settings.default_locale);
  const [zone, setZone] = useState(settings.default_timezone);
  const timeZoneOptions = useTimeZoneOptions(TIME_ZONES);
  const dirty =
    JSON.stringify(branding) !== JSON.stringify(settings.branding) ||
    locale !== settings.default_locale ||
    zone !== settings.default_timezone;
  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateSystemSettings({
        body: { branding, default_locale: locale as "zh-CN" | "en-US", default_timezone: zone },
      }),
    invalidate: [platformKeys.settings(), publicBrandingQuery().queryKey],
    success: t("settings:saved"),
  });
  const risky = sharesSite(settings.public_url, settings.env_domain);
  const localEnvOnPublic = envDomainIsLocalOnPublicSite(settings.public_url, settings.env_domain);
  return (
    <div className="flex flex-col gap-6">
      <Card>
        <CardHeader>
          <CardTitle>{t("platform:system.domains")}</CardTitle>
          <CardDescription>{t("platform:system.domainsDescription")}</CardDescription>
        </CardHeader>
        <CardContent>
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="sys-public">{t("platform:system.publicUrl")}</FieldLabel>
              <Input id="sys-public" readOnly className="font-mono" value={settings.public_url} />
            </Field>
            <Field>
              <FieldLabel htmlFor="sys-env">{t("platform:system.envDomain")}</FieldLabel>
              <Input id="sys-env" readOnly className="font-mono" value={settings.env_domain} />
            </Field>
            {localEnvOnPublic ? (
              <Alert variant="destructive">
                <TriangleAlertIcon />
                <AlertTitle>{t("platform:system.localEnvDomainTitle")}</AlertTitle>
                <AlertDescription>{t("platform:system.localEnvDomain")}</AlertDescription>
              </Alert>
            ) : null}
            {risky ? (
              <Alert variant="destructive">
                <TriangleAlertIcon />
                <AlertTitle>{t("platform:system.sameSiteTitle")}</AlertTitle>
                <AlertDescription>{t("platform:system.sameSite")}</AlertDescription>
              </Alert>
            ) : null}
          </FieldGroup>
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{t("platform:system.branding")}</CardTitle>
          <CardDescription>{t("platform:system.brandingDescription")}</CardDescription>
        </CardHeader>
        <CardContent>
          <FieldGroup>
            <BrandingFields
              value={branding}
              onChange={setBranding}
              fallbackName="OpenGent"
              upload={(body) => api.platform.createBrandAsset({ body })}
            />
            <div className="grid gap-3 sm:grid-cols-2">
              <Field>
                <FieldLabel>{t("settings:general.locale")}</FieldLabel>
                <OptionSelect
                  label={t("settings:general.locale")}
                  value={locale}
                  options={LOCALES.map((l) => ({ value: l, label: t(`common:locales.${l}`) }))}
                  onChange={setLocale}
                />
              </Field>
              <Field>
                <FieldLabel>{t("settings:general.timezone")}</FieldLabel>
                <OptionSelect
                  label={t("settings:general.timezone")}
                  value={zone}
                  options={timeZoneOptions}
                  onChange={setZone}
                />
              </Field>
            </div>
          </FieldGroup>
        </CardContent>
        <CardFooter className="justify-end">
          <Button
            disabled={!dirty || !brandingValid(branding) || save.isPending}
            onClick={() => save.mutate()}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      </Card>
    </div>
  );
}
