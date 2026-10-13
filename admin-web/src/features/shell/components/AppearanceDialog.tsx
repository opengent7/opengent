import { useTranslation } from "react-i18next";

import { AppearanceSettings } from "~/components/appearance/AppearanceSettings";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { useShellStore } from "~/features/shell/store";

export function AppearanceDialog() {
  const { t } = useTranslation();
  const open = useShellStore((s) => s.appearanceOpen);
  const setOpen = useShellStore((s) => s.setAppearanceOpen);
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{t("appearance.title")}</DialogTitle>
          <DialogDescription>{t("appearance.description")}</DialogDescription>
        </DialogHeader>
        <AppearanceSettings />
      </DialogContent>
    </Dialog>
  );
}
