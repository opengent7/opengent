import { CheckIcon, CopyIcon, TriangleAlertIcon } from "lucide-react";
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
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import type { ModelGatewayEndpoints } from "~/features/model-keys/api";

type ModelKeyOnceDialogProps = {
  token: string;
  endpoints?: ModelGatewayEndpoints;
  onClose: () => void;
};

type CopyFieldProps = { label: string; value: string; help?: string; secret?: boolean };

function CopyField({ label, value, help, secret = false }: CopyFieldProps) {
  const { t } = useTranslation(["modelKeys", "common"]);
  const id = useId();
  const [copied, setCopied] = useState(false);
  const [failed, setFailed] = useState(false);
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <InputGroup>
        <InputGroupInput
          id={id}
          value={value}
          readOnly
          autoComplete="off"
          spellCheck={false}
          className="font-mono"
          data-secret={secret || undefined}
          onFocus={(event) => event.currentTarget.select()}
        />
        <InputGroupAddon align="inline-end">
          <InputGroupButton
            aria-label={`${t(copied ? "common:actions.copied" : "common:actions.copy")} ${label}`}
            onClick={async () => {
              try {
                await navigator.clipboard.writeText(value);
                setCopied(true);
                setFailed(false);
              } catch {
                setFailed(true);
              }
            }}
          >
            {copied ? <CheckIcon /> : <CopyIcon />}
            {t(copied ? "common:actions.copied" : "common:actions.copy")}
          </InputGroupButton>
        </InputGroupAddon>
      </InputGroup>
      {help ? <FieldDescription>{help}</FieldDescription> : null}
      {failed ? (
        <Alert variant="destructive">
          <TriangleAlertIcon />
          <AlertDescription>{t("modelKeys:once.copyFailed")}</AlertDescription>
        </Alert>
      ) : null}
    </Field>
  );
}

/** 只显示一次的模型 API Key 与推理入口地址；关闭后调用方丢弃令牌（不进入 Query 缓存）。 */
export function ModelKeyOnceDialog({ token, endpoints, onClose }: ModelKeyOnceDialogProps) {
  const { t } = useTranslation(["modelKeys", "common"]);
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
      <DialogContent className="sm:max-w-xl" showCloseButton={false}>
        <DialogHeader>
          <DialogTitle>{t("modelKeys:once.title")}</DialogTitle>
          <DialogDescription>{t("modelKeys:once.warning")}</DialogDescription>
        </DialogHeader>
        <CopyField label={t("modelKeys:fields.token")} value={token} secret />
        {endpoints ? (
          <>
            <CopyField
              label={t("modelKeys:endpoints.anthropic")}
              value={endpoints.anthropic}
              help={t("modelKeys:endpoints.anthropicHelp")}
            />
            <CopyField
              label={t("modelKeys:endpoints.responses")}
              value={endpoints.responses}
              help={t("modelKeys:endpoints.responsesHelp")}
            />
            <CopyField
              label={t("modelKeys:endpoints.chat")}
              value={endpoints.chat}
              help={t("modelKeys:endpoints.chatHelp")}
            />
            {endpoints.gemini ? (
              <CopyField
                label={t("modelKeys:endpoints.gemini")}
                value={endpoints.gemini}
                help={t("modelKeys:endpoints.geminiHelp")}
              />
            ) : null}
          </>
        ) : null}
        <DialogFooter>
          <Button onClick={close}>{t("common:actions.done")}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
