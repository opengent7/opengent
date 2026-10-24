import { ShieldAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import type { PlatformPlugin } from "~/features/model-gateway/api";
import { platformKeys } from "~/features/platform/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type TenantDefault = "enabled" | "disabled";

/** 插件出厂的租户默认值（旧版服务端不返回 tenant_default_status 时使用）：自有内核启用，外部 connector 停用。 */
export function builtInTenantDefault(plugin: PlatformPlugin): TenantDefault {
  return plugin.manifest.plugin_kind === "native" ? "enabled" : "disabled";
}

/**
 * 插件的租户默认值（D-084 第 91 项，超级管理员）：没有为该插件做过设置的租户使用的状态。修改立即影响这些租户，要求二次确认。
 */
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
  const [pending, setPending] = useState<TenantDefault | null>(null);
  const set = useApiMutation({
    mutationFn: (status: TenantDefault) =>
      api.modelGatewayPlugins.setTenantDefault({
        path: { plugin: plugin.id },
        body: { tenant_default_status: status },
      }),
    invalidate: [platformKeys.modelGatewayPlugins()],
    success: t("pluginDefault.toast", { name }),
  });
  const label = t("pluginDefault.label");
  return (
    <Field className="max-w-sm">
      <FieldLabel>{label}</FieldLabel>
      <OptionSelect
        label={label}
        value={current}
        options={[
          { value: "enabled", label: t("pluginDefault.enabled") },
          { value: "disabled", label: t("pluginDefault.disabled") },
        ]}
        onChange={(v) => {
          if ((v === "enabled" || v === "disabled") && v !== current) setPending(v);
        }}
      />
      <FieldDescription>{t("pluginDefault.help", { count })}</FieldDescription>
      <ConfirmDialog
        open={pending !== null}
        onOpenChange={(open) => !open && setPending(null)}
        title={t("pluginDefault.confirmTitle", { name })}
        description={t(
          pending === "enabled" ? "pluginDefault.confirmEnable" : "pluginDefault.confirmDisable",
          { name, count },
        )}
        confirmLabel={t(pending === "enabled" ? "pluginDefault.enabled" : "pluginDefault.disabled")}
        destructive={pending === "disabled"}
        onConfirm={() => set.mutateAsync(pending ?? current)}
      />
    </Field>
  );
}

/**
 * 摘要校验失败的插件（D-084 第 92 项，部署配置 plugin_digest_mismatch=disable_plugin）：插件对所有租户停用，提示重新生成并发布。
 */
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
