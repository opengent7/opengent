import type { components } from "@opengent/sdk";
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
import { Field, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { canRenameInstanceState } from "~/features/instances/actions";
import { instanceSummaryFilters } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Instance = components["schemas"]["Instance"];

type RenameInstanceDialogProps = {
  tenant: string;
  instance: Instance;
  onClose: () => void;
};

export function RenameInstanceDialog({ tenant, instance, onClose }: RenameInstanceDialogProps) {
  const { t } = useTranslation(["instances", "common"]);
  const [name, setName] = useState(instance.name);
  const trimmed = name.trim();
  const renameAllowed = canRenameInstanceState(instance.state);
  const valid = trimmed.length >= 1 && trimmed.length <= 100;
  const dirty = trimmed !== instance.name;

  const save = useApiMutation({
    mutationFn: () =>
      api.instances.update({
        path: { instance: instance.id },
        headers: { "X-OpenGent-Tenant": tenant },
        body: { name: trimmed },
      }),
    invalidateFilters: () => instanceSummaryFilters(tenant, instance.id),
    success: (next) => t("instances:actions.rename.done", { name: next.name }),
    toastError: false,
    onSuccess: onClose,
  });

  const guard = useDirtyGuard({ dirty, blocked: save.isPending, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("instances:actions.rename.title")}</DialogTitle>
          <DialogDescription>{t("instances:actions.rename.description")}</DialogDescription>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(e) => {
            e.preventDefault();
            if (renameAllowed && dirty && valid && !save.isPending) save.mutate();
          }}
        >
          {save.error ? <ErrorAlert error={save.error} /> : null}
          <Field data-invalid={!valid}>
            <FieldLabel htmlFor="rename-instance-name">
              {t("instances:actions.rename.nameLabel")}
            </FieldLabel>
            <Input
              id="rename-instance-name"
              value={name}
              maxLength={100}
              autoFocus
              aria-invalid={!valid}
              onChange={(e) => setName(e.target.value)}
            />
            {!valid ? <FieldError>{t("instances:actions.rename.nameInvalid")}</FieldError> : null}
          </Field>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              disabled={save.isPending}
              onClick={guard.requestClose}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={!renameAllowed || !dirty || !valid || save.isPending}>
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
