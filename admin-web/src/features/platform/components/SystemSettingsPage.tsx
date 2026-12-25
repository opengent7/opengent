import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "~/components/icons";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { SearchPicker } from "~/components/SearchPicker";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { publicBrandingQuery } from "~/features/auth/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { DesktopReleasesSection } from "~/features/desktop-releases/components/DesktopReleasesSection";
import { platformKeys, systemSettingsQuery } from "~/features/platform/api";
import { InstanceLogSettingsCard } from "~/features/platform/components/InstanceLogSettingsCard";
import { PlatformModelGatewayPluginsSection } from "~/features/platform/components/ModelGatewayPluginsPage";
import {
  ModelGatewaySettingsCard,
  modelGatewaySettingsQuery,
} from "~/features/platform/components/ModelGatewaySettingsCard";
import { PlatformProviderPolicyCard } from "~/features/platform/components/PlatformProviderPolicyCard";
import { RelaySettingsSection } from "~/features/platform/components/RelaySettingsSection";
import { SandboxDriverSettingsCard } from "~/features/platform/components/SandboxDriverSettingsCard";
import { SandboxInstanceSettingsCard } from "~/features/platform/components/SandboxInstanceSettingsCard";
import {
  SecretEnvSettingsCard,
  secretEnvSettingsQuery,
} from "~/features/platform/components/SecretEnvSettingsCard";
import { SettingsCardForm } from "~/features/platform/components/SettingsCardForm";
import { envDomainIsLocalOnPublicSite, sharesSite } from "~/features/platform/sameSite";
import { SYSTEM_SETTINGS_TABS, type SystemSettingsTab } from "~/features/platform/search";
import { BrandingFields, brandingValid } from "~/features/settings/components/BrandingFields";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneLabel, useTimeZoneOptions } from "~/hooks/useTimeZoneLabel";
import { LOCALES } from "~/i18n";
import { getTimeZones, isKnownTimeZone } from "~/lib/timezones";

const EMPTY_ZONES: readonly string[] = [];

type Settings = components["schemas"]["SystemSettings"];
type SettingsFormProps = { settings: Settings };
type SystemSettingsPageProps = {
  tab: SystemSettingsTab;
  hash?: string;
  scrollKey?: string;
  onTabChange: (tab: SystemSettingsTab) => void;
};

export function SystemSettingsPage({ tab, hash, scrollKey, onTabChange }: SystemSettingsPageProps) {
  const { t } = useTranslation(["platform", "nav"]);
  const query = useQuery({ ...systemSettingsQuery(), enabled: tab === "general" });
  const activeHash = (hash ?? (typeof window !== "undefined" ? window.location.hash : "")).replace(
    /^#/,
    "",
  );
  const gatewaySettings = useQuery({ ...modelGatewaySettingsQuery(), enabled: tab === "gateway" });
  const gatewaySettled = !gatewaySettings.isPending;
  const scrolledTokenRef = useRef<string | null>(null);
  useEffect(() => {
    if (tab !== "gateway" || activeHash !== "model-gateway-plugins") {
      scrolledTokenRef.current = null;
      return;
    }
    if (!gatewaySettled) return;
    const target = document.getElementById("model-gateway-plugins");
    if (!target) return;
    const token = scrollKey ?? `${tab}#${activeHash}`;
    if (scrolledTokenRef.current === token) return;
    scrolledTokenRef.current = token;
    target.scrollIntoView?.({ behavior: "smooth", block: "start" });
  }, [tab, activeHash, scrollKey, gatewaySettled]);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.systemSettings")} />
      <Tabs value={tab} onValueChange={(v) => onTabChange(v as SystemSettingsTab)}>
        <TabsList variant="line">
          {SYSTEM_SETTINGS_TABS.map((x) => (
            <TabsTrigger key={x} value={x}>
              {t(`platform:system.tabs.${x}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="general" className="flex flex-col gap-6 pt-4">
          {query.isPending ? (
            <Skeleton className="h-64" />
          ) : query.isError ? (
            <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
          ) : (
            <SettingsForm
              key={JSON.stringify([
                query.data.branding,
                query.data.default_locale,
                query.data.default_timezone,
              ])}
              settings={query.data}
            />
          )}
        </TabsContent>
        <TabsContent value="security" className="flex flex-col gap-6 pt-4">
          <PlatformProviderPolicyCard />
          <InstanceLogSettingsCard />
        </TabsContent>
        <TabsContent value="gateway" className="flex flex-col gap-6 pt-4">
          <ModelGatewaySettingsCard />
          <section id="model-gateway-plugins" className="flex scroll-mt-6 flex-col gap-3">
            <div className="flex flex-col gap-0.5">
              <h2 className="text-sm font-medium">{t("nav:items.platformModelGatewayPlugins")}</h2>
              <p className="text-xs text-muted-foreground">
                {t("nav:descriptions.platformModelGatewayPlugins")}
              </p>
            </div>
            <PlatformModelGatewayPluginsSection />
          </section>
        </TabsContent>
        <TabsContent value="sandbox" className="flex flex-col gap-6 pt-4">
          <RelaySettingsSection />
          <SandboxDriverSettingsCard />
          <SandboxInstanceSettingsCard />
          <SandboxAdvancedSection />
        </TabsContent>
        <TabsContent value="desktop" className="flex flex-col gap-6 pt-4">
          <DesktopReleasesSection />
        </TabsContent>
      </Tabs>
    </div>
  );
}

function SandboxAdvancedSection() {
  const { t } = useTranslation("platform");
  const secretEnv = useQuery(secretEnvSettingsQuery());
  if (secretEnv.isPending) return <Skeleton className="h-12" />;
  const allowedCount = secretEnv.data?.bindable_t3code_env_names.length ?? 0;
  return (
    <AdvancedSection
      title={t("system.sandboxAdvancedTitle")}
      description={t("system.sandboxAdvancedDescription")}
      badge={
        allowedCount > 0
          ? t("system.sandboxAdvancedAllowedBadge", { count: allowedCount })
          : undefined
      }
      defaultOpen={allowedCount > 0}
      testId="platform-sandbox-advanced"
    >
      <SecretEnvSettingsCard />
    </AdvancedSection>
  );
}

function SettingsForm({ settings }: SettingsFormProps) {
  const { t } = useTranslation(["platform", "settings", "common"]);
  const [branding, setBranding] = useState(settings.branding);
  const [locale, setLocale] = useState<string>(settings.default_locale);
  const [zone, setZone] = useState(settings.default_timezone);
  const [zoneSearch, setZoneSearch] = useState("");
  const [tzLoaded, setTzLoaded] = useState(false);
  const zoneLabel = useTimeZoneLabel();
  const baseZones = tzLoaded ? getTimeZones() : EMPTY_ZONES;
  const zoneList =
    tzLoaded && settings.default_timezone && !isKnownTimeZone(settings.default_timezone)
      ? [settings.default_timezone, ...baseZones]
      : baseZones;
  const timeZoneOptions = useTimeZoneOptions(zoneList, { enabled: tzLoaded });
  const zoneNeedle = zoneSearch.trim().toLowerCase();
  const filteredZoneOptions = zoneNeedle
    ? timeZoneOptions.filter(
        (o) =>
          o.label.toLowerCase().includes(zoneNeedle) || o.value.toLowerCase().includes(zoneNeedle),
      )
    : timeZoneOptions;
  const selectedZoneOption = zone ? { value: zone, label: zoneLabel(zone) } : null;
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
      <SettingsCardForm
        title={t("platform:system.branding")}
        canSave={dirty && brandingValid(branding)}
        saving={save.isPending}
        onSave={() => save.mutate()}
      >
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
              <SearchPicker
                label={t("settings:general.timezone")}
                placeholder={t("settings:general.timezone")}
                searchPlaceholder={t("common:search.placeholderTimeZone")}
                value={selectedZoneOption}
                options={filteredZoneOptions}
                search={zoneSearch}
                onSearchChange={setZoneSearch}
                onChange={(o) => {
                  setZoneSearch("");
                  setZone(o.value);
                }}
                onOpenChange={(next) => {
                  if (next) setTzLoaded(true);
                }}
                emptyText={t("common:search.noTimeZones")}
              />
            </Field>
          </div>
        </FieldGroup>
      </SettingsCardForm>
    </div>
  );
}
