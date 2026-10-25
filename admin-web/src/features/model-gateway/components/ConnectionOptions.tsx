import { useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  type GatewayProvider,
  modelGatewayKeys,
  RECONCILE_SCOPES,
  type ReconcileScope,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";

type ConnectionOptionsProps = { tenant: string; provider: GatewayProvider };

type OptionsBody = {
  reconcile_quota_per_unit?: boolean;
  reconcile_scope?: ReconcileScope;
  rotation_delete_original_key?: boolean;
};

/** 保存外部连接管理通道的一项选项（第 179、180、182 项）：立即生效，写审计；只失效连接本身与列表。 */
function useConnectionOptions(tenant: string, provider: GatewayProvider) {
  const { t } = useTranslation("modelGateway");
  const qc = useQueryClient();
  return useApiMutation({
    mutationFn: (body: OptionsBody) =>
      api.modelGateway.updateProvider({ path: { provider: provider.id }, body }),
    invalidate: [modelGatewayKeys.providers(tenant)],
    success: t("connectionOptions.saved"),
    error: (err) => gatewayErrorMessage(err, "providerSave"),
    // 只替换连接本身：不失效其下的能力与后端上报的读取（它们会重新访问后端）。
    onSuccess: (p) => qc.setQueryData(modelGatewayKeys.provider(tenant, provider.id), p),
  });
}

/**
 * New API 连接的对账选项（第 179、180 项）：按后端报告的 QuotaPerUnit 换算额度点数后比较费用（默认关），以及对账读取的后端记录范围
 * （默认整个后端用户）。其他后端不显示（服务端也只接受 New API）。
 */
export function ReconcileOptions({ tenant, provider }: ConnectionOptionsProps) {
  const { t } = useTranslation("modelGateway");
  const save = useConnectionOptions(tenant, provider);
  if (provider.plugin_key !== "new-api") return null;
  const quota = provider.reconcile_quota_per_unit ?? false;
  const scope: ReconcileScope = provider.reconcile_scope ?? "backend_user";
  return (
    <div className="flex flex-col gap-4 rounded-md border p-3" data-testid="reconcile-options">
      <Field orientation="horizontal" className="items-start">
        <Switch
          id="reconcile-quota-per-unit"
          checked={quota}
          disabled={save.isPending}
          onCheckedChange={(on) => save.mutate({ reconcile_quota_per_unit: on })}
        />
        <div className="flex flex-col gap-1">
          <FieldLabel htmlFor="reconcile-quota-per-unit">
            {t("connectionOptions.quotaPerUnit")}
          </FieldLabel>
          <FieldDescription>{t("connectionOptions.quotaPerUnitHelp")}</FieldDescription>
        </div>
      </Field>
      <Field>
        <FieldLabel>{t("connectionOptions.scope")}</FieldLabel>
        <OptionSelect
          label={t("connectionOptions.scope")}
          className="w-72"
          value={scope}
          disabled={save.isPending}
          onChange={(v) => {
            const next = RECONCILE_SCOPES.find((x) => x === v);
            if (next && next !== scope) save.mutate({ reconcile_scope: next });
          }}
          options={RECONCILE_SCOPES.map((x) => ({
            value: x,
            label: t(`connectionOptions.scopes.${x}`),
          }))}
        />
        <FieldDescription>{t(`connectionOptions.scopeHelp.${scope}`)}</FieldDescription>
      </Field>
    </div>
  );
}

/**
 * 第一次托管轮换后是否删除管理员原有的推理 Key（第 182 项，默认删除）。关闭时原 Key 留在后端照常可用，之后只删除 OpenGent 新建的 Key。
 */
export function RotationOriginalKeyOption({ tenant, provider }: ConnectionOptionsProps) {
  const { t } = useTranslation("modelGateway");
  const save = useConnectionOptions(tenant, provider);
  const on = provider.rotation_delete_original_key ?? true;
  return (
    <Field orientation="horizontal" className="items-start" data-testid="rotation-original-key">
      <Switch
        id="rotation-delete-original-key"
        checked={on}
        disabled={save.isPending}
        onCheckedChange={(next) => save.mutate({ rotation_delete_original_key: next })}
      />
      <div className="flex flex-col gap-1">
        <FieldLabel htmlFor="rotation-delete-original-key">
          {t("connectionOptions.deleteOriginalKey")}
        </FieldLabel>
        <FieldDescription>
          {t(
            on ? "connectionOptions.deleteOriginalKeyOn" : "connectionOptions.deleteOriginalKeyOff",
          )}
        </FieldDescription>
      </div>
    </Field>
  );
}
