import { CircleHelpIcon } from "lucide-react";
import type * as React from "react";
import { useTranslation } from "react-i18next";

import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { cn } from "~/lib/utils";

type HelpTipProps = {
  /** 提示正文。 */
  content: React.ReactNode;
  /** 无障碍标签；省略时使用通用的“查看说明 / More info”。 */
  label?: string;
  side?: React.ComponentProps<typeof PopoverContent>["side"];
  align?: React.ComponentProps<typeof PopoverContent>["align"];
  className?: string;
};

/**
 * 问号说明提示：悬浮或点击问号图标后展示完整说明，避免长段解释铺满表单页面。
 * 放在 FieldLabel 同级旁边使用，避免点击问号误触 Switch / Checkbox。
 */
export function HelpTip({
  content,
  label,
  side = "top",
  align = "start",
  className,
}: HelpTipProps) {
  const { t } = useTranslation("common");
  return (
    <Popover>
      <PopoverTrigger
        type="button"
        openOnHover
        delay={150}
        closeDelay={100}
        aria-label={label ?? t("actions.helpTip")}
        className={cn(
          "inline-flex size-4 shrink-0 cursor-pointer items-center justify-center rounded-full text-muted-foreground transition-colors hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/50 focus-visible:outline-hidden",
          className,
        )}
      >
        <CircleHelpIcon className="size-3.5" aria-hidden="true" />
      </PopoverTrigger>
      <PopoverContent
        side={side}
        align={align}
        className="w-80 max-w-[calc(100vw-2rem)] gap-1.5 p-3 text-xs leading-relaxed text-popover-foreground"
      >
        {content}
      </PopoverContent>
    </Popover>
  );
}
