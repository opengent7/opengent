import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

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
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { meKeys } from "~/features/auth/api";
import { getSessionEpoch } from "~/features/auth/session";
import { useMe } from "~/features/shell/context";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type ProfileDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

export function ProfileDialog({ open, onOpenChange }: ProfileDialogProps) {
  const { t } = useTranslation(["shell", "common"]);
  const me = useMe();
  const queryClient = useQueryClient();
  const initialName = me.user.name ?? "";
  const [name, setName] = useState(initialName);
  const trimmed = name.trim();
  const nameValid = trimmed.length >= 1 && trimmed.length <= 100;
  const dirty = trimmed !== initialName.trim();

  const save = useApiMutation({
    mutationFn: async () => {
      const epoch = getSessionEpoch();
      const next = await api.me.update({ body: { name: trimmed } });
      return { next, epoch };
    },
    success: t("shell:profile.saved"),
    onSuccess: ({ next, epoch }) => {
      if (getSessionEpoch() !== epoch || next.user.id !== me.user.id) return;
      queryClient.setQueryData(meKeys.me(), next);
      onOpenChange(false);
    },
    toastError: false,
  });

  const guard = useDirtyGuard({
    dirty,
    blocked: save.isPending,
    onClose: () => {
      save.reset();
      onOpenChange(false);
    },
  });

  return (
    <Dialog open={open} onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("shell:profile.title")}</DialogTitle>
          <DialogDescription>{t("shell:profile.description")}</DialogDescription>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(e) => {
            e.preventDefault();
            if (dirty && nameValid && !save.isPending) save.mutate();
          }}
        >
          {save.error ? <ErrorAlert error={save.error} /> : null}
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="profile-email">{t("shell:profile.email")}</FieldLabel>
              <Input id="profile-email" value={me.user.email} disabled />
            </Field>
            <Field data-invalid={!nameValid}>
              <FieldLabel htmlFor="profile-name">{t("shell:profile.name")}</FieldLabel>
              <Input
                id="profile-name"
                value={name}
                maxLength={100}
                autoFocus
                aria-invalid={!nameValid}
                onChange={(e) => setName(e.target.value)}
              />
              {!nameValid ? <FieldError>{t("shell:profile.nameInvalid")}</FieldError> : null}
            </Field>
          </FieldGroup>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              disabled={save.isPending}
              onClick={guard.requestClose}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={!dirty || !nameValid || save.isPending}>
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
