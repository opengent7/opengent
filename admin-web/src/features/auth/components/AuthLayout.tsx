import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { BrandMark } from "~/components/BrandMark";
import { publicBrandingQuery } from "~/features/auth/api";
import { LocaleThemeToggles } from "~/features/shell/components/LocaleThemeToggles";

type AuthLayoutProps = { children: (product: string) => ReactNode };

type BrandProps = {
  product: string;
  lightAssetId?: string;
  darkAssetId?: string;
};

export function AuthLayout({ children }: AuthLayoutProps) {
  const { t } = useTranslation("auth");
  const branding = useQuery(publicBrandingQuery());
  const brand = branding.data?.branding;
  const product = brand?.display_name || "OpenGent";
  return (
    <div className="relative flex min-h-svh flex-col bg-background">
      <header className="flex h-14 items-center justify-between px-4 sm:px-6">
        <Brand
          product={product}
          lightAssetId={brand?.logo_light_asset_id}
          darkAssetId={brand?.logo_dark_asset_id}
        />
        <LocaleThemeToggles />
      </header>
      <main className="flex flex-1 flex-col items-center justify-center px-6 py-12">
        <div className="flex w-full max-w-sm flex-col gap-6 *:data-[slot=card]:shadow-sm *:data-[slot=card]:[--card-spacing:--spacing(6)] **:data-[slot=card-title]:text-xl **:data-[slot=card-title]:font-medium **:data-[slot=card-title]:tracking-tight">
          {children(product)}
        </div>
      </main>
      <footer className="px-6 py-4 text-center text-xs text-muted-foreground">
        {t("layout.footer", { product, year: new Date().getFullYear() })}
      </footer>
    </div>
  );
}

function Brand({ product, lightAssetId, darkAssetId }: BrandProps) {
  return (
    <div className="relative flex items-center gap-2.5 text-sm font-medium">
      <BrandMark
        key={`${lightAssetId ?? ""}:${darkAssetId ?? ""}`}
        label={product}
        lightAssetId={lightAssetId}
        darkAssetId={darkAssetId}
        size="md"
        tone="primary"
      />
      {product}
    </div>
  );
}
