import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import {
  type GatewayProvider,
  modelGatewayKeys,
  type ProviderDeletion,
  providerCapabilitiesQuery,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";

type DeleteProviderDialogProps = {
  tenant: string;
  /** 要删除的连接；null 时对话框关闭。 */
  provider: GatewayProvider | null;
  onClose: () => void;
  onDeleted?: () => unknown;
};

/**
 * 删除供应商配置或外部连接（输入名称确认）。外部连接可另选“同时删除 OpenGent 在后端创建的 Key”（第 186 项，默认不选）：尽力而为，只删除
 * 托管轮换时 OpenGent 新建的 Key，管理员原有的 Key 与其他 Key 不动；后端失败不阻止删除连接，结果在提示中说明。需要连接能轮换推理 Key
 * （tokens.issue），否则该选项停用并说明原因。
 */
export function DeleteProviderDialog({
  tenant,
  provider,
  onClose,
  onDeleted,
}: DeleteProviderDialogProps) {
  const { t, i18n } = useTranslation(["modelGateway", "common"]);
  const [error, setError] = useState<unknown>(null);
  const [deleteKeys, setDeleteKeys] = useState(false);
  const external = provider?.provider_kind === "external_connector";
  const caps = useQuery({
    ...providerCapabilitiesQuery(tenant, provider?.id ?? ""),
    enabled: !!provider && external,
  });
  const capability = caps.data?.items.find((c) => c.capability === "tokens.issue");
  const canDeleteKeys = capability?.status === "supported";
  // 没有删除的原因：轮换的失败代码（version_mismatch）或管理读取的失败分类
  const managedKeysReason = (code?: string) => {
    for (const key of [`keyRotation.errorCodes.${code}`, `external.classes.${code}`]) {
      if (code && i18n.exists(`modelGateway:${key}`)) return t(`modelGateway:${key}` as never);
    }
    return t("modelGateway:keyRotation.errorCodes.unknown", { code: code ?? "" });
  };
  const remove = useApiMutation({
    mutationFn: (vars: { p: GatewayProvider; keys: boolean }) =>
      api.modelGateway.deleteProvider({
        path: { provider: vars.p.id },
        query: vars.keys ? { delete_managed_keys: true } : undefined,
      }) as Promise<ProviderDeletion | undefined>,
    invalidate: [modelGatewayKeys.providers(tenant)],
    success: (res) => {
      const k = res?.managed_keys;
      if (!k) return t("modelGateway:providers.deleted");
      if (k.failed === 0) return t("modelGateway:providers.deletedWithKeys", { count: k.deleted });
      return t("modelGateway:providers.deletedKeysFailed", {
        deleted: k.deleted,
        failed: k.failed,
        reason: managedKeysReason(k.error_code),
      });
    },
    error: (err) => gatewayErrorMessage(err, "providerDelete"),
    onSuccess: () => onDeleted?.(),
  });
  const close = () => {
    setError(null);
    setDeleteKeys(false);
    onClose();
  };

  return (
    <ConfirmDialog
      open={provider !== null}
      onOpenChange={(o) => !o && close()}
      title={t("modelGateway:providers.deleteTitle")}
      description={t("modelGateway:providers.deleteDescription", { name: provider?.name ?? "" })}
      error={
        error ? (
          <ErrorAlert error={error} message={gatewayErrorMessage(error, "providerDelete")} />
        ) : null
      }
      confirmLabel={t("common:actions.delete")}
      destructive
      typeToConfirm={provider?.name}
      onConfirm={async () => {
        if (!provider) return;
        setError(null);
        try {
          await remove.mutateAsync({ p: provider, keys: external && deleteKeys });
          setDeleteKeys(false);
        } catch (err) {
          setError(err);
          throw err;
        }
      }}
    >
      {external ? (
        <Field orientation="horizontal" className="items-start" data-testid="delete-managed-keys">
          <Checkbox
            id="delete-managed-keys"
            checked={deleteKeys}
            disabled={!canDeleteKeys}
            onCheckedChange={(c) => setDeleteKeys(c === true)}
          />
          <div className="flex flex-col gap-1">
            <FieldLabel htmlFor="delete-managed-keys" className="font-normal">
              {t("modelGateway:providers.deleteManagedKeys")}
            </FieldLabel>
            <FieldDescription>
              {caps.isSuccess && !canDeleteKeys
                ? t("modelGateway:providers.deleteManagedKeysUnavailable", {
                    reason: t(
                      `modelGateway:external.reasons.${capability?.reason ?? "not_offered"}`,
                    ),
                  })
                : t("modelGateway:providers.deleteManagedKeysHelp")}
            </FieldDescription>
          </div>
        </Field>
      ) : null}
    </ConfirmDialog>
  );
}
