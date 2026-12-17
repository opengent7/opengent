import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { AlertChannelsCard } from "~/features/settings/components/AlertChannelsCard";
import { BrandingCard } from "~/features/settings/components/BrandingCard";
import { EmailDomainsCard } from "~/features/settings/components/EmailDomainsCard";
import { GeneralCard } from "~/features/settings/components/GeneralCard";
import { MaintenanceWindowCard } from "~/features/settings/components/MaintenanceWindowCard";
import { OtlpExportersCard } from "~/features/settings/components/OtlpExportersCard";
import { SecurityCard, securityCardPolicyKey } from "~/features/settings/components/SecurityCard";
import { SSOCard } from "~/features/settings/components/SSOCard";
import { TenantDangerCard } from "~/features/settings/components/TenantDangerCard";
import { TenantExportCard } from "~/features/settings/components/TenantExportCard";
import { SETTINGS_TABS, type SettingsTab } from "~/features/settings/search";
import { useCurrentAccess } from "~/features/shell/context";
import { tenantQuery } from "~/features/tenants/api";

type TenantSettingsPageProps = { tenant: string; tab: SettingsTab };

export function TenantSettingsPage({ tenant, tab }: TenantSettingsPageProps) {
  const { t } = useTranslation(["settings", "nav"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/settings" });
  const access = useCurrentAccess();
  const query = useQuery(tenantQuery(tenant));
  const deletingReadOnly = query.data?.status === "deleting" && !access?.isSuperAdmin;
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.settings")} description={t("nav:descriptions.settings")} />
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
            <BrandingCard
              key={JSON.stringify([query.data.id, query.data.branding])}
              tenant={query.data}
            />
          </TabsContent>
          <TabsContent value="sso" className="flex flex-col gap-6 pt-4">
            <SSOCard key={query.data.id} tenant={query.data} />
            <EmailDomainsCard tenantId={query.data.id} tenantSlug={query.data.slug} />
          </TabsContent>
          <TabsContent value="security" className="pt-4">
            <SecurityCard key={securityCardPolicyKey(query.data)} tenant={query.data} />
          </TabsContent>
          <TabsContent value="integrations" className="flex flex-col gap-6 pt-4">
            <AlertChannelsCard tenant={query.data.slug} />
            <OtlpExportersCard tenant={query.data.slug} />
          </TabsContent>
        </Tabs>
      )}
    </div>
  );
}
