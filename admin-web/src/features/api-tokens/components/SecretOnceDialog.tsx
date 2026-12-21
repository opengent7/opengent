import { CheckIcon, CopyIcon, TriangleAlertIcon } from "~/components/icons";
import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldLabel } from "~/components/ui/field";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";

type SecretOnceDialogProps = { value: string; onClose: () => void };

export function SecretOnceDialog({ value, onClose }: SecretOnceDialogProps) {
  const { t } = useTranslation(["apiTokens", "common"]);
  const id = useId();
  const [copied, setCopied] = useState(false);
  const [copyFailed, setCopyFailed] = useState(false);
  const [dismissed, setDismissed] = useState(false);
  const close = () => {
    setDismissed(true);
    onClose();
  };
  if (dismissed) return null;

  return (
    <Dialog
      open
      disablePointerDismissal
      onOpenChange={(open, details) => {
        if (!open && details.reason !== "outside-press") close();
      }}
    >
      <DialogContent className="sm:max-w-lg" showCloseButton={false}>
        <DialogHeader>
          <DialogTitle>{t("apiTokens:once.title")}</DialogTitle>
          <DialogDescription>{t("apiTokens:once.warning")}</DialogDescription>
        </DialogHeader>
        <Field>
          <FieldLabel htmlFor={id}>{t("apiTokens:fields.token")}</FieldLabel>
          <InputGroup>
            <InputGroupInput
              id={id}
              value={value}
              readOnly
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
              onFocus={(event) => event.currentTarget.select()}
            />
            <InputGroupAddon align="inline-end">
              <InputGroupButton
                aria-label={t(copied ? "common:actions.copied" : "common:actions.copy")}
                onClick={async () => {
                  try {
                    await navigator.clipboard.writeText(value);
                    setCopied(true);
                    setCopyFailed(false);
                  } catch {
                    setCopyFailed(true);
                  }
                }}
              >
                {copied ? <CheckIcon /> : <CopyIcon />}
                {t(copied ? "common:actions.copied" : "common:actions.copy")}
              </InputGroupButton>
            </InputGroupAddon>
          </InputGroup>
        </Field>
        {copyFailed ? (
          <Alert variant="destructive">
            <TriangleAlertIcon />
            <AlertDescription>{t("apiTokens:once.copyFailed")}</AlertDescription>
          </Alert>
        ) : null}
        <DialogFooter>
          <Button onClick={close}>{t("common:actions.done")}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
