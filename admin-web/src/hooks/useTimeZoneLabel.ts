import { useTranslation } from "react-i18next";

import { describeTimeZone } from "~/lib/timezones";

export function useTimeZoneLabel(): (zone: string) => string {
  const { t, i18n } = useTranslation("common");
  const locale = i18n.resolvedLanguage ?? i18n.language;
  return (zone) => {
    const { name, offset } = describeTimeZone(zone, locale);
    if (!name && !offset) return zone;
    if (!name || !offset) return t("timeZone.labelShort", { zone, detail: name || offset });
    return t("timeZone.label", { zone, name, offset });
  };
}

export function useTimeZoneOptions(zones: string[]): { value: string; label: string }[] {
  const label = useTimeZoneLabel();
  return zones.map((value) => ({ value, label: label(value) }));
}
