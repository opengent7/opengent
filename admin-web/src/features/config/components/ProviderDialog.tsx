import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { PlusIcon, XIcon } from "~/components/icons";
import { maskSecretLast4 } from "~/lib/format";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FormDialogFooter } from "~/components/FormDialogFooter";
import { HelpTip } from "~/components/HelpTip";
import { Button } from "~/components/ui/button";
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "~/components/ui/dialog";
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useCan } from "~/features/access/useCan";
import { configKeys, secretsQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { legacyModelProviderDestinationChanged } from "~/features/model-gateway/providerDraft";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Provider = components["schemas"]["ModelProvider"];
type Model = components["schemas"]["ProviderModel"];
const TYPES = ["anthropic", "openai"] as const;
const MODES = ["substitute", "direct"] as const;

type ProviderDialogProps = {
  tenant: string;
  initial: Provider | null;
  usedTypes: string[];
  onClose: () => void;
};

export function ProviderDialog({ tenant, initial, usedTypes, onClose }: ProviderDialogProps) {
  const { t } = useTranslation(["config", "common"]);
  const canGateway = useCan("model_gateway.manage");
  const [type, setType] = useState<(typeof TYPES)[number]>(
    initial?.type ?? TYPES.find((x) => !usedTypes.includes(x)) ?? "anthropic",
  );
  const [name, setName] = useState(initial?.name ?? "");
  const [baseURL, setBaseURL] = useState(initial?.base_url ?? "");
  const [keySource, setKeySource] = useState<"inline" | "secret">("inline");
  const [apiKey, setApiKey] = useState("");
  const [secretId, setSecretId] = useState(initial?.secret_id ?? "");
  const secrets = useQuery({
    ...secretsQuery(tenant, { scope: "tenant" }),
    retry: false,
  });
  const apiKeySecrets = (secrets.data?.items ?? []).filter(
    (s) => s.scope === "tenant" && s.type === "api_key",
  );
  const [models, setModels] = useState<Model[]>(initial?.models ?? [{ slug: "", name: "" }]);
  const [projects, setProjects] = useState<string[]>(initial?.allowed_project_ids ?? []);
  const [scopeValid, setScopeValid] = useState(true);
  const [mode, setMode] = useState<(typeof MODES)[number]>(
    initial?.credential_mode ?? "substitute",
  );
  const [error, setError] = useState<unknown>(null);
  const cleaned = models
    .filter((m) => m.slug.trim() !== "")
    .map((m) => ({ slug: m.slug.trim(), name: m.name?.trim() || undefined }));
  const urlValid = baseURL === "" || /^https?:\/\/\S+$/.test(baseURL);
  const destinationChanged =
    initial !== null &&
    legacyModelProviderDestinationChanged(initial.type, initial.base_url ?? "", type, baseURL);
  const credentialValid =
    keySource === "secret"
      ? secretId !== "" && (!destinationChanged || secretId !== (initial?.secret_id ?? ""))
      : (!destinationChanged && initial !== null) || apiKey.trim() !== "";
  const valid =
    name.trim() !== "" && urlValid && cleaned.length > 0 && credentialValid && scopeValid;
  const save = useApiMutation({
    mutationFn: () => {
      const body = {
        name: name.trim(),
        base_url: initial ? baseURL : baseURL || undefined,
        models: cleaned,
        allowed_project_ids: projects,
        ...(keySource === "secret"
          ? { secret_id: secretId || undefined }
          : { api_key: apiKey.trim() || undefined }),
        credential_mode: mode,
      };
      return initial
        ? api.modelProviders.update({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { provider: initial.id },
            body: {
              ...body,
              type: type !== initial.type ? type : undefined,
            },
          })
        : api.modelProviders.create({
            headers: { "X-OpenGent-Tenant": tenant },
            body: { ...body, type },
          });
    },
    invalidate: [configKeys.providers(tenant), configKeys.secrets(tenant)],
    success: initial ? t("config:providers.updated") : t("config:providers.created"),
    onSuccess: onClose,
    toastError: false,
  });

  const initialType = initial?.type ?? TYPES.find((x) => !usedTypes.includes(x)) ?? "anthropic";
  const dirty =
    type !== initialType ||
    name !== (initial?.name ?? "") ||
    baseURL !== (initial?.base_url ?? "") ||
    (keySource === "inline" ? apiKey !== "" : secretId !== (initial?.secret_id ?? "")) ||
    mode !== (initial?.credential_mode ?? "substitute") ||
    JSON.stringify(models) !== JSON.stringify(initial?.models ?? [{ slug: "", name: "" }]) ||
    JSON.stringify(projects) !== JSON.stringify(initial?.allowed_project_ids ?? []);
  const guard = useDirtyGuard({ dirty, blocked: save.isPending, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {initial
              ? t("config:providers.edit", { name: initial.name })
              : t("config:providers.create")}
          </DialogTitle>
        </DialogHeader>
        <div className="max-h-[65vh] overflow-y-auto">
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            <Field>
              <div className="flex items-center gap-1.5">
                <FieldLabel>{t("config:providers.fields.type")}</FieldLabel>
                <HelpTip content={t(`config:providers.typeHelp.${type}`)} />
              </div>
              <ToggleGroup
                variant="outline"
                size="sm"
                aria-label={t("config:providers.fields.type")}
                value={[type]}
                onValueChange={(v) => v[0] && setType(v[0] as (typeof TYPES)[number])}
              >
                {TYPES.map((x) => (
                  <ToggleGroupItem
                    key={x}
                    value={x}
                    disabled={usedTypes.includes(x) && x !== initial?.type}
                  >
                    {t(`config:providers.types.${x}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              {!initial && usedTypes.length > 0 ? (
                <FieldDescription>
                  {t("config:providers.singleConnectionLimitHint")}{" "}
                  {canGateway ? (
                    <Link
                      to="/t/$tenantSlug/config/model-gateway"
                      params={{ tenantSlug: tenant }}
                      className="font-medium text-primary underline underline-offset-3"
                      onClick={onClose}
                    >
                      {t("config:providers.legacyLimitBanner.goGateway")}
                    </Link>
                  ) : null}
                </FieldDescription>
              ) : null}
            </Field>
            <Field>
              <FieldLabel htmlFor="provider-name">{t("config:providers.fields.name")}</FieldLabel>
              <Input id="provider-name" value={name} onChange={(e) => setName(e.target.value)} />
            </Field>
            <Field data-invalid={!urlValid}>
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="provider-url">
                  {t("config:providers.fields.baseUrl")}
                </FieldLabel>
                <HelpTip content={t("config:providers.baseUrlHelp")} />
              </div>
              <Input
                id="provider-url"
                className="font-mono"
                placeholder={
                  type === "anthropic" ? "https://api.anthropic.com" : "https://api.openai.com/v1"
                }
                value={baseURL}
                onChange={(e) => setBaseURL(e.target.value.trim())}
              />
            </Field>
            <Field data-invalid={destinationChanged && !credentialValid}>
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="provider-key">
                    {t("config:providers.fields.apiKey")}
                  </FieldLabel>
                  <HelpTip content={t("config:providers.apiKeyHelp")} />
                </div>
                <ToggleGroup
                  variant="outline"
                  size="sm"
                  aria-label={t("config:providers.keySource.label")}
                  value={[keySource]}
                  onValueChange={(v) => {
                    const next = v[0];
                    if (next === "inline" || next === "secret") setKeySource(next);
                  }}
                >
                  <ToggleGroupItem value="inline">
                    {t("config:providers.keySource.inline")}
                  </ToggleGroupItem>
                  <ToggleGroupItem value="secret">
                    {t("config:providers.keySource.secret")}
                  </ToggleGroupItem>
                </ToggleGroup>
              </div>
              {keySource === "inline" ? (
                <Input
                  id="provider-key"
                  type="password"
                  autoComplete="off"
                  aria-invalid={destinationChanged && !credentialValid}
                  placeholder={
                    initial
                      ? destinationChanged
                        ? t("config:providers.rebindKeyPlaceholder", {
                            last4: initial.api_key_last4,
                          })
                        : t("config:secrets.keepValue", { last4: initial.api_key_last4 })
                      : undefined
                  }
                  value={apiKey}
                  onChange={(e) => setApiKey(e.target.value)}
                />
              ) : apiKeySecrets.length > 0 ? (
                <OptionSelect
                  label={t("config:providers.keySource.selectLabel")}
                  value={secretId || undefined}
                  placeholder={t("config:providers.keySource.selectPlaceholder")}
                  options={apiKeySecrets.map((s) => ({
                    value: s.id,
                    label: s.last4 ? `${s.name} (${maskSecretLast4(s.last4)})` : s.name,
                  }))}
                  onChange={setSecretId}
                />
              ) : (
                <FieldDescription>
                  {t("config:providers.keySource.empty")}{" "}
                  <Link
                    to="/t/$tenantSlug/config/secrets"
                    params={{ tenantSlug: tenant }}
                    className="font-medium text-primary underline underline-offset-3"
                    onClick={onClose}
                  >
                    {t("config:providers.keySource.goSecrets")}
                  </Link>
                </FieldDescription>
              )}
              {destinationChanged && !credentialValid ? (
                <FieldError>{t("config:providers.rebindKeyRequired")}</FieldError>
              ) : null}
            </Field>
            <Field>
              <div className="flex items-center gap-1.5">
                <FieldLabel>{t("config:providers.fields.credentialMode")}</FieldLabel>
                <HelpTip content={t(`config:providers.credentialModeHelp.${mode}`)} />
              </div>
              <ToggleGroup
                variant="outline"
                size="sm"
                aria-label={t("config:providers.fields.credentialMode")}
                value={[mode]}
                onValueChange={(v) => v[0] && setMode(v[0] as (typeof MODES)[number])}
              >
                {MODES.map((m) => (
                  <ToggleGroupItem key={m} value={m}>
                    {t(`config:providers.credentialModes.${m}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              {mode === "direct" ? (
                <FieldDescription>
                  {t("config:providers.credentialModeHelp.direct")}
                </FieldDescription>
              ) : null}
            </Field>
            <FieldSet>
              <div className="flex items-center gap-1.5">
                <FieldLegend variant="label" className="mb-0">
                  {t("config:providers.fields.models")}
                </FieldLegend>
                <HelpTip content={t("config:providers.modelsHelp")} />
              </div>
              <div className="flex flex-col gap-2">
                {models.map((m, i) => (
                  // oxlint-disable-next-line react/no-array-index-key -- 可编辑行没有稳定 ID，按位置对应输入框。
                  <div key={i} className="flex gap-2">
                    <Input
                      aria-label={t("config:providers.modelSlug", { n: i + 1 })}
                      className="font-mono"
                      placeholder={type === "anthropic" ? "claude-sonnet-5-5" : "gpt-6"}
                      value={m.slug}
                      onChange={(e) =>
                        setModels(
                          models.map((x, j) => (j === i ? { ...x, slug: e.target.value } : x)),
                        )
                      }
                    />
                    <Input
                      aria-label={t("config:providers.modelName", { n: i + 1 })}
                      placeholder={t("config:providers.displayName")}
                      value={m.name ?? ""}
                      onChange={(e) =>
                        setModels(
                          models.map((x, j) => (j === i ? { ...x, name: e.target.value } : x)),
                        )
                      }
                    />
                    <Button
                      variant="ghost"
                      size="icon"
                      aria-label={t("config:providers.removeModel", { n: i + 1 })}
                      onClick={() => setModels(models.filter((_, j) => j !== i))}
                    >
                      <XIcon />
                    </Button>
                  </div>
                ))}
                <Button
                  variant="outline"
                  size="sm"
                  className="self-start"
                  onClick={() => setModels([...models, { slug: "", name: "" }])}
                >
                  <PlusIcon data-icon="inline-start" />
                  {t("config:providers.addModel")}
                </Button>
              </div>
            </FieldSet>
            <Field>
              <FieldLabel>{t("config:providers.fields.projects")}</FieldLabel>
              <ProjectScopePicker
                tenant={tenant}
                idPrefix="provider-project"
                label={t("config:providers.fields.projects")}
                value={projects}
                onChange={setProjects}
                onValidChange={setScopeValid}
              />
            </Field>
          </FieldGroup>
        </div>
        <FormDialogFooter
          cancelLabel={t("common:actions.cancel")}
          submitLabel={t("common:actions.save")}
          onCancel={guard.requestClose}
          onSubmit={() => {
            setError(null);
            save.mutate(undefined, { onError: setError });
          }}
          disabled={!valid}
          saving={save.isPending}
        />
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
