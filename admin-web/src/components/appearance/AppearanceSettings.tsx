import { MonitorIcon, MoonIcon, SunIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "~/components/ui/select";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { isLocale, type Locale, LOCALES, setLocale } from "~/i18n";
import { useThemeStore } from "~/stores/theme";
import { COLOR_THEMES, type ColorTheme, type ThemeMode } from "~/theme/theme";

const MODE_ICONS = { light: SunIcon, dark: MoonIcon, system: MonitorIcon } as const;

/** 外观设置：明暗模式、色彩主题与语言。 */
export function AppearanceSettings() {
  const { t, i18n } = useTranslation();
  const mode = useThemeStore((s) => s.mode);
  const color = useThemeStore((s) => s.color);
  const setMode = useThemeStore((s) => s.setMode);
  const setColor = useThemeStore((s) => s.setColor);
  const locale = isLocale(i18n.language) ? i18n.language : LOCALES[0];

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("appearance.title")}</CardTitle>
        <CardDescription>{t("appearance.description")}</CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <Field>
            <FieldLabel>{t("appearance.mode")}</FieldLabel>
            <ToggleGroup
              variant="outline"
              aria-label={t("appearance.mode")}
              value={[mode]}
              onValueChange={(v) => {
                const next = v[0] as ThemeMode | undefined;
                if (next) setMode(next);
              }}
            >
              {(["light", "dark", "system"] as const).map((m) => {
                const Icon = MODE_ICONS[m];
                return (
                  <ToggleGroupItem key={m} value={m}>
                    <Icon data-icon="inline-start" />
                    {t(`appearance.modes.${m}`)}
                  </ToggleGroupItem>
                );
              })}
            </ToggleGroup>
          </Field>
          <Field>
            <FieldLabel>{t("appearance.color")}</FieldLabel>
            <ToggleGroup
              variant="outline"
              aria-label={t("appearance.color")}
              className="flex-wrap"
              value={[color]}
              onValueChange={(v) => {
                const next = v[0] as ColorTheme | undefined;
                if (next) setColor(next);
              }}
            >
              {COLOR_THEMES.map((c) => (
                <ToggleGroupItem key={c} value={c}>
                  {/* data-theme 让色块取该主题的主色（theme/themes.css）。 */}
                  <span data-theme={c} aria-hidden className="size-3 rounded-full bg-primary" />
                  {t(`appearance.colors.${c}`)}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
          </Field>
          <Field>
            <FieldLabel htmlFor="appearance-locale">{t("appearance.language")}</FieldLabel>
            <Select<Locale>
              value={locale}
              items={LOCALES.map((l) => ({ value: l, label: t(`locales.${l}`) }))}
              onValueChange={(v) => {
                if (v) void setLocale(v);
              }}
            >
              <SelectTrigger id="appearance-locale" className="w-48">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {LOCALES.map((l) => (
                    <SelectItem key={l} value={l}>
                      {t(`locales.${l}`)}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
          </Field>
        </FieldGroup>
      </CardContent>
    </Card>
  );
}
