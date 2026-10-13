import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { cn } from "~/lib/utils";
import { type StatusKind, statusStyle, type Tone } from "~/lib/status";

const TONE_CLASS: Record<Tone, string> = {
  success: "bg-success/10 text-success-foreground",
  warning: "bg-warning/10 text-warning-foreground",
  error: "bg-error/10 text-error-foreground",
  info: "bg-info/10 text-info-foreground",
  neutral: "bg-muted text-muted-foreground",
  progress: "bg-info/10 text-info-foreground",
};

type StatusBadgeProps = { kind: StatusKind; status: string; className?: string };

/** 统一的状态徽标：颜色 + 图标 + 文案，映射集中在 lib/status.ts。 */
export function StatusBadge({ kind, status, className }: StatusBadgeProps) {
  const { t, i18n } = useTranslation("status");
  const style = statusStyle(kind, status);
  const key = `status:${kind}.${status}`;
  return (
    <Badge variant="ghost" className={cn(TONE_CLASS[style.tone], className)}>
      <style.icon
        data-icon="inline-start"
        className={cn(style.tone === "progress" && "animate-spin")}
      />
      {i18n.exists(key) ? t(key as never) : status}
    </Badge>
  );
}
