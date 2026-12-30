import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { PageHeader } from "~/components/PageHeader";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { GeneralCard } from "~/features/settings/components/GeneralCard";
import { MaintenanceWindowCard } from "~/features/settings/components/MaintenanceWindowCard";
import { TenantDangerCard } from "~/features/settings/components/TenantDangerCard";
import { TenantExportCard } from "~/features/settings/components/TenantExportCard";
import { SETTINGS_TABS, type SettingsTab } from "~/features/settings/search";
import { useCurrentAccess } from "~/features/shell/context";
import { tenantQuery } from "~/features/tenants/api";
import type { Namespace } from "~/i18n";

type Tenant = components["schemas"]["Tenant"];

const SSO_TAB_NAMESPACES: readonly Namespace[] = ["users"];
const SECURITY_TAB_NAMESPACES: readonly Namespace[] = [
  "gatewaySwitches",
  "modelGateway",
  "sandboxSwitches",
  "visibilitySwitches",
];

const loadBrandingCard = () =>
  import("~/features/settings/components/BrandingCard").then((m) => ({
    default: m.BrandingCard,
  }));
const loadSSOCard = () =>
  import("~/features/settings/components/SSOCard").then((m) => ({
    default: m.SSOCard,
  }));
const loadEmailDomainsCard = () =>
  import("~/features/settings/components/EmailDomainsCard").then((m) => ({
    default: m.EmailDomainsCard,
  }));
const loadSecurityTab = () =>
  import("~/features/settings/components/SecurityCard").then((m) => {
    const SecurityCard = m.SecurityCard;
    const keyFn = m.securityCardPolicyKey;
    return {
      default: function LazySecurityCard({ tenant }: { tenant: Tenant }) {
        return <SecurityCard key={keyFn(tenant)} tenant={tenant} />;
      },
    };
  });
const loadAlertChannelsCard = () =>
  import("~/features/settings/components/AlertChannelsCard").then((m) => ({
    default: m.AlertChannelsCard,
  }));
const loadOtlpExportersCard = () =>
  import("~/features/settings/components/OtlpExportersCard").then((m) => ({
    default: m.OtlpExportersCard,
  }));

type TenantSettingsPageProps = { tenant: string; tab: SettingsTab };

export function TenantSettingsPage({ tenant, tab }: TenantSettingsPageProps) {
  const { t } = useTranslation(["settings", "nav"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/settings" });
  const access = useCurrentAccess();
  const query = useQuery(tenantQuery(tenant));
  const deletingReadOnly = query.data?.status === "deleting" && !access?.isSuperAdmin;
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.settings")} />
      {query.isPending ? (
        <Skeleton className="h-64" />
      ) : query.isError ? (
        <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
      ) : deletingReadOnly ? (
        <TenantDangerCard tenant={query.data} />
      ) : (
        <Tabs
          value={tab}
          onValueChange={(v) => void navigate({ search: { tab: v as SettingsTab }, replace: true })}
        >
          <TabsList variant="line">
            {SETTINGS_TABS.map((x) => (
              <TabsTrigger key={x} value={x}>
                {t(`settings:tabs.${x}`)}
              </TabsTrigger>
            ))}
          </TabsList>
          <TabsContent value="general" className="flex flex-col gap-6 pt-4">
            <GeneralCard
              key={JSON.stringify([
                query.data.id,
                query.data.name,
                query.data.default_locale,
                query.data.default_timezone,
              ])}
              tenant={query.data}
            />
            <MaintenanceWindowCard
              key={JSON.stringify([query.data.maintenance_window, query.data.default_timezone])}
              tenant={query.data}
            />
            <TenantExportCard tenant={query.data.slug} />
            <TenantDangerCard tenant={query.data} />
          </TabsContent>
          <TabsContent value="branding" className="pt-4">
            {tab === "branding" ? (
              <LazyPanelBoundary
                key={JSON.stringify([query.data.id, query.data.branding])}
                load={loadBrandingCard}
                componentProps={{ tenant: query.data }}
              />
            ) : null}
          </TabsContent>
          <TabsContent value="sso" className="flex flex-col gap-6 pt-4">
            {tab === "sso" ? (
              <>
                <LazyPanelBoundary
                  key={query.data.id}
                  load={loadSSOCard}
                  namespaces={SSO_TAB_NAMESPACES}
                  componentProps={{ tenant: query.data }}
                />
                <LazyPanelBoundary
                  load={loadEmailDomainsCard}
                  namespaces={SSO_TAB_NAMESPACES}
                  componentProps={{ tenantId: query.data.id, tenantSlug: query.data.slug }}
                />
              </>
            ) : null}
          </TabsContent>
          <TabsContent value="security" className="pt-4">
            {tab === "security" ? (
              <LazyPanelBoundary
                load={loadSecurityTab}
                namespaces={SECURITY_TAB_NAMESPACES}
                componentProps={{ tenant: query.data }}
              />
            ) : null}
          </TabsContent>
          <TabsContent value="integrations" className="flex flex-col gap-6 pt-4">
            {tab === "integrations" ? (
              <>
                <LazyPanelBoundary
                  load={loadAlertChannelsCard}
                  componentProps={{ tenant: query.data.slug }}
                />
                <LazyPanelBoundary
                  load={loadOtlpExportersCard}
                  componentProps={{ tenant: query.data.slug }}
                />
              </>
            ) : null}
          </TabsContent>
        </Tabs>
      )}
    </div>
  );
}
