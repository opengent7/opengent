import { useTranslation } from "react-i18next";

import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { PageHeader } from "~/components/PageHeader";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import type { ImageBuildQueueSearch } from "~/features/platform/components/ImageBuildQueue";
import { ImageBuildSettings } from "~/features/platform/components/ImageBuildSettings";
import { IMAGE_BUILD_TABS, type ImageBuildTab } from "~/features/platform/search";

const loadImageBuildQueue = () =>
  import("~/features/platform/components/ImageBuildQueue").then((m) => ({
    default: m.ImageBuildQueue,
  }));

export type ImageBuildPageSearch = ImageBuildQueueSearch & { tab: ImageBuildTab };

type ImageBuildPageProps = {
  search: ImageBuildPageSearch;
  onSearchChange: (s: ImageBuildPageSearch) => void;
};

export function ImageBuildPage({ search, onSearchChange }: ImageBuildPageProps) {
  const { t } = useTranslation(["platform", "nav"]);
  const { tab, ...queue } = search;
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.imageBuild")} />
      <Tabs value={tab} onValueChange={(v) => onSearchChange({ tab: v as ImageBuildTab })}>
        <TabsList variant="line">
          {IMAGE_BUILD_TABS.map((x) => (
            <TabsTrigger key={x} value={x}>
              {t(`platform:imageBuildQueue.tabs.${x}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="settings" className="pt-4">
          <ImageBuildSettings />
        </TabsContent>
        <TabsContent value="queue" className="pt-4">
          {tab === "queue" ? (
            <LazyPanelBoundary
              load={loadImageBuildQueue}
              componentProps={{
                search: queue,
                onSearchChange: (s) => onSearchChange({ ...s, tab }),
              }}
            />
          ) : null}
        </TabsContent>
      </Tabs>
    </div>
  );
}
