import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  ArrowRightIcon,
  ChevronDownIcon,
  ChevronRightIcon,
  CircleCheckIcon,
  LockIcon,
  TriangleAlertIcon,
} from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import { tenantAgentKeys, tenantProviderKeys, tenantProvidersQuery } from "~/features/agents/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { allRouteGroupsQuery } from "~/features/model-gateway/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type TenantProvider = components["schemas"]["TenantProvider"];
type UpdateTenantProviderRequest = components["schemas"]["UpdateTenantProviderRequest"];
type GatewayProtocol = components["schemas"]["GatewayProtocol"];

type TenantProvidersSectionProps = {
  tenant: string;
};

/** 协议自动模式与默认模型选项的哨兵值（含前导空格，避免与服务端 trim 后的真实值冲突）。 */
const AUTO_PROTOCOL = " auto";
const FOLLOW_DEFAULT_MODEL = " default";
const CUSTOM_DEFAULT_MODEL = " custom";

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

export function TenantProvidersSection({ tenant }: TenantProvidersSectionProps) {
  const { t } = useTranslation("agents");
  const providers = useQuery(tenantProvidersQuery(tenant));
  const routeGroups = useQuery({ ...allRouteGroupsQuery(tenant), retry: false });

  if (providers.isPending) {
    return <Skeleton className="h-64" />;
  }

  if (providers.isError) {
    return <ErrorAlert error={providers.error} />;
  }

  const items = (providers.data?.items ?? []) as TenantProvider[];
  const gatewayProviders = items.filter((p) => p.category === "gateway" || p.category === "acp");
  const nonGatewayProviders = items.filter(
    (p) => p.category === "hybrid" || p.category === "account_only",
  );
  const allProvidersDisabled =
    (gatewayProviders.length > 0 || nonGatewayProviders.some((p) => p.personal_login_allowed)) &&
    items.every((p) => !p.enabled);

  const publishedSlugs = Array.from(
    new Set(
      (routeGroups.data ?? [])
        .filter((g) => g.status === "published" && g.model_slug.trim() !== "")
        .map((g) => g.model_slug),
    ),
  ).sort();

  return (
    <section className="flex flex-col gap-4" aria-label={t("providers.title")}>
      <Card>
        <CardHeader>
          <CardTitle>{t("providers.title")}</CardTitle>
          <CardDescription>{t("providers.description")}</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {allProvidersDisabled ? (
            <Alert data-testid="all-providers-disabled-alert">
              <TriangleAlertIcon className="text-warning-foreground" />
              <AlertTitle>{t("providers.allDisabledTitle")}</AlertTitle>
              <AlertDescription>{t("providers.allDisabledDescription")}</AlertDescription>
            </Alert>
          ) : null}

          {gatewayProviders.length === 0 ? (
            <p className="text-xs text-muted-foreground">{t("providers.empty")}</p>
          ) : (
            <div className="flex flex-col gap-3">
              {gatewayProviders.map((item) => (
                <GatewayProviderRow
                  key={providerRowKey(item)}
                  tenant={tenant}
                  item={item}
                  publishedSlugs={publishedSlugs}
                />
              ))}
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

function GatewayProviderRow({
  tenant,
  item,
  publishedSlugs,
}: {
  tenant: string;
  item: TenantProvider;
  publishedSlugs: string[];
}) {
  const { t } = useTranslation("agents");
  const rowKey = providerRowKey(item);
  const switchId = `tenant-provider-${rowKey}`;

  const update = useApiMutation({
    mutationFn: (patch: Omit<UpdateTenantProviderRequest, "acp_key">) =>
      api.providers.updateTenant({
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
      className="flex flex-col gap-3 rounded-lg border bg-card p-4"
    >
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <span className="font-medium text-foreground">{item.display_name}</span>
          <Badge variant="outline" className="font-mono">
            {providerBadgeText(item)}
          </Badge>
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
              <ArrowRightIcon className="size-3.5" />
            </Link>
          </AlertDescription>
        </Alert>
      ) : null}

      <div className="grid gap-3 border-t pt-3 md:grid-cols-2">
        <div className="flex flex-col gap-1.5">
          <span className="text-xs font-medium text-muted-foreground">
            {t("providers.protocol")}
          </span>
          {multiProtocol ? (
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
          ) : fixedProtocol ? (
            <div className="flex min-h-8 items-center">
              <Badge variant="outline" className="font-mono">
                {t(`providers.protocols.${fixedProtocol}`)}
              </Badge>
            </div>
          ) : (
            <span className="text-xs text-muted-foreground">—</span>
          )}
        </div>

        <div className="flex flex-col gap-1.5">
          <span className="text-xs font-medium text-muted-foreground">
            {t("providers.defaultModel")}
          </span>
          <DefaultModelControl
            key={`${rowKey}:${item.default_model ?? ""}`}
            displayName={item.display_name}
            saved={item.default_model ?? ""}
            publishedSlugs={publishedSlugs}
            disabled={update.isPending}
            onSave={(default_model) => update.mutate({ default_model })}
          />
        </div>
      </div>
    </div>
  );
}

function DefaultModelControl({
  displayName,
  saved,
  publishedSlugs,
  disabled,
  onSave,
}: {
  displayName: string;
  saved: string;
  publishedSlugs: string[];
  disabled: boolean;
  onSave: (value: string) => void;
}) {
  const { t } = useTranslation("agents");
  const [draft, setDraft] = useState(saved);
  const [customRequested, setCustomRequested] = useState(false);

  const hasSuggestions = publishedSlugs.length > 0;
  const isCustomSaved = saved !== "" && !publishedSlugs.includes(saved);
  const showInput = !hasSuggestions || isCustomSaved || customRequested;
  const selectValue =
    customRequested || isCustomSaved ? CUSTOM_DEFAULT_MODEL : saved || FOLLOW_DEFAULT_MODEL;

  const options = hasSuggestions
    ? [
        { value: FOLLOW_DEFAULT_MODEL, label: t("providers.defaultModelAuto") },
        ...publishedSlugs.map((slug) => ({ value: slug, label: slug })),
        { value: CUSTOM_DEFAULT_MODEL, label: t("providers.defaultModelCustom") },
      ]
    : [];

  return (
    <div className="flex flex-col gap-2">
      {hasSuggestions ? (
        <div className="flex flex-wrap items-center gap-2">
          <OptionSelect
            label={t("providers.defaultModelSelectAria", { name: displayName })}
            className="w-full sm:w-60"
            value={selectValue}
            options={options}
            disabled={disabled}
            onChange={(v) => {
              if (v === CUSTOM_DEFAULT_MODEL) {
                setCustomRequested(true);
                return;
              }
              setCustomRequested(false);
              const next = v === FOLLOW_DEFAULT_MODEL ? "" : v;
              if (next !== saved) onSave(next);
            }}
          />
          {!showInput && saved !== "" ? (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              aria-label={t("providers.clearDefaultModelAria", { name: displayName })}
              disabled={disabled}
              onClick={() => onSave("")}
            >
              {t("providers.clearDefaultModel")}
            </Button>
          ) : null}
        </div>
      ) : null}

      {showInput ? (
        <form
          className="flex flex-wrap items-center gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            const next = draft.trim();
            if (next !== saved) onSave(next);
          }}
        >
          <Input
            aria-label={t("providers.defaultModelAria", { name: displayName })}
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            placeholder={t("providers.defaultModelPlaceholder")}
            disabled={disabled}
            className="w-full font-mono sm:w-60"
          />
          <Button
            type="submit"
            variant="outline"
            size="sm"
            aria-label={t("providers.saveDefaultModelAria", { name: displayName })}
            disabled={disabled || draft.trim() === saved}
          >
            {t("providers.saveDefaultModel")}
          </Button>
          {saved !== "" ? (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              aria-label={t("providers.clearDefaultModelAria", { name: displayName })}
              disabled={disabled}
              onClick={() => {
                setCustomRequested(false);
                onSave("");
              }}
            >
              {t("providers.clearDefaultModel")}
            </Button>
          ) : null}
        </form>
      ) : null}
    </div>
  );
}

function NonGatewayProvidersCard({ tenant, items }: { tenant: string; items: TenantProvider[] }) {
  const hasPersonalLoginAllowed = items.some((item) => item.personal_login_allowed);
  return (
    <NonGatewayProvidersCardContent
      key={hasPersonalLoginAllowed ? "allowed" : "locked"}
      tenant={tenant}
      items={items}
      defaultExpanded={hasPersonalLoginAllowed}
    />
  );
}

function NonGatewayProvidersCardContent({
  tenant,
  items,
  defaultExpanded,
}: {
  tenant: string;
  items: TenantProvider[];
  defaultExpanded: boolean;
}) {
  const { t } = useTranslation("agents");
  const [expanded, setExpanded] = useState(defaultExpanded);

  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between gap-4">
        <CardTitle className="flex items-center gap-2">
          {t("providers.nonGateway.title")}
          <Badge variant="secondary">{items.length}</Badge>
        </CardTitle>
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
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <p className="text-xs text-muted-foreground">{t("providers.nonGateway.description")}</p>
        {expanded ? (
          <div className="flex flex-col gap-2">
            {items.map((item) => (
              <NonGatewayProviderRow key={providerRowKey(item)} tenant={tenant} item={item} />
            ))}
          </div>
        ) : null}
      </CardContent>
    </Card>
  );
}

function NonGatewayProviderRow({ tenant, item }: { tenant: string; item: TenantProvider }) {
  const { t } = useTranslation("agents");
  const switchId = `non-gateway-provider-switch-${providerRowKey(item)}`;
  const update = useApiMutation({
    mutationFn: (enabled: boolean) =>
      api.providers.updateTenant({
        path: { driver: item.driver },
        body: buildPatchBody(item, { enabled }),
      }),
    invalidate: [tenantProviderKeys.all(tenant), tenantAgentKeys.all(tenant)],
    success: t("providers.saved"),
  });
  const domains = item.personal_login_egress_domains ?? [];

  return (
    <div
      data-testid={`non-gateway-provider-${item.driver}`}
      className="flex flex-col gap-2 rounded-lg border bg-muted/30 px-3 py-2.5"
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
      {item.personal_login_allowed && domains.length > 0 ? (
        <p className="font-mono text-xs break-all text-muted-foreground">
          {t("providers.nonGateway.egressDomains", { domains: domains.join(", ") })}
        </p>
      ) : null}
    </div>
  );
}
