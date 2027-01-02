import { CircleHelpIcon } from "~/components/icons";
import {
  type ComponentProps,
  type ReactNode,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useTranslation } from "react-i18next";

import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { cn } from "~/lib/utils";

const HELP_TIP_OPEN_DELAY_MS = 150;
const HELP_TIP_CLOSE_DELAY_MS = 100;

const TRIGGER_BASE_CLASSNAME =
  "-m-1 inline-flex size-6 shrink-0 cursor-pointer items-center justify-center rounded-full text-muted-foreground transition-colors hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/50 focus-visible:outline-hidden";

type HelpTipActivation = { kind: "hover" } | { kind: "click" };

type HelpTipProps = {
  content: ReactNode;
  label?: string;
  side?: ComponentProps<typeof PopoverContent>["side"];
  align?: ComponentProps<typeof PopoverContent>["align"];
  className?: string;
};

function HelpTipPopover({
  content,
  ariaLabel,
  side,
  align,
  triggerClassName,
  activation,
}: {
  content: ReactNode;
  ariaLabel: string;
  side: ComponentProps<typeof PopoverContent>["side"];
  align: ComponentProps<typeof PopoverContent>["align"];
  triggerClassName: string;
  activation: HelpTipActivation;
}) {
  const [open, setOpen] = useState(true);
  const [openedByHover, setOpenedByHover] = useState(activation.kind === "hover");
  const triggerRef = useRef<HTMLButtonElement>(null);
  const clickLockedRef = useRef(activation.kind === "click");

  useLayoutEffect(() => {
    const active = document.activeElement;
    if (activation.kind === "click" && (!active || active === document.body)) {
      triggerRef.current?.focus({ preventScroll: true });
    }
  }, [activation.kind]);

  return (
    <Popover
      open={open}
      onOpenChange={(next, details) => {
        if (!next && clickLockedRef.current && details.reason === "trigger-hover") {
          details.cancel();
          return;
        }
        if (!next) {
          clickLockedRef.current = false;
        } else {
          setOpenedByHover(details.reason === "trigger-hover");
          if (details.reason === "trigger-press") {
            clickLockedRef.current = true;
          }
        }
        setOpen(next);
      }}
    >
      <PopoverTrigger
        ref={triggerRef}
        type="button"
        openOnHover
        delay={HELP_TIP_OPEN_DELAY_MS}
        closeDelay={HELP_TIP_CLOSE_DELAY_MS}
        aria-label={ariaLabel}
        className={triggerClassName}
      >
        <CircleHelpIcon className="size-3.5" aria-hidden="true" />
      </PopoverTrigger>
      <PopoverContent
        side={side}
        align={align}
        initialFocus={openedByHover ? false : undefined}
        finalFocus={openedByHover ? false : undefined}
        className="w-80 max-w-[calc(100vw-2rem)] gap-1.5 p-3 text-xs leading-relaxed text-popover-foreground"
      >
        {content}
      </PopoverContent>
    </Popover>
  );
}

export function HelpTip({
  content,
  label,
  side = "top",
  align = "start",
  className,
}: HelpTipProps) {
  const { t } = useTranslation("common");
  const [activation, setActivation] = useState<HelpTipActivation | null>(null);
  const hoverTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const lastPointerTypeRef = useRef<string | undefined>(undefined);

  const clearHoverTimer = () => {
    if (hoverTimerRef.current !== null) {
      clearTimeout(hoverTimerRef.current);
      hoverTimerRef.current = null;
    }
  };

  useEffect(() => {
    return () => {
      if (hoverTimerRef.current !== null) {
        clearTimeout(hoverTimerRef.current);
        hoverTimerRef.current = null;
      }
    };
  }, []);

  const ariaLabel = label ?? t("actions.helpTip");
  const triggerClassName = cn(TRIGGER_BASE_CLASSNAME, className);

  if (activation !== null) {
    return (
      <HelpTipPopover
        content={content}
        ariaLabel={ariaLabel}
        side={side}
        align={align}
        triggerClassName={triggerClassName}
        activation={activation}
      />
    );
  }

  const scheduleHoverMount = () => {
    clearHoverTimer();
    hoverTimerRef.current = setTimeout(() => {
      hoverTimerRef.current = null;
      setActivation({ kind: "hover" });
    }, HELP_TIP_OPEN_DELAY_MS);
  };

  return (
    <button
      type="button"
      data-slot="popover-trigger"
      aria-haspopup="dialog"
      aria-expanded={false}
      aria-label={ariaLabel}
      className={triggerClassName}
      onPointerDown={(e) => {
        lastPointerTypeRef.current = e.pointerType;
      }}
      onPointerEnter={(e) => {
        lastPointerTypeRef.current = e.pointerType;
        if (e.pointerType === "touch") return;
        scheduleHoverMount();
      }}
      onMouseEnter={() => {
        if (lastPointerTypeRef.current === "touch" || hoverTimerRef.current !== null) return;
        scheduleHoverMount();
      }}
      onPointerLeave={clearHoverTimer}
      onMouseLeave={clearHoverTimer}
      onClick={() => {
        clearHoverTimer();
        setActivation({ kind: "click" });
      }}
    >
      <CircleHelpIcon className="size-3.5" aria-hidden="true" />
    </button>
  );
}
