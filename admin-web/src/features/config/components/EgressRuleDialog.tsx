import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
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
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useCan } from "~/features/access/useCan";
import { configKeys } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { classifyTarget, looksPrivate, parsePorts } from "~/features/config/egress";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

const TENANT = "__tenant__";

type EgressRuleDialogProps = {
  tenant: string;
  projectId?: string;
  initialProjectId?: string;
  initialTarget?: string;
  initialPorts?: string;
  onClose: () => void;
};

export function EgressRuleDialog({
  tenant,
  projectId,
  initialProjectId,
  initialTarget,
  initialPorts,
  onClose,
}: EgressRuleDialogProps) {
  const { t } = useTranslation(["config", "common"]);
  const canManageTenantEgress = useCan("config.view");
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: !projectId,
  });
  const initialScope = projectId ?? initialProjectId ?? TENANT;
  const [scope, setScope] = useState(initialScope);
  const [target, setTarget] = useState(initialTarget ?? "");
  const [portsText, setPortsText] = useState(initialPorts ?? "");
  const [action, setAction] = useState<"allow" | "deny">("allow");
  const [expires, setExpires] = useState("");
  const [description, setDescription] = useState("");
  const [error, setError] = useState<unknown>(null);
  const { timeZone, localDateTimeToRFC3339 } = useTimeZoneFormats();
  const kind = classifyTarget(target);
  const ports = parsePorts(portsText);
  const expiresAt = localDateTimeToRFC3339(expires);
  const invalidExpires = expires !== "" && expiresAt === undefined;
  const valid = kind !== null && ports !== null && !invalidExpires;
  const save = useApiMutation({
    mutationFn: () =>
      api.egress.createRule({
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          project_id: scope === TENANT ? undefined : scope,
          domain: kind === "domain" ? target.trim() : undefined,
          cidr: kind === "cidr" ? target.trim() : undefined,
          ports: ports && ports.length > 0 ? ports : undefined,
          action,
          expires_at: expiresAt,
          description,
        },
      }),
    invalidate: [configKeys.egress(tenant)],
    success: t("config:egress.ruleCreated"),
    onSuccess: onClose,
    toastError: false,
  });
  const activeProjects = (projects.data ?? []).filter((p) => p.status === "active");
  const scopes = [
    { value: TENANT, label: t("config:egress.tenantScope") },
    ...activeProjects.map((p) => ({ value: p.id, label: p.name })),
    ...(initialScope !== TENANT && !activeProjects.some((p) => p.id === initialScope)
      ? [
          {
            value: initialScope,
            label: projects.data?.find((p) => p.id === initialScope)?.name ?? initialScope,
          },
        ]
      : []),
  ];
  const dirty =
    scope !== initialScope ||
    target !== (initialTarget ?? "") ||
    portsText !== (initialPorts ?? "") ||
    action !== "allow" ||
    expires !== "" ||
    description !== "";
  const guard = useDirtyGuard({ dirty, blocked: save.isPending, onClose });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("config:egress.addRule")}</DialogTitle>
        </DialogHeader>
        <FieldGroup>
          {error ? <ErrorAlert error={error} /> : null}
          {projectId ? null : (
            <Field>
              <FieldLabel>{t("config:egress.fields.scope")}</FieldLabel>
              <OptionSelect
                label={t("config:egress.fields.scope")}
                value={scope}
                options={scopes}
                onChange={setScope}
              />
            </Field>
          )}
          <Field>
            <FieldLabel>{t("config:egress.fields.action")}</FieldLabel>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("config:egress.fields.action")}
              value={[action]}
              onValueChange={(v) => v[0] && setAction(v[0] as "allow" | "deny")}
            >
              <ToggleGroupItem value="allow">{t("config:egress.actions.allow")}</ToggleGroupItem>
              <ToggleGroupItem value="deny">{t("config:egress.actions.deny")}</ToggleGroupItem>
            </ToggleGroup>
            {projectId && !canManageTenantEgress && action === "allow" ? (
              <FieldDescription>{t("config:egress.projectAllowHelp")}</FieldDescription>
            ) : null}
          </Field>
          <Field data-invalid={target !== "" && kind === null}>
            <FieldLabel htmlFor="egress-target">{t("config:egress.fields.target")}</FieldLabel>
            <Input
              id="egress-target"
              className="font-mono"
              placeholder="registry.npmjs.org"
              value={target}
              onChange={(e) => setTarget(e.target.value)}
            />
            <FieldDescription>{t("config:egress.targetHelp")}</FieldDescription>
            {target !== "" && kind === null ? (
              <FieldError>{t("config:egress.invalidTarget")}</FieldError>
            ) : null}
          </Field>
          {kind === "cidr" && action === "allow" && looksPrivate(target) ? (
            <Alert variant="destructive">
              <TriangleAlertIcon />
              <AlertDescription>{t("config:egress.privateWarning")}</AlertDescription>
            </Alert>
          ) : null}
          <div className="grid grid-cols-2 gap-3">
            <Field data-invalid={ports === null}>
              <FieldLabel htmlFor="egress-ports">{t("config:egress.fields.ports")}</FieldLabel>
              <Input
                id="egress-ports"
                placeholder="80, 443"
                value={portsText}
                onChange={(e) => setPortsText(e.target.value)}
              />
              {ports === null ? <FieldError>{t("config:egress.invalidPorts")}</FieldError> : null}
            </Field>
            <Field data-invalid={invalidExpires}>
              <FieldLabel htmlFor="egress-expires">{t("config:egress.fields.expires")}</FieldLabel>
              <Input
                id="egress-expires"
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
            <FieldLabel htmlFor="egress-description">
              {t("config:egress.fields.description")}
            </FieldLabel>
            <Input
              id="egress-description"
              maxLength={500}
              value={description}
              onChange={(e) => setDescription(e.target.value)}
            />
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!valid || save.isPending}
            onClick={() => {
              setError(null);
              save.mutate(undefined, { onError: setError });
            }}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.add")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
