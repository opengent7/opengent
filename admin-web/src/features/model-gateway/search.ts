export const PROVIDER_TABS = [
  "accounts",
  "models",
  "externalAccounts",
  "externalUsage",
  "reconciliation",
] as const;
export type ProviderTab = (typeof PROVIDER_TABS)[number];

export function getProviderTabs(providerKind: string | undefined): ProviderTab[] {
  const external = providerKind === "external_connector";
  return PROVIDER_TABS.filter((x) => {
    if (external) return x !== "accounts";
    return x === "accounts" || x === "models";
  });
}

export function resolveEffectiveProviderTab(
  provider: { provider_kind?: string },
  tab: ProviderTab | undefined,
): ProviderTab {
  const external = provider.provider_kind === "external_connector";
  const tabs = getProviderTabs(provider.provider_kind);
  const defaultTab: ProviderTab = external ? "models" : "accounts";
  return tab && tabs.includes(tab) ? tab : defaultTab;
}

export function shouldPrefetchProviderModelSync(
  provider: { provider_kind?: string; fetch_models?: boolean },
  tab: ProviderTab | undefined,
): boolean {
  return resolveEffectiveProviderTab(provider, tab) === "models" && provider.fetch_models !== false;
}

export function tabMayResolveToModels(tab: ProviderTab | undefined): boolean {
  return (
    resolveEffectiveProviderTab({ provider_kind: "native" }, tab) === "models" ||
    resolveEffectiveProviderTab({ provider_kind: "external_connector" }, tab) === "models"
  );
}

export const ROUTE_GROUP_TABS = ["members", "health", "projects", "revisions"] as const;
export type RouteGroupTab = (typeof ROUTE_GROUP_TABS)[number];

export const ROUTE_GROUPS_VIEWS = ["groups", "health"] as const;
export type RouteGroupsView = (typeof ROUTE_GROUPS_VIEWS)[number];

export const POLICIES_TABS = ["rules", "pii"] as const;
export type PoliciesTab = (typeof POLICIES_TABS)[number];
