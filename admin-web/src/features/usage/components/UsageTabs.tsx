import { useTranslation } from "react-i18next";

import { Tabs, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { USAGE_VIEWS, type UsageView } from "~/features/usage/search";

type UsageTabsProps = {
  view: UsageView;
  onChange: (view: UsageView) => void;
};

/** 资源用量与模型用量的切换；只能看到其中一种时不显示。 */
export function UsageTabs({ view, onChange }: UsageTabsProps) {
  const { t } = useTranslation("usage");
  return (
    <Tabs
      value={view}
      onValueChange={(value) => {
        const next = USAGE_VIEWS.find((v) => v === value);
        if (next) onChange(next);
      }}
    >
      <TabsList variant="line" aria-label={t("tabs.label")}>
        {USAGE_VIEWS.map((value) => (
          <TabsTrigger key={value} value={value}>
            {t(`tabs.${value}`)}
          </TabsTrigger>
        ))}
      </TabsList>
    </Tabs>
  );
}
