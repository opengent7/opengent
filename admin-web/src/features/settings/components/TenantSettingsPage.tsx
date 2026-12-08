import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { tenantQuotaQuery } from "~/features/config/api";
import { QuotaUsageCell } from "~/features/config/components/QuotaUsageCell";
import { QUOTA_KEYS, usageOf } from "~/features/config/quota";
import { ImagePolicyCard } from "~/features/custom-images/components/ImagePolicyCard";
import { TenantDefaultImageCard } from "~/features/custom-images/components/TenantDefaultImageCard";
import { BrandingCard } from "~/features/settings/components/BrandingCard";
import { EmailDomainsCard } from "~/features/settings/components/EmailDomainsCard";
import { MaintenanceWindowCard } from "~/features/settings/components/MaintenanceWindowCard";
import { TenantExportCard } from "~/features/settings/components/TenantExportCard";
import { TenantDangerCard } from "~/features/settings/components/TenantDangerCard";
import { GeneralCard } from "~/features/settings/components/GeneralCard";
import { SecurityCard } from "~/features/settings/components/SecurityCard";
import { SSOCard } from "~/features/settings/components/SSOCard";
import { tenantQuery } from "~/features/tenants/api";
import { availablePlansQuery } from "~/features/settings/api";
import { SelfServicePlansCard } from "~/features/settings/components/SelfServicePlansCard";
import { SETTINGS_TABS, type SettingsTab } from "~/features/settings/search";

type TenantSettingsPageProps = { tenant: string; tab: SettingsTab };
type PlanCardProps = { tenant: string; tenantId: string; planId: string };

export function TenantSettingsPage({ tenant, tab }: TenantSettingsPageProps) {
  const { t } = useTranslation(["settings", "nav"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/settings" });
  const query = useQuery(tenantQuery(tenant));
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.settings")} />
      {query.isPending ? (
        <Skeleton className="h-64" />
      ) : query.isError ? (
        <ErrorAlert error={query.error} />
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
            <EmailDomainsCard tenantId={query.data.id} />
          </TabsContent>
          <TabsContent value="security" className="pt-4">
            <SecurityCard
              key={JSON.stringify([query.data.id, query.data.security_policy])}
              tenant={query.data}
            />
          </TabsContent>
          <TabsContent value="images" className="flex flex-col gap-6 pt-4">
            <TenantDefaultImageCard tenant={query.data} />
            <ImagePolicyCard tenant={tenant} />
          </TabsContent>
          <TabsContent value="plan" className="flex flex-col gap-6 pt-4">
            <PlanCard tenant={tenant} tenantId={query.data.id} planId={query.data.plan_id} />
            <SelfServicePlansCard tenant={query.data} />
          </TabsContent>
        </Tabs>
      )}
    </div>
  );
}

function PlanCard({ tenant, tenantId, planId }: PlanCardProps) {
  const { t } = useTranslation(["settings", "config"]);
  const query = useQuery(tenantQuotaQuery(tenant));
  const plans = useQuery(availablePlansQuery(tenantId));
  const planName =
    plans.data?.items.find((p) => p.id === planId)?.name ??
    (planId === "pln_default" ? t("settings:plan.defaultName") : planId);
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("settings:plan.title")}</CardTitle>
        <CardDescription>{t("settings:plan.description", { plan: planName })}</CardDescription>
      </CardHeader>
      <CardContent>
        {query.isPending ? (
          <Skeleton className="h-32" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} />
        ) : (
          <dl className="grid grid-cols-[8rem_1fr] items-center gap-x-4 gap-y-3 text-xs">
            {QUOTA_KEYS.map((k) => (
              <div key={k} className="contents">
                <dt className="text-muted-foreground">{t(`config:quotas.keys.${k}`)}</dt>
                <dd>
                  <QuotaUsageCell
                    usage={usageOf(query.data.tenant.usage, k)}
                    limit={query.data.tenant.limits[k]}
                  />
                </dd>
              </div>
            ))}
          </dl>
        )}
      </CardContent>
    </Card>
  );
}
