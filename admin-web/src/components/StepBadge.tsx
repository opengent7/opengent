export function StepBadge({ step }: { step: number }) {
  return (
    <span
      aria-hidden="true"
      className="inline-flex size-6 shrink-0 items-center justify-center rounded-full border bg-muted text-xs font-medium text-foreground tabular-nums"
    >
      {step}
    </span>
  );
}
