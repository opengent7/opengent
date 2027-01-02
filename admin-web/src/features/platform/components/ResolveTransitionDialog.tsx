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
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { platformKeys } from "~/features/platform/api";
import { TenantPicker } from "~/features/platform/components/TenantPicker";
import {
  TRANSITION_VERIFICATION_CONCLUSIONS,
  type TransitionVerificationConclusion,
} from "~/features/platform/multiCloud";
import { useApiMutation } from "~/hooks/useApiMutation";

export type ResolveTransitionDialogProps = {
  onClose: () => void;
};

export function ResolveTransitionDialog({ onClose }: ResolveTransitionDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const [tenantId, setTenantId] = useState<string | undefined>(undefined);
  const [transitionId, setTransitionId] = useState("");
  const [dispatchRevision, setDispatchRevision] = useState("1");
  const [conclusion, setConclusion] =
    useState<TransitionVerificationConclusion>("all_resources_absent");
  const [note, setNote] = useState("");

  const parsedRevision = Number(dispatchRevision);
  const revisionValid = Number.isSafeInteger(parsedRevision) && parsedRevision > 0;
  const canSubmit =
    Boolean(tenantId?.trim()) && transitionId.trim() !== "" && revisionValid && note.trim() !== "";

  const mutation = useApiMutation({
    mutationFn: () =>
      api.platform.resolveMultiCloudTransition({
        headers: { "Idempotency-Key": crypto.randomUUID() },
        body: {
          tenant_id: tenantId!.trim(),
          transition_id: transitionId.trim(),
          expected_dispatch_revision: parsedRevision,
          verification_conclusion: conclusion,
          verification_note: note.trim(),
        },
      }),
    invalidate: [platformKeys.multiCloudRollout()],
    success: t("platform:multiCloud.resolveTransition.done"),
    toastError: false,
    onSuccess: onClose,
  });

  return (
    <Dialog open onOpenChange={(open) => !open && !mutation.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("platform:multiCloud.resolveTransition.title")}</DialogTitle>
          <DialogDescription>
            {t("platform:multiCloud.resolveTransition.description")}
          </DialogDescription>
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
              <FieldLabel htmlFor="resolve-transition-tenant">
                {t("platform:multiCloud.resolveTransition.tenantLabel")}
              </FieldLabel>
              <TenantPicker
                id="resolve-transition-tenant"
                label={t("platform:multiCloud.resolveTransition.tenantLabel")}
                placeholder={t("platform:multiCloud.resolveTransition.tenantPlaceholder")}
                value={tenantId}
                onChange={setTenantId}
                disabled={mutation.isPending}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="resolve-transition-id">
                {t("platform:multiCloud.resolveTransition.transitionIdLabel")}
              </FieldLabel>
              <Input
                id="resolve-transition-id"
                className="font-mono"
                placeholder={t("platform:multiCloud.resolveTransition.transitionIdPlaceholder")}
                disabled={mutation.isPending}
                value={transitionId}
                onChange={(e) => setTransitionId(e.target.value)}
              />
            </Field>
            <Field data-invalid={dispatchRevision !== "" && !revisionValid}>
              <FieldLabel htmlFor="resolve-transition-revision">
                {t("platform:multiCloud.resolveTransition.dispatchRevisionLabel")}
              </FieldLabel>
              <Input
                id="resolve-transition-revision"
                type="number"
                min={1}
                step={1}
                className="font-mono tabular-nums"
                disabled={mutation.isPending}
                value={dispatchRevision}
                onChange={(e) => setDispatchRevision(e.target.value)}
              />
              {dispatchRevision !== "" && !revisionValid ? (
                <FieldError>
                  {t("platform:multiCloud.resolveTransition.dispatchRevisionInvalid")}
                </FieldError>
              ) : null}
            </Field>
            <Field>
              <FieldLabel>{t("platform:multiCloud.resolveTransition.conclusionLabel")}</FieldLabel>
              <OptionSelect
                label={t("platform:multiCloud.resolveTransition.conclusionLabel")}
                value={conclusion}
                disabled={mutation.isPending}
                options={TRANSITION_VERIFICATION_CONCLUSIONS.map((value) => ({
                  value,
                  label: t(`platform:multiCloud.resolveTransition.conclusions.${value}`),
                }))}
                onChange={(v) => setConclusion(v as TransitionVerificationConclusion)}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="resolve-transition-note">
                {t("platform:multiCloud.resolveTransition.noteLabel")}
              </FieldLabel>
              <Textarea
                id="resolve-transition-note"
                rows={3}
                maxLength={500}
                placeholder={t("platform:multiCloud.resolveTransition.notePlaceholder")}
                disabled={mutation.isPending}
                value={note}
                onChange={(e) => setNote(e.target.value)}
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
                {t("platform:multiCloud.resolveTransition.confirm")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
    </Dialog>
  );
}
