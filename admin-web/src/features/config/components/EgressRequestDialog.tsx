import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { configKeys } from "~/features/config/api";
import { classifyTarget, parsePorts } from "~/features/config/egress";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type EgressRequestDialogProps = {
  tenant: string;
  projectId: string;
  initialTarget?: string;
  initialPorts?: string;
  onClose: () => void;
};

export function EgressRequestDialog({
  tenant,
  projectId,
  initialTarget,
  initialPorts,
  onClose,
}: EgressRequestDialogProps) {
  const { t } = useTranslation(["config", "common"]);
  const [target, setTarget] = useState(initialTarget ?? "");
  const [portsText, setPortsText] = useState(initialPorts ?? "");
  const [expires, setExpires] = useState("");
  const [reason, setReason] = useState("");
  const [error, setError] = useState<unknown>(null);
  const { timeZone, localDateTimeToRFC3339 } = useTimeZoneFormats();
  const kind = classifyTarget(target);
  const ports = parsePorts(portsText);
  const expiresAt = localDateTimeToRFC3339(expires);
  const invalidExpires = expires !== "" && expiresAt === undefined;
  const valid = kind !== null && ports !== null && reason.trim() !== "" && !invalidExpires;
  const submit = useApiMutation({
    mutationFn: () =>
      api.egress.createRuleRequest({
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          project_id: projectId,
          domain: kind === "domain" ? target.trim() : undefined,
          cidr: kind === "cidr" ? target.trim() : undefined,
          ports: ports && ports.length > 0 ? ports : undefined,
          expires_at: expiresAt,
          reason: reason.trim(),
        },
      }),
    invalidate: [configKeys.egress(tenant)],
    success: t("config:egress.requested"),
    onSuccess: onClose,
    toastError: false,
  });
  const dirty =
    target !== (initialTarget ?? "") ||
    portsText !== (initialPorts ?? "") ||
    expires !== "" ||
    reason !== "";
  const guard = useDirtyGuard({ dirty, blocked: submit.isPending, onClose });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("config:egress.request")}</DialogTitle>
        </DialogHeader>
        <FieldGroup>
          {error ? <ErrorAlert error={error} /> : null}
          <Field data-invalid={target !== "" && kind === null}>
            <FieldLabel htmlFor="request-target">{t("config:egress.fields.target")}</FieldLabel>
            <Input
              id="request-target"
              className="font-mono"
              value={target}
              onChange={(e) => setTarget(e.target.value)}
            />
            <FieldDescription>{t("config:egress.targetHelp")}</FieldDescription>
            {target !== "" && kind === null ? (
              <FieldError>{t("config:egress.invalidTarget")}</FieldError>
            ) : null}
          </Field>
          <div className="grid grid-cols-2 gap-3">
            <Field data-invalid={ports === null}>
              <FieldLabel htmlFor="request-ports">{t("config:egress.fields.ports")}</FieldLabel>
              <Input
                id="request-ports"
                placeholder="80, 443"
                value={portsText}
                onChange={(e) => setPortsText(e.target.value)}
              />
              {ports === null ? <FieldError>{t("config:egress.invalidPorts")}</FieldError> : null}
            </Field>
            <Field data-invalid={invalidExpires}>
              <FieldLabel htmlFor="request-expires">{t("config:egress.fields.expires")}</FieldLabel>
              <Input
                id="request-expires"
                type="datetime-local"
                value={expires}
                onChange={(e) => setExpires(e.target.value)}
              />
              <FieldDescription>
                {t("config:egress.expiresTimeZoneHelp", { timeZone })}
              </FieldDescription>
              {invalidExpires ? (
                <FieldError>{t("config:egress.invalidDateTime")}</FieldError>
              ) : null}
            </Field>
          </div>
          <Field>
            <FieldLabel htmlFor="request-reason">{t("config:egress.fields.reason")}</FieldLabel>
            <Textarea
              id="request-reason"
              rows={3}
              maxLength={1000}
              value={reason}
              onChange={(e) => setReason(e.target.value)}
            />
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={submit.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!valid || submit.isPending}
            onClick={() => {
              setError(null);
              submit.mutate(undefined, { onError: setError });
            }}
          >
            {submit.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("config:egress.submitRequest")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
