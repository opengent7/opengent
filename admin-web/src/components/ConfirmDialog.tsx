import { CheckIcon, CopyIcon } from "~/components/icons";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";
import { createPortal } from "react-dom";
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
import { useModalSurface } from "~/components/ui/modal-surface";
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
  inline?: boolean;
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
  inline = false,
  onConfirm,
}: ConfirmDialogProps) {
  const { t } = useTranslation();
  const inputId = useId();
  const titleId = useId();
  const descId = useId();
  const surface = useModalSurface();
  const useInline = inline && Boolean(surface);
  const inlineHost = surface?.host ?? null;
  const registerOverlay = surface?.registerOverlay;
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const [copied, setCopied] = useState(false);
  const [prevOpen, setPrevOpen] = useState(open);
  const copiedTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const busyRef = useRef(busy);
  const onOpenChangeRef = useRef(onOpenChange);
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
    busyRef.current = busy;
    onOpenChangeRef.current = onOpenChange;
  }, [busy, onOpenChange]);

  useEffect(() => {
    return () => {
      if (copiedTimer.current) clearTimeout(copiedTimer.current);
    };
  }, []);

  useEffect(() => {
    if (!useInline || !open || !inlineHost || !registerOverlay) return;
    return registerOverlay(() => {
      if (busyRef.current) return;
      setTyped("");
      setCopied(false);
      onOpenChangeRef.current(false);
    });
  }, [useInline, open, inlineHost, registerOverlay]);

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
    } catch {}
  };

  const typeConfirmField =
    typeToConfirm !== undefined ? (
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
    ) : null;

  if (useInline) {
    if (!open || !inlineHost) return null;
    return createPortal(
      <div
        role="region"
        aria-labelledby={titleId}
        aria-describedby={descId}
        className="flex w-full max-w-sm flex-col gap-4 rounded-xl bg-card p-5 text-sm text-card-foreground shadow-lg ring-1 ring-border"
      >
        <div className="flex flex-col gap-1.5">
          <h3 id={titleId} className="text-sm font-medium text-foreground">
            {title}
          </h3>
          <div id={descId} className="text-xs text-muted-foreground">
            {description}
          </div>
        </div>
        {children}
        {error}
        {typeConfirmField}
        <div className="flex flex-col-reverse gap-2 sm:flex-row sm:justify-end">
          <Button
            type="button"
            variant="outline"
            data-slot="inline-overlay-initial-focus"
            disabled={busy}
            onClick={() => change(false)}
          >
            {t("actions.cancel")}
          </Button>
          <Button
            type="button"
            variant={destructive ? "destructive" : "default"}
            disabled={blocked || busy}
            onClick={() => void confirm()}
          >
            {busy ? <Spinner data-icon="inline-start" /> : null}
            {confirmLabel}
          </Button>
        </div>
      </div>,
      inlineHost,
    );
  }

  return (
    <AlertDialog open={open} onOpenChange={change}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{title}</AlertDialogTitle>
          <AlertDialogDescription>{description}</AlertDialogDescription>
        </AlertDialogHeader>
        {children}
        {error}
        {typeConfirmField}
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
