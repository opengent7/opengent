import { zodResolver } from "@hookform/resolvers/zod";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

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
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import {
  type CustomImage,
  type CustomImageRevision,
  customImageKeys,
} from "~/features/custom-images/api";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { useApiMutation } from "~/hooks/useApiMutation";

type RejectRevisionDialogProps = {
  tenant: string;
  image: CustomImage;
  revision: CustomImageRevision;
  onClose: () => void;
};

export function RejectRevisionDialog({
  tenant,
  image,
  revision,
  onClose,
}: RejectRevisionDialogProps) {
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
  const reject = useApiMutation({
    mutationFn: (v: Values) =>
      api.customImages.rejectRevision({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: image.id, revision: revision.revision },
        body: { reason: v.reason },
      }),
    invalidateFilters: () => [
      { queryKey: customImageKeys.detail(tenant, image.id), exact: true },
      { queryKey: customImageKeys.revisions(tenant, image.id) },
      { queryKey: customImageKeys.lists(tenant) },
    ],
    success: (r) => t("customImages:review.rejected", { n: r.revision }),
    toastError: false,
    onSuccess: onClose,
  });
  const reasonError = form.formState.errors.reason;
  return (
    <Dialog open onOpenChange={(o) => !o && !reject.isPending && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {t("customImages:review.rejectTitle", { n: revision.revision })}
          </DialogTitle>
          <DialogDescription>
            {t("customImages:review.rejectDescription", { name: image.name })}
          </DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit((v) => {
            setError(null);
            reject.mutate(v, { onError: setError });
          })}
        >
          <FieldGroup>
            {error ? (
              <ErrorAlert error={error} message={imageErrorMessage(error, "review")} />
            ) : null}
            <Field data-invalid={Boolean(reasonError)}>
              <FieldLabel htmlFor="cim-reject-reason">
                {t("customImages:review.reasonLabel")}
              </FieldLabel>
              <Textarea
                id="cim-reject-reason"
                autoFocus
                rows={3}
                aria-invalid={Boolean(reasonError)}
                {...form.register("reason")}
              />
              <FieldError errors={[reasonError]} />
            </Field>
          </FieldGroup>
          <DialogFooter className="mt-6">
            <Button type="button" variant="outline" disabled={reject.isPending} onClick={onClose}>
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" variant="destructive" disabled={reject.isPending}>
              {reject.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("customImages:review.reject")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
