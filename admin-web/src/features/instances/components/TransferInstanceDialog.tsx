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
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "~/components/ui/select";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { projectMembersQuery } from "~/features/projects/api";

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
  const members = useQuery(projectMembersQuery(tenant, instance.project_id));
  const candidates = (members.data?.items ?? []).filter((m) => m.user_id !== instance.owner_id);
  const items = candidates.map((m) => ({
    value: m.user_id,
    label: m.name ? `${m.name} · ${m.email}` : m.email,
  }));
  const schema = z.object({
    ownerId: z.string().refine((id) => candidates.some((m) => m.user_id === id), {
      message: t("instances:actions.transfer.ownerRequired"),
    }),
  });
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { ownerId: "" },
  });
  const { errors, isSubmitting } = form.formState;
  const ownerId = useWatch({ control: form.control, name: "ownerId" });
  const canSubmit = members.isSuccess && candidates.some((m) => m.user_id === ownerId);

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
                    <Select
                      value={field.value || null}
                      items={items}
                      onValueChange={(value: string | null) => field.onChange(value ?? "")}
                      disabled={isSubmitting}
                    >
                      <SelectTrigger
                        id="transfer-instance-owner"
                        className="w-full"
                        ref={field.ref}
                        onBlur={field.onBlur}
                        aria-required
                        aria-invalid={Boolean(errors.ownerId)}
                        aria-describedby={
                          errors.ownerId ? "transfer-instance-owner-error" : undefined
                        }
                      >
                        <SelectValue
                          placeholder={t("instances:actions.transfer.ownerPlaceholder")}
                        />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {items.map((item) => (
                            <SelectItem key={item.value} value={item.value}>
                              {item.label}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                  )}
                />
                {items.length === 0 ? (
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
