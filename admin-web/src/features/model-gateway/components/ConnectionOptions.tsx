import { useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { HelpTip } from "~/components/HelpTip";
import { Field, FieldLabel } from "~/components/ui/field";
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

function useConnectionOptions(tenant: string, provider: GatewayProvider) {
  const { t } = useTranslation("modelGateway");
  const qc = useQueryClient();
  return useApiMutation({
    mutationFn: (body: OptionsBody) =>
      api.modelGateway.updateProvider({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: provider.id },
        body,
      }),
    invalidate: [modelGatewayKeys.providers(tenant)],
    success: t("connectionOptions.saved"),
    error: (err) => gatewayErrorMessage(err, "providerSave"),
    // 只替换连接本身：不失效其下的能力与后端上报的读取（它们会重新访问后端）。
    onSuccess: (p) => qc.setQueryData(modelGatewayKeys.provider(tenant, provider.id), p),
  });
}

export function ReconcileOptions({ tenant, provider }: ConnectionOptionsProps) {
  const { t } = useTranslation("modelGateway");
  const save = useConnectionOptions(tenant, provider);
  if (provider.plugin_key !== "new-api") return null;
  const quota = provider.reconcile_quota_per_unit ?? false;
  const scope: ReconcileScope = provider.reconcile_scope ?? "backend_user";
  return (
    <div className="flex flex-col gap-4" data-testid="reconcile-options">
      <Field orientation="horizontal">
        <Switch
          id="reconcile-quota-per-unit"
          checked={quota}
          disabled={save.isPending}
          onCheckedChange={(on) => save.mutate({ reconcile_quota_per_unit: on })}
        />
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor="reconcile-quota-per-unit">
            {t("connectionOptions.quotaPerUnit")}
          </FieldLabel>
          <HelpTip content={t("connectionOptions.quotaPerUnitHelp")} />
        </div>
      </Field>
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("connectionOptions.scope")}</FieldLabel>
          <HelpTip content={t(`connectionOptions.scopeHelp.${scope}`)} />
        </div>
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
      </Field>
    </div>
  );
}

export function RotationOriginalKeyOption({ tenant, provider }: ConnectionOptionsProps) {
  const { t } = useTranslation("modelGateway");
  const save = useConnectionOptions(tenant, provider);
  const on = provider.rotation_delete_original_key ?? true;
  return (
    <Field orientation="horizontal" data-testid="rotation-original-key">
      <Switch
        id="rotation-delete-original-key"
        checked={on}
        disabled={save.isPending}
        onCheckedChange={(next) => save.mutate({ rotation_delete_original_key: next })}
      />
      <div className="flex items-center gap-1.5">
        <FieldLabel htmlFor="rotation-delete-original-key">
          {t("connectionOptions.deleteOriginalKey")}
        </FieldLabel>
        <HelpTip
          content={t(
            on ? "connectionOptions.deleteOriginalKeyOn" : "connectionOptions.deleteOriginalKeyOff",
          )}
        />
      </div>
    </Field>
  );
}
