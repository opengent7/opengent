import { useTranslation } from "react-i18next";

import { describeTimeZone } from "~/lib/timezones";

/** 返回把 IANA 时区格式化为"ID（本地化名称，偏移）"的函数，跟随当前界面语言。 */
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

/** 时区下拉选项。 */
export function useTimeZoneOptions(zones: string[]): { value: string; label: string }[] {
  const label = useTimeZoneLabel();
  return zones.map((value) => ({ value, label: label(value) }));
}
