import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { RefreshCwIcon, RouteIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  allRouteGroupsQuery,
  modelGatewayKeys,
  ROUTE_STRATEGIES,
  type RouteGroup,
  type RouteStrategy,
} from "~/features/model-gateway/api";
import { tenantKeys, tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Policy = components["schemas"]["TenantSecurityPolicy"];
type DefaultModels = components["schemas"]["ModelGatewayDefaultModels"];

const AUTO_GROUP_STRATEGIES = ROUTE_STRATEGIES.filter((s) => s !== "manual");
const MIN_PROVIDER_CHOICES = Array.from({ length: 20 }, (_, i) => i + 1);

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
        mp: policy.model_gateway_auto_group_min_providers ?? 2,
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
  const [minProviders, setMinProviders] = useState(
    policy.model_gateway_auto_group_min_providers ?? 2,
  );
  const [strategy, setStrategy] = useState<RouteStrategy>(
    (policy.model_gateway_auto_group_strategy as RouteStrategy | undefined) ?? "order",
  );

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
    success: t("modelGateway:defaultModels.saved"),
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
    minProviders !== (policy.model_gateway_auto_group_min_providers ?? 2) ||
    strategy !==
      ((policy.model_gateway_auto_group_strategy as RouteStrategy | undefined) ?? "order");

  const defaultsDirty =
    claudeCode !== (savedDefaults.claude_code ?? "") ||
    codex !== (savedDefaults.codex ?? "") ||
    acp !== (savedDefaults.acp ?? "");

  const publishedSlugs = Array.from(
    new Set(groups.filter((g) => g.status === "published").map((g) => g.model_slug)),
  ).sort();

  const buildModelOptions = (current: string) => {
    const slugs =
      current && !publishedSlugs.includes(current) ? [current, ...publishedSlugs] : publishedSlugs;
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
      model_gateway_auto_group_min_providers: minProviders,
      model_gateway_auto_group_strategy: strategy as Policy["model_gateway_auto_group_strategy"],
      model_gateway_default_models: nextDefaults,
    });
  };

  const minChoices = MIN_PROVIDER_CHOICES.includes(minProviders)
    ? [...MIN_PROVIDER_CHOICES]
    : [...MIN_PROVIDER_CHOICES, minProviders].sort((a, b) => a - b);

  return (
    <div
      data-testid="auto-groups-defaults-card"
      className="flex flex-col gap-3 rounded-xl border bg-card p-4"
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-start gap-2.5">
          <RouteIcon className="mt-0.5 size-4 shrink-0 text-primary" />
          <div className="flex flex-col gap-0.5">
            <div className="flex flex-wrap items-center gap-2.5">
              <span className="text-sm font-medium">{t("modelGateway:autoGroups.title")}</span>
              <Switch
                aria-label={t("modelGateway:autoGroups.enable")}
                checked={autoGroups}
                onCheckedChange={(checked) => setAutoGroups(checked)}
              />
            </div>
            <p className="text-xs text-muted-foreground">
              {t("modelGateway:autoGroups.description")}
            </p>
          </div>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {autoGroups ? (
            <>
              <div className="w-36">
                <OptionSelect
                  label={t("modelGateway:autoGroups.minProviders")}
                  value={String(minProviders)}
                  options={minChoices.map((n) => ({
                    value: String(n),
                    label: t("modelGateway:autoGroups.minProvidersOption", { count: n }),
                  }))}
                  onChange={(v) => setMinProviders(Number(v))}
                />
              </div>
              <div className="w-44">
                <OptionSelect
                  label={t("modelGateway:autoGroups.strategy")}
                  value={strategy}
                  options={AUTO_GROUP_STRATEGIES.map((s) => ({
                    value: s,
                    label: t(`modelGateway:strategies.${s}`),
                  }))}
                  onChange={(v) => setStrategy(v as RouteStrategy)}
                />
              </div>
            </>
          ) : null}
          {autoDirty || defaultsDirty ? (
            <Button size="sm" disabled={busy} onClick={handleSaveAll}>
              {savePolicy.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          ) : null}
          {policy.model_gateway_auto_groups ? (
            <Button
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
        </div>
      </div>

      <div className="flex flex-col gap-2 border-t pt-3">
        {savePolicy.error ? <ErrorAlert error={savePolicy.error} /> : null}
        {reconcile.error ? <ErrorAlert error={reconcile.error} /> : null}
        {groupsError ? <ErrorAlert error={groupsError} onRetry={onRetryGroups} /> : null}
        <div className="flex flex-col gap-0.5">
          <span className="text-xs font-medium text-foreground">
            {t("modelGateway:defaultModels.title")}
          </span>
          <span className="text-xs text-muted-foreground">
            {t("modelGateway:defaultModels.description")}
          </span>
        </div>
        <div className="grid gap-3 sm:grid-cols-3" onFocusCapture={onActivateModelPicker}>
          <div className="flex flex-col gap-1">
            <span className="text-xs text-muted-foreground">
              {t("modelGateway:defaultModels.claudeCode")}
            </span>
            <OptionSelect
              label={t("modelGateway:defaultModels.claudeCode")}
              value={claudeCode}
              options={buildModelOptions(claudeCode)}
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
              options={buildModelOptions(codex)}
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
              options={buildModelOptions(acp)}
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
    </div>
  );
}
