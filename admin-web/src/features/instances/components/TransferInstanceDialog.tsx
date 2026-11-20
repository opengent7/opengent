import { zodResolver } from "@hookform/resolvers/zod";
import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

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
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { projectMemberSearchQuery } from "~/features/projects/api";
import { ProjectMemberPicker } from "~/features/projects/components/ProjectMemberPicker";

type TransferInstanceDialogProps = {
  tenant: string;
  instance: components["schemas"]["Instance"];
  onClose: () => void;
  onConfirm: (ownerId: string) => Promise<void>;
};

/** 转移只可选择实例所属项目的其他成员。 */
export function TransferInstanceDialog({
  tenant,
  instance,
  onClose,
  onConfirm,
}: TransferInstanceDialogProps) {
  const { t } = useTranslation(["instances", "common"]);
  const members = useQuery(projectMemberSearchQuery(tenant, instance.project_id, ""));
  const noCandidates =
    members.isSuccess &&
    !members.data.next_page_token &&
    members.data.items.every((m) => m.user_id === instance.owner_id);
  const schema = z.object({
    ownerId: z.string().refine((id) => id !== "" && id !== instance.owner_id, {
      message: t("instances:actions.transfer.ownerRequired"),
    }),
  });
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { ownerId: "" },
  });
  const { errors, isSubmitting } = form.formState;
  const ownerId = useWatch({ control: form.control, name: "ownerId" });
  const canSubmit = members.isSuccess && ownerId !== "" && ownerId !== instance.owner_id;

  return (
    <Dialog open onOpenChange={(open) => !open && !isSubmitting && onClose()}>
      <DialogContent className="sm:max-w-md" showCloseButton={false}>
        <DialogHeader>
          <DialogTitle>{t("instances:actions.transfer.title")}</DialogTitle>
          <DialogDescription>
            {t("instances:actions.transfer.description", { name: instance.name })}
          </DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit(async ({ ownerId }) => {
            if (!canSubmit) return;
            try {
              await onConfirm(ownerId);
              onClose();
            } catch {
              // 操作入口负责提示错误；保留选择以便重试。
            }
          })}
        >
          <FieldGroup>
            {members.isPending ? (
              <Skeleton className="h-7" />
            ) : members.isError ? (
              <ErrorAlert error={members.error} />
            ) : (
              <Field data-invalid={Boolean(errors.ownerId)} data-disabled={isSubmitting}>
                <FieldLabel htmlFor="transfer-instance-owner">
                  {t("instances:actions.transfer.ownerLabel")}
                </FieldLabel>
                <Controller
                  name="ownerId"
                  control={form.control}
                  render={({ field }) => (
                    <ProjectMemberPicker
                      id="transfer-instance-owner"
                      tenant={tenant}
                      project={instance.project_id}
                      label={t("instances:actions.transfer.ownerLabel")}
                      placeholder={t("instances:actions.transfer.ownerPlaceholder")}
                      value={field.value}
                      onChange={field.onChange}
                      exclude={[instance.owner_id]}
                      disabled={isSubmitting}
                    />
                  )}
                />
                {noCandidates ? (
                  <FieldDescription>
                    {t("instances:actions.transfer.noCandidates")}
                  </FieldDescription>
                ) : null}
                <FieldError id="transfer-instance-owner-error" errors={[errors.ownerId]} />
              </Field>
            )}
            <DialogFooter>
              <Button type="button" variant="ghost" disabled={isSubmitting} onClick={onClose}>
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={!canSubmit || isSubmitting}>
                {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
                {t("instances:actions.transfer.label")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
    </Dialog>
  );
}
