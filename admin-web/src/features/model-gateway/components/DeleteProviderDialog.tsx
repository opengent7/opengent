import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import {
  type AffectedRouteGroup,
  computeAffectedRouteGroups,
} from "~/features/model-gateway/affectedRouteGroups";
import {
  allRouteGroupsQuery,
  type GatewayProvider,
  modelGatewayKeys,
  type ProviderDeletion,
  providerCapabilitiesQuery,
} from "~/features/model-gateway/api";
import { AffectedRouteGroupsAlert } from "~/features/model-gateway/components/AffectedRouteGroupsAlert";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";

type DeleteProviderDialogProps = {
  tenant: string;
  provider: GatewayProvider | null;
  onClose: () => void;
  onDeleted?: () => unknown;
};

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
  const routeGroups = useQuery({
    ...allRouteGroupsQuery(tenant),
    enabled: provider !== null,
  });
  const serverPreview = useQuery({
    queryKey: [...modelGatewayKeys.providers(tenant), provider?.id ?? "", "delete-preview"],
    queryFn: () =>
      api.modelGateway.previewDeleteProvider({ path: { provider: provider?.id ?? "" } }),
    enabled: provider !== null,
    retry: false,
  });
  const affected: AffectedRouteGroup[] = serverPreview.data
    ? serverPreview.data.affected_route_groups.map((g) => ({
        id: g.id,
        name: g.name,
        modelSlug: g.model_slug,
        impact: !g.published ? "draft" : g.will_disable ? "disable" : "republish",
      }))
    : provider
      ? computeAffectedRouteGroups(
          routeGroups.data,
          (m) => m.provider_id === provider.id,
          (dm) => dm.provider_id === provider.id,
        )
      : [];
  const affectedPolicies = serverPreview.data?.affected_policies ?? [];
  const capability = caps.data?.items.find((c) => c.capability === "tokens.issue");
  const canDeleteKeys = capability?.status === "supported";
  const managedKeysReason = (code?: string) => {
    for (const key of [`keyRotation.errorCodes.${code}`, `external.classes.${code}`]) {
      if (code && i18n.exists(`modelGateway:${key}`)) return t(`modelGateway:${key}` as never);
    }
    return t("modelGateway:keyRotation.errorCodes.unknown", { code: code ?? "" });
  };
  const remove = useApiMutation({
    mutationFn: (vars: { p: GatewayProvider; keys: boolean; affectedCount: number }) =>
      api.modelGateway.deleteProvider({
        path: { provider: vars.p.id },
        query: vars.keys ? { delete_managed_keys: true } : undefined,
      }) as Promise<ProviderDeletion | undefined>,
    invalidate: [
      modelGatewayKeys.providers(tenant),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.routeGroupDetails(tenant),
      modelGatewayKeys.allRevisions(tenant),
      modelGatewayKeys.policies(tenant),
      modelGatewayKeys.globalHealth(tenant),
    ],
    success: (res, vars) => {
      const k = res?.managed_keys;
      if (!k) {
        return vars.affectedCount > 0
          ? t("modelGateway:providers.deletedDetached", { count: vars.affectedCount })
          : t("modelGateway:providers.deleted");
      }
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
          await remove.mutateAsync({
            p: provider,
            keys: external && deleteKeys,
            affectedCount: affected.length,
          });
          setDeleteKeys(false);
        } catch (err) {
          setError(err);
          throw err;
        }
      }}
    >
      <AffectedRouteGroupsAlert items={affected} />
      {affectedPolicies.length > 0 ? (
        <Alert data-testid="affected-policies">
          <TriangleAlertIcon />
          <AlertTitle>
            {t("modelGateway:cascadePreview.policiesTitle", { count: affectedPolicies.length })}
          </AlertTitle>
          <AlertDescription>
            <ul className="mt-1.5 flex max-h-36 flex-col gap-1 overflow-y-auto">
              {affectedPolicies.map((p) => (
                <li
                  key={p.id}
                  className="flex flex-wrap items-center justify-between gap-2 text-xs"
                >
                  <span className="truncate font-medium text-foreground">{p.name}</span>
                  <Badge
                    variant={p.will_disable ? "destructive" : "secondary"}
                    className="shrink-0 text-[11px]"
                  >
                    {p.will_disable
                      ? t("modelGateway:cascadePreview.policyWillDisable")
                      : t("modelGateway:cascadePreview.policyWillClean")}
                  </Badge>
                </li>
              ))}
            </ul>
          </AlertDescription>
        </Alert>
      ) : null}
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
