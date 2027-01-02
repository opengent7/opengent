import { ShieldAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Field, FieldLabel } from "~/components/ui/field";
import { Switch } from "~/components/ui/switch";
import type { PlatformPlugin } from "~/features/model-gateway/api";
import { platformKeys } from "~/features/platform/api";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type TenantDefault = "enabled" | "disabled";

export function builtInTenantDefault(plugin: PlatformPlugin): TenantDefault {
  return plugin.manifest.plugin_kind === "native" ? "enabled" : "disabled";
}

export function PluginTenantDefaultField({
  plugin,
  name,
}: {
  plugin: PlatformPlugin;
  name: string;
}) {
  const { t } = useTranslation("gatewaySwitches");
  const current = plugin.tenant_default_status ?? builtInTenantDefault(plugin);
  const count = plugin.tenants_using_default ?? 0;
  const isNative = plugin.manifest.plugin_kind === "native";
  const [pending, setPending] = useState<TenantDefault | null>(null);
  const set = useApiMutation({
    mutationFn: (status: TenantDefault) =>
      api.modelGatewayPlugins.setTenantDefault({
        path: { plugin: plugin.id },
        body: { tenant_default_status: status },
      }),
    invalidate: [platformKeys.modelGatewayPlugins()],
    invalidateFilters: () => [
      {
        queryKey: tenantKeys.root,
        predicate: ({ queryKey }) => queryKey[2] === "model-gateway",
      },
    ],
    success: t("pluginDefault.toast", { name }),
    toastError: false,
  });
  const id = `plugin-default-${plugin.plugin_key}`;
  const label = t("pluginDefault.label");
  return (
    <Field orientation="horizontal">
      <Switch
        id={id}
        checked={current === "enabled"}
        disabled={set.isPending}
        onCheckedChange={(on) => {
          const next: TenantDefault = on ? "enabled" : "disabled";
          if (next !== current) {
            set.reset();
            setPending(next);
          }
        }}
      />
      <div className="flex items-center gap-1.5">
        <FieldLabel htmlFor={id}>{label}</FieldLabel>
        <HelpTip content={t("pluginDefault.help", { count })} />
      </div>
      {pending ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open) {
              setPending(null);
              set.reset();
            }
          }}
          title={t("pluginDefault.confirmTitle", { name })}
          description={t(
            pending === "enabled"
              ? isNative
                ? "pluginDefault.confirmEnableNative"
                : "pluginDefault.confirmEnable"
              : "pluginDefault.confirmDisable",
            { name, count },
          )}
          error={set.error ? <ErrorAlert error={set.error} /> : null}
          confirmLabel={t(
            pending === "enabled" ? "pluginDefault.enabled" : "pluginDefault.disabled",
          )}
          destructive={pending === "disabled"}
          onConfirm={() => set.mutateAsync(pending)}
        />
      ) : null}
    </Field>
  );
}

function offersDedicated(plugin: PlatformPlugin): boolean {
  return Object.values(plugin.manifest.capability_tiers ?? {}).includes("dedicated");
}

export function PluginDedicatedManagementField({
  plugin,
  name,
}: {
  plugin: PlatformPlugin;
  name: string;
}) {
  const { t } = useTranslation("gatewaySwitches");
  const allowed = plugin.allow_dedicated_management ?? false;
  const count = plugin.dedicated_connections ?? 0;
  const [confirmOff, setConfirmOff] = useState(false);
  const set = useApiMutation({
    mutationFn: (allow: boolean) =>
      api.modelGatewayPlugins.setDedicatedManagement({
        path: { plugin: plugin.id },
        body: { allow_dedicated_management: allow },
      }),
    invalidate: [platformKeys.modelGatewayPlugins()],
    invalidateFilters: () => [
      {
        queryKey: tenantKeys.root,
        predicate: ({ queryKey }) => queryKey[2] === "model-gateway",
      },
    ],
    success: (_, allow) => t(allow ? "dedicated.toastOn" : "dedicated.toastOff", { name }),
  });
  if (!offersDedicated(plugin)) return null;
  const id = `plugin-dedicated-${plugin.plugin_key}`;
  return (
    <Field orientation="horizontal">
      <Switch
        id={id}
        checked={allowed}
        disabled={set.isPending}
        onCheckedChange={(on) => (on ? set.mutate(true) : setConfirmOff(true))}
      />
      <div className="flex items-center gap-1.5">
        <FieldLabel htmlFor={id}>{t("dedicated.label")}</FieldLabel>
        <HelpTip content={t("dedicated.help", { count })} />
      </div>
      {confirmOff ? (
        <ConfirmDialog
          open
          onOpenChange={setConfirmOff}
          title={t("dedicated.confirmTitle", { name })}
          description={t("dedicated.confirmDescription", { count })}
          confirmLabel={t("dedicated.confirmLabel")}
          destructive
          onConfirm={() => set.mutateAsync(false)}
        />
      ) : null}
    </Field>
  );
}

export function PluginIntegrityAlert({
  integrity,
  builtDigest,
  name,
}: {
  integrity: string | undefined;
  builtDigest?: string;
  name: string;
}) {
  const { t } = useTranslation("gatewaySwitches");
  if (integrity !== "digest_mismatch") return null;
  return (
    <Alert variant="destructive" data-testid="plugin-digest-mismatch">
      <ShieldAlertIcon />
      <AlertTitle>{t("integrity.title")}</AlertTitle>
      <AlertDescription>
        {t("integrity.description", { name })}
        {builtDigest ? (
          <span className="mt-1 block font-mono text-xs break-all">
            {t("integrity.builtDigest")}: {builtDigest}
          </span>
        ) : null}
      </AlertDescription>
    </Alert>
  );
}
