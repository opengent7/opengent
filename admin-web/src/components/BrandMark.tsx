import { useState } from "react";

import { cn } from "~/lib/utils";

type BrandMarkProps = {
  label: string;
  lightAssetId?: string;
  darkAssetId?: string;
  size?: "sm" | "md";
  tone?: "sidebar" | "primary";
};

export function BrandMark({
  label,
  lightAssetId,
  darkAssetId,
  size = "sm",
  tone = "sidebar",
}: BrandMarkProps) {
  const [brokenIds, setBrokenIds] = useState<readonly string[]>([]);
  const markBroken = (id: string) =>
    setBrokenIds((prev) => (prev.includes(id) ? prev : [...prev, id]));

  const lightId = lightAssetId && !brokenIds.includes(lightAssetId) ? lightAssetId : undefined;
  const darkId = darkAssetId && !brokenIds.includes(darkAssetId) ? darkAssetId : undefined;
  const resolvedLight = lightId ?? darkId;
  const resolvedDark = darkId ?? lightId;

  const boxSize = size === "md" ? "size-7" : "size-6";
  const textSize = size === "md" ? "text-sm" : "text-xs";

  if (resolvedLight || resolvedDark) {
    return (
      <span
        className={cn(
          "flex shrink-0 items-center justify-center overflow-hidden rounded-md",
          boxSize,
        )}
      >
        {resolvedLight ? (
          <img
            src={`/api/v1/brand-assets/${resolvedLight}`}
            alt={label}
            className={cn(
              "size-full object-contain",
              resolvedDark && resolvedDark !== resolvedLight ? "dark:hidden" : undefined,
            )}
            onError={() => markBroken(resolvedLight)}
          />
        ) : null}
        {resolvedDark && resolvedDark !== resolvedLight ? (
          <img
            src={`/api/v1/brand-assets/${resolvedDark}`}
            alt={label}
            className="hidden size-full object-contain dark:block"
            onError={() => markBroken(resolvedDark)}
          />
        ) : null}
      </span>
    );
  }

  return (
    <span
      className={cn(
        "flex shrink-0 items-center justify-center rounded-md font-medium",
        boxSize,
        textSize,
        tone === "primary"
          ? "bg-primary text-primary-foreground"
          : "bg-sidebar-primary text-sidebar-primary-foreground",
      )}
    >
      {label.slice(0, 1).toUpperCase()}
    </span>
  );
}
