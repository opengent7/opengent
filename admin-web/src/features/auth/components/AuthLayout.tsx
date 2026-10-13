import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { publicBrandingQuery } from "~/features/auth/api";
import { LocaleThemeToggles } from "~/features/shell/components/LocaleThemeToggles";

type AuthLayoutProps = { children: (product: string) => ReactNode };

/** 未进入壳层的页面（登录、改密、无权访问）：居中卡片，右上角语言与主题切换，平台品牌名。 */
export function AuthLayout({ children }: AuthLayoutProps) {
  const branding = useQuery(publicBrandingQuery());
  const product = branding.data?.branding.display_name || "OpenGent";
  return (
    <div className="relative flex min-h-svh flex-col items-center justify-center bg-muted/40 p-6">
      <div className="absolute top-4 right-4">
        <LocaleThemeToggles />
      </div>
      <div className="flex w-full max-w-sm flex-col gap-6">
        <div className="flex items-center justify-center gap-2 text-lg font-semibold">
          {product}
        </div>
        {children(product)}
      </div>
    </div>
  );
}
