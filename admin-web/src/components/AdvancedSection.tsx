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
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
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
  open: controlledOpen,
  onOpenChange,
  testId,
  children,
}: AdvancedSectionProps) {
  const [uncontrolledOpen, setUncontrolledOpen] = useState(defaultOpen || forceOpen);
  const [prevForceOpen, setPrevForceOpen] = useState(forceOpen);
  const isControlled = controlledOpen !== undefined;
  if (forceOpen !== prevForceOpen) {
    setPrevForceOpen(forceOpen);
    if (forceOpen) {
      if (!isControlled) setUncontrolledOpen(true);
    }
  }
  const expanded = isControlled ? controlledOpen : uncontrolledOpen;
  const toggle = () => {
    const next = !expanded;
    if (!isControlled) setUncontrolledOpen(next);
    onOpenChange?.(next);
  };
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
            onClick={toggle}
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
