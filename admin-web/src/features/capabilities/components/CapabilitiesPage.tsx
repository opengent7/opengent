import { useNavigate } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { CapabilityMarketplaceTab } from "~/features/capabilities/components/CapabilityMarketplaceTab";
import {
  McpTable,
  PluginsTable,
  SkillsTable,
} from "~/features/capabilities/components/CapabilityTables";
import { CAPABILITY_TABS, type CapabilityTab } from "~/features/capabilities/search";

type CapabilitiesPageProps = { tenant: string; tab: CapabilityTab };

export function CapabilitiesPage({ tenant, tab }: CapabilitiesPageProps) {
  const { t } = useTranslation(["capabilities", "nav"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/capabilities" });
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.capabilities")} />
      <Tabs
        value={tab}
        onValueChange={(v) => void navigate({ search: { tab: v as CapabilityTab }, replace: true })}
      >
        <TabsList variant="line">
          {CAPABILITY_TABS.map((x) => (
            <TabsTrigger key={x} value={x}>
              {t(`capabilities:tabs.${x}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="skills" className="pt-4">
          <SkillsTable tenant={tenant} />
        </TabsContent>
        <TabsContent value="mcp" className="pt-4">
          <McpTable tenant={tenant} />
        </TabsContent>
        <TabsContent value="plugins" className="pt-4">
          <PluginsTable tenant={tenant} />
        </TabsContent>
        <TabsContent value="marketplace" className="pt-4">
          <CapabilityMarketplaceTab
            tenant={tenant}
            onOpenTab={(next) => void navigate({ search: { tab: next }, replace: true })}
          />
        </TabsContent>
      </Tabs>
    </div>
  );
}
