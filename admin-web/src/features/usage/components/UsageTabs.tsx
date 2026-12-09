import { useTranslation } from "react-i18next";

import { Tabs, TabsList, TabsTrigger } from "~/components/ui/tabs";

export const UNIFIED_USAGE_TABS = [
  "resources",
  "llm_report",
  "llm_requests",
  "llm_backend_costs",
] as const;

export type UnifiedUsageTab = (typeof UNIFIED_USAGE_TABS)[number];

type UsageTabsProps = {
  activeTab: UnifiedUsageTab;
  canResources: boolean;
  canBackendCosts: boolean;
  onSelect: (tab: UnifiedUsageTab) => void;
};

export function UsageTabs({ activeTab, canResources, canBackendCosts, onSelect }: UsageTabsProps) {
  const { t } = useTranslation(["usage", "llmUsage"]);
  const tabs = UNIFIED_USAGE_TABS.filter((tab) => {
    if (tab === "resources") return canResources;
    if (tab === "llm_backend_costs") return canBackendCosts;
    return true;
  });
  const labelFor = (tab: UnifiedUsageTab) => {
    switch (tab) {
      case "resources":
        return t("usage:tabs.resources");
      case "llm_report":
        return t("usage:tabs.llm");
      case "llm_requests":
        return t("llmUsage:views.requests");
      case "llm_backend_costs":
        return t("llmUsage:views.backend_costs");
    }
  };
  return (
    <Tabs
      value={activeTab}
      onValueChange={(value) => {
        const next = tabs.find((tab) => tab === value);
        if (next) onSelect(next);
      }}
    >
      <TabsList variant="line" aria-label={t("usage:tabs.label")}>
        {tabs.map((tab) => (
          <TabsTrigger key={tab} value={tab}>
            {labelFor(tab)}
          </TabsTrigger>
        ))}
      </TabsList>
    </Tabs>
  );
}
