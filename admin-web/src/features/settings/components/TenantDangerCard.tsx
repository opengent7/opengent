import { zodResolver } from "@hookform/resolvers/zod";
import type { components } from "@opengent/sdk";
import { useQueryClient } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import type { z } from "zod";

import { setCurrentTenant } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardDescription, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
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
import { useCancelTenantDeletion, useDeleteTenant } from "~/features/settings/api";
import { deleteTenantSchema, deletionRemainingDays } from "~/features/settings/schema";
import { tenantKeys } from "~/features/tenants/api";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type TenantDangerCardProps = { tenant: components["schemas"]["Tenant"] };

export function TenantDangerCard({ tenant }: TenantDangerCardProps) {
  const { t } = useTranslation("settings");
  const { formatDateTime } = useTimeZoneFormats();
  const router = useRouter();
  const [open, setOpen] = useState(false);
  const [cancelOpen, setCancelOpen] = useState(false);
  const cancel = useCancelTenantDeletion(tenant, t("danger.cancelSuccess"));
  if (tenant.status === "deleting" && tenant.delete_after) {
    const remainingDays = deletionRemainingDays(tenant.delete_after);
    return (
      <Card>
        <CardHeader>
          <CardTitle>{t("danger.pendingTitle")}</CardTitle>
          <CardDescription>
            {t("danger.pendingDescription", {
              days: remainingDays,
              when: formatDateTime(tenant.delete_after),
            })}
          </CardDescription>
        </CardHeader>
        <CardFooter className="justify-end">
          <Button
            onClick={() => {
              cancel.reset();
              setCancelOpen(true);
            }}
          >
            {t("danger.cancel")}
          </Button>
        </CardFooter>
        <ConfirmDialog
          open={cancelOpen}
          onOpenChange={setCancelOpen}
          title={t("danger.cancelTitle")}
          description={t("danger.cancelDescription")}
          error={cancel.error ? <ErrorAlert error={cancel.error} /> : undefined}
          confirmLabel={t("danger.cancel")}
          onConfirm={async () => {
            await cancel.mutateAsync();
            await router.invalidate();
          }}
        />
      </Card>
    );
  }
  return (
    <Card className="ring-destructive/40">
      <CardHeader>
        <CardTitle>{t("danger.title")}</CardTitle>
        <CardDescription>{t("danger.description")}</CardDescription>
      </CardHeader>
      <CardFooter className="justify-end border-destructive/30 bg-destructive/5">
        <Button variant="destructive" onClick={() => setOpen(true)}>
          {t("danger.delete")}
        </Button>
      </CardFooter>
      {open ? <DeleteTenantDialog tenant={tenant} onClose={() => setOpen(false)} /> : null}
    </Card>
  );
}

type DeleteTenantDialogProps = TenantDangerCardProps & { onClose: () => void };

function DeleteTenantDialog({ tenant, onClose }: DeleteTenantDialogProps) {
  const { t } = useTranslation(["settings", "common"]);
  const queryClient = useQueryClient();
  const router = useRouter();
  const schema = deleteTenantSchema(tenant.slug);
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    mode: "all",
    defaultValues: { confirm_slug: "", reason: "" },
  });
  const reasonInvalid = Boolean(
    (form.formState.touchedFields.reason || form.formState.dirtyFields.reason) &&
    form.formState.errors.reason,
  );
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
    dirty: form.formState.isDirty,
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
        <form onSubmit={form.handleSubmit((values) => remove.mutate(values))}>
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
                {...form.register("reason")}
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
              <Input id="delete-slug" autoComplete="off" {...form.register("confirm_slug")} />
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
                disabled={!form.formState.isValid || remove.isPending}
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
