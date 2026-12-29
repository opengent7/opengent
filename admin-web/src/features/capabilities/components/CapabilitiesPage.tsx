import { useNavigate } from "@tanstack/react-router";
import { lazy, Suspense, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { toast } from "~/components/ui/toast";
import { useCan } from "~/features/access/useCan";
import type { CustomMcpPrefill } from "~/features/capabilities/components/CapabilityDiscoverSection";
import {
  InstructionsTable,
  McpTable,
  PluginsTable,
  SkillsTable,
  SubagentsTable,
} from "~/features/capabilities/components/CapabilityTables";
import { SkillScanPolicyBar } from "~/features/capabilities/components/SkillScanPolicyBar";
import { CAPABILITY_TABS, type CapabilityTab } from "~/features/capabilities/search";

const LazyCapabilityDiscoverSection = lazy(() =>
  import("~/features/capabilities/components/CapabilityDiscoverSection").then((m) => ({
    default: m.CapabilityDiscoverSection,
  })),
);
const LazyMcpStdioScanPolicyBar = lazy(() =>
  import("~/features/capabilities/components/McpStdioScanPolicyBar").then((m) => ({
    default: m.McpStdioScanPolicyBar,
  })),
);

type CapabilitiesPageProps = {
  tenant: string;
  tab: CapabilityTab;
  oauthResult?: "ok" | "error";
};

export function CapabilitiesPage({ tenant, tab, oauthResult }: CapabilitiesPageProps) {
  const { t } = useTranslation(["capabilities", "nav"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/capabilities" });
  const canManage = useCan("capabilities.view");
  const [customMcp, setCustomMcp] = useState<CustomMcpPrefill | null>(null);
  useEffect(() => {
    if (!oauthResult) return;
    toast.add({
      type: oauthResult === "ok" ? "success" : "error",
      title:
        oauthResult === "ok"
          ? t("capabilities:mcp.oauth.callbackOk")
          : t("capabilities:mcp.oauth.callbackError"),
    });
    void navigate({ search: { tab }, replace: true });
  }, [oauthResult, navigate, t, tab]);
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
          <SkillScanPolicyBar tenant={tenant} />
          <SkillsTable tenant={tenant} />
          <Suspense fallback={<Skeleton className="h-48 w-full" />}>
            <LazyCapabilityDiscoverSection tenant={tenant} kind="skill" canInstall={canManage} />
          </Suspense>
        </TabsContent>
        <TabsContent value="mcp" className="flex flex-col gap-6 pt-4">
          <Suspense fallback={<Skeleton className="h-12 w-full" />}>
            <LazyMcpStdioScanPolicyBar tenant={tenant} />
          </Suspense>
          <McpTable tenant={tenant} prefill={customMcp} onClearPrefill={() => setCustomMcp(null)} />
          <Suspense fallback={<Skeleton className="h-48 w-full" />}>
            <LazyCapabilityDiscoverSection
              tenant={tenant}
              kind="mcp"
              canInstall={canManage}
              onAddCustomMcp={setCustomMcp}
            />
          </Suspense>
        </TabsContent>
        <TabsContent value="plugins" className="flex flex-col gap-6 pt-4">
          <PluginsTable tenant={tenant} />
          <Suspense fallback={<Skeleton className="h-48 w-full" />}>
            <LazyCapabilityDiscoverSection tenant={tenant} kind="plugin" canInstall={canManage} />
          </Suspense>
        </TabsContent>
        <TabsContent value="instructions" className="flex flex-col gap-6 pt-4">
          <InstructionsTable tenant={tenant} />
        </TabsContent>
        <TabsContent value="subagents" className="flex flex-col gap-6 pt-4">
          <SubagentsTable tenant={tenant} />
        </TabsContent>
      </Tabs>
    </div>
  );
}
