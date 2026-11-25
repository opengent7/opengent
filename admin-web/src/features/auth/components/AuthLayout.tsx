import { useQuery } from "@tanstack/react-query";
import { KeyRoundIcon, ServerIcon, ShieldCheckIcon } from "lucide-react";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { publicBrandingQuery } from "~/features/auth/api";
import { LocaleThemeToggles } from "~/features/shell/components/LocaleThemeToggles";

type AuthLayoutProps = { children: (product: string) => ReactNode };

type BrandProps = { product: string };

const FEATURES = [
  { key: "instances", icon: ServerIcon },
  { key: "governance", icon: KeyRoundIcon },
  { key: "security", icon: ShieldCheckIcon },
] as const;

/**
 * 未进入壳层的页面（登录、改密、无权访问等）：宽屏左侧为品牌介绍面板，右侧为表单卡片；
 * 窄屏只保留表单。右上角语言与主题切换，品牌名取平台公开品牌设置。
 */
export function AuthLayout({ children }: AuthLayoutProps) {
  const { t } = useTranslation("auth");
  const branding = useQuery(publicBrandingQuery());
  const product = branding.data?.branding.display_name || "OpenGent";
  return (
    <div className="grid min-h-svh bg-background lg:grid-cols-[minmax(0,1fr)_minmax(0,1.1fr)]">
      <aside className="relative hidden overflow-hidden border-r bg-muted/40 p-10 lg:flex lg:flex-col lg:justify-between">
        <div
          aria-hidden
          className="pointer-events-none absolute inset-0 bg-[linear-gradient(to_right,var(--border)_1px,transparent_1px),linear-gradient(to_bottom,var(--border)_1px,transparent_1px)] mask-[radial-gradient(ellipse_at_top_left,black_20%,transparent_70%)] bg-size-[44px_44px]"
        />
        <div
          aria-hidden
          className="pointer-events-none absolute -top-40 -left-40 size-[32rem] rounded-full bg-primary/10 blur-3xl"
        />
        <Brand product={product} />
        <div className="relative flex max-w-md flex-col gap-8">
          <div className="flex flex-col gap-3">
            <h2 className="text-3xl font-semibold tracking-tight text-balance">
              {t("layout.headline")}
            </h2>
            <p className="text-base text-muted-foreground">{t("layout.subtitle", { product })}</p>
          </div>
          <ul className="flex flex-col gap-5">
            {FEATURES.map(({ key, icon: Icon }) => (
              <li key={key} className="flex gap-3">
                <span className="flex size-8 shrink-0 items-center justify-center rounded-md border bg-background shadow-xs">
                  <Icon className="size-4 text-muted-foreground" />
                </span>
                <div className="flex flex-col gap-0.5">
                  <span className="text-sm font-medium">{t(`layout.features.${key}.title`)}</span>
                  <span className="text-sm text-muted-foreground">
                    {t(`layout.features.${key}.description`)}
                  </span>
                </div>
              </li>
            ))}
          </ul>
        </div>
        <p className="relative text-xs text-muted-foreground">
          {t("layout.footer", { product, year: new Date().getFullYear() })}
        </p>
      </aside>
      <main className="relative flex flex-col items-center justify-center px-6 py-16">
        <div className="absolute top-4 right-4">
          <LocaleThemeToggles />
        </div>
        <div className="absolute top-5 left-6 lg:hidden">
          <Brand product={product} />
        </div>
        <div className="flex w-full max-w-sm flex-col gap-6 *:data-[slot=card]:shadow-lg *:data-[slot=card]:shadow-foreground/5 *:data-[slot=card]:[--card-spacing:--spacing(6)] **:data-[slot=card-description]:text-sm **:data-[slot=card-title]:text-xl **:data-[slot=card-title]:font-semibold **:data-[slot=card-title]:tracking-tight">
          {children(product)}
        </div>
      </main>
    </div>
  );
}

function Brand({ product }: BrandProps) {
  return (
    <div className="relative flex items-center gap-2.5 text-base font-semibold">
      <span className="flex size-7 items-center justify-center rounded-md bg-primary text-sm text-primary-foreground">
        {product.slice(0, 1).toUpperCase()}
      </span>
      {product}
    </div>
  );
}
