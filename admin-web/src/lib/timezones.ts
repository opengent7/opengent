/** 可选的 IANA 时区（租户默认时区、平台默认时区）；旧浏览器不支持枚举时只给常用值。 */
export const TIME_ZONES: string[] = (() => {
  try {
    return Intl.supportedValuesOf("timeZone");
  } catch {
    return ["UTC", "Asia/Shanghai"];
  }
})();
