import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { platformKeys } from "~/features/platform/api";
import { TenantPicker } from "~/features/platform/components/TenantPicker";
import { useApiMutation } from "~/hooks/useApiMutation";

export type ClearFreshCreateGrantDialogProps = {
  onClose: () => void;
};

export function ClearFreshCreateGrantDialog({ onClose }: ClearFreshCreateGrantDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const [tenantId, setTenantId] = useState<string | undefined>(undefined);
  const [instanceId, setInstanceId] = useState("");
  const [generation, setGeneration] = useState("1");
  const [reason, setReason] = useState("");

  const parsedGeneration = Number(generation);
  const generationValid =
    generation.trim() !== "" &&
    Number.isSafeInteger(parsedGeneration) &&
    parsedGeneration >= 0 &&
    parsedGeneration <= 2_147_483_647;
  const canSubmit =
    Boolean(tenantId?.trim()) &&
    instanceId.trim() !== "" &&
    generationValid &&
    reason.trim() !== "";

  const mutation = useApiMutation({
    mutationFn: () =>
      api.platform.clearMultiCloudFreshCreateGrant({
        headers: { "Idempotency-Key": crypto.randomUUID() },
        body: {
          tenant_id: tenantId!.trim(),
          instance_id: instanceId.trim(),
          expected_generation: parsedGeneration,
          reason: reason.trim(),
        },
      }),
    invalidate: [platformKeys.multiCloudRollout()],
    success: t("platform:multiCloud.clearGrant.done"),
    toastError: false,
    onSuccess: onClose,
  });

  return (
    <Dialog open onOpenChange={(open) => !open && !mutation.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("platform:multiCloud.clearGrant.title")}</DialogTitle>
          <DialogDescription>{t("platform:multiCloud.clearGrant.description")}</DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (canSubmit && !mutation.isPending) mutation.mutate();
          }}
        >
          <FieldGroup>
            {mutation.error ? <ErrorAlert error={mutation.error} /> : null}
            <Field>
              <FieldLabel htmlFor="clear-grant-tenant">
                {t("platform:multiCloud.clearGrant.tenantLabel")}
              </FieldLabel>
              <TenantPicker
                id="clear-grant-tenant"
                label={t("platform:multiCloud.clearGrant.tenantLabel")}
                placeholder={t("platform:multiCloud.clearGrant.tenantPlaceholder")}
                value={tenantId}
                onChange={setTenantId}
                disabled={mutation.isPending}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="clear-grant-instance">
                {t("platform:multiCloud.clearGrant.instanceIdLabel")}
              </FieldLabel>
              <Input
                id="clear-grant-instance"
                className="font-mono"
                placeholder={t("platform:multiCloud.clearGrant.instanceIdPlaceholder")}
                disabled={mutation.isPending}
                value={instanceId}
                onChange={(e) => setInstanceId(e.target.value)}
              />
            </Field>
            <Field data-invalid={generation !== "" && !generationValid}>
              <FieldLabel htmlFor="clear-grant-generation">
                {t("platform:multiCloud.clearGrant.generationLabel")}
              </FieldLabel>
              <Input
                id="clear-grant-generation"
                type="number"
                min={0}
                step={1}
                className="font-mono tabular-nums"
                disabled={mutation.isPending}
                value={generation}
                onChange={(e) => setGeneration(e.target.value)}
              />
              <FieldDescription>
                {t("platform:multiCloud.clearGrant.generationHelp")}
              </FieldDescription>
              {generation !== "" && !generationValid ? (
                <FieldError>{t("platform:multiCloud.clearGrant.generationInvalid")}</FieldError>
              ) : null}
            </Field>
            <Field>
              <FieldLabel htmlFor="clear-grant-reason">
                {t("platform:multiCloud.reasonLabel")}
              </FieldLabel>
              <Textarea
                id="clear-grant-reason"
                rows={3}
                maxLength={500}
                placeholder={t("platform:multiCloud.clearGrant.reasonPlaceholder")}
                disabled={mutation.isPending}
                value={reason}
                onChange={(e) => setReason(e.target.value)}
              />
            </Field>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={mutation.isPending}
                onClick={onClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button
                type="submit"
                variant="destructive"
                disabled={!canSubmit || mutation.isPending}
              >
                {mutation.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("platform:multiCloud.clearGrant.confirm")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
    </Dialog>
  );
}
