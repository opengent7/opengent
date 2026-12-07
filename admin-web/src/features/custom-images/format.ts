import { i18n } from "~/i18n";

export function formatDuration(seconds: number): string {
  const total = Math.max(0, Math.round(seconds));
  const m = Math.floor(total / 60);
  const s = total % 60;
  return m > 0
    ? i18n.t("customImages:duration.minutes", { m, s })
    : i18n.t("customImages:duration.seconds", { s });
}
