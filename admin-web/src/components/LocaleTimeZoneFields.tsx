import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { SearchPicker } from "~/components/SearchPicker";
import { Field, FieldLabel } from "~/components/ui/field";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useTimeZoneLabel, useTimeZoneOptions } from "~/hooks/useTimeZoneLabel";
import { LOCALES } from "~/i18n";
import { getTimeZonesWithExtra } from "~/lib/timezones";

const EMPTY_ZONES: readonly string[] = [];
const INITIAL_VISIBLE_ZONES = 60;
const INITIAL_EAGER_ZONES = 16;
const EAGER_HYDRATION_STEP_ZONES = 16;
const EAGER_HYDRATION_FALLBACK_MS = 16;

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
  const [tzOpen, setTzOpen] = useState(false);
  const [visibleLimit, setVisibleLimit] = useState(INITIAL_VISIBLE_ZONES);
  const [hydratedLimit, setHydratedLimit] = useState(INITIAL_EAGER_ZONES);
  const zoneLabel = useTimeZoneLabel();

  useEffect(() => {
    if (!tzOpen || visibleLimit <= INITIAL_VISIBLE_ZONES || hydratedLimit >= visibleLimit) {
      return;
    }
    const step = () => {
      setHydratedLimit((prev) => Math.min(visibleLimit, prev + EAGER_HYDRATION_STEP_ZONES));
    };
    if (typeof window !== "undefined" && typeof window.requestIdleCallback === "function") {
      const id = window.requestIdleCallback(step);
      return () => window.cancelIdleCallback(id);
    }
    const id = setTimeout(step, EAGER_HYDRATION_FALLBACK_MS);
    return () => clearTimeout(id);
  }, [tzOpen, visibleLimit, hydratedLimit]);

  const zoneList = tzOpen
    ? getTimeZonesWithExtra(extraTimeZone || timeZone || undefined)
    : EMPTY_ZONES;
  const effectiveEagerLimit =
    visibleLimit > INITIAL_VISIBLE_ZONES
      ? Math.min(visibleLimit, hydratedLimit)
      : INITIAL_EAGER_ZONES;
  const filteredZoneOptions = useTimeZoneOptions(zoneList, {
    enabled: tzOpen,
    eagerLimit: effectiveEagerLimit,
    selectedValue: timeZone || undefined,
    search: zoneSearch,
  });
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
            setTzOpen(next);
            if (!next) {
              setVisibleLimit(INITIAL_VISIBLE_ZONES);
              setHydratedLimit(INITIAL_EAGER_ZONES);
            }
          }}
          onVisibleLimitChange={(next) => {
            setVisibleLimit(next);
            if (next <= INITIAL_VISIBLE_ZONES) {
              setHydratedLimit(INITIAL_EAGER_ZONES);
            }
          }}
          emptyText={t("common:search.noTimeZones")}
        />
      </Field>
    </div>
  );
}
