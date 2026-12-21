import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { InfoIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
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
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { configKeys } from "~/features/config/api";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Secret = components["schemas"]["Secret"];
type SecretType = Secret["type"];

const NAME = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/;
const ENV = /^[A-Z_][A-Z0-9_]{0,127}$/;
const MAX_VALUE_BYTES = 64 * 1024;
const MAX_DESCRIPTION = 500;

type SecretDialogProps = {
  tenant: string;
  scope: "tenant" | "project";
  projectId?: string;
  initial: Secret | null;
  onClose: () => void;
};

export function SecretDialog({ tenant, scope, projectId, initial, onClose }: SecretDialogProps) {
  const { t } = useTranslation(["config", "common"]);
  const tenantDetail = useQuery({
    ...tenantQuery(tenant),
    enabled: scope === "tenant" && !initial,
  });
  const gatewayEnabled = tenantDetail.data?.security_policy.instance_model_gateway ?? true;
  const [type, setType] = useState<SecretType>(initial?.type ?? "env");
  const [name, setName] = useState(initial?.name ?? "");
  const [envName, setEnvName] = useState(initial?.env_name ?? "");
  const [fileName, setFileName] = useState(initial?.file_name ?? "");
  const [value, setValue] = useState("");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [projects, setProjects] = useState<string[]>(initial?.allowed_project_ids ?? []);
  const [scopeValid, setScopeValid] = useState(true);
  const [error, setError] = useState<unknown>(null);

  const errors = {
    name: !NAME.test(name) ? t("config:secrets.validation.name") : null,
    env: type === "env" && !ENV.test(envName) ? t("config:secrets.validation.env") : null,
    file:
      type === "file" && fileName !== "" && !NAME.test(fileName)
        ? t("config:secrets.validation.name")
        : null,
    value:
      !initial && value === ""
        ? t("config:validation.required")
        : new TextEncoder().encode(value).length > MAX_VALUE_BYTES
          ? t("config:secrets.validation.valueTooLarge")
          : null,
  };
  const valid =
    !errors.name &&
    !errors.env &&
    !errors.file &&
    !errors.value &&
    description.length <= MAX_DESCRIPTION &&
    (scope !== "tenant" || scopeValid);
  const save = useApiMutation({
    mutationFn: () => {
      const common = {
        name,
        description,
        env_name: type === "env" ? envName : undefined,
        file_name: type === "file" ? fileName || undefined : undefined,
        allowed_project_ids: scope === "tenant" ? projects : undefined,
      };
      const headers = { "X-OpenGent-Tenant": tenant };
      return initial
        ? api.secrets.update({
            path: { secret: initial.id },
            headers,
            body: { ...common, value: value || undefined },
          })
        : api.secrets.create({
            headers,
            body: { ...common, scope, project_id: projectId, type, value },
          });
    },
    invalidate: [configKeys.secrets(tenant), configKeys.providers(tenant)],
    success: initial
      ? value
        ? t("config:secrets.rotated")
        : t("config:secrets.updated")
      : t("config:secrets.created"),
    onSuccess: onClose,
    toastError: false,
  });

  const allowLegacyApiKey = Boolean(initial?.type === "api_key") || !gatewayEnabled;
  const types: SecretType[] =
    scope === "tenant" && allowLegacyApiKey ? ["env", "file", "api_key"] : ["env", "file"];
  const dirty =
    type !== (initial?.type ?? "env") ||
    name !== (initial?.name ?? "") ||
    envName !== (initial?.env_name ?? "") ||
    fileName !== (initial?.file_name ?? "") ||
    value !== "" ||
    description !== (initial?.description ?? "") ||
    JSON.stringify(projects) !== JSON.stringify(initial?.allowed_project_ids ?? []);
  const guard = useDirtyGuard({ dirty, blocked: save.isPending, onClose });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {initial
              ? t("config:secrets.edit", { name: initial.name })
              : t("config:secrets.create")}
          </DialogTitle>
        </DialogHeader>
        <div className="max-h-[65vh] overflow-y-auto">
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            <Field>
              <FieldLabel>{t("config:secrets.fields.type")}</FieldLabel>
              <ToggleGroup
                variant="outline"
                size="sm"
                aria-label={t("config:secrets.fields.type")}
                disabled={Boolean(initial)}
                value={[type]}
                onValueChange={(v) => v[0] && setType(v[0] as SecretType)}
              >
                {types.map((x) => (
                  <ToggleGroupItem key={x} value={x}>
                    {t(`config:secrets.types.${x}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              <FieldDescription>{t(`config:secrets.typeHelp.${type}`)}</FieldDescription>
            </Field>
            {type === "env" || type === "file" ? (
              <Alert data-testid="secret-direct-injection-warning">
                <InfoIcon />
                <AlertTitle>{t("config:secrets.directInjectionRiskTitle")}</AlertTitle>
                <AlertDescription>{t("config:secrets.directInjectionRisk")}</AlertDescription>
              </Alert>
            ) : null}
            <Field data-invalid={Boolean(errors.name && name)}>
              <FieldLabel htmlFor="secret-name">{t("config:secrets.fields.name")}</FieldLabel>
              <Input id="secret-name" value={name} onChange={(e) => setName(e.target.value)} />
              {errors.name && name ? <FieldError>{errors.name}</FieldError> : null}
            </Field>
            {type === "env" ? (
              <Field data-invalid={Boolean(errors.env && envName)}>
                <FieldLabel htmlFor="secret-env">{t("config:secrets.fields.envName")}</FieldLabel>
                <Input
                  id="secret-env"
                  className="font-mono"
                  placeholder="GH_TOKEN"
                  value={envName}
                  onChange={(e) => setEnvName(e.target.value)}
                />
                {errors.env && envName ? <FieldError>{errors.env}</FieldError> : null}
              </Field>
            ) : null}
            {type === "file" ? (
              <Field data-invalid={Boolean(errors.file)}>
                <FieldLabel htmlFor="secret-file">{t("config:secrets.fields.fileName")}</FieldLabel>
                <Input
                  id="secret-file"
                  className="font-mono"
                  placeholder={name}
                  value={fileName}
                  onChange={(e) => setFileName(e.target.value)}
                />
                <FieldDescription>
                  {t("config:secrets.fileHelp", { name: fileName || name || "…" })}
                </FieldDescription>
                {errors.file ? <FieldError>{errors.file}</FieldError> : null}
              </Field>
            ) : null}
            <Field data-invalid={Boolean(errors.value && value)}>
              <FieldLabel htmlFor="secret-value">
                {initial ? t("config:secrets.fields.newValue") : t("config:secrets.fields.value")}
              </FieldLabel>
              <Textarea
                id="secret-value"
                rows={3}
                autoComplete="off"
                spellCheck={false}
                className="font-mono"
                placeholder={
                  initial ? t("config:secrets.keepValue", { last4: initial.last4 }) : undefined
                }
                value={value}
                onChange={(e) => setValue(e.target.value)}
              />
              {errors.value && value ? <FieldError>{errors.value}</FieldError> : null}
            </Field>
            <Field>
              <FieldLabel htmlFor="secret-description">
                {t("config:secrets.fields.description")}
              </FieldLabel>
              <Input
                id="secret-description"
                maxLength={MAX_DESCRIPTION}
                value={description}
                onChange={(e) => setDescription(e.target.value)}
              />
            </Field>
            {scope === "tenant" ? (
              <Field>
                <FieldLabel>{t("config:secrets.fields.projects")}</FieldLabel>
                <ProjectScopePicker
                  tenant={tenant}
                  idPrefix="secret-project"
                  label={t("config:secrets.fields.projects")}
                  value={projects}
                  onChange={setProjects}
                  onValidChange={setScopeValid}
                />
              </Field>
            ) : null}
          </FieldGroup>
        </div>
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
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
