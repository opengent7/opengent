import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ChevronDownIcon, ChevronRightIcon, RefreshCwIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  ADVANCED_ROUTE_STRATEGIES,
  allRouteGroupsQuery,
  CORE_ROUTE_STRATEGIES,
  modelGatewayKeys,
  type Protocol,
  type RouteGroup,
  type RouteStrategy,
} from "~/features/model-gateway/api";
import { tenantKeys, tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Policy = components["schemas"]["TenantSecurityPolicy"];
type DefaultModels = components["schemas"]["ModelGatewayDefaultModels"];

const CORE_AUTO_STRATEGIES = CORE_ROUTE_STRATEGIES.filter((s) => s !== "manual");
const ALL_AUTO_STRATEGIES = [...CORE_AUTO_STRATEGIES, ...ADVANCED_ROUTE_STRATEGIES];

function slugsForProtocol(
  groups: readonly RouteGroup[],
  targetProto: Protocol,
  includeTranslated: boolean,
): { slugs: string[]; hasExcludedTranslated: boolean; usedFallback: boolean } {
  const nativeSet = new Set<string>();
  const allSet = new Set<string>();
  for (const g of groups) {
    if (g.status !== "published") continue;
    allSet.add(g.model_slug);
    const enabledMembers = g.members.filter((m) => m.enabled !== false);
    if (enabledMembers.length === 0 || enabledMembers.some((m) => m.protocol === targetProto)) {
      nativeSet.add(g.model_slug);
    }
  }
  const allSlugs = [...allSet].sort();
  const nativeSlugs = [...nativeSet].sort();
  if (nativeSlugs.length === 0) {
    return {
      slugs: allSlugs,
      hasExcludedTranslated: false,
      usedFallback: allSlugs.length > 0,
    };
  }
  const hasExcludedTranslated = allSlugs.length > nativeSlugs.length;
  return {
    slugs: includeTranslated ? allSlugs : nativeSlugs,
    hasExcludedTranslated,
    usedFallback: false,
  };
}

type AutoGroupsAndDefaultsCardProps = {
  tenant: string;
};

export function AutoGroupsAndDefaultsCard({ tenant }: AutoGroupsAndDefaultsCardProps) {
  const detail = useQuery(tenantQuery(tenant));
  const [openedTenant, setOpenedTenant] = useState<string | null>(null);
  const pickerOpened = openedTenant === tenant;
  const groupsQuery = useQuery({
    ...allRouteGroupsQuery(tenant),
    enabled: pickerOpened,
  });
  const policy = detail.data?.security_policy;
  if (!policy) return null;

  const groupsLoading = pickerOpened && groupsQuery.isFetching && !groupsQuery.data;
  const groupsError =
    pickerOpened && groupsQuery.isError && !groupsQuery.isFetching ? groupsQuery.error : null;

  return (
    <AutoGroupsAndDefaultsInner
      key={JSON.stringify({
        ag: policy.model_gateway_auto_groups ?? false,
        st: policy.model_gateway_auto_group_strategy ?? "order",
        dm: policy.model_gateway_default_models ?? {},
      })}
      tenant={tenant}
      policy={policy}
      groups={groupsQuery.data ?? []}
      groupsLoading={groupsLoading}
      groupsError={groupsError}
      onActivateModelPicker={() => setOpenedTenant(tenant)}
      onRetryGroups={() => void groupsQuery.refetch()}
    />
  );
}

function AutoGroupsAndDefaultsInner({
  tenant,
  policy,
  groups,
  groupsLoading,
  groupsError,
  onActivateModelPicker,
  onRetryGroups,
}: {
  tenant: string;
  policy: Policy;
  groups: RouteGroup[];
  groupsLoading: boolean;
  groupsError: unknown;
  onActivateModelPicker: () => void;
  onRetryGroups: () => void;
}) {
  const { t } = useTranslation(["modelGateway", "common"]);

  const [autoGroups, setAutoGroups] = useState(policy.model_gateway_auto_groups ?? false);
  const [strategy, setStrategy] = useState<RouteStrategy>(
    (policy.model_gateway_auto_group_strategy as RouteStrategy | undefined) ?? "order",
  );
  const [showMoreStrategies, setShowMoreStrategies] = useState(() =>
    ADVANCED_ROUTE_STRATEGIES.includes(
      (policy.model_gateway_auto_group_strategy as RouteStrategy | undefined) ?? "order",
    ),
  );
  const [includeTranslated, setIncludeTranslated] = useState(false);

  const savedDefaults = policy.model_gateway_default_models ?? {};
  const [claudeCode, setClaudeCode] = useState(savedDefaults.claude_code ?? "");
  const [codex, setCodex] = useState(savedDefaults.codex ?? "");
  const [acp, setAcp] = useState(savedDefaults.acp ?? "");

  const savePolicy = useApiMutation({
    mutationFn: (patch: Partial<Policy>) =>
      api.tenants.setSecurityPolicy({
        path: { tenant },
        body: { ...policy, ...patch },
      }),
    invalidate: [tenantKeys.detail(tenant), modelGatewayKeys.routeGroups(tenant)],
    success: t("modelGateway:autoGroups.saved"),
    toastError: false,
  });

  const reconcile = useApiMutation({
    mutationFn: () =>
      api.modelRouteGroups.reconcileModelRouteAutoGroups({
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    invalidate: [
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.routeGroupDetails(tenant),
      modelGatewayKeys.globalHealth(tenant),
    ],
    success: (res) =>
      t("modelGateway:autoGroups.syncDone", {
        created: res.created,
        updated: res.updated,
        disabled: res.disabled,
        skipped: res.skipped_manual,
      }),
    toastError: false,
  });

  const autoDirty =
    autoGroups !== (policy.model_gateway_auto_groups ?? false) ||
    strategy !==
      ((policy.model_gateway_auto_group_strategy as RouteStrategy | undefined) ?? "order");

  const defaultsDirty =
    claudeCode !== (savedDefaults.claude_code ?? "") ||
    codex !== (savedDefaults.codex ?? "") ||
    acp !== (savedDefaults.acp ?? "");

  const dirty = autoDirty || defaultsDirty;

  const isAdvancedSelected = ADVANCED_ROUTE_STRATEGIES.includes(strategy);
  const visibleStrategies =
    showMoreStrategies || isAdvancedSelected ? ALL_AUTO_STRATEGIES : CORE_AUTO_STRATEGIES;

  const anthropicMatch = slugsForProtocol(groups, "anthropic", includeTranslated);
  const responsesMatch = slugsForProtocol(groups, "responses", includeTranslated);
  const chatMatch = slugsForProtocol(groups, "chat", includeTranslated);
  const anyExcludedTranslated =
    anthropicMatch.hasExcludedTranslated ||
    responsesMatch.hasExcludedTranslated ||
    chatMatch.hasExcludedTranslated;

  const buildModelOptions = (current: string, candidates: string[]) => {
    const slugs = current && !candidates.includes(current) ? [current, ...candidates] : candidates;
    return [
      { value: "", label: t("modelGateway:defaultModels.autoOption") },
      ...slugs.map((slug) => ({ value: slug, label: slug })),
    ];
  };

  const busy = savePolicy.isPending || reconcile.isPending;

  const handleSaveAll = () => {
    if (busy) return;
    reconcile.reset();
    const nextDefaults: DefaultModels = {};
    if (claudeCode) nextDefaults.claude_code = claudeCode;
    if (codex) nextDefaults.codex = codex;
    if (acp) nextDefaults.acp = acp;
    savePolicy.mutate({
      model_gateway_auto_groups: autoGroups,
      model_gateway_auto_group_min_providers: 1,
      model_gateway_auto_group_strategy: strategy as Policy["model_gateway_auto_group_strategy"],
      model_gateway_default_models: nextDefaults,
    });
  };

  return (
    <Card size="sm" data-testid="auto-groups-defaults-card">
      <CardHeader>
        <CardTitle>{t("modelGateway:autoGroups.title")}</CardTitle>
        <CardDescription>{t("modelGateway:autoGroups.description")}</CardDescription>
        <CardAction>
          <Switch
            aria-label={t("modelGateway:autoGroups.enable")}
            checked={autoGroups}
            onCheckedChange={(checked) => setAutoGroups(checked)}
          />
        </CardAction>
      </CardHeader>

      <CardContent className="flex flex-col gap-4">
        {autoGroups ? (
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-xs text-muted-foreground">
              {t("modelGateway:autoGroups.strategy")}
            </span>
            <div className="w-52">
              <OptionSelect
                label={t("modelGateway:autoGroups.strategy")}
                value={strategy}
                options={visibleStrategies.map((s) => ({
                  value: s,
                  label: t(`modelGateway:strategies.${s}`),
                }))}
                onChange={(v) => setStrategy(v as RouteStrategy)}
              />
            </div>
            {!isAdvancedSelected ? (
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="h-8 text-xs text-muted-foreground"
                onClick={() => setShowMoreStrategies((v) => !v)}
              >
                {showMoreStrategies ? (
                  <ChevronDownIcon data-icon="inline-start" />
                ) : (
                  <ChevronRightIcon data-icon="inline-start" />
                )}
                {showMoreStrategies
                  ? t("modelGateway:routeEditor.hideMoreStrategies")
                  : t("modelGateway:routeEditor.showMoreStrategies")}
              </Button>
            ) : null}
          </div>
        ) : null}

        <div className="flex flex-col gap-2 border-t pt-3">
          {savePolicy.error ? <ErrorAlert error={savePolicy.error} /> : null}
          {reconcile.error ? <ErrorAlert error={reconcile.error} /> : null}
          {groupsError ? <ErrorAlert error={groupsError} onRetry={onRetryGroups} /> : null}
          <div className="flex flex-wrap items-start justify-between gap-2">
            <div className="flex flex-col gap-0.5">
              <span className="text-xs font-medium text-foreground">
                {t("modelGateway:defaultModels.title")}
              </span>
              <span className="text-xs text-muted-foreground">
                {t("modelGateway:defaultModels.description")}
              </span>
            </div>
            {anyExcludedTranslated ? (
              <label className="inline-flex cursor-pointer items-center gap-1.5 text-xs text-muted-foreground">
                <Checkbox
                  checked={includeTranslated}
                  onCheckedChange={(c) => setIncludeTranslated(Boolean(c))}
                />
                <span>{t("modelGateway:defaultModels.includeTranslated")}</span>
              </label>
            ) : null}
          </div>
          <div className="grid gap-3 sm:grid-cols-3" onFocusCapture={onActivateModelPicker}>
            <div className="flex flex-col gap-1">
              <span className="text-xs text-muted-foreground">
                {t("modelGateway:defaultModels.claudeCode")}
              </span>
              <OptionSelect
                label={t("modelGateway:defaultModels.claudeCode")}
                value={claudeCode}
                options={buildModelOptions(claudeCode, anthropicMatch.slugs)}
                searchable
                loading={groupsLoading}
                onOpenChange={(open) => {
                  if (open) onActivateModelPicker();
                }}
                onChange={(v) => setClaudeCode(v)}
              />
            </div>
            <div className="flex flex-col gap-1">
              <span className="text-xs text-muted-foreground">
                {t("modelGateway:defaultModels.codex")}
              </span>
              <OptionSelect
                label={t("modelGateway:defaultModels.codex")}
                value={codex}
                options={buildModelOptions(codex, responsesMatch.slugs)}
                searchable
                loading={groupsLoading}
                onOpenChange={(open) => {
                  if (open) onActivateModelPicker();
                }}
                onChange={(v) => setCodex(v)}
              />
            </div>
            <div className="flex flex-col gap-1">
              <span className="text-xs text-muted-foreground">
                {t("modelGateway:defaultModels.acp")}
              </span>
              <OptionSelect
                label={t("modelGateway:defaultModels.acp")}
                value={acp}
                options={buildModelOptions(acp, chatMatch.slugs)}
                searchable
                loading={groupsLoading}
                onOpenChange={(open) => {
                  if (open) onActivateModelPicker();
                }}
                onChange={(v) => setAcp(v)}
              />
            </div>
          </div>
        </div>
      </CardContent>

      <CardFooter className="justify-end gap-2">
        {policy.model_gateway_auto_groups ? (
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={busy || autoDirty}
            onClick={() => {
              if (busy) return;
              savePolicy.reset();
              reconcile.mutate();
            }}
          >
            {reconcile.isPending ? (
              <Spinner data-icon="inline-start" />
            ) : (
              <RefreshCwIcon data-icon="inline-start" />
            )}
            {t("modelGateway:autoGroups.syncNow")}
          </Button>
        ) : null}
        <Button type="button" size="sm" disabled={!dirty || busy} onClick={handleSaveAll}>
          {savePolicy.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
