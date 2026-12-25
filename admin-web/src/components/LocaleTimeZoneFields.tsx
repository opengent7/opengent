import { useState } from "react";
import { useTranslation } from "react-i18next";

import { SearchPicker } from "~/components/SearchPicker";
import { Field, FieldLabel } from "~/components/ui/field";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useTimeZoneOptions } from "~/hooks/useTimeZoneLabel";
import { LOCALES } from "~/i18n";
import { TIME_ZONES } from "~/lib/timezones";

type LocaleTimeZoneFieldsProps = {
  locale: string;
  onLocaleChange: (locale: string) => void;
  timeZone: string;
  onTimeZoneChange: (timeZone: string) => void;
  timeZones?: string[];
};

export function LocaleTimeZoneFields({
  locale,
  onLocaleChange,
  timeZone,
  onTimeZoneChange,
  timeZones = TIME_ZONES,
}: LocaleTimeZoneFieldsProps) {
  const { t } = useTranslation(["settings", "common"]);
  const [zoneSearch, setZoneSearch] = useState("");
  const timeZoneOptions = useTimeZoneOptions(timeZones);
  const zoneNeedle = zoneSearch.trim().toLowerCase();
  const filteredZoneOptions = zoneNeedle
    ? timeZoneOptions.filter(
        (o) =>
          o.label.toLowerCase().includes(zoneNeedle) || o.value.toLowerCase().includes(zoneNeedle),
      )
    : timeZoneOptions;
  const selectedZoneOption =
    timeZoneOptions.find((o) => o.value === timeZone) ??
    (timeZone ? { value: timeZone, label: timeZone } : null);

  return (
    <div className="grid gap-3 sm:grid-cols-2">
      <Field>
        <FieldLabel>{t("settings:general.locale")}</FieldLabel>
        <OptionSelect
          label={t("settings:general.locale")}
          value={locale}
          options={LOCALES.map((l) => ({ value: l, label: t(`common:locales.${l}`) }))}
          onChange={onLocaleChange}
        />
      </Field>
      <Field>
        <FieldLabel>{t("settings:general.timezone")}</FieldLabel>
        <SearchPicker
          label={t("settings:general.timezone")}
          placeholder={t("settings:general.timezone")}
          searchPlaceholder={t("common:search.placeholderTimeZone")}
          value={selectedZoneOption}
          options={filteredZoneOptions}
          search={zoneSearch}
          onSearchChange={setZoneSearch}
          onChange={(o) => {
            setZoneSearch("");
            onTimeZoneChange(o.value);
          }}
          emptyText={t("common:search.noTimeZones")}
        />
      </Field>
    </div>
  );
}
