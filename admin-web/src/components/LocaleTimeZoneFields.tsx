import { useState } from "react";
import { useTranslation } from "react-i18next";

import { SearchPicker } from "~/components/SearchPicker";
import { Field, FieldLabel } from "~/components/ui/field";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useTimeZoneLabel, useTimeZoneOptions } from "~/hooks/useTimeZoneLabel";
import { LOCALES } from "~/i18n";
import { getTimeZonesWithExtra } from "~/lib/timezones";

const EMPTY_ZONES: readonly string[] = [];
const INITIAL_VISIBLE_ZONES = 60;

type LocaleTimeZoneFieldsProps = {
  locale: string;
  onLocaleChange: (locale: string) => void;
  timeZone: string;
  onTimeZoneChange: (timeZone: string) => void;
  extraTimeZone?: string;
};

export function LocaleTimeZoneFields({
  locale,
  onLocaleChange,
  timeZone,
  onTimeZoneChange,
  extraTimeZone,
}: LocaleTimeZoneFieldsProps) {
  const { t } = useTranslation(["settings", "common"]);
  const [zoneSearch, setZoneSearch] = useState("");
  const [tzLoaded, setTzLoaded] = useState(false);
  const [visibleLimit, setVisibleLimit] = useState(INITIAL_VISIBLE_ZONES);
  const zoneLabel = useTimeZoneLabel();
  const zoneNeedle = zoneSearch.trim().toLowerCase();
  const zoneList = tzLoaded
    ? getTimeZonesWithExtra(extraTimeZone || timeZone || undefined)
    : EMPTY_ZONES;
  const timeZoneOptions = useTimeZoneOptions(zoneList, {
    enabled: tzLoaded,
    eagerLimit: zoneNeedle ? undefined : visibleLimit,
    selectedValue: timeZone || undefined,
  });
  const filteredZoneOptions = zoneNeedle
    ? timeZoneOptions.filter(
        (o) =>
          o.label.toLowerCase().includes(zoneNeedle) || o.value.toLowerCase().includes(zoneNeedle),
      )
    : timeZoneOptions;
  const selectedZoneOption = timeZone ? { value: timeZone, label: zoneLabel(timeZone) } : null;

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
          onOpenChange={(next) => {
            if (next) setTzLoaded(true);
          }}
          onVisibleLimitChange={setVisibleLimit}
          emptyText={t("common:search.noTimeZones")}
        />
      </Field>
    </div>
  );
}
