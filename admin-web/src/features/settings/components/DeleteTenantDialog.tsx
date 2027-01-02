import type { components } from "@opengent/sdk";
import { useQueryClient } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { setCurrentTenant } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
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
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { meKeys } from "~/features/auth/api";
import { platformKeys } from "~/features/platform/api";
import { useDeleteTenant } from "~/features/settings/api";
import { deleteTenantSchema } from "~/features/settings/schema";
import { tenantKeys } from "~/features/tenants/api";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

export type DeleteTenantDialogProps = {
  tenant: components["schemas"]["Tenant"];
  onClose: () => void;
};

export function DeleteTenantDialog({ tenant, onClose }: DeleteTenantDialogProps) {
  const { t } = useTranslation(["settings", "common"]);
  const queryClient = useQueryClient();
  const router = useRouter();
  const [confirmSlug, setConfirmSlug] = useState("");
  const [reason, setReason] = useState("");
  const [reasonTouched, setReasonTouched] = useState(false);

  const schema = deleteTenantSchema(tenant.slug);
  const parsed = schema.safeParse({ confirm_slug: confirmSlug, reason });
  const trimmedReason = reason.trim();
  const reasonValid = trimmedReason.length >= 1 && trimmedReason.length <= 500;
  const reasonInvalid = reasonTouched && !reasonValid;

  const remove = useDeleteTenant(tenant, async (deleted) => {
    queryClient.setQueryData(tenantKeys.detail(tenant.slug), deleted);
    queryClient.setQueryData(tenantKeys.detail(tenant.id), deleted);
    queryClient.removeQueries({ queryKey: tenantKeys.projects(tenant.slug) });
    queryClient.removeQueries({ queryKey: tenantKeys.projects(tenant.id) });
    setCurrentTenant(undefined);
    queryClient.setQueryData<components["schemas"]["Me"]>(meKeys.me(), (me) =>
      me
        ? {
            ...me,
            tenants: me.tenants.map((item) =>
              item.id === tenant.id ? { ...item, status: deleted.status } : item,
            ),
            last_tenant_id: me.last_tenant_id === tenant.id ? undefined : me.last_tenant_id,
          }
        : me,
    );
    await queryClient.invalidateQueries({ queryKey: platformKeys.tenants() });
    await queryClient.invalidateQueries({ queryKey: meKeys.me() });
    onClose();
    await router.navigate({ to: "/", replace: true });
    await router.invalidate();
  });

  const guard = useDirtyGuard({
    dirty: confirmSlug !== "" || reason !== "",
    blocked: remove.isPending,
    onClose,
  });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{t("settings:danger.delete")}</DialogTitle>
          <DialogDescription>{t("settings:danger.description")}</DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            setReasonTouched(true);
            if (parsed.success && !remove.isPending) {
              remove.mutate(parsed.data);
            }
          }}
        >
          <FieldGroup>
            <Field data-invalid={reasonInvalid || undefined}>
              <FieldLabel htmlFor="delete-reason">
                {t("settings:danger.reason")}
                <span aria-hidden="true" className="text-destructive">
                  {" "}
                  *
                </span>
              </FieldLabel>
              <Textarea
                id="delete-reason"
                maxLength={500}
                required
                aria-invalid={reasonInvalid || undefined}
                value={reason}
                onChange={(e) => {
                  setReason(e.target.value);
                  setReasonTouched(true);
                }}
                onBlur={() => setReasonTouched(true)}
              />
              {reasonInvalid ? (
                <FieldError>{t("settings:danger.reasonRequired")}</FieldError>
              ) : null}
            </Field>
            <Field>
              <div className="flex items-center justify-between gap-2">
                <FieldLabel htmlFor="delete-slug">
                  {t("common:confirm.typeToConfirm", { name: tenant.slug })}
                </FieldLabel>
                <CopyButton value={tenant.slug} label={tenant.slug} />
              </div>
              <Input
                id="delete-slug"
                autoComplete="off"
                value={confirmSlug}
                onChange={(e) => setConfirmSlug(e.target.value)}
              />
            </Field>
            {remove.error ? <ErrorAlert error={remove.error} /> : null}
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={remove.isPending}
                onClick={guard.requestClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button
                type="submit"
                variant="destructive"
                disabled={!parsed.success || remove.isPending}
              >
                {remove.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("settings:danger.delete")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
