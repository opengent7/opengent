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
  const [lightBroken, setLightBroken] = useState(false);
  const [darkBroken, setDarkBroken] = useState(false);

  const lightId = lightBroken ? undefined : lightAssetId;
  const darkId = darkBroken ? undefined : darkAssetId;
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
            onError={() => {
              if (resolvedLight === lightAssetId) setLightBroken(true);
              else setDarkBroken(true);
            }}
          />
        ) : null}
        {resolvedDark && resolvedDark !== resolvedLight ? (
          <img
            src={`/api/v1/brand-assets/${resolvedDark}`}
            alt={label}
            className="hidden size-full object-contain dark:block"
            onError={() => setDarkBroken(true)}
          />
        ) : null}
      </span>
    );
  }

  return (
    <span
      className={cn(
        "flex shrink-0 items-center justify-center rounded-md font-semibold",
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
