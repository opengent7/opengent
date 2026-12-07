import { useId } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Tooltip, TooltipContent, TooltipTrigger } from "~/components/ui/tooltip";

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
