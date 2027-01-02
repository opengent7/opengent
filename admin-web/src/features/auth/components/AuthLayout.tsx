import { useQuery } from "@tanstack/react-query";
import { CheckIcon, LanguagesIcon, MonitorIcon, MoonIcon, SunIcon } from "~/components/icons";
import { type KeyboardEvent, type ReactNode, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { BrandMark } from "~/components/BrandMark";
import { Button } from "~/components/ui/button";
import { publicBrandingQuery } from "~/features/auth/api";
import { chooseLocale, isLocale, LOCALES } from "~/i18n";
import { cn } from "~/lib/utils";
import { useThemeStore } from "~/stores/theme";
import { COLOR_THEMES, type ColorTheme, THEME_MODES, type ThemeMode } from "~/theme/theme";

type AuthLayoutProps = { children: (product: string) => ReactNode };

type BrandProps = {
  product: string;
  lightAssetId?: string;
  darkAssetId?: string;
};

type MenuKind = "locale" | "theme";
type MenuFocusTarget = "checked" | "first" | "last";
type MenuState = { kind: MenuKind; focus: MenuFocusTarget };

const MODE_ICONS = { light: SunIcon, dark: MoonIcon, system: MonitorIcon } as const;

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
        <AuthLocaleThemeToggles />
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

function AuthLocaleThemeToggles() {
  const { t, i18n } = useTranslation("common");
  const mode = useThemeStore((s) => s.mode);
  const setMode = useThemeStore((s) => s.setMode);
  const color = useThemeStore((s) => s.color);
  const setColor = useThemeStore((s) => s.setColor);
  const ModeIcon = MODE_ICONS[mode];
  const [menuState, setMenuState] = useState<MenuState | null>(null);
  const openMenu = menuState?.kind ?? null;
  const containerRef = useRef<HTMLDivElement>(null);
  const localeBtnRef = useRef<HTMLButtonElement>(null);
  const themeBtnRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!openMenu) return;
    const onPointerDown = (e: PointerEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setMenuState(null);
      }
    };
    const onKeyDown = (e: globalThis.KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        const trigger = openMenu === "locale" ? localeBtnRef.current : themeBtnRef.current;
        setMenuState(null);
        trigger?.focus();
      }
    };
    document.addEventListener("pointerdown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [openMenu]);

  useEffect(() => {
    if (!menuState) return;
    const menu = menuRef.current;
    if (!menu) return;
    const items = Array.from(menu.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]'));
    if (items.length === 0) return;
    if (menuState.focus === "last") {
      items[items.length - 1]?.focus();
      return;
    }
    if (menuState.focus === "first") {
      items[0]?.focus();
      return;
    }
    const checked = items.find((item) => item.getAttribute("aria-checked") === "true");
    (checked ?? items[0])?.focus();
  }, [menuState]);

  const handleTriggerKeyDown = (e: KeyboardEvent<HTMLButtonElement>, kind: MenuKind) => {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setMenuState({ kind, focus: "first" });
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setMenuState({ kind, focus: "last" });
    }
  };

  const handleMenuKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const items = Array.from(
      e.currentTarget.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]'),
    );
    if (items.length === 0) return;
    const idx = items.indexOf(document.activeElement as HTMLButtonElement);
    if (e.key === "ArrowDown") {
      e.preventDefault();
      items[(idx + 1) % items.length]?.focus();
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      items[(idx - 1 + items.length) % items.length]?.focus();
    } else if (e.key === "Home") {
      e.preventDefault();
      items[0]?.focus();
    } else if (e.key === "End") {
      e.preventDefault();
      items[items.length - 1]?.focus();
    } else if (e.key === "Tab") {
      const trigger = openMenu === "locale" ? localeBtnRef.current : themeBtnRef.current;
      trigger?.focus();
      setMenuState(null);
    }
  };

  const itemClass =
    "relative flex min-h-8 w-full cursor-default items-center gap-2 rounded-md py-1.5 pr-8 pl-2 text-left text-sm outline-hidden select-none hover:bg-accent hover:text-accent-foreground focus-visible:bg-accent focus-visible:text-accent-foreground";

  return (
    <div ref={containerRef} className="flex items-center gap-1">
      <div className="relative">
        <Button
          ref={localeBtnRef}
          type="button"
          variant="ghost"
          size="icon"
          aria-label={t("appearance.language")}
          aria-haspopup="menu"
          aria-expanded={openMenu === "locale"}
          onClick={() =>
            setMenuState((cur) =>
              cur?.kind === "locale" ? null : { kind: "locale", focus: "checked" },
            )
          }
          onKeyDown={(e) => handleTriggerKeyDown(e, "locale")}
        >
          <LanguagesIcon />
        </Button>
        {openMenu === "locale" ? (
          <div
            ref={menuRef}
            role="menu"
            tabIndex={-1}
            aria-label={t("appearance.language")}
            onKeyDown={handleMenuKeyDown}
            className="absolute top-full right-0 z-50 mt-1 min-w-32 rounded-lg bg-popover p-1 text-popover-foreground shadow-lg ring-1 ring-border"
          >
            <div role="group" aria-label={t("appearance.language")}>
              {LOCALES.map((l) => {
                const selected = i18n.language === l;
                return (
                  <button
                    key={l}
                    type="button"
                    role="menuitemradio"
                    aria-checked={selected}
                    className={itemClass}
                    onClick={() => {
                      setMenuState(null);
                      if (isLocale(l)) void chooseLocale(l);
                      localeBtnRef.current?.focus();
                    }}
                  >
                    <span>{t(`locales.${l}`)}</span>
                    {selected ? (
                      <CheckIcon
                        className="pointer-events-none absolute right-2 size-3.5"
                        aria-hidden
                      />
                    ) : null}
                  </button>
                );
              })}
            </div>
          </div>
        ) : null}
      </div>
      <div className="relative">
        <Button
          ref={themeBtnRef}
          type="button"
          variant="ghost"
          size="icon"
          aria-label={t("appearance.mode")}
          aria-haspopup="menu"
          aria-expanded={openMenu === "theme"}
          onClick={() =>
            setMenuState((cur) =>
              cur?.kind === "theme" ? null : { kind: "theme", focus: "checked" },
            )
          }
          onKeyDown={(e) => handleTriggerKeyDown(e, "theme")}
        >
          <ModeIcon />
        </Button>
        {openMenu === "theme" ? (
          <div
            ref={menuRef}
            role="menu"
            tabIndex={-1}
            aria-label={t("appearance.mode")}
            onKeyDown={handleMenuKeyDown}
            className="absolute top-full right-0 z-50 mt-1 w-44 rounded-lg bg-popover p-1 text-popover-foreground shadow-lg ring-1 ring-border"
          >
            <div role="group" aria-label={t("appearance.mode")}>
              {THEME_MODES.map((m) => {
                const selected = mode === m;
                return (
                  <button
                    key={m}
                    type="button"
                    role="menuitemradio"
                    aria-checked={selected}
                    className={itemClass}
                    onClick={() => {
                      setMenuState(null);
                      setMode(m as ThemeMode);
                      themeBtnRef.current?.focus();
                    }}
                  >
                    <span>{t(`appearance.modes.${m}`)}</span>
                    {selected ? (
                      <CheckIcon
                        className="pointer-events-none absolute right-2 size-3.5"
                        aria-hidden
                      />
                    ) : null}
                  </button>
                );
              })}
            </div>
            <div role="separator" className="-mx-1 my-1 h-px bg-border/50" />
            <div role="group" aria-label={t("appearance.color")}>
              {COLOR_THEMES.map((c) => {
                const selected = color === c;
                return (
                  <button
                    key={c}
                    type="button"
                    role="menuitemradio"
                    aria-checked={selected}
                    className={cn(itemClass)}
                    onClick={() => {
                      setMenuState(null);
                      setColor(c as ColorTheme);
                      themeBtnRef.current?.focus();
                    }}
                  >
                    <span
                      data-theme={c}
                      aria-hidden
                      className="size-3 shrink-0 rounded-full bg-primary ring-1 ring-border"
                    />
                    <span>{t(`appearance.colors.${c}`)}</span>
                    {selected ? (
                      <CheckIcon
                        className="pointer-events-none absolute right-2 size-3.5"
                        aria-hidden
                      />
                    ) : null}
                  </button>
                );
              })}
            </div>
          </div>
        ) : null}
      </div>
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
