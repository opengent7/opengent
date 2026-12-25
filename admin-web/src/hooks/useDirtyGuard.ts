import { useState } from "react";
import { useTranslation } from "react-i18next";

type UseDirtyGuardOptions = {
  dirty: boolean;
  onClose: () => void;
  blocked?: boolean;
};

export type DirtyGuardConfirmProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description: string;
  confirmLabel: string;
  destructive: true;
  inline: true;
  onConfirm: () => Promise<void>;
};

export function useDirtyGuard({ dirty, onClose, blocked = false }: UseDirtyGuardOptions) {
  const { t } = useTranslation();
  const [confirmOpen, setConfirmOpen] = useState(false);

  const requestClose = () => {
    if (blocked) return;
    if (confirmOpen) {
      setConfirmOpen(false);
      return;
    }
    if (dirty) {
      setConfirmOpen(true);
      return;
    }
    onClose();
  };

  const onOpenChange = (open: boolean) => {
    if (!open) requestClose();
  };

  const confirmProps: DirtyGuardConfirmProps = {
    open: confirmOpen,
    onOpenChange: setConfirmOpen,
    title: t("unsavedChanges.title"),
    description: t("unsavedChanges.description"),
    confirmLabel: t("unsavedChanges.discard"),
    destructive: true,
    inline: true,
    onConfirm: async () => {
      setConfirmOpen(false);
      onClose();
    },
  };

  return { requestClose, onOpenChange, confirmProps };
}
