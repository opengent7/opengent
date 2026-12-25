import type { components } from "@opengent/sdk";
import { keepPreviousData, queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";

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
  renewals: (openOnly?: boolean, cursor?: string) =>
    openOnly === undefined && cursor === undefined
      ? ([...relayKeys.all, "cert-renewals"] as const)
      : ([...relayKeys.all, "cert-renewals", { openOnly, cursor }] as const),
};

export const relaySettingsQuery = () =>
  queryOptions({
    queryKey: relayKeys.settings(),
    queryFn: ({ signal }) => api.platform.getRelaySettings({ signal }),
  });

export const relayRenewalsQuery = (openOnly?: boolean, cursor?: string) =>
  queryOptions({
    queryKey: relayKeys.renewals(openOnly, cursor),
    queryFn: ({ signal }) =>
      api.platform.listRelayCertRenewals({
        query: {
          page_size: 20,
          ...(openOnly ? { open_only: true } : {}),
          ...(cursor ? { page_token: cursor } : {}),
        },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousData,
  });

export const RENEWAL_EXPIRY_ALERT_MS = 14 * 24 * 60 * 60 * 1000;

export function expiresSoon(notAfter: string | undefined, now = Date.now()): boolean {
  if (!notAfter) return false;
  return new Date(notAfter).getTime() - now < RENEWAL_EXPIRY_ALERT_MS;
}
