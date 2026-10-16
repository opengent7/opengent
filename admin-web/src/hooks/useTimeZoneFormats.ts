import { useSyncExternalStore } from "react";

import {
  formatDate as formatDateValue,
  formatDateTime as formatDateTimeValue,
  localDateTimeToRFC3339 as localDateTimeToRFC3339Value,
} from "~/lib/format";
import { getCurrentTimeZone, subscribeCurrentTimeZone } from "~/lib/timezones";

/** 订阅界面时区并提供绑定该快照的格式化函数。 */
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
  };
}
