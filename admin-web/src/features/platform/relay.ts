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

export const RENEWAL_EXPIRY_ALERT_MS = 14 * 24 * 60 * 60 * 1000;

export function expiresSoon(notAfter: string | undefined, now = Date.now()): boolean {
  if (!notAfter) return false;
  return new Date(notAfter).getTime() - now < RENEWAL_EXPIRY_ALERT_MS;
}
