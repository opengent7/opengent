import { zodResolver } from "@hookform/resolvers/zod";
import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { CircleAlertIcon } from "lucide-react";
import { useState } from "react";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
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
import { meQuery } from "~/features/auth/api";
import { projectMemberSearchQuery } from "~/features/projects/api";
import { ProjectMemberPicker } from "~/features/projects/components/ProjectMemberPicker";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type TransferInstanceDialogProps = {
  tenant: string;
  instance: components["schemas"]["Instance"];
  onClose: () => void;
  onConfirm: (ownerId: string) => Promise<void>;
};

export function TransferInstanceDialog({
  tenant,
  instance,
  onClose,
  onConfirm,
}: TransferInstanceDialogProps) {
  const { t } = useTranslation(["instances", "common"]);
  const [submitError, setSubmitError] = useState<unknown>(null);
  const me = useQuery(meQuery());
  const currentUserId = me.data?.user.id ?? "";
  // AUTHZ-03: 管理员不可将他人实例转移给自己，候选列表同时排除原所有者与当前管理员。
  const excludedIds =
    currentUserId && currentUserId !== instance.owner_id
      ? [instance.owner_id, currentUserId]
      : [instance.owner_id];
  const members = useQuery(projectMemberSearchQuery(tenant, instance.project_id, ""));
  const ownerListedInProject =
    members.isSuccess &&
    currentUserId !== instance.owner_id &&
    members.data.items.some((m) => m.user_id === instance.owner_id);
  const noCandidates =
    members.isSuccess &&
    !members.data.next_page_token &&
    members.data.items.every((m) => excludedIds.includes(m.user_id));
  const schema = z.object({
    ownerId: z.string().refine((id) => id !== "" && !excludedIds.includes(id), {
      message: t("instances:actions.transfer.ownerRequired"),
    }),
  });
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { ownerId: "" },
  });
  const { errors, isSubmitting, isDirty } = form.formState;
  const ownerId = useWatch({ control: form.control, name: "ownerId" });
  const canSubmit = members.isSuccess && ownerId !== "" && !excludedIds.includes(ownerId);
  const guard = useDirtyGuard({ dirty: isDirty, blocked: isSubmitting, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-md">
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
            setSubmitError(null);
            try {
              await onConfirm(ownerId);
              onClose();
            } catch (err) {
              setSubmitError(err);
            }
          })}
        >
          <FieldGroup>
            {submitError ? <ErrorAlert error={submitError} /> : null}
            {ownerListedInProject ? (
              <Alert>
                <CircleAlertIcon />
                <AlertDescription>
                  {t("instances:actions.transfer.activeOwnerWarning")}
                </AlertDescription>
              </Alert>
            ) : null}
            {members.isPending ? (
              <Skeleton className="h-7" />
            ) : members.isError ? (
              <ErrorAlert error={members.error} onRetry={() => void members.refetch()} />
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
                      exclude={excludedIds}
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
              <Button
                type="button"
                variant="outline"
                disabled={isSubmitting}
                onClick={guard.requestClose}
              >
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
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
