import { ConstructionIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";

type SectionPlaceholderProps = { navKey: string };

/** 尚未实现的页面（W3 / W4 逐个替换）：显示导航中的标题与说明。 */
export function SectionPlaceholder({ navKey }: SectionPlaceholderProps) {
  const { t } = useTranslation(["nav", "common"]);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t(`nav:items.${navKey}` as never)}
        description={t(`nav:descriptions.${navKey}` as never)}
      />
      <Empty className="border">
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <ConstructionIcon />
          </EmptyMedia>
          <EmptyTitle>{t("common:placeholder.title")}</EmptyTitle>
          <EmptyDescription>{t("common:placeholder.description")}</EmptyDescription>
        </EmptyHeader>
      </Empty>
    </div>
  );
}
