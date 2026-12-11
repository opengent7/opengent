import { zodResolver } from "@hookform/resolvers/zod";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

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
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type ArchiveInstanceDialogProps = {
  name: string;
  onClose: () => void;
  onConfirm: (reason: string) => Promise<void>;
};

export function ArchiveInstanceDialog({ name, onClose, onConfirm }: ArchiveInstanceDialogProps) {
  const { t } = useTranslation(["instances", "common"]);
  const [submitError, setSubmitError] = useState<unknown>(null);
  const schema = z.object({
    reason: z
      .string()
      .trim()
      .min(1, t("instances:actions.archive.reasonRequired"))
      .max(500, t("instances:actions.archive.reasonTooLong")),
  });
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { reason: "" },
  });
  const { errors, isSubmitting, isDirty } = form.formState;
  const guard = useDirtyGuard({ dirty: isDirty, blocked: isSubmitting, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("instances:actions.archive.title")}</DialogTitle>
          <DialogDescription>
            {t("instances:actions.archive.description", { name })}
          </DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit(async ({ reason }) => {
            setSubmitError(null);
            try {
              await onConfirm(reason);
              onClose();
            } catch (err) {
              setSubmitError(err);
            }
          })}
        >
          <FieldGroup>
            {submitError ? <ErrorAlert error={submitError} /> : null}
            <Field data-invalid={Boolean(errors.reason)} data-disabled={isSubmitting}>
              <FieldLabel htmlFor="archive-instance-reason">
                {t("instances:actions.archive.reasonLabel")}
              </FieldLabel>
              <Textarea
                id="archive-instance-reason"
                rows={3}
                required
                disabled={isSubmitting}
                aria-invalid={Boolean(errors.reason)}
                aria-describedby={errors.reason ? "archive-instance-reason-error" : undefined}
                {...form.register("reason")}
              />
              <FieldError id="archive-instance-reason-error" errors={[errors.reason]} />
            </Field>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={isSubmitting}
                onClick={guard.requestClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" variant="destructive" disabled={isSubmitting}>
                {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
                {t("instances:actions.archive.label")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
