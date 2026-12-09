import { useState } from "react";
import { useTranslation } from "react-i18next";

type UseDirtyGuardOptions = {
  /** 表单是否存在未保存的修改。 */
  dirty: boolean;
  /** 真正关闭（卸载 / 隐藏）表单的回调。保存成功路径应直接调用它，绕过守卫。 */
  onClose: () => void;
  /** 为 true 时（如保存进行中）忽略所有关闭请求。 */
  blocked?: boolean;
};

export type DirtyGuardConfirmProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description: string;
  confirmLabel: string;
  destructive: true;
  onConfirm: () => Promise<void>;
};

/**
 * 未保存草稿保护：取消 / X / ESC / 遮罩关闭走 `requestClose`，
 * 有未保存修改时先弹出「放弃修改」确认。
 *
 * `confirmProps` 交给 `<ConfirmDialog>`，并把它渲染在 `<Sheet>` / `<Dialog>` 的 Root 内部、
 * 与 `SheetContent` / `DialogContent` 同级，这样 Base UI 将其视为嵌套弹窗，
 * 确认框上的 ESC / 外部点击只关闭确认框，不会连带关闭外层。
 */
export function useDirtyGuard({ dirty, onClose, blocked = false }: UseDirtyGuardOptions) {
  const { t } = useTranslation();
  const [confirmOpen, setConfirmOpen] = useState(false);

  const requestClose = () => {
    if (blocked) return;
    if (dirty) {
      setConfirmOpen(true);
      return;
    }
    onClose();
  };

  /** 直接用作 `<Sheet onOpenChange>` / `<Dialog onOpenChange>`。 */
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
    onConfirm: async () => {
      setConfirmOpen(false);
      onClose();
    },
  };

  return { requestClose, onOpenChange, confirmProps };
}
