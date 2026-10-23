import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import {
  ImageBuildQueue,
  type ImageBuildQueueSearch,
} from "~/features/platform/components/ImageBuildQueue";
import { ImageBuildSettings } from "~/features/platform/components/ImageBuildSettings";

export const IMAGE_BUILD_TABS = ["settings", "queue"] as const;
export type ImageBuildTab = (typeof IMAGE_BUILD_TABS)[number];
export type ImageBuildPageSearch = ImageBuildQueueSearch & { tab: ImageBuildTab };

type ImageBuildPageProps = {
  search: ImageBuildPageSearch;
  onSearchChange: (s: ImageBuildPageSearch) => void;
};

/** 平台区"镜像构建"（plan-custom-images.md 第九节）：构建设置与跨租户构建队列两个标签页。 */
export function ImageBuildPage({ search, onSearchChange }: ImageBuildPageProps) {
  const { t } = useTranslation(["platform", "nav"]);
  const { tab, ...queue } = search;
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.imageBuild")}
        description={t("nav:descriptions.imageBuild")}
      />
      <Tabs value={tab} onValueChange={(v) => onSearchChange({ tab: v as ImageBuildTab })}>
        <TabsList>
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
          <ImageBuildQueue search={queue} onSearchChange={(s) => onSearchChange({ ...s, tab })} />
        </TabsContent>
      </Tabs>
    </div>
  );
}
