import { zodResolver } from "@hookform/resolvers/zod";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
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
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { type CustomImageBuild, customImageKeys } from "~/features/custom-images/api";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type WaiveScanDialogProps = {
  tenant: string;
  build: CustomImageBuild;
  blocking: number;
  onClose: () => void;
};

export function WaiveScanDialog({ tenant, build, blocking, onClose }: WaiveScanDialogProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const [error, setError] = useState<unknown>(null);
  const schema = z.object({
    reason: z
      .string()
      .trim()
      .min(1, t("customImages:validation.reason"))
      .max(500, t("customImages:validation.reason")),
  });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({ resolver: zodResolver(schema), defaultValues: { reason: "" } });
  const waive = useApiMutation({
    mutationFn: (v: Values) =>
      api.customImages.waiveBuildScan({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { build: build.id },
        body: { reason: v.reason },
      }),
    invalidate: [
      customImageKeys.build(tenant, build.id),
      customImageKeys.builds(tenant, build.custom_image_id),
    ],
    success: t("customImages:waive.done"),
    toastError: false,
    onSuccess: onClose,
  });
  const reasonError = form.formState.errors.reason;
  const guard = useDirtyGuard({
    dirty: form.formState.isDirty,
    blocked: waive.isPending,
    onClose,
  });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("customImages:waive.title")}</DialogTitle>
          <DialogDescription>
            {t("customImages:waive.description", { count: blocking, id: build.id })}
          </DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit((v) => {
            setError(null);
            waive.mutate(v, { onError: setError });
          })}
        >
          <FieldGroup>
            {error ? (
              <ErrorAlert error={error} message={imageErrorMessage(error, "waive")} />
            ) : null}
            <Field data-invalid={Boolean(reasonError)}>
              <FieldLabel htmlFor="cib-waive-reason">
                {t("customImages:waive.reasonLabel")}
              </FieldLabel>
              <Textarea
                id="cib-waive-reason"
                autoFocus
                rows={3}
                aria-invalid={Boolean(reasonError)}
                {...form.register("reason")}
              />
              <FieldDescription>{t("customImages:waive.reasonHelp")}</FieldDescription>
              <FieldError errors={[reasonError]} />
            </Field>
          </FieldGroup>
          <DialogFooter className="mt-6">
            <Button
              type="button"
              variant="outline"
              disabled={waive.isPending}
              onClick={guard.requestClose}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" variant="destructive" disabled={waive.isPending}>
              {waive.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("customImages:waive.submit")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
