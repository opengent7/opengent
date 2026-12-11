import { zodResolver } from "@hookform/resolvers/zod";
import { useState } from "react";
import { Controller, useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { useCreateBreakGlassGrant } from "~/features/breakGlass/api";
import { BreakGlassError } from "~/features/breakGlass/components/BreakGlassError";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type RequestBreakGlassDialogProps = {
  tenantId: string;
  instanceId: string;
  approvalMode: "notify" | "owner_approval";
  onClose: () => void;
};

export function RequestBreakGlassDialog({
  tenantId,
  instanceId,
  approvalMode,
  onClose,
}: RequestBreakGlassDialogProps) {
  const { t } = useTranslation(["breakGlass", "common"]);
  const create = useCreateBreakGlassGrant(tenantId, instanceId);
  const [error, setError] = useState<unknown>(null);
  const schema = z.object({
    reason: z
      .string()
      .trim()
      .refine((value) => {
        const length = Array.from(value).length;
        return length >= 10 && length <= 500;
      }, t("breakGlass:request.reasonInvalid")),
    duration_minutes: z
      .number({ error: t("breakGlass:request.durationInvalid") })
      .int(t("breakGlass:request.durationInvalid"))
      .min(15, t("breakGlass:request.durationInvalid"))
      .max(240, t("breakGlass:request.durationInvalid")),
    include_filesystem: z.boolean(),
  });
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { reason: "", duration_minutes: 60, include_filesystem: false },
  });
  const { errors, isSubmitting, isDirty } = form.formState;
  const pending = create.isPending || isSubmitting;
  const guard = useDirtyGuard({ dirty: isDirty, blocked: pending, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-lg" showCloseButton={!pending}>
        <DialogHeader>
          <DialogTitle>{t("breakGlass:request.title")}</DialogTitle>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit(async (values) => {
            setError(null);
            try {
              await create.mutateAsync(values);
              onClose();
            } catch (cause) {
              setError(cause);
            }
          })}
        >
          <FieldGroup>
            {error ? <BreakGlassError error={error} /> : null}
            <p className="text-sm text-muted-foreground">
              {t("breakGlass:request.note")}{" "}
              {t(
                approvalMode === "owner_approval"
                  ? "breakGlass:request.ownerApproval"
                  : "breakGlass:request.notify",
              )}
            </p>
            <Field data-invalid={Boolean(errors.reason)}>
              <FieldLabel htmlFor="break-glass-reason">{t("breakGlass:fields.reason")}</FieldLabel>
              <Textarea
                id="break-glass-reason"
                rows={4}
                disabled={pending}
                aria-required
                aria-invalid={Boolean(errors.reason)}
                aria-describedby="break-glass-reason-help break-glass-reason-error"
                {...form.register("reason")}
              />
              <FieldDescription id="break-glass-reason-help">
                {t("breakGlass:request.reasonHelp")}
              </FieldDescription>
              <FieldError id="break-glass-reason-error" errors={[errors.reason]} />
            </Field>
            <Field data-invalid={Boolean(errors.duration_minutes)}>
              <FieldLabel htmlFor="break-glass-duration">
                {t("breakGlass:request.durationLabel")}
              </FieldLabel>
              <Input
                id="break-glass-duration"
                type="number"
                min={15}
                max={240}
                step={1}
                disabled={pending}
                aria-required
                aria-invalid={Boolean(errors.duration_minutes)}
                aria-describedby="break-glass-duration-help break-glass-duration-error"
                {...form.register("duration_minutes", { valueAsNumber: true })}
              />
              <FieldDescription id="break-glass-duration-help">
                {t("breakGlass:request.durationHelp")}
              </FieldDescription>
              <FieldError id="break-glass-duration-error" errors={[errors.duration_minutes]} />
            </Field>
            <Field orientation="horizontal">
              <Controller
                control={form.control}
                name="include_filesystem"
                render={({ field }) => (
                  <Checkbox
                    id="break-glass-files"
                    disabled={pending}
                    checked={field.value}
                    onCheckedChange={field.onChange}
                    onBlur={field.onBlur}
                    ref={field.ref}
                  />
                )}
              />
              <FieldLabel htmlFor="break-glass-files">
                {t("breakGlass:request.includeFiles")}
              </FieldLabel>
            </Field>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={pending}
                onClick={guard.requestClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={pending}>
                {pending ? <Spinner data-icon="inline-start" /> : null}
                {t("breakGlass:actions.request")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
