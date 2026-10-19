import { useId } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Tooltip, TooltipContent, TooltipTrigger } from "~/components/ui/tooltip";

/** SSH 主机的隔离提示，支持鼠标悬停和键盘聚焦。 */
export function TrustedHostBadge() {
  const { t } = useTranslation("machines");
  const descriptionId = useId();
  return (
    <Tooltip>
      <TooltipTrigger
        aria-describedby={descriptionId}
        render={<Badge variant="outline" render={<button type="button" />} />}
      >
        {t("trustedHost.label")}
      </TooltipTrigger>
      <TooltipContent id={descriptionId} role="tooltip">
        {t("trustedHost.description")}
      </TooltipContent>
    </Tooltip>
  );
}
