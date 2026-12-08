import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { CheckIcon, CircleAlertIcon, CopyIcon, TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { machineKeys, tenantHeaders } from "~/features/machines/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Credential = components["schemas"]["K8sCredential"];
type Check = components["schemas"]["K8sCredentialCheck"];
const KINDS = ["kubeconfig", "token"] as const;

export type K8sCredentialInputState = {
  kind: (typeof KINDS)[number];
  kubeconfig: string;
  apiServer: string;
  ca: string;
  token: string;
};

export const emptyK8sCredential: K8sCredentialInputState = {
  kind: "token",
  kubeconfig: "",
  apiServer: "",
  ca: "",
  token: "",
};

export function k8sCredentialValid(v: K8sCredentialInputState): boolean {
  return v.kind === "kubeconfig"
    ? v.kubeconfig.trim() !== ""
    : /^https:\/\/\S+$/.test(v.apiServer) && v.ca.trim() !== "" && v.token.trim() !== "";
}

export function k8sCredentialBody(
  v: K8sCredentialInputState,
): components["schemas"]["K8sCredentialInput"] {
  return v.kind === "kubeconfig"
    ? { kind: v.kind, kubeconfig: v.kubeconfig, insecure_skip_tls_verify: false }
    : {
        kind: v.kind,
        api_server: v.apiServer,
        ca_pem: v.ca,
        token: v.token.trim(),
        insecure_skip_tls_verify: false,
      };
}

export function extractK8sCheckError(err: unknown): Check | null {
  if (!isApiError(err, "INVALID_ARGUMENT")) return null;
  const details = err.details as { field?: string; check?: Check } | undefined;
  if (!details?.check) return null;
  return details.field === "k8s_credential" || details.field === "credential"
    ? details.check
    : null;
}

type K8sCredentialFieldsProps = {
  rbac: {
    isPending: boolean;
    isError: boolean;
    error: unknown;
    data?: { manifest: string };
    refetch?: () => unknown;
  };
  value: K8sCredentialInputState;
  onChange: (next: K8sCredentialInputState) => void;
  disabled?: boolean;
};

export function K8sCredentialFields({ rbac, value, onChange, disabled }: K8sCredentialFieldsProps) {
  const { t } = useTranslation(["machines", "common"]);
  const [copied, setCopied] = useState(false);
  const set = (patch: Partial<K8sCredentialInputState>) => onChange({ ...value, ...patch });
  return (
    <FieldGroup>
      <Field>
        <FieldLabel htmlFor="k8s-rbac">{t("machines:k8sApi.rbac")}</FieldLabel>
        {rbac.isPending ? (
          <Skeleton className="h-24" />
        ) : rbac.isError ? (
          <div className="flex flex-col items-start gap-2">
            <ErrorAlert error={rbac.error} />
            {rbac.refetch ? (
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={() => void rbac.refetch?.()}
              >
                {t("common:actions.retry")}
              </Button>
            ) : null}
          </div>
        ) : (
          <>
            <Textarea
              id="k8s-rbac"
              readOnly
              rows={4}
              value={rbac.data?.manifest ?? ""}
              className="font-mono text-xs"
            />
            <FieldDescription>{t("machines:k8sApi.rbacHelp")}</FieldDescription>
            <Button
              variant="outline"
              size="sm"
              className="self-start"
              onClick={() =>
                void navigator.clipboard
                  .writeText(rbac.data?.manifest ?? "")
                  .then(() => setCopied(true))
              }
            >
              {copied ? (
                <CheckIcon data-icon="inline-start" />
              ) : (
                <CopyIcon data-icon="inline-start" />
              )}
              {copied ? t("common:actions.copied") : t("common:actions.copy")}
            </Button>
          </>
        )}
      </Field>
      <Field>
        <FieldLabel>{t("machines:k8sApi.kind")}</FieldLabel>
        <ToggleGroup
          variant="outline"
          size="sm"
          aria-label={t("machines:k8sApi.kind")}
          disabled={disabled}
          value={[value.kind]}
          onValueChange={(v) => v[0] && set({ kind: v[0] as (typeof KINDS)[number] })}
        >
          {KINDS.map((k) => (
            <ToggleGroupItem key={k} value={k}>
              {t(`machines:k8sApi.kinds.${k}`)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      </Field>
      {value.kind === "kubeconfig" ? (
        <Field>
          <FieldLabel htmlFor="k8s-kubeconfig">kubeconfig</FieldLabel>
          <Textarea
            id="k8s-kubeconfig"
            rows={5}
            className="font-mono text-xs"
            disabled={disabled}
            value={value.kubeconfig}
            onChange={(e) => set({ kubeconfig: e.target.value })}
          />
          <FieldDescription>{t("machines:k8sApi.kubeconfigHelp")}</FieldDescription>
        </Field>
      ) : (
        <>
          <Field>
            <FieldLabel htmlFor="k8s-server">{t("machines:k8sApi.apiServer")}</FieldLabel>
            <Input
              id="k8s-server"
              className="font-mono"
              placeholder="https://203.0.113.10:6443"
              disabled={disabled}
              value={value.apiServer}
              onChange={(e) => set({ apiServer: e.target.value.trim() })}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="k8s-ca">{t("machines:k8sApi.ca")}</FieldLabel>
            <Textarea
              id="k8s-ca"
              rows={3}
              className="font-mono text-xs"
              disabled={disabled}
              value={value.ca}
              onChange={(e) => set({ ca: e.target.value })}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="k8s-token">{t("machines:k8sApi.token")}</FieldLabel>
            <Input
              id="k8s-token"
              type="password"
              autoComplete="off"
              disabled={disabled}
              value={value.token}
              onChange={(e) => set({ token: e.target.value })}
            />
            <FieldDescription>{t("machines:k8sApi.tokenHelp")}</FieldDescription>
          </Field>
        </>
      )}
    </FieldGroup>
  );
}

type K8sCredentialFormProps = {
  tenant: string;
  targetId: string;
  onSaved?: (c: Credential) => void;
  onCancel?: () => void;
};

export function K8sCredentialForm({ tenant, targetId, onSaved, onCancel }: K8sCredentialFormProps) {
  const { t } = useTranslation(["machines", "common"]);
  const rbac = useQuery({
    queryKey: [...machineKeys.target(tenant, targetId), "k8s-rbac"],
    queryFn: () =>
      api.targets.getK8sRbac({ path: { target: targetId }, headers: tenantHeaders(tenant) }),
  });
  const [value, setValue] = useState<K8sCredentialInputState>(emptyK8sCredential);
  const [error, setError] = useState<unknown>(null);
  const [result, setResult] = useState<Credential | null>(null);
  const rejected = rejectedCheck(error);
  const valid = k8sCredentialValid(value);
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.setK8sCredential({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
        body: k8sCredentialBody(value),
      }),
    invalidate: [machineKeys.target(tenant, targetId)],
    onSuccess: (c) => {
      setResult(c);
      setValue((prev) => ({ ...prev, token: "", kubeconfig: "" }));
      onSaved?.(c);
    },
  });

  return (
    <FieldGroup>
      <K8sCredentialFields
        rbac={rbac}
        value={value}
        onChange={setValue}
        disabled={save.isPending}
      />
      {rejected ? (
        <>
          <Alert variant="destructive">
            <CircleAlertIcon />
            <AlertTitle>{t("machines:k8sApi.rotationRejected")}</AlertTitle>
          </Alert>
          <K8sCheckResult check={rejected} />
        </>
      ) : error ? (
        <ErrorAlert error={error} />
      ) : null}
      <div className="flex items-center gap-2">
        <Button
          disabled={!valid || save.isPending}
          onClick={() => {
            setError(null);
            save.mutate(undefined, { onError: setError });
          }}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("machines:k8sApi.saveAndCheck")}
        </Button>
        {onCancel ? (
          <Button type="button" variant="outline" disabled={save.isPending} onClick={onCancel}>
            {t("common:actions.cancel")}
          </Button>
        ) : null}
      </div>
      {result ? <K8sCheckResult check={result.check} /> : null}
    </FieldGroup>
  );
}

function rejectedCheck(err: unknown): Check | null {
  if (!isApiError(err, "INVALID_ARGUMENT")) return null;
  const details = err.details as { field?: string; check?: Check } | undefined;
  return details?.field === "credential" && details.check ? details.check : null;
}

type K8sCheckResultProps = { check: Check };

export function K8sCheckResult({ check }: K8sCheckResultProps) {
  return (
    <div className="flex flex-col gap-3">
      <K8sCheckStatus check={check} />
      {(check.warnings ?? []).map((w) => (
        <K8sCheckWarning key={w.code} warning={w} />
      ))}
    </div>
  );
}

function K8sCheckStatus({ check }: K8sCheckResultProps) {
  const { t } = useTranslation("machines");
  const missing = check.missing ?? [];
  const storageClasses = check.storage_classes ?? [];
  const runtimeClasses = check.runtime_classes ?? [];
  if (check.ok) {
    return (
      <Alert>
        <CheckIcon />
        <AlertTitle>{t("k8sApi.checkOk", { version: check.version ?? "" })}</AlertTitle>
        <AlertDescription>
          <div className="flex flex-wrap gap-1.5">
            {storageClasses.map((s) => (
              <Badge key={s} variant="outline">
                {s}
              </Badge>
            ))}
            {runtimeClasses.map((r) => (
              <Badge key={r} variant="secondary">
                {r}
              </Badge>
            ))}
          </div>
        </AlertDescription>
      </Alert>
    );
  }
  return (
    <Alert variant="destructive">
      <CircleAlertIcon />
      <AlertTitle>
        {check.reachable
          ? t("k8sApi.checkMissing", { count: missing.length })
          : t("k8sApi.checkUnreachable")}
      </AlertTitle>
      <AlertDescription>
        {check.error ? <p className="break-all">{check.error}</p> : null}
        {missing.length > 0 ? (
          <ul aria-label={t("k8sApi.missing")} className="list-inside list-disc font-mono text-xs">
            {missing.map((m) => (
              <li key={m}>{m}</li>
            ))}
          </ul>
        ) : null}
      </AlertDescription>
    </Alert>
  );
}

type Warning = components["schemas"]["K8sCredentialWarning"];
const KNOWN_WARNINGS = ["custom_image_pull_secret"] as const;
type KnownWarning = (typeof KNOWN_WARNINGS)[number];

function isKnownWarning(code: string): code is KnownWarning {
  return (KNOWN_WARNINGS as readonly string[]).includes(code);
}

function K8sCheckWarning({ warning }: { warning: Warning }) {
  const { t } = useTranslation("machines");
  const known = isKnownWarning(warning.code) ? warning.code : undefined;
  return (
    <Alert>
      <TriangleAlertIcon className="text-warning-foreground" />
      <AlertTitle>
        {known ? t(`k8sApi.warnings.${known}.title`) : t("k8sApi.warningTitle")}
      </AlertTitle>
      <AlertDescription>
        <p>{known ? t(`k8sApi.warnings.${known}.help`) : warning.message}</p>
        {warning.detail ? (
          <p className="font-mono text-xs break-all text-muted-foreground">{warning.detail}</p>
        ) : null}
      </AlertDescription>
    </Alert>
  );
}
