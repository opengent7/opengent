import { useState } from "react";
import { useTranslation } from "react-i18next";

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
import { Spinner } from "~/components/ui/spinner";
import { QuotaLimitsForm, quotaValid } from "~/features/config/components/QuotaLimitsForm";
import type { QuotaKey, QuotaLimits } from "~/features/config/quota";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type LimitsDialogProps = {
  title: string;
  description?: string;
  initial: QuotaLimits;
  placeholders?: QuotaLimits;
  save: (value: QuotaLimits) => Promise<unknown>;
  invalidate: readonly unknown[];
  onClose: () => void;
  keys?: QuotaKey[];
};

export function LimitsDialog({
  title,
  description,
  initial,
  placeholders,
  save,
  invalidate,
  onClose,
  keys,
}: LimitsDialogProps) {
  const { t } = useTranslation(["config", "common"]);
  const [value, setValue] = useState<QuotaLimits>(initial);
  const m = useApiMutation({
    mutationFn: save,
    invalidate: [invalidate],
    success: t("config:quotas.saved"),
    onSuccess: onClose,
    toastError: false,
  });
  const dirty = JSON.stringify(value) !== JSON.stringify(initial);
  const guard = useDirtyGuard({ dirty, blocked: m.isPending, onClose });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          {description ? <DialogDescription>{description}</DialogDescription> : null}
        </DialogHeader>
        {m.error ? <ErrorAlert error={m.error} /> : null}
        <QuotaLimitsForm
          idPrefix="quota-edit"
          value={value}
          onChange={setValue}
          placeholders={placeholders}
          keys={keys}
        />
        <DialogFooter>
          <Button variant="outline" disabled={m.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!dirty || !quotaValid(value, keys) || m.isPending}
            onClick={() => m.mutate(value)}
          >
            {m.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
