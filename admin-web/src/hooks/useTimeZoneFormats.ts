import { useSyncExternalStore } from "react";

import {
  formatDate as formatDateValue,
  formatDateTime as formatDateTimeValue,
  localDateTimeToRFC3339 as localDateTimeToRFC3339Value,
  rfc3339ToLocalDateTime as rfc3339ToLocalDateTimeValue,
} from "~/lib/format";
import { getCurrentTimeZone, subscribeCurrentTimeZone } from "~/lib/timezones";

export function useTimeZoneFormats() {
  const timeZone = useSyncExternalStore(
    subscribeCurrentTimeZone,
    getCurrentTimeZone,
    getCurrentTimeZone,
  );
  return {
    timeZone,
    formatDate: (date: string | Date, locale?: string) => formatDateValue(date, locale, timeZone),
    formatDateTime: (date: string | Date, locale?: string) =>
      formatDateTimeValue(date, locale, timeZone),
    localDateTimeToRFC3339: (value?: string) => localDateTimeToRFC3339Value(value, timeZone),
    rfc3339ToLocalDateTime: (iso?: string) => rfc3339ToLocalDateTimeValue(iso, timeZone),
  };
}
