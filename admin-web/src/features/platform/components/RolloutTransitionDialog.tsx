import { TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { platformKeys } from "~/features/platform/api";
import type { MultiCloudRolloutState } from "~/features/platform/multiCloud";
import { useApiMutation } from "~/hooks/useApiMutation";

export type RolloutTransitionDialogProps = {
  from: MultiCloudRolloutState;
  to: MultiCloudRolloutState;
  onClose: () => void;
};

export function RolloutTransitionDialog({ from, to, onClose }: RolloutTransitionDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const [reason, setReason] = useState("");
  const trimmedReason = reason.trim();
  const isDestructive = to === "draining" || to === "disabled";

  const mutation = useApiMutation({
    mutationFn: () =>
      api.platform.updateMultiCloudRollout({
        headers: { "Idempotency-Key": crypto.randomUUID() },
        body: { rollout: to, reason: trimmedReason },
      }),
    invalidate: [platformKeys.multiCloudRollout()],
    success: t("platform:multiCloud.transitions.saved", {
      state: t(`platform:multiCloud.states.${to}`),
    }),
    toastError: false,
    onSuccess: onClose,
  });

  return (
    <Dialog open onOpenChange={(open) => !open && !mutation.isPending && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t(`platform:multiCloud.transitions.${to}.title`)}</DialogTitle>
          <DialogDescription>
            {t("platform:multiCloud.transitions.fromToSummary", {
              from: t(`platform:multiCloud.states.${from}`),
              to: t(`platform:multiCloud.states.${to}`),
            })}
          </DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (trimmedReason && !mutation.isPending) mutation.mutate();
          }}
        >
          <FieldGroup>
            {mutation.error ? <ErrorAlert error={mutation.error} /> : null}
            <Alert variant={isDestructive ? "destructive" : "default"}>
              <TriangleAlertIcon />
              <AlertTitle>{t(`platform:multiCloud.transitions.${to}.warningTitle`)}</AlertTitle>
              <AlertDescription>
                {t(`platform:multiCloud.transitions.${to}.warningDescription`)}
              </AlertDescription>
            </Alert>
            <Field>
              <FieldLabel htmlFor="rollout-transition-reason">
                {t("platform:multiCloud.reasonLabel")}
              </FieldLabel>
              <Textarea
                id="rollout-transition-reason"
                rows={3}
                maxLength={500}
                placeholder={t("platform:multiCloud.reasonPlaceholder")}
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
                variant={isDestructive ? "destructive" : "default"}
                disabled={!trimmedReason || mutation.isPending}
              >
                {mutation.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t(`platform:multiCloud.transitions.${to}.confirm`)}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
    </Dialog>
  );
}
