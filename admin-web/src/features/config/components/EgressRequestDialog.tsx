import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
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
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { configKeys } from "~/features/config/api";
import { classifyTarget, parsePorts } from "~/features/config/egress";
import { useApiMutation } from "~/hooks/useApiMutation";

/** 项目管理员申请租户白名单之外的放行（需求文档 §8.6.7）：理由必填，可以是临时规则。审批前不生效。 */
export function EgressRequestDialog({
  tenant,
  projectId,
  onClose,
}: {
  tenant: string;
  projectId: string;
  onClose: () => void;
}) {
  const { t } = useTranslation(["config", "common"]);
  const [target, setTarget] = useState("");
  const [portsText, setPortsText] = useState("");
  const [expires, setExpires] = useState("");
  const [reason, setReason] = useState("");
  const [error, setError] = useState<unknown>(null);
  const kind = classifyTarget(target);
  const ports = parsePorts(portsText);
  const valid = kind !== null && ports !== null && reason.trim() !== "";
  const submit = useApiMutation({
    mutationFn: () =>
      api.egress.createRuleRequest({
        body: {
          project_id: projectId,
          domain: kind === "domain" ? target.trim() : undefined,
          cidr: kind === "cidr" ? target.trim() : undefined,
          ports: ports && ports.length > 0 ? ports : undefined,
          expires_at: expires ? new Date(expires).toISOString() : undefined,
          reason: reason.trim(),
        },
      }),
    invalidate: [configKeys.egress(tenant)],
    success: t("config:egress.requested"),
    onSuccess: onClose,
  });
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("config:egress.request")}</DialogTitle>
          <DialogDescription>{t("config:egress.requestHelp")}</DialogDescription>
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
            </Field>
            <Field>
              <FieldLabel htmlFor="request-expires">{t("config:egress.fields.expires")}</FieldLabel>
              <Input
                id="request-expires"
                type="datetime-local"
                value={expires}
                onChange={(e) => setExpires(e.target.value)}
              />
            </Field>
          </div>
          <Field>
            <FieldLabel htmlFor="request-reason">{t("config:egress.fields.reason")}</FieldLabel>
            <Textarea
              id="request-reason"
              rows={3}
              value={reason}
              onChange={(e) => setReason(e.target.value)}
            />
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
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
    </Dialog>
  );
}
