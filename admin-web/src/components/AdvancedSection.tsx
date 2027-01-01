import { ChevronDownIcon, ChevronRightIcon } from "~/components/icons";
import { type ReactNode, useState } from "react";

import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";

type AdvancedSectionProps = {
  title: string;
  description?: string;
  badge?: string;
  borderless?: boolean;
  defaultOpen?: boolean;
  forceOpen?: boolean;
  testId?: string;
  children: ReactNode;
};

export function AdvancedSection({
  title,
  description,
  badge,
  borderless = false,
  defaultOpen = false,
  forceOpen = false,
  testId,
  children,
}: AdvancedSectionProps) {
  const [open, setOpen] = useState(defaultOpen || forceOpen);
  const [prevForceOpen, setPrevForceOpen] = useState(forceOpen);
  if (forceOpen !== prevForceOpen) {
    setPrevForceOpen(forceOpen);
    if (forceOpen) setOpen(true);
  }
  const expanded = open;
  return (
    <div
      className={borderless ? "flex flex-col gap-3" : "flex flex-col gap-3 border-t pt-4"}
      data-testid={testId}
    >
      <div className="flex flex-col gap-1">
        <div className="flex items-center gap-2">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="-ml-2 h-8 text-xs font-medium text-muted-foreground hover:text-foreground"
            aria-expanded={expanded}
            onClick={() => setOpen((v) => !v)}
          >
            {expanded ? (
              <ChevronDownIcon data-icon="inline-start" />
            ) : (
              <ChevronRightIcon data-icon="inline-start" />
            )}
            <span>{title}</span>
          </Button>
          {badge ? (
            <Badge variant="secondary" className="text-xs font-normal">
              {badge}
            </Badge>
          ) : null}
        </div>
        {description ? <p className="text-xs text-muted-foreground">{description}</p> : null}
      </div>
      {expanded ? <div className="flex flex-col gap-4">{children}</div> : null}
    </div>
  );
}
