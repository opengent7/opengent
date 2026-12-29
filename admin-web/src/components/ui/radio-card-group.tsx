"use client";

import { Radio as RadioPrimitive } from "@base-ui/react/radio";
import { RadioGroup as RadioGroupPrimitive } from "@base-ui/react/radio-group";

import { cn } from "~/lib/utils";

function RadioCardGroup<Value extends string = string>({
  className,
  ...props
}: RadioGroupPrimitive.Props<Value>) {
  return (
    <RadioGroupPrimitive
      data-slot="radio-card-group"
      className={cn("grid gap-2.5", className)}
      {...props}
    />
  );
}

function RadioCardItem<Value extends string = string>({
  className,
  ...props
}: Omit<RadioPrimitive.Root.Props<Value>, "render" | "nativeButton">) {
  return (
    <RadioPrimitive.Root
      data-slot="radio-card-item"
      render={<button type="button" />}
      nativeButton
      className={cn(
        "flex flex-col items-start gap-1.5 rounded-lg border border-border bg-background p-3 text-left text-foreground transition-colors outline-none hover:bg-muted/50 focus-visible:border-ring focus-visible:ring-2 focus-visible:ring-ring/40 data-checked:border-foreground data-checked:bg-accent/60 data-disabled:cursor-not-allowed data-disabled:opacity-50 data-disabled:hover:bg-background",
        className,
      )}
      {...props}
    />
  );
}

export { RadioCardGroup, RadioCardItem };
