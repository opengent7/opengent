import { LanguagesIcon, MonitorIcon, MoonIcon, SunIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { chooseLocale, isLocale, LOCALES } from "~/i18n";
import { useThemeStore } from "~/stores/theme";
import { THEME_MODES, type ThemeMode } from "~/theme/theme";

const MODE_ICONS = { light: SunIcon, dark: MoonIcon, system: MonitorIcon } as const;

/** 顶栏与登录页的语言、明暗模式快速切换。 */
export function LocaleThemeToggles() {
  const { t, i18n } = useTranslation();
  const mode = useThemeStore((s) => s.mode);
  const setMode = useThemeStore((s) => s.setMode);
  const ModeIcon = MODE_ICONS[mode];
  return (
    <div className="flex items-center gap-1">
      <DropdownMenu>
        <DropdownMenuTrigger
          render={<Button variant="ghost" size="icon" aria-label={t("appearance.language")} />}
        >
          <LanguagesIcon />
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuGroup>
            <DropdownMenuRadioGroup
              value={i18n.language}
              onValueChange={(v: string) => {
                if (isLocale(v)) void chooseLocale(v);
              }}
            >
              {LOCALES.map((l) => (
                <DropdownMenuRadioItem key={l} value={l} closeOnClick>
                  {t(`locales.${l}`)}
                </DropdownMenuRadioItem>
              ))}
            </DropdownMenuRadioGroup>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      <DropdownMenu>
        <DropdownMenuTrigger
          render={<Button variant="ghost" size="icon" aria-label={t("appearance.mode")} />}
        >
          <ModeIcon />
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuGroup>
            <DropdownMenuRadioGroup value={mode} onValueChange={(v: ThemeMode) => setMode(v)}>
              {THEME_MODES.map((m) => (
                <DropdownMenuRadioItem key={m} value={m} closeOnClick>
                  {t(`appearance.modes.${m}`)}
                </DropdownMenuRadioItem>
              ))}
            </DropdownMenuRadioGroup>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  );
}
