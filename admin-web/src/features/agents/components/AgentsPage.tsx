import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { providerRequestsPendingCountQuery } from "~/features/agents/api";
import { TenantPersonalLoginCard } from "~/features/agents/components/TenantPersonalLoginCard";
import { TenantProvidersSection } from "~/features/agents/components/TenantProvidersSection";
import { AGENT_TABS, type AgentTab } from "~/features/agents/search";

const loadTenantT3PolicySection = () =>
  import("~/features/agents/components/TenantT3PolicySection").then((m) => ({
    default: m.TenantT3PolicySection,
  }));

const loadProviderRequestsSection = () =>
  import("~/features/agents/components/ProviderRequestsSection").then((m) => ({
    default: m.ProviderRequestsSection,
  }));

type AgentsPageProps = {
  tenant: string;
  tab?: AgentTab;
  onTabChange?: (tab: AgentTab) => void;
};

export function AgentsPage({ tenant, tab, onTabChange }: AgentsPageProps) {
  const { t } = useTranslation(["agents", "nav"]);
  const [localTab, setLocalTab] = useState<AgentTab>("policy");
  const activeTab = tab ?? localTab;
  const setTab = (next: AgentTab) => {
    setLocalTab(next);
    onTabChange?.(next);
  };
  const pendingRequests = useQuery(providerRequestsPendingCountQuery(tenant));
  const pendingCount = pendingRequests.data ?? 0;

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.agents")} />
      <Tabs value={activeTab} onValueChange={(v) => setTab(v as AgentTab)}>
        <TabsList variant="line">
          {AGENT_TABS.map((x) => (
            <TabsTrigger key={x} value={x} className="gap-1.5">
              <span>{t(`agents:tabs.${x}`)}</span>
              {x === "requests" && pendingCount > 0 ? (
                <Badge variant="secondary" className="h-4 px-1.5 text-xs tabular-nums">
                  {pendingCount}
                </Badge>
              ) : null}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="policy" className="flex flex-col gap-6 pt-4">
          {activeTab === "policy" ? (
            <>
              <TenantProvidersSection tenant={tenant} />
              <TenantPersonalLoginCard tenant={tenant} />
            </>
          ) : null}
        </TabsContent>
        <TabsContent value="t3-policy" className="flex flex-col gap-6 pt-4">
          {activeTab === "t3-policy" ? (
            <LazyPanelBoundary load={loadTenantT3PolicySection} componentProps={{ tenant }} />
          ) : null}
        </TabsContent>
        <TabsContent value="requests" className="flex flex-col gap-6 pt-4">
          {activeTab === "requests" ? (
            <LazyPanelBoundary load={loadProviderRequestsSection} componentProps={{ tenant }} />
          ) : null}
        </TabsContent>
      </Tabs>
    </div>
  );
}
