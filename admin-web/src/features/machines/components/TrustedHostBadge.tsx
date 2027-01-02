import { useId, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Tooltip, TooltipContent, TooltipTrigger } from "~/components/ui/tooltip";

function TrustedHostBadgeTooltip({
  label,
  description,
  restoreFocus,
}: {
  label: string;
  description: string;
  restoreFocus: boolean;
}) {
  const descriptionId = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);

  useLayoutEffect(() => {
    const active = document.activeElement;
    if (restoreFocus && (!active || active === document.body)) {
      triggerRef.current?.focus({ preventScroll: true });
    }
  }, [restoreFocus]);

  return (
    <Tooltip defaultOpen>
      <TooltipTrigger
        ref={triggerRef}
        aria-describedby={descriptionId}
        render={<Badge variant="outline" render={<button type="button" />} />}
      >
        {label}
      </TooltipTrigger>
      <TooltipContent id={descriptionId} role="tooltip">
        {description}
      </TooltipContent>
    </Tooltip>
  );
}

export function TrustedHostBadge() {
  const { t } = useTranslation("machines");
  const [activation, setActivation] = useState<"hover" | "focus" | null>(null);
  const lastPointerTypeRef = useRef<string | undefined>(undefined);
  const label = t("trustedHost.label");

  if (activation !== null) {
    return (
      <TrustedHostBadgeTooltip
        label={label}
        description={t("trustedHost.description")}
        restoreFocus={activation === "focus"}
      />
    );
  }

  return (
    <Badge
      variant="outline"
      render={
        <button
          type="button"
          onPointerDown={(e) => {
            lastPointerTypeRef.current = e.pointerType;
          }}
          onPointerEnter={(e) => {
            lastPointerTypeRef.current = e.pointerType;
            if (e.pointerType === "touch") return;
            setActivation("hover");
          }}
          onMouseEnter={() => {
            if (lastPointerTypeRef.current === "touch") return;
            setActivation("hover");
          }}
          onFocus={() => setActivation("focus")}
        />
      }
    >
      {label}
    </Badge>
  );
}
