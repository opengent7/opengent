import { zodResolver } from "@hookform/resolvers/zod";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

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

type ArchiveInstanceDialogProps = {
  name: string;
  onClose: () => void;
  onConfirm: (reason: string) => Promise<void>;
};

/** 归档前说明快照与保留期，并收集审计所需的原因。 */
export function ArchiveInstanceDialog({ name, onClose, onConfirm }: ArchiveInstanceDialogProps) {
  const { t } = useTranslation(["instances", "common"]);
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
  const { errors, isSubmitting } = form.formState;

  return (
    <Dialog open onOpenChange={(open) => !open && !isSubmitting && onClose()}>
      <DialogContent className="sm:max-w-md" showCloseButton={false}>
        <DialogHeader>
          <DialogTitle>{t("instances:actions.archive.title")}</DialogTitle>
          <DialogDescription>
            {t("instances:actions.archive.description", { name })}
          </DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit(async ({ reason }) => {
            try {
              await onConfirm(reason);
              onClose();
            } catch {
              // 操作入口负责提示错误；保留原因以便重试。
            }
          })}
        >
          <FieldGroup>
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
              <Button type="button" variant="ghost" disabled={isSubmitting} onClick={onClose}>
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
    </Dialog>
  );
}
