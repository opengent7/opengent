import { useQueryClient } from "@tanstack/react-query";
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
import { toast } from "~/components/ui/toast";
import { getSessionEpoch } from "~/features/auth/session";
import { platformKeys } from "~/features/platform/api";
import {
  applyQuarantineEdits,
  normalizeDriverList,
  sameDriverList,
} from "~/features/platform/multiCloud";
import { useApiMutation } from "~/hooks/useApiMutation";

export type QuarantineActionTarget = {
  driver: string;
  wantQuarantined: boolean;
  baseline: string[];
};

export type QuarantineDriverDialogProps = {
  target: QuarantineActionTarget;
  driverDisplayName: string;
  onSaved: () => void;
  onClose: () => void;
};

export function QuarantineDriverDialog({
  target,
  driverDisplayName,
  onSaved,
  onClose,
}: QuarantineDriverDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const queryClient = useQueryClient();
  const [reason, setReason] = useState("");
  const [reviewedBaseline, setReviewedBaseline] = useState(() =>
    normalizeDriverList(target.baseline),
  );
  const [externalConflict, setExternalConflict] = useState<"changed" | "alreadyApplied" | null>(
    null,
  );

  const edits: Readonly<Record<string, boolean>> = { [target.driver]: target.wantQuarantined };
  const trimmedReason = reason.trim();
  const normalizedNext = applyQuarantineEdits(reviewedBaseline, edits);
  const added = normalizedNext.filter((d) => !reviewedBaseline.includes(d));
  const removed = reviewedBaseline.filter((d) => !normalizedNext.includes(d));
  const hasEffectiveDiff = added.length > 0 || removed.length > 0;

  const mutation = useApiMutation({
    mutationFn: async () => {
      const epoch = getSessionEpoch();
      const latest = await api.platform.getMultiCloudRollout({});
      if (getSessionEpoch() !== epoch) return { status: "stale" as const };
      queryClient.setQueryData(platformKeys.multiCloudRollout(), latest);
      const latestDrivers = normalizeDriverList(latest.quarantined_drivers);
      if (!sameDriverList(latestDrivers, reviewedBaseline)) {
        return { status: "conflict" as const, latestDrivers };
      }
      const finalDrivers = applyQuarantineEdits(latestDrivers, edits);
      if (getSessionEpoch() !== epoch) return { status: "stale" as const };
      const updated = await api.platform.updateMultiCloudRollout({
        headers: { "Idempotency-Key": crypto.randomUUID() },
        body: { quarantined_drivers: finalDrivers, reason: trimmedReason },
      });
      if (getSessionEpoch() !== epoch) return { status: "stale" as const };
      queryClient.setQueryData(platformKeys.multiCloudRollout(), updated);
      return {
        status: "saved" as const,
        latestDrivers: normalizeDriverList(updated.quarantined_drivers),
      };
    },
    toastError: false,
    onSuccess: (res) => {
      if (res.status === "stale") return;
      if (res.status === "conflict") {
        setReviewedBaseline(res.latestDrivers);
        const rebased = applyQuarantineEdits(res.latestDrivers, edits);
        if (sameDriverList(rebased, res.latestDrivers)) {
          setExternalConflict("alreadyApplied");
          onSaved();
        } else {
          setExternalConflict("changed");
        }
        return;
      }
      toast.add({ type: "success", title: t("platform:multiCloud.quarantine.saved") });
      onSaved();
      onClose();
    },
  });

  const currentListLabel =
    reviewedBaseline.length > 0
      ? reviewedBaseline.join(", ")
      : t("platform:multiCloud.quarantine.noneLabel");

  return (
    <Dialog open onOpenChange={(open) => !open && !mutation.isPending && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {t(
              target.wantQuarantined
                ? "platform:sandboxDrivers.quarantineSingleTitle"
                : "platform:sandboxDrivers.unquarantineSingleTitle",
              { driver: driverDisplayName },
            )}
          </DialogTitle>
          <DialogDescription>
            {t(
              target.wantQuarantined
                ? "platform:sandboxDrivers.quarantineSingleDescription"
                : "platform:sandboxDrivers.unquarantineSingleDescription",
              { driver: driverDisplayName },
            )}
          </DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (trimmedReason && hasEffectiveDiff && !mutation.isPending) mutation.mutate();
          }}
        >
          <FieldGroup>
            {mutation.error ? <ErrorAlert error={mutation.error} /> : null}
            {externalConflict === "changed" ? (
              <Alert variant="destructive">
                <TriangleAlertIcon />
                <AlertTitle>{t("platform:multiCloud.quarantine.conflictTitle")}</AlertTitle>
                <AlertDescription>
                  {t("platform:multiCloud.quarantine.conflictDescription", {
                    current: currentListLabel,
                  })}
                </AlertDescription>
              </Alert>
            ) : null}
            {externalConflict === "alreadyApplied" ? (
              <Alert>
                <TriangleAlertIcon />
                <AlertTitle>{t("platform:multiCloud.quarantine.conflictTitle")}</AlertTitle>
                <AlertDescription>
                  {t("platform:multiCloud.quarantine.conflictNoDiff", {
                    current: currentListLabel,
                  })}
                </AlertDescription>
              </Alert>
            ) : null}
            {!hasEffectiveDiff ? (
              <p className="text-xs text-muted-foreground">
                {t("platform:multiCloud.quarantine.unchanged")}
              </p>
            ) : null}
            <Field>
              <FieldLabel htmlFor="quarantine-reason">
                {t("platform:multiCloud.reasonLabel")}
              </FieldLabel>
              <Textarea
                id="quarantine-reason"
                rows={3}
                maxLength={500}
                placeholder={t("platform:multiCloud.quarantine.reasonPlaceholder")}
                disabled={mutation.isPending || !hasEffectiveDiff}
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
                variant={added.length > 0 ? "destructive" : "default"}
                disabled={!trimmedReason || !hasEffectiveDiff || mutation.isPending}
              >
                {mutation.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t(
                  target.wantQuarantined
                    ? "platform:sandboxDrivers.quarantineAction"
                    : "platform:sandboxDrivers.unquarantineAction",
                )}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
    </Dialog>
  );
}
