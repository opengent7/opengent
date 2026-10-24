import { type ReactNode, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "~/components/ui/alert-dialog";
import { Button } from "~/components/ui/button";
import { Field, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";

type ConfirmDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description: ReactNode;
  /** Inline feedback outside the description's paragraph, for retryable failures. */
  error?: ReactNode;
  /** 确认前的附加选项（放在描述之后）。 */
  children?: ReactNode;
  confirmLabel: string;
  /** 破坏性操作用 destructive。 */
  destructive?: boolean;
  /** 高危操作要求输入资源名（需求文档 §10.3）。 */
  typeToConfirm?: string;
  onConfirm: () => Promise<unknown>;
};

/** 二次确认对话框：确认后执行 onConfirm，执行期间按钮禁用；失败时保持打开（错误由调用方提示）。 */
export function ConfirmDialog({
  open,
  onOpenChange,
  title,
  description,
  error,
  children,
  confirmLabel,
  destructive,
  typeToConfirm,
  onConfirm,
}: ConfirmDialogProps) {
  const { t } = useTranslation();
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const blocked = typeToConfirm !== undefined && typed !== typeToConfirm;

  const change = (next: boolean) => {
    if (!next) setTyped("");
    onOpenChange(next);
  };
  const confirm = async () => {
    setBusy(true);
    try {
      await onConfirm();
      change(false);
    } catch {
      // 调用方负责提示错误；对话框保持打开以便重试。
    } finally {
      setBusy(false);
    }
  };

  return (
    <AlertDialog open={open} onOpenChange={change}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{title}</AlertDialogTitle>
          <AlertDialogDescription>{description}</AlertDialogDescription>
        </AlertDialogHeader>
        {children}
        {error}
        {typeToConfirm !== undefined ? (
          <Field>
            <FieldLabel htmlFor="confirm-input">
              {t("confirm.typeToConfirm", { name: typeToConfirm })}
            </FieldLabel>
            <Input
              id="confirm-input"
              autoComplete="off"
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
            />
          </Field>
        ) : null}
        <AlertDialogFooter>
          <AlertDialogCancel>{t("actions.cancel")}</AlertDialogCancel>
          <Button
            variant={destructive ? "destructive" : "default"}
            disabled={blocked || busy}
            onClick={() => void confirm()}
          >
            {busy ? <Spinner data-icon="inline-start" /> : null}
            {confirmLabel}
          </Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
