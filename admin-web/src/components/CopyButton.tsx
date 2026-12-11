import { CheckIcon, CopyIcon } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import { toast } from "~/components/ui/toast";
import { cn } from "~/lib/utils";

type CopyButtonProps = {
  value: string;
  label?: string;
  showLabel?: boolean;
  /** 覆盖按钮文案（默认展示 common:actions.copy / actions.copied）。 */
  textLabel?: string;
  /** 复制成功时弹出提示（默认仅切换对勾图标）。 */
  successToast?: string;
  variant?: "ghost" | "outline" | "secondary";
  size?: "xs" | "sm" | "icon-xs" | "icon-sm";
  className?: string;
};

export function CopyButton({
  value,
  label,
  showLabel = false,
  textLabel,
  successToast,
  variant = "ghost",
  size = showLabel ? "xs" : "icon-xs",
  className,
}: CopyButtonProps) {
  const { t } = useTranslation("common");
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current) clearTimeout(timerRef.current);
    };
  }, []);

  const onCopy = async () => {
    try {
      await navigator.clipboard.writeText(value);
      setCopied(true);
      if (successToast) {
        toast.add({ type: "success", title: successToast });
      }
      if (timerRef.current) clearTimeout(timerRef.current);
      timerRef.current = setTimeout(() => setCopied(false), 1500);
    } catch {
      toast.add({ type: "error", title: t("actions.copyFailed") });
    }
  };

  const baseLabel = copied ? t("actions.copied") : t("actions.copy");
  const ariaLabel = label ? `${baseLabel} ${label}` : baseLabel;

  return (
    <Button
      type="button"
      variant={variant}
      size={size}
      aria-label={ariaLabel}
      title={ariaLabel}
      className={cn("shrink-0 text-muted-foreground hover:text-foreground", className)}
      onClick={() => void onCopy()}
    >
      {copied ? (
        <CheckIcon className="size-3.5 text-success-foreground" />
      ) : (
        <CopyIcon className="size-3.5" />
      )}
      {showLabel ? <span>{textLabel ?? baseLabel}</span> : null}
    </Button>
  );
}
