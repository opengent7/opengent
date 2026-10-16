import { useNavigate } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import {
  McpTable,
  PluginsTable,
  SkillsTable,
} from "~/features/capabilities/components/CapabilityTables";

export const CAPABILITY_TABS = ["skills", "mcp", "plugins"] as const;
export type CapabilityTab = (typeof CAPABILITY_TABS)[number];
type CapabilitiesPageProps = { tenant: string; tab: CapabilityTab };

/** Skill、MCP 与插件（需求文档 §10.2.17）：租户公用条目；项目自用条目在项目详情中管理。 */
export function CapabilitiesPage({ tenant, tab }: CapabilitiesPageProps) {
  const { t } = useTranslation(["capabilities", "nav"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/capabilities" });
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.capabilities")}
        description={t("nav:descriptions.capabilities")}
      />
      <Tabs
        value={tab}
        onValueChange={(v) => void navigate({ search: { tab: v as CapabilityTab }, replace: true })}
      >
        <TabsList>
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
      </Tabs>
    </div>
  );
}
