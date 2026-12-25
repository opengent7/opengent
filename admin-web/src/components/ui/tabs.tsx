"use client";

import * as React from "react";
import { Tabs as TabsPrimitive } from "@base-ui/react/tabs";
import { cva, type VariantProps } from "class-variance-authority";
import { ChevronLeftIcon, ChevronRightIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";
import { cn } from "~/lib/utils";

function Tabs({ className, orientation = "horizontal", ...props }: TabsPrimitive.Root.Props) {
  return (
    <TabsPrimitive.Root
      data-slot="tabs"
      data-orientation={orientation}
      className={cn("group/tabs flex gap-2 data-horizontal:flex-col", className)}
      {...props}
    />
  );
}

const tabsListVariants = cva(
  "group/tabs-list inline-flex w-fit items-center justify-center rounded-lg p-[3px] text-muted-foreground group-data-horizontal/tabs:h-9 group-data-vertical/tabs:h-fit group-data-vertical/tabs:flex-col data-[variant=line]:rounded-none",
  {
    variants: {
      variant: {
        default: "bg-muted",
        line: "no-scrollbar w-full justify-start gap-1 overflow-x-auto overflow-y-hidden border-b bg-transparent p-0 group-data-horizontal/tabs:h-10 data-[fade=both]:mask-[linear-gradient(to_right,transparent,black_3rem,black_calc(100%-3rem),transparent)] data-[fade=end]:mask-[linear-gradient(to_right,black_calc(100%-3rem),transparent)] data-[fade=start]:mask-[linear-gradient(to_right,transparent,black_3rem)]",
      },
    },
    defaultVariants: {
      variant: "default",
    },
  },
);

type ScrollFadeState = { start: boolean; end: boolean };

function useScrollFade(
  ref: React.RefObject<HTMLElement | null>,
  enabled: boolean,
): ScrollFadeState {
  const [fade, setFade] = React.useState<ScrollFadeState>({ start: false, end: false });
  React.useEffect(() => {
    const el = ref.current;
    if (!enabled || !el) return;
    let rafId: number | null = null;
    let scheduled = false;
    let lastFade = el.dataset.fade;
    const update = () => {
      const start = el.scrollLeft > 1;
      const end = el.scrollLeft + el.clientWidth < el.scrollWidth - 1;
      const nextFade = start && end ? "both" : start ? "start" : end ? "end" : "none";
      if (nextFade !== lastFade) {
        lastFade = nextFade;
        el.dataset.fade = nextFade;
      }
      setFade((prev) => (prev.start === start && prev.end === end ? prev : { start, end }));
    };
    const scheduleUpdate = () => {
      if (scheduled) return;
      scheduled = true;
      const id = requestAnimationFrame(() => {
        scheduled = false;
        rafId = null;
        update();
      });
      if (scheduled) {
        rafId = id;
      }
    };
    const active = el.querySelector<HTMLElement>("[data-active], [aria-current='page']");
    if (active && active.offsetLeft + active.offsetWidth > el.clientWidth) {
      el.scrollLeft = active.offsetLeft + active.offsetWidth - el.clientWidth + 48;
    }
    update();
    el.addEventListener("scroll", scheduleUpdate, { passive: true });
    const resizeObserver = typeof ResizeObserver === "function" ? new ResizeObserver(update) : null;
    resizeObserver?.observe(el);
    const mutationObserver =
      typeof MutationObserver === "function" ? new MutationObserver(scheduleUpdate) : null;
    mutationObserver?.observe(el, { childList: true });
    return () => {
      if (rafId !== null) cancelAnimationFrame(rafId);
      scheduled = false;
      el.removeEventListener("scroll", scheduleUpdate);
      resizeObserver?.disconnect();
      mutationObserver?.disconnect();
    };
  }, [ref, enabled]);
  return fade;
}

function LineTabsList({ className, ...props }: TabsPrimitive.List.Props) {
  const { t } = useTranslation("shell");
  const ref = React.useRef<HTMLDivElement>(null);
  const fade = useScrollFade(ref, true);
  const scrollBy = (delta: number) => {
    ref.current?.scrollBy({ left: delta, behavior: "smooth" });
  };
  return (
    <div className="relative flex min-w-0 items-center">
      {fade.start ? (
        <button
          type="button"
          tabIndex={-1}
          aria-label={t("tabs.scrollLeft")}
          onClick={() => scrollBy(-200)}
          className="absolute left-0 z-10 flex size-6 items-center justify-center rounded-full border bg-background/95 text-muted-foreground shadow-xs transition-colors hover:text-foreground"
        >
          <ChevronLeftIcon className="size-3.5" />
        </button>
      ) : null}
      <TabsPrimitive.List
        ref={ref}
        data-slot="tabs-list"
        data-variant="line"
        className={cn(tabsListVariants({ variant: "line" }), className)}
        {...props}
      />
      {fade.end ? (
        <button
          type="button"
          tabIndex={-1}
          aria-label={t("tabs.scrollRight")}
          onClick={() => scrollBy(200)}
          className="absolute right-0 z-10 flex size-6 items-center justify-center rounded-full border bg-background/95 text-muted-foreground shadow-xs transition-colors hover:text-foreground"
        >
          <ChevronRightIcon className="size-3.5" />
        </button>
      ) : null}
    </div>
  );
}

function TabsList({
  className,
  variant = "default",
  ...props
}: TabsPrimitive.List.Props & VariantProps<typeof tabsListVariants>) {
  if (variant === "line") {
    return <LineTabsList className={className} {...props} />;
  }
  return (
    <TabsPrimitive.List
      data-slot="tabs-list"
      data-variant={variant}
      className={cn(tabsListVariants({ variant }), className)}
      {...props}
    />
  );
}

function TabsTrigger({ className, ...props }: TabsPrimitive.Tab.Props) {
  return (
    <TabsPrimitive.Tab
      data-slot="tabs-trigger"
      className={cn(
        "relative inline-flex h-[calc(100%-1px)] flex-1 items-center justify-center gap-1.5 rounded-md border border-transparent px-2.5 py-0.5 text-sm font-medium whitespace-nowrap text-muted-foreground transition-all group-data-vertical/tabs:w-full group-data-vertical/tabs:justify-start group-data-vertical/tabs:py-[calc(--spacing(1.25))] hover:text-foreground focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-1 focus-visible:outline-ring disabled:pointer-events-none disabled:opacity-50 has-data-[icon=inline-end]:pr-1 has-data-[icon=inline-start]:pl-1 aria-disabled:pointer-events-none aria-disabled:opacity-50 dark:hover:text-foreground [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-3.5",
        "group-data-[variant=line]/tabs-list:h-full group-data-[variant=line]/tabs-list:flex-none group-data-[variant=line]/tabs-list:rounded-none group-data-[variant=line]/tabs-list:px-3 group-data-[variant=line]/tabs-list:bg-transparent group-data-[variant=line]/tabs-list:data-active:bg-transparent dark:group-data-[variant=line]/tabs-list:data-active:border-transparent dark:group-data-[variant=line]/tabs-list:data-active:bg-transparent",
        "data-active:bg-background data-active:text-foreground dark:data-active:border-input dark:data-active:bg-input/30 dark:data-active:text-foreground",
        "after:absolute after:bg-foreground after:opacity-0 after:transition-opacity group-data-horizontal/tabs:after:inset-x-0 group-data-horizontal/tabs:after:bottom-0 group-data-horizontal/tabs:after:h-0.5 group-data-vertical/tabs:after:inset-y-0 group-data-vertical/tabs:after:-right-1 group-data-vertical/tabs:after:w-0.5 group-data-[variant=line]/tabs-list:data-active:after:opacity-100",
        className,
      )}
      {...props}
    />
  );
}

function TabsContent({ className, ...props }: TabsPrimitive.Panel.Props) {
  return (
    <TabsPrimitive.Panel
      data-slot="tabs-content"
      className={cn("flex-1 text-sm outline-none", className)}
      {...props}
    />
  );
}

export { Tabs, TabsList, TabsTrigger, TabsContent, tabsListVariants };
