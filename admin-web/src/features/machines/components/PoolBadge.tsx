import { useId } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Tooltip, TooltipContent, TooltipTrigger } from "~/components/ui/tooltip";

/** 平台资源池机器的标记（需求文档 §6.8.7）：由超级管理员分配给本租户，只读。支持鼠标悬停和键盘聚焦查看说明。 */
export function PoolBadge() {
  const { t } = useTranslation("machines");
  const descriptionId = useId();
  return (
    <Tooltip>
      <TooltipTrigger
        aria-describedby={descriptionId}
        render={<Badge variant="secondary" render={<button type="button" />} />}
      >
        {t("pool.badge")}
      </TooltipTrigger>
      <TooltipContent id={descriptionId} role="tooltip">
        {t("pool.badgeHelp")}
      </TooltipContent>
    </Tooltip>
  );
}
