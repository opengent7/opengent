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
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { type CustomImageBuild, customImageKeys } from "~/features/custom-images/api";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { useApiMutation } from "~/hooks/useApiMutation";

type WaiveScanDialogProps = {
  tenant: string;
  build: CustomImageBuild;
  /** 触发阻断的新增层漏洞数。 */
  blocking: number;
  onClose: () => void;
};

/**
 * 豁免扫描阻断（plan-custom-images.md 6.1）：原因必填（1–500 字）并写审计，只对这一个构建有效；豁免后构建继续在线验证或
 * 直接成功。是否可以豁免由调用方按 waiveState 判断，服务端同样校验（策略禁止时返回 PERMISSION_DENIED）。
 */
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
      api.customImages.waiveBuildScan({ path: { build: build.id }, body: { reason: v.reason } }),
    invalidate: [
      customImageKeys.build(tenant, build.id),
      customImageKeys.builds(tenant, build.custom_image_id),
    ],
    success: t("customImages:waive.done"),
    error: (err) => imageErrorMessage(err, "waive"),
    onSuccess: onClose,
  });
  const reasonError = form.formState.errors.reason;
  return (
    <Dialog open onOpenChange={(o) => !o && !waive.isPending && onClose()}>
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
            <Button type="button" variant="outline" disabled={waive.isPending} onClick={onClose}>
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" variant="destructive" disabled={waive.isPending}>
              {waive.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("customImages:waive.submit")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
