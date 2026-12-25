import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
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
import { Field, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type ReasonDialogProps = {
  title: string;
  description: string;
  label: string;
  confirmLabel: string;
  onConfirm: (reason: string) => Promise<unknown>;
  onClose: () => void;
  optional?: boolean;
  maxLength?: number;
};

async function runReasonConfirm(args: {
  reason: string;
  onConfirm: (reason: string) => Promise<unknown>;
  onClose: () => void;
  setBusy: (v: boolean) => void;
  setError: (err: unknown) => void;
}): Promise<void> {
  args.setBusy(true);
  args.setError(null);
  try {
    await args.onConfirm(args.reason);
    args.onClose();
  } catch (err) {
    args.setError(err);
  } finally {
    args.setBusy(false);
  }
}

export function ReasonDialog({
  title,
  description,
  label,
  confirmLabel,
  onConfirm,
  onClose,
  optional = false,
  maxLength,
}: ReasonDialogProps) {
  const { t } = useTranslation("common");
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const guard = useDirtyGuard({
    dirty: reason.trim() !== "",
    blocked: busy,
    onClose,
  });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        {error ? <ErrorAlert error={error} /> : null}
        <Field>
          <FieldLabel htmlFor="reason">{label}</FieldLabel>
          <Textarea
            id="reason"
            rows={3}
            maxLength={maxLength}
            value={reason}
            onChange={(e) => setReason(e.target.value)}
          />
        </Field>
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={guard.requestClose}>
            {t("actions.cancel")}
          </Button>
          <Button
            variant="destructive"
            disabled={
              (!optional && reason.trim() === "") ||
              (maxLength !== undefined && reason.trim().length > maxLength) ||
              busy
            }
            onClick={() =>
              void runReasonConfirm({
                reason: reason.trim(),
                onConfirm,
                onClose,
                setBusy,
                setError,
              })
            }
          >
            {busy ? <Spinner data-icon="inline-start" /> : null}
            {confirmLabel}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
