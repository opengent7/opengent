import type { components } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";

export type RelaySettings = components["schemas"]["RelaySettings"];
export type RelayCertRenewal = components["schemas"]["RelayCertRenewal"];

export const PLATFORM_ENTRY_CHOOSERS = [
  "tenant_admin",
  "super_admin_only",
  "by_plan",
] as const satisfies readonly RelaySettings["platform_entry_chooser"][];

export const RELAY_CERT_RENEWALS = [
  "auto",
  "manual",
] as const satisfies readonly RelaySettings["cert_renewal"][];

/** 公网中继的平台开关与证书续期申请（确认事项 34/53、49）。 */
export const relayKeys = {
  all: ["platform", "relay"] as const,
  settings: () => [...relayKeys.all, "settings"] as const,
  renewals: () => [...relayKeys.all, "cert-renewals"] as const,
};

export const relaySettingsQuery = () =>
  queryOptions({ queryKey: relayKeys.settings(), queryFn: () => api.platform.getRelaySettings() });

export const relayRenewalsQuery = () =>
  queryOptions({
    queryKey: relayKeys.renewals(),
    queryFn: () => api.platform.listRelayCertRenewals({ query: { page_size: 20 } }),
  });

/** 续期等待批准时突出显示的剩余有效期（与运维告警阈值 14 天一致）。 */
export const RENEWAL_EXPIRY_ALERT_MS = 14 * 24 * 60 * 60 * 1000;

/** 中继当前证书是否将在 14 天内到期（未知时为否）。 */
export function expiresSoon(notAfter: string | undefined, now = Date.now()): boolean {
  if (!notAfter) return false;
  return new Date(notAfter).getTime() - now < RENEWAL_EXPIRY_ALERT_MS;
}
