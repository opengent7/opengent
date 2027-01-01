import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { LocaleTimeZoneFields } from "~/components/LocaleTimeZoneFields";
import { PageHeader } from "~/components/PageHeader";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { publicBrandingQuery } from "~/features/auth/api";
import { platformKeys, systemSettingsQuery } from "~/features/platform/api";
import {
  SettingsCardForm,
  SettingsDirtyProvider,
} from "~/features/platform/components/SettingsCardForm";
import { envDomainIsLocalOnPublicSite, sharesSite } from "~/features/platform/sameSite";
import { SYSTEM_SETTINGS_TABS, type SystemSettingsTab } from "~/features/platform/search";
import { BrandingFields, brandingValid } from "~/features/settings/components/BrandingFields";
import { useApiMutation } from "~/hooks/useApiMutation";
import type { Namespace } from "~/i18n";

const SECURITY_TAB_NAMESPACES: readonly Namespace[] = ["agents", "visibilitySwitches"];
const GATEWAY_TAB_NAMESPACES: readonly Namespace[] = ["gatewaySwitches", "modelGateway"];
const SANDBOX_TAB_NAMESPACES: readonly Namespace[] = ["machines", "sandboxSwitches"];

const loadPlatformT3PolicyCard = () =>
  import("~/features/platform/components/PlatformT3PolicyCard").then((m) => ({
    default: m.PlatformT3PolicyCard,
  }));
const loadPlatformProviderPolicyCard = () =>
  import("~/features/platform/components/PlatformProviderPolicyCard").then((m) => ({
    default: m.PlatformProviderPolicyCard,
  }));
const loadPlatformSecurityOptionsCard = () =>
  import("~/features/platform/components/InstanceLogSettingsCard").then((m) => ({
    default: m.PlatformSecurityOptionsCard,
  }));
let gatewayTabMounted = false;
let gatewayTabMountWaiters: Array<() => void> = [];

function notifyGatewayTabMounted() {
  gatewayTabMounted = true;
  const waiters = gatewayTabMountWaiters;
  gatewayTabMountWaiters = [];
  for (const fn of waiters) fn();
}

function waitForGatewayTabMounted(signal?: AbortSignal): Promise<void> {
  if (gatewayTabMounted) return Promise.resolve();
  return new Promise((resolve) => {
    const done = () => {
      signal?.removeEventListener("abort", done);
      resolve();
    };
    gatewayTabMountWaiters.push(done);
    signal?.addEventListener("abort", done, { once: true });
  });
}

const loadGatewayTab = () =>
  import("~/features/platform/components/SystemSettingsGatewayTab").then((m) => ({
    default: m.SystemSettingsGatewayTab,
  }));
const loadSandboxTab = () =>
  import("~/features/platform/components/SystemSettingsSandboxTab").then((m) => ({
    default: m.SystemSettingsSandboxTab,
  }));
const loadDesktopReleasesSection = () =>
  import("~/features/desktop-releases/components/DesktopReleasesSection").then((m) => ({
    default: m.DesktopReleasesSection,
  }));

type Settings = components["schemas"]["SystemSettings"];
type SettingsFormProps = { settings: Settings };
type SystemSettingsPageProps = {
  tab: SystemSettingsTab;
  hash?: string;
  scrollKey?: string;
  onTabChange: (tab: SystemSettingsTab) => void;
};

export function SystemSettingsPage({ tab, hash, scrollKey, onTabChange }: SystemSettingsPageProps) {
  const { t } = useTranslation(["platform", "nav", "common"]);
  const [dirtyIds, setDirtyIds] = useState<readonly string[]>([]);
  const [pendingTab, setPendingTab] = useState<SystemSettingsTab | null>(null);
  const query = useQuery({ ...systemSettingsQuery(), enabled: tab === "general" });
  const gatewaySettings = useQuery({
    queryKey: [...platformKeys.all, "model-gateway-settings"] as const,
    queryFn: async ({ signal }) => {
      const [data] = await Promise.all([
        api.platform.getModelGatewaySettings({ signal }),
        loadGatewayTab().then(() => waitForGatewayTabMounted(signal)),
      ]);
      return data;
    },
    enabled: tab === "gateway",
  });

  const handleTabChange = (next: SystemSettingsTab) => {
    if (next === tab) return;
    if (dirtyIds.length > 0) {
      setPendingTab(next);
      return;
    }
    onTabChange(next);
  };

  return (
    <SettingsDirtyProvider setDirtyIds={setDirtyIds}>
      <div className="flex flex-col gap-6">
        <PageHeader title={t("nav:items.systemSettings")} />
        <Tabs value={tab} onValueChange={(v) => handleTabChange(v as SystemSettingsTab)}>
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
            {tab === "security" ? (
              <>
                <LazyPanelBoundary
                  load={loadPlatformT3PolicyCard}
                  namespaces={SECURITY_TAB_NAMESPACES}
                  componentProps={{}}
                />
                <LazyPanelBoundary
                  load={loadPlatformProviderPolicyCard}
                  namespaces={SECURITY_TAB_NAMESPACES}
                  componentProps={{}}
                />
                <LazyPanelBoundary
                  load={loadPlatformSecurityOptionsCard}
                  namespaces={SECURITY_TAB_NAMESPACES}
                  componentProps={{}}
                />
              </>
            ) : null}
          </TabsContent>
          <TabsContent value="gateway" className="flex flex-col gap-6 pt-4">
            {tab === "gateway" ? (
              <LazyPanelBoundary
                load={loadGatewayTab}
                namespaces={GATEWAY_TAB_NAMESPACES}
                componentProps={{
                  hash,
                  scrollKey,
                  gatewaySettled: !gatewaySettings.isPending,
                  onMounted: notifyGatewayTabMounted,
                }}
              />
            ) : null}
          </TabsContent>
          <TabsContent value="sandbox" className="flex flex-col gap-6 pt-4">
            {tab === "sandbox" ? (
              <LazyPanelBoundary
                load={loadSandboxTab}
                namespaces={SANDBOX_TAB_NAMESPACES}
                componentProps={{}}
              />
            ) : null}
          </TabsContent>
          <TabsContent value="desktop" className="flex flex-col gap-6 pt-4">
            {tab === "desktop" ? (
              <LazyPanelBoundary load={loadDesktopReleasesSection} componentProps={{}} />
            ) : null}
          </TabsContent>
        </Tabs>
        <ConfirmDialog
          open={pendingTab !== null}
          onOpenChange={(open) => {
            if (!open) setPendingTab(null);
          }}
          title={t("common:unsavedChanges.title")}
          description={t("common:unsavedChanges.description")}
          confirmLabel={t("common:unsavedChanges.discard")}
          destructive
          onConfirm={async () => {
            const target = pendingTab;
            setPendingTab(null);
            setDirtyIds([]);
            if (target) onTabChange(target);
          }}
        />
      </div>
    </SettingsDirtyProvider>
  );
}

function SettingsForm({ settings }: SettingsFormProps) {
  const { t } = useTranslation(["platform", "settings", "common"]);
  const [branding, setBranding] = useState(settings.branding);
  const [locale, setLocale] = useState<string>(settings.default_locale);
  const [zone, setZone] = useState(settings.default_timezone);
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
    toastError: false,
  });
  const risky = sharesSite(settings.public_url, settings.env_domain);
  const localEnvOnPublic = envDomainIsLocalOnPublicSite(settings.public_url, settings.env_domain);
  return (
    <div className="flex flex-col gap-6">
      <Card>
        <CardHeader>
          <CardTitle>{t("platform:system.domains")}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <dl className="grid gap-4 sm:grid-cols-2">
            <div className="flex flex-col gap-1 rounded-lg bg-muted/30 px-3.5 py-2.5">
              <dt className="text-xs text-muted-foreground">{t("platform:system.publicUrl")}</dt>
              <dd className="flex items-center justify-between gap-2">
                <span className="min-w-0 font-mono text-sm break-all">{settings.public_url}</span>
                <CopyButton value={settings.public_url} label={t("platform:system.publicUrl")} />
              </dd>
            </div>
            <div className="flex flex-col gap-1 rounded-lg bg-muted/30 px-3.5 py-2.5">
              <dt className="text-xs text-muted-foreground">{t("platform:system.envDomain")}</dt>
              <dd className="flex items-center justify-between gap-2">
                <span className="min-w-0 font-mono text-sm break-all">{settings.env_domain}</span>
                <CopyButton value={settings.env_domain} label={t("platform:system.envDomain")} />
              </dd>
            </div>
          </dl>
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
        </CardContent>
      </Card>
      <SettingsCardForm
        title={t("platform:system.branding")}
        canSave={dirty && brandingValid(branding)}
        canReset={dirty}
        saving={save.isPending}
        error={save.error}
        onSave={() => save.mutate()}
        onReset={() => {
          setBranding(settings.branding);
          setLocale(settings.default_locale);
          setZone(settings.default_timezone);
          save.reset();
        }}
      >
        <BrandingFields
          value={branding}
          onChange={setBranding}
          fallbackName="OpenGent"
          upload={(body) => api.platform.createBrandAsset({ body })}
        />
        <LocaleTimeZoneFields
          locale={locale}
          onLocaleChange={setLocale}
          timeZone={zone}
          onTimeZoneChange={setZone}
          extraTimeZone={settings.default_timezone}
        />
      </SettingsCardForm>
    </div>
  );
}
