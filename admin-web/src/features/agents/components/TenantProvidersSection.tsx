import type { components } from "@opengent/sdk";
import { Autocomplete } from "@base-ui/react/autocomplete";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  ChevronDownIcon,
  ChevronRightIcon,
  CircleCheckIcon,
  HistoryIcon,
  LockIcon,
  TriangleAlertIcon,
  XIcon,
} from "~/components/icons";
import { memo, useId, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyDeferredDialog } from "~/components/LazyPanelBoundary";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { useCan } from "~/features/access/useCan";
import { tenantAgentKeys, tenantProviderKeys, tenantProvidersQuery } from "~/features/agents/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { allRouteGroupsQuery, type RouteGroup } from "~/features/model-gateway/api";
import { tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

const loadAgentVersionsSheet = () =>
  import("~/features/agents/components/AgentVersionsSheet").then((m) => ({
    default: m.AgentVersionsSheet,
  }));

type TenantProvider = components["schemas"]["TenantProvider"];
type UpdateTenantProviderRequest = components["schemas"]["UpdateTenantProviderRequest"];
type GatewayProtocol = components["schemas"]["GatewayProtocol"];
type DefaultModels = components["schemas"]["ModelGatewayDefaultModels"];

type TenantProvidersSectionProps = {
  tenant: string;
};

const AUTO_PROTOCOL = " auto";
const MAX_MODEL_SUGGESTIONS = 60;
const GATEWAY_PROVIDERS_PAGE_SIZE = 20;
const NON_GATEWAY_PROVIDERS_PAGE_SIZE = 20;
const EMPTY_SLUGS: string[] = [];

function providerRowKey(item: Pick<TenantProvider, "driver" | "acp_key">): string {
  return item.acp_key ? `${item.driver}:${item.acp_key}` : item.driver;
}

function providerBadgeText(item: Pick<TenantProvider, "driver" | "acp_key">): string {
  return item.acp_key ? `${item.driver}/${item.acp_key}` : item.driver;
}

function buildPatchBody(
  item: TenantProvider,
  patch: Omit<UpdateTenantProviderRequest, "acp_key">,
): UpdateTenantProviderRequest {
  return {
    ...(item.acp_key ? { acp_key: item.acp_key } : {}),
    ...patch,
  };
}

function buildSlugsByProtocol(groups: readonly RouteGroup[]): {
  all: string[];
  byProtocol: Map<GatewayProtocol, string[]>;
} {
  const allSet = new Set<string>();
  const protocolSets = new Map<GatewayProtocol, Set<string>>();
  for (const g of groups) {
    if (g.status !== "published" || g.model_slug.trim() === "") continue;
    allSet.add(g.model_slug);
    for (const m of g.members) {
      if (m.enabled === false) continue;
      let set = protocolSets.get(m.protocol);
      if (!set) {
        set = new Set<string>();
        protocolSets.set(m.protocol, set);
      }
      set.add(g.model_slug);
    }
  }
  const byProtocol = new Map<GatewayProtocol, string[]>();
  for (const [proto, set] of protocolSets) {
    byProtocol.set(proto, Array.from(set).sort());
  }
  return { all: Array.from(allSet).sort(), byProtocol };
}

function inheritedDefaultForProtocol(
  defaults: DefaultModels | undefined,
  protocol: GatewayProtocol | undefined,
): string {
  if (!defaults || !protocol) return "";
  switch (protocol) {
    case "anthropic":
      return defaults.claude_code ?? "";
    case "responses":
      return defaults.codex ?? "";
    case "chat":
      return defaults.acp ?? "";
    default:
      return "";
  }
}

export function TenantProvidersSection({ tenant }: TenantProvidersSectionProps) {
  return <TenantProvidersSectionBody key={tenant} tenant={tenant} />;
}

function TenantProvidersSectionBody({ tenant }: TenantProvidersSectionProps) {
  const { t } = useTranslation(["agents", "common"]);
  const providers = useQuery(tenantProvidersQuery(tenant));
  const tenantRes = useQuery({
    ...tenantQuery(tenant),
    retry: false,
  });
  const canManageGateway = useCan("model_gateway.manage");
  const [routeGroupsOpenedFor, setRouteGroupsOpenedFor] = useState<string | null>(null);
  const [visibleGatewayLimit, setVisibleGatewayLimit] = useState(GATEWAY_PROVIDERS_PAGE_SIZE);
  const routeGroupsOpened = routeGroupsOpenedFor === tenant;
  const routeGroups = useQuery({
    ...allRouteGroupsQuery(tenant),
    retry: false,
    enabled: canManageGateway && Boolean(tenant) && routeGroupsOpened,
  });

  if (providers.isPending) {
    return <Skeleton className="h-64" />;
  }

  if (providers.isError) {
    return <ErrorAlert error={providers.error} />;
  }

  const items = (providers.data?.items ?? []) as TenantProvider[];
  const gatewayProviders = items.filter((p) => p.category === "gateway" || p.category === "acp");
  const visibleGatewayProviders =
    gatewayProviders.length > visibleGatewayLimit
      ? gatewayProviders.slice(0, visibleGatewayLimit)
      : gatewayProviders;
  const nonGatewayProviders = items.filter(
    (p) => p.category === "hybrid" || p.category === "account_only",
  );
  const allProvidersDisabled =
    (gatewayProviders.length > 0 || nonGatewayProviders.some((p) => p.personal_login_allowed)) &&
    items.every((p) => !p.enabled);

  const allGroups = canManageGateway ? (routeGroups.data ?? []) : [];
  const groupedSlugs = buildSlugsByProtocol(allGroups);
  const tenantDefaultModels = tenantRes.data?.security_policy.model_gateway_default_models;

  const requestRouteGroups = () => {
    setRouteGroupsOpenedFor(tenant);
    if (routeGroups.isError && !routeGroups.isFetching) {
      void routeGroups.refetch({ cancelRefetch: false });
    }
  };

  return (
    <section className="flex flex-col gap-4" aria-label={t("agents:providers.title")}>
      <Card>
        <CardHeader>
          <CardTitle>{t("agents:providers.title")}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {allProvidersDisabled ? (
            <Alert data-testid="all-providers-disabled-alert">
              <TriangleAlertIcon className="text-warning-foreground" />
              <AlertTitle>{t("agents:providers.allDisabledTitle")}</AlertTitle>
              <AlertDescription>{t("agents:providers.allDisabledDescription")}</AlertDescription>
            </Alert>
          ) : null}

          {gatewayProviders.length === 0 ? (
            <p className="text-xs text-muted-foreground">{t("agents:providers.empty")}</p>
          ) : (
            <div className="flex flex-col gap-3">
              {visibleGatewayProviders.map((item) => {
                const effectiveProtocol = item.effective_protocol ?? item.default_protocol;
                const protocolSlugs = effectiveProtocol
                  ? (groupedSlugs.byProtocol.get(effectiveProtocol) ?? EMPTY_SLUGS)
                  : groupedSlugs.all;
                const suggestionsUnavailable =
                  routeGroups.isError || (routeGroups.isSuccess && protocolSlugs.length === 0);
                return (
                  <GatewayProviderRow
                    key={providerRowKey(item)}
                    tenant={tenant}
                    item={item}
                    canSuggest={canManageGateway}
                    publishedSlugs={protocolSlugs}
                    inheritedDefault={inheritedDefaultForProtocol(
                      tenantDefaultModels,
                      effectiveProtocol,
                    )}
                    suggestionsLoading={routeGroups.isFetching}
                    suggestionsUnavailable={suggestionsUnavailable}
                    onRequestSuggestions={requestRouteGroups}
                  />
                );
              })}
              {gatewayProviders.length > visibleGatewayProviders.length ? (
                <div
                  data-testid="tenant-gateway-providers-more"
                  className="flex flex-wrap items-center justify-between gap-2 rounded-lg border bg-muted/20 px-3 py-2 text-xs text-muted-foreground"
                >
                  <span className="tabular-nums">
                    {t("common:table.showingOf", {
                      shown: visibleGatewayProviders.length,
                      total: gatewayProviders.length,
                    })}
                  </span>
                  <Button
                    type="button"
                    variant="outline"
                    size="xs"
                    onClick={() =>
                      setVisibleGatewayLimit((prev) => prev + GATEWAY_PROVIDERS_PAGE_SIZE)
                    }
                  >
                    {t("common:actions.showMore")}
                  </Button>
                </div>
              ) : null}
            </div>
          )}
        </CardContent>
      </Card>

      {nonGatewayProviders.length > 0 ? (
        <NonGatewayProvidersCard tenant={tenant} items={nonGatewayProviders} />
      ) : null}
    </section>
  );
}

const GatewayProviderRow = memo(function GatewayProviderRow({
  tenant,
  item,
  canSuggest,
  publishedSlugs,
  inheritedDefault,
  suggestionsLoading,
  suggestionsUnavailable,
  onRequestSuggestions,
}: {
  tenant: string;
  item: TenantProvider;
  canSuggest: boolean;
  publishedSlugs: string[];
  inheritedDefault: string;
  suggestionsLoading: boolean;
  suggestionsUnavailable: boolean;
  onRequestSuggestions: () => void;
}) {
  const { t } = useTranslation("agents");
  const rowKey = providerRowKey(item);
  const switchId = `tenant-provider-${rowKey}`;
  const [versionsOpen, setVersionsOpen] = useState(false);

  const update = useApiMutation({
    mutationFn: (patch: Omit<UpdateTenantProviderRequest, "acp_key">) =>
      api.providers.updateTenant({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { driver: item.driver },
        body: buildPatchBody(item, patch),
      }),
    invalidate: [tenantProviderKeys.all(tenant), tenantAgentKeys.all(tenant)],
    success: t("providers.saved"),
  });

  const effectiveProtocol = item.effective_protocol ?? item.default_protocol;
  const supportedProtocols = item.supported_protocols ?? [];
  const multiProtocol = supportedProtocols.length > 1;
  const fixedProtocol = supportedProtocols[0] ?? effectiveProtocol;

  const protocolOptions = multiProtocol
    ? [
        {
          value: AUTO_PROTOCOL,
          label: t("providers.protocolAuto", { protocol: item.default_protocol ?? "—" }),
        },
        ...supportedProtocols.map((proto) => ({
          value: proto,
          label: t(`providers.protocols.${proto}`),
        })),
      ]
    : [];
  if (
    multiProtocol &&
    item.route_protocol_override &&
    !supportedProtocols.includes(item.route_protocol_override)
  ) {
    protocolOptions.push({
      value: item.route_protocol_override,
      label: item.route_protocol_override,
    });
  }

  return (
    <div
      data-testid={`provider-row-${rowKey}`}
      className="flex flex-col gap-3 rounded-lg bg-muted/30 p-4"
    >
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <span className="font-medium text-foreground">{item.display_name}</span>
          <Badge variant="outline" className="font-mono">
            {providerBadgeText(item)}
          </Badge>
          {!multiProtocol && fixedProtocol ? (
            <Badge variant="outline" className="font-mono">
              {t(`providers.protocols.${fixedProtocol}`)}
            </Badge>
          ) : null}
          {item.category === "acp" ? <Badge variant="outline">{t("kinds.acp")}</Badge> : null}
          {item.preinstalled_by_default ? (
            <Badge variant="secondary">{t("providers.preinstalled")}</Badge>
          ) : null}
          {item.provider_available ? (
            <Badge variant="ghost" className="bg-success/10 text-success-foreground">
              <CircleCheckIcon data-icon="inline-start" />
              {t("providers.gatewayAvailable")}
            </Badge>
          ) : (
            <Badge variant="ghost" className="bg-warning/10 text-warning-foreground">
              <TriangleAlertIcon data-icon="inline-start" />
              {t("providers.gatewayUnavailable")}
            </Badge>
          )}
          {item.personal_login_allowed ? (
            <Badge variant="ghost" className="bg-info/10 text-info-foreground">
              <CircleCheckIcon data-icon="inline-start" />
              {t("providers.personalLoginAllowed")}
            </Badge>
          ) : null}
        </div>

        <div className="flex shrink-0 items-center gap-3">
          {item.agent_key ? (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              aria-label={t("versions.openAria", { name: item.display_name })}
              onClick={() => setVersionsOpen(true)}
            >
              <HistoryIcon data-icon="inline-start" />
              {t("versions.open")}
            </Button>
          ) : null}
          <Field orientation="horizontal" className="w-auto shrink-0">
            <Switch
              id={switchId}
              aria-label={t("providers.enableAria", { name: item.display_name })}
              checked={item.enabled}
              disabled={update.isPending}
              onCheckedChange={(enabled) => update.mutate({ enabled })}
            />
            <FieldLabel htmlFor={switchId}>{t("providers.enabled")}</FieldLabel>
          </Field>
        </div>
      </div>
      {item.agent_key && versionsOpen ? (
        <LazyDeferredDialog
          load={loadAgentVersionsSheet}
          componentProps={{
            tenant,
            agentKey: item.agent_key,
            displayName: item.display_name,
            open: versionsOpen,
            onOpenChange: setVersionsOpen,
          }}
          onClose={() => setVersionsOpen(false)}
        />
      ) : null}

      {item.enabled && !item.provider_available ? (
        <Alert data-testid={`provider-unavailable-${rowKey}`}>
          <TriangleAlertIcon className="text-warning-foreground" />
          <AlertDescription className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <span>
              {t("providers.unavailableWarning", {
                protocol: effectiveProtocol ?? "—",
              })}
            </span>
            <Link
              to="/t/$tenantSlug/config/route-groups"
              params={{ tenantSlug: tenant }}
              className="inline-flex items-center gap-1 font-medium text-foreground"
            >
              {t("providers.manageRouteGroups")}
            </Link>
          </AlertDescription>
        </Alert>
      ) : null}

      <div className={multiProtocol ? "grid gap-3 border-t pt-3 md:grid-cols-2" : "border-t pt-3"}>
        {multiProtocol ? (
          <div className="flex flex-col gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">
              {t("providers.protocol")}
            </span>
            <div className="flex flex-col gap-1">
              <OptionSelect
                label={t("providers.protocolAria", { name: item.display_name })}
                className="w-full sm:w-64"
                value={item.route_protocol_override || AUTO_PROTOCOL}
                options={protocolOptions}
                disabled={update.isPending}
                onChange={(v) =>
                  update.mutate({
                    route_protocol_override: v === AUTO_PROTOCOL ? "" : (v as GatewayProtocol),
                  })
                }
              />
              {!item.route_protocol_override &&
              effectiveProtocol &&
              effectiveProtocol !== item.default_protocol ? (
                <span className="text-xs text-muted-foreground">
                  {t("providers.effectiveProtocol", { protocol: effectiveProtocol })}
                </span>
              ) : null}
            </div>
          </div>
        ) : null}

        <div className="flex flex-col gap-1.5">
          <span className="text-xs font-medium text-muted-foreground">
            {t("providers.defaultModel")}
          </span>
          <DefaultModelControl
            key={`${rowKey}:${item.default_model ?? ""}`}
            displayName={item.display_name}
            saved={item.default_model ?? ""}
            inheritedDefault={inheritedDefault}
            canSuggest={canSuggest}
            suggestions={publishedSlugs}
            suggestionsLoading={suggestionsLoading}
            suggestionsUnavailable={suggestionsUnavailable}
            onRequestSuggestions={onRequestSuggestions}
            disabled={update.isPending}
            onSave={(default_model) => update.mutate({ default_model })}
          />
        </div>
      </div>
    </div>
  );
});

function DefaultModelControl({
  displayName,
  saved,
  inheritedDefault,
  canSuggest,
  suggestions,
  suggestionsLoading,
  suggestionsUnavailable,
  onRequestSuggestions,
  disabled,
  onSave,
}: {
  displayName: string;
  saved: string;
  inheritedDefault: string;
  canSuggest: boolean;
  suggestions: string[];
  suggestionsLoading: boolean;
  suggestionsUnavailable: boolean;
  onRequestSuggestions: () => void;
  disabled: boolean;
  onSave: (value: string) => void;
}) {
  const { t } = useTranslation(["agents", "common"]);
  const listboxId = useId();
  const [draft, setDraft] = useState(saved);
  const [autocompleteActive, setAutocompleteActive] = useState(false);
  const [popupOpen, setPopupOpen] = useState(false);
  const lastSubmittedRef = useRef(saved);
  const autoInputRef = useRef<HTMLInputElement | null>(null);
  const pendingAutoFocusRef = useRef(false);

  useLayoutEffect(() => {
    if (!autocompleteActive || !pendingAutoFocusRef.current) return;
    pendingAutoFocusRef.current = false;
    const el = autoInputRef.current;
    if (el && document.activeElement !== el) {
      el.focus();
      const len = el.value.length;
      el.setSelectionRange(len, len);
    }
  }, [autocompleteActive]);

  const commit = (raw: string) => {
    const next = raw.trim();
    if (next === saved || next === lastSubmittedRef.current) return;
    lastSubmittedRef.current = next;
    onSave(next);
  };

  const clear = () => {
    setDraft("");
    if (saved !== "") {
      lastSubmittedRef.current = "";
      onSave("");
    }
  };

  const inputClassName = "w-full font-mono sm:w-64";
  const showPopup = suggestionsLoading || (!suggestionsUnavailable && suggestions.length > 0);
  const placeholder = inheritedDefault
    ? t("agents:providers.defaultModelInheritedPlaceholder", { model: inheritedDefault })
    : canSuggest
      ? t("agents:providers.defaultModelComboPlaceholder")
      : t("agents:providers.defaultModelPlaceholder");

  const exactMatches: string[] = [];
  const partialMatches: string[] = [];
  let totalMatches = 0;
  if (autocompleteActive && popupOpen && suggestions.length > 0) {
    const needle = draft.trim().toLowerCase();
    for (const slug of suggestions) {
      const slugLower = needle ? slug.toLowerCase() : "";
      if (needle && !slugLower.includes(needle)) continue;
      totalMatches += 1;
      if (needle && slugLower === needle) {
        if (exactMatches.length < MAX_MODEL_SUGGESTIONS) {
          exactMatches.push(slug);
          if (exactMatches.length + partialMatches.length > MAX_MODEL_SUGGESTIONS) {
            partialMatches.pop();
          }
        }
      } else if (exactMatches.length + partialMatches.length < MAX_MODEL_SUGGESTIONS) {
        partialMatches.push(slug);
      }
    }
  }
  const visibleSuggestions = exactMatches.concat(partialMatches);

  return (
    <div className="flex flex-col gap-1">
      <form
        className="flex flex-wrap items-center gap-1.5"
        onSubmit={(e) => {
          e.preventDefault();
          commit(draft);
        }}
      >
        {canSuggest ? (
          autocompleteActive ? (
            <Autocomplete.Root
              items={visibleSuggestions}
              filteredItems={visibleSuggestions}
              value={draft}
              open={popupOpen}
              openOnInputClick
              onOpenChange={(open, details) => {
                setPopupOpen(open);
                if (open && details.reason !== "input-change") onRequestSuggestions();
              }}
              onValueChange={(next, details) => {
                setDraft(next);
                lastSubmittedRef.current = saved;
                if (details.reason === "item-press") {
                  setPopupOpen(false);
                  commit(next);
                }
              }}
            >
              <Autocomplete.Input
                ref={autoInputRef}
                aria-label={t("agents:providers.defaultModelSelectAria", { name: displayName })}
                placeholder={placeholder}
                disabled={disabled}
                onFocus={onRequestSuggestions}
                onBlur={() => commit(draft)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !e.defaultPrevented) {
                    e.preventDefault();
                    commit(draft);
                  }
                }}
                render={<Input className={inputClassName} />}
              />
              {showPopup ? (
                <Autocomplete.Portal>
                  <Autocomplete.Positioner sideOffset={4} className="isolate z-50">
                    <Autocomplete.Popup className="max-h-(--available-height) w-(--anchor-width) min-w-48 overflow-y-auto rounded-lg bg-popover p-1 text-popover-foreground shadow-lg ring-1 ring-border">
                      <Autocomplete.Empty className="px-2 py-1.5 text-xs text-muted-foreground empty:hidden">
                        {suggestionsLoading ? (
                          <Spinner className="mx-auto size-3.5" />
                        ) : (
                          t("agents:providers.defaultModelNoMatch")
                        )}
                      </Autocomplete.Empty>
                      <Autocomplete.List>
                        {(slug: string) => (
                          <Autocomplete.Item
                            key={slug}
                            value={slug}
                            className="flex min-h-8 cursor-default items-center rounded-md px-2 py-1.5 font-mono text-sm outline-hidden select-none data-highlighted:bg-accent data-highlighted:text-accent-foreground"
                          >
                            {slug}
                          </Autocomplete.Item>
                        )}
                      </Autocomplete.List>
                      {totalMatches > MAX_MODEL_SUGGESTIONS ? (
                        <p className="px-2 py-1.5 text-xs text-muted-foreground">
                          {t("common:search.refineCount", {
                            count: visibleSuggestions.length,
                            total: totalMatches,
                          })}
                        </p>
                      ) : null}
                    </Autocomplete.Popup>
                  </Autocomplete.Positioner>
                </Autocomplete.Portal>
              ) : null}
            </Autocomplete.Root>
          ) : (
            <Input
              role="combobox"
              aria-autocomplete="list"
              aria-controls={listboxId}
              aria-expanded={false}
              aria-label={t("agents:providers.defaultModelSelectAria", { name: displayName })}
              placeholder={placeholder}
              disabled={disabled}
              value={draft}
              className={inputClassName}
              onFocus={() => {
                pendingAutoFocusRef.current = true;
                setAutocompleteActive(true);
                setPopupOpen(true);
                onRequestSuggestions();
              }}
              onChange={(e) => {
                pendingAutoFocusRef.current = true;
                setDraft(e.target.value);
                lastSubmittedRef.current = saved;
                setAutocompleteActive(true);
                setPopupOpen(true);
                onRequestSuggestions();
              }}
            />
          )
        ) : (
          <Input
            aria-label={t("agents:providers.defaultModelAria", { name: displayName })}
            value={draft}
            onChange={(e) => {
              setDraft(e.target.value);
              lastSubmittedRef.current = saved;
            }}
            onBlur={() => commit(draft)}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                commit(draft);
              }
            }}
            placeholder={placeholder}
            disabled={disabled}
            className={inputClassName}
          />
        )}
        {draft !== "" || saved !== "" ? (
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={t("agents:providers.clearDefaultModelAria", { name: displayName })}
            disabled={disabled}
            onMouseDown={(e) => e.preventDefault()}
            onClick={clear}
          >
            <XIcon />
          </Button>
        ) : null}
      </form>
      <span className="text-xs text-muted-foreground">
        {inheritedDefault
          ? t("agents:providers.defaultModelPrecedenceWithInherited", { model: inheritedDefault })
          : t("agents:providers.defaultModelPrecedence")}
      </span>
    </div>
  );
}

function NonGatewayProvidersList({ tenant, items }: { tenant: string; items: TenantProvider[] }) {
  const { t } = useTranslation(["common"]);
  const [visibleLimit, setVisibleLimit] = useState(NON_GATEWAY_PROVIDERS_PAGE_SIZE);
  const visibleItems = items.length > visibleLimit ? items.slice(0, visibleLimit) : items;
  return (
    <div className="flex flex-col gap-2">
      {visibleItems.map((item) => (
        <NonGatewayProviderRow key={providerRowKey(item)} tenant={tenant} item={item} />
      ))}
      {items.length > visibleItems.length ? (
        <div
          data-testid="tenant-non-gateway-providers-more"
          className="flex flex-wrap items-center justify-between gap-2 rounded-lg border bg-muted/20 px-3 py-2 text-xs text-muted-foreground"
        >
          <span className="tabular-nums">
            {t("common:table.showingOf", {
              shown: visibleItems.length,
              total: items.length,
            })}
          </span>
          <Button
            type="button"
            variant="outline"
            size="xs"
            onClick={() => setVisibleLimit((prev) => prev + NON_GATEWAY_PROVIDERS_PAGE_SIZE)}
          >
            {t("common:actions.showMore")}
          </Button>
        </div>
      ) : null}
    </div>
  );
}

function NonGatewayProvidersCard({ tenant, items }: { tenant: string; items: TenantProvider[] }) {
  const { t } = useTranslation("agents");
  const hasPersonalLoginAllowed = items.some((item) => item.personal_login_allowed);

  if (!hasPersonalLoginAllowed) {
    return (
      <div
        data-testid="non-gateway-providers-footnote"
        className="rounded-lg bg-muted/30 px-4 py-2.5"
      >
        <AdvancedSection
          borderless
          title={t("providers.nonGateway.compactSummary", { count: items.length })}
        >
          <p className="text-xs text-muted-foreground">{t("providers.nonGateway.description")}</p>
          <NonGatewayProvidersList tenant={tenant} items={items} />
        </AdvancedSection>
      </div>
    );
  }

  return <NonGatewayProvidersCardContent key="allowed" tenant={tenant} items={items} />;
}

function NonGatewayProvidersCardContent({
  tenant,
  items,
}: {
  tenant: string;
  items: TenantProvider[];
}) {
  const { t } = useTranslation("agents");
  const [expanded, setExpanded] = useState(true);

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          {t("providers.nonGateway.title")}
          <Badge variant="secondary">{items.length}</Badge>
        </CardTitle>
        <CardAction>
          <Button
            type="button"
            variant={expanded ? "ghost" : "outline"}
            size="sm"
            aria-expanded={expanded}
            onClick={() => setExpanded((prev) => !prev)}
          >
            {expanded ? (
              <>
                <ChevronDownIcon data-icon="inline-start" />
                {t("providers.nonGateway.collapse")}
              </>
            ) : (
              <>
                <ChevronRightIcon data-icon="inline-start" />
                {t("providers.nonGateway.expand")}
              </>
            )}
          </Button>
        </CardAction>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <p className="text-xs text-muted-foreground">{t("providers.nonGateway.description")}</p>
        {expanded ? <NonGatewayProvidersList tenant={tenant} items={items} /> : null}
      </CardContent>
    </Card>
  );
}

const NonGatewayProviderRow = memo(function NonGatewayProviderRow({
  tenant,
  item,
}: {
  tenant: string;
  item: TenantProvider;
}) {
  const { t } = useTranslation("agents");
  const switchId = `non-gateway-provider-switch-${providerRowKey(item)}`;
  const [versionsOpen, setVersionsOpen] = useState(false);
  const update = useApiMutation({
    mutationFn: (enabled: boolean) =>
      api.providers.updateTenant({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { driver: item.driver },
        body: buildPatchBody(item, { enabled }),
      }),
    invalidate: [tenantProviderKeys.all(tenant), tenantAgentKeys.all(tenant)],
    success: t("providers.saved"),
  });

  return (
    <div
      data-testid={`non-gateway-provider-${item.driver}`}
      className="flex flex-col gap-2 rounded-lg bg-muted/30 px-3 py-2.5"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-medium text-foreground">{item.display_name}</span>
          <Badge variant="outline" className="font-mono">
            {item.driver}
          </Badge>
          <Badge variant="outline">
            {t(
              item.category === "hybrid"
                ? "providers.nonGateway.categories.hybrid"
                : "providers.nonGateway.categories.account_only",
            )}
          </Badge>
          {item.preinstalled_by_default ? (
            <Badge variant="secondary">{t("providers.preinstalled")}</Badge>
          ) : null}
          {item.personal_login_allowed ? (
            <Badge variant="ghost" className="bg-success/10 text-success-foreground">
              <CircleCheckIcon data-icon="inline-start" />
              {t("providers.personalLoginAllowed")}
            </Badge>
          ) : null}
        </div>
        <div className="flex shrink-0 items-center gap-3">
          {item.agent_key ? (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              aria-label={t("versions.openAria", { name: item.display_name })}
              onClick={() => setVersionsOpen(true)}
            >
              <HistoryIcon data-icon="inline-start" />
              {t("versions.open")}
            </Button>
          ) : null}
          {item.personal_login_allowed ? (
            <Field orientation="horizontal" className="w-auto shrink-0">
              <Switch
                id={switchId}
                aria-label={t("providers.enableAria", { name: item.display_name })}
                checked={item.enabled}
                disabled={update.isPending}
                onCheckedChange={(enabled) => update.mutate(enabled)}
              />
              <FieldLabel htmlFor={switchId}>{t("providers.enabled")}</FieldLabel>
            </Field>
          ) : (
            <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
              <LockIcon className="size-3.5 shrink-0" />
              {t("providers.nonGateway.statusReadOnly")}
            </span>
          )}
        </div>
      </div>
      {item.agent_key && versionsOpen ? (
        <LazyDeferredDialog
          load={loadAgentVersionsSheet}
          componentProps={{
            tenant,
            agentKey: item.agent_key,
            displayName: item.display_name,
            open: versionsOpen,
            onOpenChange: setVersionsOpen,
          }}
          onClose={() => setVersionsOpen(false)}
        />
      ) : null}
    </div>
  );
});
