import { CheckIcon, CopyIcon } from "lucide-react";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";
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

function normalizeConfirmText(value: string): string {
  return value
    .replace(/[\u200B-\u200D\uFEFF]/g, "")
    .replace(/\s+/g, " ")
    .trim();
}

type ConfirmDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description: ReactNode;
  error?: ReactNode;
  children?: ReactNode;
  confirmLabel: string;
  confirmDisabled?: boolean;
  destructive?: boolean;
  typeToConfirm?: string;
  onConfirm: () => Promise<unknown>;
};

export function ConfirmDialog({
  open,
  onOpenChange,
  title,
  description,
  error,
  children,
  confirmLabel,
  confirmDisabled,
  destructive,
  typeToConfirm,
  onConfirm,
}: ConfirmDialogProps) {
  const { t } = useTranslation();
  const inputId = useId();
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const [copied, setCopied] = useState(false);
  const [prevOpen, setPrevOpen] = useState(open);
  const copiedTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const expected = typeToConfirm !== undefined ? normalizeConfirmText(typeToConfirm) : undefined;
  const blocked =
    Boolean(confirmDisabled) ||
    (expected !== undefined && normalizeConfirmText(typed) !== expected);

  if (open !== prevOpen) {
    setPrevOpen(open);
    if (!open) {
      setTyped("");
      setCopied(false);
    }
  }

  useEffect(() => {
    return () => {
      if (copiedTimer.current) clearTimeout(copiedTimer.current);
    };
  }, []);

  const change = (next: boolean) => {
    if (!next && busy) return;
    if (!next) {
      setTyped("");
      setCopied(false);
    }
    onOpenChange(next);
  };
  const confirm = async () => {
    if (blocked || busy) return;
    setBusy(true);
    try {
      await onConfirm();
      setTyped("");
      setCopied(false);
      onOpenChange(false);
    } catch {
      // 调用方负责通过 toast（useApiMutation）或显式 error prop 提示错误，避免重复提示；弹窗保持打开以便重试。
    } finally {
      setBusy(false);
    }
  };
  const copyTarget = async () => {
    if (!typeToConfirm) return;
    try {
      await navigator.clipboard.writeText(typeToConfirm);
      setCopied(true);
      if (copiedTimer.current) clearTimeout(copiedTimer.current);
      copiedTimer.current = setTimeout(() => setCopied(false), 1500);
    } catch {
      // 剪贴板不可用时忽略，用户仍可手动输入。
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
            <div className="flex items-center justify-between gap-2">
              <FieldLabel htmlFor={inputId}>
                {t("confirm.typeToConfirm", { name: typeToConfirm })}
              </FieldLabel>
              <Button
                type="button"
                variant="ghost"
                size="xs"
                className="shrink-0 text-muted-foreground"
                onClick={() => void copyTarget()}
              >
                {copied ? <CheckIcon className="size-3" /> : <CopyIcon className="size-3" />}
                {copied ? t("actions.copied") : t("actions.copy")}
              </Button>
            </div>
            <Input
              id={inputId}
              autoComplete="off"
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter" && !blocked && !busy) {
                  e.preventDefault();
                  void confirm();
                }
              }}
            />
          </Field>
        ) : null}
        <AlertDialogFooter>
          <AlertDialogCancel disabled={busy}>{t("actions.cancel")}</AlertDialogCancel>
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
