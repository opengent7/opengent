import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { useCan } from "~/features/access/useCan";
import {
  CapabilityDiscoverSection,
  type CustomMcpPrefill,
} from "~/features/capabilities/components/CapabilityDiscoverSection";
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
  const canManage = useCan("capabilities.view");
  const [customMcp, setCustomMcp] = useState<CustomMcpPrefill | null>(null);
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
        <TabsContent value="skills" className="flex flex-col gap-6 pt-4">
          <SkillsTable tenant={tenant} />
          <CapabilityDiscoverSection tenant={tenant} kind="skill" canInstall={canManage} />
        </TabsContent>
        <TabsContent value="mcp" className="flex flex-col gap-6 pt-4">
          <McpTable tenant={tenant} prefill={customMcp} onClearPrefill={() => setCustomMcp(null)} />
          <CapabilityDiscoverSection
            tenant={tenant}
            kind="mcp"
            canInstall={canManage}
            onAddCustomMcp={setCustomMcp}
          />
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
